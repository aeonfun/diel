package tui

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"strings"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"github.com/aeonfun/aeon-next/internal/auth"
	"github.com/aeonfun/aeon-next/internal/config"
)

// The `/token` flow is the in-TUI equivalent of `aeon auth token <provider>
// --repo owner/name`: it pushes a subscription's durable, refresh-free OAuth
// bearer to this workspace's repo as the CI secret the deploy workflow reads, so
// a GitHub instance runs on the subscription instead of a paid API key. The repo
// is the explicit `/token <provider> owner/name` argument, else auto-derived from
// the origin remote (same as the CLI).
//
// There are two paths, split by whether the provider can be minted locally:
//   - anthropic mints via `claude setup-token` (a browser opens). That is an
//     interactive terminal flow, so it is handed the terminal via tea.ExecProcess
//     (authProcess with action "token"), exactly like /login.
//   - every other provider needs a durable token pasted (the CLI reads it on
//     stdin). A full-screen picker cannot also read a pasted secret, so those open
//     the masked token-paste overlay below and feed the entry to the CLI on stdin.

// tokenPushDoneMsg carries the result of a stdin-fed `auth token` push back to the
// dashboard (the paste path). The mint path resolves via loginDoneMsg instead.
type tokenPushDoneMsg struct {
	provider string
	out      string
	err      error
}

// startToken routes a chosen provider to the right token flow: a browser mint for
// anthropic (terminal handoff), or the masked paste overlay for everything else.
// repo is an explicit owner/name target, or "" for the origin remote. An empty
// provider is a programming error here (callers open the picker instead). The
// target is resolved here and must be a GitHub owner/name, or nothing is
// pushed; the mint asks first, naming the secret and the repo, since the
// terminal handoff hides the transcript.
func (m model) startToken(provider, repo string) (tea.Model, tea.Cmd) {
	provider = strings.TrimSpace(provider)
	if provider == "" {
		return m.openLoginPick("token")
	}
	if strings.HasPrefix(provider, "-") {
		m.logErr("invalid provider " + provider + " - usage: /token <provider> [owner/name]")
		m.refreshChatVP()
		return m, nil
	}
	target := tokenTarget(m.cfg, repo)
	if !pushableRepo(target) {
		m.logErr("no repo to push the token to: " + tokenTargetLabel(target))
		m.refreshChatVP()
		return m, nil
	}
	if auth.CanonicalProvider(provider) == "anthropic" {
		return m.askConfirm("token-mint", provider+" "+target, fmt.Sprintf(
			"Mint a Claude Code setup-token for %s (a browser will open) and push it as CI secret %s on %s?",
			auth.CanonicalProvider(provider), auth.TokenSecretName(provider), target))
	}
	return m.openTokenPaste(provider, target)
}

// runTokenMintConfirmed hands the terminal to `aeon auth token <provider>
// --repo <target>` once the operator confirmed. arg is "<provider> <target>",
// both checked by startToken; the target is always passed explicitly, so the
// CLI never falls back to its own origin lookup.
func (m model) runTokenMintConfirmed(arg string) (tea.Model, tea.Cmd) {
	provider, target, _ := strings.Cut(arg, " ")
	if !pushableRepo(target) {
		m.status = "token: no repo to push to"
		m.statusErr = true
		return m, nil
	}
	cmd, err := m.authProcessRepo("token", provider, target)
	if err != nil {
		m.logErr(err.Error())
		m.refreshChatVP()
		return m, nil
	}
	m.chatLog = append(m.chatLog, dimStyle.Render("minting a Claude Code setup-token (a browser will open), then pushing it as CI secret "+auth.TokenSecretName(provider)+" on "+target+"..."))
	m.refreshChatVP()
	return m, cmd
}

// openTokenPaste opens the masked prompt for a provider that needs a durable token
// pasted (grok, cursor, and the rest). repo is the target startToken resolved
// (explicit, else origin); it is shown in the prompt and passed as --repo on
// submit, so the operator sees exactly where the secret will land.
func (m model) openTokenPaste(provider, repo string) (tea.Model, tea.Cmd) {
	ti := textinput.New()
	ti.Placeholder = "paste the durable token"
	ti.EchoMode = textinput.EchoPassword
	ti.Focus()
	m.tokenInput = ti
	m.sizeInputs()
	m.tokenPasteActive = true
	m.tokenPasteProvider = provider
	m.tokenPasteRepo = repo
	return m, textinput.Blink
}

