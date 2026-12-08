package cli

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/aeonfun/aeon-next/internal/checkpoint"
	"github.com/aeonfun/aeon-next/internal/evidence"
	"github.com/aeonfun/aeon-next/internal/gitpub"
	"github.com/aeonfun/aeon-next/internal/ledger"
)

const evidenceUsage = `usage: aeon evidence claim <scope> <claim.json> [--no-git]
       aeon evidence add <scope> <claim-id> <entry.json> [--no-git]
       aeon evidence list [scope]
       aeon evidence show <scope> <claim-id>`

// cmdEvidence records claims and the evidence for and against them. A claim's
// status is derived from its entries; no command sets one. Each entry names a
// run, and the model and provider recorded are the ones that run's ledger record
// says actually ran.
func cmdEvidence(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, evidenceUsage)
		return 2
	}
	sub := args[0]
	pos, set, err := splitArgs(args[1:], "--no-git")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		fmt.Fprintln(os.Stderr, evidenceUsage)
		return 2
	}
	want := map[string]int{"claim": 2, "add": 3, "list": -1, "show": 2}
	n, known := want[sub]
	if !known || (n >= 0 && len(pos) != n) || (n < 0 && len(pos) > 1) || (set["--no-git"] && (sub == "list" || sub == "show")) {
		fmt.Fprintln(os.Stderr, evidenceUsage)
		return 2
	}
	cfg, err := loadCfg()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	store := evidence.New(cfg.WorkspaceDir)
	switch sub {
	case "list":
		if len(pos) == 0 {
			return evidenceScopes(store)
		}
		return evidenceList(store, pos[0])
	case "show":
		return evidenceShow(store, pos[0], pos[1])
	}
	return underRunLock(cfg.WorkspaceDir, "evidence", 1, func() int {
		now := time.Now().UTC()
		f, err := store.Load(pos[0])
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		var msg, out string
		if sub == "claim" {
			msg, out, err = addClaim(f, pos[1])
		} else {
			msg, out, err = addEntry(cfg.WorkspaceDir, f, pos[1], pos[2], now)
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		if err := store.Save(f); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		fmt.Println(out)
		if set["--no-git"] {
			return 0
		}
		committed, err := (gitpub.Git{}).Commit(cfg.WorkspaceDir, []string{store.Rel(f.Scope)}, msg)
		if err != nil {
			fmt.Fprintln(os.Stderr, "commit:", err)
			return 1
		}
		if committed {
			fmt.Println("committed; run `aeon sync` so an Actions runner sees it")
		}
		return 0
	})
}

func decodeStrict(path string, v any) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	if _, err := dec.Token(); err != io.EOF {
		return fmt.Errorf("%s: more than one JSON value", path)
	}
	return nil
}

func addClaim(f *evidence.File, specPath string) (msg, out string, err error) {
	var c evidence.Claim
	if err := decodeStrict(specPath, &c); err != nil {
		return "", "", err
	}
	if len(c.Entries) > 0 {
		return "", "", fmt.Errorf("%s: a claim is created empty; add evidence with `evidence add`", specPath)
	}
	if f.Claim(c.ID) != nil {
		return "", "", fmt.Errorf("claim %s already exists in %s", c.ID, f.Scope)
	}
	f.Claims = append(f.Claims, c)
	if err := f.Validate(); err != nil {
		return "", "", err
	}
	return fmt.Sprintf("aeon: evidence %s claim %s", f.Scope, c.ID), fmt.Sprintf("claim %s recorded as hypothesis", c.ID), nil
}

// entrySpec is what a person or a skill supplies. Run, skill, model and provider
// are read from the ledger, not accepted here.
type entrySpec struct {
	Kind    evidence.Kind    `json:"kind"`
	Run     string           `json:"run"`
	Outcome evidence.Outcome `json:"outcome,omitempty"`
	Summary string           `json:"summary"`
	Refs    []string         `json:"refs,omitempty"`
}

