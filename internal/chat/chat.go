// Package chat drives the TUI settings assistant: one omp turn per user message,
// bounded to the "config" write scope so the agent can only edit aeon.toml. The
// scope is enforced the same way the runner enforces a skill's scope - snapshot
// the workspace before the turn, diff after, and revert every write outside the
// allowlist - so a chat turn structurally cannot touch skills, memory, or code
// even though omp runs with tool approval on.
package chat

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/aeonfun/aeon-next/internal/auth"
	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/gitpub"
	"github.com/aeonfun/aeon-next/internal/langfuse"
	"github.com/aeonfun/aeon-next/internal/omp"
	"github.com/aeonfun/aeon-next/internal/scope"
)

// Event is a streamed signal forwarded to the UI during a turn.
type Event struct {
	Kind string // text | tool | error
	Text string
}

// TurnResult is the settled outcome of one turn after scope enforcement.
type TurnResult struct {
	Assistant string   // final assistant text
	Changed   []string // in-scope settings paths that were modified and kept
	Reverted  []string // out-of-scope paths that were reverted
	Committed string   // short git SHA when aeon.toml was committed, else ""
	// Pending is a valid aeon.toml edit held back for the operator to confirm
	// (Session.HoldAeon): the file is back to its pre-turn bytes until Apply.
	Pending *Pending
	Err     error
}

// Pending is an aeon.toml edit a turn made, held for confirmation. Before is
// the file as it was when the turn started, After the file the turn wrote.
type Pending struct {
	Before, After []byte
}

// Session is a multi-turn settings conversation. Turns after the first continue
// the same omp session (Continue), so the agent keeps context across messages.
// A session saved by an earlier launch (a *.jsonl file omp left in the chat
// session dir) is continued too, so a restart does not silently start over.
type Session struct {
	cfg     *config.File
	s       omp.Streamer
	git     gitpub.PathCommitter
	started bool
	turn    int
	// HoldAeon holds a turn's valid aeon.toml edit back as TurnResult.Pending
	// (the file restored to its pre-turn bytes) instead of keeping and
	// committing it at once, so the caller can show the diff and confirm first,
	// as every other TUI aeon.toml write does. Apply then writes it.
	HoldAeon bool
}

// New builds a settings-chat session over an omp streamer and a path-scoped git
// committer (a turn commits aeon.toml alone, never the operator's staged files).
// When the workspace already holds a saved omp chat session, the first turn
// continues it (-c) instead of opening a fresh one.
func New(cfg *config.File, s omp.Streamer, git gitpub.PathCommitter) *Session {
	sess := &Session{cfg: cfg, s: s, git: git}
	if cfg != nil && cfg.WorkspaceDir != "" {
		sess.started = hasSavedSession(SessionDir(cfg.WorkspaceDir))
	}
	return sess
}

// SessionDir is where a workspace's settings-chat omp sessions live (passed to
// omp as --session-dir), under the gitignored .aeon dir.
func SessionDir(workspace string) string {
	return filepath.Join(workspace, ".aeon", "chat")
}

// hasSavedSession reports whether dir holds an omp session file. omp stores
// each session as a *.jsonl file directly in --session-dir, and -c continues
// the most recent one, so any such file means there is a session to continue.
func hasSavedSession(dir string) bool {
	matches, err := filepath.Glob(filepath.Join(dir, "*.jsonl"))
	return err == nil && len(matches) > 0
}

// Reset makes the next turn open a fresh omp session instead of continuing the
// current one (the TUI's /clear). Older session files stay on disk; omp -c picks
// the newest, so later turns continue the fresh session.
func (s *Session) Reset() {
	s.started = false
}

// Send runs one turn: it streams omp (forwarding each event through emit), then
// enforces the config write scope and commits aeon.toml when the agent changed
// it. It returns only after the turn has fully settled.
func (s *Session) Send(ctx context.Context, userMsg string, emit func(Event)) TurnResult {
	start := time.Now().UTC()
	var call turnCall
	tr := s.send(ctx, userMsg, emit, &call)
	s.export(userMsg, start, call, tr)
	return tr
}

