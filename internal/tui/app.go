package tui

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/help"
	"github.com/charmbracelet/bubbles/key"
	"github.com/charmbracelet/bubbles/spinner"
	"github.com/charmbracelet/bubbles/textinput"
	"github.com/charmbracelet/bubbles/viewport"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/mattn/go-isatty"

	"github.com/aeonfun/aeon-next/internal/chat"
	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/ledger"
	"github.com/aeonfun/aeon-next/internal/runner"
	"github.com/aeonfun/aeon-next/internal/skill"
	"github.com/aeonfun/aeon-next/internal/version"
)

// panel identifies which region holds focus: the skill roster, the run history,
// or the chat input. Chat is the default (the main panel), so the operator can
// type a settings request immediately; tab rotates focus to the two top lists.
type panel int

const (
	focusSkills panel = iota
	focusRuns
	focusChat
)

// nextFocus cycles skills -> runs -> chat -> skills. Chat is the main panel, so
// it is the default focus; tab rotates up to the roster and run history.
func nextFocus(f panel) panel {
	switch f {
	case focusSkills:
		return focusRuns
	case focusRuns:
		return focusChat
	default:
		return focusSkills
	}
}

// keyMap is the dashboard's binding set. It satisfies help.KeyMap so the footer
// can render the same bindings the Update loop acts on, keeping help honest.
type keyMap struct {
	Up       key.Binding
	Down     key.Binding
	Focus    key.Binding
	Run      key.Binding
	RunVar   key.Binding
	Output   key.Binding
	Console  key.Binding
	Detail   key.Binding
	Trace    key.Binding
	Perms    key.Binding
	React    key.Binding
	Toggle   key.Binding
	Watchdog key.Binding
	Cancel   key.Binding
	Chat     key.Binding
	Refresh  key.Binding
	Palette  key.Binding
	Sidebar  key.Binding
	Help     key.Binding
	Quit     key.Binding
}

func (k keyMap) ShortHelp() []key.Binding {
	return []key.Binding{k.Focus, k.Run, k.Detail, k.Output, k.Chat, k.Refresh, k.Palette, k.Help, k.Quit}
}

// FullHelp only completes help.KeyMap: the footer never sets ShowAll, and the
// full key reference behind `?` is keyHelpText.
func (k keyMap) FullHelp() [][]key.Binding { return nil }

func defaultKeys() keyMap {
	return keyMap{
		Up:       key.NewBinding(key.WithKeys("up", "k"), key.WithHelp("up/k", "up")),
		Down:     key.NewBinding(key.WithKeys("down", "j"), key.WithHelp("down/j", "down")),
		Focus:    key.NewBinding(key.WithKeys("tab"), key.WithHelp("tab", "focus skills/runs/chat")),
		Run:      key.NewBinding(key.WithKeys("enter"), key.WithHelp("enter", "run skill / open run output")),
		RunVar:   key.NewBinding(key.WithKeys("v"), key.WithHelp("v", "run skill with var (skills list)")),
		Output:   key.NewBinding(key.WithKeys("o"), key.WithHelp("o", "output")),
		Console:  key.NewBinding(key.WithKeys("L"), key.WithHelp("L", "run console (focused run, or the skill's latest)")),
		Detail:   key.NewBinding(key.WithKeys("d"), key.WithHelp("d", "detail")),
		Trace:    key.NewBinding(key.WithKeys("t"), key.WithHelp("t", "trace (focused run, or the skill's latest)")),
		Perms:    key.NewBinding(key.WithKeys("e"), key.WithHelp("e", "skill permissions")),
		React:    key.NewBinding(key.WithKeys("+", "-"), key.WithHelp("+/-", "react up/down (runs list)")),
		Toggle:   key.NewBinding(key.WithKeys("x"), key.WithHelp("x", "enable/disable skill")),
		Watchdog: key.NewBinding(key.WithKeys("w"), key.WithHelp("w", "watchdog")),
		Cancel:   key.NewBinding(key.WithKeys("ctrl+x"), key.WithHelp("ctrl+x", "cancel run")),
		Chat:     key.NewBinding(key.WithKeys("c"), key.WithHelp("c", "settings chat")),
		Refresh:  key.NewBinding(key.WithKeys("r"), key.WithHelp("r", "refresh")),
		Palette:  key.NewBinding(key.WithKeys("p", "ctrl+p"), key.WithHelp("p/ctrl+p", "commands")),
		Sidebar:  key.NewBinding(key.WithKeys("ctrl+d"), key.WithHelp("ctrl+d", "toggle status sidebar")),
		Help:     key.NewBinding(key.WithKeys("?"), key.WithHelp("?", "help")),
		Quit:     key.NewBinding(key.WithKeys("q", "ctrl+c"), key.WithHelp("q/ctrl+c", "quit")),
	}
}

// model is the whole dashboard state: the last snapshot, the run cursor, and the
// palette/help/spinner sub-widgets. A zero value is a valid, inert model (the
// quit key still works) so tests can construct model{} directly.
type model struct {
	cfg    *config.File
	width  int
	height int

	snap        snapshot
	focus       panel
	cursor      int // runs list cursor
	skillCursor int // skills list cursor

	// runFilter narrows the runs list to a case-insensitive substring match on a
	// run's skill or status; runFiltering is true while the operator is typing it
	// (`/` on the runs list). The cursor and every run action operate on the
	// filtered view, so detail/trace/react/output act on what is shown.
	runFilter    string
	runFiltering bool

	spinner   spinner.Model
	helpModel help.Model
	keys      keyMap

	paletteOpen   bool
	paletteInput  textinput.Model
	paletteItems  []paletteItem
	paletteCursor int

	outputOpen  bool
	output      viewport.Model
	outputTitle string

	// live run console: consoleActive draws it over the dashboard, consoleSkill is
	// the skill it watches, consoleStart is when the operator launched the run (for
	// the elapsed clock), and consoleVP scrolls the status header + live output. A
	// dedicated 1s tick refreshes it while a run is in flight (see console.go).
	consoleActive bool
	consoleSkill  string
	consoleStart  time.Time
	consoleVP     viewport.Model
	// consoleRunID pins the console to one run once known; consoleLive marks a
	// console opened for a launch, which binds only to a record created at or
	// after consoleStart so it never shows the previous run as the new one.
	consoleRunID string
	consoleLive  bool
	// consoleFailed is the error of a launch that failed before its run reached
	// the ledger (a refused resume, a lock error); the console shows it instead
	// of "starting" forever.
	consoleFailed   string
	consoleFailedAt time.Time

	// confirm modal state: a y/n gate over the impactful fire-instantly actions
	// (skill toggle, watchdog, sync). confirmKind/Arg carry what runConfirmed
	// dispatches once the operator says yes; confirmPrompt is the question shown.
	confirmActive bool
	confirmPrompt string
	confirmKind   string
	confirmArg    string

	// var-input modal state: a one-line text prompt opened with `v` on the skills
	// list (and the palette) so an operator can give a var-taking skill a topic
	// without dropping to chat (issue #166). varInputSkill is the skill it will
	// launch on submit; an empty submit falls back to the per-skill config default.
	varInputActive bool
	varInputSkill  string
	varInput       textinput.Model

	// token-paste modal state: a masked one-line prompt for `/token <provider>`
	// when the provider is not mintable (anthropic mints via a browser handoff;
	// grok/cursor/etc. need a durable token pasted). On submit the token is fed to
	// `aeon auth token <provider>` on stdin and pushed as the CI secret.
	// tokenPasteRepo is the resolved target (explicit owner/name, else origin).
	tokenPasteActive   bool
	tokenPasteProvider string
	tokenPasteRepo     string
	tokenInput         textinput.Model

	// activeOverlay is the full-body detail view drawn over the dashboard, or
	// overlayNone. overlayVP scrolls its content; overlayArg is the subject (a run
	// id / skill name) so a reload rebuilds the same loader.
	activeOverlay overlay
	overlayVP     viewport.Model
	overlayTitle  string
	overlayArg    string

	// overlayRaw is the last-loaded unfiltered overlay content; overlayFilter is
	// the active case-insensitive line filter (`/` in the overlay) and
	// overlayFiltering is true while the operator is typing it. Keeping the raw
	// content lets a reload or a filter edit re-derive the visible lines without
	// re-fetching.
	overlayRaw       string
	overlayFilter    string
	overlayFiltering bool

	// login picker state (overlayLoginPick): the action ("login"/"logout"), the
	// fetched provider menu, and its cursor.
	loginAction    string
	loginProviders []string
	loginCursor    int
	loginLoading   bool
	loginErr       string // why the provider catalog fetch failed, shown in the picker

	// authProviders is the cached provider catalog ("id  name" rows) that backs the
	// /login and /logout argument autocomplete. Fetched once at startup and after
	// any login/logout, never per keystroke (loginProviderList may shell omp).
	authProviders []string
	// signedOut is set once a check found no model login; the sidebar then
	// says how to sign in.
	signedOut bool

	chatVP        viewport.Model
	chatInput     textinput.Model
	chatSession   *chat.Session
	chatLog       []string
	chatDraft     string
	chatEvents    chan tea.Msg
	chatStreaming bool
	chatStart     time.Time // when the current stream began, for the elapsed timer
	chatCancel    context.CancelFunc
	// chatPending is an aeon.toml edit the settings assistant made, held until
	// the operator confirms it (chat-apply); aeon.toml keeps its old bytes
	// until then.
	chatPending *chat.Pending

	// chatHistory records every submitted input line (oldest first) for up/down
	// recall; chatHistIdx indexes it, and == len(chatHistory) means "not navigating
	// / at the live input". chatRevSearch/chatRevQuery drive the ctrl+r reverse-
	// incremental search, and chatRevSaved restores the input when esc aborts it.
	chatHistory   []string
	chatHistIdx   int
	chatRevSearch bool
	chatRevQuery  string
	chatRevSaved  string

	// frame advances on every spinner tick (~10/s) while something is working; it
	// drives the shimmer band and the animated ellipsis on the "working" line.
	frame         int
	chatAcCursor  int  // selected row in the slash-command autocomplete popup
	chatAcDismiss bool // esc dismissed the popup; it stays hidden until the next edit
	// chatAcMoved is true once the operator moved the popup selection with the
	// arrows (or ctrl+p/ctrl+n) since the last edit. Only then does enter act on
	// the highlighted row; otherwise enter runs the typed line as-is, so the
	// popup's first row never silently completes an optional argument or
	// resolves an ambiguous id.
	chatAcMoved bool
	// chatCancelled marks that the operator cancelled the in-flight settings turn
	// (esc or ctrl+c), so its settle reads "turn cancelled" rather than the
	// SIGKILL error the cancel produces.
	chatCancelled bool
	chatScrolled  bool // operator scrolled off the transcript tail; pauses auto-pin

	// inflight counts async operations that each settle with exactly one actionMsg.
	// A shared bool could not tell concurrent ops apart, so a busy-rejected second
	// run cleared the working indicator while the first was still executing; a
	// counter keeps the indicator up until the last in-flight op settles.
	inflight int
	// runCancel cancels the in-flight skill run (nil when none); quitting marks a
	// quit that is waiting for that run to settle a terminal record before exiting,
	// so quitting mid-run no longer abandons the goroutine as a ghost "running".
	runCancel context.CancelFunc
	quitting  bool

	// runQueue holds runs waiting to start (FIFO). Because runs are serialized
	// by the workspace lock, a manual run launched while one is in flight is
	// parked here and auto-dispatched by the pump when the lock frees, instead
	// of being rejected as busy. Each entry keeps its granted critical-run
	// confirmation and operator var so neither is lost while the run waits
	// (issues #168, #166).
	runQueue []runReq
	// pendingRun holds a critical run awaiting the operator's confirmation in the
	// modal, so the confirmed relaunch keeps its var and other fields intact.
	pendingRun runReq

	// status is the footer notice from the last action; statusAt is when it was
	// set, so it expires (statusVisible) and the keybar comes back. Errors and
	// busy/queue notices are also copied into the transcript (noteStatus).
	status      string
	statusErr   bool
	statusAt    time.Time
	showSidebar bool

	// splashActive draws the full-screen AEON wordmark splash over everything on
	// launch; the first key press (bar ctrl+c, which quits) dismisses it and reveals
	// the dashboard (or the first-run wizard underneath it).
	splashActive bool

	// first-run setup wizard: active on a freshly scaffolded workspace, it walks
	// the operator through provider/strategy/voice/toggles and applies the same
	// aeon.toml edits `aeon init` does, then drops into the dashboard.
	wizardActive bool
	wiz          wizardState

	// awaitSetupLogin marks that a wizard-triggered login is in flight; when it
	// lands, handleLoginDone generates STRATEGY.md from setupStrategy (the
	// wizard's one-line description) if login succeeded and a seed was given.
	awaitSetupLogin bool
	setupStrategy   string
}

