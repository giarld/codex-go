package proxy

import (
	"container/list"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/json/jsontext"
	"io"
	"os"
	"strings"
	"sync"

	"codex-go/internal/config"
)

// Each sidecar is a bounded LRU of opaque MACs, oldest first. Keep the
// original flat format so existing proofs survive the upgrade.
const maxOrigins = 8192

type fingerprint [sha256.Size]byte

type originCache struct {
	write  sync.Mutex
	saves  *sync.WaitGroup
	mu     sync.Mutex
	queued bool
	path   string
	known  map[fingerprint]*list.Element
	order  list.List

	// Only the root creates partitions. A partition is derived from a
	// published linked route, never from a client-supplied thread ID.
	partitions sync.Map // fingerprint -> func() *originCache
}

func loadOrigins(path string) *originCache {
	c := &originCache{path: path, known: make(map[fingerprint]*list.Element), saves: new(sync.WaitGroup)}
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

// Use a separate MAC as a filename, not the origin key, account or model.
// A busy model must not evict another model's hard-to-replay history.
func (c *originCache) partition(id fingerprint) *originCache {
	load, ok := c.partitions.Load(id)
	if !ok {
		load, _ = c.partitions.LoadOrStore(id, sync.OnceValue(func() *originCache {
			child := loadOrigins(c.path + "." + hex.EncodeToString(id[:]))
			child.saves = c.saves // Gateway.Close waits for all sidecars.
			return child
		}))
	}
	return load.(func() *originCache)()
}

func (c *originCache) add(tag fingerprint) bool {
	if e := c.known[tag]; e != nil {
		c.order.MoveToBack(e)
		return false
	}
	if len(c.known) == maxOrigins {
		delete(c.known, c.order.Remove(c.order.Front()).(fingerprint))
	}
	c.known[tag] = c.order.PushBack(tag)
	return true
}

// Refresh on a verified hit. Persist recency on the next insert instead of
// doing disk I/O for every element of a full-history replay.
func (c *originCache) has(tag fingerprint) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if e := c.known[tag]; e != nil {
		c.order.MoveToBack(e)
		return true
	}
	return false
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
	b := make([]byte, 0, len(c.known)*sha256.Size)
	for e := c.order.Front(); e != nil; e = e.Next() {
		tag := e.Value.(fingerprint)
		b = append(b, tag[:]...)
	}
	c.mu.Unlock()
	// Read-only directories still support replay during this process.
	_ = config.WriteAtomic(c.path, b)
}

type origin struct {
	cache         *originCache
	proofs, tools *originCache
	key           fingerprint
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
	o := origin{cache: s.origins, key: fingerprint(mac.Sum(nil))}
	if o.cache != nil && base == codexServer && strings.HasPrefix(route.ProviderID, config.PlanPrefix) {
		o.proofs = o.cache.partition(o.tag("partition", "proofs", "v1"))
		o.tools = o.cache.partition(o.tag("partition", "tools", "v1"))
	}
	return o
}

func (o origin) tag(kind, typ, value string) fingerprint {
	mac := hmac.New(sha256.New, o.key[:])
	prefix, _ := json.Marshal([2]string{kind, typ})
	mac.Write(prefix)
	io.WriteString(mac, value)
	return fingerprint(mac.Sum(nil))
}

// Read and write each kind using the same policy. Frequent encrypted
// function calls have their own budget, separate from rare search/agent
// proofs. Ordinary response IDs and reasoning stay in the legacy cache.
func (o origin) bucket(kind, typ string) *originCache {
	if o.proofs != nil {
		switch {
		case kind == "search" || kind == "agent" || typ == "tool_search_call":
			return o.proofs
		case kind == "state" && (typ == "function_call" || typ == "custom_tool_call" || typ == "local_shell_call"):
			return o.tools
		}
	}
	return o.cache
}