// turnCall is what a turn's omp call sent and streamed, for its trace.
type turnCall struct {
	system  string
	raw     []byte
	session string
}

// export sends the turn to Langfuse in the background when export is
// configured, so the reply is not held up by it.
func (s *Session) export(userMsg string, start time.Time, call turnCall, tr TurnResult) {
	c, ok := langfuse.FromConfig(s.cfg)
	if !ok {
		return
	}
	turn := langfuse.ChatTurn{
		ID:       fmt.Sprintf("%s-%d-%d", call.session, s.turn, start.UnixNano()),
		Session:  call.session,
		Content:  s.cfg.TelemetryContentFor("settings-chat"),
		System:   call.system,
		Message:  userMsg,
		Reply:    tr.Assistant,
		Start:    start,
		End:      time.Now().UTC(),
		Raw:      call.raw,
		Changed:  tr.Changed,
		Reverted: tr.Reverted,
		Commit:   tr.Committed,
	}
	if tr.Err != nil {
		turn.Err = tr.Err.Error()
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if err := c.ExportChat(ctx, turn); err != nil {
			fmt.Fprintf(os.Stderr, "langfuse: settings chat: %v\n", err)
		}
	}()
}

func (s *Session) send(ctx context.Context, userMsg string, emit func(Event), call *turnCall) TurnResult {
	if emit == nil {
		emit = func(Event) {}
	}
	s.turn++
	turnID := fmt.Sprintf("chat-%d", s.turn)
	ws := s.cfg.WorkspaceDir
	allow := scope.Allowed("config", "settings-chat", turnID)

	before, err := scope.Take(ws)
	if err != nil {
		return TurnResult{Err: err}
	}

	// Snapshot the pre-turn workspace into a backup outside it (see #178/#179)
	// so scope.Revert can restore an illegal modify or delete, not only undo an
	// illegal add. A misbehaving turn cannot reach the backup to tamper with it.
	backup, err := scope.Persist(ws, before)
	if err != nil {
		return TurnResult{Err: fmt.Errorf("settings chat: snapshot backup: %w", err)}
	}
	defer scope.CleanupSnap(backup)

	req := omp.StreamRequest{
		Binary:       s.cfg.OMP.Binary,
		Workspace:    ws,
		Model:        chatModel(s.cfg),
		Thinking:     s.cfg.ThinkingFor("", "standard"),
		Profile:      s.cfg.OMP.Profile,
		AppendSys:    guardrailPrompt(),
		Tools:        []string{"read", "edit", "write", "grep", "glob"},
		NoPTY:        true,
		ApprovalMode: "yolo", // no TTY for a per-turn prompt; scope.Revert is the real guard
		SessionDir:   SessionDir(ws),
		Continue:     s.started,
		MaxTime:      5 * time.Minute,
		EnvSpec:      omp.EnvSpec{Providers: providersFor(s.cfg)},
		Prompt:       userMsg,
	}

	res, runErr := s.s.Stream(ctx, req, func(ev omp.StreamEvent) {
		emit(Event{Kind: ev.Kind, Text: ev.Text})
	})
	call.system, call.raw, call.session = req.AppendSys, res.RawJSONL, res.SessionID
	if call.session == "" {
		call.session = "settings-chat"
	}
	if runErr == nil || res.Text != "" {
		s.started = true // a session file now exists to continue from
	}
	// An operator cancel SIGKILLs omp, so runErr is a raw "signal: killed" exit.
	// Report the cancel itself (wrapping context.Canceled) so the UI can say so
	// plainly; the scope enforcement below still runs in full either way.
	if runErr != nil && ctx.Err() != nil {
		runErr = fmt.Errorf("settings chat: turn cancelled: %w", ctx.Err())
	}

	after, aerr := scope.Take(ws)
	if aerr != nil {
		return TurnResult{Assistant: res.Text, Err: aerr}
	}
	changes := scope.Diff(before, after, allow)
	reverted := violatingLeaves(changes)
	// Revert every out-of-scope write. With the pre-turn backup threaded in, an
	// illegal modify or delete of an existing out-of-scope file is restored from
	// the backup, not just an illegal add removed.
	if err := scope.Revert(ws, "", backup, before, changes); err != nil {
		return TurnResult{Assistant: res.Text, Reverted: reverted, Err: err}
	}

	var changed []string
	commitAeon := false
	for _, c := range changes {
		if !c.Allowed {
			continue
		}
		p := filepath.ToSlash(c.Path)
		if p == "aeon.toml" || strings.HasPrefix(p, "memory/proposals") {
			changed = append(changed, p)
		}
		if p == "aeon.toml" {
			commitAeon = true
		}
	}

	tr := TurnResult{Assistant: res.Text, Changed: changed, Reverted: reverted, Err: runErr}
	if commitAeon {
		// Scope enforcement confirms the turn touched only aeon.toml; it does not
		// confirm the edit is a valid config. A turn can write a syntactically
		// valid aeon.toml that invents an unmodeled table (e.g. [skills.x.vars]
		// instead of the real `var` key), which parses, silently does nothing, and
		// is narrated as success. Validate strictly before committing: on failure,
		// restore the pre-turn file and surface the rejection so the model's claim
		// does not stand over a config change that never took effect.
		if verr := validateAeon(ws); verr != nil {
			if pre, berr := backup.Read("aeon.toml"); berr == nil {
				_ = os.WriteFile(filepath.Join(ws, "aeon.toml"), pre, 0o644)
			}
			tr.Changed = withoutAeon(changed)
			tr.Err = fmt.Errorf("settings chat: rejected the edit - it produced an invalid aeon.toml, not committed: %w", verr)
			return tr
		}
		if s.HoldAeon {
			pre, berr := backup.Read("aeon.toml")
			post, rerr := os.ReadFile(filepath.Join(ws, "aeon.toml"))
			if berr == nil && rerr == nil {
				if werr := os.WriteFile(filepath.Join(ws, "aeon.toml"), pre, 0o644); werr != nil {
					tr.Err = fmt.Errorf("settings chat: hold the edit for confirmation: %w", werr)
					return tr
				}
				tr.Changed = withoutAeon(changed)
				tr.Pending = &Pending{Before: pre, After: post}
				return tr
			}
			// No pre-turn file to restore (the turn created aeon.toml): fall
			// through and keep it as before.
		}
		tr.Committed = s.commitAeon(ws)
	}
	return tr
}