// selectedRun is the run under the cursor, or nil when the ledger is empty or the
// cursor is out of range (both happen during the first paint and after reloads).
// The cursor indexes the filtered view, so the selection tracks what viewRuns
// shows when a filter is active.
func (m *model) selectedRun() *ledger.Record {
	runs := m.filteredRuns()
	if m.cursor < 0 || m.cursor >= len(runs) {
		return nil
	}
	return runs[m.cursor]
}

// filteredRuns is the run history narrowed by the active filter: a case-
// insensitive substring match on a run's skill, its raw ledger status, or the
// status the list shows ("skipped", "interrupted"). An empty filter (the
// common case) returns the full history, so the cursor and every run action -
// detail, trace, react, output - operate on exactly what viewRuns renders.
func (m model) filteredRuns() []*ledger.Record {
	if strings.TrimSpace(m.runFilter) == "" {
		return m.snap.runs
	}
	q := strings.ToLower(m.runFilter)
	var out []*ledger.Record
	for _, r := range m.snap.runs {
		if strings.Contains(strings.ToLower(r.Skill), q) || strings.Contains(strings.ToLower(r.Status), q) ||
			strings.Contains(strings.ToLower(runStatusLabel(r)), q) {
			out = append(out, r)
		}
	}
	return out
}

// shortRunID is the short, referenceable handle for a run: the trailing hex
// segment of a "run_<ts>_<skill>_<hex>" id (unique per run), or the whole id when
// it has no segments. This is what the runs list shows and what /trace, /detail,
// and /react accept as an explicit id.
func shortRunID(id string) string {
	if i := strings.LastIndex(id, "_"); i >= 0 && i < len(id)-1 {
		return id[i+1:]
	}
	return id
}

// runRef resolves a run reference typed on the command line to a record, or nil
// when it matches nothing or is ambiguous (resolveRun says which).
func (m model) runRef(ref string) *ledger.Record {
	r, _ := m.resolveRun(ref)
	return r
}

// errAmbiguousRun prefixes a reference that matched more than one run.
const errAmbiguousRun = "ambiguous run id"

// resolveRun resolves a run reference against the full (unfiltered) history, so
// a run is reachable by id even when the list is filtered. It accepts, in order:
// the exact full id, the exact short handle, then a UNIQUE prefix of the short
// handle or of the full id. A bare substring is never enough: the timestamp in
// "run_<ts>_<skill>_<hex>" would let `/choose a 12` land on whichever run was
// stamped with a 12. More than one match is an "ambiguous run id" error naming
// the candidates; none is a "no such run" error.
func (m model) resolveRun(ref string) (*ledger.Record, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return nil, fmt.Errorf("no such run")
	}
	for _, r := range m.snap.runs {
		if r.ID == ref {
			return r, nil
		}
	}
	var exact, prefix []*ledger.Record
	for _, r := range m.snap.runs {
		short := shortRunID(r.ID)
		switch {
		case short == ref:
			exact = append(exact, r)
		case strings.HasPrefix(short, ref) || strings.HasPrefix(r.ID, ref):
			prefix = append(prefix, r)
		}
	}
	hits := exact
	if len(hits) == 0 {
		hits = prefix
	}
	switch len(hits) {
	case 0:
		return nil, fmt.Errorf("no such run: %s", ref)
	case 1:
		return hits[0], nil
	}
	names := make([]string, 0, len(hits))
	for i, r := range hits {
		if i == 5 {
			names = append(names, fmt.Sprintf("+%d more", len(hits)-i))
			break
		}
		names = append(names, shortRunID(r.ID)+" "+r.Skill)
	}
	return nil, fmt.Errorf("%s %s (matches %s)", errAmbiguousRun, ref, strings.Join(names, ", "))
}

// noRunMsg is the error line for a run reference that did not resolve: the
// ambiguity (with candidates) when ref matched several runs, otherwise the miss.
func (m model) noRunMsg(ref string) string {
	if _, err := m.resolveRun(ref); err != nil {
		return err.Error()
	}
	return "no such run: " + ref
}

// explicitRunArg is the explicit run reference in fields[i], or "" when absent.
func explicitRunArg(fields []string, i int) string {
	if len(fields) > i {
		return strings.TrimSpace(fields[i])
	}
	return ""
}

// focusedRun is the run the list keys act on: the selected run when the runs
// list has focus, else the highlighted skill's latest run. nil when neither
// exists.
func (m *model) focusedRun() *ledger.Record {
	if m.focus == focusRuns {
		return m.selectedRun()
	}
	if s := m.selectedSkill(); s != nil {
		return m.latestRunOf(s.Name)
	}
	return nil
}

// latestRunOf is skill's newest run in the ledger, or nil.
func (m *model) latestRunOf(skill string) *ledger.Record {
	for _, r := range m.snap.runs {
		if r.Skill == skill {
			return r
		}
	}
	return nil
}

// selectedSkill is the skill under the cursor, or nil when the roster is empty.
func (m *model) selectedSkill() *skill.Skill {
	if m.skillCursor < 0 || m.skillCursor >= len(m.snap.skills) {
		return nil
	}
	return m.snap.skills[m.skillCursor]
}

// Run starts the dashboard. Off a TTY (CI, pipes) it falls back to the plain
// Screen/Loop reader so `aeon tui` still does something useful there.
// firstRun is set when the workspace was just scaffolded, so the setup wizard
// opens automatically over the dashboard.
func Run(cfg *config.File, firstRun bool) error {
	if !isatty.IsTerminal(os.Stdin.Fd()) {
		return Loop(cfg, os.Stdin, os.Stdout)
	}
	sp := spinner.New()
	sp.Spinner = spinner.Dot
	sp.Style = okStyle
	m := model{
		cfg:          cfg,
		keys:         defaultKeys(),
		helpModel:    help.New(),
		spinner:      sp,
		showSidebar:  true,
		focus:        focusChat, // chat is the main panel; start ready to type
		splashActive: true,      // AEON splash on launch; any key drops into the board
	}
	m.initChat()
	if firstRun {
		m.startWizard()
	}
	// Seed the first snapshot synchronously so the opening frame is populated
	// rather than an empty flash before the first async load lands.
	m.snap = load(cfg)
	p := tea.NewProgram(m, tea.WithAltScreen())
	_, err := p.Run()
	return err
}

