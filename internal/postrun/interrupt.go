package postrun

import (
	"bytes"
	"encoding/json"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
)

// CoverageInterrupted is the status a failed run's coverage manifest gets in
// place of the "in-progress" it was left at.
const CoverageInterrupted = "interrupted"

// Rewrite is a file the engine rewrites after a run: From is what the run
// left, To what replaces it.
type Rewrite struct {
	Path     string
	From, To []byte
}

// InterruptCoverage finds the coverage manifests a failed or timed-out run
// wrote and left "in-progress", and returns each rewritten with status
// "interrupted" and coverage_confidence "partial" (a "low" stays low), so the
// next run continues the cut-off pass instead of reading it as still running.
// It also sets "skill" to ctx.Skill when that is known: a scanner skill and
// sc-audit share memory/coverage/, and a scanner continues only its own
// passes, so an sc-audit manifest cut off before it named its owner (or by an
// installed copy that predates the field) must not read as a scanner pass
// to resume. Every other field is kept. It runs for a scanner skill and
// sc-audit alike (see failedRunState), once per run. It only reads; the caller writes
// each rewrite.
func InterruptCoverage(names []string, ctx Context) []Rewrite {
	if !slices.ContainsFunc(names, failedRunState) {
		return nil
	}
	var out []Rewrite
	for _, rel := range ctx.Changed {
		if dir, _ := path.Split(rel); dir != "memory/coverage/" || !strings.HasSuffix(rel, ".json") {
			continue
		}
		b, err := os.ReadFile(filepath.Join(ctx.Workspace, filepath.FromSlash(rel)))
		if err != nil {
			continue
		}
		var m map[string]json.RawMessage
		if json.Unmarshal(b, &m) != nil {
			continue
		}
		var runID, status, confidence string
		_ = json.Unmarshal(m["run_id"], &runID)
		_ = json.Unmarshal(m["status"], &status)
		_ = json.Unmarshal(m["coverage_confidence"], &confidence)
		if ctx.RunID == "" || runID != ctx.RunID || status != "in-progress" {
			continue
		}
		m["status"] = json.RawMessage(`"` + CoverageInterrupted + `"`)
		if confidence != "low" {
			m["coverage_confidence"] = json.RawMessage(`"partial"`)
		}
		if ctx.Skill != "" {
			owner, _ := json.Marshal(ctx.Skill) // a string always encodes
			m["skill"] = owner
		}
		var buf bytes.Buffer
		enc := json.NewEncoder(&buf)
		enc.SetEscapeHTML(false)
		enc.SetIndent("", "  ")
		if enc.Encode(m) != nil {
			continue
		}
		out = append(out, Rewrite{Path: rel, From: b, To: buf.Bytes()})
	}
	return out
}
