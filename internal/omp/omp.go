package omp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/aeonfun/aeon-next/internal/sandbox"
	"github.com/aeonfun/aeon-next/internal/usage"
)

type Request struct {
	Binary     string
	Workspace  string
	Prompt     string
	PromptFile string
	AppendSys  string
	ConfigPath string
	Model      string
	// Thinking, when set, is passed as --thinking. omp lets it win over a
	// ":level" suffix on Model.
	Thinking string
	Tools    []string
	// AddDirs grants omp and its task agents access to approved directories
	// outside Workspace. The runner uses it for disposable scanner scratch.
	AddDirs    []string
	NoTools    bool
	MaxTime    time.Duration
	Profile    string
	ExtraEnv   []string
	EnvSpec    EnvSpec
	StdoutFile string
	// Progress, when set, receives a compact, live rendering of the run's
	// activity (tool calls and assistant narration) as the stream arrives, masked
	// with the env-derived redaction set. The CLI points it at os.Stderr for a
	// person watching an interactive run; it is nil for --json and non-terminal
	// stdout, leaving stdout byte-identical. A nil Progress is a no-op.
	Progress io.Writer
	// PathPrepend, when set, is put first on the child's PATH. The runner uses it
	// to expose a skill's staged toolchain bin dir to omp's bash tool.
	PathPrepend string
	// Limits stops the run mid-flight once a bound is crossed.
	Limits Limits
	// ExtraCost, when set, is spend made outside omp's stream that still
	// counts toward Limits.MaxCostUSD: the nested engine runs a skill started
	// from its shell, which report only to the parent's run dir. It returns the
	// run's total so far; the meter counts what it grew by during this attempt.
	ExtraCost func() float64
	// MaxOutputTokens, when above 0 and Model is an openrouter/ selector, is
	// sent to OpenRouter as the explicit output ceiling (clamped to the model's
	// catalog value). omp otherwise omits it and OpenRouter reserves the model's
	// whole completion window against the key's credit (issue #333).
	MaxOutputTokens int
	// SandboxProfile, when set, is a sandbox-exec profile omp is launched under
	// ([sandbox] mode = "macos"); every tool and MCP server omp starts inherits
	// it. The engine's own helper calls (catalog refresh, version) run outside.
	SandboxProfile string
	// Extensions are omp extension files loaded with --extension. Only
	// explicit paths load: --no-extensions still turns off omp's own
	// extension discovery. The runner uses one for a skill's
	// cyber_access_program (WriteAccessProgramExtension).
	Extensions []string
}

type Result struct {
	Text       string
	SessionID  string
	Usage      Usage
	RawJSONL   []byte
	ExitCode   int
	OMPVersion string
	Metered    Metered
	// ActualModel is the provider/model that served the run's last assistant
	// message, which can differ from the one requested when omp resolved a tier
	// word or fell back. Empty when the stream named none.
	ActualModel string
	// StopReason is omp's own account of why the session ended early, from the
	// last aborted or errored message ("Deadline exceeded", a provider error). It
	// is kept even when partial text was produced, which is exactly when the
	// process exit code alone says nothing more than "exit status 1".
	StopReason string
	// FinalStop is the stopReason of the run's last assistant message ("stop",
	// "toolUse", "length", "error", "aborted"), or "" when the stream named
	// none. Text is the last assistant message that had text, so it can be
	// narration from an earlier turn; only a final "stop" means Text is the
	// run's answer (#473).
	FinalStop string
	// CatalogRefresh is why the OpenRouter catalog refresh before this run
	// failed (refreshCatalog); empty when it worked or was not needed. The run
	// still went ahead.
	CatalogRefresh string
}

// Usage aliases the shared token/cost accounting type. omp produces it by
// parsing omp output; it is never marshaled here.
type Usage = usage.Usage

type Invoker interface {
	Run(ctx context.Context, req Request) (Result, error)
}

type Exec struct{}