func (m model) Init() tea.Cmd {
	cmds := []tea.Cmd{tick(), m.spinner.Tick, loadCmd(m.cfg), textinput.Blink, authProvidersCmd(m.cfg), signedInCmd(m.cfg), pullCmd(m.cfg)}
	if m.wizardActive {
		cmds = append(cmds, wizProvidersCmd(m.cfg)) // populate the provider dropdown
	}
	return tea.Batch(cmds...)
}

// update is the message dispatch behind Update (status.go), which wraps it with
// the shared status stamping and transcript bookkeeping.
func (m model) update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.height = msg.Height
		m.showSidebar = msg.Width >= 90
		m.syncViewports()
		m.sizeInputs()
		if m.activeOverlay != overlayNone && m.activeOverlay != overlayLoginPick {
			// Re-fold the open overlay to the new width so a resize never clips a
			// line off the right edge (or leaves it wrapped narrower than it fits).
			m.overlayVP.SetContent(wrapToWidth(filterLines(m.overlayRaw, m.overlayFilter), m.overlayWrapWidth()))
		}
		m.refreshChatVP()
		return m, nil

	case chatDeltaMsg:
		return m.handleChatDelta(msg)

	case chatDoneMsg:
		return m.handleChatDone(msg)

	case loginDoneMsg:
		return m.handleLoginDone(msg)

	case loginProvidersMsg:
		return m.handleLoginProviders(msg)

	case tokenPushDoneMsg:
		return m.handleTokenPushDone(msg)

	case packResultMsg:
		return m.handlePackResult(msg)

	case authProvidersMsg:
		m.authProviders = msg.providers
		return m, nil

	case signedInMsg:
		m.signedOut = !msg.ok
		return m, nil

	case wizProvidersMsg:
		m.mergeProviders(msg.providers)
		return m, nil

	case overlayLoadedMsg:
		// Drop a result whose overlay is no longer open (the operator moved on
		// before a slow fetch landed). Keep the raw content so a filter edit or a
		// reload can re-derive the visible lines, and re-apply any active filter.
		if msg.which == m.activeOverlay {
			m.overlayRaw = msg.content
			m.overlayVP.SetContent(wrapToWidth(filterLines(msg.content, m.overlayFilter), m.overlayWrapWidth()))
			if overlayOpensAtBottom(msg.which) {
				m.overlayVP.GotoBottom() // a log tail reads newest-last
			} else {
				m.overlayVP.GotoTop()
			}
		}
		return m, nil

	case tickMsg:
		// After the usual refresh, drain the run queue: a run parked while the lock
		// was busy auto-starts here once the lock frees. pumpQueue is a no-op unless
		// a run is queued and no run is in flight.
		cmd := tea.Batch(tick(), loadCmd(m.cfg))
		var pumpCmd tea.Cmd
		m, pumpCmd = m.pumpQueue()
		return m, tea.Batch(cmd, pumpCmd)

	case consoleTickMsg:
		if !m.consoleActive {
			return m, nil
		}
		// Refresh the console body every second so the status header and live output
		// track the run. Keep the fast tick going only while the run is still in
		// flight (its record is non-terminal, or an async op is still pending); once
		// it settles, this refresh is the final one and the tick stops so a
		// backgrounded console does not poll forever.
		m.refreshConsole()
		if r := m.consoleRun(); (r != nil && runInFlight(r)) || m.inflight > 0 {
			return m, consoleTick()
		}
		return m, nil

	case loadedMsg:
		// Anchor both cursors to what they point at, not to a row number: a new
		// run lands at the top of the (newest-first) list, and a row-bound cursor
		// would silently slide onto a different run - so `+`, bare /approve,
		// /choose, and /react would act on a run the operator never picked.
		selRun, selSkill := "", ""
		if r := m.selectedRun(); r != nil {
			selRun = r.ID
		}
		if sk := m.selectedSkill(); sk != nil {
			selSkill = sk.Name
		}
		m.snap = msg.snap
		if msg.snap.cfg != nil { // aeon.toml changed on disk; adopt the re-read
			m.cfg = msg.snap.cfg
		}
		m.cursor = anchorRunCursor(m.filteredRuns(), selRun, m.cursor)
		m.skillCursor = anchorSkillCursor(m.snap.skills, selSkill, m.skillCursor)
		if m.paletteOpen {
			m.paletteItems = m.buildPalette()
		}
		return m, nil

	case actionMsg:
		if m.inflight > 0 {
			m.inflight--
		}
		// The message that settles the run (or tick/reconcile) spends its cancel even
		// while another op is still in flight; otherwise a stale runCancel keeps the
		// pump and /tick reporting busy until that unrelated op lands. Once no async
		// op remains at all, nothing tracked can still be running either.
		if msg.settlesRun || m.inflight == 0 {
			m.runCancel = nil
		}
		m.status = msg.status
		m.statusErr = msg.isErr
		// A launch that failed before its record landed leaves a live console with
		// nothing to bind to; pin the error there so it does not read "starting".
		if msg.settlesRun && msg.isErr && m.consoleActive && m.consoleLive && m.consoleRunID == "" && m.consoleRun() == nil {
			m.consoleFailed, m.consoleFailedAt = msg.status, nowFunc()
			m.refreshConsole()
		}
		// Every action's outcome goes to the transcript too, so a result (a
		// reaction, an approval, a sync) outlives the footer status expiry.
		if msg.status != "" {
			m.logStatus(msg.status, msg.isErr)
		}
		if msg.reloadCfg && m.cfg != nil && m.cfg.Path != "" {
			if c, err := config.Load(m.cfg.Path); err == nil {
				m.cfg = c
			}
		}
		// A quit that was deferred to interrupt a run exits once that run settles,
		// unless a cancelled settings turn is still reverting (handleChatDone then
		// finishes the quit).
		if m.quitting && m.inflight == 0 && !m.chatStreaming {
			return m, tea.Quit
		}
		// A settled run released the lock, so start the next queued run now rather
		// than waiting for the next tick; pumpQueue is a no-op unless the lock is
		// free (the deferred-quit path above still wins, so we never pump then).
		var pumpCmd tea.Cmd
		m, pumpCmd = m.pumpQueue()
		return m, tea.Batch(loadCmd(m.cfg), pumpCmd)

	case pulledMsg:
		m.status = msg.status
		m.statusErr = msg.isErr
		if msg.status != "" {
			m.logStatus(msg.status, msg.isErr)
		}
		return m, loadCmd(m.cfg)

	case runBusyMsg:
		// The optimistic dispatch lost the lock race (the daemon or another run
		// grabbed it), so undo the launch: drop the in-flight bookkeeping and close
		// the console this attempt opened, then requeue the skill at the FRONT so
		// order is preserved. The tick pump retries it once the lock frees.
		if m.inflight > 0 {
			m.inflight--
		}
		m.runCancel = nil
		// Close the console this attempt opened (still waiting for its record);
		// a console bound to another run stays up.
		if m.consoleRunID == "" && (m.consoleSkill == "" || m.consoleSkill == msg.req.skill) {
			m.consoleActive = false
		}
		if !m.queued(msg.req.skill) {
			m.runQueue = append([]runReq{msg.req}, m.runQueue...)
		}
		m.status = fmt.Sprintf("workspace busy - queued %s", msg.req.skill)
		m.statusErr = false
		return m, nil

	case spinner.TickMsg:
		// Keep the spinner animating for both async ops (footer) and a live chat
		// stream (the chat panel's "working" indicator).
		if m.inflight > 0 || m.chatStreaming {
			m.frame++ // advance the shimmer/ellipsis animation
			var cmd tea.Cmd
			m.spinner, cmd = m.spinner.Update(msg)
			return m, cmd
		}
		return m, nil

	case tea.KeyMsg:
		// Every key handler below matches on msg.String(), so normalize a
		// multi-rune burst once here: a typed word ("end", "tab", "q") must never
		// act as a key, whichever surface has focus.
		msg = normalizeKey(msg)
		if m.splashActive {
			if msg.String() == "ctrl+c" {
				return m, tea.Quit
			}
			m.splashActive = false // any other key drops into the dashboard/wizard
			return m, nil
		}
		if m.wizardActive {
			return m.updateWizard(msg)
		}
		if m.confirmActive {
			return m.updateConfirm(msg)
		}
		if m.varInputActive {
			return m.updateVarInput(msg)
		}
		if m.tokenPasteActive {
			return m.updateTokenPaste(msg)
		}
		// The live run console can be opened from either the skills list or /run
		// (chat), so it captures keys whenever it is open - after a confirm (which
		// still wins) but before the output/palette/overlay/chat handling.
		if m.consoleActive {
			return m.updateConsole(msg)
		}
		if m.outputOpen {
			return m.updateOutput(msg)
		}
		if m.paletteOpen {
			return m.updatePalette(msg)
		}
		if m.activeOverlay != overlayNone {
			return m.updateOverlay(msg)
		}
		if m.focus == focusChat {
			return m.updateChatInput(msg)
		}
		// While a runs-list filter is being typed, its editing keys take priority
		// over the normal navigation switch.
		if m.runFiltering {
			return m.updateRunFilter(msg)
		}
		switch msg.String() {
		case "q", "ctrl+c":
			return m.quitOrInterrupt()
		case "ctrl+x":
			return m.cancelRun()
		case "tab":
			m.focus = nextFocus(m.focus)
			if m.focus == focusChat {
				m.chatInput.Focus()
				return m, textinput.Blink
			}
		case "up", "k":
			if m.focus == focusRuns {
				if m.cursor > 0 {
					m.cursor--
				}
			} else if m.skillCursor > 0 {
				m.skillCursor--
			}
		case "down", "j":
			if m.focus == focusRuns {
				if m.cursor < len(m.filteredRuns())-1 {
					m.cursor++
				}
			} else if m.skillCursor < len(m.snap.skills)-1 {
				m.skillCursor++
			}
		case "enter":
			// Enter runs the highlighted skill when the skills list has focus; on
			// the runs list it opens that run's output. A run launched while the
			// workspace is busy is queued and auto-started when the lock frees.
			if m.focus == focusSkills {
				// startOrQueueRun asks first for a disabled or critical skill.
				if s := m.selectedSkill(); s != nil {
					return m.startOrQueueRun(runReq{skill: s.Name})
				}
			} else {
				return m.openOutput(), nil
			}
		case "v":
			// Run the highlighted skill with an operator var typed into a prompt,
			// the input route into `/run <skill> <var>` from the skills list.
			if m.focus == focusSkills {
				if s := m.selectedSkill(); s != nil {
					return m.openVarInput(s.Name)
				}
			}
		case "o":
			return m.openOutput(), nil
		case "d":
			// Detail overlay: the focused run's full record, or the focused skill.
			if m.focus == focusRuns {
				if run := m.selectedRun(); run != nil {
					return m.openOverlay(overlayRunDetail, "run detail - "+run.Skill, run.ID)
				}
			} else if s := m.selectedSkill(); s != nil {
				return m.openOverlay(overlaySkillDetail, "skill - "+s.Name, s.Name)
			}
		case "t":
			// Trace the focused run, or the highlighted skill's latest run.
			if run := m.focusedRun(); run != nil {
				return m.openOverlay(overlayTrace, "trace - "+run.Skill, run.ID)
			}
			if s := m.selectedSkill(); s != nil && m.focus == focusSkills {
				m.status = "no runs of " + s.Name + " yet"
			}
		case "L":
			// Open the run console on the focused run itself (its own status, clock,
			// and output), or on the highlighted skill's latest run (its next one
			// when it has none yet).
			if m.focus == focusRuns {
				if r := m.selectedRun(); r != nil {
					return m.openConsoleRun(r)
				}
			} else if s := m.selectedSkill(); s != nil {
				return m.openConsole(s.Name)
			}
		case "e":
			if s := m.selectedSkill(); s != nil {
				return m.openOverlay(overlayEnvelope, "permissions - "+s.Name, s.Name)
			}
		case "x":
			// Toggle the focused skill's enabled flag (edits + commits aeon.toml).
			// It fires instantly, so gate it behind a y/n confirm.
			if s := m.selectedSkill(); s != nil {
				want := "enable"
				if s.Enabled {
					want = "disable"
				}
				return m.askConfirm(want, s.Name, want+" skill "+s.Name+"?")
			}
		case "w":
			return m.askConfirm("watchdog", "", watchdogPrompt)
		case "+", "-":
			// Reward the selected run: + is an up-reaction, - a down-reaction. Only
			// the runs list carries a run to react to.
			if m.focus == focusRuns {
				if r := m.selectedRun(); r != nil {
					rank := "up"
					if msg.String() == "-" {
						rank = "down"
					}
					m.inflight++
					m.status = ""
					return m, tea.Batch(reactCmd(m.cfg, r.ID, rank), m.spinner.Tick)
				}
				m.status = "no run selected"
			}
		case "/":
			// Start a runs-list filter; the editing keys are handled by
			// updateRunFilter until esc/enter exits.
			if m.focus == focusRuns {
				m.runFiltering = true
				return m, nil
			}
		case "c":
			m.focus = focusChat
			m.chatInput.Focus()
			return m, textinput.Blink
		case "r":
			return m, loadCmd(m.cfg)
		case "ctrl+d":
			m.showSidebar = !m.showSidebar
		case "p", "ctrl+p":
			m.paletteOpen = true
			m.paletteItems = m.buildPalette()
			ti := textinput.New()
			ti.Placeholder = "filter commands"
			ti.Focus()
			m.paletteInput = ti
			m.sizeInputs()
			m.paletteCursor = 0
			return m, textinput.Blink
		case "?":
			// Full key reference as a scrollable multi-line overlay (esc or ? closes).
			return m.openOverlay(overlayKeyHelp, "keys", "")
		}
		return m, nil
	}
	return m, nil
}

