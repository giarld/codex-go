package proxy

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/json"
	"encoding/json/jsontext"
	"io"
	"os"
	"strings"
	"sync"

	"codex-go/internal/config"
)

// The sidecar contains only a bounded FIFO of opaque MACs. Losing it must
// never make the gateway unavailable or make unknown history trusted.
const maxOrigins = 8192

type fingerprint [sha256.Size]byte

type originCache struct {
	write  sync.Mutex
	saves  sync.WaitGroup
	mu     sync.RWMutex
	queued bool
	path   string
	known  map[fingerprint]bool
	order  []fingerprint
}

func loadOrigins(path string) *originCache {
	c := &originCache{path: path, known: make(map[fingerprint]bool)}
	f, err := os.Open(path)
	if err != nil {
		return c
	}
	defer f.Close()
	const limit = maxOrigins * sha256.Size
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || len(b) > limit || len(b)%sha256.Size != 0 {
		return c
	}
	for len(b) > 0 {
		c.add(fingerprint(b[:sha256.Size]))
		b = b[sha256.Size:]
	}
	return c
}

func (c *originCache) add(tag fingerprint) bool {
	if c.known[tag] {
		return false
	}
	if len(c.order) == maxOrigins {
		delete(c.known, c.order[0])
		c.order = c.order[1:]
	}
	c.order = append(c.order, tag)
	c.known[tag] = true
	return true
}

func (c *originCache) remember(tags []fingerprint) {
	if c.addBatch(tags) {
		c.persist(false)
	}
}