// commitAeon commits aeon.toml alone, never anything the operator staged by
// hand, and returns the short SHA ("" when nothing was committed).
func (s *Session) commitAeon(ws string) string {
	committed, err := s.git.CommitPaths(ws, []string{"aeon.toml"}, "chat: update settings")
	if err != nil || !committed {
		return ""
	}
	if h, ok := s.git.(gitpub.Header); ok {
		if sha, herr := h.HeadSHA(ws); herr == nil && len(sha) >= 12 {
			return sha[:12]
		}
	}
	return ""
}

// Apply writes a held aeon.toml edit the operator confirmed, validates it the
// way a turn does, and commits it, returning the short SHA ("" when the commit
// did not happen). It refuses when aeon.toml changed since the turn (another
// write landed in between), so a stale edit never overwrites it. The caller
// holds the workspace run lock, as for Send.
func (s *Session) Apply(p *Pending) (string, error) {
	if p == nil {
		return "", fmt.Errorf("settings chat: no pending edit")
	}
	ws := s.cfg.WorkspaceDir
	path := filepath.Join(ws, "aeon.toml")
	cur, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("settings chat: read aeon.toml: %w", err)
	}
	if string(cur) != string(p.Before) {
		return "", fmt.Errorf("settings chat: aeon.toml changed since the turn; not applied, ask again")
	}
	if err := os.WriteFile(path, p.After, 0o644); err != nil {
		return "", fmt.Errorf("settings chat: write aeon.toml: %w", err)
	}
	if verr := validateAeon(ws); verr != nil {
		_ = os.WriteFile(path, p.Before, 0o644)
		return "", fmt.Errorf("settings chat: rejected the edit - it produced an invalid aeon.toml, not applied: %w", verr)
	}
	return s.commitAeon(ws), nil
}