// updatePalette handles keys while the command palette is open: arrow keys move
// the selection, enter dispatches, esc cancels, and everything else edits the
// filter (resetting the cursor so it never points past the filtered list).
func (m model) updatePalette(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "ctrl+c":
		return m.quitOrInterrupt()
	case "esc":
		m.paletteOpen = false
		m.paletteInput.Blur()
		return m, nil
	case "up", "ctrl+k":
		if m.paletteCursor > 0 {
			m.paletteCursor--
		}
		return m, nil
	case "down", "ctrl+j":
		if m.paletteCursor < len(m.filteredPalette())-1 {
			m.paletteCursor++
		}
		return m, nil
	case "enter":
		items := m.filteredPalette()
		if len(items) == 0 || m.paletteCursor < 0 || m.paletteCursor >= len(items) {
			return m, nil
		}
		sel := items[m.paletteCursor]
		m.paletteOpen = false
		m.paletteInput.Blur()
		// A slash row runs its command as if typed in chat, confirms and all.
		if sel.kind == "slash" {
			return m.execSlash(sel.arg)
		}
		// setup is a state change (open the wizard), not an async action cmd.
		if sel.kind == "setup" {
			m.startWizard()
			return m, tea.Batch(textinput.Blink, wizProvidersCmd(m.cfg))
		}
		// A run goes through the shared start-or-queue path so a busy workspace
		// enqueues it instead of rejecting it, the same as a skills-list run; the
		// ctx a run would have used is created and owned by dispatchRun instead.
		if sel.kind == "run" {
			return m.startOrQueueRun(runReq{skill: sel.arg})
		}
		// "run X with var..." opens the same var-input prompt as the skills-list `v`
		// key, then launches on submit (issue #166).
		if sel.kind == "run-var" {
			return m.openVarInput(sel.arg)
		}
		// token opens the provider picker (state change), then routes to a browser
		// mint or the masked paste prompt, not an async action cmd.
		if sel.kind == "token" {
			return m.openLoginPick("token")
		}
		// omp setup downloads from GitHub, so it confirms first like /omp setup.
		if sel.kind == "omp-setup" {
			return m.askOMPSetup()
		}
		// choose A / B / neither, approve, and reject open the confirm modal instead.
		if next, cmd, ok := m.feedbackPaletteSelect(sel); ok {
			return next, cmd
		}
		// Outward actions (watchdog, sync, enable/disable, reconcile, run-due,
		// computer-use resume) ask
		// y/n first, the same as their keys and slash commands.
		if mm, cmd, ok := m.paletteGuarded(sel); ok {
			return mm, cmd
		}
		ctx, cancel := context.WithCancel(context.Background())
		cmd := m.dispatchPalette(ctx, sel)
		if cmd == nil {
			cancel()
			return m, nil
		}
		// Every remaining palette action settles quickly and manages its own context
		// internally, so release this one immediately; a run (the only interruptible
		// action) is handled above via startOrQueueRun.
		cancel()
		m.inflight++
		return m, tea.Batch(cmd, m.spinner.Tick)
	default:
		var cmd tea.Cmd
		m.paletteInput, cmd = m.paletteInput.Update(msg)
		m.paletteCursor = 0
		return m, cmd
	}
}

// quitOrInterrupt exits immediately when no skill run or settings turn is in
// flight. A run is cancelled and the quit deferred until its actionMsg lands, so
// it settles a terminal ledger record and releases the lock instead of being
// abandoned as a ghost "running" entry. A settings turn is treated the same way:
// its omp runs in its own process group, so quitting under it would leave omp
// writing after the TUI is gone, with the turn's scope revert, the run lock, and
// the snapshot backup never cleaned up. The turn is cancelled and the quit waits
// for handleChatDone, which lands only after Send has reverted and released.
func (m model) quitOrInterrupt() (tea.Model, tea.Cmd) {
	wait := false
	if m.runCancel != nil {
		m.runCancel()
		m.runCancel = nil
		m.status = "interrupting run - settling..."
		wait = true
	}
	if m.chatStreaming {
		m.cancelChatTurn()
		if !wait {
			m.status = "cancelling settings turn - reverting..."
		}
		wait = true
	}
	if wait {
		m.quitting = true
		m.statusErr = false
		return m, nil
	}
	return m, tea.Quit
}

// normalizeKey makes a multi-rune KeyRunes message plain text. bubbletea reports
// input that arrives in one read (a paste without bracketed paste, ssh lag, a
// fast typist) as one KeyRunes per word, and Key.String() of that is the word
// itself, so "end", "tab", "enter", or "q" typed that way would match a key
// binding - in the textinput's own keymap too ("end" jumps to line end). Marking
// it as a paste makes String() bracket the text ("[end]"), which matches no
// binding anywhere, while every text input still inserts its runes. A single
// rune (a real keypress, including alt+x) is left alone, and named keys (enter,
// tab, ctrl+c, ...) never arrive as KeyRunes, so they are unaffected.
func normalizeKey(msg tea.KeyMsg) tea.KeyMsg {
	if msg.Type == tea.KeyRunes && len(msg.Runes) > 1 {
		msg.Paste = true
	}
	return msg
}

