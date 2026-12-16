package runner

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestPruneRevertedQuarantinesKeepsNewest(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	base := filepath.Join(root, ".diel")
	start := time.Date(2026, 9, 26, 10, 0, 0, 0, time.UTC)
	for i := 0; i < 4; i++ {
		dir := filepath.Join(base, fmt.Sprintf("run_%d", i), "reverted")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		when := start.Add(time.Duration(i) * time.Hour)
		if err := os.Chtimes(dir, when, when); err != nil {
			t.Fatal(err)
		}
	}
	unrelated := filepath.Join(base, "chat", "keep.txt")
	if err := os.MkdirAll(filepath.Dir(unrelated), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(unrelated, []byte("keep\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := pruneRevertedQuarantines(root, 2); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 4; i++ {
		path := filepath.Join(base, fmt.Sprintf("run_%d", i), "reverted")
		_, err := os.Stat(path)
		if i < 2 && !os.IsNotExist(err) {
			t.Errorf("old quarantine %d survived: %v", i, err)
		}
		if i >= 2 && err != nil {
			t.Errorf("new quarantine %d was pruned: %v", i, err)
		}
	}
	if _, err := os.Stat(unrelated); err != nil {
		t.Fatalf("prune touched unrelated .diel state: %v", err)
	}
}
