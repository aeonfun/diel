package omp

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// catalogFake is a fake omp: `models refresh` appends its argv to $LOG and
// prints $REFRESH_OUT (exiting $REFRESH_EXIT); any other call logs "run" and
// answers like a finished turn.
const catalogFake = `#!/bin/sh
[ "$1" = "--version" ] && { echo fake-omp; exit 0; }
for a in "$@"; do
  if [ "$a" = "refresh" ]; then
    echo "refresh $*" >> "$LOG"
    printf '%s' "$REFRESH_OUT"
    [ -n "$REFRESH_ERR" ] && echo "$REFRESH_ERR" >&2
    exit "${REFRESH_EXIT:-0}"
  fi
done
echo run >> "$LOG"
echo '{"type":"agent_end","messages":[{"role":"assistant","content":[{"type":"text","text":"ok"}]}]}'
`

type catalogHarness struct {
	bin, log string
	env      []string
}

func newCatalogHarness(t *testing.T, out string, exit int, stderr string) *catalogHarness {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("fake omp is a POSIX shell script")
	}
	resetCatalogRefreshed(t)
	dir := t.TempDir()
	h := &catalogHarness{bin: filepath.Join(dir, "omp"), log: filepath.Join(dir, "log")}
	if err := os.WriteFile(h.bin, []byte(catalogFake), 0o755); err != nil {
		t.Fatal(err)
	}
	h.env = []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + filepath.Join(dir, "home"),
		"LOG=" + h.log,
		"REFRESH_OUT=" + out,
		"REFRESH_EXIT=" + string(rune('0'+exit)),
		"REFRESH_ERR=" + stderr,
	}
	return h
}

func (h *catalogHarness) calls(t *testing.T) []string {
	t.Helper()
	raw, err := os.ReadFile(h.log)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSpace(string(raw)), "\n")
}

// resetCatalogRefreshed forgets which homes this process refreshed, as a new
// engine process would, and gives the test its own stamp dir.
func resetCatalogRefreshed(t *testing.T) {
	t.Helper()
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	t.Setenv("HOME", t.TempDir())
	catalogMu.Lock()
	catalogRefreshed = map[string]bool{}
	catalogMu.Unlock()
}

const oneModel = `{"models":[{"id":"anthropic/claude-haiku-5.5","provider":"openrouter"}]}`

// omp 18.8.3 resolves a print-mode --model against its cached (on a fresh
// HOME, bundled) OpenRouter catalog, which lacked claude-haiku-5.5: the default
// fuzzy-matched to a retired model and 404ed. Only OpenRouter selectors
// refresh, once per HOME and profile per process.
func TestRefreshCatalogOnlyForOpenRouterOncePerHome(t *testing.T) {
	h := newCatalogHarness(t, oneModel, 0, "")
	ctx := context.Background()
	for _, m := range []string{"anthropic/claude-haiku-5-5", "small", ""} {
		if note := refreshCatalog(ctx, h.bin, h.env, "aeon", m); note != "" {
			t.Fatalf("%q: note %q", m, note)
		}
	}
	if got := h.calls(t); len(got) != 0 {
		t.Fatalf("non-OpenRouter models refreshed: %q", got)
	}
	for i := 0; i < 2; i++ {
		if note := refreshCatalog(ctx, h.bin, h.env, "aeon", "openrouter/anthropic/claude-haiku-5.5"); note != "" {
			t.Fatalf("note %q", note)
		}
	}
	got := h.calls(t)
	if len(got) != 1 || got[0] != "refresh --profile aeon models refresh openrouter --json" {
		t.Fatalf("calls = %q, want one refresh on the run's profile", got)
	}
	// Another profile is another catalog.
	_ = refreshCatalog(ctx, h.bin, h.env, "other", "openrouter/z-ai/glm-4.7")
	if got := h.calls(t); len(got) != 2 {
		t.Fatalf("calls = %q, want a refresh for the second profile", got)
	}
}

