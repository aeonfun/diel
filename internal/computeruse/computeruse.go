// Package computeruse enforces the guardrails on the computer-use subsystem
// (spec section 8). Computer use is the highest-blast capability the product
// exposes, so it fails closed: a computer-use skill runs only when the operator
// has enabled it with a non-empty domain allowlist, a backend its executor may
// use (a local browser needs the local executor and an isolated profile; a
// remote browser runs anywhere), and the emergency stop clear. High-consequence
// actions must be confirmed, every action is logged, and arbitrary desktop
// control is out of scope.
//
// This package holds the policy and its mechanisms - preflight, per-action
// decision, the interceptor proxy and its pre-run probe, emergency stop, action
// log, and the guardrail prompt. It does not drive a browser; the browser tool
// is an MCP server the operator wires under [[tools.servers]].
package computeruse

import (
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/aeonfun/aeon-next/internal/config"
	"github.com/aeonfun/aeon-next/internal/daemon"
)

// Capability is the capability name a computer-use skill must declare.
const Capability = "computer_use"

// defaultConfirm is the built-in set of actions that always require confirmation
// before the agent takes them, used when the operator declares none.
var defaultConfirm = []string{"publish", "purchase", "send", "delete", "submit"}

// Decision is the verdict for one proposed action.
type Decision struct {
	Verdict string // "allow" | "confirm" | "deny"
	Reason  string
}

// Wants reports whether a skill uses the computer-use capability.
func Wants(capabilities []string) bool {
	for _, c := range capabilities {
		if c == Capability {
			return true
		}
	}
	return false
}

// ConfirmActions returns the effective confirm set for a policy.
func ConfirmActions(cu config.ComputerUse) []string {
	if len(cu.ConfirmActions) > 0 {
		return cu.ConfirmActions
	}
	return defaultConfirm
}

// Backend kinds. A local backend drives a browser on the operator's machine; a
// remote backend drives a cloud browser reachable from any executor.
const (
	backendLocal       = "local"
	backendDesktop     = "desktop"
	backendBrowserbase = "browserbase"
	backendKernel      = "kernel"
)

// EffectiveBackend resolves the configured backend for a given executor. An
// empty backend and "local"/"desktop" are the local backend. "auto" drives the
// local backend on the local executor and a remote cloud browser on Actions.
// Any other value (including an unknown one) is returned as-is for the caller to
// validate, so an unrecognized backend fails closed rather than silently
// downgrading to local.
func EffectiveBackend(cu config.ComputerUse, executor string) string {
	switch strings.ToLower(strings.TrimSpace(cu.Backend)) {
	case "", backendLocal, backendDesktop:
		return backendLocal
	case "auto":
		if executor == "local" {
			return backendLocal
		}
		return backendBrowserbase
	case backendBrowserbase:
		return backendBrowserbase
	case backendKernel:
		return backendKernel
	default:
		return strings.ToLower(strings.TrimSpace(cu.Backend))
	}
}

// isLocalBackend reports whether a resolved backend drives a browser on the
// operator's own machine (and is therefore local-executor-only).
func isLocalBackend(backend string) bool {
	return backend == backendLocal || backend == backendDesktop
}

// knownBackend reports whether a resolved backend is one the runtime supports.
func knownBackend(backend string) bool {
	switch backend {
	case backendLocal, backendDesktop, backendBrowserbase, backendKernel:
		return true
	default:
		return false
	}
}