func (Exec) Run(ctx context.Context, req Request) (Result, error) {
	path, err := resolveBinary(req.Binary)
	if err != nil {
		return Result{}, err
	}

	// --no-lsp: omp otherwise starts a language server for every file a run
	// writes (lsp.diagnosticsOnWrite), and rust-analyzer builds a scanned
	// repo's build.rs to answer. --no-rules: workspace rule files (.omp, .cursor,
	// .windsurf, .clinerules, ...) would be injected into every prompt.
	args := []string{
		"-p",
		"--mode", "json",
		"--no-session",
		"--no-skills",
		"--no-title",
		"--no-extensions",
		"--no-lsp",
		"--no-rules",
	}
	if req.Profile != "" {
		args = append(args, "--profile", req.Profile)
	}
	if req.Workspace != "" {
		args = append(args, "--cwd", req.Workspace)
	}
	for _, dir := range req.AddDirs {
		if dir != "" {
			args = append(args, "--add-dir", dir)
		}
	}
	for _, ext := range req.Extensions {
		if ext != "" {
			args = append(args, "--extension", ext)
		}
	}
	// Every run carries Aeon's OpenRouter app attribution (attribution.go).
	if ext := attributionExtension(); ext != "" {
		args = append(args, "--extension", ext)
	}
	if modelArg(req.Model) {
		args = append(args, "--model", req.Model)
	}
	if req.Thinking != "" {
		args = append(args, "--thinking", req.Thinking)
	}
	if req.NoTools {
		args = append(args, "--no-tools")
	} else if len(req.Tools) > 0 {
		args = append(args, "--tools", strings.Join(req.Tools, ","))
	}
	if req.AppendSys != "" {
		args = append(args, "--append-system-prompt", req.AppendSys)
	}
	if req.ConfigPath != "" {
		args = append(args, "--config", req.ConfigPath)
	}
	if req.MaxTime > 0 {
		args = append(args, "--max-time", formatDuration(req.MaxTime))
	}
	if req.PromptFile != "" {
		args = append(args, "@"+req.PromptFile)
	}
	if req.Prompt != "" {
		args = append(args, req.Prompt)
	}

	// --max-time is omp's own clock: it is checked between turns, so a stalled
	// provider socket or a stuck tool or MCP child can keep omp past it with
	// nothing on the Go side to end it (#472). The deadline here kills the
	// process tree (cmd.Cancel) once omp has had killGrace to stop by itself.
	parent := ctx
	var stop context.CancelFunc
	if req.MaxTime > 0 {
		ctx, stop = context.WithTimeout(ctx, req.MaxTime+killGrace)
	} else {
		ctx, stop = context.WithCancel(ctx)
	}
	defer stop()
	m := newMeter(req.Limits, stop)
	if req.ExtraCost != nil {
		base := req.ExtraCost()
		m.extra = func() float64 { return max(req.ExtraCost()-base, 0) }
	}
	name, argv := path, args
	if req.SandboxProfile != "" {
		name, argv = sandbox.Command(req.SandboxProfile, path, args)
	}
	cmd := exec.CommandContext(ctx, name, argv...)
	cmd.Dir = req.Workspace
	var stdout, stderr bytes.Buffer
	groups := newGroupTracker()
	cmd.Stdout = io.MultiWriter(&stdout, m, groups)
	cmd.Stderr = &stderr
	var cleanupEnv func()
	cmd.Env, cleanupEnv = ChildEnvWithCleanup(req)
	defer cleanupEnv()
	catalogNote := refreshCatalog(ctx, path, cmd.Env, req.Profile, req.Model)
	capHome, cleanupCap, note, err := outputCapHome(ctx, path, cmd.Env, req)
	if err != nil {
		return Result{}, fmt.Errorf("prepare max_output_tokens: %w", err)
	}
	defer cleanupCap()
	if capHome != "" {
		cmd.Env = setEnv(cmd.Env, "HOME", capHome)
	} else if note != "" {
		fmt.Fprintln(os.Stderr, note)
	}
	// Run omp in its own process group so a timeout or cancel kills the whole
	// tree (tool subprocesses, MCP servers, curl) instead of orphaning children
	// that keep burning tokens after the parent is gone. omp starts each bash
	// tool call in a group of its own, so the cancel goes through killTree.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		if err := killTree(cmd.Process.Pid); err != nil {
			return cmd.Process.Kill()
		}
		return nil
	}
	cmd.WaitDelay = 10 * time.Second

	// omp.jsonl is written as the stream arrives, so a run can be followed
	// while it is in flight.
	live := openLiveTrace(req.StdoutFile, req.EnvSpec)
	// The stored copy (the buffer parsed below and the live file) is thinned of
	// repeated progress snapshots; the meter and the group tracker see all of it.
	stored := newUpdateCoalescer(io.MultiWriter(&stdout, live))
	outs := []io.Writer{stored, m, groups}
	// The live progress view, when asked for, reads the raw stream (before the
	// coalescer thins it) and renders to req.Progress, masking with the
	// start-of-run set. The final trace is masked more fully at run end.
	if req.Progress != nil {
		outs = append(outs, newProgressRenderer(req.Progress, RedactionValues(os.Environ(), req.EnvSpec), m.costUSD))
	}
	cmd.Stdout = io.MultiWriter(outs...)

	started := time.Now()
	err = cmd.Start()
	if err == nil {
		groups.Start(cmd.Process.Pid)
		err = cmd.Wait()
	}
	elapsed := time.Since(started)
	groups.Stop()
	reapProcessGroup(cmd, groups)
	// Mask every credential this run injected before the stream is kept
	// anywhere: omp.jsonl is a durable run artifact read by logs, trace and
	// evidence review, and RawJSONL feeds the scorer's tool trace. A tool that
	// prints the environment would otherwise leave the value on disk (#344).
	// The file was written live as omp ran (liveTrace); it is rewritten here
	// from the whole stream, masking every value the live view saw too.
	_ = stored.Close()
	secrets := unionValues(live.Close(), RedactionValues(os.Environ(), req.EnvSpec))
	raw := RedactJSONL(secrets, stdout.Bytes())
	if req.StdoutFile != "" {
		writeTraceFile(req.StdoutFile, raw)
	}
	res, perr := Parse(raw)
	res.RawJSONL = raw
	res.CatalogRefresh = catalogNote
	if cmd.ProcessState != nil {
		res.ExitCode = cmd.ProcessState.ExitCode()
	}
	if ver := version(path); ver != "" {
		res.OMPVersion = ver
	}
	var limitErr *LimitError
	res.Metered, limitErr = m.finish()
	if limitErr != nil {
		return res, limitErr
	}
	if err != nil {
		cause := perr
		if cause == nil && res.StopReason != "" {
			cause = errors.New(res.StopReason)
		}
		if errors.Is(ctx.Err(), context.DeadlineExceeded) && parent.Err() == nil {
			// The engine killed omp at its own deadline: that is the outcome,
			// whatever the stream said last or omp printed on the way down.
			cause = fmt.Errorf("omp ran past --max-time %s and was killed after a %s grace: %w", formatDuration(req.MaxTime), killGrace, context.DeadlineExceeded)
		}
		return res, runError(secrets, res, stderr.String(), err, cause)
	}
	return res, finalAnswerError(secrets, res, perr, stderr.String(), req.MaxTime, elapsed)
}

