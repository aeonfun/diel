package tui

import (
	"fmt"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"github.com/aeonfun/aeon-next/internal/auth"
	"github.com/aeonfun/aeon-next/internal/config"
)

// The login picker is an in-TUI overlay for choosing which provider to log in or
// out of, so the operator never has to remember a provider id or type a slash
// command. It cannot host the OAuth flow itself: omp's `auth-broker login` renders
// its own interactive terminal UI (a spinner, a provider selector, an auto-opened
// browser + localhost callback), and two full-screen TUIs cannot share one
// terminal. So the picker collects the choice, then hands the terminal to the real
// interactive `aeon auth login <provider>` via tea.ExecProcess (authProcess in
// chat.go) and resumes here, refreshing the auth view on return. This is the
// "wrap": the flow is launched from and returns into the dashboard, with the
// picker and the result inline, rather than a bare slash command.

// loginPickSentinel is the first row of the picker: log in without naming a
// provider, letting omp show its own selector. Dispatched as an empty provider.
const loginPickSentinel = "(let omp choose)"

// loginProvidersMsg carries the loginable provider list back to the picker after
// the on-demand fetch (loginProviderList may shell omp, so it runs off the UI
// goroutine). A msg that arrives after the picker closed is dropped by Update.
// err is why the catalog fetch failed, shown in the picker so an empty list is
// never silent.
type loginProvidersMsg struct {
	providers []string
	err       error
}

// authProvidersMsg carries the provider catalog for the chat's /login and /logout
// autocomplete. loginProviderList may shell omp, so it is fetched once off the UI
// goroutine (at startup and after any login/logout) and cached on the model, never
// re-run per keystroke.
type authProvidersMsg struct{ providers []string }

// authProvidersCmd fetches the loginable provider catalog for autocomplete.
// signedInMsg says whether any model provider can be reached, for the
// sidebar's sign-in note.
type signedInMsg struct{ ok bool }

// hasAuth is auth.HasAuth, a var so tests stand in a login. It may shell omp,
// so it runs at startup and after a login, never on the tick.
var hasAuth = auth.HasAuth

func signedInCmd(cfg *config.File) tea.Cmd {
	return func() tea.Msg { return signedInMsg{ok: cfg == nil || hasAuth(cfg)} }
}

func authProvidersCmd(cfg *config.File) tea.Cmd {
	return func() tea.Msg { return authProvidersMsg{providers: loginProviderList(cfg)} }
}

// openLoginPick opens the picker for "login" or "logout" and fetches the provider
// list. The list is shown as a selectable menu; enter dispatches the interactive
// flow for the highlighted provider.
func (m model) openLoginPick(action string) (tea.Model, tea.Cmd) {
	m.activeOverlay = overlayLoginPick
	m.loginAction = action
	m.loginProviders = nil
	m.loginCursor = 0
	m.loginLoading = true
	m.loginErr = ""
	cfg := m.cfg
	return m, func() tea.Msg {
		providers, err := fetchLoginProviders(cfg)
		if action == "logout" && err == nil {
			providers = storedOnly(cfg, providers)
		}
		return loginProvidersMsg{providers: providers, err: err}
	}
}

// handleLoginProviders installs the fetched provider list, prepending the sentinel
// row so "let omp choose" is always available.
func (m model) handleLoginProviders(msg loginProvidersMsg) (tea.Model, tea.Cmd) {
	if m.activeOverlay != overlayLoginPick {
		return m, nil // picker was closed before the fetch landed
	}
	m.loginLoading = false
	m.loginErr = ""
	if msg.err != nil {
		m.loginErr = "provider catalog unavailable (omp auth-broker list): " + oneLine(msg.err.Error())
	}
	// `token` needs a concrete provider, so it omits the "let omp choose" sentinel
	// (login/logout keep it, since omp can run its own selector for those).
	if m.loginAction == "token" {
		m.loginProviders = append([]string(nil), msg.providers...)
	} else {
		m.loginProviders = append([]string{loginPickSentinel}, msg.providers...)
	}
	m.loginCursor = clamp(m.loginCursor, len(m.loginProviders))
	return m, nil
}

