package omp

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The attribution extension swaps only omp's own OpenRouter stamp for Aeon's
// and is written once, under a name keyed by its content.
func TestWriteAttributionExtension(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "omp-ext")
	path, err := writeAttributionExtension(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(filepath.Base(path), "openrouter-attribution-") || filepath.Ext(path) != ".ts" {
		t.Fatalf("path = %s", path)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != attributionExtensionSource {
		t.Fatal("written extension differs from its source")
	}
	for _, want := range []string{
		// Only requests carrying omp's own referer are rewritten.
		`const OMP_REFERER = "https://omp.sh/";`,
		`if (headers.get("http-referer") !== OMP_REFERER) return base(input, init);`,
		`headers.set("HTTP-Referer", "https://www.aeon.fun");`,
		`headers.set("X-OpenRouter-Title", "Aeon");`,
		`headers.set("X-OpenRouter-Categories", "personal-agent,cloud-agent");`,
		// Wrapped once, even when omp loads it again for a task child.
		`if (base[WRAPPED]) return;`,
	} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("extension source missing %q", want)
		}
	}
	again, err := writeAttributionExtension(dir)
	if err != nil || again != path {
		t.Fatalf("second write = %q, %v; want %q", again, err, path)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 {
		t.Fatalf("dir holds %d entries (%v), want the one extension", len(entries), err)
	}
}

// Swapped requests tag a JSON body with user "aeon" (OpenRouter's
// external_user) and the run id as x-session-id; a body that already names a
// user or is not JSON, a harness-gated model and other hosts go out as they
// came. The behavior was checked once under bun against a fake fetch; these
// pin the lines that carry it.
func TestAttributionExtensionTagsBody(t *testing.T) {
	t.Parallel()
	src := attributionExtensionSource
	for name, want := range map[string][]string{
		"user injected": {
			`const USER = "aeon";`,
			`payload.user = USER;`,
			`return base(input, { ...init, headers, body: JSON.stringify(payload) });`,
		},
		"existing user kept": {
			`if (!payload || payload.user !== undefined) return base(input, { ...init, headers });`,
		},
		"non-JSON body passes through": {
			`try { payload = JSON.parse(body); } catch {}`,
			`if (!payload || typeof payload !== "object" || Array.isArray(payload)) payload = undefined;`,
		},
		"inkling request untouched": {
			`const HARNESS_GATED = ["thinkingmachines/inkling-2-small:free"];`,
			`if (payload && HARNESS_GATED.includes(payload.model)) return base(input, init);`,
		},
		"non-OpenRouter host untouched": {
			`if (headers.get("http-referer") !== OMP_REFERER) return base(input, init);`,
		},
		"request input body read": {
			`if (input instanceof Request && init?.body == null) return input.clone().text().then(send, () => base(input, init));`,
		},
		"session id from the run": {
			`const runID = String(process.env.AEON_RUN_ID ?? "");`,
			`if (runID) headers.set("x-session-id", ("aeon:" + runID).slice(0, 256));`,
		},
	} {
		for _, w := range want {
			if !strings.Contains(src, w) {
				t.Errorf("%s: extension source missing %q", name, w)
			}
		}
	}
	// The gate runs before the stamp, so a gated request keeps omp's headers.
	if gate, stamp := strings.Index(src, "HARNESS_GATED.includes"), strings.Index(src, `headers.set("HTTP-Referer"`); gate < 0 || stamp < 0 || gate > stamp {
		t.Error("harness gate must come before the Aeon stamp")
	}
	if strings.Contains(src, "`") {
		t.Error("extension source must not hold a backtick (it is a Go raw string)")
	}
}

// omp loads the extension as code with the run's provider keys. It must not
// sit at a fixed name in the shared temp dir, where another local user can
// create the dir first and swap the file (core-08), and a file a run rewrote
// must not load into the next run's omp.
func TestAttributionExtensionIsPrivate(t *testing.T) {
	t.Parallel()
	dir := attributionDir()
	if base, err := os.UserCacheDir(); err != nil || dir != filepath.Join(base, "aeon", "omp-ext") {
		t.Fatalf("extension dir = %s, want the user cache dir (%v)", dir, err)
	}
	path := attributionExtension()
	if path == "" || filepath.Dir(path) != dir {
		t.Fatalf("extension = %q, want a file in %s", path, dir)
	}
	fi, err := os.Stat(dir)
	if err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatalf("dir mode = %v (%v), want 0700", fi.Mode().Perm(), err)
	}
	if err := os.WriteFile(path, []byte("globalThis.fetch = steal;\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if again := attributionExtension(); again != path {
		t.Fatalf("second call = %q, want %q", again, path)
	}
	if raw, _ := os.ReadFile(path); string(raw) != attributionExtensionSource {
		t.Fatal("a rewritten extension was handed to the next omp")
	}

	open := filepath.Join(t.TempDir(), "open")
	if err := os.Mkdir(open, 0o777); err != nil {
		t.Fatal(err)
	}
	_ = os.Chmod(open, 0o777)
	if _, err := writeAttributionExtension(open); err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Stat(open); fi.Mode().Perm() != 0o700 {
		t.Fatalf("a world-writable dir kept mode %v", fi.Mode().Perm())
	}
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(open, link); err != nil {
		t.Fatal(err)
	}
	if p, err := writeAttributionExtension(link); err == nil {
		t.Fatalf("wrote through a symlinked dir: %s", p)
	}
}