// killGrace is how long past --max-time omp gets to stop by itself before
// Exec.Run kills it. omp checks --max-time between turns, so a healthy run
// overshoots by at most the turn in flight. A var so tests can shorten it.
var killGrace = 2 * time.Minute

// finalAnswerError is the outcome of an omp run that exited 0: nil when the
// run ended on a final answer, else why it did not. res.Text is kept either way
// so the operator can read what the run got to.
//
// omp exits 0 for a run it ended without a final answer: --max-time is checked
// between turns, so a run out of time returns after a toolUse turn with no
// error, and a silent abort ends the same way. Parse then reports the last
// text an earlier turn produced ("i'll scan the repo now"), which used to be
// scored, notified and committed as the run's result (#473). Only a final
// assistant message that stopped with "stop" is an answer; a stream that names
// no stop reason at all is taken as before.
func finalAnswerError(secrets []string, res Result, perr error, stderr string, maxTime, elapsed time.Duration) error {
	timedOut := maxTime > 0 && elapsed >= maxTime
	if res.Text == "" {
		if perr == nil {
			return nil
		}
		// omp 18.8.3 stops a run whose --max-time fires during a tool call by
		// cancelling the tool and exiting 0 with no answer and no abort message,
		// which read as an opaque parse error instead of a timeout.
		if timedOut && (errors.Is(perr, ErrNoAssistantText) || errors.Is(perr, ErrEmptyOutput)) {
			return fmt.Errorf("omp stopped at --max-time %s before a final answer: %w", formatDuration(maxTime), perr)
		}
		return fmt.Errorf("parse omp json: %w", perr)
	}
	if res.FinalStop == "" || res.FinalStop == "stop" {
		return nil
	}
	var cause error
	switch {
	case timedOut:
		msg := fmt.Sprintf("omp stopped at --max-time %s before a final answer (last turn ended %q)", formatDuration(maxTime), res.FinalStop)
		if res.StopReason != "" {
			msg += ": " + res.StopReason
		}
		cause = errors.New(msg)
	case res.StopReason != "":
		cause = errors.New(res.StopReason)
	default:
		cause = fmt.Errorf("omp exited before a final answer (last turn ended %q)", res.FinalStop)
	}
	return runError(secrets, res, stderr, nil, cause)
}