// disabledRunPrompt is the confirm question for launching a disabled skill; a
// critical skill says so too, since the same yes also grants the critical-run
// confirmation.
func disabledRunPrompt(name string, critical bool) string {
	p := fmt.Sprintf("Run disabled skill %q? It is off in aeon.toml.", name)
	if critical {
		p += " It is also marked risk = critical."
	}
	return p
}

// cancelRun aborts the in-flight skill run without quitting the dashboard - the
// targeted counterpart to quitOrInterrupt. It fires the run's cancel and clears
// it, but leaves the TUI up; the in-flight goroutine still settles its own
// terminal ledger record via the actionMsg path, so the run is not abandoned as
// a ghost "running" entry. With nothing in flight it just reports so.
func (m model) cancelRun() (tea.Model, tea.Cmd) {
	if m.runCancel != nil {
		m.runCancel()
		m.runCancel = nil
		m.status = "cancelling run - settling..."
		m.statusErr = false
		return m, nil
	}
	m.status = "no run in flight"
	m.statusErr = false
	return m, nil
}

// updateRunFilter handles keys while the runs-list filter is being typed: runes
// extend the filter, backspace edits it, esc exits and clears it, and enter exits
// keeping it. The cursor is re-clamped against the filtered length on every edit
// so a narrowing filter never leaves the selection pointing past the last row.
func (m model) updateRunFilter(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "ctrl+c":
		return m.quitOrInterrupt()
	case "esc":
		m.runFiltering = false
		m.runFilter = ""
		m.cursor = clamp(m.cursor, len(m.filteredRuns()))
		return m, nil
	case "enter":
		m.runFiltering = false
		m.cursor = clamp(m.cursor, len(m.filteredRuns()))
		return m, nil
	case "backspace":
		m.runFilter = dropLastRune(m.runFilter)
		m.cursor = clamp(m.cursor, len(m.filteredRuns()))
		return m, nil
	}
	if t, ok := typedText(msg); ok {
		m.runFilter += t
		m.cursor = clamp(m.cursor, len(m.filteredRuns()))
	}
	return m, nil
}

func (m model) View() string {
	w, h := m.width, m.height
	if w <= 0 {
		w = 80
	}
	if h <= 0 {
		h = 24
	}
	if m.splashActive {
		return m.viewSplash(w, h)
	}
	header, footer, bodyH := m.chrome()
	var body string
	switch {
	case m.confirmActive:
		body = m.viewConfirm(w, bodyH)
	case m.varInputActive:
		body = m.viewVarInput(w, bodyH)
	case m.tokenPasteActive:
		body = m.viewTokenPaste(w, bodyH)
	case m.wizardActive:
		body = m.viewWizard(w, bodyH)
	case m.consoleActive:
		body = m.viewConsole(w, bodyH)
	case m.outputOpen:
		body = m.viewOutput(w, bodyH)
	case m.paletteOpen:
		body = m.viewPalette(w, bodyH)
	case m.activeOverlay != overlayNone:
		body = m.viewOverlay(w, bodyH)
	default:
		body = m.viewBody(w, bodyH)
	}
	// Clip the body to its budget so an oversized panel (minimum panel sizes on a
	// tiny terminal) can never push the frame past m.height and scroll the
	// header away.
	body = clipLines(body, bodyH)
	if header == "" {
		return lipgloss.JoinVertical(lipgloss.Left, body, footer)
	}
	return lipgloss.JoinVertical(lipgloss.Left, header, body, footer)
}

// clipLines keeps at most n lines of s.
func clipLines(s string, n int) string {
	if n < 1 {
		return ""
	}
	lines := strings.Split(s, "\n")
	if len(lines) <= n {
		return s
	}
	return strings.Join(lines[:n], "\n")
}

// anchorRunCursor returns the row of the run with id in runs, so the selection
// follows the run across reloads; when that run is gone (or none was selected)
// it falls back to clamping the old row.
func anchorRunCursor(runs []*ledger.Record, id string, old int) int {
	if id != "" {
		for i, r := range runs {
			if r.ID == id {
				return i
			}
		}
	}
	return clamp(old, len(runs))
}

// anchorSkillCursor is anchorRunCursor for the skill roster, keyed by name.
func anchorSkillCursor(skills []*skill.Skill, name string, old int) int {
	if name != "" {
		for i, s := range skills {
			if s.Name == name {
				return i
			}
		}
	}
	return clamp(old, len(skills))
}

// bodyHeight is the rows left for the body once the header and footer are
// removed - the one size every body surface (output viewer, console, overlays,
// palette, chat viewport) lays out against. It measures the rendered chrome
// rather than assuming line counts, so a taller header can never make a stored
// viewport one row taller than the frame it is drawn into (which left the last
// line of an overlay unreachable).
func (m model) bodyHeight() int {
	_, _, bodyH := m.chrome()
	return bodyH
}

// chrome renders the header and footer for the current size and returns them
// with the body height left between them. At very small heights the header
// shrinks (rule first, then the whole strip) so the frame still fits m.height
// instead of pushing the header off the top of the screen.
func (m model) chrome() (header, footer string, bodyH int) {
	w, h := m.width, m.height
	if w <= 0 {
		w = 80
	}
	if h <= 0 {
		h = 24
	}
	footer = m.viewFooter(w)
	header = m.viewHeader(w)
	fh := lipgloss.Height(footer)
	if h-lipgloss.Height(header)-fh < minBodyRows {
		header = strings.SplitN(header, "\n", 2)[0] // drop the rule under the strip
	}
	if h-lipgloss.Height(header)-fh < 1 {
		header = ""
	}
	bodyH = h - fh
	if header != "" {
		bodyH -= lipgloss.Height(header)
	}
	if bodyH < 1 {
		bodyH = 1
	}
	return header, footer, bodyH
}

// minSplitBody is the body height below which the dashboard drops the skills/
// runs strip and shows only the chat (the strip needs 5 rows, chat 4).
const minSplitBody = 9

// minBodyRows is the body height below which the header gives up its rule row.
const minBodyRows = 6

// syncViewports sizes every stored body viewport to the current frame, so the
// height each one scrolls against is exactly the height it is drawn at (the
// view functions size a copy at render time; a stored viewport taller than
// that copy can never scroll its last line into view).
func (m *model) syncViewports() {
	w := m.width
	if w <= 0 {
		w = 80
	}
	vh := m.bodyHeight() - 2 // title + hint rows inside the body frame
	if vh < 1 {
		vh = 1
	}
	for _, vp := range []*viewport.Model{&m.output, &m.overlayVP, &m.consoleVP} {
		vp.Width = w
		vp.Height = vh
	}
}

// modalBoxW is the content width of the centered modals (palette, var prompt,
// token paste, confirm, login picker): two thirds of the frame, at least 40
// columns when the frame allows, never below 10.
func modalBoxW(w int) int {
	boxW := w * 2 / 3
	if boxW < 40 {
		boxW = min(w-4, 40)
	}
	if boxW < 10 {
		boxW = 10
	}
	return boxW
}

// wizardBoxW is the first-run wizard's box width (its content is 2 narrower,
// one column of padding each side).
func wizardBoxW(w int) int {
	boxW := w * 3 / 5
	if boxW < 52 {
		boxW = min(w-4, 52)
	}
	if boxW < 12 {
		boxW = 12
	}
	return boxW
}

// inputWidth is the textinput Width that makes prompt + value + the trailing
// cursor cell fill exactly avail columns, so the field scrolls horizontally on
// one row instead of wrapping.
func inputWidth(avail int, prompt string) int {
	if iw := avail - lipgloss.Width(prompt) - 1; iw > 1 {
		return iw
	}
	return 1
}

// sizeInputs sizes every stored text input to the width its view draws it at.
// A view sizes only its render-time copy (value receiver), so without this the
// stored Width stayed 0 (unbounded): the input never scrolled, and a long entry
// wrapped onto extra rows that pushed the box's bottom border off screen. Called
// on resize and whenever an input is (re)created; SetCursor re-runs the input's
// overflow math so a width change takes effect before the next keystroke.
func (m *model) sizeInputs() {
	w := m.width
	if w <= 0 {
		w = 80
	}
	set := func(ti *textinput.Model, avail int) {
		ti.Width = inputWidth(avail, ti.Prompt)
		ti.SetCursor(ti.Position())
	}
	set(&m.chatInput, w-4) // chat content width: border(2) + 1-col gutter each side
	mw := modalBoxW(w)
	set(&m.paletteInput, mw)
	set(&m.varInput, mw)
	set(&m.tokenInput, mw)
	set(&m.wiz.input, wizardBoxW(w)-2)
}

// bodyViewportHeight is the stored height for a new body viewport: the body
// minus its title and hint rows, never below one row.
func (m model) bodyViewportHeight() int {
	if vh := m.bodyHeight() - 2; vh > 0 {
		return vh
	}
	return 1
}

// hscrollStep is the column stride for horizontal scrolling in the output and
// overlay viewports. Enabling it (bubbles disables horizontal scroll by default)
// is what keeps a long receipt/trace line reachable via ←/→ instead of clipped.
const hscrollStep = 8