// validateAeon strictly re-reads the post-turn aeon.toml (unknown-field
// rejection + Validate), so an edit that parses but is not a valid config is
// caught before it is committed. A read error is treated as valid: an
// aeon.toml the turn deleted is already handled by scope enforcement.
func validateAeon(ws string) error {
	raw, err := os.ReadFile(filepath.Join(ws, "aeon.toml"))
	if err != nil {
		return nil
	}
	return config.CheckStrict(raw, ws)
}

func withoutAeon(paths []string) []string {
	var out []string
	for _, p := range paths {
		if p != "aeon.toml" {
			out = append(out, p)
		}
	}
	return out
}

// violatingLeaves returns the out-of-scope change paths that were reverted,
// keeping only leaf paths (a created file, not the parent dirs the diff also
// reports) so the UI shows "skills/x/SKILL.md", not "skills" + "skills/x" too.
func violatingLeaves(changes []scope.Change) []string {
	var bad []string
	for _, c := range changes {
		if !c.Allowed {
			bad = append(bad, filepath.ToSlash(c.Path))
		}
	}
	var leaves []string
	for _, p := range bad {
		isParent := false
		for _, q := range bad {
			if q != p && strings.HasPrefix(q, p+"/") {
				isParent = true
				break
			}
		}
		if !isParent {
			leaves = append(leaves, p)
		}
	}
	return leaves
}

// providersFor limits the omp child to the primary provider, or the cascade
// order when the provider is "auto". It mirrors the runner's provider-only env
// selection: no GitHub token, no channel secrets reach a settings turn.
// resolveRunModel is auth.ResolveRunModel; a var so tests skip the omp catalog.
var resolveRunModel = auth.ResolveRunModel

// chatModel is the model a settings turn runs on: the standard tier resolved the
// way a skill run resolves it, so an unset tier runs the provider's default
// (config.DefaultModels) that doctor and aeon resources show, not whatever omp
// picks for the bare word "standard". "standard" stays the sentinel when nothing
// resolves (auto with no login), which the omp adapter leaves to omp.
func chatModel(cfg *config.File) string {
	if _, sel, err := resolveRunModel(cfg, "standard"); err == nil && strings.TrimSpace(sel) != "" {
		return sel
	}
	return cfg.ResolveModel("standard")
}

func providersFor(cfg *config.File) []string {
	cur := auth.CanonicalProvider(cfg.OMP.Provider)
	if cur != "" && cur != "auto" {
		return []string{cur}
	}
	var out []string
	for _, p := range cfg.Cascade.Order {
		p = auth.CanonicalProvider(p)
		if p == "" || p == "auto" {
			continue
		}
		out = append(out, p)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// guardrailPrompt bounds the agent to editing aeon.toml. It is defense-in-depth:
// the prompt asks for settings-only edits, and scope.Revert enforces it after.
func guardrailPrompt() string {
	return `

You are the Aeon Next settings assistant. Your ONLY job is to edit aeon.toml in the
current workspace to satisfy the operator's request.

Hard rules:
- Edit ONLY aeon.toml. You may also leave a short note under memory/proposals/ if
  you need to record a follow-up. Any write anywhere else (skills/, memory/, code,
  AGENTS.md, STRATEGY.md, soul/) is automatically reverted, so do not attempt it.
- Make the smallest edit that satisfies the request. Preserve existing comments,
  key order, and formatting.
- After editing, explain in one short paragraph exactly what you changed and why.
- If the request is ambiguous or would touch anything outside settings, do not
  guess: explain what you would need instead.

aeon.toml shape (TOML): top-level version; sections [omp] (provider, profile,
binary), [scheduler] (timezone, tick_seconds, catch_up_hours, circuit_fails,
stuck_after_minutes, tick_silence_minutes), [models] (top/standard/small/scorer), [cascade] (order, on),
[subscriptions.<name>] (provider, usage_target_percent, reserve_percent),
[channels.telegram]/[channels.slack] (enabled), [maintenance] (enabled, allow_prs),
[heartbeat] (enabled, default_wake_minutes, daily_cost_cap_usd), [grants.<name>]
(capabilities, expires), and one [skills.<name>] table per skill with keys:
enabled, schedule (cron), runtime, model, role, risk, write_scope, on_missed_run,
requires, min_score.`
}
