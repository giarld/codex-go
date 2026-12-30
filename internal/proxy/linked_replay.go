package proxy

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
)

// Diagnostics are drawn only from fixed labels and an input position. Never
// echo a user-provided item type, conversation ID, tool schema or ciphertext.
type replayProblem struct {
	code  string
	index int
}

func (p *replayProblem) Unwrap() error { return errState }
func (p *replayProblem) Error() string {
	reason := "历史记录或引用无法安全回放"
	switch p.code {
	case "tool_search_origin_missing":
		reason = "工具搜索来源无法验证，缺少完整历史配对或后续用户任务"
	case "tool_history_invalid":
		reason = "历史工具调用与结果不匹配"
	case "encrypted_state_unverified":
		reason = "加密历史来源无法验证"
	case "agent_origin_missing":
		reason = "子代理消息来源无法验证"
	}
	if p.index >= 0 {
		return fmt.Sprintf("input[%d] %s", p.index, reason)
	}
	return reason
}

func replayDiagnostic(err error) *replayProblem {
	var p *replayProblem
	if errors.As(err, &p) {
		return p
	}
	return &replayProblem{"history_unverified", -1}
}

func failLinkedReplay(w http.ResponseWriter, err error) {
	p := replayDiagnostic(err)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusConflict)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"type": "gateway_error", "code": p.code, "message": p.Error()}})
}

// This notice is constant: nothing from an unauthenticated tool inventory
// may be turned into instructions or a new tool declaration.
const omittedSearchNotice = `{"type":"message","role":"developer","content":"[codex-go] 已省略无法验证来源的旧工具搜索记录。请按当前可用工具继续，必要时重新搜索工具。"}`

// Only FULL linked transcripts can recover an old, completed client-side
// search. Drop both adjacent halves, not just the opaque data. A later task
// distinguishes stale history from a tool result needed by the current turn.
type searchReplay struct {
	pending   string
	omitted   bool
	needsTask bool
	index     int
	seen      map[string]bool
}

func (s *searchReplay) missing() error { return &replayProblem{"tool_search_origin_missing", s.index} }

// No staging, re-signing or forwarding of unverified search data. A partial
// or malformed pair rejects the whole staged body before it can be sent.
func (r *replayState) checkSearch(o origin, item itemState, callID string, raw []byte, index int, calls map[string]string) (omit, localID bool, err error) {
	s := &r.search
	if s.pending != "" && (item.Type != "tool_search_output" || callID != s.pending) {
		return false, false, s.missing()
	}
	// An omitted pair must not leave an ID that can later be rebound to a
	// normal tool call. Only keep search IDs for the duration of this body.
	if item.Type == "function_call" || item.Type == "custom_tool_call" {
		if s.seen[callID] {
			return false, false, &replayProblem{"tool_history_invalid", index}
		}
		return false, false, nil
	}
	if item.Type != "tool_search_call" && item.Type != "tool_search_output" {
		return false, false, nil
	}
	var search struct {
		Execution, Status string
		Tools             []json.RawMessage
	}
	if json.Unmarshal(raw, &search) != nil {
		return false, false, errJSON
	}
	if s.pending != "" {
		if search.Execution != "client" || search.Status != "completed" || search.Tools == nil || item.Encrypted != nil || len(item.EncryptedArgs) > 0 {
			return false, false, s.missing()
		}
		s.pending = ""
		s.omitted, s.needsTask = true, true
		return true, false, nil
	}
	if search.Execution != "client" {
		if s.seen[callID] {
			return false, false, &replayProblem{"tool_history_invalid", index}
		}
		return false, false, nil
	}
	if strings.TrimSpace(callID) == "" {
		return false, false, &replayProblem{"tool_history_invalid", index}
	}
	verified := o.knows("search", "tool_search_call", callID)
	if s.seen == nil {
		s.seen = make(map[string]bool)
	}
	if item.Type == "tool_search_call" {
		if s.seen[callID] || calls[callID] != "" {
			return false, false, &replayProblem{"tool_history_invalid", index}
		}
		s.seen[callID] = true
		if !verified {
			s.index = index
			if search.Status != "completed" || len(item.EncryptedArgs) > 0 {
				return false, false, s.missing()
			}
			s.pending = callID
			return true, false, nil
		}
		calls[callID] = "tool_search_output"
		return false, false, nil
	}
	if !verified {
		return false, false, &replayProblem{"tool_search_origin_missing", index}
	}
	expected := calls[callID]
	incremental := expected == "" && r.socket && !s.seen[callID]
	if search.Tools == nil || (!incremental && expected != item.Type) {
		return false, false, &replayProblem{"tool_history_invalid", index}
	}
	if incremental {
		r.needsPrevious = true
		s.seen[callID] = true
	}
	delete(calls, callID)
	// The client-generated output ID has no authority upstream.
	return false, true, nil
}
