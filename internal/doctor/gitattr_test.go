package doctor

import (
	"errors"
	"strings"
	"testing"
)

// TestGitAttrSourceFindings: on git older than 2.40 the engine silently runs
// without --attr-source, so in-tree .gitattributes (and the drivers they name)
// still apply to its git commands. Doctor must say so, with the git version
// and what is lost; a new enough git gets no finding.
func TestGitAttrSourceFindings(t *testing.T) {
	if got := gitAttrSourceFindings(true, "git version 2.47.0"); len(got) != 0 {
		t.Fatalf("supported git got findings: %v", got)
	}
	got := gitAttrSourceFindings(false, "git version 2.39.5")
	if len(got) != 1 || got[0].Level != "warn" {
		t.Fatalf("old git: want one warn, got %v", got)
	}
	for _, want := range []string{"git version 2.39.5", "--attr-source", "2.40", ".gitattributes", "driver"} {
		if !strings.Contains(got[0].Msg, want) {
			t.Errorf("warning lacks %q: %s", want, got[0].Msg)
		}
	}
	if got := gitAttrSourceFindings(false, ""); len(got) != 1 || !strings.Contains(got[0].Msg, "version unknown") {
		t.Fatalf("unknown version: %v", got)
	}
}

// The fix names a real way to upgrade on the distros whose own git is too old.
func TestGitUpgrade(t *testing.T) {
	for _, c := range []struct{ goos, release, want string }{
		{"darwin", "", "brew install git"},
		{"linux", "ID=ubuntu\nVERSION_CODENAME=jammy\n", "ppa:git-core/ppa"},
		{"linux", "ID=debian\nVERSION_CODENAME=bookworm\n", "apt install -t bookworm-backports git"},
		{"linux", "ID=linuxmint\nID_LIKE=\"ubuntu debian\"\n", "ppa:git-core/ppa"},
		{"linux", "", "git-scm.com"},
	} {
		if got := gitUpgrade(c.goos, c.release); !strings.Contains(got, c.want) {
			t.Errorf("%s %q: %q lacks %q", c.goos, c.release, got, c.want)
		}
	}
}

// TestGitVersionLabel: a git that hung past gitsafe's bound (or did not run)
// shows up in doctor's warning with the reason, not as a hang or a bare blank.
func TestGitVersionLabel(t *testing.T) {
	if got := gitVersionLabel("git version 2.39.5", nil); got != "git version 2.39.5" {
		t.Fatalf("version: got %q", got)
	}
	got := gitVersionLabel("", errors.New("git version: timed out after 5s"))
	if got != "git (version unknown: git version: timed out after 5s)" {
		t.Fatalf("timeout: got %q", got)
	}
	f := gitAttrSourceFindings(false, got)
	if len(f) != 1 || !strings.Contains(f[0].Msg, "timed out after 5s") {
		t.Fatalf("doctor finding lacks the timeout: %v", f)
	}
}
