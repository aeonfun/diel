package omp

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"net/url"
	"sort"
	"strconv"
	"strings"
)

// Redacted is the marker that replaces a masked credential.
const Redacted = "[REDACTED]"

// minPartial is the shortest run of a credential's leading or trailing bytes
// that is masked when it sits at the edge of a string. omp streams tool output
// and model text in pieces, so a trace line can hold a credential cut short at
// either end; anything shorter than this is mostly a public key prefix
// ("sk-or-v1") and carries almost none of the secret.
const minPartial = 8

// RedactString masks every whole occurrence of each value in s, in its raw
// form and in the encoded forms a value takes when a tool or the model passes
// it on: JSON-string escaped, URL escaped, and base64 at each byte alignment.
// Values come from SecretValues, which drops anything shorter than 8 bytes
// (4 for a skill-declared secret), so this cannot blank short ordinary text.
// A value printed in pieces is masked too (redactPieces), and so is any
// credential with a well-known token shape (RedactKnownTokens), injected or
// not: a token a skill fetched from a page would otherwise reach the result,
// the notification and the trace in the clear.
func RedactString(vals []string, s string) string {
	if s == "" {
		return s
	}
	if len(vals) > 0 {
		s = redactPieces(redactForms(secretForms(vals), s), vals)
	}
	return RedactKnownTokens(s)
}

func redactForms(forms []string, s string) string {
	for _, f := range forms {
		s = strings.ReplaceAll(s, f, Redacted)
	}
	return s
}

// streamRedactor masks credentials across text-event boundaries. It emits
// ordinary text immediately, but holds a suffix while that suffix could still
// grow into one of the credential forms on the next event.
type streamRedactor struct {
	forms   []string
	pending string
}

func newStreamRedactor(vals []string) *streamRedactor {
	return &streamRedactor{forms: secretForms(vals)}
}

// setValues replaces the credential set, keeping any held suffix so a value
// split across events is still caught.
func (r *streamRedactor) setValues(vals []string) { r.forms = secretForms(vals) }

func (r *streamRedactor) Push(s string) string {
	r.pending += s
	return r.drain(false)
}

func (r *streamRedactor) Flush() string { return r.drain(true) }

func (r *streamRedactor) drain(final bool) string {
	var out strings.Builder
	for r.pending != "" {
		matched := false
		for _, form := range r.forms {
			if strings.HasPrefix(r.pending, form) {
				out.WriteString(Redacted)
				r.pending = r.pending[len(form):]
				matched = true
				break
			}
		}
		if matched {
			continue
		}
		possible := false
		for _, form := range r.forms {
			if strings.HasPrefix(form, r.pending) {
				possible = true
				break
			}
		}
		if possible && !final {
			break
		}
		if possible && len(r.pending) >= minPartial {
			out.WriteString(Redacted)
			r.pending = ""
			break
		}
		out.WriteByte(r.pending[0])
		r.pending = r.pending[1:]
	}
	// Known token shapes are masked within what is emitted; one split across
	// two text events is not (the trace and the result are, whole).
	return RedactKnownTokens(out.String())
}