// updateTokenPaste handles keys while the paste prompt is open: enter pushes the
// token, esc cancels, ctrl+c quits (or interrupts a run), everything else edits
// the (masked) field. A blank entry is rejected rather than pushed.
func (m model) updateTokenPaste(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "ctrl+c":
		return m.quitOrInterrupt()
	case "esc":
		m.tokenPasteActive = false
		m.tokenInput.Blur()
		m.tokenPasteProvider = ""
		m.tokenPasteRepo = ""
		m.status = "cancelled"
		m.statusErr = false
		return m, nil
	case "enter":
		token := strings.TrimSpace(m.tokenInput.Value())
		provider, repo := m.tokenPasteProvider, m.tokenPasteRepo
		m.tokenPasteActive = false
		m.tokenInput.Blur()
		m.tokenPasteProvider = ""
		m.tokenPasteRepo = ""
		if token == "" {
			m.logErr("no token entered; nothing pushed")
			m.refreshChatVP()
			return m, nil
		}
		// An empty repo would let the CLI fall back to its own origin lookup,
		// which is not what the prompt showed.
		if !pushableRepo(repo) {
			m.logErr("no repo to push the token to: " + tokenTargetLabel(repo) + "; nothing pushed")
			m.refreshChatVP()
			return m, nil
		}
		m.chatLog = append(m.chatLog, dimStyle.Render("pushing "+provider+" durable token as a CI secret..."))
		m.inflight++
		m.refreshChatVP()
		return m, tea.Batch(tokenPushCmd(m.cfg, provider, repo, token), m.spinner.Tick)
	}
	var cmd tea.Cmd
	m.tokenInput, cmd = m.tokenInput.Update(msg)
	return m, cmd
}

// viewTokenPaste renders the centered masked prompt in the palette's modal style,
// naming the provider and the repo the secret will be set on.
func (m model) viewTokenPaste(w, h int) string {
	boxW := modalBoxW(w)
	target := tokenTargetLabel(m.tokenPasteRepo)
	var b strings.Builder
	b.WriteString(sectionHeader("token - "+m.tokenPasteProvider, boxW, true))
	b.WriteByte('\n')
	// One sentence reflowed to the box width, not two hard-broken halves that
	// left a ragged ~45-column paragraph in a wide box.
	prompt := "Paste a durable " + m.tokenPasteProvider + " token. It is pushed as CI secret " +
		auth.TokenSecretName(m.tokenPasteProvider) + " on " + target + "."
	b.WriteString(inkStyle.Render(ansi.Wordwrap(prompt, boxW, "")))
	b.WriteString("\n\n")
	b.WriteString(m.tokenInput.View())
	b.WriteString("\n\n")
	b.WriteString(helpStyle.Render("enter push  esc cancel  ctrl+c quit  (input hidden)"))
	box := focusedBorder.Width(boxW).Render(b.String())
	return lipgloss.Place(w, h, lipgloss.Center, lipgloss.Center, box)
}

// tokenPushCmd runs `aeon auth token <provider> [--repo owner/name]` with the
// pasted token on the child's stdin (so it never appears in argv or the
// transcript). An empty repo lets the CLI derive it from origin. It re-execs this
// same binary so profile wiring and origin resolution match the CLI exactly.
func tokenPushCmd(cfg *config.File, provider, repo, token string) tea.Cmd {
	return func() tea.Msg {
		self, err := os.Executable()
		if err != nil {
			return tokenPushDoneMsg{provider: provider, err: fmt.Errorf("cannot locate the aeon binary: %v", err)}
		}
		c := exec.Command(self, authArgs("token", provider, repo)...)
		c.Stdin = strings.NewReader(token + "\n")
		if cfg != nil {
			c.Dir = cfg.WorkspaceDir
		}
		var buf bytes.Buffer
		c.Stdout = &buf
		c.Stderr = &buf
		runErr := c.Run()
		return tokenPushDoneMsg{provider: provider, out: buf.String(), err: runErr}
	}
}

// handleTokenPushDone reports the paste-path push result: the CLI's own guidance
// line ("set durable secret X on repo") on success, or its error output on
// failure. The logged-in set is unchanged, so no auth refresh is needed.
func (m model) handleTokenPushDone(msg tokenPushDoneMsg) (tea.Model, tea.Cmd) {
	if m.inflight > 0 {
		m.inflight--
	}
	line := lastNonEmptyLine(msg.out)
	if msg.err != nil {
		if line == "" {
			line = msg.err.Error()
		}
		m.logErr("token push failed: " + line)
	} else {
		if line == "" {
			line = "durable secret set for " + msg.provider
		}
		m.chatLog = append(m.chatLog, okStyle.Render(line))
	}
	m.refreshChatVP()
	return m, nil
}

// lastNonEmptyLine returns the last non-blank line of s, the CLI's most
// informative output (the success/error summary it prints last).
func lastNonEmptyLine(s string) string {
	lines := strings.Split(s, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if t := strings.TrimSpace(lines[i]); t != "" {
			return t
		}
	}
	return ""
}
