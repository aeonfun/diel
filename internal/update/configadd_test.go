package update

import (
	"context"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/scaffold"
)

// dropTables removes the named tables (with the comments above them) from
// TOML text, as an aeon.toml from before those tables shipped would read.
func dropTables(text string, names ...string) string {
	drop := map[string]bool{}
	for _, n := range names {
		drop[n] = true
	}
	blocks := tomlBlocks(text)
	first := strings.Index(text, blocks[0].text)
	out := text[:first]
	for _, b := range blocks {
		if !drop[b.name] {
			out += b.text + "\n\n"
		}
	}
	return out
}

func historyManifest(t *testing.T) map[string][]byte {
	t.Helper()
	b, err := fs.ReadFile(scaffold.Templates(), "skills/history-miner/skill.toml")
	if err != nil {
		t.Fatal(err)
	}
	return map[string][]byte{"history-miner": b}
}

// TestAddMissingSkillBlocks: a workspace updated to a version that ships
// history-miner had its files but no [skills.history-miner] or
// [grants.history], since aeon.toml only migrates on a config version bump.
// The fresh-init tables are added, the skill disabled; existing tables are
// left as they are and a grant is never added over one that already carries
// the capability.
func TestAddMissingSkillBlocks(t *testing.T) {
	tmpl, err := fs.ReadFile(scaffold.Templates(), "aeon.toml")
	if err != nil {
		t.Fatal(err)
	}
	old := dropTables(string(tmpl), "skills.history-miner", "skills.history-miner.delegate", "grants.history")
	if strings.Contains(old, "history-miner]") || strings.Contains(old, "[grants.history]") {
		t.Fatal("fixture still has the history tables")
	}

	got, added, err := addMissingSkillBlocks([]byte(old), tmpl, historyManifest(t))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(added, "; ") != "[skills.history-miner] (disabled); [grants.history] (for history-miner)" {
		t.Fatalf("added %q", added)
	}
	if !strings.HasPrefix(string(got), strings.TrimRight(old, "\n")) {
		t.Fatal("existing text was changed")
	}
	cfg, err := config.ParseBytes(got, t.TempDir())
	if err != nil {
		t.Fatalf("result does not load: %v\n%s", err, got)
	}
	sk := cfg.Skill("history-miner")
	if sk.Enabled || len(sk.Delegate.Skills) != 1 {
		t.Fatalf("history-miner = %+v, want the fresh-init table, disabled", sk)
	}
	if g := cfg.Grants["history"]; len(g.Capabilities) != 1 || g.Capabilities[0] != "local_history_read" || g.Runtime != "local" {
		t.Fatalf("grants.history = %+v", g)
	}

	// Run again: nothing more to add.
	if again, more, err := addMissingSkillBlocks(got, tmpl, historyManifest(t)); err != nil || len(more) != 0 || string(again) != string(got) {
		t.Fatalf("second pass added %v (err %v)", more, err)
	}

	// An existing grant carrying the capability (here revoked) is not
	// shadowed by a new one, and an existing [grants.history] is never
	// widened.
	for _, extra := range []string{
		"[grants.mine]\ncapabilities = [\"local_history_read\"]\nrevoked = true\n",
		"[grants.history]\ncapabilities = [\"sends_notifications\"]\n",
	} {
		in := old + "\n" + extra
		out, added, err := addMissingSkillBlocks([]byte(in), tmpl, historyManifest(t))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Join(added, "; ") != "[skills.history-miner] (disabled)" {
			t.Fatalf("with %q: added %q", extra, added)
		}
		if strings.Count(string(out), "[grants.history]") > strings.Count(in, "[grants.history]") {
			t.Fatalf("a grant was added over an existing one:\n%s", out)
		}
	}
}

// TestApplyAddsMissingSkillTables: update apply writes the tables into
// aeon.toml and lists them in the report the update PR body is built from.
func TestApplyAddsMissingSkillTables(t *testing.T) {
	f := newFixture(t, false)
	cfgPath := filepath.Join(f.ws, "aeon.toml")
	write(t, cfgPath, dropTables(read(t, cfgPath), "skills.history-miner", "skills.history-miner.delegate", "grants.history"))
	gitT(t, f.ws, "commit", "-qam", "older aeon.toml")

	rep, err := Apply(context.Background(), f.opts(ModeHere))
	if err != nil {
		t.Fatal(err)
	}
	cfg := read(t, cfgPath)
	if !strings.Contains(cfg, "[skills.history-miner]\nenabled = false") || !strings.Contains(cfg, "[grants.history]") {
		t.Fatalf("aeon.toml after update lacks the history tables:\n%s", cfg)
	}
	sum := Summary(rep)
	for _, want := range []string{"- aeon.toml added: [skills.history-miner] (disabled)", "- aeon.toml added: [grants.history] (for history-miner)"} {
		if !strings.Contains(sum, want) {
			t.Fatalf("summary lacks %q:\n%s", want, sum)
		}
	}
}
