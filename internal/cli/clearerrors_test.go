package cli

import (
	"bufio"
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/remedy"
	"github.com/aeonfun/aeon-next/internal/scaffold"
)

// refusedRun is a run a gate refused before it started: completed in the
// ledger, but with no deadline, model or attempt.
func refusedRun() *ledger.Record {
	now := time.Now().UTC()
	return &ledger.Record{
		ID:        "run_" + now.Format("20060102T150405Z") + "_heartbeat_abc123",
		Skill:     "heartbeat",
		Status:    ledger.StatusCompleted,
		CreatedAt: now,
		Error:     remedy.NotSignedIn + ": run `aeon auth login`",
	}
}

// A run refused before it started prints two short lines even into a pipe;
// --json still prints the record.
func TestRefusedRunPrintsItsReason(t *testing.T) {
	rec := refusedRun()
	want := "heartbeat: not run\n  " + rec.Error + "\n"
	for _, terminal := range []bool{true, false} {
		if got := render(t.TempDir(), rec, false, terminal); got != want {
			t.Fatalf("terminal=%v:\n%s\nwant:\n%s", terminal, got, want)
		}
	}
	if got := render(t.TempDir(), rec, true, false); !strings.HasPrefix(got, "{") || !strings.Contains(got, `"status": "completed"`) {
		t.Fatalf("--json:\n%s", got)
	}
}

func refusedWorkspace(t *testing.T) *ledger.Record {
	t.Helper()
	ws := t.TempDir()
	if err := os.WriteFile(filepath.Join(ws, "aeon.toml"), []byte("version = 1\n[omp]\nbinary = \"omp\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	chdir(t, ws)
	rec := refusedRun()
	if err := ledger.New(ws).Save(rec); err != nil {
		t.Fatal(err)
	}
	return rec
}

// status shows a refused run as skipped with its reason, and logs says it did
// not run instead of dumping an empty trace.
func TestStatusAndLogsShowARefusedRunAsSkipped(t *testing.T) {
	t.Setenv("GITHUB_ACTIONS", "")
	rec := refusedWorkspace(t)
	_, out := captureStdout(t, func() int { return cmdStatus(nil) })
	if !strings.Contains(out, " skipped ") || !strings.Contains(out, "  why: "+rec.Error) {
		t.Fatalf("status:\n%s", out)
	}
	code, out := captureStdout(t, func() int { return cmdLogs([]string{rec.ID}) })
	if code != 0 || !strings.Contains(out, rec.ID+" heartbeat: not run\n  "+rec.Error) {
		t.Fatalf("logs (exit %d):\n%s", code, out)
	}
}

// logs cuts a long trace line and says how to see it all.
func TestClipLines(t *testing.T) {
	got := clipLines("short\n"+strings.Repeat("x", 310), 300)
	if !strings.HasPrefix(got, "short\n"+strings.Repeat("x", 300)+" ... (10 more chars; --full shows all)") {
		t.Fatalf("clipped %q", got)
	}
}

// --var=foo means the same as --var foo; other flags and values are kept.
func TestExpandEq(t *testing.T) {
	got := expandEq([]string{"heartbeat", "--var=topic=ai", "--json", "--model=a/b", "--other=x"}, "--var", "--model")
	want := []string{"heartbeat", "--var", "topic=ai", "--json", "--model", "a/b", "--other=x"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("got %q, want %q", got, want)
	}
}

// tui outside a workspace never scaffolds without a terminal to ask on.
func TestTUIScaffoldNeedsATerminal(t *testing.T) {
	orig := stdinIsTTY
	stdinIsTTY = func() bool { return false }
	t.Cleanup(func() { stdinIsTTY = orig })
	var b bytes.Buffer
	if tuiScaffoldHere(bufio.NewReader(strings.NewReader("y\n")), &b, t.TempDir()) {
		t.Fatal("scaffolded off a terminal")
	}
	t.Setenv("HOME", t.TempDir())
	chdir(t, t.TempDir())
	code, stdout := captureStderr(t, func() int { return cmdTUI() })
	if code != 2 || !strings.Contains(stdout, "no Aeon Next workspace here") || !strings.Contains(stdout, "aeon init my-agent") {
		t.Fatalf("exit %d:\n%s", code, stdout)
	}
}

// run-due and due name a skill whose schedule is not a cron, with an example.
func TestWarnBadTriggers(t *testing.T) {
	dir := t.TempDir()
	if err := scaffold.Init(dir, true); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "aeon.toml")
	b, _ := os.ReadFile(p)
	s := strings.Replace(string(b), "[skills.heartbeat]\nenabled = true\nschedule = \"0 8 * * *\"\n", "[skills.heartbeat]\nenabled = true\nschedule = \"every day\"\n", 1)
	if s == string(b) {
		t.Fatal("template has no enabled heartbeat block")
	}
	if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(p)
	if err != nil {
		t.Fatal(err)
	}
	var w bytes.Buffer
	warnBadTriggers(&w, cfg, "run-due")
	if out := w.String(); !strings.Contains(out, "run-due: skill heartbeat never runs") || !strings.Contains(out, `"0 8 * * *"`) {
		t.Fatalf("warning %q", out)
	}
}