// ChildEnv returns the environment an omp run executes with, which is also what
// every MCP server omp spawns inherits: the filtered parent env plus the run's
// credentials, the staged toolchain PATH, the running engine as `aeon` on
// PATH (selfBinDir), the isolated $HOME, and on a local run with outbound off
// an empty config home for gh and git (emptyConfigEnv). That dir is removed
// before ChildEnv returns, so it is only for reading the env; a caller that
// starts a process with it uses ChildEnvWithCleanup.
//
// Isolate MCP-server discovery from the operator's machine. omp discovers MCP
// servers from a fixed set of home-level configs (~/.claude.json,
// ~/.cursor/mcp.json, ~/.gemini/settings.json, ...) resolved through $HOME,
// and boots them when the agent first uses a tool. On a workstation those can
// carry servers like chrome-devtools that spawn a real browser - leaking the
// operator's environment into a control-plane run. There is no omp flag to
// disable this, and neither the composer shape nor CLAUDE_CONFIG_DIR gates the
// top-level ~/.claude.json read. Redirecting $HOME to a dir that contains only
// a view of the real ~/.omp scoped to the run's profile (isolatedHome) keeps
// auth/profile working while hiding every operator MCP source. The workspace .omp/mcp.json the runner writes is read
// from the run cwd, not $HOME, so a skill that declares its own servers still
// gets them. Best-effort: on failure the run proceeds without isolation.
func ChildEnv(req Request) []string {
	env, cleanup := ChildEnvWithCleanup(req)
	cleanup()
	return env
}

// ChildEnvWithCleanup is ChildEnv with the per-run dirs kept until the caller
// runs the returned cleanup, once every process started with the env has exited.
func ChildEnvWithCleanup(req Request) ([]string, func()) {
	env := BuildEnv(os.Environ(), req.EnvSpec)
	cleanup := func() {}
	if noStoredCredentials(env, req.EnvSpec) {
		var dir string
		dir, cleanup = emptyConfigHome()
		for _, kv := range emptyConfigEnv(dir) {
			k, v, _ := strings.Cut(kv, "=")
			env = setEnv(env, k, v)
		}
	}
	// Last, so a value the runner pins (the sandbox's GH_CONFIG_DIR) wins.
	env = append(env, req.ExtraEnv...)
	if req.PathPrepend != "" {
		env = prependPath(env, req.PathPrepend)
	}
	// The running engine goes first, so `aeon` in a skill's shell is always
	// the binary running it, whatever else PATH holds.
	if dir := selfBinDir(req.Workspace); dir != "" {
		env = prependPath(env, dir)
	}
	if home := isolatedHome(req.Profile); home != "" {
		env = setEnv(env, "HOME", home)
	}
	return withNativesDir(env), cleanup
}