// A refresh another engine process made recently is trusted; an old one is not.
func TestRefreshCatalogTrustsAFreshStamp(t *testing.T) {
	h := newCatalogHarness(t, oneModel, 0, "")
	ctx := context.Background()
	model := "openrouter/anthropic/claude-haiku-5.5"
	_ = refreshCatalog(ctx, h.bin, h.env, "p", model)
	stamp := catalogStamp(envValue(h.env, "HOME") + "\x00p")
	if _, err := os.Stat(stamp); err != nil {
		t.Fatalf("no stamp after a good refresh: %v", err)
	}

	forgetProcess := func() {
		catalogMu.Lock()
		catalogRefreshed = map[string]bool{}
		catalogMu.Unlock()
	}
	forgetProcess()
	_ = refreshCatalog(ctx, h.bin, h.env, "p", model)
	if got := h.calls(t); len(got) != 1 {
		t.Fatalf("calls = %q, want the fresh stamp to skip the refresh", got)
	}

	old := time.Now().Add(-catalogFreshFor - time.Hour)
	if err := os.Chtimes(stamp, old, old); err != nil {
		t.Fatal(err)
	}
	forgetProcess()
	_ = refreshCatalog(ctx, h.bin, h.env, "p", model)
	if got := h.calls(t); len(got) != 2 {
		t.Fatalf("calls = %q, want a stale stamp to refresh again", got)
	}
}

// A failed refresh is reported, writes no stamp and is not retried by the same
// process; omp's exit 0 with no models (no key, offline) counts as failed.
func TestRefreshCatalogFailureIsReported(t *testing.T) {
	cases := map[string]struct {
		out, stderr, want string
		exit              int
	}{
		"empty list": {out: `{"models":[]}`, want: "fetched no openrouter models"},
		"exit 1":     {out: "", exit: 1, stderr: "network down", want: "network down"},
		"not json":   {out: "garbage", want: "unreadable omp models output"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			h := newCatalogHarness(t, c.out, c.exit, c.stderr)
			note := refreshCatalog(context.Background(), h.bin, h.env, "p", "openrouter/a/b")
			if !strings.HasPrefix(note, "openrouter catalog refresh failed: ") || !strings.Contains(note, c.want) {
				t.Fatalf("note = %q, want it to report %q", note, c.want)
			}
			if _, err := os.Stat(catalogStamp(envValue(h.env, "HOME") + "\x00p")); err == nil {
				t.Fatal("a failed refresh wrote a stamp")
			}
			if again := refreshCatalog(context.Background(), h.bin, h.env, "p", "openrouter/a/b"); again != "" {
				t.Fatalf("second call in one process = %q, want no retry", again)
			}
		})
	}
}

// Exec.Run refreshes before the OpenRouter run, in the run's own environment,
// and a failed refresh rides on the Result without failing the run.
func TestRunRefreshesOpenRouterCatalogFirst(t *testing.T) {
	isolateOMPResolution(t)
	for _, c := range []struct {
		name, out, wantNote string
	}{
		{"ok", oneModel, ""},
		{"failed", `{"models":[]}`, "fetched no openrouter models"},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newCatalogHarness(t, c.out, 0, "")
			ws := t.TempDir()
			res, err := (Exec{}).Run(context.Background(), Request{
				Binary: h.bin, Workspace: ws, Prompt: "hi", Profile: "aeon",
				Model: "openrouter/anthropic/claude-haiku-5.5", ExtraEnv: h.env[2:],
			})
			if err != nil {
				t.Fatal(err)
			}
			got := h.calls(t)
			if len(got) != 2 || !strings.HasPrefix(got[0], "refresh ") || got[1] != "run" {
				t.Fatalf("calls = %q, want the refresh before the run", got)
			}
			if c.wantNote == "" && res.CatalogRefresh != "" || !strings.Contains(res.CatalogRefresh, c.wantNote) {
				t.Fatalf("CatalogRefresh = %q, want %q", res.CatalogRefresh, c.wantNote)
			}
		})
	}
}
