package omp

import (
	"bytes"
	"os"
	"path/filepath"
	"time"
)

// liveTrace writes omp's --mode json stream to the run's omp.jsonl as it
// arrives, so `aeon logs --follow` (or any tail) can watch a run in flight
// instead of seeing nothing until omp exits (a long scan wrote 45MB at once).
//
// Every line goes through RedactJSONL before it touches the disk. A
// credential can be split across the message_update deltas of one message, and
// RedactJSONL only catches that when it sees the whole content block, so the
// lines of a message are held from its message_start to its message_end and
// redacted together. Everything else (tool execution events, turn and agent
// events) is redacted and written one line at a time. A stray delta outside a
// message holds the stream until the next message_start, so its block is never
// written in pieces. Exec.Run rewrites the file from the whole stream once omp
// exits, so the kept trace is exactly what a single pass produces.
type liveTrace struct {
	f        *os.File
	spec     EnvSpec
	secrets  []string
	refresh  time.Time
	partial  []byte
	held     [][]byte
	open     bool // inside a message_start .. message_end span
	straying bool // a delta arrived outside a message; hold until message_start
}

// traceMode keeps a run's transcript to its owner: redaction masks the
// credentials it knows, not every value a tool printed.
const traceMode = 0o600

// openLiveTrace creates (truncating) the trace file for one attempt, as the
// old write-at-exit did. It returns nil when the file cannot be opened: the
// live view is best effort, and the final write still reports nothing either.
func openLiveTrace(path string, spec EnvSpec) *liveTrace {
	if path == "" {
		return nil
	}
	_ = os.MkdirAll(filepath.Dir(path), 0o755)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, traceMode)
	if err != nil {
		return nil
	}
	_ = f.Chmod(traceMode)
	return &liveTrace{f: f, spec: spec, secrets: RedactionValues(os.Environ(), spec), refresh: time.Now()}
}

// Write never fails: it sits in the stdout MultiWriter beside the buffer the
// result is parsed from, and an error here would stop the copy for all of
// them.
func (w *liveTrace) Write(p []byte) (int, error) {
	if w == nil {
		return len(p), nil
	}
	w.partial = append(w.partial, p...)
	for {
		i := bytes.IndexByte(w.partial, '\n')
		if i < 0 {
			break
		}
		line := append([]byte(nil), w.partial[:i+1]...)
		w.partial = w.partial[i+1:]
		w.line(line)
	}
	return len(p), nil
}

func (w *liveTrace) line(l []byte) {
	switch lineType(l) {
	case "message_start":
		w.flush()
		w.open, w.straying = true, false
		w.held = append(w.held, l)
	case "message_end":
		w.held = append(w.held, l)
		if w.open && !w.straying {
			w.flush()
		}
		w.open = false
	case "message_update":
		if !w.open {
			w.straying = true
		}
		w.held = append(w.held, l)
	default:
		if w.open || w.straying {
			w.held = append(w.held, l)
			return
		}
		w.emit([][]byte{l})
	}
}

func (w *liveTrace) flush() {
	if len(w.held) > 0 {
		w.emit(w.held)
		w.held = nil
	}
}

func (w *liveTrace) emit(lines [][]byte) {
	// omp can refresh an OAuth token mid-run, so the set is re-read from the
	// vault as the run goes (cached on the database's stamp), as Stream does.
	if time.Since(w.refresh) >= refreshEvery {
		w.refresh = time.Now()
		w.secrets = unionValues(w.secrets, refreshRedactionValues(os.Environ(), w.spec))
	}
	_, _ = w.f.Write(RedactJSONL(w.secrets, bytes.Join(lines, nil)))
}

// Close writes whatever is still held and closes the file. It returns every
// value the live view masked, so the final rewrite masks a token omp rotated
// away mid-run too.
func (w *liveTrace) Close() []string {
	if w == nil {
		return nil
	}
	if len(w.partial) > 0 {
		w.held = append(w.held, w.partial)
		w.partial = nil
	}
	w.flush()
	_ = w.f.Close()
	return w.secrets
}

// lineType reads an event's type. omp writes it as the first key, so the
// prefix check settles almost every line without decoding it.
func lineType(l []byte) string {
	const pre = `{"type":"`
	if !bytes.HasPrefix(l, []byte(pre)) {
		return ""
	}
	rest := l[len(pre):]
	if i := bytes.IndexByte(rest, '"'); i > 0 {
		return string(rest[:i])
	}
	return ""
}

// writeTraceFile replaces the trace with its final content in one rename, so
// a reader following the live file never sees it truncated.
func writeTraceFile(path string, raw []byte) {
	_ = os.MkdirAll(filepath.Dir(path), 0o755)
	tmp, err := os.CreateTemp(filepath.Dir(path), ".omp.jsonl-*")
	if err != nil {
		_ = os.WriteFile(path, raw, traceMode)
		return
	}
	_, werr := tmp.Write(raw)
	cerr := tmp.Close()
	if werr != nil || cerr != nil || os.Chmod(tmp.Name(), traceMode) != nil || os.Rename(tmp.Name(), path) != nil {
		_ = os.Remove(tmp.Name())
		_ = os.WriteFile(path, raw, traceMode)
	}
}