// withNativesDir points omp's native addon loader at the operator's real
// ~/.omp/natives when env's $HOME is an isolated or capped home (one that
// records the real ~/.omp in capHomeMarker). The loader would otherwise look
// under $HOME/.omp/natives, which the view no longer links. It reads
// PI_NATIVES_DIR first, then $XDG_DATA_HOME/omp/natives when that omp dir
// exists, then ~/.omp/natives (omp v18.8.3 natives/native/loader-state.js),
// so an operator value or an XDG layout is left to the loader as before.
func withNativesDir(env []string) []string {
	m := envMap(env)
	if strings.TrimSpace(m["PI_NATIVES_DIR"]) != "" {
		return env
	}
	if x := m["XDG_DATA_HOME"]; x != "" {
		if _, err := os.Stat(filepath.Join(x, "omp")); err == nil {
			return env
		}
	}
	raw, err := os.ReadFile(filepath.Join(m["HOME"], capHomeMarker))
	if err != nil {
		return env
	}
	realOmp := strings.TrimSpace(string(raw))
	if realOmp == "" {
		return env
	}
	return setEnv(env, "PI_NATIVES_DIR", filepath.Join(realOmp, "natives"))
}

// ProfileMCPServers returns the names of the MCP servers omp's own user-level
// config declares for profile (and the default profile). The isolated $HOME
// hides the operator's editor configs but not these, because its view links
// the profile's own agent dir; omp would mount them in every run, outside the
// skill's declared tools and outside the computer-use interceptor. The runner
// masks each one in the run's workspace .omp/mcp.json.
func ProfileMCPServers(profile string) []string {
	root, err := realOmpDir()
	if err != nil {
		return nil
	}
	dirs := []string{filepath.Join(root, "agent")}
	if profile != "" {
		dirs = append(dirs, filepath.Join(root, "profiles", profile, "agent"))
	}
	seen := map[string]bool{}
	var out []string
	for _, d := range dirs {
		for _, f := range []string{"mcp.json", ".mcp.json"} {
			raw, err := os.ReadFile(filepath.Join(d, f))
			if err != nil {
				continue
			}
			var v struct {
				Servers map[string]json.RawMessage `json:"mcpServers"`
			}
			if json.Unmarshal(raw, &v) != nil {
				continue
			}
			for name := range v.Servers {
				if !seen[name] {
					seen[name] = true
					out = append(out, name)
				}
			}
		}
	}
	sort.Strings(out)
	return out
}

// reapProcessGroup SIGKILLs what omp left running after the parent process
// returns. omp can hand control back on a normal exit while a tool subprocess it
// backgrounded ("Backgrounded as job ...") is still running; left alone that
// orphan keeps writing to the workspace after the run, and its renewable lock,
// is gone (issue #237). omp starts each bash tool call in a process group of its
// own, so the groups the tracker recorded while omp was alive are killed first
// (see groupTracker for why each is safe to kill), then omp's own group. omp is
// started with Setpgid so its pgid equals its pid; Run/Wait has already reaped
// it, so the negative-pid signal targets only strays, and an empty group
// (ESRCH) is ignored.
func reapProcessGroup(cmd *exec.Cmd, groups *groupTracker) {
	defer groups.finish()
	if cmd.Process == nil {
		return
	}
	for _, g := range groups.Groups() {
		_ = syscall.Kill(-g, syscall.SIGKILL)
	}
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
}

