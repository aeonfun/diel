package omp

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
)

// A 429 or 503 storm used to keep omp retrying until --max-time, and since an
// attempt's --max-time is all that is left of the run's one shared deadline,
// nothing was left for the cascade to try another provider. When the runner
// has somewhere to cascade it sets Request.RetryCap: a retry saga on a rate
// limit or an unavailable provider that stays open longer than that is ended
// here, and the attempt fails as that provider failure (Classify reads the
// "while retrying" error), with the rest of the budget left for the next
// provider.

// retryCapPrefix starts the error of an attempt ended by RetryCap. It holds
// "retry cancelled", which Classify reads with the retried error.
const retryCapPrefix = "retry cancelled by aeon"

// sustainedRetryDelay is a provider-requested retry wait long enough to mean
// a real rate limit (a Retry-After), not a blip: one such retry is a
// sustained pattern on its own.
const sustainedRetryDelay = 60 * time.Second

// RetryCapFor is the retry cap for an attempt with maxTime left: a third of
// it, at least 30s, so the cascade still has two thirds. 0 (no cap) when the
// attempt has no time bound.
func RetryCapFor(maxTime time.Duration) time.Duration {
	if maxTime <= 0 {
		return 0
	}
	return max(maxTime/3, 30*time.Second)
}

// retryWatch is a stdout writer that ends the attempt (stop) once a retry
// saga on a rate limit or unavailable provider has been open for cap.
type retryWatch struct {
	mu       sync.Mutex
	cap      time.Duration
	stop     func()
	line     []byte
	openAt   time.Time
	attempts int
	lastErr  string
	timer    *time.Timer
	tripped  string
}

func newRetryWatch(limit time.Duration, stop func()) *retryWatch {
	return &retryWatch{cap: limit, stop: stop}
}

func (w *retryWatch) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.line = append(w.line, p...)
	for {
		i := bytes.IndexByte(w.line, '\n')
		if i < 0 {
			break
		}
		w.event(bytes.TrimSpace(w.line[:i]))
		w.line = w.line[i+1:]
	}
	return len(p), nil
}

func (w *retryWatch) event(line []byte) {
	if !bytes.Contains(line, []byte("auto_retry_")) {
		return
	}
	var ev struct {
		Type         string `json:"type"`
		Success      bool   `json:"success"`
		ErrorMessage string `json:"errorMessage"`
	}
	if json.Unmarshal(line, &ev) != nil {
		return
	}
	switch ev.Type {
	case "auto_retry_start":
		c := Family(Classify(errors.New(ev.ErrorMessage)))
		if c != ClassRateLimited && c != ClassUnavailable {
			return
		}
		w.attempts++
		w.lastErr = strings.TrimSpace(ev.ErrorMessage)
		if w.timer == nil && w.tripped == "" {
			w.openAt = time.Now()
			w.timer = time.AfterFunc(w.cap, w.trip)
		}
	case "auto_retry_end":
		if w.timer != nil {
			w.timer.Stop()
			w.timer = nil
		}
		w.attempts = 0
	}
}

func (w *retryWatch) trip() {
	w.mu.Lock()
	if w.timer == nil || w.tripped != "" {
		w.mu.Unlock()
		return
	}
	w.tripped = fmt.Sprintf("%s after %d retr%s over %s, to leave the rest of the run's time for the cascade (while retrying: %s)",
		retryCapPrefix, w.attempts, map[bool]string{true: "y", false: "ies"}[w.attempts == 1], time.Since(w.openAt).Round(time.Second), w.lastErr)
	w.mu.Unlock()
	w.stop()
}

// result is the error the attempt ends with, or "" when the cap never fired.
func (w *retryWatch) result() string {
	if w == nil {
		return ""
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.timer != nil {
		w.timer.Stop()
	}
	return w.tripped
}
