package tui

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"github.com/aeonfun/aeon-next/internal/auth"
	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/omp"
)

// Regression tests for the setup wizard, the login picker, and /omp setup, from
// a live PTY session of the TUI.

// TestWizardEscKeepsTypedText: esc on a text step applies the text typed on
// that step before finishing, instead of dropping it.
func TestWizardEscKeepsTypedText(t *testing.T) {
	m := newReactModel(t)
	m.startWizard()
	m.wiz.step = stSoulIdentity
	m.loadStep()
	m.wiz.input.SetValue("curious and blunt")
	tm, _ := m.updateWizard(tea.KeyMsg{Type: tea.KeyEsc})
	m = tm.(model)
	if m.wizardActive {
		t.Fatal("esc should finish the wizard")
	}
	b, err := os.ReadFile(filepath.Join(m.cfg.WorkspaceDir, "soul", "SOUL.md"))
	if err != nil || !strings.Contains(string(b), "curious and blunt") {
		t.Fatalf("SOUL.md should hold the text typed before esc: %v %q", err, b)
	}
}

// TestWizardCancelledLoginDropsStrategy: provider auto, a description, esc out
// of the wizard, esc out of the login picker. The pending STRATEGY.md seed is
// dropped then, so a later /logout (or login) never generates STRATEGY.md from
// the stale description.
func TestWizardCancelledLoginDropsStrategy(t *testing.T) {
	m := newReactModel(t)
	m.startWizard()
	m.wiz.ans.Provider = "auto"
	m.wiz.step = stDescribe
	m.loadStep()
	m.wiz.input.SetValue("an agent that ships")
	tm, _ := m.updateWizard(tea.KeyMsg{Type: tea.KeyEsc})
	m = tm.(model)
	if !m.awaitSetupLogin || m.setupStrategy != "an agent that ships" || m.activeOverlay != overlayLoginPick {
		t.Fatalf("wizard should wait on the login picker with the seed; await=%v seed=%q overlay=%v",
			m.awaitSetupLogin, m.setupStrategy, m.activeOverlay)
	}
	tm, _ = m.updateLoginPick(tea.KeyMsg{Type: tea.KeyEsc})
	m = tm.(model)
	if m.awaitSetupLogin || m.setupStrategy != "" {
		t.Fatalf("cancelling the picker must drop the pending seed; await=%v seed=%q", m.awaitSetupLogin, m.setupStrategy)
	}
	for _, action := range []string{"logout", "login"} {
		tm, _ = m.handleLoginDone(loginDoneMsg{action: action})
		mm := tm.(model)
		if mm.inflight != 0 {
			t.Fatalf("a later %s must not generate STRATEGY.md", action)
		}
	}
}

// TestSetupStrategyOnlyAfterLogin: while the wizard waits, only a successful
// login generates STRATEGY.md; a logout or a failed login clears the wait.
func TestSetupStrategyOnlyAfterLogin(t *testing.T) {
	cases := []struct {
		msg  loginDoneMsg
		want bool
	}{
		{loginDoneMsg{action: "logout"}, false},
		{loginDoneMsg{action: "login", err: errors.New("exit 1")}, false},
		{loginDoneMsg{action: "login"}, true},
	}
	for _, c := range cases {
		m := newReactModel(t)
		m.awaitSetupLogin, m.setupStrategy = true, "seed"
		tm, _ := m.handleLoginDone(c.msg)
		mm := tm.(model)
		if got := mm.inflight == 1; got != c.want {
			t.Fatalf("%+v: generated=%v, want %v", c.msg, got, c.want)
		}
		if mm.awaitSetupLogin || mm.setupStrategy != "" {
			t.Fatalf("%+v: the wait must be cleared", c.msg)
		}
	}
}