// isolatedHome returns (creating once per profile) a directory suitable as
// $HOME for an omp run on profile. Its .omp is a view of the operator's real
// ~/.omp holding only what omp reads for that profile (see linkOmpView), so omp
// resolves its profile and credential vault normally while finding none of the
// operator's home-level MCP discovery configs, and a skill's shell finds no
// other vault through ~ (issue #350). Each profile gets its own home so
// concurrent runs on different profiles never see each other's vault. Returns
// "" (no isolation) if the real ~/.omp is missing or the layout cannot be
// prepared.
func isolatedHome(profile string) string {
	profile = ompProfile(profile)
	if strings.ContainsRune(profile, filepath.Separator) || strings.HasPrefix(profile, ".") {
		return "" // not a profile omp accepts; omp rejects the run itself
	}
	realHome, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	base := filepath.Join(os.TempDir(), "aeon-omp-home")
	name := profile
	if name == "" {
		name = "default"
	}
	iso := filepath.Join(base, name)
	// A delegated child's aeon process is spawned by the parent's omp, which
	// already runs with HOME=iso. Re-entering isolation here would compute
	// realOmp as iso/.omp - the view itself - and link it to itself, so the
	// child's omp hits ELOOP on every ~/.omp read. The top-level run already
	// built the view from the operator's real ~/.omp; a nested run on the same
	// profile reuses it untouched.
	if filepath.Clean(realHome) == iso {
		return iso
	}
	realOmp := filepath.Join(realHome, ".omp")
	// A child of an isolated or max_output_tokens run inherits that run's
	// temporary $HOME; link the operator's real ~/.omp it records, not the
	// temporary view.
	if raw, err := os.ReadFile(filepath.Join(realHome, capHomeMarker)); err == nil {
		if p := strings.TrimSpace(string(raw)); p != "" {
			realOmp = p
		}
	}
	if _, err := os.Stat(realOmp); err != nil {
		return ""
	}
	if err := os.MkdirAll(iso, 0o700); err != nil {
		return ""
	}
	// Before #350 the shared home linked the whole ~/.omp at base/.omp.
	if fi, err := os.Lstat(filepath.Join(base, ".omp")); err == nil && fi.Mode()&os.ModeSymlink != 0 {
		_ = os.Remove(filepath.Join(base, ".omp"))
	}
	marker := filepath.Join(iso, capHomeMarker)
	if raw, err := os.ReadFile(marker); err != nil || strings.TrimSpace(string(raw)) != realOmp {
		if err := os.WriteFile(marker, []byte(realOmp+"\n"), 0o600); err != nil {
			return ""
		}
	}
	if err := linkOmpView(realOmp, filepath.Join(iso, ".omp"), profile); err != nil {
		return ""
	}
	linkCompilerCaches(operatorHome(realOmp), iso)
	return iso
}

// compilerCacheDirs are the home-relative dirs where Solidity toolchains keep
// downloaded compilers: svm-rs (forge) uses ~/.svm when it exists, else the
// platform data dir, and solc-select (Slither) uses ~/.solc-select. A run's
// isolated $HOME would otherwise hide them, so forge or Slither in a skill's
// shell re-downloads the pinned solc on every run and fails offline (an
// sc-audit local-mode run ended compile-fail on a project the operator builds
// fine). They hold compiler binaries only, no credentials, and nothing omp
// reads for MCP discovery.
//
// Homebrew's API cache (the signed formula and cask JSON, not bottles) is
// linked too: in an empty home brew downloads it first and prints a progress
// line `brew mcp-server` cannot encode, so the server died on its first tool
// call and brew-health never got data.
var compilerCacheDirs = []string{
	".svm",
	filepath.Join("Library", "Application Support", "svm"),
	filepath.Join(".local", "share", "svm"),
	".solc-select",
	filepath.Join("Library", "Caches", "Homebrew", "api"),
	filepath.Join(".cache", "Homebrew", "api"),
}

// operatorHome returns the operator's real home given the real ~/.omp a view
// was built from, or "" when realOmp is not a home's .omp dir.
func operatorHome(realOmp string) string {
	if filepath.Base(realOmp) != ".omp" {
		return ""
	}
	return filepath.Dir(realOmp)
}