// openOutput loads the canonical result for the current selection (the focused
// run's ResultPath, or the focused skill's output/<skill>/latest.md) into a
// scrollable viewport. Reading a skill's committed output is how the operator
// sees what a run actually produced without leaving the dashboard.
func (m model) openOutput() model {
	w := m.width
	if w <= 0 {
		w = 80
	}
	title, path := m.outputTarget()
	vp := viewport.New(w, m.bodyViewportHeight())
	vp.SetHorizontalStep(hscrollStep) // long result lines are reachable via ←/→
	vp.SetContent(readOutput(path))
	m.output = vp
	m.outputTitle = title
	m.outputOpen = true
	return m
}

// outputTarget resolves the title and file path for the current selection. A
// specific run (focusRuns) shows only that run's own recorded output, never a
// different run's: a run with no ResultPath (it failed before writing one)
// must not silently fall back to the skill's current output/<skill>/latest.md,
// which can belong to an earlier, unrelated run of the same skill (#139). The
// skills-panel selection has no specific run in mind, so it is the one case
// that legitimately means "the skill's latest result".
func (m model) outputTarget() (string, string) {
	if m.focus == focusRuns {
		if r := m.selectedRun(); r != nil {
			title := "output - " + r.Skill + " (" + shortRunID(r.ID) + ")"
			if strings.TrimSpace(r.ResultPath) != "" {
				return title, r.ResultFile(m.workspace())
			}
			return title, ""
		}
		return "output", ""
	}
	if s := m.selectedSkill(); s != nil {
		return "output - " + s.Name, m.skillOutputPath(s.Name)
	}
	return "output", ""
}

func (m model) workspace() string {
	if m.cfg != nil {
		return m.cfg.WorkspaceDir
	}
	return ""
}

func (m model) skillOutputPath(name string) string {
	return filepath.Join(m.workspace(), "output", name, "latest.md")
}

// updateOutput handles keys while the output viewer is open: esc/q/o close it,
// everything else scrolls the viewport.
func (m model) updateOutput(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "ctrl+c":
		return m.quitOrInterrupt()
	case "esc", "q", "o":
		m.outputOpen = false
		return m, nil
	}
	var cmd tea.Cmd
	m.output, cmd = m.output.Update(msg)
	return m, cmd
}

func (m model) viewOutput(w, h int) string {
	m.output.Width = w
	m.output.Height = h - 2
	if m.output.Height < 1 {
		m.output.Height = 1
	}
	title := sectionHeader(truncate(m.outputTitle, w), w, true)
	hint := helpStyle.Render("↑↓ ←→ scroll  esc close")
	return lipgloss.JoinVertical(lipgloss.Left, title, m.output.View(), hint)
}

// readOutput returns a file's contents for the viewer, or a friendly note when
// the path is empty or the file does not exist yet (a skill that has not run has
// no committed output). Large files are capped so the viewer stays responsive.
func readOutput(path string) string {
	if strings.TrimSpace(path) == "" {
		return dimStyle.Render("(no output path for this selection)")
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return dimStyle.Render("(no output file yet)\n" + path)
	}
	const maxBytes = 256 * 1024
	if len(b) > maxBytes {
		b = append(b[:maxBytes], []byte("\n...(truncated)")...)
	}
	if len(strings.TrimSpace(string(b))) == 0 {
		return dimStyle.Render("(output file is empty)\n" + path)
	}
	// The engine's stale marker is an HTML comment for machines; the banner
	// line under it says the same thing in words.
	b = bytes.TrimPrefix(b, []byte(staleOutputSentinel+"\n"))
	return tuiHints(string(b))
}

// chooseHintRe is the CLI pick line a choose-best result ends with.
var chooseHintRe = regexp.MustCompile(`aeon choose (\S+) a\|b\|neither`)

// tuiHints rewrites the CLI commands a result suggests into their TUI form, so
// a choose-best result read here says /choose rather than aeon choose.
func tuiHints(s string) string {
	return chooseHintRe.ReplaceAllStringFunc(s, func(hit string) string {
		return "/choose a|b|neither " + shortRunID(chooseHintRe.FindStringSubmatch(hit)[1])
	})
}

func (m model) viewHeader(w int) string {
	left := logo()
	// The build stamp (release + git SHA) rides on the right so the operator can
	// tell a fresh binary from a stale one at a glance.
	meta := "v" + version.Short()
	if m.cfg != nil {
		meta = m.cfg.OMP.Provider + " · " + runner.Executor() + " · v" + version.Short()
	}
	// An update the last check found rides first, so it survives truncation.
	if m.snap.update != "" {
		meta = m.snap.update + " (aeon update) · " + meta
	}
	// Never let the meta push the header past one line: cap it to whatever is left
	// after the wordmark and a couple of diagonals.
	maxRight := w - lipgloss.Width(left) - 6
	if maxRight < 0 {
		maxRight = 0
	}
	right := inkStyle.Render(truncate(meta, maxRight))
	// Fill the space between the wordmark and the meta with the `╱` diagonal run
	// Crush uses in its logo strip, so the header reads as a branded band.
	gap := w - lipgloss.Width(left) - lipgloss.Width(right) - 2
	if gap < 1 {
		gap = 1
	}
	diag := diagStyle.Render(strings.Repeat(diagGlyph, gap))
	line := left + " " + diag + " " + right
	// A hairline rule under the strip separates chrome from body, the way Crush
	// underlines its logo strip.
	rule := dimStyle.Render(strings.Repeat(ruleGlyph, w))
	return lipgloss.JoinVertical(lipgloss.Left, line, rule)
}

// viewSplash is the full-screen launch splash: the big block-letter AEON wordmark
// over a dim version strip and a "press any key" hint, centered on the terminal -
// the SUBCORTEX-style opener, warm-branded. Any key (see Update) dismisses it.
func (m model) viewSplash(w, h int) string {
	art := banner("AEON")

	// Version strip mirroring the header meta: release, then provider and engine so
	// the operator sees which binary/backend the splash belongs to at a glance.
	ver := "v" + version.Short()
	segs := []string{okStyle.Render("Stable") + " " + labelStyle.Render(ver)}
	if m.cfg != nil {
		segs = append(segs,
			dimStyle.Render("provider ")+inkStyle.Render(m.cfg.OMP.Provider),
			dimStyle.Render("engine ")+inkStyle.Render(runner.Executor()),
		)
	}
	strip := strings.Join(segs, dimStyle.Render("  ·  "))
	if lipgloss.Width(strip) > w {
		// Too wide for one line (a narrow terminal): stack the segments,
		// centered, rather than clip the provider/engine off the right edge.
		strip = lipgloss.JoinVertical(lipgloss.Center, segs...)
	}
	hint := dimStyle.Render("press any key to continue")

	body := lipgloss.JoinVertical(lipgloss.Center, art, "", strip, "", hint)
	if lipgloss.Width(body) > w || lipgloss.Height(body) > h {
		// Too small for the wordmark (a 12x40 or 8x30 terminal clipped the logo
		// and text mid-glyph): fall back to the compact splash.
		body = compactSplash(w, h, segs, hint)
	}
	return lipgloss.Place(w, h, lipgloss.Center, lipgloss.Center, body)
}

// compactSplash is the splash for a terminal too small for the block wordmark:
// the one-line logo, then the version strip segments and the hint, one per row,
// each cut with an ellipsis to the width. When rows run short the provider and
// engine go first, then the hint; the logo and version always stay.
func compactSplash(w, h int, segs []string, hint string) string {
	rows := []string{logo()}
	rows = append(rows, segs[0])
	extra := segs[1:]
	switch {
	case h >= 3+len(extra):
		rows = append(rows, extra...)
		rows = append(rows, hint)
	case h >= 3:
		rows = append(rows, hint)
	}
	if len(rows) > h {
		rows = rows[:max(h, 1)]
	}
	for i, r := range rows {
		rows[i] = ansi.Truncate(r, w, "…")
	}
	return lipgloss.JoinVertical(lipgloss.Center, rows...)
}

// viewFooter draws the bottom status bar: a gold mode badge (the provider) on the
// left, then the spinner / status line / keybar filling the rest on the raised bar
// surface - the Crush status-bar shape (mode block + content), warm-branded.
func (m model) viewFooter(w int) string {
	mode := "AEON"
	if m.cfg != nil && strings.TrimSpace(m.cfg.OMP.Provider) != "" {
		mode = strings.ToUpper(m.cfg.OMP.Provider)
	}
	badge := badgeStyle.Render(mode)

	st := okStyle
	if m.statusErr {
		st = errStyle
	}
	var content string
	switch {
	case m.quitting:
		content = shimmer("interrupting run", m.frame) + dimStyle.Render(" settling"+fmt.Sprintf("%-3s", dots(m.frame)))
		// A quit waiting on something else (a cancelled settings turn reverting)
		// says so next to the indicator; the plain run-interrupt status would only
		// repeat it.
		if m.statusVisible() && !strings.HasPrefix(m.status, "interrupting run") {
			content += dimStyle.Render(" · ") + st.Render(m.status)
		}
	case m.inflight > 0:
		// The spinner never hides the latest notice: "queued X (1 ahead)", a busy
		// rejection, or an error ride next to it until they expire.
		content = shimmer("working", m.frame) + dimStyle.Render(fmt.Sprintf("%-3s", dots(m.frame)))
		if m.statusVisible() {
			content += dimStyle.Render(" · ") + st.Render(m.status)
		}
	case m.statusVisible():
		content = st.Render(m.status)
	case m.wizardActive:
		// The wizard owns the keys while it is open, so show its keys, not the
		// chat keybar underneath it.
		keys := "up/down select · enter choose · esc skip rest · ctrl+c quit"
		switch m.wiz.kind {
		case wkText:
			keys = "type your answer · enter next · esc skip rest · ctrl+c quit"
		case wkYesNo:
			keys = "left/right or y/n · enter choose · esc skip rest · ctrl+c quit"
		}
		content = helpStyle.Render(keys)
	default:
		// When the status sidebar is hidden (narrow terminals), surface its key
		// facts in the footer so spend, due, and heartbeat stay in sight; the same
		// under an open panel (overlay, viewer, console, palette, modal), which
		// draws its own key hint, so the footer never lists chat or list keys that
		// panel does not take. Otherwise keep the discoverable keybar (the full key
		// reference is on `?` from the lists; in chat `?` is typed text, so the
		// chat keybar points there).
		switch {
		case !m.showSidebar || !m.onPlainDashboard():
			content = m.footerStatus()
		case m.focus == focusChat:
			// Chat-focused: show the input controls (moved out of the chat box) so
			// the keybar matches what the focused surface actually does.
			content = helpStyle.Render("enter send · / cmds · ↑↓ scroll · ^p/^n history · ^r search · tab lists, then ? keys · ^c quit")
		default:
			content = helpStyle.Render(m.helpModel.View(m.keys))
		}
	}

	rest := w - lipgloss.Width(badge)
	if rest < 1 {
		rest = 1
	}
	// Clip (never wrap) the keybar/status to the width left of the badge.
	filled := lipgloss.NewStyle().MaxWidth(rest).Inline(true).Render(" " + content)
	return lipgloss.JoinHorizontal(lipgloss.Top, badge, filled)
}

