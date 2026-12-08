package langfuse

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strconv"
	"strings"
	"time"
)

// Span is one OpenTelemetry span: a Langfuse observation. Attrs carry the
// langfuse.* and gen_ai.* keys Langfuse maps; values are string, int,
// float64, bool or []string.
type Span struct {
	TraceID  string
	SpanID   string
	ParentID string
	Name     string
	Start    time.Time
	End      time.Time
	Attrs    []Attr
	// Error, when set, marks the span failed with this message.
	Error string
}

// Attr is one span attribute.
type Attr struct {
	Key   string
	Value any
}

func (s *Span) set(key string, v any) {
	s.Attrs = append(s.Attrs, Attr{key, v})
}

// setText sets key to text when it is not empty, clipped to maxText.
func (s *Span) setText(key, text string) {
	if text != "" {
		s.set(key, clip(text))
	}
}

// setJSON sets key to v encoded as JSON, clipped to maxText. Nil sets nothing.
func (s *Span) setJSON(key string, v any) {
	if v == nil {
		return
	}
	var b strings.Builder
	enc := json.NewEncoder(&b)
	// Langfuse shows the text as written; HTML escaping would turn every <, >
	// and & in a prompt or a tool result into \u003c and the like.
	enc.SetEscapeHTML(false)
	if enc.Encode(v) != nil {
		return
	}
	s.set(key, clip(strings.TrimSuffix(b.String(), "\n")))
}

func (s Span) approxSize() int {
	n := 256 + len(s.Name)
	for _, a := range s.Attrs {
		n += len(a.Key) + 32
		if str, ok := a.Value.(string); ok {
			n += len(str)
		}
	}
	return n
}

// maxText bounds one text attribute. A tool that read a large file would
// otherwise put the whole file into the trace, once per turn that saw it.
const maxText = 64 << 10

func clip(s string) string {
	if len(s) <= maxText {
		return s
	}
	cut := maxText
	// Keep the cut on a UTF-8 boundary.
	for cut > 0 && s[cut]&0xC0 == 0x80 {
		cut--
	}
	return s[:cut] + "\n...[clipped " + strconv.Itoa(len(s)-cut) + " bytes]"
}

// TraceID is the trace id of a run: derived from the run id, so a re-send and
// a later score land on the same trace.
func TraceID(runID string) string {
	return hashHex("aeon/trace/"+runID, 16)
}

// spanID derives a span id from its trace and a path naming it within the
// trace ("root", "a1/g3", ...).
func spanID(traceID, path string) string {
	return hashHex(traceID+"/"+path, 8)
}

func hashHex(s string, n int) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:n])
}

// encodeOTLP renders spans as one OTLP/HTTP JSON ExportTraceServiceRequest.
func encodeOTLP(spans []Span, release string) ([]byte, error) {
	out := make([]map[string]any, 0, len(spans))
	for _, s := range spans {
		m := map[string]any{
			"traceId":           s.TraceID,
			"spanId":            s.SpanID,
			"name":              s.Name,
			"kind":              1, // internal
			"startTimeUnixNano": strconv.FormatInt(s.Start.UnixNano(), 10),
			"endTimeUnixNano":   strconv.FormatInt(s.End.UnixNano(), 10),
			"attributes":        attrsJSON(s.Attrs),
		}
		if s.ParentID != "" {
			m["parentSpanId"] = s.ParentID
		}
		if s.Error != "" {
			m["status"] = map[string]any{"code": 2, "message": clip(s.Error)}
		}
		out = append(out, m)
	}
	req := map[string]any{
		"resourceSpans": []any{map[string]any{
			"resource": map[string]any{"attributes": attrsJSON([]Attr{{"service.name", "aeon"}, {"service.version", release}})},
			"scopeSpans": []any{map[string]any{
				"scope": map[string]any{"name": "aeon", "version": release},
				"spans": out,
			}},
		}},
	}
	return json.Marshal(req)
}

func attrsJSON(attrs []Attr) []any {
	out := make([]any, 0, len(attrs))
	for _, a := range attrs {
		if v := anyValue(a.Value); v != nil {
			out = append(out, map[string]any{"key": a.Key, "value": v})
		}
	}
	return out
}

func anyValue(v any) map[string]any {
	switch x := v.(type) {
	case string:
		return map[string]any{"stringValue": x}
	case bool:
		return map[string]any{"boolValue": x}
	case int:
		return map[string]any{"intValue": strconv.Itoa(x)}
	case int64:
		return map[string]any{"intValue": strconv.FormatInt(x, 10)}
	case float64:
		return map[string]any{"doubleValue": x}
	case []string:
		vals := make([]any, 0, len(x))
		for _, s := range x {
			vals = append(vals, map[string]any{"stringValue": s})
		}
		return map[string]any{"arrayValue": map[string]any{"values": vals}}
	}
	return nil
}

// Score is one Langfuse score on a trace, as POST /api/public/scores takes
// it. ID is derived from the trace and name, so sending a score again (a
// changed reaction) updates it instead of adding a second one.
type Score struct {
	ID          string `json:"id"`
	TraceID     string `json:"traceId"`
	Name        string `json:"name"`
	Value       any    `json:"value"`
	DataType    string `json:"dataType"`
	Comment     string `json:"comment,omitempty"`
	Environment string `json:"environment,omitempty"`
}

func newScore(traceID, name string, value any, dataType, comment string) Score {
	return Score{
		ID:       hashHex(traceID+"/score/"+name, 16),
		TraceID:  traceID,
		Name:     name,
		Value:    value,
		DataType: dataType,
		Comment:  comment,
	}
}