// RedactJSONL masks the injected credentials in omp's --mode json stream before
// any of it is kept. A bash tool that prints the environment puts a credential
// in several events at once (tool_execution_update, tool_execution_end, the
// tool-result message_start and message_end, turn_end, agent_end), so every
// string in every event is masked, including a credential cut short at the
// start or end of a string (a streamed partial result). Model text, thinking
// and tool-call arguments arrive as message_update deltas of a few characters
// each, so no single line holds the credential: those deltas are joined per
// content block, and each delta that overlaps a credential in the joined text
// is masked. Only lines that change are re-encoded; the rest stay byte for
// byte as omp wrote them.
func RedactJSONL(vals []string, raw []byte) []byte {
	if len(raw) == 0 {
		return raw
	}
	forms := secretForms(vals)
	var edges []string
	for _, v := range vals {
		if len(v) > minPartial {
			edges = append(edges, v)
		}
	}
	lines := bytes.SplitAfter(raw, []byte("\n"))
	type parsed struct {
		ev      any
		changed bool
	}
	events := make([]*parsed, len(lines))
	var deltas []deltaRef
	msgSeq := 0 // a new message restarts its content indexes
	for i, line := range lines {
		body := bytes.TrimRight(line, "\r\n")
		if len(bytes.TrimSpace(body)) == 0 {
			continue
		}
		isUpdate := bytes.Contains(body, []byte(`"message_update"`))
		if !isUpdate && !bytes.Contains(body, []byte(`"message_start"`)) && !mayHold(body, forms, edges) && !mayHoldKnownToken(string(body)) {
			continue
		}
		dec := json.NewDecoder(bytes.NewReader(body))
		dec.UseNumber()
		var ev any
		if dec.Decode(&ev) != nil {
			// Not an event (a stray diagnostic line): mask whole values only.
			lines[i] = []byte(RedactKnownTokens(redactForms(forms, string(line))))
			continue
		}
		events[i] = &parsed{ev: ev}
		m, _ := ev.(map[string]any)
		switch typ, _ := m["type"].(string); typ {
		case "message_start":
			msgSeq++
		case "message_update":
			ame, _ := m["assistantMessageEvent"].(map[string]any)
			kind, _ := ame["type"].(string)
			d, ok := ame["delta"].(string)
			if !ok || !strings.HasSuffix(kind, "_delta") {
				continue
			}
			key := strconv.Itoa(msgSeq) + "|" + strings.TrimSuffix(kind, "_delta") + "|" + jsonKey(ame["contentIndex"])
			deltas = append(deltas, deltaRef{line: i, ev: ame, text: d, key: key})
		}
	}

	// Mask credentials that only exist once the deltas are joined.
	for _, idx := range groupDeltas(deltas) {
		joined := make([]string, len(idx))
		for n, di := range idx {
			joined[n] = deltas[di].text
		}
		masks := overlapMasks(joined, forms, edges)
		for n, ranges := range masks {
			if len(ranges) == 0 {
				continue
			}
			d := &deltas[idx[n]]
			d.ev["delta"] = applyRanges(d.text, ranges)
			events[d.line].changed = true
		}
	}

	for i, p := range events {
		if p == nil {
			continue
		}
		var changed bool
		p.ev = walkStrings(p.ev, func(s string) string {
			r := RedactKnownTokens(redactPieces(redactEdges(redactForms(forms, s), edges), vals))
			if r != s {
				changed = true
			}
			return r
		})
		if !changed && !p.changed {
			continue
		}
		var buf bytes.Buffer
		enc := json.NewEncoder(&buf)
		enc.SetEscapeHTML(false)
		if enc.Encode(p.ev) != nil {
			lines[i] = []byte(RedactKnownTokens(redactForms(forms, string(lines[i]))))
			continue
		}
		out := bytes.TrimRight(buf.Bytes(), "\n")
		if bytes.HasSuffix(lines[i], []byte("\r\n")) {
			out = append(out, '\r', '\n')
		} else if bytes.HasSuffix(lines[i], []byte("\n")) {
			out = append(out, '\n')
		}
		lines[i] = out
	}
	return bytes.Join(lines, nil)
}

type deltaRef struct {
	line int
	ev   map[string]any
	text string
	key  string
}

// groupDeltas returns the delta indexes of each content block in stream order.
func groupDeltas(ds []deltaRef) map[string][]int {
	g := map[string][]int{}
	for i, d := range ds {
		g[d.key] = append(g[d.key], i)
	}
	return g
}

func jsonKey(v any) string {
	switch t := v.(type) {
	case json.Number:
		return t.String()
	case string:
		return t
	}
	return ""
}

// mayHold reports whether a line could contain any form of a credential, whole
// or cut at a string edge (which still carries its first or last minPartial
// bytes). Lines that cannot are left untouched without being decoded.
func mayHold(line []byte, forms, edges []string) bool {
	for _, f := range forms {
		if bytes.Contains(line, []byte(f)) {
			return true
		}
	}
	for _, v := range edges {
		if bytes.Contains(line, []byte(v[:minPartial])) || bytes.Contains(line, []byte(v[len(v)-minPartial:])) {
			return true
		}
	}
	return false
}

// overlapMasks finds each credential in the concatenation of parts and returns,
// per part, the byte ranges of that part the credential covers. A credential
// cut off at the end of the joined text (a stream stopped mid-value) counts.
func overlapMasks(parts []string, forms, edges []string) [][][2]int {
	var sb strings.Builder
	offs := make([]int, len(parts)+1)
	for i, p := range parts {
		offs[i] = sb.Len()
		sb.WriteString(p)
	}
	offs[len(parts)] = sb.Len()
	joined := sb.String()
	var hits [][2]int
	for _, f := range forms {
		for from := 0; ; {
			j := strings.Index(joined[from:], f)
			if j < 0 {
				break
			}
			hits = append(hits, [2]int{from + j, from + j + len(f)})
			from += j + len(f)
		}
	}
	for _, v := range edges {
		if n := trailingPrefix(joined, v); n > 0 {
			hits = append(hits, [2]int{len(joined) - n, len(joined)})
		}
	}
	hits = append(hits, knownTokenRanges(joined)...)
	out := make([][][2]int, len(parts))
	for _, h := range hits {
		for i := range parts {
			lo, hi := max(h[0], offs[i]), min(h[1], offs[i+1])
			if lo < hi {
				out[i] = append(out[i], [2]int{lo - offs[i], hi - offs[i]})
			}
		}
	}
	return out
}