func addEntry(workspace string, f *evidence.File, claimID, specPath string, now time.Time) (msg, out string, err error) {
	c := f.Claim(claimID)
	if c == nil {
		return "", "", fmt.Errorf("no claim %q in %s", claimID, f.Scope)
	}
	var sp entrySpec
	if err := decodeStrict(specPath, &sp); err != nil {
		return "", "", err
	}
	if !evidence.ValidKind(sp.Kind) {
		return "", "", fmt.Errorf("%q is not an entry kind", sp.Kind)
	}
	if !checkpoint.ValidRunID(sp.Run) {
		return "", "", fmt.Errorf("%q is not a run id", sp.Run)
	}
	rec, err := ledger.New(workspace).Load(sp.Run)
	if os.IsNotExist(err) {
		return "", "", fmt.Errorf("run %s has no record in this workspace", sp.Run)
	}
	if err != nil {
		return "", "", fmt.Errorf("run %s: %w", sp.Run, err)
	}
	if sp.Kind != evidence.Assertion && sp.Kind != evidence.UnverifiableKind {
		if rec.Status != ledger.StatusCompleted {
			return "", "", fmt.Errorf("run %s is %s: a %s needs a completed run", sp.Run, rec.Status, sp.Kind)
		}
		if raisesStatus(sp) && !rec.Succeeded() {
			return "", "", fmt.Errorf("run %s completed but its skill did not succeed: a %s that supports a claim needs a run that did", sp.Run, sp.Kind)
		}
	}
	hashes := map[string]string{}
	for _, ref := range sp.Refs {
		sum, err := checkRef(workspace, ref)
		if err != nil {
			return "", "", err
		}
		hashes[ref] = sum
	}
	e := evidence.Entry{
		Kind: sp.Kind, Run: sp.Run, Skill: rec.Skill, Model: rec.ActualModel, Provider: rec.Provider,
		Outcome: sp.Outcome, Summary: sp.Summary, Refs: sp.Refs, RefSHA256: nilIfEmpty(hashes), At: now,
	}
	before := c.Derive()
	if err := c.Add(e); err != nil {
		return "", "", err
	}
	after := c.Derive()
	if e.Model == "" {
		fmt.Fprintf(os.Stderr, "note: run %s recorded no model, so it counts as no independent evidence\n", sp.Run)
	}
	out = fmt.Sprintf("%s %s added to %s from %s (%s): %s", e.Kind, sp.Run, claimID, e.Skill, orUnknown(e.Model), after)
	if after != before {
		out += fmt.Sprintf(" (was %s)", before)
	}
	return fmt.Sprintf("aeon: evidence %s %s %s", f.Scope, claimID, e.Kind), out, nil
}

// raisesStatus reports whether the entry supports a claim: a reproduction, an
// agreement or a passing verification. Those can lift a claim, so the run behind
// them has to have done its job. A rebuttal or a failing verification is
// negative evidence and only lowers a claim, and a verify or proof run records
// a negative verdict as a skill that did not succeed, so those need only a
// completed run.
func raisesStatus(sp entrySpec) bool {
	switch sp.Kind {
	case evidence.Reproduction, evidence.Agreement:
		return true
	case evidence.Verification:
		return sp.Outcome == evidence.Pass
	}
	return false
}

func orUnknown(s string) string {
	if s == "" {
		return "model not recorded"
	}
	return s
}

func nilIfEmpty(m map[string]string) map[string]string {
	if len(m) == 0 {
		return nil
	}
	return m
}

// checkRef accepts a workspace-relative path to a regular file that exists, and
// returns the hash of its content. The file must be the real thing inside the
// workspace: a path that leaves it, a symlink anywhere along it that resolves
// outside, a symlink as the last component, a directory or nothing is not
// evidence.
func checkRef(workspace, ref string) (string, error) {
	if ref == "" || filepath.IsAbs(ref) || strings.Contains(ref, "\x00") {
		return "", fmt.Errorf("ref %q must be a workspace-relative path", ref)
	}
	clean := filepath.Clean(ref)
	if clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("ref %q leaves the workspace", ref)
	}
	root, err := filepath.EvalSymlinks(workspace)
	if err != nil {
		return "", fmt.Errorf("workspace: %w", err)
	}
	path := filepath.Join(workspace, clean)
	info, err := os.Lstat(path)
	if err != nil {
		return "", fmt.Errorf("ref %q: %w", ref, err)
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("ref %q is not a regular file", ref)
	}
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", fmt.Errorf("ref %q: %w", ref, err)
	}
	if real != root && !strings.HasPrefix(real, root+string(filepath.Separator)) {
		return "", fmt.Errorf("ref %q resolves outside the workspace", ref)
	}
	data, err := os.ReadFile(real)
	if err != nil {
		return "", fmt.Errorf("ref %q: %w", ref, err)
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}

