// Package nested carries a nested engine run's spend and trace back to the
// run that started it.
//
// A skill can start `aeon run` from its own shell in a throwaway
// sub-workspace: scanner-recall and injection-drill drive a scanner skill
// that way, because a nested run in the same workspace would deadlock on the run
// lock the skill already holds. That child's ledger is deleted with the
// sub-workspace, and its process never holds the Langfuse key (it is kept out
// of every skill env), so its cost reached neither the parent's record, the
// spend caps nor the trace.
//
// The parent's runner points EnvFile at a file in its own run dir. A nested
// run that sees it appends one Row there when it finishes, and copies its
// redacted omp streams beside it. The parent folds the rows into its usage,
// its live cost meter and its trace. No credential crosses: the child only
// writes what it spent and what it did.
package nested

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"sync"
	"syscall"
	"time"

	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/scope"
)

const (
	// EnvFile names the file a nested run reports to: the parent's
	// .aeon/<run-id>/nested.jsonl, as an absolute path.
	EnvFile = "AEON_PARENT_USAGE_FILE"
	// EnvMaxCost is the parent's max_run_cost_usd, when it has one. A nested
	// run never gets a larger budget than the run that started it.
	EnvMaxCost = "AEON_PARENT_MAX_RUN_COST_USD"
	// FileName is the report file in the parent's run dir.
	FileName = "nested.jsonl"
	// StreamDir holds the nested runs' omp streams, under the parent's run dir.
	StreamDir = "nested"
)

// Bounds on what a parent reads back. The file sits in the parent's run dir,
// which the parent's own skill can write too, so nothing in it is trusted to
// be small or well formed.
const (
	maxRows      = 64
	maxLine      = 1 << 20
	maxStream    = 32 << 20
	maxErrorText = 2000
)

// Attempt is one omp invocation of a nested run, with its redacted stream
// saved as Stream under StreamDir.
type Attempt struct {
	N        int       `json:"n"`
	Variant  string    `json:"variant,omitempty"`
	Provider string    `json:"provider,omitempty"`
	Model    string    `json:"model,omitempty"`
	Reason   string    `json:"reason,omitempty"`
	Start    time.Time `json:"start"`
	End      time.Time `json:"end"`
	Stream   string    `json:"stream,omitempty"`
}

// Row is one nested run's report: the summary kept on the parent's record,
// plus what its trace is built from.
type Row struct {
	ledger.NestedRun
	// Content is the nested skill's telemetry content level; the parent sends
	// the stricter of its own and this one.
	Content  string    `json:"content,omitempty"`
	Attempts []Attempt `json:"attempts,omitempty"`
}

// Rel is the report file of run runID, relative to its workspace.
func Rel(runID string) string {
	return filepath.Join(".aeon", runID, FileName)
}

var streamName = regexp.MustCompile(`^[A-Za-z0-9_.-]+\.a[0-9]+\.jsonl$`)

// StreamName is the file name attempt i (1-based) of nested run runID is
// saved under.
func StreamName(runID string, i int) string {
	return runID + ".a" + strconv.Itoa(i) + ".jsonl"
}

// Report appends row to the parent's report file and saves each stream (keyed
// by Attempt.Stream) beside it. file is the value of EnvFile. Neither the file
// nor the stream dir is followed through a link.
func Report(file string, row Row, streams map[string][]byte) error {
	if !filepath.IsAbs(file) || filepath.Base(file) != FileName {
		return errors.New("nested: report file must be an absolute path to " + FileName)
	}
	dir := filepath.Dir(file)
	for name, raw := range streams {
		if !streamName.MatchString(name) || len(raw) == 0 || len(raw) > maxStream {
			continue
		}
		if _, err := scope.WriteFileNoFollow(dir, filepath.Join(StreamDir, name), raw); err != nil {
			return err
		}
	}
	line, err := json.Marshal(row)
	if err != nil {
		return err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	f, err := root.OpenFile(FileName, os.O_WRONLY|os.O_APPEND|os.O_CREATE|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(append(line, '\n')); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// Read returns the nested runs run runID reported, in report order, one per
// nested run id (a repeated id keeps its last row). Values are clamped so a
// row cannot lower the parent's spend, and stream names that are not this
// package's own are dropped.
func Read(workspace, runID string) []Row {
	raw, _, err := scope.ReadFileNoFollow(workspace, Rel(runID))
	if err != nil {
		return nil
	}
	return parse(raw)
}

func parse(raw []byte) []Row {
	var rows []Row
	at := map[string]int{}
	sc := bufio.NewScanner(bytes.NewReader(raw))
	sc.Buffer(make([]byte, 0, 64<<10), maxLine)
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		var r Row
		if json.Unmarshal(line, &r) != nil || r.RunID == "" {
			continue
		}
		clean(&r)
		if i, ok := at[r.RunID]; ok {
			rows[i] = r
			continue
		}
		if len(rows) == maxRows {
			continue
		}
		at[r.RunID] = len(rows)
		rows = append(rows, r)
	}
	return rows
}

func clean(r *Row) {
	u := &r.Usage
	u.InputTokens = max(u.InputTokens, 0)
	u.OutputTokens = max(u.OutputTokens, 0)
	u.CacheRead = max(u.CacheRead, 0)
	u.CacheCreate = max(u.CacheCreate, 0)
	u.CostUSD = max(u.CostUSD, 0)
	r.BilledUSD = r.Billed()
	if len(r.Error) > maxErrorText {
		r.Error = string(bytes.ToValidUTF8([]byte(r.Error[:maxErrorText]), nil))
	}
	if r.End.Before(r.Start) {
		r.End = r.Start
	}
	for i := range r.Attempts {
		if !streamName.MatchString(r.Attempts[i].Stream) {
			r.Attempts[i].Stream = ""
		}
	}
}

// Stream returns a nested run's saved omp stream, nil when it is missing, too
// large, or not a name Report writes.
func Stream(workspace, runID, name string) []byte {
	if !streamName.MatchString(name) {
		return nil
	}
	raw, info, err := scope.ReadFileNoFollow(workspace, filepath.Join(".aeon", runID, StreamDir, name))
	if err != nil || info.Size() > maxStream {
		return nil
	}
	return raw
}

// Runs is the record summary of rows.
func Runs(rows []Row) []ledger.NestedRun {
	out := make([]ledger.NestedRun, 0, len(rows))
	for _, r := range rows {
		out = append(out, r.NestedRun)
	}
	return out
}

// Cost is what rows spent, at list price.
func Cost(rows []Row) float64 {
	var c float64
	for _, r := range rows {
		c += r.Usage.CostUSD
	}
	return c
}

// Meter returns what the nested runs of run runID have spent so far, for the
// live cost meter. It rereads the report file only when it grew, and only up
// to its last complete line, so it is cheap to call on every event.
func Meter(workspace, runID string) func() float64 {
	var mu sync.Mutex
	var size int64 = -1
	var cost float64
	rel := Rel(runID)
	return func() float64 {
		mu.Lock()
		defer mu.Unlock()
		info, err := os.Lstat(filepath.Join(workspace, rel))
		if err != nil || !info.Mode().IsRegular() {
			return cost
		}
		if info.Size() == size {
			return cost
		}
		raw, _, err := scope.ReadFileNoFollow(workspace, rel)
		if err != nil {
			return cost
		}
		if i := bytes.LastIndexByte(raw, '\n'); i >= 0 {
			raw = raw[:i+1]
		} else {
			raw = nil
		}
		cost = Cost(parse(raw))
		size = int64(len(raw))
		return cost
	}
}
