package tui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
)

// TestStartTokenRoutesByProvider: a non-mintable provider opens the masked paste
// prompt; anthropic takes the browser-mint path (no paste overlay), behind a
// confirm. With no repo to push to (no explicit one, no origin) neither starts.
func TestStartTokenRoutesByProvider(t *testing.T) {
	for _, p := range []string{"grok", "cursor", "zai"} {
		m2, _ := model{}.startToken(p, "acme/widgets")
		mm := m2.(model)
		if !mm.tokenPasteActive || mm.tokenPasteProvider != p || mm.tokenPasteRepo != "acme/widgets" {
			t.Fatalf("%s should open the paste prompt, got active=%v provider=%q repo=%q", p, mm.tokenPasteActive, mm.tokenPasteProvider, mm.tokenPasteRepo)
		}
	}
	// anthropic (via the "claude" alias) mints instead of pasting, once confirmed.
	m2, cmd := model{}.startToken("claude", "acme/widgets")
	mm := m2.(model)
	if mm.tokenPasteActive {
		t.Fatal("anthropic should not open the paste prompt (it mints)")
	}
	if cmd != nil || !mm.confirmActive || mm.confirmKind != "token-mint" || mm.confirmArg != "claude acme/widgets" {
		t.Fatalf("anthropic mint should confirm first, got cmd=%v confirm=%v kind=%q arg=%q", cmd != nil, mm.confirmActive, mm.confirmKind, mm.confirmArg)
	}
	if _, cmd := mm.runConfirmed(); cmd == nil {
		t.Fatal("a confirmed mint should return the handoff command")
	}
	for _, p := range []string{"grok", "claude"} {
		m2, cmd := model{}.startToken(p, "")
		if mm := m2.(model); mm.tokenPasteActive || mm.confirmActive || cmd != nil {
			t.Fatalf("%s with no target repo must not start", p)
		}
	}
}

// TestTokenPasteSubmit: a blank entry is rejected; a real token dispatches a push
// (inflight rises) and closes the prompt. A prompt with no target repo pushes
// nothing, rather than let the CLI pick the origin itself.
func TestTokenPasteSubmit(t *testing.T) {
	enter := tea.KeyMsg{Type: tea.KeyEnter}

	blank := model{tokenPasteActive: true, tokenPasteProvider: "grok", tokenInput: textinput.New()}
	m2, cmd := blank.updateTokenPaste(enter)
	mm := m2.(model)
	if mm.tokenPasteActive || mm.inflight != 0 || cmd != nil {
		t.Fatalf("blank token must be rejected, got active=%v inflight=%d cmd=%v", mm.tokenPasteActive, mm.inflight, cmd != nil)
	}

	ti := textinput.New()
	ti.SetValue("sk-durable-token-value")
	full := model{tokenPasteActive: true, tokenPasteProvider: "grok", tokenPasteRepo: "acme/widgets", tokenInput: ti}
	m3, cmd := full.updateTokenPaste(enter)
	mm3 := m3.(model)
	if mm3.tokenPasteActive {
		t.Fatal("submitting a token should close the prompt")
	}
	if mm3.inflight != 1 || cmd == nil {
		t.Fatalf("submitting a token should dispatch a push, got inflight=%d cmd=%v", mm3.inflight, cmd != nil)
	}

	noRepo := model{tokenPasteActive: true, tokenPasteProvider: "grok", tokenInput: ti}
	m4, cmd := noRepo.updateTokenPaste(enter)
	if mm4 := m4.(model); mm4.inflight != 0 || cmd != nil {
		t.Fatalf("no target repo must push nothing, got inflight=%d cmd=%v", mm4.inflight, cmd != nil)
	}
}

// TestTokenPasteKeys: esc closes the prompt and pushes nothing; ctrl+c quits
// like every other surface and pushes nothing either.
func TestTokenPasteKeys(t *testing.T) {
	ti := textinput.New()
	ti.SetValue("sk-durable-token-value")
	open := model{tokenPasteActive: true, tokenPasteProvider: "grok", tokenPasteRepo: "acme/widgets", tokenInput: ti}

	m2, cmd := open.updateTokenPaste(tea.KeyMsg{Type: tea.KeyEsc})
	if mm := m2.(model); mm.tokenPasteActive || mm.inflight != 0 || cmd != nil {
		t.Fatalf("esc must close the prompt and push nothing, got active=%v inflight=%d cmd=%v", mm.tokenPasteActive, mm.inflight, cmd != nil)
	}

	m3, cmd := open.updateTokenPaste(tea.KeyMsg{Type: tea.KeyCtrlC})
	if !isQuit(cmd) {
		t.Fatal("ctrl+c in the token prompt must quit")
	}
	if mm := m3.(model); mm.inflight != 0 {
		t.Fatalf("ctrl+c must push nothing, got inflight=%d", mm.inflight)
	}
}

// TestTokenPickerOmitsSentinel: the token picker needs a concrete provider, so it
// drops the "let omp choose" row that login/logout keep.
func TestTokenPickerOmitsSentinel(t *testing.T) {
	provs := loginProvidersMsg{providers: []string{"anthropic  Anthropic", "xai-oauth  xAI"}}

	tok := model{activeOverlay: overlayLoginPick, loginAction: "token"}
	m2, _ := tok.handleLoginProviders(provs)
	for _, r := range m2.(model).loginProviders {
		if r == loginPickSentinel {
			t.Fatal("token picker must omit the omp-choose sentinel")
		}
	}

	lg := model{activeOverlay: overlayLoginPick, loginAction: "login"}
	m3, _ := lg.handleLoginProviders(provs)
	if m3.(model).loginProviders[0] != loginPickSentinel {
		t.Fatal("login picker should keep the omp-choose sentinel")
	}
}

// TestTokenSlashCommandRegistered pins that /token is offered in the command list.
func TestTokenSlashCommandRegistered(t *testing.T) {
	found := false
	for _, c := range slashCmds {
		if c.name == "/token" {
			found = true
			if !strings.Contains(c.desc, "CI") {
				t.Fatalf("/token desc should mention CI, got %q", c.desc)
			}
		}
	}
	if !found {
		t.Fatal("/token slash command not registered")
	}
}