// footerStatus is the compact one-line status strip shown in the footer when the
// sidebar is hidden: skills-on, today's spend against the cap, the due count, and
// the heartbeat/next-wake, mirroring the sidebar's facts in an omp-style
// dot-separated segment run so a narrow terminal keeps them in view.
func (m model) footerStatus() string {
	on := 0
	for _, s := range m.snap.skills {
		if s.Enabled {
			on++
		}
	}
	hb := "hb off"
	if m.cfg != nil && m.cfg.HeartbeatOff() == "" {
		hb = "hb on"
	}
	if m.snap.hasWake {
		hb += " wake " + m.snap.nextWake.At.Local().Format("15:04")
	}
	segs := []string{
		fmt.Sprintf("skills %d/%d", on, len(m.snap.skills)),
		"spend " + m.spendLine(),
		fmt.Sprintf("due %d", len(m.snap.due)),
		hb,
	}
	// Style each segment on its own and join with a plain-dim separator; wrapping
	// the whole joined string would nest ANSI resets and drop the fg mid-line.
	for i, s := range segs {
		segs[i] = inkStyle.Render(s)
	}
	return strings.Join(segs, dimStyle.Render("  ·  "))
}

// viewBody stacks a compact top strip (skills | runs | status) over the chat
// panel. Chat is the main, always-present surface and takes the larger bottom
// share; the lists and status sit above it.
func (m model) viewBody(w, h int) string {
	if h < minSplitBody {
		// Too short for lists over chat without clipping their borders: give the
		// whole body to the chat, the main panel.
		return m.viewChat(w, h)
	}
	topH := h * 42 / 100
	if topH < 5 {
		topH = 5
	}
	chatH := h - topH
	if chatH < 4 {
		chatH = 4
		topH = h - chatH
		if topH < 3 {
			topH = 3
		}
	}
	return lipgloss.JoinVertical(lipgloss.Left, m.viewTop(w, topH), m.viewChat(w, chatH))
}

// viewTop places the skill roster, run history, and instance status side by
// side. The status panel drops on a narrow terminal so the two lists keep width.
func (m model) viewTop(w, h int) string {
	statusW := 0
	if m.showSidebar {
		statusW = 28
	}
	listsW := w - statusW
	if listsW < 2 {
		listsW = 2
	}
	skillsW := listsW / 2
	runsW := listsW - skillsW
	cols := []string{m.viewSkills(skillsW, h), m.viewRuns(runsW, h)}
	if m.showSidebar {
		cols = append(cols, m.viewSidebar(statusW, h))
	}
	return lipgloss.JoinHorizontal(lipgloss.Top, cols...)
}

// viewSkills renders the skill roster: an on/off dot, name, schedule, and model.
// It is the default-focused panel so a fresh workspace (no runs yet) still has a
// populated, navigable list from the first frame.
func (m model) viewSkills(w, h int) string {
	innerW := w - 4 // border (2) + 1-col gutter each side, matching the chat panel
	if innerW < 1 {
		innerW = 1
	}
	capacity := h - 3
	if capacity < 1 {
		capacity = 1
	}
	skills := m.snap.skills
	var lines []string
	if len(skills) == 0 {
		lines = append(lines, dimStyle.Render("(no skills)"))
	} else {
		start := 0
		if m.skillCursor >= capacity {
			start = m.skillCursor - capacity + 1
		}
		end := start + capacity
		if end > len(skills) {
			end = len(skills)
		}
		cols := skillColumns(skills[start:end], innerW)
		for i := start; i < end; i++ {
			s := skills[i]
			glyph, st := iconRadioOff, dimStyle
			if s.Enabled {
				glyph, st = iconRadioOn, okStyle
			}
			row := truncate(cols.row(glyph, s), innerW)
			if i == m.skillCursor && m.focus == focusSkills {
				lines = append(lines, selStyle.Width(innerW).Render(row))
			} else {
				lines = append(lines, st.Render(row))
			}
		}
	}
	return renderPanel("skills", lines, w, h, m.focus == focusSkills)
}

func (m model) viewRuns(w, h int) string {
	innerW := w - 4 // border (2) + 1-col gutter each side, matching the chat panel
	if innerW < 1 {
		innerW = 1
	}
	capacity := h - 3 // border (2) + title (1)
	if capacity < 1 {
		capacity = 1
	}
	runs := m.filteredRuns()
	var lines []string
	if len(runs) == 0 {
		lines = append(lines, dimStyle.Render("(no runs)"))
	} else {
		start := 0
		if m.cursor >= capacity {
			start = m.cursor - capacity + 1
		}
		end := start + capacity
		if end > len(runs) {
			end = len(runs)
		}
		cols := runColumns(runs[start:end], innerW)
		for i := start; i < end; i++ {
			r := runs[i]
			glyph, st := runGlyphStyle(r)
			row := truncate(cols.row(glyph, r), innerW)
			if i == m.cursor && m.focus == focusRuns {
				lines = append(lines, selStyle.Width(innerW).Render(row))
			} else {
				lines = append(lines, st.Render(row))
			}
		}
	}
	// Fold the active filter into the panel title so it reads as "runs  /query"
	// without stealing a row from the list.
	title := "runs"
	if m.runFiltering || m.runFilter != "" {
		title = truncate("runs  /"+m.runFilter, innerW)
	}
	return renderPanel(title, lines, w, h, m.focus == focusRuns)
}

func (m model) viewSidebar(w, h int) string {
	innerW := w - 4 // border (2) + 1-col gutter each side, matching the chat panel
	if innerW < 1 {
		innerW = 1
	}
	var lines []string
	prov := "-"
	if m.cfg != nil {
		prov = m.cfg.OMP.Provider
	}
	lines = append(lines, okStyle.Render(truncate(iconRadioOn+" "+prov, innerW)))
	if m.signedOut {
		lines = append(lines, errStyle.Render(truncate("not signed in: /login", innerW)))
	}
	if m.snap.err != nil {
		lines = append(lines, errStyle.Render(truncate("load: "+m.snap.err.Error(), innerW)))
	}
	on := 0
	for _, s := range m.snap.skills {
		if s.Enabled {
			on++
		}
	}
	lines = append(lines, inkStyle.Render(fmt.Sprintf("skills %d/%d on", on, len(m.snap.skills))))
	due := "-"
	if len(m.snap.due) > 0 {
		due = strings.Join(m.snap.due, ", ")
	}
	lines = append(lines, inkStyle.Render(truncate(fmt.Sprintf("due %d: %s", len(m.snap.due), due), innerW)))
	hb := "off"
	if m.cfg != nil && m.cfg.HeartbeatOff() == "" {
		hb = "on"
	}
	// "heartbeat loop", not "heartbeat": the heartbeat skill has its own on/off
	// in the skills list, and this line is the self-wake loop ([heartbeat]).
	hbLine := "heartbeat loop " + hb
	if m.snap.hasWake {
		hbLine += " · wake " + m.snap.nextWake.At.Local().Format("15:04")
	}
	lines = append(lines, inkStyle.Render(truncate(hbLine, innerW)))
	lines = append(lines, inkStyle.Render(truncate("spend "+m.spendLine(), innerW)))
	if n := len(m.snap.intentions); n > 0 {
		lines = append(lines, inkStyle.Render(fmt.Sprintf("intentions: %d open", n)))
	}
	if n := m.snap.pendingApprovals; n > 0 {
		lines = append(lines, labelStyle.Render(truncate(fmt.Sprintf("approvals: %d pending", n), innerW)))
	}
	if len(m.runQueue) > 0 {
		names := make([]string, len(m.runQueue))
		for i, q := range m.runQueue {
			names[i] = q.skill
		}
		lines = append(lines, inkStyle.Render(truncate("queue: "+strings.Join(names, ", "), innerW)))
	}
	lines = append(lines, "")
	lines = append(lines, labelStyle.Render("health"))
	for i, row := range m.snap.health {
		if i >= 5 {
			break
		}
		star := ""
		if row.ScoredRuns > 0 {
			star = fmt.Sprintf("%s%.1f", iconStar, row.AvgScore)
		}
		txt := truncate(fmt.Sprintf("%-12s ok%d/f%d %s", truncate(row.Skill, 12), row.Successes, row.Failures, star), innerW)
		st := inkStyle
		if row.ConsecutiveFails > 0 {
			st = errStyle
		}
		lines = append(lines, st.Render(txt))
	}
	return renderPanel("status", lines, w, h, false)
}

