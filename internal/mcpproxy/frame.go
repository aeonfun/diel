package mcpproxy

import (
	"bytes"
	"encoding/json"
	"strings"
)

// Envelope is one client JSON-RPC message as the proxies gate it.
type Envelope struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
}

// DecodeEnvelope reads one client line as a single JSON-RPC message. ok is false
// for anything else (a batch array, a scalar, invalid JSON, a non-string
// method). Keys are matched exactly, and a case variant of one ("METHOD") is
// refused: encoding/json matches keys case-insensitively, so a line carrying
// both could be gated as one method and run by a backend as another.
func DecodeEnvelope(line []byte) (Envelope, bool) {
	var m map[string]json.RawMessage
	if json.Unmarshal(bytes.TrimSpace(line), &m) != nil || m == nil || caseVariant(m, "id", "method", "params") {
		return Envelope{}, false
	}
	env := Envelope{ID: m["id"], Params: m["params"]}
	if raw, ok := m["method"]; ok && json.Unmarshal(raw, &env.Method) != nil {
		return Envelope{}, false
	}
	return env, true
}

// DecodeCallParams reads a tools/call's name and arguments by their exact keys,
// for the same reason as DecodeEnvelope. ok is false when params is not an
// object, name is not a string, or either key comes with a case variant.
func DecodeCallParams(params json.RawMessage) (name string, args json.RawMessage, ok bool) {
	var m map[string]json.RawMessage
	if json.Unmarshal(params, &m) != nil || m == nil || caseVariant(m, "name", "arguments") {
		return "", nil, false
	}
	if raw, has := m["name"]; has && json.Unmarshal(raw, &name) != nil {
		return "", nil, false
	}
	return name, m["arguments"], true
}

// caseVariant reports whether m has a key that differs from one of keys only in
// case ("Method" beside or instead of "method").
func caseVariant(m map[string]json.RawMessage, keys ...string) bool {
	for k := range m {
		for _, want := range keys {
			if k != want && strings.EqualFold(k, want) {
				return true
			}
		}
	}
	return false
}

// RPCError renders a JSON-RPC error response. A nil id is sent as null, the id
// JSON-RPC prescribes when the request's own id cannot be read.
func RPCError(id json.RawMessage, code int, msg string) []byte {
	if len(id) == 0 {
		id = json.RawMessage("null")
	}
	b, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id,
		"error": map[string]any{"code": code, "message": msg}})
	if err != nil {
		return []byte("\n")
	}
	return append(b, '\n')
}

// ToolError renders a JSON-RPC response carrying an MCP tool error, so omp
// surfaces a block to the model as a failed tool result rather than a protocol
// error that would abort the run.
func ToolError(id json.RawMessage, msg string) []byte {
	b, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"result": map[string]any{
			"content": []map[string]any{{"type": "text", "text": msg}},
			"isError": true,
		},
	})
	if err != nil {
		return []byte("\n")
	}
	return append(b, '\n')
}
