package due

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/gitpub"
	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/skill"
)

// TestRunsOnRuntimeExecutorOwner: a pinned skill is scheduled only on its
// runtime whoever owns the schedule; an unpinned one only on the owner, so the
// same slot never runs on both executors.
func TestRunsOnRuntimeExecutorOwner(t *testing.T) {
	for _, c := range []struct {
		runtime, exec, owner string
		want                 bool
	}{
		{"local", "local", "local", true},
		{"local", "local", "actions", true},
		{"local", "actions", "actions", false},
		{"local", "actions", "local", false},
		{"actions", "actions", "actions", true},
		{"actions", "actions", "local", true},
		{"actions", "local", "local", false},
		{"actions", "local", "actions", false},
		{"any", "actions", "actions", true},
		{"any", "local", "actions", false},
		{"any", "local", "local", true},
		{"any", "actions", "local", false},
		{"", "local", "local", true},
		{"", "actions", "local", false},
	} {
		s := &skill.Skill{Name: "x", Runtime: c.runtime}
		if got := RunsOn(s, c.exec, c.owner); got != c.want {
			t.Errorf("RunsOn(runtime=%q, exec=%s, owner=%s) = %v, want %v", c.runtime, c.exec, c.owner, got, c.want)
		}
	}
}

func TestItemsOnlyReturnsThisExecutorsSkills(t *testing.T) {
	cfg := &config.File{Scheduler: config.Scheduler{Timezone: "UTC", CatchUpHours: 12}}
	var skills []*skill.Skill
	for _, rt := range []string{"local", "actions", "any"} {
		skills = append(skills, &skill.Skill{Name: rt, Enabled: true, Schedule: "0 8 * * *", OnMissed: "catch_up", Runtime: rt})
	}
	now := time.Date(2026, 9, 1, 8, 5, 0, 0, time.UTC)
	for _, c := range []struct {
		exec, owner string
		want        []string
	}{
		{"local", "local", []string{"local", "any"}},
		{"local", "actions", []string{"local"}},
		{"actions", "actions", []string{"actions", "any"}},
		{"actions", "local", []string{"actions"}},
	} {
		items, err := itemsOn(cfg, skills, map[string]ledger.CronEntry{}, now, c.exec, c.owner)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, it := range items {
			got = append(got, it.Name)
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("exec=%s owner=%s: due %v, want %v", c.exec, c.owner, got, c.want)
		}
	}
}

func TestOwnerResolution(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}
	// An ssh that resolves gh-alias and github.com-work to github.com, as a Host
	// block in ~/.ssh/config does, and leaves every other host as it is. Only
	// ssh is faked; git stays on PATH.
	bin := t.TempDir()
	script := "#!/bin/sh\nfor a; do h=$a; done\ncase $h in gh-alias|github.com-work) echo \"hostname github.com\";; *) echo \"hostname $h\";; esac\n"
	if err := os.WriteFile(filepath.Join(bin, "ssh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	// A /bin/sh fake on a loaded machine must not be killed at the bound and
	// read as unknown.
	t.Cleanup(gitpub.SetSSHResolveTimeout(time.Minute))
	for _, c := range []struct {
		name     string
		set      string
		actions  bool
		origin   string
		workflow bool
		want     string
	}{
		{"set local wins over workflow", "local", false, "https://github.com/o/r.git", true, "local"},
		{"set actions wins on a bare laptop", "actions", false, "", false, "actions"},
		{"unset on an Actions job", "", true, "", false, "actions"},
		{"unset with workflow and GitHub origin", "", false, "git@github.com:o/r.git", true, "actions"},
		{"unset with workflow, no origin", "", false, "", true, "local"},
		{"unset with workflow, non-GitHub origin", "", false, "/srv/repo", true, "local"},
		{"unset with GitHub origin, no workflow", "", false, "https://github.com/o/r", false, "local"},
		// #513: every form of a GitHub origin must resolve "actions" on the
		// laptop too, since an Actions tick always owns; a "local" here means
		// both machines run the schedule.
		{"unset with workflow, ssh config alias origin", "", false, "git@gh-alias:o/r.git", true, "actions"},
		{"unset with workflow, ssh URL alias origin", "", false, "ssh://git@gh-alias/o/r.git", true, "actions"},
		{"unset with workflow, github.com-work alias origin", "", false, "git@github.com-work:o/r.git", true, "actions"},
		{"unset with workflow, ssh.github.com:443 origin", "", false, "ssh://git@ssh.github.com:443/o/r", true, "actions"},
		{"unset with workflow, www.github.com origin", "", false, "https://www.github.com/o/r", true, "actions"},
		{"unset with workflow, ghe.com tenant origin", "", false, "https://acme.ghe.com/o/r", true, "actions"},
		{"unset with workflow, ssh alias to another host", "", false, "git@gitlab-alias:o/r.git", true, "local"},
		// Self-hosted GitHub Enterprise Server cannot be told from any other
		// host; doctor warns that it needs [scheduler] owner.
		{"unset with workflow, self-hosted GHE origin", "", false, "https://ghe.corp.example/o/r", true, "local"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if c.actions {
				t.Setenv("GITHUB_ACTIONS", "true")
			} else {
				t.Setenv("GITHUB_ACTIONS", "")
			}
			cfg := &config.File{WorkspaceDir: ownerRepo(t, c.origin, c.workflow), Scheduler: config.Scheduler{Owner: c.set}}
			got, why := Owner(cfg)
			if got != c.want || why == "" {
				t.Fatalf("Owner = %q (%s), want %q", got, why, c.want)
			}
			if OwnsSchedule(cfg) != (got == ledger.CurrentExecutor()) {
				t.Fatalf("OwnsSchedule disagrees with Owner %q on %s", got, ledger.CurrentExecutor())
			}
		})
	}
}