// linkCompilerCaches links each compilerCacheDirs entry that exists under
// realHome into home at the same relative path. Best-effort: a missing cache or
// a failed link leaves the run to download the compiler as before.
func linkCompilerCaches(realHome, home string) {
	if realHome == "" || filepath.Clean(realHome) == filepath.Clean(home) {
		return
	}
	for _, rel := range compilerCacheDirs {
		target := filepath.Join(realHome, rel)
		if fi, err := os.Stat(target); err != nil || !fi.IsDir() {
			continue
		}
		link := filepath.Join(home, rel)
		if err := os.MkdirAll(filepath.Dir(link), 0o700); err != nil {
			continue
		}
		_ = ensureSymlink(target, link)
	}
}

// ompProfile normalizes profile the way omp does: blank and "default" both
// select the default profile, whose state is ~/.omp itself.
func ompProfile(profile string) string {
	profile = strings.TrimSpace(profile)
	if profile == "default" {
		return ""
	}
	return profile
}

// linkOmpView makes dst a view of realOmp holding only what omp reads for
// profile. A named profile keeps all of its state, its vault included, under
// profiles/<name>, so the view links that one profile; the native addons are
// reached through PI_NATIVES_DIR (withNativesDir) instead of a link. It leaves
// out the default agent dir (the operator's own omp vault, history and
// sessions), every other profile's vault, and the rest of the operator's omp
// state, none of which a run needs and all of which a skill's shell would
// otherwise read through ~/.omp (issue #350). The default profile is ~/.omp
// itself, so its view links every entry except profiles/. Safe to repeat and
// to race: an entry already linked to the same target is left alone, and a
// link the view no longer wants (left by an older layout, or pointing at a
// real ~/.omp that has since gone) is removed.
func linkOmpView(realOmp, dst, profile string) error {
	if err := os.MkdirAll(dst, 0o700); err != nil {
		return err
	}
	if profile == "" {
		entries, err := os.ReadDir(realOmp)
		if err != nil {
			return err
		}
		want := map[string]bool{}
		for _, e := range entries {
			if e.Name() == "profiles" {
				continue
			}
			want[e.Name()] = true
			if err := ensureSymlink(filepath.Join(realOmp, e.Name()), filepath.Join(dst, e.Name())); err != nil {
				return err
			}
		}
		pruneLinks(dst, want)
		return nil
	}
	pruneLinks(dst, nil)
	// omp creates a profile's dir on first use; create it in the real ~/.omp,
	// where that state belonged before the view, so a vault omp writes on a
	// fresh runner persists there.
	own := filepath.Join(realOmp, "profiles", profile)
	if err := os.MkdirAll(own, 0o700); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Join(dst, "profiles"), 0o700); err != nil {
		return err
	}
	pruneLinks(filepath.Join(dst, "profiles"), map[string]bool{profile: true})
	return ensureSymlink(own, filepath.Join(dst, "profiles", profile))
}

// pruneLinks removes every symlink directly in dir whose name is not in keep.
// Real files and dirs are omp's own state in the view and are left alone.
func pruneLinks(dir string, keep map[string]bool) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if e.Type()&os.ModeSymlink != 0 && !keep[e.Name()] {
			_ = os.Remove(filepath.Join(dir, e.Name()))
		}
	}
}

// ensureSymlink points link at target, replacing a stale link. A real file or
// dir already at link is state omp wrote into the view itself and is kept.
// Another run creating the same link concurrently is not an error.
func ensureSymlink(target, link string) error {
	if fi, err := os.Lstat(link); err == nil {
		if fi.Mode()&os.ModeSymlink == 0 {
			return nil
		}
		if got, err := os.Readlink(link); err == nil && got == target {
			return nil
		}
		_ = os.Remove(link)
	}
	err := os.Symlink(target, link)
	if err != nil {
		if got, rerr := os.Readlink(link); rerr == nil && got == target {
			return nil
		}
	}
	return err
}

// prependPath puts dir first on the PATH entry of env (creating PATH if absent),
// so a staged toolchain bin dir shadows any system copy without dropping the
// runner's own PATH the child still needs for git/gh/omp's tools.
func prependPath(env []string, dir string) []string {
	const prefix = "PATH="
	for i, e := range env {
		if strings.HasPrefix(e, prefix) {
			cur := e[len(prefix):]
			if cur == "" {
				env[i] = prefix + dir
			} else {
				env[i] = prefix + dir + string(os.PathListSeparator) + cur
			}
			return env
		}
	}
	return append(env, prefix+dir)
}

