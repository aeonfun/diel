package runner

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/scope"
)

func TestRedactSecretsMasksValues(t *testing.T) {
	t.Parallel()
	vals := []string{"leak-secret-longvalue-123", "another-long-secret-xyz"}
	in := "token=leak-secret-longvalue-123 and key=another-long-secret-xyz plus fine"
	got := redactSecrets(vals, in)
	if strings.Contains(got, "leak-secret-longvalue-123") || strings.Contains(got, "another-long-secret-xyz") {
		t.Fatalf("secret survived redaction: %q", got)
	}
	if !strings.Contains(got, "[REDACTED]") || !strings.Contains(got, "plus fine") {
		t.Fatalf("redaction mangled non-secret text: %q", got)
	}
	if redactSecrets(nil, in) != in {
		t.Fatal("no secrets => passthrough")
	}
}

func TestScrubFilesRedactsKeptFilesOnly(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	kept := filepath.Join("output", "x", "latest.md")
	reverted := filepath.Join("memory", "other", "note.md")
	for _, rel := range []string{kept, reverted} {
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("value is sekret-longvalue-9999\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	changes := []scope.Change{
		{Path: kept, Kind: "modified", Allowed: true},
		{Path: reverted, Kind: "modified", Allowed: false},
	}
	scrubFiles(root, changes, []string{"sekret-longvalue-9999"}, nil)

	keptBody, _ := os.ReadFile(filepath.Join(root, kept))
	if strings.Contains(string(keptBody), "sekret-longvalue-9999") {
		t.Fatalf("kept file not scrubbed: %q", keptBody)
	}
	if !strings.Contains(string(keptBody), "[REDACTED]") {
		t.Fatalf("kept file missing marker: %q", keptBody)
	}
	// A file scope reverted (not committed) is left untouched by the scrubber.
	revBody, _ := os.ReadFile(filepath.Join(root, reverted))
	if !strings.Contains(string(revBody), "sekret-longvalue-9999") {
		t.Fatalf("out-of-scope file should be untouched: %q", revBody)
	}
}

// A token shape the file already held before the run is the operator's own
// text (a doc quoting an example key) and stays; a new one the run wrote is
// masked, and a binary file is never rewritten.
func TestScrubFilesKeepsPreRunTokensAndSkipsBinary(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	const oldKey, newKey = "AKIAABCDEFGHIJKLMNOP", "AKIAQRSTUVWXYZ234567"
	doc := filepath.Join("output", "x", "doc.md")
	bin := filepath.Join("output", "x", "blob.bin")
	prior := map[string][]byte{
		doc: []byte("example: " + oldKey + "\n"),
		bin: {0, 1, 2},
	}
	mustWrite(t, filepath.Join(root, doc), "example: "+oldKey+"\nleaked: "+newKey+"\n")
	binBody := append([]byte{0, 1, 2, 0xff}, []byte(newKey)...)
	if err := os.WriteFile(filepath.Join(root, bin), binBody, 0o644); err != nil {
		t.Fatal(err)
	}
	changes := []scope.Change{
		{Path: doc, Kind: "modified", Allowed: true},
		{Path: bin, Kind: "modified", Allowed: true},
	}
	got := scrubFiles(root, changes, nil, func(rel string) []byte { return prior[rel] })

	body, _ := os.ReadFile(filepath.Join(root, doc))
	if !strings.Contains(string(body), oldKey) {
		t.Fatalf("pre-run example key was masked: %q", body)
	}
	if strings.Contains(string(body), newKey) {
		t.Fatalf("key the run wrote was not masked: %q", body)
	}
	if b, _ := os.ReadFile(filepath.Join(root, bin)); string(b) != string(binBody) {
		t.Fatalf("binary file rewritten: %q", b)
	}
	if len(got) != 1 || got[0].Path != doc {
		t.Fatalf("scrubbed = %+v, want only %s", got, doc)
	}
}

// End-to-end: a skill that echoes an injected secret into its output must have
// that value masked in the committed output file, and the run prompt must carry
// today's date.
func TestRunRedactsSecretAndInjectsDate(t *testing.T) {
	root := t.TempDir()
	writeInstance(t, root)
	mustWrite(t, filepath.Join(root, "skills", "heartbeat", "skill.toml"),
		"name = \"heartbeat\"\nentrypoint = \"SKILL.md\"\nwrite_scope = \"own-memory\"\nmodel = \"small\"\ntools = [\"read\", \"write\"]\nsecrets = [\"LEAKKEY\"]\n")
	t.Setenv("LEAKKEY", "leak-secret-longvalue-123")

	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	fake := &fakeOMP{text: "diagnostics: LEAKKEY=leak-secret-longvalue-123 done"}
	rec, err := Run(context.Background(), cfg, Options{Skill: "heartbeat", NoGit: true, NoScore: true, NoNotify: true}, Deps{
		OMP:    fake,
		Git:    noopGit{},
		Notify: skipNotify{},
		Now:    func() time.Time { return time.Date(2026, 8, 31, 8, 0, 0, 0, time.UTC) },
	})
	if err != nil {
		t.Fatal(err)
	}

	out, _ := os.ReadFile(filepath.Join(root, "output", "heartbeat", "latest.md"))
	if strings.Contains(string(out), "leak-secret-longvalue-123") {
		t.Fatalf("secret leaked into committed output: %q", out)
	}
	if !strings.Contains(string(out), "[REDACTED]") {
		t.Fatalf("output not redacted: %q", out)
	}
	if rec.ResultPath != "" {
		rb, _ := os.ReadFile(rec.ResultFile(root))
		if strings.Contains(string(rb), "leak-secret-longvalue-123") {
			t.Fatalf("secret leaked into result file: %q", rb)
		}
	}
	if !strings.Contains(fake.last.Prompt, "2026-08-31") {
		t.Fatalf("prompt missing today's date: %q", fake.last.Prompt)
	}
}
