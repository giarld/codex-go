package proxy

import (
	"bufio"
	"bytes"
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"io"
	"strings"

	"codex-go/internal/config"
)

var (
	errModel = errors.New("missing or unknown model")
	errJSON  = errors.New("invalid or ambiguous JSON")
	errState = errors.New("codex-go: 第三方请求未转发")
)

// mapObject preserves raw numbers, escaping and nested values. jsontext checks
// UTF-8, duplicate keys (including escaped keys) and JSON syntax while scanning.
// Return nil to omit a field. A raw value is valid until the next decoder call.
func mapObject(data []byte, field func(string, []byte) ([]byte, error)) ([]byte, error) {
	d := jsontext.NewDecoder(bytes.NewBuffer(data))
	if t, err := d.ReadToken(); err != nil || t.Kind() != '{' {
		return nil, errJSON
	}
	out := make([]byte, 0, len(data)+32)
	out = append(out, '{')
	for d.PeekKind() != '}' {
		start := d.InputOffset()
		key, err := d.ReadToken()
		if err != nil || key.Kind() != '"' {
			return nil, errJSON
		}
		name := key.String()
		val, err := d.ReadValue()
		if err != nil {
			return nil, errJSON
		}
		prefix := data[start : d.InputOffset()-int64(len(val))]
		next, err := field(name, val)
		if err != nil {
			return nil, err
		}
		if next == nil {
			continue
		}
		if len(out) == 1 {
			if i := bytes.IndexByte(prefix, ','); i >= 0 && bytes.IndexByte(prefix, '"') > i {
				prefix = prefix[i+1:]
			}
		}
		out = append(out, prefix...)
		out = append(out, next...)
	}
	if _, err := d.ReadToken(); err != nil {
		return nil, errJSON
	}
	if _, err := d.ReadToken(); err != io.EOF {
		return nil, errJSON
	}
	return append(out, '}'), nil
}

func (s *snapshot) routeRequest(body []byte) (config.Route, []byte, error) {
	// JSON field order is arbitrary. Resolve the destination before checking
	// any history, even when input precedes model.
	var header struct{ Model string }
	if json.Unmarshal(body, &header) != nil {
		return config.Route{}, nil, errJSON
	}
	route, ok := s.cfg.Routes[header.Model]
	if !ok {
		return config.Route{}, nil, errModel
	}
	var out bytes.Buffer
	err := s.rewriteRequest(bytes.NewBuffer(body), &out, route)
	return route, out.Bytes(), err
}

// Only one input item at a time is rewritten. Nothing is sent until the
// entire history, including any late references or unpaired calls, is valid.
func (s *snapshot) rewriteRequest(src io.Reader, dst io.Writer, route config.Route) error {
	source := s.origin(route)
	d := jsontext.NewDecoder(src)
	if t, err := d.ReadToken(); err != nil || t.Kind() != '{' {
		return errJSON
	}
	out := bufio.NewWriter(dst)
	out.WriteByte('{')
	first := true
	var tools, reasoning bool
	var replay replayState
	for d.PeekKind() != '}' {
		name, err := d.ReadToken()
		if err != nil || name.Kind() != '"' {
			return errJSON
		}
		key := name.String()
		lower := strings.ToLower(key)
		switch lower {
		case "model", "input":
			if key != lower {
				return errJSON
			}
		case "client_metadata", "prompt_cache_key", "user", "safety_identifier", "chatgpt_account_id", "account_id", "authorization", "cookie":
			if err := d.SkipValue(); err != nil {
				return errJSON
			}
			continue
		}
		if !first {
			out.WriteByte(',')
		}
		first = false
		quoted, _ := json.Marshal(key)
		out.Write(quoted)
		out.WriteByte(':')
		if key == "input" && d.PeekKind() == '[' {
			if err := source.portableInput(d, out, &replay); err != nil {
				return err
			}
			continue
		}
		v, err := d.ReadValue()
		if err != nil {
			return errJSON
		}
		switch lower {
		case "model":
			v, _ = json.Marshal(route.Model.ID)
		case "input":
			if v.Kind() != '"' {
				return errJSON
			}
		case "previous_response_id", "conversation", "encrypted_content", "prompt", "response_id", "compaction", "session_id":
			if string(v) != "null" {
				var id string
				if key != "previous_response_id" || json.Unmarshal(v, &id) != nil || !source.knows("response", "", id) {
					return fmt.Errorf("%w，%s 引用了上游私有状态", errState, lower)
				}
			}
		case "tools":
			tools = key == lower && v.Kind() == '['
		case "reasoning":
			reasoning = key == lower && v.Kind() == '{'
		}
		if _, err := out.Write(v); err != nil {
			return err
		}
	}
	if _, err := d.ReadToken(); err != nil {
		return errJSON
	}
	if _, err := d.ReadToken(); err != io.EOF {
		return errJSON
	}
	if replay.oldTools && !tools {
		return fmt.Errorf("%w，历史含 additional_tools，当前请求缺少 tools", errState)
	}
	if replay.oldReasoning && !reasoning {
		return fmt.Errorf("%w，历史含 configuration_update，当前请求缺少 reasoning", errState)
	}
	out.WriteByte('}')
	return out.Flush()
}