// updateLoginPick drives the picker: up/down move the selection, enter hands the
// terminal to the interactive auth flow for the chosen provider, esc cancels,
// ctrl+c quits as it does on every other surface.
func (m model) updateLoginPick(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "ctrl+c":
		return m.quitOrInterrupt()
	case "esc", "q":
		m.activeOverlay = overlayNone
		// No flow starts, so a setup wizard waiting on this login stops waiting:
		// its description must not seed STRATEGY.md on some later auth flow.
		m.cancelSetupLogin()
		return m, nil
	case "up", "k", "ctrl+p":
		if m.loginCursor > 0 {
			m.loginCursor--
		}
		return m, nil
	case "down", "j", "ctrl+n":
		if m.loginCursor < len(m.loginProviders)-1 {
			m.loginCursor++
		}
		return m, nil
	case "enter":
		if m.loginLoading || len(m.loginProviders) == 0 {
			return m, nil
		}
		sel := m.loginProviders[clamp(m.loginCursor, len(m.loginProviders))]
		provider := ""
		if sel != loginPickSentinel {
			provider = strings.Fields(sel)[0] // rows may be "id  name"; the id is first
		}
		// `token` needs a concrete provider (there is no "let omp choose" for a
		// push) and routes through startToken (browser mint vs masked paste).
		if m.loginAction == "token" {
			m.activeOverlay = overlayNone
			if provider == "" {
				m.logErr("pick a provider to push a token for")
				m.refreshChatVP()
				return m, nil
			}
			return m.startToken(provider, "")
		}
		cmd, err := m.authProcess(m.loginAction, provider)
		m.activeOverlay = overlayNone
		if err != nil {
			m.cancelSetupLogin()
			m.logErr(err.Error())
			m.refreshChatVP()
			return m, nil
		}
		target := provider
		if target == "" {
			target = "omp selector"
		}
		m.chatLog = append(m.chatLog, dimStyle.Render("handing over the terminal for "+m.loginAction+" ("+target+")..."))
		m.refreshChatVP()
		return m, cmd
	}
	return m, nil
}

// oneLine collapses an error's whitespace (omp stderr can span lines) so it
// fits one picker row.
func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

// viewLoginPick renders the provider menu centered in the body, gold-bordered.
// The list is windowed around the cursor so a long provider catalog (60+ entries)
// scrolls within the terminal instead of overflowing it, with a position counter
// so the operator knows there is more above or below.
func (m model) viewLoginPick(w, h int) string {
	boxW := modalBoxW(w)
	rowW := boxW - 4 // border + "> " prefix
	if rowW < 4 {
		rowW = 4
	}

	header := sectionHeader(m.loginAction+" - choose a provider", boxW, true)
	hint := helpStyle.Render("↑↓ select  ⏎ continue  esc cancel")

	// The error wraps inside the box (a truncated line hid the real reason past
	// the border); its rows come out of the list's capacity so the box still fits.
	var errLines []string
	if m.loginErr != "" && !m.loginLoading {
		errLines = strings.Split(ansi.Wrap(m.loginErr, boxW, ""), "\n")
		if n := 4; len(errLines) > n {
			errLines = errLines[:n]
			errLines[n-1] = strings.TrimSuffix(truncate(errLines[n-1], boxW-1), "…") + "…"
		}
	}

	var body []string
	switch {
	case m.loginLoading:
		body = append(body, dimStyle.Render("loading providers..."))
	case len(m.loginProviders) == 0:
		body = append(body, errStyle.Render("no providers available"))
	default:
		sel := clamp(m.loginCursor, len(m.loginProviders))
		// Rows the box may hold: total body height minus the border (2), the
		// header, the blank line, the hint, and the position counter.
		capacity := h - 2 - 4 - len(errLines)
		if capacity < 3 {
			capacity = 3
		}
		n := len(m.loginProviders)
		start := 0
		if sel >= capacity {
			start = sel - capacity + 1
		}
		end := start + capacity
		if end > n {
			end = n
			if start = end - capacity; start < 0 {
				start = 0
			}
		}
		for i := start; i < end; i++ {
			row := truncate(m.loginProviders[i], rowW)
			if i == sel {
				body = append(body, selStyle.Width(boxW).Render(truncate("> "+row, boxW)))
			} else {
				body = append(body, inkStyle.Render("  "+row))
			}
		}
		body = append(body, dimStyle.Render(fmt.Sprintf("  %d/%d", sel+1, n)))
	}
	for _, l := range errLines {
		body = append(body, errStyle.Render(l))
	}

	content := header + "\n\n" + strings.Join(body, "\n") + "\n" + hint
	box := focusedBorder.Width(boxW).Render(content)
	return lipgloss.Place(w, h, lipgloss.Center, lipgloss.Center, box)
}

// storedLogins is auth.StoredLogins, a var so tests stand in a vault.
var storedLogins = auth.StoredLogins

// storedOnly keeps the picker rows ("id  Name") of providers the profile holds
// a login for, so /logout offers what can be logged out, not all of omp's
// catalog. An unreadable vault keeps the full list.
func storedOnly(cfg *config.File, rows []string) []string {
	have, known := storedLogins(cfg)
	if !known {
		return rows
	}
	var out []string
	for _, r := range rows {
		id, _, _ := strings.Cut(r, "  ")
		if have[auth.CanonicalProvider(id)] {
			out = append(out, r)
		}
	}
	return out
}
