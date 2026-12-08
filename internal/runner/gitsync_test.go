package runner

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/channels"
	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/daemon"
	"github.com/aeonfun/aeon-next/internal/gitpub"
)

func gitT(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func commitT(t *testing.T, ws, msg string, files map[string]string) {
	t.Helper()
	for rel, body := range files {
		p := filepath.Join(ws, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		gitT(t, ws, "add", "--", rel)
	}
	gitT(t, ws, "commit", "-q", "-m", msg)
}

// ownerWithCheckout is an operator workspace cloned from a remote, with the
// daemon's checkout cloned inside it at .aeon/checkout, as daemon install
// lays them out.
func ownerWithCheckout(t *testing.T) (owner, checkout string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	t.Setenv("GITHUB_ACTIONS", "")
	root := t.TempDir()
	remote := filepath.Join(root, "remote.git")
	initBare(t, remote, "-b", "main")
	owner = filepath.Join(root, "ws")
	gitT(t, root, "clone", "-q", remote, owner)
	gitT(t, owner, "checkout", "-q", "-b", "main")
	commitT(t, owner, "init", map[string]string{"aeon.toml": "version = 1\n", ".gitignore": ".aeon/\n", "MEMORY.md": "base\n"})
	gitT(t, owner, "push", "-q", "-u", "origin", "main")
	checkout = daemon.CheckoutDir(owner)
	gitT(t, root, "clone", "-q", remote, checkout)
	for _, ws := range []string{owner, checkout} {
		gitT(t, ws, "config", "user.name", "t")
		gitT(t, ws, "config", "user.email", "t@example.com")
	}
	return owner, checkout
}

// After a tick the daemon fast-forwards the operator's clean workspace to what
// it just published, so the laptop has the cloud's data with no manual pull.
func TestKeepOwnerCurrentFastForwardsCleanWorkspace(t *testing.T) {
	owner, checkout := ownerWithCheckout(t)
	commitT(t, checkout, "tick", map[string]string{"memory/logs/today.md": "ran\n"})
	gitT(t, checkout, "push", "-q", "origin", "main")

	s, ok := KeepOwnerCurrent(checkout, time.Now())
	if !ok || !s.Updated || s.Behind != 0 || s.Problem() != "" {
		t.Fatalf("KeepOwnerCurrent = %+v, %v", s, ok)
	}
	if gitT(t, owner, "rev-parse", "HEAD") != gitT(t, checkout, "rev-parse", "HEAD") {
		t.Fatal("operator workspace not at the daemon's published head")
	}
	if _, err := os.Stat(filepath.Join(owner, "memory", "logs", "today.md")); err != nil {
		t.Fatal("published file missing from the operator workspace")
	}
	// Not a daemon checkout: nothing to keep current.
	if _, ok := KeepOwnerCurrent(owner, time.Now()); ok {
		t.Fatal("an operator workspace is not a daemon checkout")
	}
}

// A dirty or diverged operator workspace is never touched; the daemon records
// why, and status and doctor read it back.
func TestKeepOwnerCurrentRefusesDirtyAndDiverged(t *testing.T) {
	owner, checkout := ownerWithCheckout(t)
	commitT(t, checkout, "tick", map[string]string{"MEMORY.md": "cloud\n"})
	gitT(t, checkout, "push", "-q", "origin", "main")
	head := gitT(t, owner, "rev-parse", "HEAD")

	if err := os.WriteFile(filepath.Join(owner, "aeon.toml"), []byte("version = 1\n# editing\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	s, ok := KeepOwnerCurrent(checkout, time.Now())
	if !ok || s.Updated || !s.Dirty || s.Behind != 1 || gitT(t, owner, "rev-parse", "HEAD") != head {
		t.Fatalf("dirty: %+v, %v", s, ok)
	}
	saved, ok := daemon.LoadWorkspaceSync(owner)
	if !ok || !strings.Contains(saved.Problem(), "1 commit(s) behind origin/main, dirty") || !strings.Contains(saved.Problem(), "aeon pull") {
		t.Fatalf("recorded problem = %q", saved.Problem())
	}
	if b, _ := os.ReadFile(filepath.Join(owner, "aeon.toml")); !strings.Contains(string(b), "# editing") {
		t.Fatal("the operator's edit was touched")
	}

	gitT(t, owner, "checkout", "--", "aeon.toml")
	commitT(t, owner, "mine", map[string]string{"notes.md": "mine\n"})
	head = gitT(t, owner, "rev-parse", "HEAD")
	s, ok = KeepOwnerCurrent(checkout, time.Now())
	if !ok || s.Updated || s.Ahead != 1 || s.Behind != 1 || gitT(t, owner, "rev-parse", "HEAD") != head {
		t.Fatalf("diverged: %+v, %v", s, ok)
	}
	if p := s.Problem(); !strings.Contains(p, "1 local commit(s) not on origin") {
		t.Fatalf("diverged problem = %q", p)
	}
}

// An operator run holding the workspace's run lock is never raced: the
// fast-forward waits for the next tick.
func TestKeepOwnerCurrentSkipsWhileOperatorRuns(t *testing.T) {
	owner, checkout := ownerWithCheckout(t)
	commitT(t, checkout, "tick", map[string]string{"MEMORY.md": "cloud\n"})
	gitT(t, checkout, "push", "-q", "origin", "main")
	head := gitT(t, owner, "rev-parse", "HEAD")
	release, ok, err := AcquireRunLock(owner, time.Now())
	if err != nil || !ok {
		t.Fatalf("lock: %v %v", ok, err)
	}
	defer release()
	if _, ok := KeepOwnerCurrent(checkout, time.Now()); ok {
		t.Fatal("ran while the operator workspace was locked")
	}
	if gitT(t, owner, "rev-parse", "HEAD") != head {
		t.Fatal("operator workspace moved under a held run lock")
	}
}

// A sync that keeps upstream for a file it cannot merge sends one Error alert
// for the batch, naming the file and where the local version went; a later
// pull clears the daemon's stale workspace note. PushPending pushes a commit
// a tick left behind.
func TestPushWorkspaceAlertsOncePerConflictBatch(t *testing.T) {
	owner, checkout := ownerWithCheckout(t)
	commitT(t, checkout, "cloud", map[string]string{"output/card.md": "cloud\n", "MEMORY.md": "cloud\n"})
	gitT(t, checkout, "push", "-q", "origin", "main")
	commitT(t, owner, "laptop", map[string]string{"output/card.md": "laptop\n", "MEMORY.md": "laptop\n"})

	cfg := &config.File{WorkspaceDir: owner}
	cfg.Channels.Telegram.Enabled = true
	cfg.Grants = map[string]config.Grant{"notify": {Capabilities: []string{"sends_notifications"}, Runtime: "any"}}
	n := &recordNotify{}
	if err := daemon.SaveWorkspaceSync(owner, daemon.WorkspaceSync{Behind: 2, Branch: "main"}); err != nil {
		t.Fatal(err)
	}
	if err := PushWorkspace(context.Background(), cfg, Deps{Notify: n}); err != nil {
		t.Fatalf("PushWorkspace: %v", err)
	}
	var alerts []channels.Message
	for _, m := range n.msgs {
		if m.ThreadKey == "sync" && m.Severity == channels.Error {
			alerts = append(alerts, m)
		}
	}
	if len(alerts) != 1 {
		t.Fatalf("alerts = %d, want 1: %+v", len(alerts), n.msgs)
	}
	for _, want := range []string{"output/card.md", "MEMORY.md", "memory/conflicts/"} {
		if !strings.Contains(alerts[0].Body, want) {
			t.Fatalf("alert body lacks %q:\n%s", want, alerts[0].Body)
		}
	}
	if _, ok := daemon.LoadWorkspaceSync(owner); ok {
		t.Fatal("a successful sync left the stale workspace note")
	}
	if q, _ := channels.ListOutbox(owner); len(q) != 0 {
		t.Fatalf("delivered alert left in the outbox: %d", len(q))
	}

	commitT(t, owner, "reconcile", map[string]string{"memory/cron-state.json": "{}\n"})
	pushed, err := PushPending(context.Background(), cfg, Deps{Notify: n})
	if err != nil || !pushed {
		t.Fatalf("PushPending = %v, %v", pushed, err)
	}
	if a, _, _ := gitpub.AheadBehind(owner); a != 0 {
		t.Fatalf("still %d ahead after PushPending", a)
	}
	if pushed, err := PushPending(context.Background(), cfg, Deps{Notify: n}); err != nil || pushed {
		t.Fatalf("nothing pending: PushPending = %v, %v", pushed, err)
	}
}

// A pull on a dirty workspace whose uncommitted edit conflicts with origin
// (#514) fails with the file named, leaves the edit as it was with no conflict
// markers, and keeps the daemon's workspace note: nothing was brought current.
func TestPullWorkspaceAutostashConflictFails(t *testing.T) {
	owner, checkout := ownerWithCheckout(t)
	commitT(t, checkout, "cloud", map[string]string{"MEMORY.md": "cloud\n"})
	gitT(t, checkout, "push", "-q", "origin", "main")
	if err := os.WriteFile(filepath.Join(owner, "MEMORY.md"), []byte("laptop\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	head := gitT(t, owner, "rev-parse", "HEAD")
	if err := daemon.SaveWorkspaceSync(owner, daemon.WorkspaceSync{Behind: 1, Branch: "main"}); err != nil {
		t.Fatal(err)
	}
	cfg := &config.File{WorkspaceDir: owner}
	err := PullWorkspace(context.Background(), cfg, Deps{Notify: &recordNotify{}})
	if err == nil || !strings.Contains(err.Error(), "MEMORY.md") {
		t.Fatalf("PullWorkspace = %v, want an error naming MEMORY.md", err)
	}
	if b, _ := os.ReadFile(filepath.Join(owner, "MEMORY.md")); string(b) != "laptop\n" {
		t.Fatalf("local edit not kept as it was: %q", b)
	}
	if got := gitT(t, owner, "rev-parse", "HEAD"); got != head {
		t.Fatalf("HEAD moved to %s, want %s", got, head)
	}
	if s := gitT(t, owner, "stash", "list"); s != "" {
		t.Fatalf("autostash left behind: %q", s)
	}
	if _, ok := daemon.LoadWorkspaceSync(owner); !ok {
		t.Fatal("a failed pull cleared the workspace note")
	}
}