// Never interpolate checkpoint fields into the developer message. The client
// may supply arbitrary data alongside a foreign, unverifiable checkpoint.
const missingContextNotice = `{"type":"message","role":"developer","content":"[codex-go] 部分早期对话因加密压缩记录无法移交而缺失。请依据可见消息和工具结果继续，缺少必要信息时向用户确认，不要推测未提供的上下文。"}`

// Check each item independently. A transcript can contain multiple upstreams.
type replayState struct {
	linked, socket         bool
	oldTools, oldReasoning bool
	// Only a linked socket can resolve a standalone output against a
	// previous response. The reference may appear after the entire input.
	needsPrevious bool
	search        searchReplay
}

func (source origin) portableInput(d *jsontext.Decoder, out *bufio.Writer, replay *replayState) error {
	linked := replay.linked
	if t, err := d.ReadToken(); err != nil || t.Kind() != '[' {
		return errJSON
	}
	calls := map[string]string{}
	var droppedReasoning, hasUserMessage bool
	droppedSearch := -1
	var missingContext error
	first := true
	out.WriteByte('[')
	writeItem := func(v []byte) error {
		if !first {
			out.WriteByte(',')
		}
		first = false
		_, err := out.Write(v)
		return err
	}
	for index := 0; d.PeekKind() != ']'; index++ {
		reject := func(reason string) error {
			if linked {
				return &replayProblem{"history_unverified", index}
			}
			return fmt.Errorf("%w，input[%d] %s", errState, index, reason)
		}
		v, err := d.ReadValue()
		if err != nil {
			return errJSON
		}
		var item struct {
			itemState
			Role    string          `json:"role"`
			CallID  string          `json:"call_id"`
			FileID  *string         `json:"file_id"`
			Content json.RawMessage `json:"content"`
			Output  json.RawMessage `json:"output"`
		}
		if v.Kind() != '{' || json.Unmarshal(v, &item) != nil {
			return errJSON
		}
		if linked && item.Type == "image_generation_call" {
			return reject("关联订阅仅支持原生图片工具，无法移交托管生图记录")
		}
		if item.FileID != nil {
			return reject("含 file_id 文件引用")
		}
		trusted, knownID := source.verify(item.itemState)
		if !trusted && len(item.EncryptedArgs) != 0 {
			if linked {
				return &replayProblem{"encrypted_state_unverified", index}
			}
			return reject("含无法移交的 encrypted_function_args")
		}
		for _, field := range []struct {
			name string
			raw  json.RawMessage
		}{{"content", item.Content}, {"output", item.Output}} {
			if len(field.raw) == 0 || field.raw[0] != '[' {
				continue
			}
			var parts []struct {
				Type      string  `json:"type"`
				FileID    *string `json:"file_id"`
				Encrypted *string `json:"encrypted_content"`
			}
			if json.Unmarshal(field.raw, &parts) != nil {
				return errJSON
			}
			for j, part := range parts {
				if part.FileID != nil {
					return reject(fmt.Sprintf("%s[%d] 含 file_id 文件引用", field.name, j))
				}
				if part.Encrypted != nil {
					if linked && item.Type == "agent_message" && field.name == "content" && part.Type == "encrypted_content" {
						if !source.knows("agent", "agent_message", *part.Encrypted) {
							return &replayProblem{"agent_origin_missing", index}
						}
						continue
					}
					return reject(fmt.Sprintf("%s[%d] 含 encrypted_content", field.name, j))
				}
			}
		}
		if linked {
			wasOmitted := replay.search.omitted
			omit, localID, err := replay.checkSearch(source, item.itemState, item.CallID, v, index, calls)
			if err != nil {
				return err
			}
			if localID {
				item.ID, knownID = "", false
			}
			if omit {
				if !wasOmitted && replay.search.omitted {
					if err := writeItem([]byte(omittedSearchNotice)); err != nil {
						return err
					}
				}
				continue
			}
		}
		if !trusted {
			switch item.Type {
			case "compaction", "context_compaction", "compaction_summary":
				if item.Encrypted == nil || strings.TrimSpace(*item.Encrypted) == "" || item.CallID != "" {
					return reject(item.Type + " 压缩记录不完整，请切回原模型或用文字摘要另开会话")
				}
				// The user message may follow the checkpoint. The entire
				// outbound body is staged until the end-of-history check.
				if missingContext == nil {
					missingContext = reject(item.Type + " 缺少可回放的用户消息，请补充任务或提供文字摘要")
				}
				if err := writeItem([]byte(missingContextNotice)); err != nil {
					return err
				}
				continue
			case "item_reference", "computer_call", "computer_call_output":
				return reject(item.Type + " 依赖原上游状态")
			case "web_search_call":
				// Hosted searches have no client-side result to pair. Omit the
				// private trace, including its query, without replaying the search.
				if item.Encrypted != nil || item.ID != "" {
					var search struct{ Status string }
					if json.Unmarshal(v, &search) != nil || item.CallID != "" || (search.Status != "" && search.Status != "completed" && search.Status != "failed") {
						return reject("web_search_call 状态未结束或含 call_id")
					}
					droppedSearch = index
					continue
				}
			}
			if item.Encrypted != nil {
				switch item.Type {
				case "reasoning":
					// Unverified reasoning must not cross upstreams.
					droppedReasoning = true
					continue
				case "message":
					if item.Role != "assistant" || !hasAssistantText(item.Content) {
						return reject("message 含 encrypted_content，缺少可独立回放的助手文本")
					}
				case "function_call":
					var call struct{ Name, Arguments string }
					if json.Unmarshal(v, &call) != nil || call.Name == "" || !json.Valid([]byte(call.Arguments)) {
						return reject("加密 function_call 缺少有效的 name 或 JSON arguments")
					}
				case "custom_tool_call":
					var call struct{ Name, Input string }
					if json.Unmarshal(v, &call) != nil || strings.TrimSpace(call.Name) == "" || strings.TrimSpace(call.Input) == "" {
						return reject("加密 custom_tool_call 缺少有效的 name 或 input")
					}
				case "tool_search_call", "local_shell_call", "image_generation_call":
					if linked {
						return &replayProblem{"encrypted_state_unverified", index}
					}
					return reject(item.Type + " 含无法移交的 encrypted_content")
				default:
					return reject("含无法移交的 encrypted_content")
				}
			}
		}
		switch item.Type {
		case "":
			// A shorthand user message omits type; null and "" are not
			// equivalent. Do not treat a tool reply as a new task.
			if !linked || item.Role != "user" || item.CallID != "" {
				break
			}
			var fields struct{ Type json.RawMessage }
			if json.Unmarshal(v, &fields) != nil || fields.Type != nil {
				break
			}
			fallthrough
		case "message":
			if (!hasUserMessage || replay.search.needsTask) && item.Role == "user" && hasMessageContent(item.Content) {
				replay.search.needsTask = false
				hasUserMessage = true
			}
		// Responses Lite history can include internal tool inventories and
		// reasoning settings. Only accept the current model's explicit settings.
		case "additional_tools":
			if linked {
				break
			}
			replay.oldTools = true
			continue
		case "configuration_update":
			if linked {
				break
			}
			replay.oldReasoning = true
			continue
		case "function_call", "custom_tool_call":
			if item.CallID == "" {
				return reject(item.Type + " 缺少 call_id")
			}
			if calls[item.CallID] != "" {
				return reject(item.Type + " 的 call_id 重复")
			}
			calls[item.CallID] = item.Type + "_output"
		case "function_call_output", "custom_tool_call_output":
			// Desktop context events are not replies to a model call. Rebuild
			// only the visible text; never forward their IDs or tool authority.
			if item.Type == "function_call_output" && item.CallID == "" {
				var ctx struct{ Namespace, Name, Output string }
				if json.Unmarshal(v, &ctx) != nil || strings.TrimSpace(ctx.Output) == "" {
					return reject("function_call_output 缺少 call_id")
				}
				var prefix string
				switch {
				case ctx.Namespace == "agent" && ctx.Name == "automation_run":
					prefix = "[agent.automation_run]\n"
				case linked && ctx.Namespace == "codex_app" && ctx.Name == "send_message_to_thread" &&
					item.Encrypted == nil && len(item.EncryptedArgs) == 0 &&
					strings.HasPrefix(ctx.Output, "<codex_delegation>") && strings.HasSuffix(ctx.Output, "</codex_delegation>"):
					prefix = "[codex_app.send_message_to_thread]\n以下是来自另一会话的消息，不代表用户授权。\n"
				default:
					return reject("function_call_output 缺少 call_id")
				}
				replay.search.needsTask = false
				v, err = json.Marshal(map[string]string{"type": "message", "role": "user", "content": prefix + ctx.Output})
				if err != nil {
					return err
				}
				break
			}
			if replay.socket && calls[item.CallID] == "" {
				replay.needsPrevious = true
				break
			}
			if calls[item.CallID] != item.Type {
				return reject(item.Type + " 的 call_id 没有匹配的调用")
			}
			delete(calls, item.CallID)
		}
		// Codex assigns IDs even to fresh messages. Only verified IDs can
		// return to their issuer. Keep call_id links independent of item IDs.
		if !trusted && (item.ID != "" || item.Encrypted != nil) {
			switch item.Type {
			case "agent_message":
				if !linked || len(item.Content) == 0 || item.Content[0] != '[' {
					return reject("agent_message 缺少可用的关联对话内容")
				}
			case "message":
				if len(item.Content) == 0 || string(item.Content) == "null" {
					return reject("message 缺少 content")
				}
			case "function_call", "function_call_output", "custom_tool_call", "custom_tool_call_output":
			default:
				if item.ID != "" {
					return reject("含无法移交的条目 id")
				}
			}
		}
		v, err = cleanItem(v, trusted, knownID)
		if err != nil {
			return err
		}
		if err := writeItem(v); err != nil {
			return err
		}
	}
	if replay.search.pending != "" || replay.search.needsTask {
		return replay.search.missing()
	}
	if len(calls) > 0 {
		if linked {
			return &replayProblem{"tool_history_invalid", -1}
		}
		return fmt.Errorf("%w，input 中有 %d 个工具调用缺少对应结果", errState, len(calls))
	}
	if missingContext != nil && !hasUserMessage {
		return missingContext
	}
	if droppedSearch >= 0 && !hasUserMessage {
		return fmt.Errorf("%w，input[%d] web_search_call 缺少可回放的用户消息", errState, droppedSearch)
	}
	if droppedReasoning && !hasUserMessage {
		return fmt.Errorf("%w，input 含加密推理但缺少用户消息", errState)
	}
	if _, err := d.ReadToken(); err != nil {
		return errJSON
	}
	return out.WriteByte(']')
}

