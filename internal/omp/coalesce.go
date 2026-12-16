package omp

import (
	"bytes"
	"encoding/json"
	"io"
	"sort"
)

// updateKeepEvery is how many tool_execution_update events of one call are
// kept in the stored stream: the first, then every this many, then the last one
// before the call ends.
const updateKeepEvery = 20

// updateCoalescer thins the stored copy of omp's stream. A parallel task call
// makes omp emit a full progress snapshot (the delegated prompt and the state
// of every subtask) on every change, thousands per call at tens of kilobytes
// each, and the file, the parsed result and the scorer's trace all come from
// that one copy. It sits in front of the stored copy only: the cost meter and
// the process-group tracker are fed the whole stream and are unaffected.
//
// The thinning counts lines, not time, so the live file and the final stream
// agree. The last update of a call is held back and written just before the
// call's tool_execution_end, so the latest progress is never lost. A call that
// never ends has its held update written before agent_end, or on Close when
// omp is killed first.
type updateCoalescer struct {
	dst     io.Writer
	partial []byte
	seen    map[string]int
	held    map[string][]byte
}

func newUpdateCoalescer(dst io.Writer) *updateCoalescer {
	return &updateCoalescer{dst: dst, seen: map[string]int{}, held: map[string][]byte{}}
}

func (c *updateCoalescer) Write(p []byte) (int, error) {
	c.partial = append(c.partial, p...)
	for {
		i := bytes.IndexByte(c.partial, '\n')
		if i < 0 {
			break
		}
		line := append([]byte(nil), c.partial[:i+1]...)
		c.partial = c.partial[i+1:]
		if err := c.line(line); err != nil {
			return len(p), err
		}
	}
	return len(p), nil
}

func (c *updateCoalescer) line(l []byte) error {
	switch lineType(l) {
	case "tool_execution_update":
		id := toolCallID(l)
		if id == "" {
			return c.put(l)
		}
		n := c.seen[id]
		c.seen[id] = n + 1
		if n%updateKeepEvery == 0 {
			delete(c.held, id)
			return c.put(l)
		}
		c.held[id] = l
		return nil
	case "tool_execution_end":
		if id := toolCallID(l); id != "" {
			delete(c.seen, id)
			if h, ok := c.held[id]; ok {
				delete(c.held, id)
				if err := c.put(h); err != nil {
					return err
				}
			}
		}
	case "agent_end":
		// Updates of calls that never ended still precede the end of the run.
		if err := c.flushHeld(); err != nil {
			return err
		}
	}
	return c.put(l)
}

// flushHeld writes every held update, ordered by call id so the stream does
// not depend on map order.
func (c *updateCoalescer) flushHeld() error {
	ids := make([]string, 0, len(c.held))
	for id := range c.held {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		if err := c.put(c.held[id]); err != nil {
			return err
		}
		delete(c.held, id)
	}
	return nil
}

func (c *updateCoalescer) put(l []byte) error {
	_, err := c.dst.Write(l)
	return err
}

// Close writes what is still held back and any unterminated final line.
func (c *updateCoalescer) Close() error {
	if err := c.flushHeld(); err != nil {
		return err
	}
	if len(c.partial) > 0 {
		err := c.put(c.partial)
		c.partial = nil
		return err
	}
	return nil
}

// toolCallID reads an event's top-level toolCallId, never one nested in its
// args or partialResult (a delegated prompt can quote an event). It walks the
// top-level keys in order and stops at toolCallId; omp writes it right after
// type, before args and partialResult, so the tens of kilobytes after it are
// not read. A line in another order still parses, only slower.
func toolCallID(l []byte) string {
	dec := json.NewDecoder(bytes.NewReader(l))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return ""
	}
	for dec.More() {
		t, err := dec.Token()
		if err != nil {
			return ""
		}
		if t == "toolCallId" {
			var id string
			if dec.Decode(&id) != nil {
				return ""
			}
			return id
		}
		var skip json.RawMessage
		if dec.Decode(&skip) != nil {
			return ""
		}
	}
	return ""
}