// applyRanges replaces the given byte ranges of s with the marker, merging any
// that overlap or touch.
func applyRanges(s string, ranges [][2]int) string {
	sort.Slice(ranges, func(a, b int) bool { return ranges[a][0] < ranges[b][0] })
	var merged [][2]int
	for _, r := range ranges {
		if n := len(merged); n > 0 && r[0] <= merged[n-1][1] {
			merged[n-1][1] = max(merged[n-1][1], r[1])
			continue
		}
		merged = append(merged, r)
	}
	var sb strings.Builder
	pos := 0
	for _, r := range merged {
		sb.WriteString(s[pos:r[0]])
		sb.WriteString(Redacted)
		pos = r[1]
	}
	sb.WriteString(s[pos:])
	return sb.String()
}

// redactEdges masks a credential cut short at either end of s: s ending with
// the credential's first bytes, or starting with its last bytes.
func redactEdges(s string, edges []string) string {
	for _, v := range edges {
		if n := trailingPrefix(s, v); n > 0 {
			s = s[:len(s)-n] + Redacted
		}
		if n := leadingSuffix(s, v); n > 0 {
			s = Redacted + s[n:]
		}
	}
	return s
}

// trailingPrefix returns the length of the longest prefix of v, shorter than v
// and at least minPartial bytes, that s ends with; 0 when there is none.
func trailingPrefix(s, v string) int {
	start := max(0, len(s)-len(v)+1)
	for j := start; j <= len(s)-minPartial; j++ {
		if s[j] == v[0] && strings.HasPrefix(v, s[j:]) {
			return len(s) - j
		}
	}
	return 0
}

// leadingSuffix returns the length of the longest suffix of v, shorter than v
// and at least minPartial bytes, that s starts with; 0 when there is none.
func leadingSuffix(s, v string) int {
	for n := min(len(v)-1, len(s)); n >= minPartial; n-- {
		if s[n-1] == v[len(v)-1] && strings.HasSuffix(v, s[:n]) {
			return n
		}
	}
	return 0
}

// walkStrings rewrites every string in a decoded JSON value, keys excluded.
func walkStrings(v any, fn func(string) string) any {
	switch t := v.(type) {
	case string:
		return fn(t)
	case map[string]any:
		for k, x := range t {
			t[k] = walkStrings(x, fn)
		}
	case []any:
		for i, x := range t {
			t[i] = walkStrings(x, fn)
		}
	}
	return v
}

// secretForms expands each value into the spellings it can take in output,
// longest first so a longer encoding is masked before a raw substring of it.
func secretForms(vals []string) []string {
	seen := map[string]bool{}
	var out []string
	addMin := func(f string, min int) {
		if len(f) >= min && !seen[f] {
			seen[f] = true
			out = append(out, f)
		}
	}
	add := func(f string) { addMin(f, minPartial) }
	for _, v := range vals {
		if v == "" {
			continue
		}
		// Callers already dropped short values that are not declared secrets;
		// a short declared one keeps its raw form, and its encodings, like
		// every value's, only from minPartial bytes.
		addMin(v, MinDeclaredSecret)
		// JSON-string escaped, both as JavaScript's JSON.stringify writes it
		// (omp) and with Go's HTML escaping.
		var jb bytes.Buffer
		enc := json.NewEncoder(&jb)
		enc.SetEscapeHTML(false)
		if enc.Encode(v) == nil {
			j := strings.TrimSpace(jb.String())
			add(j[1 : len(j)-1])
		}
		if b, err := json.Marshal(v); err == nil {
			add(string(b[1 : len(b)-1]))
		}
		add(url.QueryEscape(v))
		add(url.PathEscape(v))
		// base64 of the value at each alignment inside a larger encoded blob
		// (an Authorization: Basic header, a data: URL): only the groups made
		// entirely of the value's bytes are stable, so match those.
		for k := 0; k < 3; k++ {
			b := append(make([]byte, k), v...)
			first, last := (k+2)/3, (k+len(v))/3
			if last <= first {
				continue
			}
			for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.URLEncoding} {
				e := enc.EncodeToString(b)
				add(e[4*first : 4*last])
			}
		}
	}
	sort.SliceStable(out, func(a, b int) bool { return len(out[a]) > len(out[b]) })
	return out
}
