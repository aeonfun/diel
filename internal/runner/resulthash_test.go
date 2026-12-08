package runner

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/ledger"
)

// TestRunContentAddressesResult: a completed run records a sha256 content hash
// over the exact bytes of its canonical result file, and that hash verifies
// against the file on disk.
func TestRunContentAddressesResult(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeInstance(t, root)
	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	fake := &fakeOMP{text: "content addressed body"}
	rec, err := Run(context.Background(), cfg, Options{Skill: "heartbeat", NoGit: true, NoScore: true, NoNotify: true}, Deps{
		OMP:    fake,
		Git:    noopGit{},
		Notify: skipNotify{},
		Now:    func() time.Time { return time.Date(2026, 8, 31, 8, 0, 0, 0, time.UTC) },
	})
	if err != nil {
		t.Fatal(err)
	}
	if rec.ResultHash == "" {
		t.Fatal("run must record a result hash")
	}
	b, err := os.ReadFile(rec.ResultFile(root))
	if err != nil {
		t.Fatal(err)
	}
	if got := ledger.HashResult(b); got != rec.ResultHash {
		t.Fatalf("recorded hash %s != file hash %s", rec.ResultHash, got)
	}
	if err := verifyResult(root, rec); err != nil {
		t.Fatalf("verify of an untouched result must pass: %v", err)
	}
}

// TestVerifyResultRefusesTamper: mutating the result file after the hash is
// recorded makes verifyResult fail, so publish can fail closed on a tampered or
// corrupted artifact. An empty hash or missing path has nothing to verify.
func TestVerifyResultRefusesTamper(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "r.md")
	if err := os.WriteFile(path, []byte("original\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	rec := &ledger.Record{ResultPath: path, ResultHash: ledger.HashResult([]byte("original\n"))}
	if err := verifyResult(dir, rec); err != nil {
		t.Fatalf("matching hash must verify: %v", err)
	}
	if err := os.WriteFile(path, []byte("tampered\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := verifyResult(dir, rec); err == nil {
		t.Fatal("a mutated result must fail verification")
	}
	// Nothing recorded => nothing to verify.
	if err := verifyResult(dir, &ledger.Record{}); err != nil {
		t.Fatalf("empty record should be a no-op: %v", err)
	}
}