// ownerRepo is a git repo with origin (none when "") and, when workflow, the
// scaffolded Actions workflow.
func ownerRepo(t *testing.T, origin string, workflow bool) string {
	t.Helper()
	dir := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	run("init", "-q")
	if origin != "" {
		run("remote", "add", "origin", origin)
	}
	if workflow {
		wf := filepath.Join(dir, ".github", "workflows", "aeon.yml")
		if err := os.MkdirAll(filepath.Dir(wf), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(wf, []byte("on: {}\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// TestOwnerSSHAliasHang (#555): an ssh alias origin whose `ssh -G` does not
// answer in time is unknown, not "not GitHub". With the workflow present the
// owner stays Actions, as it would with a fast ssh, so the laptop does not
// schedule alongside the Actions tick; with no workflow it stays local. The
// answer is cached, so repeated Owner calls in one tick agree without waiting
// again.
func TestOwnerSSHAliasHang(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}
	sleep := "/bin/sleep"
	if _, err := os.Stat(sleep); err != nil {
		t.Skip("no /bin/sleep")
	}
	t.Setenv("GITHUB_ACTIONS", "")
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "ssh"), []byte("#!/bin/sh\nexec "+sleep+" 30\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Cleanup(gitpub.SetSSHResolveTimeout(300 * time.Millisecond))

	cfg := &config.File{WorkspaceDir: ownerRepo(t, "git@slow-alias:o/r.git", true)}
	for i := range 3 {
		start := time.Now()
		got, why := Owner(cfg)
		if got != "actions" || !strings.Contains(why, "ssh -G for slow-alias did not answer, assuming GitHub") {
			t.Fatalf("call %d: Owner = %q (%s), want actions assumed for the unanswered alias", i, got, why)
		}
		if d := time.Since(start); i > 0 && d > time.Second {
			t.Fatalf("call %d took %s, want the cached answer", i, d)
		}
	}
	if got, why := Owner(&config.File{WorkspaceDir: ownerRepo(t, "git@slow-alias:o/r.git", false)}); got != "local" {
		t.Fatalf("no workflow: Owner = %q (%s), want local", got, why)
	}
}

// TestItemsFollowsResolvedOwner: Items reads this process's executor and the
// configured owner, so a laptop whose instance names Actions the owner has
// nothing unpinned due.
func TestItemsFollowsResolvedOwner(t *testing.T) {
	t.Setenv("GITHUB_ACTIONS", "")
	skills := []*skill.Skill{{Name: "any", Enabled: true, Schedule: "0 8 * * *", OnMissed: "catch_up", Runtime: "any"}}
	now := time.Date(2026, 9, 1, 8, 5, 0, 0, time.UTC)
	for owner, want := range map[string]int{"local": 1, "actions": 0} {
		cfg := &config.File{WorkspaceDir: t.TempDir(), Scheduler: config.Scheduler{Timezone: "UTC", CatchUpHours: 12, Owner: owner}}
		items, err := Items(cfg, skills, map[string]ledger.CronEntry{}, now)
		if err != nil || len(items) != want {
			t.Fatalf("owner %s: items %+v err %v, want %d", owner, items, err, want)
		}
	}
}
