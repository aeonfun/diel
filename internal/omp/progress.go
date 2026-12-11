package omp

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"
	"unicode"
)

// progressWidth bounds a rendered progress line. A label is masked before it is
// cut (short), so the cut can never expose the start of a credential the mask
// already replaced.
const progressWidth = 120

// progressStatusEvery bounds how often the elapsed/cost status line is written;
// the first emitted line always carries one. A var so tests can change it.
var progressStatusEvery = 15 * time.Second

// progressRenderer turns omp's raw --mode json stdout into a compact, live
// activity view on an auxiliary sink (diel run writes it to os.Stderr) so a
// run that prints nothing until it finishes is no longer a black box. It sits on
// the raw side of the stdout fan-out, before newUpdateCoalescer thins repeated
// progress snapshots, so it de-dups for display itself: one line per tool call
// (by call id) and the first line of each new assistant message.
//
// Secret safety: every line is masked with the run's env-derived redaction set
// (RedactionValues, read once when the run starts) before it is written. The
// final on-disk trace is redacted again at run end against the vault and any
// token omp rotated mid-run (see Exec.Run), so the live view can trail that
// trace on a credential the vault learned late; it never shows more than the
// start-of-run set would mask.
type progressRenderer struct {
	sink    io.Writer
	secrets []string
	cost    func() float64 // nil when no meter is wired (the status line is then omitted)
	start   time.Time

	buf      []byte
	tools    map[string]bool
	lastText string
	lastStat time.Time
}

func newProgressRenderer(sink io.Writer, secrets []string, cost func() float64) *progressRenderer {
	return &progressRenderer{sink: sink, secrets: secrets, cost: cost, start: time.Now()}
}

// Write never fails: it sits in the stdout MultiWriter beside the coalescer and
// the meter, and an error here would stop the copy for all of them.
func (r *progressRenderer) Write(p []byte) (int, error) {
	r.buf = append(r.buf, p...)
	for {
		i := bytes.IndexByte(r.buf, '\n')
		if i < 0 {
			break
		}
		line := bytes.TrimSpace(r.buf[:i])
		r.buf = r.buf[i+1:]
		if len(line) > 0 {
			r.line(line)
		}
	}
	return len(p), nil
}

func (r *progressRenderer) line(l []byte) {
	// Every event, the dropped tool_execution_update snapshots included, may
	// refresh the throttled status line, so a long silent tool call still shows
	// its elapsed time and spend.
	r.status()
	typ := lineType(l)
	switch typ {
	case "tool_execution_start", "message_end", "turn_end", "error", "auto_retry_end":
	default:
		return
	}
	var ev map[string]any
	if json.Unmarshal(l, &ev) != nil {
		return
	}
	switch typ {
	case "tool_execution_start":
		id, _ := ev["toolCallId"].(string)
		if id != "" && r.tools[id] {
			return
		}
		label := toolLabel(ev)
		if label == "" {
			return
		}
		if id != "" {
			if r.tools == nil {
				r.tools = map[string]bool{}
			}
			r.tools[id] = true
		}
		r.emit("· " + r.short(label))
	case "message_end", "turn_end":
		msg, _ := ev["message"].(map[string]any)
		if roleOf(msg) != "assistant" {
			return
		}
		first := firstLine(messageText(msg))
		if first == "" || first == r.lastText {
			return
		}
		r.lastText = first
		r.emit(r.short(first))
	case "error", "auto_retry_end":
		if m := errorEventText(ev); m != "" {
			r.emit("! " + r.short(m))
		}
	}
}

// short drops terminal control and format characters from s, masks it with the
// env-derived set, collapses its whitespace to one line, then cuts it to
// progressWidth on a rune boundary. The text is model-controlled (narration,
// tool args from a possibly hostile repo), so an escape sequence must never
// reach the operator's terminal. Stripping runs before masking so a character
// slipped inside a credential cannot hide it from the mask; masking runs before
// the cut so a cut cannot leave a credential prefix the mask no longer matches.
func (r *progressRenderer) short(s string) string {
	masked := strings.Join(strings.Fields(RedactString(r.secrets, stripControl(s))), " ")
	if len(masked) <= progressWidth {
		return masked
	}
	return strings.ToValidUTF8(masked[:progressWidth], "") + "..."
}

// stripControl drops control and format runes (ESC, BEL, zero-width and bidi
// marks; the same class internal/outbound's hiddenChars flags on a card) and
// keeps whitespace for strings.Fields to collapse.
func stripControl(s string) string {
	return strings.Map(func(c rune) rune {
		if unicode.IsSpace(c) || !(unicode.IsControl(c) || unicode.Is(unicode.Cf, c)) {
			return c
		}
		return -1
	}, s)
}

func (r *progressRenderer) emit(s string) {
	_, _ = io.WriteString(r.sink, s+"\n")
}

// status writes an "[elapsed · $cost]" line on an event, at most once per
// progressStatusEvery and always on the first, so it precedes the first
// rendered line. It is omitted when no cost source is wired.
func (r *progressRenderer) status() {
	if r.cost == nil {
		return
	}
	now := time.Now()
	if !r.lastStat.IsZero() && now.Sub(r.lastStat) < progressStatusEvery {
		return
	}
	r.lastStat = now
	elapsed := now.Sub(r.start).Round(time.Second)
	_, _ = io.WriteString(r.sink, fmt.Sprintf("  [%s · $%.2f]\n", elapsed, r.cost()))
}
