package runner

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/channels"
	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/gitpub"
)

// threadWritingNotify simulates a real delivered Telegram send's side effect:
// internal/channels' saveMessageID writes memory/threads/<channel>_<key>.json
// so the next message on this thread key replies to it. Test doubles elsewhere
// in this package never reproduce that write, which is exactly why issue #241
// went unnoticed until a real Telegram send was dogfooded.
type threadWritingNotify struct{ workspace string }

func (n threadWritingNotify) Send(_ context.Context, m channels.Message) channels.Result {
	path := filepath.Join(n.workspace, "memory", "threads", "telegram_"+m.ThreadKey+".json")
	_ = os.MkdirAll(filepath.Dir(path), 0o755)
	b, _ := json.Marshal(map[string]int64{"last_message_id": 32})
	_ = os.WriteFile(path, b, 0o644)
	return channels.Result{Status: "delivered", ThreadKey: m.ThreadKey, Receipts: map[string]string{"telegram": "ok"}}
}

// TestSelfEvolutionProposalSurvivesThreadedNotify pins issue #241: a delivered
// channel notification writes memory/threads/<channel>_<key>.json before the
// mid-run commit, but that path was missing from the commit's own path list -
// so it was left permanently untracked, and the next self-evolution proposal
// this same run makes fails Propose()'s refuseDirty check on Aeon Next's own
// delivery bookkeeping. Enabling Telegram broke every proposal a notified
// skill ever made. Real gitpub.Git against a real repo - a fake stub can't
// reproduce a real dirty-tree refusal.
func TestSelfEvolutionProposalSurvivesThreadedNotify(t *testing.T) {
	t.Setenv("GITHUB_ACTIONS", "")
	root := t.TempDir()
	writeInstance(t, root)
	mustWrite(t, filepath.Join(root, ".gitignore"), ".aeon/\n")
	mustWrite(t, filepath.Join(root, "skills", "evolve", "skill.toml"), "name = \"evolve\"\nwrite_scope = \"skills\"\nrole = \"thinker\"\n")
	mustWrite(t, filepath.Join(root, "skills", "evolve", "SKILL.md"), "# evolve\n")
	target := filepath.Join(root, "skills", "evolve", "SKILL.md")

	runGit(t, root, "init", "-q")
	runGit(t, root, "config", "user.email", "test@example.com")
	runGit(t, root, "config", "user.name", "test")
	runGit(t, root, "add", "-A")
	runGit(t, root, "commit", "-q", "-m", "init")

	cfg, err := config.Load(filepath.Join(root, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.Maintenance.AllowPRs = true
	cfg.Channels.Telegram.Enabled = true
	cfg.Grants = map[string]config.Grant{"notify": {Capabilities: []string{"sends_notifications"}}}
	cfg.Skills["evolve"] = config.SkillConfig{Enabled: true, WriteScope: "skills", Role: "thinker"}
	fake := &fakeOMP{writeOK: target, text: "EVOLVE_OK"}

	rec, err := Run(context.Background(), cfg, Options{Skill: "evolve", NoScore: true}, Deps{
		OMP:    fake,
		Git:    gitpub.Git{},
		Notify: threadWritingNotify{workspace: root},
		Now:    func() time.Time { return time.Date(2026, 8, 31, 18, 0, 0, 0, time.UTC) },
	})
	if err != nil {
		t.Fatal(err)
	}
	if rec.Notify != "delivered" {
		t.Fatalf("notify = %q, want delivered (fixture setup broken)", rec.Notify)
	}
	if _, err := os.Stat(filepath.Join(root, "memory", "threads", "telegram_evolve.json")); err != nil {
		t.Fatalf("fixture did not write the thread-state file: %v", err)
	}
	if rec.Error != "" {
		t.Fatalf("proposal failed on the delivery's own thread-state bookkeeping: %s", rec.Error)
	}

	// Only memory/threads is checked here, the path this fix adds to the
	// mid-run commit; TestEvolveCommitsGateRecordAndCardThread covers the gate
	// record and the approval card's thread state.
	status := runGit(t, root, "status", "--porcelain")
	for _, line := range strings.Split(strings.TrimSpace(status), "\n") {
		if strings.Contains(line, "memory/threads") {
			t.Fatalf("memory/threads still dirty after the mid-run commit:\n%s", status)
		}
	}
}