// setEnv returns env with key set to val, replacing any existing entry so the
// child sees exactly one definition regardless of platform lookup order.
func setEnv(env []string, key, val string) []string {
	prefix := key + "="
	out := env[:0:0]
	for _, e := range env {
		if !strings.HasPrefix(e, prefix) {
			out = append(out, e)
		}
	}
	return append(out, prefix+val)
}

// RunError is a nonzero omp exit. Cause is why the run failed and is all
// Classify reads; Stderr is whatever else omp printed, kept for the operator.
type RunError struct {
	ExitCode int
	Partial  bool // the run produced text before it failed
	Cause    string
	Stderr   string
}

func (e *RunError) Error() string {
	msg := e.Cause
	if e.Stderr != "" {
		msg += " (stderr: " + e.Stderr + ")"
	}
	if e.Partial {
		return fmt.Sprintf("omp exit %d (partial result kept): %s", e.ExitCode, msg)
	}
	return fmt.Sprintf("omp exit %d: %s", e.ExitCode, msg)
}

// runErrorMessage picks the cause of a nonzero omp exit and the stderr to keep
// beside it. A provider error Parse recovered from stdout (perr) is the cause
// whenever it carries one: omp prints warnings on stderr (an MCP server not
// ready, models.yml compat, session persistence), so preferring any nonempty
// stderr turned a 429 that came with a warning into a plain `error` that
// neither cascades nor pauses the provider. omp also routinely exits nonzero
// with an empty stderr after a terminal provider error (a 403 key-limit
// rejection, say), where the bare process error would say only "exit status
// 1" (issue #221). Without a parsed cause, nonempty stderr is the best account,
// then the process error.
func runErrorMessage(stderr string, cmdErr, perr error) (cause, detail string) {
	stderr = strings.TrimSpace(StripCrashDump(stderr))
	// perr wins only when it carries a real provider cause. The generic
	// no-text/empty-output sentinels carry none, so a nonzero exit that is
	// actually a timeout/kill (cmdErr, e.g. "context deadline exceeded", which
	// Classify routes to `timeout`) must not be masked by them.
	if perr != nil && !errors.Is(perr, ErrEmptyOutput) && !errors.Is(perr, ErrNoAssistantText) {
		cause = perr.Error()
		if stderr != "" && !strings.Contains(stderr, cause) {
			detail = stderr
		}
		return cause, detail
	}
	if stderr != "" {
		return stderr, ""
	}
	if cmdErr != nil {
		return cmdErr.Error(), ""
	}
	if perr != nil {
		return perr.Error(), ""
	}
	return "omp run failed", ""
}

// runError builds the error for a nonzero omp exit, masking secrets in both
// the cause and the stderr kept with it.
func runError(secrets []string, res Result, stderr string, cmdErr, perr error) error {
	cause, detail := runErrorMessage(stderr, cmdErr, perr)
	return &RunError{
		ExitCode: res.ExitCode,
		Partial:  res.Text != "",
		Cause:    RedactString(secrets, cause),
		Stderr:   RedactString(secrets, detail),
	}
}

func version(path string) string {
	cmd := exec.Command(path, "--version")
	cmd.Env = HelperEnv()
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func formatDuration(d time.Duration) string {
	if d < time.Minute {
		return fmt.Sprintf("%ds", int(d.Seconds()))
	}
	if d%time.Minute == 0 {
		return fmt.Sprintf("%dm", int(d.Minutes()))
	}
	return fmt.Sprintf("%ds", int(d.Seconds()))
}

// modelArg reports whether model is passed to omp as --model. Empty and the
// capability tier words are not model ids: omp would look a tier word up as one
// and fail, so they leave the choice to omp instead.
func modelArg(model string) bool {
	switch strings.ToLower(strings.TrimSpace(model)) {
	case "", "auto", "standard", "small", "smol", "scorer", "top", "slow":
		return false
	}
	return true
}