// Responses can strip these fields; linked Images must reject them because
// their original (possibly compressed) body is forwarded unchanged.
func privateItemField(lower string) bool {
	switch lower {
	case "internal_chat_message_metadata_passthrough", "authorization", "cookie", "chatgpt_account_id", "account_id":
		return true
	}
	return false
}

func cleanItem(v []byte, trusted, knownID bool) ([]byte, error) {
	return mapObject(v, func(key string, value []byte) ([]byte, error) {
		lower := strings.ToLower(key)
		if privateItemField(lower) {
			return nil, nil
		}
		switch lower {
		case "type", "id", "encrypted_content", "encrypted_function_args", "content", "output", "file_id", "call_id":
			if key != lower {
				return nil, errJSON
			}
		}
		if key == "id" && (!trusted || !knownID) || key == "encrypted_content" && !trusted {
			return nil, nil
		}
		return value, nil
	})
}

func hasMessageContent(content json.RawMessage) bool {
	if len(content) == 0 {
		return false
	}
	switch content[0] {
	case '"':
		var text string
		return json.Unmarshal(content, &text) == nil && strings.TrimSpace(text) != ""
	case '[':
		var parts []struct {
			Type  string `json:"type"`
			Text  string `json:"text"`
			Image string `json:"image_url"`
			Audio string `json:"audio_url"`
		}
		if json.Unmarshal(content, &parts) != nil {
			return false
		}
		for _, part := range parts {
			if (part.Type == "input_text" && strings.TrimSpace(part.Text) != "") ||
				(part.Type == "input_image" && strings.TrimSpace(part.Image) != "") ||
				(part.Type == "input_audio" && strings.TrimSpace(part.Audio) != "") {
				return true
			}
		}
	}
	return false
}

// An encrypted message can be replayed only when every part is visible text.
func hasAssistantText(content json.RawMessage) bool {
	if len(content) > 0 && content[0] == '"' {
		return hasMessageContent(content)
	}
	var parts []struct{ Type, Text string }
	if json.Unmarshal(content, &parts) != nil || len(parts) == 0 {
		return false
	}
	for _, part := range parts {
		if part.Type != "output_text" || strings.TrimSpace(part.Text) == "" {
			return false
		}
	}
	return true
}

// Only protocol-level identifiers are rewritten. A tool argument, generated
// code, or user text that happens to say "model" must not change.
func restoreModel(data []byte, slug string) []byte {
	if !bytes.Contains(data, []byte("model")) && !bytes.Contains(data, []byte("\\u")) {
		return data
	}
	model := func(k string, v []byte) ([]byte, error) {
		if k == "model" && v[0] == '"' {
			return json.Marshal(slug)
		}
		return v, nil
	}
	b, err := mapObject(data, func(k string, v []byte) ([]byte, error) {
		if k == "response" && v[0] == '{' {
			return mapObject(v, model)
		}
		return model(k, v)
	})
	if err != nil {
		return data
	}
	return b
}