func (o origin) knows(kind, typ, value string) bool {
	if value == "" {
		return false
	}
	tag := o.tag(kind, typ, value)
	bucket := o.bucket(kind, typ)
	if bucket.has(tag) {
		return true
	}
	// Upgrade only an exact, already authenticated v1 hit. Never reconstruct
	// ownership from the client's transcript, a matching slug or a call ID.
	if bucket != o.cache && o.cache.has(tag) {
		bucket.rememberLinked([]fingerprint{tag})
		return true
	}
	return false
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
	pending    map[*originCache][]fingerprint
	linked     bool
	grantImage func()
}

type observedItem struct {
	itemState
	Name, Namespace string
	Arguments       json.RawMessage
	CallID          string `json:"call_id"`
	Execution       json.RawMessage
}

func (r *originRecorder) stage(kind, typ, value string) {
	if r.pending == nil {
		r.pending = make(map[*originCache][]fingerprint)
	}
	c := r.bucket(kind, typ)
	tags := append(r.pending[c], r.tag(kind, typ, value))
	if len(tags) > maxOrigins {
		tags = tags[len(tags)-maxOrigins:]
	}
	r.pending[c] = tags
}

func (r *originRecorder) record(item observedItem) {
	if item.Type == "" {
		return
	}
	// Codex generates the search result ID locally. The upstream call ID
	// is the link we can attest, including on incremental WebSocket turns.
	if item.Type == "tool_search_call" && item.CallID != "" && string(item.Execution) == `"client"` {
		r.stage("search", item.Type, item.CallID)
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
				r.stage("agent", "agent_message", payload.Message)
			}
		}
	}
	if opaque := item.opaque(); opaque != "" {
		r.stage("state", item.Type, opaque)
	}
	if item.ID != "" {
		r.stage("id", item.Type, item.ID)
		r.stage("reference", "", item.ID)
	}
}

type responseState struct {
	ID     string          `json:"id"`
	Status string          `json:"status"`
	Error  json.RawMessage `json:"error"`
	Output []observedItem  `json:"output"`
}

func (s responseState) valid(inProgress bool) bool {
	return (s.Status == "" || s.Status == "completed" || inProgress && s.Status == "in_progress") &&
		(len(s.Error) == 0 || string(s.Error) == "null")
}

type responseEvent struct {
	responseState
	Type     string        `json:"type"`
	Model    string        `json:"model"`
	Item     observedItem  `json:"item"`
	Response responseState `json:"response"`
}

// A 200 status, heartbeat or quota update is not an accepted generation.
// Check both error envelopes before the client can receive an image tool call.
func (e *responseEvent) acceptsImages(streaming bool) bool {
	progress := streaming && e.Type != "response.completed"
	if !e.responseState.valid(progress) || !e.Response.valid(progress) {
		return false
	}
	if !streaming {
		return (e.Type == "" || e.Type == "response") && (e.ID != "" || e.Model != "" || e.Status == "completed" || e.Output != nil)
	}
	switch e.Type {
	case "response.created", "response.in_progress", "response.output_item.added", "response.output_item.done", "response.completed":
		return true
	}
	return false
}

// Publish provenance only on successful completion. The next tool result can
// arrive as soon as we send the terminal event, before its disk sync finishes.
// Return the same validated ID to the linked socket for its next create.
func (r *originRecorder) observe(data []byte, streaming bool) (completedID string) {
	var event responseEvent
	if !jsontext.Value(data).IsValid() || json.Unmarshal(data, &event) != nil {
		return
	}
	if r.grantImage != nil && event.acceptsImages(streaming) {
		r.grantImage()
		r.grantImage = nil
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
	if !response.valid(false) {
		return
	}
	for _, item := range response.Output {
		r.record(item)
	}
	if response.ID != "" {
		r.stage("response", "", response.ID)
	}
	for c, tags := range r.pending {
		if r.linked {
			c.rememberLinked(tags)
		} else {
			c.remember(tags)
		}
	}
	r.pending = nil
	return response.ID
}