// Preflight is the fail-closed gate a computer-use run must pass before it
// starts. It returns a non-nil error (the reason to skip the run) unless every
// guardrail is satisfied. The gate is backend-based: a local backend is refused
// off the local executor (unless local_on_actions opts an Actions runner in) and
// requires an isolated browser profile, while a remote-browser backend
// (browserbase/kernel) may run on any executor. Every backend still requires the
// subsystem enabled, a non-empty domain allowlist, and a clear emergency stop.
// An unrecognized backend is refused.
func Preflight(cu config.ComputerUse, workspace, executor string) error {
	if !cu.Enabled {
		return fmt.Errorf("computer use is not enabled in config")
	}
	backend := EffectiveBackend(cu, executor)
	if !knownBackend(backend) {
		return fmt.Errorf("computer use backend %q is not recognized (use local, browserbase, kernel, or auto)", backend)
	}
	if isLocalBackend(backend) {
		if executor != "local" && !(executor == "actions" && cu.LocalOnActions) {
			return fmt.Errorf("computer use backend %q is local-only; refusing on executor %q (set computer_use.local_on_actions to use a browser installed on the runner)", backend, executor)
		}
		if strings.TrimSpace(cu.ProfileDir) == "" {
			return fmt.Errorf("local computer use requires an isolated browser profile (computer_use.profile_dir)")
		}
	}
	if len(cu.AllowDomains) == 0 {
		return fmt.Errorf("computer use requires a non-empty domain allowlist (computer_use.allow_domains)")
	}
	if Stopped(workspace) {
		return fmt.Errorf("computer use emergency stop is engaged")
	}
	return nil
}

// Decide returns the verdict for one proposed action against a domain. A domain
// outside the allowlist is denied; an in-scope high-consequence action must be
// confirmed; anything else in scope is allowed.
func Decide(cu config.ComputerUse, action, target string) Decision {
	host := hostOf(target)
	if host == "" || !domainAllowed(host, cu.AllowDomains) {
		return Decision{Verdict: "deny", Reason: "domain " + host + " is not on the allowlist"}
	}
	for _, a := range ConfirmActions(cu) {
		if strings.EqualFold(strings.TrimSpace(a), strings.TrimSpace(action)) {
			return Decision{Verdict: "confirm", Reason: action + " requires confirmation before it runs"}
		}
	}
	return Decision{Verdict: "allow"}
}

// stopPath is the emergency-stop marker. It lives in the workspace's per-user
// dir outside the workspace (daemon.EnvDir), which a sandboxed run can neither
// read nor write, so a skill cannot clear the stop meant to halt it. It only
// stops runs on the machine where it was engaged: a fresh Actions runner never
// has it, and there the emergency stop is disabling the workflow.
func stopPath(workspace string) (string, error) {
	dir, err := daemon.EnvDir(workspace)
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "computer-use.stop"), nil
}

// legacyStopPath is where the marker lived before, inside the workspace. A
// marker there still counts, so an upgrade never silently clears a stop.
func legacyStopPath(workspace string) string {
	return filepath.Join(workspace, ".aeon", "computer-use.stop")
}

// Stopped reports whether the emergency stop is engaged. A stop path that
// cannot be resolved counts as engaged.
func Stopped(workspace string) bool {
	if _, err := os.Stat(legacyStopPath(workspace)); err == nil {
		return true
	}
	p, err := stopPath(workspace)
	if err != nil {
		return true
	}
	_, err = os.Stat(p)
	return err == nil
}

// Stop engages the emergency stop: every subsequent computer-use action is
// blocked until Resume.
func Stop(workspace string) error {
	p, err := stopPath(workspace)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	return os.WriteFile(p, []byte("engaged\n"), 0o600)
}