// renderPanel draws a rounded panel of exact outer size w x h: a gold title, then
// the body lines truncated to fit. Lines beyond capacity are dropped rather than
// allowed to overflow and break the surrounding layout.
func renderPanel(title string, lines []string, w, h int, focused bool) string {
	innerW := w - 2
	innerH := h - 2
	if innerW < 1 {
		innerW = 1
	}
	if innerH < 1 {
		innerH = 1
	}
	capacity := innerH - 1 // title line
	if capacity < 0 {
		capacity = 0
	}
	if len(lines) > capacity {
		lines = lines[:capacity]
	}
	// cw is the content width inside the 1-col gutter borderBox adds below, so the
	// header rule and rows sit off the border exactly like the chat panel.
	cw := innerW - 2
	if cw < 1 {
		cw = 1
	}
	content := sectionHeader(title, cw, focused)
	if len(lines) > 0 {
		content += "\n" + strings.Join(lines, "\n")
	}
	return borderBox(content, w, h, 1, focused)
}

// skillCols is the column budget for the skill roster at one width: name and
// schedule sized to the visible content, the model column taking what is left
// (or dropped when too narrow to be readable), so nothing is cut to "sm…".
type skillCols struct{ name, sched, model int }

func skillSchedule(s *skill.Skill) string {
	if strings.TrimSpace(s.Schedule) == "" {
		return "on-demand"
	}
	return s.Schedule
}

func skillColumns(skills []*skill.Skill, innerW int) skillCols {
	c := skillCols{}
	maxModel := 0
	for _, s := range skills {
		c.name = max(c.name, ansi.StringWidth(s.Name))
		c.sched = max(c.sched, ansi.StringWidth(skillSchedule(s)))
		maxModel = max(maxModel, ansi.StringWidth(s.Model))
	}
	c.name = min(c.name, 24)
	c.sched = min(c.sched, 13)
	fixed := func() int { return 2 + c.name + 1 + c.sched + 1 } // glyph+space, gaps
	c.model = innerW - fixed()
	const wantModel = 10
	// Give the model column room by shrinking name, then schedule, to a floor.
	for c.model < min(wantModel, maxModel) && c.name > 10 {
		c.name--
		c.model++
	}
	for c.model < min(wantModel, maxModel) && c.sched > 9 {
		c.sched--
		c.model++
	}
	if c.model < 6 {
		c.model = 0 // too narrow to read: drop it and let the name have the room
		c.name = max(1, innerW-2-1-c.sched)
		c.name = min(c.name, 24)
	}
	return c
}

func (c skillCols) row(glyph string, s *skill.Skill) string {
	row := fmt.Sprintf("%s %-*s %-*s", glyph, c.name, truncate(s.Name, c.name), c.sched, truncate(skillSchedule(s), c.sched))
	if c.model > 0 {
		row += " " + truncate(s.Model, c.model)
	}
	return row
}

// runCols is the column budget for the runs list at one width. The glyph, run
// handle, score, and age are fixed and never cut (the handle is what every run
// command takes); the skill takes the flexible middle and the status column
// shrinks, then drops, before the skill goes below a readable floor. Before
// the status is cut it switches to the short status words (short), so a narrow
// pane shows "stopped", not "interrupt…".
type runCols struct {
	skill, status, score, age int
	short                     bool
}

// shortRunStatus is the compact word for a long run status label, used by a
// runs list too narrow for the full one. Every result fits in 7 columns.
func shortRunStatus(label string) string {
	switch label {
	case "interrupted":
		return "stopped"
	case "acknowledged":
		return "acked"
	case "dispatched":
		return "sent"
	case "completed":
		return "done"
	}
	return label
}

// statusLabel is r's status word in this layout: the full label, or the short
// one when the pane is narrow.
func (c runCols) statusLabel(r *ledger.Record) string {
	if c.short {
		return shortRunStatus(runStatusLabel(r))
	}
	return runStatusLabel(r)
}

func runColumns(runs []*ledger.Record, innerW int) runCols {
	c := runCols{}
	maxSkill, shortW := 0, 0
	for _, r := range runs {
		maxSkill = max(maxSkill, ansi.StringWidth(r.Skill))
		c.status = max(c.status, ansi.StringWidth(runStatusLabel(r)))
		shortW = max(shortW, ansi.StringWidth(shortRunStatus(runStatusLabel(r))))
		c.score = max(c.score, ansi.StringWidth(scoreStr(r)))
		c.age = max(c.age, ansi.StringWidth(shortAge(runCreated(r))))
	}
	gap := func(w int) int {
		if w > 0 {
			return w + 1
		}
		return 0
	}
	// glyph + pending mark, then handle; every other column carries its own gap.
	fixed := func() int { return 2 + 1 + 6 + gap(c.status) + gap(c.score) + gap(c.age) }
	c.skill = min(innerW-fixed()-1, max(maxSkill, 8))
	if c.skill < 8 && shortW < c.status {
		c.status, c.short = shortW, true
		c.skill = min(innerW-fixed()-1, max(maxSkill, 8))
	}
	for c.skill < 8 && c.status > 6 {
		c.status--
		c.skill++
	}
	if c.skill < 6 && c.status > 0 {
		c.status = 0
		c.skill = min(innerW-fixed()-1, max(maxSkill, 8))
	}
	if c.skill < 1 {
		c.skill = 1
	}
	return c
}

func (c runCols) row(glyph string, r *ledger.Record) string {
	// pendingMark is one column (blank, or ?/! when the run awaits a pick or an
	// approval), so every row keeps the same column layout.
	row := fmt.Sprintf("%s%s %-6s %-*s", glyph, pendingMark(r), shortRunID(r.ID), c.skill, truncate(r.Skill, c.skill))
	if c.status > 0 {
		row += " " + fmt.Sprintf("%-*s", c.status, truncate(c.statusLabel(r), c.status))
	}
	if c.score > 0 {
		row += " " + fmt.Sprintf("%-*s", c.score, scoreStr(r))
	}
	if c.age > 0 {
		row += " " + fmt.Sprintf("%*s", c.age, shortAge(runCreated(r)))
	}
	return row
}

// runGlyphStyle maps a run to its status dot and row color: gold for success,
// red for failure/partial/lost, ink for in-flight, dim for anything else.
func runGlyphStyle(r *ledger.Record) (string, lipgloss.Style) {
	switch {
	case r.SkillSuccess != nil && *r.SkillSuccess:
		return iconOk, okStyle
	case (r.SkillSuccess != nil && !*r.SkillSuccess) || r.Status == "partial" || r.Status == "lost":
		return iconErr, errStyle
	case r.Status == "running" || r.Status == "dispatched" || r.Status == "acknowledged":
		return iconBusy, inkStyle
	default:
		return iconRadioOff, dimStyle
	}
}

func scoreStr(r *ledger.Record) string {
	if r.Score == nil {
		return ""
	}
	return iconStar + strconv.Itoa(*r.Score)
}

// spendLine renders today's spend against the daily cost cap: "$0.12/$5.00" when a
// cap is set (either scheduler-wide or heartbeat), else just the spend.
func (m model) spendLine() string {
	capUSD := 0.0
	if m.cfg != nil {
		capUSD = m.cfg.Scheduler.DailyCostCapUSD
		if capUSD <= 0 {
			capUSD = m.cfg.Heartbeat.DailyCostCapUSD
		}
	}
	if capUSD > 0 {
		return fmt.Sprintf("$%.2f/$%.2f", m.snap.spendToday, capUSD)
	}
	return fmt.Sprintf("$%.2f", m.snap.spendToday)
}

// shortAge renders a compact age like "now", "2m", "3h", "5d".
func shortAge(t time.Time) string {
	if t.IsZero() {
		return "-"
	}
	d := time.Since(t)
	switch {
	case d < time.Minute:
		return "now"
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	default:
		return fmt.Sprintf("%dd", int(d.Hours()/24))
	}
}

// windowOffset returns the first index to render for a scrollable list drawn in a
// fixed window of `capacity` rows, so the selected `cursor` is always on screen:
// 0 until the cursor passes the last visible row, then it scrolls just enough to
// keep the selection as the bottom row. Without this a fixed window anchored at 0
// lets the selection walk off the bottom and its highlight disappears.
func windowOffset(cursor, capacity int) int {
	if capacity < 1 || cursor < capacity {
		return 0
	}
	return cursor - capacity + 1
}

// clamp keeps a list cursor in [0, n-1], returning 0 for an empty list so a
// reload that empties a list never leaves the cursor pointing past its end.
func clamp(cursor, n int) int {
	if cursor > n-1 {
		cursor = n - 1
	}
	if cursor < 0 {
		cursor = 0
	}
	return cursor
}

// truncate clips s to w display columns, appending an ellipsis when it cut. It
// operates on plain (unstyled) text, so callers apply lipgloss styling after.
func truncate(s string, w int) string {
	if w <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) <= w {
		return s
	}
	if w == 1 {
		return "…"
	}
	return string(r[:w-1]) + "…"
}