// entryWarnings lists what in a claim's entries cannot be backed up from this
// workspace: a run with no ledger record, a model that is not the one the record
// says ran, a ref with no stored hash or that changed or vanished. A claim built
// by hand-editing the file shows up here.
func entryWarnings(workspace string, c *evidence.Claim) []string {
	var out []string
	store := ledger.New(workspace)
	for i, e := range c.Entries {
		at := fmt.Sprintf("entry %d (%s %s)", i+1, e.Kind, e.Run)
		rec, err := store.Load(e.Run)
		switch {
		case err != nil:
			out = append(out, at+": no ledger record for this run")
		case rec.ActualModel != e.Model:
			out = append(out, fmt.Sprintf("%s: model %q, the record says %q", at, e.Model, rec.ActualModel))
		case rec.Skill != e.Skill:
			out = append(out, fmt.Sprintf("%s: skill %q, the record says %q", at, e.Skill, rec.Skill))
		}
		for _, r := range e.Refs {
			want := e.RefSHA256[r]
			if want == "" {
				out = append(out, at+": ref "+r+" has no stored hash")
				continue
			}
			if sum, err := checkRef(workspace, r); err != nil {
				out = append(out, at+": ref "+r+" is missing or no longer a regular file")
			} else if sum != want {
				out = append(out, at+": ref "+r+" changed since recorded")
			}
		}
	}
	return out
}

func evidenceScopes(store *evidence.Store) int {
	scopes, err := store.Scopes()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if len(scopes) == 0 {
		fmt.Println("no evidence")
		return 0
	}
	for _, s := range scopes {
		fmt.Println(s)
	}
	return 0
}

func evidenceList(store *evidence.Store, scope string) int {
	f, err := store.Load(scope)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if len(f.Claims) == 0 {
		fmt.Println("no claims")
		return 0
	}
	for _, c := range f.Claims {
		mark := ""
		if len(entryWarnings(store.Root, &c)) > 0 {
			mark = "  [unbacked entries: run show]"
		}
		fmt.Printf("%-24s %-17s %d entries  %s%s\n", c.ID, c.Derive(), len(c.Entries), c.Title, mark)
	}
	return 0
}

func evidenceShow(store *evidence.Store, scope, id string) int {
	f, err := store.Load(scope)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	c := f.Claim(id)
	if c == nil {
		fmt.Fprintf(os.Stderr, "no claim %q in %s\n", id, scope)
		return 1
	}
	fmt.Printf("%s  %s\n%s\n", c.ID, c.Derive(), c.Title)
	if c.Location != "" {
		fmt.Printf("location: %s\n", c.Location)
	}
	if c.Task != "" {
		fmt.Printf("task: %s\n", c.Task)
	}
	for _, e := range c.Entries {
		line := fmt.Sprintf("  %-12s %s  %s", e.Kind, e.Run, orUnknown(e.Model))
		if e.Outcome != "" {
			line += "  " + string(e.Outcome)
		}
		fmt.Println(line)
		fmt.Printf("      %s\n", e.Summary)
		for _, r := range e.Refs {
			fmt.Printf("      ref %s\n", r)
		}
	}
	if w := entryWarnings(store.Root, c); len(w) > 0 {
		fmt.Printf("not backed by this workspace (a hand-edited file shows here):\n")
		for _, line := range w {
			fmt.Printf("  %s\n", line)
		}
	}
	return 0
}