// TestOMPSetupUnderOverride: with AEON_OMP_PATH set, /omp setup does not
// confirm a download that cannot happen, the setup action refuses without
// calling Ensure, and the overlay names the override instead of /omp setup.
func TestOMPSetupUnderOverride(t *testing.T) {
	t.Setenv(omp.PathEnv, "/opt/omp")
	oldEnsure := ompEnsure
	defer func() { ompEnsure = oldEnsure }()
	calls := 0
	ompEnsure = func(string, bool) (string, error) { calls++; return "/opt/omp", nil }

	tm, cmd := newReactModel(t).execSlash("/omp setup")
	m := tm.(model)
	if m.confirmActive || cmd != nil || !strings.Contains(m.status, ompOverrideNote) {
		t.Fatalf("/omp setup under the override must refuse up front; confirm=%v status=%q", m.confirmActive, m.status)
	}
	msg := ompSetupCmd(nil)().(actionMsg)
	if !msg.isErr || !strings.Contains(msg.status, ompOverrideNote) || calls != 0 {
		t.Fatalf("setup under the override = %+v (Ensure calls %d)", msg, calls)
	}
	out := ansi.Strip(renderOMP(omp.Resolution{Pinned: "18.1.22", Path: "/opt/omp", Source: "env", Version: "18.1.11"}))
	if !strings.Contains(out, ompOverrideNote) || strings.Contains(out, "/omp setup") {
		t.Fatalf("override mismatch should name the override, not /omp setup:\n%s", out)
	}
}

// TestOMPSetupReportsResolved: after Ensure the status reports the omp that
// actually resolves; one that still does not match the pin is an error naming
// its real version, not a "ready" claim.
func TestOMPSetupReportsResolved(t *testing.T) {
	t.Setenv(omp.PathEnv, "")
	oldEnsure, oldInspect := ompEnsure, ompInspect
	defer func() { ompEnsure, ompInspect = oldEnsure, oldInspect }()
	ompEnsure = func(string, bool) (string, error) { return "/cache/omp", nil }
	ompInspect = func(string) omp.Resolution {
		return omp.Resolution{Pinned: "18.1.22", Path: "/usr/bin/omp", Source: "path", Version: "18.1.11"}
	}
	msg := ompSetupCmd(nil)().(actionMsg)
	if !msg.isErr || !strings.Contains(msg.status, "18.1.11") || strings.Contains(msg.status, "ready") {
		t.Fatalf("a mismatch after setup must be reported, got %+v", msg)
	}
}

// TestLoginPickerShowsCatalogError: when omp auth-broker list fails, the picker
// says so under "(let omp choose)" instead of silently showing only that row.
func TestLoginPickerShowsCatalogError(t *testing.T) {
	old := loginCatalog
	defer func() { loginCatalog = old }()
	loginCatalog = func(*config.File) ([]auth.Provider, error) { return nil, errors.New("omp: exec: not found") }

	tm, cmd := newReactModel(t).openLoginPick("login")
	tm, _ = tm.(model).Update(cmd())
	m := tm.(model)
	if len(m.loginProviders) != 1 || m.loginProviders[0] != loginPickSentinel {
		t.Fatalf("picker rows = %v", m.loginProviders)
	}
	out := ansi.Strip(m.viewLoginPick(120, 30))
	if !strings.Contains(out, "provider catalog unavailable") || !strings.Contains(out, "not found") {
		t.Fatalf("picker should show the fetch error:\n%s", out)
	}
}

// TestLoginPickerCtrlCQuits: the picker swallowed ctrl+c, the one key that
// quits from every other surface.
func TestLoginPickerCtrlCQuits(t *testing.T) {
	m := newReactModel(t)
	m.activeOverlay = overlayLoginPick
	m.loginAction = "login"
	_, cmd := m.updateLoginPick(tea.KeyMsg{Type: tea.KeyCtrlC})
	if cmd == nil {
		t.Fatal("ctrl+c in the login picker did nothing")
	}
	if _, ok := cmd().(tea.QuitMsg); !ok {
		t.Fatal("ctrl+c in the login picker did not quit")
	}
}