// Resume clears the emergency stop, at its current and its legacy place.
func Resume(workspace string) error {
	for _, p := range []string{legacyStopPath(workspace), ""} {
		if p == "" {
			var err error
			if p, err = stopPath(workspace); err != nil {
				return err
			}
		}
		if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	return nil
}

// LogPath is the durable, committed action log.
func LogPath(workspace string) string {
	return filepath.Join(workspace, "memory", "computer-use", "actions.log")
}

// ActionLine renders one action-log entry (one trailing newline). The durable log
// at LogPath and the interceptor's out-of-sandbox spool share this exact format so
// the runner can concatenate spooled lines into the committed log verbatim.
//
// Fields are space-delimited, so each value is made log-safe first (a
// model-supplied URL with a newline cannot forge a line), and a non-empty
// reason is appended quoted so an allowlist deny and a confirm deny can be told
// apart.
func ActionLine(runID, action, target string, d Decision, now time.Time) string {
	line := fmt.Sprintf("%s run=%s action=%s target=%s verdict=%s",
		now.UTC().Format(time.RFC3339), logSafe(runID), logSafe(action), logSafe(target), logSafe(d.Verdict))
	if d.Reason != "" {
		line += " reason=" + strconv.Quote(d.Reason)
	}
	return line + "\n"
}

// AppendActionLog appends already-rendered action-log lines to the durable log,
// creating the directory. The runner uses it to ingest the interceptor's spool
// (written outside the omp tool sandbox) into the committed log after a run.
func AppendActionLog(workspace, lines string) error {
	if lines == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(LogPath(workspace)), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(LogPath(workspace), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.WriteString(lines)
	return err
}

// LogAction appends one action and its verdict to the durable action log.
func LogAction(workspace, runID, action, target string, d Decision, now time.Time) error {
	return AppendActionLog(workspace, ActionLine(runID, action, target, d, now))
}

// SystemPrompt is the guardrail text injected into a computer-use run so the
// agent knows its bounds: the allowlist, the actions it must confirm, the
// emergency stop, the action-log requirement, and the no-arbitrary-desktop rule.
func SystemPrompt(cu config.ComputerUse) string {
	var b strings.Builder
	b.WriteString("\n\nComputer-use guardrails (section 8):\n")
	b.WriteString("- Only browse these domains: " + strings.Join(cu.AllowDomains, ", ") + ". Do not navigate elsewhere.\n")
	acts := strings.Join(ConfirmActions(cu), ", ")
	if strings.TrimSpace(cu.ConfirmChannel) == "telegram" {
		b.WriteString("- Actions that " + acts + " (or mean the same) are held for the operator's approval on Telegram and denied if not approved within " +
			cu.ConfirmTimeout().String() + ". The tool call waits for the answer. Do not retry a denied action another way.\n")
	} else {
		b.WriteString("- Actions that " + acts + " (or mean the same) need operator confirmation and are denied when no operator is at the terminal. Do not retry a denied action another way.\n")
	}
	b.WriteString("- Every click is checked against the element it hits: a click by index is read from the page state, and a click by ref is resolved against browser_snapshot. A ref that is ambiguous or does not resolve, and any click at coordinates, needs the operator's confirmation. Click by element index or snapshot ref.\n")
	b.WriteString("- Use only the isolated browser profile or session provided. Do not touch other profiles or the wider desktop.\n")
	b.WriteString("- Arbitrary desktop control is not permitted. Browser actions only.\n")
	b.WriteString("- If anything looks wrong, stop; the operator can engage the emergency stop at any time.\n")
	return b.String()
}

func hostOf(target string) string {
	target = strings.TrimSpace(strings.ToLower(target))
	if target == "" {
		return ""
	}
	if !strings.Contains(target, "://") {
		target = "https://" + target
	}
	u, err := url.Parse(target)
	if err != nil {
		return ""
	}
	return u.Hostname()
}

// domainAllowed matches a host against the allowlist: an exact match or a
// subdomain of a listed registrable domain.
func domainAllowed(host string, allow []string) bool {
	for _, d := range allow {
		d = strings.TrimSpace(strings.ToLower(d))
		if d == "" {
			continue
		}
		// A "*.example.com" entry (the browser-use form) covers subdomains only;
		// a bare "*" allows any host.
		if d == "*" {
			return true
		}
		if base, ok := strings.CutPrefix(d, "*."); ok {
			if strings.HasSuffix(host, "."+base) {
				return true
			}
			continue
		}
		if host == d || strings.HasSuffix(host, "."+d) {
			return true
		}
	}
	return false
}
