package runner

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/config"
)

func TestHighRiskNeedsScopedGrant(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeInstance(t, root)
	mustWrite(t, filepath.Join(root, "skills", "heartbeat", "skill.toml"),
		"name = \"heartbeat\"\nwrite_scope = \"own-memory\"\nrisk = \"high\"\ncapabilities = [\"repository_write\"]\n")
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	fake := &fakeOMP{text: "HEARTBEAT_OK"}
	deps := Deps{OMP: fake, Git: noopGit{}, Notify: skipNotify{}, Now: func() time.Time { return time.Date(2026, 9, 1, 8, 0, 0, 0, time.UTC) }}

	// No scoped grant: a scheduled high-risk run is gated.
	rec, _ := Run(context.Background(), cfg, Options{Skill: "heartbeat", Scheduled: true, NoGit: true, NoScore: true, NoNotify: true}, deps)
	if fake.calls != 0 {
		t.Fatal("high-risk run without a scoped grant must not run")
	}
	if rec == nil || rec.Error == "" || rec.Error[:10] != "high skill" {
		t.Fatalf("want high-risk gate, got %q", rec.Error)
	}

	// A grant with the cap but no targets is not narrow enough.
	cfg.Grants = map[string]config.Grant{"broad": {Capabilities: []string{"repository_write"}}}
	_, _ = Run(context.Background(), cfg, Options{Skill: "heartbeat", Scheduled: true, NoGit: true, NoScore: true, NoNotify: true}, deps)
	if fake.calls != 0 {
		t.Fatal("unscoped grant should not satisfy a high-risk skill")
	}

	// A narrowly-scoped grant lets it proceed.
	cfg.Grants = map[string]config.Grant{"scoped": {Capabilities: []string{"repository_write"}, Targets: []string{"aeonfun/aeon-next"}}}
	rec, err = Run(context.Background(), cfg, Options{Skill: "heartbeat", Scheduled: true, NoGit: true, NoScore: true, NoNotify: true}, deps)
	if err != nil {
		t.Fatal(err)
	}
	if fake.calls == 0 || rec.SkillSuccess == nil || !*rec.SkillSuccess {
		t.Fatalf("scoped grant should let the high-risk skill run: %+v", rec)
	}
}
