package tui

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/scaffold"
)

// Every command listed in slashCmds (what /help and the autocomplete offer) must
// reach a real case in execSlash. Several feature files hook their commands in
// through grouped cases, so a row whose name never got wired would otherwise
// fall through to "unknown command" with no compile error. Returned commands
// are never executed here, so nothing runs, downloads, or pushes.
func TestEverySlashCmdIsRouted(t *testing.T) {
	dir := t.TempDir()
	if err := scaffold.MustInit(dir, false); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(filepath.Join(dir, "aeon.toml"))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range slashCmds {
		m := model{cfg: cfg}
		m.initChat()
		m.snap = load(cfg)
		m.chatLog = nil
		nm, _ := m.execSlash(c.name)
		for _, ln := range nm.(model).chatLog {
			if strings.Contains(ln, "unknown command") {
				t.Errorf("%s is listed in slashCmds but execSlash does not route it", c.name)
			}
		}
	}
}
