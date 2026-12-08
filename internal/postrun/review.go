package postrun

import (
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"path/filepath"
	"slices"
	"strings"
)

// validateIndependentReview checks every coverage manifest this run wrote.
// It runs only for a run that completed, and the skill's required_tool_work
// already proved a hunter batch ran, so the run claims a real audit: it must
// have written a manifest, and each one must name who hunted and who verified.
// A manifest that records either as a self-review, or leaves either out, is a
// degraded pass written up as a complete one. Fail closed: a skip never gets
// here (a declared skip fails the requirement and is not checked), so nothing
// legitimate is lost by refusing a manifest that does not say.
func validateIndependentReview(ctx Context) error {
	var manifests []string
	for _, rel := range ctx.Changed {
		if isCoverageManifest(rel, ctx.RunID) {
			manifests = append(manifests, rel)
		}
	}
	if len(manifests) == 0 {
		return errors.New("the run wrote no coverage manifest; an audit records one naming its hunters and verifier")
	}
	slices.Sort(manifests)
	for _, rel := range manifests {
		var m struct {
			Hunters  json.RawMessage `json:"hunters"`
			Verifier json.RawMessage `json:"verifier"`
		}
		if err := readJSON(filepath.Join(ctx.Workspace, filepath.FromSlash(rel)), &m, false); err != nil {
			return fmt.Errorf("coverage %s: %w", rel, err)
		}
		for _, f := range []struct {
			name string
			raw  json.RawMessage
		}{{"hunters", m.Hunters}, {"verifier", m.Verifier}} {
			if err := reviewedBy(f.name, f.raw); err != nil {
				return fmt.Errorf("coverage %s: %w", rel, err)
			}
		}
	}
	return nil
}

// reviewedBy accepts a non-empty reviewer name that is not a self-review.
func reviewedBy(field string, raw json.RawMessage) error {
	var who string
	if json.Unmarshal(raw, &who) != nil || strings.TrimSpace(who) == "" {
		return fmt.Errorf(`missing %s: record "task"`, field)
	}
	if strings.Contains(strings.ToLower(who), "self") {
		return fmt.Errorf("records %s %q: a self-review is not an independent audit; use task sub-agents or stop with an error", field, who)
	}
	return nil
}

// isCoverageManifest reports whether a written path is a coverage manifest:
// a file directly under memory/coverage/, or the one a local or fixture audit
// keeps in its skill's scratch dir. Nothing else in scratch counts, so a
// coverage.json inside a copied target tree is never mistaken for one.
func isCoverageManifest(rel, runID string) bool {
	if dir, file := path.Split(rel); dir == "memory/coverage/" && strings.HasSuffix(file, ".json") {
		return true
	}
	if ok, _ := path.Match("output/*/scratch/coverage.json", rel); ok {
		return true
	}
	// New local audits keep evidence per run; the legacy path remains valid
	// while installed skills update.
	parts := strings.Split(rel, "/")
	return len(parts) == 5 && parts[0] == "output" && parts[1] != "" &&
		parts[2] == "scratch" && parts[3] == runID &&
		parts[4] == "coverage.json"
}