// Commit before the next tool call, but never hold up a stream on fsync.
// At most one writer can be active and one more snapshot queued behind it.
func (c *originCache) rememberLinked(tags []fingerprint) {
	if !c.addBatch(tags) {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.queued {
		c.queued = true
		c.saves.Go(func() { c.persist(true) })
	}
}

func (c *originCache) addBatch(tags []fingerprint) bool {
	if len(tags) == 0 {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	changed := false
	for _, tag := range tags {
		if c.add(tag) {
			changed = true
		}
	}
	return changed
}

func (c *originCache) persist(queued bool) {
	// Take the latest snapshot under the writer lock so overlapping
	// completions cannot overwrite a newer snapshot with an older one.
	c.write.Lock()
	defer c.write.Unlock()
	c.mu.Lock()
	if queued {
		c.queued = false
	}
	b := make([]byte, 0, len(c.order)*sha256.Size)
	for _, tag := range c.order {
		b = append(b, tag[:]...)
	}
	c.mu.Unlock()
	// Read-only directories still support replay during this process.
	_ = config.WriteAtomic(c.path, b)
}

type origin struct {
	cache *originCache
	key   fingerprint
}

func (s *snapshot) origin(route config.Route) origin {
	id := route.ProviderID
	base := strings.TrimRight(s.cfg.Providers[id].BaseURL, "/")
	return s.routeOrigin(route, base, s.secrets.Keys[id])
}
func (s *snapshot) routeOrigin(route config.Route, base, key string) origin {
	scope, _ := json.Marshal([4]string{"codex-go/origin/v1", route.ProviderID, base, route.Model.ID})
	mac := hmac.New(sha256.New, []byte(key))
	mac.Write(scope)
	return origin{s.origins, fingerprint(mac.Sum(nil))}
}

func (o origin) tag(kind, typ, value string) fingerprint {
	mac := hmac.New(sha256.New, o.key[:])
	prefix, _ := json.Marshal([2]string{kind, typ})
	mac.Write(prefix)
	io.WriteString(mac, value)
	return fingerprint(mac.Sum(nil))
}

func (o origin) knows(kind, typ, value string) bool {
	if value == "" {
		return false
	}
	tag := o.tag(kind, typ, value)
	o.cache.mu.RLock()
	defer o.cache.mu.RUnlock()
	return o.cache.known[tag]
}

type itemState struct {
	Type          string   `json:"type"`
	ID            string   `json:"id"`
	Encrypted     *string  `json:"encrypted_content"`
	EncryptedArgs []string `json:"encrypted_function_args"`
}

// Clients can omit or regenerate item IDs. Authenticate all opaque values
// together, independently of the ID, and never echo an unverified ID.
func (i itemState) opaque() string {
	if len(i.EncryptedArgs) == 0 {
		if i.Encrypted == nil || *i.Encrypted == "" {
			return ""
		}
		return "content:" + *i.Encrypted
	}
	b, _ := json.Marshal([]any{i.Encrypted, i.EncryptedArgs})
	return string(b)
}

func (o origin) verify(i itemState) (trusted, knownID bool) {
	if i.Type == "item_reference" {
		knownID = o.knows("reference", "", i.ID)
	} else {
		knownID = o.knows("id", i.Type, i.ID)
	}
	if i.Encrypted != nil || len(i.EncryptedArgs) > 0 {
		return o.knows("state", i.Type, i.opaque()), knownID
	}
	return knownID, knownID
}

type originRecorder struct {
	origin
	pending []fingerprint
	linked  bool
}

type observedItem struct {
	itemState
	Name, Namespace string
	Arguments       json.RawMessage
	CallID          string `json:"call_id"`
	Execution       json.RawMessage
}

func (r *originRecorder) record(item observedItem) {
	if item.Type == "" {
		return
	}
	// Codex generates the search result ID locally. The upstream call ID
	// is the link we can attest, including on incremental WebSocket turns.
	if item.Type == "tool_search_call" && item.CallID != "" && string(item.Execution) == `"client"` {
		r.pending = append(r.pending, r.tag("search", item.Type, item.CallID))
	}
	// Codex v2 wraps the collaboration message argument as an opaque
	// agent_message part on the next turn. Only remember the exact payload
	// produced by this route. Never attest an arbitrary tool or user input.
	if item.Type == "function_call" && item.Namespace == "collaboration" {
		switch item.Name {
		case "spawn_agent", "send_message", "followup_task":
			var args string
			var payload struct{ Message string }
			if json.Unmarshal(item.Arguments, &args) == nil && jsontext.Value(args).IsValid() && json.Unmarshal([]byte(args), &payload) == nil && payload.Message != "" {
				r.pending = append(r.pending, r.tag("agent", "agent_message", payload.Message))
			}
		}
	}
	if opaque := item.opaque(); opaque != "" {
		r.pending = append(r.pending, r.tag("state", item.Type, opaque))
	}
	if item.ID != "" {
		r.pending = append(r.pending, r.tag("id", item.Type, item.ID), r.tag("reference", "", item.ID))
	}
	if len(r.pending) > maxOrigins {
		r.pending = r.pending[len(r.pending)-maxOrigins:]
	}
}

type responseState struct {
	ID     string          `json:"id"`
	Status string          `json:"status"`
	Error  json.RawMessage `json:"error"`
	Output []observedItem  `json:"output"`
}

// Publish provenance only on successful completion. The next tool result can
// arrive as soon as we send the terminal event, before its disk sync finishes.
// Return the same validated ID to the linked socket for its next create.
func (r *originRecorder) observe(data []byte, streaming bool) (completedID string) {
	var event struct {
		responseState
		Type     string        `json:"type"`
		Item     observedItem  `json:"item"`
		Response responseState `json:"response"`
	}
	if !jsontext.Value(data).IsValid() || json.Unmarshal(data, &event) != nil {
		return
	}
	response := event.responseState
	if event.Type == "error" || event.Type == "response.failed" || event.Type == "response.incomplete" {
		return
	}
	if streaming {
		switch event.Type {
		case "response.output_item.done":
			r.record(event.Item)
			return
		case "response.completed":
			response = event.Response
		default:
			return
		}
	}
	if response.Status != "" && response.Status != "completed" || len(response.Error) != 0 && string(response.Error) != "null" {
		return
	}
	for _, item := range response.Output {
		r.record(item)
	}
	if response.ID != "" {
		r.pending = append(r.pending, r.tag("response", "", response.ID))
	}
	if r.linked {
		r.cache.rememberLinked(r.pending)
	} else {
		r.cache.remember(r.pending)
	}
	r.pending = nil
	return response.ID
}
