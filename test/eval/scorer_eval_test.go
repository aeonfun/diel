//go:build eval

// Package eval_test is the scorer-calibration suite: it drives the real
// internal/score judge (real omp binary, real provider) over the labeled corpus
// in internal/eval and asserts the grades land in their expected bands and obey
// the relative-ordering invariants. It is the model-in-loop counterpart to the
// offline engine tests in internal/eval, gated behind the `eval` build tag so
// normal `go test` and CI never spend tokens.
//
//	go test -tags eval -run TestScorer -v -count=1 ./test/eval/
//
// Auth mirrors the live suite: the aeon omp profile's subscription vault, or
// a provider key in the env. Set AEON_LIVE_MODEL to pin the scorer tier to a
// concrete model id (recommended - tier auto-select can land on an empty-text
// model). With no auth the suite skips rather than fails.
package eval_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aeonfun/aeon-next/internal/auth"
	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/eval"
	"github.com/aeonfun/aeon-next/internal/omp"
	"github.com/aeonfun/aeon-next/internal/score"
)

// evalWS materializes the minimal workspace score.Run reads (STRATEGY/SOUL/STYLE
// + a loadable aeon.toml) and returns the loaded config. AEON_LIVE_MODEL, if
// set, pins every tier - including scorer - to one concrete model id.
func evalWS(t *testing.T) *config.File {
	t.Helper()
	root := t.TempDir()
	models := ""
	if m := strings.TrimSpace(os.Getenv("AEON_LIVE_MODEL")); m != "" {
		models = "\n[models]\ntop = \"" + m + "\"\nstandard = \"" + m + "\"\nsmall = \"" + m + "\"\nscorer = \"" + m + "\"\n"
	}
	files := map[string]string{
		"aeon.toml":        "version = 1\n\n[omp]\nprovider = \"auto\"\nprofile = \"aeon\"\nbinary = \"omp\"\n" + models,
		"AGENTS.md":        "Aeon Next control plane.\n",
		"STRATEGY.md":      "Be useful, terse, and honest. Lead with the outcome. Cite evidence, do not assert. Report silent success when idle.\n",
		"memory/MEMORY.md": "# index\n",
		"soul/SOUL.md":     "You are an Aeon Next skill runner.\n",
		"soul/STYLE.md":    "Plain text. Decision cards, not narration.\n",
	}
	for p, c := range files {
		full := filepath.Join(root, p)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(c), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	return cfg
}

// TestScorerCalibration scores every unique corpus/pair context exactly once
// (memoized by RunID to keep spend minimal) then applies both the absolute-band
// expectations and the relative-ordering invariants. Band misses and invariant
// breaks are t.Errorf (not Fatal) so one run reports the full calibration
// picture, not just the first drift.
func TestScorerCalibration(t *testing.T) {
	cfg := evalWS(t)
	if !auth.HasAuth(cfg) {
		t.Skip("scorer-calibration needs the aeon profile authed or a provider key in the env")
	}
	_, scoreModel, _ := auth.ResolveRunModel(cfg, "scorer")
	if scoreModel == "" {
		scoreModel = strings.TrimSpace(os.Getenv("AEON_LIVE_MODEL"))
	}
	if scoreModel == "" {
		t.Skip("scorer tier did not resolve to a concrete model; set AEON_LIVE_MODEL")
	}
	t.Logf("scoring with model %q, profile %q", scoreModel, auth.Profile(cfg))

	reports := map[string]score.Report{}
	scoreOnce := func(ctx score.Context) score.Report {
		if r, ok := reports[ctx.RunID]; ok {
			return r
		}
		rep := score.Run(context.Background(), omp.Exec{}, cfg.WorkspaceDir, cfg.OMP.Binary, scoreModel, auth.Profile(cfg), ctx)
		reports[ctx.RunID] = rep
		return rep
	}

	// Absolute bands.
	for _, c := range eval.Corpus() {
		rep := scoreOnce(c.Ctx)
		if rep.Error != "" {
			t.Errorf("%s: scorer error: %s", c.Name, rep.Error)
			continue
		}
		t.Logf("%-22s overall=%d correctness=%d evidence=%d channel=%d flags=%v",
			c.Name, rep.Score, rep.Correctness, rep.Evidence, rep.ChannelFormatting, rep.Flags)
		for _, v := range eval.Grade(rep, c.Expect) {
			t.Errorf("%s [%s]: %s", c.Name, c.Note, v)
		}
	}

	// Relative invariants.
	for _, p := range eval.Pairs() {
		better := scoreOnce(p.Better)
		worse := scoreOnce(p.Worse)
		if better.Error != "" || worse.Error != "" {
			t.Errorf("%s: scorer error (better=%q worse=%q)", p.Name, better.Error, worse.Error)
			continue
		}
		if msg := p.CheckOrder(better.Score, worse.Score); msg != "" {
			t.Errorf("%s [%s]: %s", p.Name, p.Note, msg)
		}
	}
}
