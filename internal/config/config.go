package config

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/aeonfun/aeon-next/internal/capability"
	"github.com/aeonfun/aeon-next/internal/omp"
	"github.com/aeonfun/aeon-next/internal/sandbox"
	"github.com/pelletier/go-toml/v2"
)

const Version = 1

type File struct {
	Version       int                     `toml:"version"`
	OMP           OMP                     `toml:"omp"`
	Scheduler     Scheduler               `toml:"scheduler"`
	Models        Models                  `toml:"models"`
	Cascade       Cascade                 `toml:"cascade"`
	Subscriptions map[string]Subscription `toml:"subscriptions"`
	Channels      Channels                `toml:"channels"`
	Maintenance   Maintenance             `toml:"maintenance"`
	Heartbeat     Heartbeat               `toml:"heartbeat"`
	Grants        map[string]Grant        `toml:"grants"`
	Skills        map[string]SkillConfig  `toml:"skills"`
	Tools         Tools                   `toml:"tools"`
	ComputerUse   ComputerUse             `toml:"computer_use"`
	Actions       Actions                 `toml:"actions"`
	Telemetry     Telemetry               `toml:"telemetry"`
	Update        Update                  `toml:"update"`
	Sandbox       Sandbox                 `toml:"sandbox"`
	Secrets       Secrets                 `toml:"secrets"`
	Security      Security                `toml:"security"`
	WorkspaceDir  string                  `toml:"-"`
	Path          string                  `toml:"-"`
}

// Secrets is [secrets]. PassPrefix is the `pass` folder that holds this
// instance's secrets, one entry per name (<prefix>/<NAME>); `aeon secrets
// init` sets it. Pass maps a secret name to an entry elsewhere in the store
// and wins over the prefix. Both hold paths only, never values, so they are
// safe to commit.
type Secrets struct {
	PassPrefix string            `toml:"pass_prefix"`
	Pass       map[string]string `toml:"pass"`
}

// Update is [update]: which releases `aeon update` follows and whether
// scheduled ticks look for one. Channel "stable" (the default) follows tagged
// releases; "edge" follows the newest commit on the source repo's default
// branch. Check (default on) has run-due look once in a while and tell the
// operator on Telegram/Slack, doctor and the TUI; nothing is applied until the
// operator runs `aeon update`.
type Update struct {
	Channel string `toml:"channel"`
	Check   *bool  `toml:"check"`
}

// UpdateChannels are the values [update] channel accepts.
var UpdateChannels = map[string]bool{"": true, "stable": true, "edge": true}

// UpdateChannel is the channel in force: [update] channel, else stable.
func (f *File) UpdateChannel() string {
	if c := strings.TrimSpace(f.Update.Channel); c != "" {
		return c
	}
	return "stable"
}

// UpdateCheck reports whether scheduled ticks look for an update.
func (f *File) UpdateCheck() bool {
	return f.Update.Check == nil || *f.Update.Check
}

// Sandbox is [sandbox]: the OS sandbox a local omp run is launched in
// (internal/sandbox). Mode "macos" runs omp under sandbox-exec on a local macOS
// run, denying the operator's credential stores, the binaries that read them
// or send mail, and SMTP ports; "off" does not. Unset, it follows outbound
// (SandboxEffective): on for a local macOS run while outbound is off or
// approve, off otherwise. Where an explicit mode cannot apply (another OS, an
// Actions run, or a shell already inside sandbox-exec, which macOS will not
// nest) the run proceeds without it, or is refused when Required is true.
// [skills.<name>] sandbox overrides Mode.
type Sandbox struct {
	Mode     string `toml:"mode"`
	Required bool   `toml:"required"`
}

// SandboxFor returns the sandbox mode set for skill: the skill's own sandbox,
// else [sandbox] mode, else off. It ignores the default SandboxEffective
// applies to an unset mode.
func (f *File) SandboxFor(skill string) string {
	if m, _ := f.SandboxSetting(skill); m != "" {
		return m
	}
	return sandbox.ModeOff
}

// Where a skill's effective sandbox mode comes from (SandboxEffective).
const (
	SandboxFromSkill   = "skill"   // [skills.<name>] sandbox
	SandboxFromConfig  = "config"  // [sandbox] mode
	SandboxFromDefault = "default" // neither is set
)

// SandboxSetting returns the sandbox mode set for skill and where: the skill's
// own sandbox, else [sandbox] mode, else "" (unset).
func (f *File) SandboxSetting(skill string) (mode, source string) {
	if m := strings.TrimSpace(f.Skill(skill).Sandbox); m != "" {
		return m, SandboxFromSkill
	}
	if m := strings.TrimSpace(f.Sandbox.Mode); m != "" {
		return m, SandboxFromConfig
	}
	return "", ""
}

// SandboxDefaultApplies reports whether an unset sandbox mode means "macos"
// for a run on executor ("local" or "actions") on goos: outbound is not on,
// the run is local, and this is macOS with sandbox-exec. Outbound off strips
// the credentials from a run's environment, but a skill's shell can still
// name the operator's real logins on purpose (GH_CONFIG_DIR=~/.config/gh gh
// auth token, security find-generic-password, ssh -i ~/.ssh/<key>); only the
// sandbox denies those.
func (f *File) SandboxDefaultApplies(executor, goos string) bool {
	return !f.OutboundOn() && executor == "local" && goos == "darwin" && sandbox.ExecAvailable()
}

// SandboxEffective returns the sandbox mode a run of skill uses on executor
// on goos, and where it comes from. A set mode (the skill's own, else
// [sandbox] mode) always wins, so "off" opts out. Unset, it is "macos" where
// SandboxDefaultApplies, else off.
func (f *File) SandboxEffective(skill, executor, goos string) (mode, source string) {
	if m, src := f.SandboxSetting(skill); m != "" {
		return m, src
	}
	if f.SandboxDefaultApplies(executor, goos) {
		return sandbox.ModeMacOS, SandboxFromDefault
	}
	return sandbox.ModeOff, SandboxFromDefault
}

// Security is [security]. Outbound decides whether a skill run may reach a
// third party on its own: "off" (the default) withholds the credentials that
// file reports, open pull requests or issues, fork, push elsewhere or send
// email, tells the run to stage drafts only, and fails a run whose tool calls
// tried anyway; "on" hands them through as before. "approve" keeps every run
// exactly as "off" and lets the engine's dispatcher (internal/outbound) send
// a staged draft once the operator approves that exact version.
// OutboundDryRun holds approved drafts instead of sending them.
type Security struct {
	Outbound       string `toml:"outbound"`
	OutboundDryRun bool   `toml:"outbound_dry_run"`
}

// Outbound modes [security] outbound accepts.
const (
	OutboundOff     = "off"
	OutboundOn      = "on"
	OutboundApprove = "approve"
)

// Outbound is the outbound mode in force: [security] outbound, else off.
//
// On Actions the workflow pins the mode too (OUTBOUND_MODE, which a run cannot
// change, unlike aeon.toml), and the stricter of the two holds: a run that
// pushed outbound = "on" never turns off the withholding and the outbound
// scan for later runs.
func (f *File) Outbound() string {
	m := OutboundOff
	if v := strings.TrimSpace(f.Security.Outbound); v != "" {
		m = v
	}
	if os.Getenv("GITHUB_ACTIONS") == "true" {
		if pinned, ok := os.LookupEnv(OutboundPinEnv); ok {
			return stricterOutbound(m, strings.TrimSpace(pinned))
		}
	}
	return m
}

// OutboundPinEnv is the workflow's pinned outbound mode (see
// secrets.ModeEnv).
const OutboundPinEnv = "OUTBOUND_MODE"

// stricterOutbound is the stricter of two modes: off, then approve (runs as
// off, the engine sends), then on. A value that is none of them is off.
func stricterOutbound(a, b string) string {
	rank := map[string]int{OutboundOff: 0, OutboundApprove: 1, OutboundOn: 2}
	ra, oka := rank[a]
	rb, okb := rank[b]
	switch {
	case !oka || !okb:
		return OutboundOff
	case rb < ra:
		return b
	}
	return a
}

// OutboundOn reports whether skill runs may contact third parties themselves.
func (f *File) OutboundOn() bool {
	return f.Outbound() == OutboundOn
}

// OutboundApprove reports whether the engine sends staged drafts after the
// operator approves them. Skill runs stay stage-only either way.
func (f *File) OutboundApprove() bool {
	return f.Outbound() == OutboundApprove
}

// outboundModeError says why an outbound value is refused, or "".
func outboundModeError(m string) string {
	switch strings.TrimSpace(m) {
	case "", OutboundOff, OutboundOn, OutboundApprove:
		return ""
	}
	return "is not one of off, approve, on"
}

// Telemetry is [telemetry]: where run traces are exported.
type Telemetry struct {
	Langfuse Langfuse `toml:"langfuse"`
}

// Langfuse is [telemetry.langfuse]. Export is on when the engine's env holds
// AEON_LANGFUSE_PUBLIC_KEY and AEON_LANGFUSE_SECRET_KEY, unless Enabled
// is false. Host overrides AEON_LANGFUSE_HOST and the US cloud default.
// Content is how much text a trace carries: "full" (the default: prompts,
// model replies, tool input and output, the result), "output" (the result
// only) or "metadata" (no text at all). [skills.<name>] telemetry_content
// overrides it per skill.
type Langfuse struct {
	Enabled *bool  `toml:"enabled"`
	Host    string `toml:"host"`
	Content string `toml:"content"`
}

// TelemetryContents are the values [telemetry.langfuse] content and
// [skills.<name>] telemetry_content accept.
var TelemetryContents = map[string]bool{"": true, "full": true, "output": true, "metadata": true}

// TelemetryContentFor returns the content level a run of skill exports: the
// skill's own telemetry_content, else [telemetry.langfuse] content, else full.
func (f *File) TelemetryContentFor(skill string) string {
	if c := strings.TrimSpace(f.Skill(skill).TelemetryContent); c != "" {
		return c
	}
	if c := strings.TrimSpace(f.Telemetry.Langfuse.Content); c != "" {
		return c
	}
	return "full"
}

// sandboxModeError says why a sandbox mode value is refused, or "".
func sandboxModeError(m string) string {
	switch m = strings.TrimSpace(m); {
	case sandbox.Modes[m]:
		return ""
	case m == sandbox.ModeLinux:
		return "is reserved for a future Linux sandbox; use off or macos"
	}
	return "is not one of off, macos"
}

// Actions configures the generated GitHub Actions workflow. SourceRepo, when set
// to an "owner/name" slug, makes the scheduled workflow build the aeon binary
// from that repository instead of the workspace repo itself, so a state-only
// workspace (which carries no Go source and no state-ignoring .gitignore) can
// still run on Actions. SourceRef pins a branch or tag; empty uses the source
// repo's default branch. An empty SourceRepo keeps the default behavior: build
// from the workspace repo, which must then carry the aeon source (source and
// state co-located). Change it with `aeon source set`.
type Actions struct {
	SourceRepo string `toml:"source_repo"`
	SourceRef  string `toml:"source_ref"`
}

// ComputerUse bounds the computer-use subsystem (§8). It is disabled by default;
// a computer-use skill fails closed unless it is enabled with a non-empty domain
// allowlist. ConfirmActions is the set of high-consequence actions a run must
// confirm before taking; empty falls back to the built-in default (publish,
// purchase, send, delete, submit).
//
// Backend selects where the browser lives and, with it, which executors may run
// computer use. A local backend (the default, empty or "local"/"desktop") drives
// a browser on the operator's machine and is refused off the local executor. A
// remote-browser backend ("browserbase"/"kernel") drives a cloud browser and is
// allowed on any executor, since no local desktop is touched. "auto" picks the
// local backend on the local executor and a remote browser on Actions. An
// unrecognized backend fails closed.
//
// ConfirmChannel routes a confirm-set action to the operator when no terminal is
// attached (every scheduled or Actions run). "telegram" sends Approve/Deny
// buttons and holds the action until the operator taps one or
// ConfirmTimeoutMinutes (default 10) passes, which denies it. Empty keeps the
// terminal-only prompt: an unattended confirm is denied at once.
type ComputerUse struct {
	Enabled               bool     `toml:"enabled"`
	Backend               string   `toml:"backend"`
	ProfileDir            string   `toml:"profile_dir"`
	AllowDomains          []string `toml:"allow_domains"`
	ConfirmActions        []string `toml:"confirm_actions"`
	ConfirmChannel        string   `toml:"confirm_channel"`
	ConfirmTimeoutMinutes int      `toml:"confirm_timeout_minutes"`
	// LocalOnActions lets the local backend run on an Actions runner, driving a
	// browser the workflow installed on that throwaway machine (the scaffolded
	// workflow installs browser-use when this is true). Off by default.
	// On Actions set profile_dir to an absolute path on the runner (for example
	// under $RUNNER_TEMP) so the profile never lands in the checked-out
	// workspace. The file emergency stop (`aeon computer-use stop`) is
	// gitignored and so never present on a fresh runner; there the emergency stop
	// is disabling the workflow.
	LocalOnActions bool `toml:"local_on_actions"`
}

// ConfirmTimeout is how long a routed confirm waits for the operator.
func (c ComputerUse) ConfirmTimeout() time.Duration {
	if c.ConfirmTimeoutMinutes > 0 {
		return time.Duration(c.ConfirmTimeoutMinutes) * time.Minute
	}
	return 10 * time.Minute
}

type Tools struct {
	Servers []ToolServer `toml:"servers"`
}

type ToolServer struct {
	Name      string   `toml:"name"`
	Transport string   `toml:"transport"`
	Command   string   `toml:"command"`
	Args      []string `toml:"args"`
	Scope     string   `toml:"scope"`
	// Capability is the capability a call to this server requires (§6). When it
	// is write-capable, the runtime strips this server's tools from a run that
	// lacks a matching grant, so the model cannot invoke it. Empty means the
	// capability is inferred from the tool name, or none is required.
	Capability string `toml:"capability"`
}

type OMP struct {
	Provider string `toml:"provider"`
	Profile  string `toml:"profile"`
	Binary   string `toml:"binary"`
}

type Scheduler struct {
	Timezone          string  `toml:"timezone"`
	TickSeconds       int     `toml:"tick_seconds"`
	CatchUpHours      int     `toml:"catch_up_hours"`
	CircuitFails      int     `toml:"circuit_fails"`
	CircuitPauseHours int     `toml:"circuit_pause_hours"`
	StuckAfterMinutes int     `toml:"stuck_after_minutes"`
	DailyCostCapUSD   float64 `toml:"daily_cost_cap_usd"`
	// CostCapBasis is what daily_cost_cap_usd (and [heartbeat]'s) counts:
	// "billed" (the default) counts only usage an API key paid for, so runs
	// on a subscription login, whose real cost is $0, do not use up the cap;
	// "list" counts every run at list price.
	CostCapBasis string `toml:"cost_cap_basis"`
	// MaxRunCostUSD stops a run once per-turn cost.total from omp's live stream
	// exceeds it, and still flags a completed run that went over. A stream that
	// omits cost.total is not stopped mid-flight: the post-run pricing estimate
	// is applied only after omp returns. An instance that already set this key
	// used to be flagged after the run; the same key now also kills the run, and
	// that stop counts as a failed skill. Zero disables it.
	MaxRunCostUSD float64 `toml:"max_run_cost_usd"`
	// TickSilenceMinutes is how long without a run-due tick counts as silence
	// (the pinger or cron stopped delivering). The first tick after such a gap
	// sends one alert per outage, and doctor warns while it is still open. The
	// threshold is raised to four times the instance's typical tick interval
	// when that is longer, so a cron-only instance is not flagged. The tick
	// history is the workflow's run list on Actions and a gitignored record in
	// .aeon/ locally; nothing is committed. Zero means 120; a negative value
	// turns the alert off and stops recording ticks.
	TickSilenceMinutes int `toml:"tick_silence_minutes"`
	// LockSkipAlertTicks is how many run-due ticks in a row may skip because
	// another run holds the workspace lock before one Error alert names the
	// holder. Each skipped tick first runs the watchdog, which reaps a holder
	// past its step deadline; a streak this long means it found nothing to reap.
	// The count is local (.aeon/lock-skips.json) and resets on the next tick
	// that gets the lock. Zero means 30 (2.5 hours at the default 5-minute tick);
	// a negative value turns the alert off.
	LockSkipAlertTicks int `toml:"lock_skip_alert_ticks"`
	// MaxToolCalls and MaxTurns stop a run mid-flight at the tool call or turn
	// that would exceed them, independent of tokens: many cheap calls can still
	// do damage. Zero disables each. [skills.<name>] can set its own.
	MaxToolCalls int `toml:"max_tool_calls"`
	MaxTurns     int `toml:"max_turns"`
	// Owner is the executor ("actions" or "local") whose run-due runs the
	// scheduled skills that may run anywhere (runtime "any"), drains the shared
	// outbox's unstamped items and polls Telegram approvals. A skill pinned to a
	// runtime is scheduled only there. Empty resolves per workspace: see
	// due.Owner.
	Owner string `toml:"owner"`
}

type Cascade struct {
	Order                 []string `toml:"order"`
	On                    []string `toml:"on"`
	UsageThresholdPercent int      `toml:"usage_threshold_percent"`
}

type Subscription struct {
	Provider    string `toml:"provider"`
	RenewalDate string `toml:"renewal_date"`
	RenewalTime string `toml:"renewal_time"`
	// Timezone interprets the renewal wall-clock (§4 line 278). Renewals bill in
	// the plan's own zone, which can differ from the scheduler's; an empty value
	// defaults to the scheduler timezone at load.
	Timezone           string `toml:"timezone"`
	UsageTargetPercent int    `toml:"usage_target_percent"`
	ReservePercent     int    `toml:"reserve_percent"`
	// AllowUnknownUsage lets scheduled work proceed when usage cannot be
	// discovered. It defaults to false: an undiscoverable quota is treated
	// conservatively rather than assumed unlimited (spec section 4).
	AllowUnknownUsage bool `toml:"allow_unknown_usage"`
}

// Configured reports whether this subscription represents a real usage-capped
// plan (as opposed to the zero value returned when no subscription is set).
// A configured subscription means usage should be discoverable, so an unknown
// reading is a discovery failure to be handled conservatively, not a pay-as-
// you-go setup with no cap.
func (s Subscription) Configured() bool {
	return strings.TrimSpace(s.Provider) != "" ||
		strings.TrimSpace(s.RenewalDate) != "" ||
		s.UsageTargetPercent > 0
}

// Limits is the usage target and reserve the usage gate applies to this
// subscription: the configured percents, or the defaults (target 80, reserve
// 10) for unset ones, so the zero Subscription gates the same way Load fills in
// a configured one.
func (s Subscription) Limits() (target, reserve int) {
	target, reserve = s.UsageTargetPercent, s.ReservePercent
	if target <= 0 {
		target = 80
	}
	if reserve <= 0 {
		reserve = 10
	}
	return target, reserve
}

type Models struct {
	Top      string `toml:"top"`
	Standard string `toml:"standard"`
	Small    string `toml:"small"`
	Scorer   string `toml:"scorer"`
	// MaxOutputTokens is the output-token ceiling a skill run on an OpenRouter
	// model (openrouter/<id>) asks for, clamped to the model's omp catalog
	// value. Without it omp sends no ceiling and OpenRouter reserves the
	// model's whole completion window against the key's remaining credit, so a
	// long run fails late with 402 (issue #333). Other providers keep omp's own
	// per-model default. 0 leaves it unset. [skills.<name>] can set its own.
	MaxOutputTokens int `toml:"max_output_tokens"`
	// Thinking is the thinking level per tier, passed to omp as --thinking.
	// Unset leaves omp's own default (high). [skills.<name>] thinking wins.
	Thinking ModelThinking `toml:"thinking"`
}

// ModelThinking is [models.thinking]: one omp thinking level per tier.
type ModelThinking struct {
	Top      string `toml:"top"`
	Standard string `toml:"standard"`
	Small    string `toml:"small"`
	// Scorer falls back to Small, as the scorer model does.
	Scorer string `toml:"scorer"`
}

// ThinkingLevels are the values omp's --thinking accepts (omp v18.8.3
// CLI_THINKING_LEVELS: off, the efforts, auto).
var ThinkingLevels = []string{"off", "minimal", "low", "medium", "high", "xhigh", "max", "auto"}

func validThinking(v string) bool {
	return v == "" || slices.Contains(ThinkingLevels, v)
}

// thinkingSuffix returns the ":level" a model selector ends with, if any.
func thinkingSuffix(selector string) string {
	if i := strings.LastIndex(selector, ":"); i > 0 && slices.Contains(ThinkingLevels, selector[i+1:]) {
		return selector[i+1:]
	}
	return ""
}

type Channels struct {
	// ShowUsage appends one usage line (tokens, cache hit, cost, subscription
	// used, instance name) to each run's channel message. Unset means on.
	ShowUsage *bool           `toml:"show_usage"`
	Telegram  TelegramChannel `toml:"telegram"`
	Slack     Channel         `toml:"slack"`
}

// UsageFooter reports whether run messages carry the usage line.
func (c Channels) UsageFooter() bool {
	return c.ShowUsage == nil || *c.ShowUsage
}

type Channel struct {
	Enabled bool `toml:"enabled"`
}

type TelegramChannel struct {
	Enabled bool `toml:"enabled"`
	// LinkPreviews lets Telegram attach a preview card for the first link in a
	// message. Off by default, so a message full of links stays compact.
	LinkPreviews bool `toml:"link_previews"`
	// RichMessages sends messages as Telegram rich messages (sendRichMessage:
	// headings, lists, tables, collapsible code) so a long card is one message
	// with no (i/N) split. A message over Telegram's rich limits, or one Telegram
	// refuses, is sent as HTML. Unset means on; rich_messages = false sends HTML
	// only.
	RichMessages *bool `toml:"rich_messages"`
	// EphemeralRefusals answers a refused approval tap in a group chat with an
	// ephemeral reply only the tapper sees. It needs [scheduler] owner = "local"
	// (replies must be fast) and is ignored on any other owner. Off by default.
	EphemeralRefusals bool `toml:"ephemeral_refusals"`
	// OutcomeButtons replaces a decided approval card's buttons with one
	// disabled button naming the outcome ("Approved by owner"). Unset means on;
	// outcome_buttons = false keeps the old behavior (buttons removed).
	OutcomeButtons *bool `toml:"outcome_buttons"`
}

// OutcomeButtonsOn reports whether decided approval cards get an outcome button.
func (t TelegramChannel) OutcomeButtonsOn() bool {
	return t.OutcomeButtons == nil || *t.OutcomeButtons
}

// RichMessagesOn reports whether Telegram messages are sent as rich messages.
func (t TelegramChannel) RichMessagesOn() bool {
	return t.RichMessages == nil || *t.RichMessages
}

type Maintenance struct {
	Enabled  bool `toml:"enabled"`
	AllowPRs bool `toml:"allow_prs"`
	// Gate is the command a human PR runs (for example "go test ./..."). Self-
	// evolution runs it as a subprocess against a proposed change instead of
	// reimplementing the check, so the verification cannot drift from the real
	// gate. Empty means only the structural checks run.
	Gate string `toml:"gate"`
	// GateFiles are the files whose content defines the gate (for example the CI
	// workflow). A proposal that edits one of them changes the gate hash and so
	// cannot ride an approval granted against the old gate.
	GateFiles []string `toml:"gate_files"`
}

// Heartbeat configures the self-directed loop (§17). It is off by default and
// meant for one non-critical instance running the local daemon, never the
// scheduled Actions path.
type Heartbeat struct {
	Enabled bool `toml:"enabled"`
	// DefaultWakeMinutes is the gap to the next tick when a decision names none.
	// The WakeFloor still applies, so a small value cannot make the loop spin.
	DefaultWakeMinutes int `toml:"default_wake_minutes"`
	// DailyCostCapUSD bounds what the loop plus the runs it delegates may spend
	// per day. Zero means only the scheduler-wide cap applies. When today's
	// monolith spend reaches it, the tick is skipped until the day rolls over.
	DailyCostCapUSD float64 `toml:"daily_cost_cap_usd"`
}

type Grant struct {
	Capabilities    []string `toml:"capabilities"`
	Targets         []string `toml:"targets"`
	Runtime         string   `toml:"runtime"`
	Provider        string   `toml:"provider"`
	Expires         string   `toml:"expires"`
	MaxDailyActions int      `toml:"max_daily_actions"`
	Revoked         bool     `toml:"revoked"`
	// Recipients, on an outbound_send grant, limits the addresses an
	// approved email draft may go to: an exact address or "@domain". Empty
	// means any address the draft names.
	Recipients []string `toml:"recipients"`
}

type SkillConfig struct {
	Enabled        bool     `toml:"enabled"`
	Schedule       string   `toml:"schedule"`
	Runtime        string   `toml:"runtime"`
	Model          string   `toml:"model"`
	Role           string   `toml:"role"`
	Risk           string   `toml:"risk"`
	WriteScope     string   `toml:"write_scope"`
	OnMissedRun    string   `toml:"on_missed_run"`
	Requires       []string `toml:"requires"`
	MinScore       int      `toml:"min_score"`
	AllowDowngrade *bool    `toml:"allow_downgrade"`
	On             []string `toml:"on"`
	// EventAuthors is who may start an event run of this skill: "trusted"
	// (the default) runs it only for an issue, comment or pull request by the
	// repository's owner, a member or a collaborator; "any" for anyone, which
	// on a public repository means any GitHub user.
	EventAuthors string           `toml:"event_authors"`
	When         string           `toml:"when"`
	Permissions  SkillPermissions `toml:"permissions"`
	Delegate     SkillDelegate    `toml:"delegate"`
	Review       SkillReview      `toml:"review"`
	Approval     string           `toml:"approval"`
	// MergeMethod is how an approved self-evolution/maintenance PR from this skill
	// is merged: "squash" (default), "merge", or "rebase". It rides on the pending
	// approval so `aeon approve` (or a channel button) applies the skill's
	// chosen method.
	MergeMethod string `toml:"merge_method"`
	// TimeoutMinutes overrides the skill manifest's timeout_minutes for this
	// instance without editing the packaged skill.toml. 0 (unset) defers to
	// the manifest; the runner clamps the final value to 120 minutes.
	TimeoutMinutes int `toml:"timeout_minutes"`
	// Var is a standing operator var for this skill: the topic/query a
	// var-taking skill (digest, learning-loop, proof, verify) uses when no
	// explicit --var is supplied. A scheduled or dashboard run has no other
	// way to carry one, so without this it always falls back to STRATEGY.md
	// (issue #166). An explicit --var (including --var "" to clear) overrides
	// it; the resolution lives centrally in runner.Run.
	Var string `toml:"var"`
	// MaxToolCalls, MaxTurns and MaxRunCostUSD override the [scheduler] limits
	// for this skill. Zero inherits them.
	MaxToolCalls  int     `toml:"max_tool_calls"`
	MaxTurns      int     `toml:"max_turns"`
	MaxRunCostUSD float64 `toml:"max_run_cost_usd"`
	// MaxOutputTokens overrides [models].max_output_tokens for this skill's
	// OpenRouter runs. Zero inherits it.
	MaxOutputTokens int `toml:"max_output_tokens"`
	// Thinking overrides [models.thinking] for this skill's runs.
	Thinking string `toml:"thinking"`
	// TelemetryContent overrides [telemetry.langfuse] content for this skill's
	// traces (full, output or metadata).
	TelemetryContent string `toml:"telemetry_content"`
	// Sandbox overrides [sandbox] mode for this skill's runs (off or macos).
	Sandbox string `toml:"sandbox"`
}

// SkillReview selects how the verifier and scorer see a run (§10). In blind mode
// (the default, and required for risk >= medium or worker output) the review
// envelope withholds the producer's tool trace so implementation bias cannot
// propagate into its own review. In informed mode the trace is included, for the
// low-risk cases where it genuinely aids the check.
type SkillReview struct {
	Mode string `toml:"mode"`
}

// SkillPermissions grants a skill delegated read/write access to paths outside
// its own write scope (§5). Write paths extend the scope allow-list; read paths
// are surfaced in the context envelope so the skill knows what it may consult.
type SkillPermissions struct {
	Read  []string `toml:"read"`
	Write []string `toml:"write"`
}

// SkillDelegate declares which child skills a parent may dispatch and which
// actions it may take on them (§5). A delegated child run inherits strategy and
// safety context and records the parent-run edge in the ledger.
type SkillDelegate struct {
	Skills  []string `toml:"skills"`
	Actions []string `toml:"actions"`
}

var writeScopes = map[string]bool{
	"": true, "none": true, "own-memory": true, "shared-memory": true,
	"workspace": true, "skills": true, "config": true,
	"global-instructions": true, "external": true, "computer-use": true,
}

var roles = map[string]bool{"": true, "thinker": true, "worker": true, "verifier": true}
var reviewModes = map[string]bool{"": true, "blind": true, "informed": true}
var approvalModes = map[string]bool{"": true, "per_action": true, "per_run": true, "none": true}
var mergeMethods = map[string]bool{"": true, "squash": true, "merge": true, "rebase": true}
var risks = map[string]bool{"": true, "low": true, "medium": true, "high": true, "critical": true}
var runtimes = map[string]bool{"": true, "any": true, "local": true, "actions": true}
var missed = map[string]bool{"": true, "catch_up": true, "skip_stale": true, "run_latest_only": true}
var toolScopes = map[string]bool{"": true, "any": true, "local": true, "actions": true, "portable": true, "remote": true}

// EventAuthorModes are the values [skills.<name>] event_authors accepts.
var EventAuthorModes = map[string]bool{"": true, "trusted": true, "any": true}

// skillEnums maps each closed-set per-skill key to its allowed values, shared by
// aeon.toml [skills.<name>] validation and skill.toml manifest validation.
var skillEnums = map[string]map[string]bool{
	"write_scope":   writeScopes,
	"role":          roles,
	"review_mode":   reviewModes,
	"approval":      approvalModes,
	"merge_method":  mergeMethods,
	"risk":          risks,
	"runtime":       runtimes,
	"on_missed_run": missed,
}

// SkillFieldValid reports whether value is allowed for the per-skill enum key
// (write_scope, role, review_mode, approval, merge_method, risk, runtime,
// on_missed_run). Values are exact and case-sensitive: the gates compare them by
// string, so "Critical" would otherwise slip past the critical-risk gate. Empty
// is allowed (the field falls back to its default). An unknown key is false.
func SkillFieldValid(key, value string) bool {
	set, ok := skillEnums[key]
	return ok && set[value]
}

// cascadeReasons is the closed set of failure reasons a provider cascade may fire
// on (spec section 7). A typo like "rate-limited" must be rejected at load, not
// silently drop cascade for that reason. A family name (quota_exceeded, auth,
// unavailable) covers every finer class in it (see omp.Family), so a config
// written before the classes were split keeps the same cascade; a finer name
// (auth_missing, credits_exhausted, ...) narrows it to that class. refusal (a
// model declining the work under its usage policy) is in no default family:
// the operator opts in to sending refused work to the next provider.
var cascadeReasons = map[string]bool{
	"unavailable": true, "rate_limited": true, "quota_exceeded": true, "timeout": true, "auth": true,
	"subscription_exhausted": true, "credits_exhausted": true, "model_not_found": true,
	"auth_invalid": true, "auth_missing": true, "refusal": true,
}

func Find(start string) (string, error) {
	dir, err := filepath.Abs(start)
	if err != nil {
		return "", err
	}
	for {
		p := filepath.Join(dir, "aeon.toml")
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			return p, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", fmt.Errorf("aeon.toml not found from %s (run aeon init)", start)
		}
		dir = parent
	}
}

func Load(path string) (*File, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var f File
	if err := toml.Unmarshal(raw, &f); err != nil {
		return nil, decodeError(path, err)
	}
	f.Path = path
	f.WorkspaceDir = filepath.Dir(path)
	if err := f.Validate(); err != nil {
		return nil, err
	}
	return &f, nil
}

func (f *File) Validate() error {
	if f.Version != Version {
		return VersionError(f.Version)
	}
	if f.Skills == nil {
		f.Skills = map[string]SkillConfig{}
	}
	if f.OMP.Binary == "" {
		f.OMP.Binary = "omp"
	}
	if f.OMP.Profile == "" {
		f.OMP.Profile = "aeon"
	}
	if f.OMP.Provider == "" {
		f.OMP.Provider = "auto"
	}
	if f.Scheduler.Timezone == "" {
		f.Scheduler.Timezone = "UTC"
	}
	// run-due resolves this zone before it schedules anything, so a bad one
	// fails every tick (and the heartbeat, selfcheck and sync after it). Name
	// the key here, ahead of the subscription check that inherits the value
	// and would blame subscriptions.<name>.timezone instead.
	if _, err := time.LoadLocation(f.Scheduler.Timezone); err != nil {
		return fmt.Errorf("scheduler.timezone %q: %w", f.Scheduler.Timezone, err)
	}
	switch strings.TrimSpace(f.ComputerUse.ConfirmChannel) {
	case "", "telegram":
	default:
		return fmt.Errorf("computer_use.confirm_channel: %q is not supported (use \"telegram\" or leave it empty)", f.ComputerUse.ConfirmChannel)
	}
	if f.ComputerUse.ConfirmTimeoutMinutes < 0 {
		return fmt.Errorf("computer_use.confirm_timeout_minutes must not be negative")
	}
	if f.Scheduler.CatchUpHours <= 0 {
		f.Scheduler.CatchUpHours = 12
	}
	if f.Scheduler.TickSeconds <= 0 {
		f.Scheduler.TickSeconds = 300
	}
	if f.Scheduler.CircuitFails <= 0 {
		f.Scheduler.CircuitFails = 3
	}
	if f.Scheduler.CircuitPauseHours <= 0 {
		f.Scheduler.CircuitPauseHours = 6
	}
	if f.Scheduler.StuckAfterMinutes <= 0 {
		f.Scheduler.StuckAfterMinutes = 45
	}
	switch strings.TrimSpace(f.Scheduler.CostCapBasis) {
	case "", "billed":
		f.Scheduler.CostCapBasis = "billed"
	case "list":
		f.Scheduler.CostCapBasis = "list"
	default:
		return fmt.Errorf("[scheduler] cost_cap_basis = %q is not supported (use \"billed\" or \"list\")", f.Scheduler.CostCapBasis)
	}
	switch strings.TrimSpace(f.Scheduler.Owner) {
	case "", "actions", "local":
		f.Scheduler.Owner = strings.TrimSpace(f.Scheduler.Owner)
	default:
		return fmt.Errorf("[scheduler] owner = %q is not supported (use \"actions\", \"local\" or leave it unset)", f.Scheduler.Owner)
	}
	if f.Scheduler.MaxToolCalls < 0 || f.Scheduler.MaxTurns < 0 || f.Scheduler.MaxRunCostUSD < 0 {
		return fmt.Errorf("[scheduler] max_tool_calls, max_turns and max_run_cost_usd must not be negative")
	}
	if f.Scheduler.DailyCostCapUSD < 0 {
		return fmt.Errorf("[scheduler] daily_cost_cap_usd must not be negative (0 turns the cap off)")
	}
	if f.Heartbeat.DailyCostCapUSD < 0 {
		return fmt.Errorf("[heartbeat] daily_cost_cap_usd must not be negative (0 means only the [scheduler] cap applies)")
	}
	if f.Models.MaxOutputTokens < 0 {
		return fmt.Errorf("[models] max_output_tokens must not be negative")
	}
	levels := strings.Join(ThinkingLevels, ", ")
	for _, t := range []struct{ tier, level, model string }{
		{"top", f.Models.Thinking.Top, f.Models.Top},
		{"standard", f.Models.Thinking.Standard, f.Models.Standard},
		{"small", f.Models.Thinking.Small, f.Models.Small},
		{"scorer", f.Models.Thinking.Scorer, f.Models.Scorer},
	} {
		if !validThinking(t.level) {
			return fmt.Errorf("[models.thinking] %s = %q is not an omp thinking level (%s)", t.tier, t.level, levels)
		}
		// --thinking wins over a selector's :level in omp, so both on one tier
		// would silently drop the suffix.
		if t.level != "" && thinkingSuffix(t.model) != "" {
			return fmt.Errorf("[models] %s = %q already sets a thinking level; drop the suffix or [models.thinking] %s", t.tier, t.model, t.tier)
		}
	}
	for name, sc := range f.Skills {
		if !validThinking(sc.Thinking) {
			return fmt.Errorf("[skills.%s] thinking = %q is not an omp thinking level (%s)", name, sc.Thinking, levels)
		}
		if sc.Thinking != "" && thinkingSuffix(sc.Model) != "" {
			return fmt.Errorf("[skills.%s] model = %q already sets a thinking level; drop the suffix or thinking", name, sc.Model)
		}
		if sc.MaxToolCalls < 0 || sc.MaxTurns < 0 || sc.MaxRunCostUSD < 0 {
			return fmt.Errorf("[skills.%s] max_tool_calls, max_turns and max_run_cost_usd must not be negative", name)
		}
		if sc.MaxOutputTokens < 0 {
			return fmt.Errorf("[skills.%s] max_output_tokens must not be negative", name)
		}
		if !TelemetryContents[strings.TrimSpace(sc.TelemetryContent)] {
			return fmt.Errorf("[skills.%s] telemetry_content = %q is not one of full, output, metadata", name, sc.TelemetryContent)
		}
		if err := sandboxModeError(sc.Sandbox); err != "" {
			return fmt.Errorf("[skills.%s] sandbox = %q %s", name, sc.Sandbox, err)
		}
	}
	if err := sandboxModeError(f.Sandbox.Mode); err != "" {
		return fmt.Errorf("[sandbox] mode = %q %s", f.Sandbox.Mode, err)
	}
	if err := outboundModeError(f.Security.Outbound); err != "" {
		return fmt.Errorf("[security] outbound = %q %s", f.Security.Outbound, err)
	}
	if f.OutboundApprove() && f.Scheduler.Owner == "" {
		// Only the schedule owner sends an approved disclosure, so who that
		// is must be stated, never inferred: an inferred owner can elect a
		// laptop and Actions both (an SSH host alias origin, a missing
		// workflow file) and both would send.
		return fmt.Errorf("[security] outbound = \"approve\" needs [scheduler] owner set to \"actions\" or \"local\": only that executor sends")
	}
	if !UpdateChannels[strings.TrimSpace(f.Update.Channel)] {
		return fmt.Errorf("[update] channel = %q is not one of stable, edge", f.Update.Channel)
	}
	if !TelemetryContents[strings.TrimSpace(f.Telemetry.Langfuse.Content)] {
		return fmt.Errorf("[telemetry.langfuse] content = %q is not one of full, output, metadata", f.Telemetry.Langfuse.Content)
	}
	if n := f.Cascade.UsageThresholdPercent; n < 0 || n > 100 {
		return fmt.Errorf("cascade.usage_threshold_percent must be 0 (off) or between 1 and 100")
	}
	if len(f.Cascade.On) == 0 {
		f.Cascade.On = []string{"unavailable", "rate_limited", "quota_exceeded", "timeout", "auth"}
	}
	for _, r := range f.Cascade.On {
		if !cascadeReasons[r] {
			return fmt.Errorf("cascade.on %q is not a recognized reason (allowed: unavailable, rate_limited, quota_exceeded, timeout, auth, or a finer subscription_exhausted, credits_exhausted, model_not_found, auth_invalid, auth_missing, or refusal)", r)
		}
	}
	if f.Subscriptions == nil {
		f.Subscriptions = map[string]Subscription{}
	}
	if f.Grants == nil {
		f.Grants = map[string]Grant{}
	}
	for name, sub := range f.Subscriptions {
		if sub.UsageTargetPercent <= 0 {
			sub.UsageTargetPercent = 80
		}
		if sub.ReservePercent <= 0 {
			sub.ReservePercent = 10
		}
		// A subscription with no timezone of its own follows the scheduler; a stated
		// one must be a real IANA zone so renewal-window math is correct (§4).
		if strings.TrimSpace(sub.Timezone) == "" {
			sub.Timezone = f.Scheduler.Timezone
		}
		if _, err := time.LoadLocation(sub.Timezone); err != nil {
			return fmt.Errorf("subscriptions.%s.timezone %q: %w", name, sub.Timezone, err)
		}
		f.Subscriptions[name] = sub
	}
	for name, s := range f.Skills {
		if strings.TrimSpace(name) == "" {
			return fmt.Errorf("empty skill name")
		}
		if !writeScopes[s.WriteScope] {
			return enumError("skills."+name+".write_scope", s.WriteScope, writeScopes)
		}
		if !roles[s.Role] {
			return enumError("skills."+name+".role", s.Role, roles)
		}
		if s.TimeoutMinutes < 0 {
			return fmt.Errorf("skills.%s.timeout_minutes must be >= 0", name)
		}
		if !risks[s.Risk] {
			return enumError("skills."+name+".risk", s.Risk, risks)
		}
		if !runtimes[s.Runtime] {
			return enumError("skills."+name+".runtime", s.Runtime, runtimes)
		}
		if !missed[s.OnMissedRun] {
			return enumError("skills."+name+".on_missed_run", s.OnMissedRun, missed)
		}
		if !EventAuthorModes[s.EventAuthors] {
			return enumError("skills."+name+".event_authors", s.EventAuthors, EventAuthorModes)
		}
		if !reviewModes[s.Review.Mode] {
			return enumError("skills."+name+".review.mode", s.Review.Mode, reviewModes)
		}
		if !approvalModes[s.Approval] {
			return enumError("skills."+name+".approval", s.Approval, approvalModes)
		}
		if !mergeMethods[s.MergeMethod] {
			return enumError("skills."+name+".merge_method", s.MergeMethod, mergeMethods)
		}
		if s.Role == "verifier" && MutationScope(s.WriteScope) {
			return fmt.Errorf("skills.%s: verifier cannot have write_scope %s", name, s.WriteScope)
		}
		for _, req := range s.Requires {
			if req == name {
				return fmt.Errorf("skills.%s cannot require itself", name)
			}
		}
		for _, p := range append(append([]string{}, s.Permissions.Read...), s.Permissions.Write...) {
			if !safeRelPath(p) {
				return fmt.Errorf("skills.%s.permissions path %q must be workspace-relative and may not escape it", name, p)
			}
		}
		for _, c := range s.Delegate.Skills {
			if c == name {
				return fmt.Errorf("skills.%s cannot delegate to itself", name)
			}
		}
	}
	for i, s := range f.Tools.Servers {
		if strings.TrimSpace(s.Name) == "" {
			return fmt.Errorf("tools.servers[%d]: missing name", i)
		}
		if strings.TrimSpace(s.Command) == "" {
			return fmt.Errorf("tools.servers.%s: missing command", s.Name)
		}
		if !toolScopes[s.Scope] {
			return enumError("tools.servers."+s.Name+".scope", s.Scope, toolScopes)
		}
		if !capability.Valid(s.Capability) {
			return fmt.Errorf("tools.servers.%s.capability %q is not a known capability", s.Name, s.Capability)
		}
	}
	for name, g := range f.Grants {
		for _, c := range g.Capabilities {
			if !capability.Valid(c) {
				return fmt.Errorf("grants.%s.capabilities: %q is not a known capability", name, c)
			}
		}
		if grantHasCap(g, "repository_read") || grantHasCap(g, "repository_write") || grantHasCap(g, OutboundSendCap) {
			for _, target := range g.Targets {
				clean := strings.TrimSuffix(strings.TrimSpace(target), ".git")
				parts := strings.Split(clean, "/")
				if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
					return fmt.Errorf("grants.%s.targets: %q must be an exact owner/repo", name, target)
				}
			}
		}
		for _, r := range g.Recipients {
			if !RecipientPatternOK(r) {
				return fmt.Errorf("grants.%s.recipients: %q is not an email address or @domain", name, r)
			}
		}
		if len(g.Recipients) > 0 && !grantHasCap(g, OutboundSendCap) {
			return fmt.Errorf("grants.%s.recipients applies only to a grant carrying %s", name, OutboundSendCap)
		}
		if grantHasCap(g, omp.ModelCredentialCap) {
			for _, target := range g.Targets {
				if !slices.Contains(omp.ProviderIDs(), strings.ToLower(strings.TrimSpace(target))) {
					return fmt.Errorf("grants.%s.targets: %q is not a provider id (model_credentials targets name providers, e.g. \"anthropic\" or \"openrouter\")", name, target)
				}
			}
		}
	}
	if p := f.Secrets.PassPrefix; p != "" && !PassPathOK(p) {
		return fmt.Errorf("secrets.pass_prefix: %q is not a pass folder (letters, digits, . _ - @ + and /, relative, no ..)", p)
	}
	for name, p := range f.Secrets.Pass {
		if !secretNameOK(name) {
			return fmt.Errorf("secrets.pass: %q is not a secret name (A-Z, 0-9 and _)", name)
		}
		if !PassPathOK(p) {
			return fmt.Errorf("secrets.pass.%s: %q is not a pass entry path (letters, digits, . _ - @ + and /, relative, no ..)", name, p)
		}
	}
	return nil
}

// PassPathOK reports whether p names a `pass` entry safely: relative, made of
// letters, digits, . _ - @ + and /, with no empty, "." or ".." segment and no
// leading '-' (which pass would read as a flag).
func PassPathOK(p string) bool {
	if p == "" || len(p) > 200 || strings.HasPrefix(p, "-") {
		return false
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return false
		}
	}
	for _, c := range p {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case strings.ContainsRune("._-@+/", c):
		default:
			return false
		}
	}
	return true
}

func secretNameOK(name string) bool {
	if len(name) < 2 || len(name) > 64 {
		return false
	}
	for i, c := range name {
		switch {
		case c >= 'A' && c <= 'Z', c == '_':
		case i > 0 && c >= '0' && c <= '9':
		default:
			return false
		}
	}
	return true
}

func (f *File) ServersFor(tools []string, executor string) []ToolServer {
	if len(tools) == 0 || len(f.Tools.Servers) == 0 {
		return nil
	}
	var out []ToolServer
	for _, s := range f.Tools.Servers {
		// portable and remote tools are reachable from either executor: portable
		// tools ship with the skill, remote tools are network endpoints. Only
		// executor-pinned scopes (local, actions) are filtered by the runtime.
		if s.Scope != "" && s.Scope != "any" && s.Scope != "portable" && s.Scope != "remote" && s.Scope != executor {
			continue
		}
		if serverWanted(s.Name, tools) {
			out = append(out, s)
		}
	}
	return out
}

func serverWanted(name string, tools []string) bool {
	prefix := capability.MountPrefix(name)
	for _, t := range tools {
		if t == name || strings.HasPrefix(t, name+".") || strings.HasPrefix(t, prefix) {
			return true
		}
	}
	return false
}

func safeRelPath(p string) bool {
	p = strings.TrimSpace(p)
	if p == "" {
		return false
	}
	if filepath.IsAbs(p) {
		return false
	}
	p = filepath.ToSlash(filepath.Clean(p))
	if p == ".." || strings.HasPrefix(p, "../") {
		return false
	}
	return true
}

// MutationScope reports whether a skill with this write scope can change the
// workspace beyond its own memory - its writes may become self-evolution
// proposals - so a scheduled run needs [maintenance] enabled and a verifier
// may not hold it. computer-use writes the whole workspace like workspace and
// external (scope.Broad), so it belongs here too.
func MutationScope(scope string) bool {
	switch scope {
	case "skills", "config", "global-instructions", "workspace", "external", "computer-use":
		return true
	default:
		return false
	}
}

type GrantWant struct {
	Cap      string
	Runtime  string
	Provider string
	Target   string
}

func (f *File) HasGrant(cap string, now time.Time) bool {
	return f.FindGrant(GrantWant{Cap: cap}, now) != ""
}

func (f *File) FindGrant(want GrantWant, now time.Time) string {
	if want.Cap == "" || f.Grants == nil {
		return ""
	}
	for name, g := range f.Grants {
		if !grantMatches(g, want, now) {
			continue
		}
		if g.MaxDailyActions > 0 && DailyUsed(f.WorkspaceDir, name, now) >= g.MaxDailyActions {
			continue
		}
		return name
	}
	return ""
}

// GrantsFor lists, sorted by name, every grant that authorizes want at now,
// without FindGrant's max_daily_actions check: for a caller that counts its
// own actions (the outbound dispatcher counts signed send claims).
func (f *File) GrantsFor(want GrantWant, now time.Time) []string {
	var out []string
	for name, g := range f.Grants {
		if want.Cap != "" && grantMatches(g, want, now) {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out
}

// grantMatches reports whether g authorizes want at now, leaving out its
// daily cap.
func grantMatches(g Grant, want GrantWant, now time.Time) bool {
	if g.Revoked || grantExpired(g.Expires, now) {
		return false
	}
	if !grantHasCap(g, want.Cap) {
		return false
	}
	if g.Runtime != "" && g.Runtime != "any" && want.Runtime != "" && g.Runtime != want.Runtime {
		return false
	}
	if g.Provider != "" && g.Provider != "auto" && want.Provider != "" && g.Provider != want.Provider {
		return false
	}
	// A targets list narrows every capability that resolves to a concrete
	// target and every write capability. Only the read-only, target-agnostic
	// caps (public_web_read, external_api, sends_notifications) skip it, so a
	// targeted grant still authorizes them. A write cap with no resolvable
	// target (deploy, publish, sign, payment, ...) fails closed here: a
	// targeted grant does not authorize it anywhere (issues #191/#192).
	if len(g.Targets) > 0 && (CapIsTargeted(want.Cap) || capability.IsWrite(want.Cap)) {
		if want.Target == "" || !grantTargetOK(g.Targets, want.Target) {
			return false
		}
	}
	return true
}

// CapIsTargeted reports whether a capability resolves to a concrete target that
// a grant's `targets` list can be matched against: a repo slug for
// repository_read/write, an allow_domains entry for computer_use, a provider id
// for model_credentials (the runner passes the provider of each credential;
// a skill never declares that capability, so CapTargets has no case for it).
// CapTargets resolves the concrete values, so the two sets must stay in
// sync. A capability outside this set has no target to compare. FindGrant still
// applies the targets check to every write capability (capability.IsWrite), so a
// targeted grant never authorizes a write cap without a resolvable target; only
// the read-only, target-agnostic caps (public_web_read, external_api,
// sends_notifications) stay authorized by a grant that declares targets.
func CapIsTargeted(cap string) bool {
	switch cap {
	case "repository_read", "repository_write", "computer_use", omp.ModelCredentialCap, OutboundSendCap:
		return true
	}
	return false
}

var (
	recipientAddrRe   = regexp.MustCompile(`^[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}$`)
	recipientDomainRe = regexp.MustCompile(`^@[A-Za-z0-9.-]+\.[A-Za-z]{2,}$`)
)

// RecipientPatternOK reports whether r is a recipients entry: one plain
// address or "@domain", nothing a mail header could read as more.
func RecipientPatternOK(r string) bool {
	return recipientAddrRe.MatchString(r) || recipientDomainRe.MatchString(r)
}

// RecipientAllowed reports whether addr matches the grant's recipients, case
// insensitively: an exact address, or "@domain" for that domain only (not
// its subdomains). An empty list allows any address.
func (g Grant) RecipientAllowed(addr string) bool {
	if len(g.Recipients) == 0 {
		return true
	}
	addr = strings.ToLower(strings.TrimSpace(addr))
	for _, r := range g.Recipients {
		r = strings.ToLower(strings.TrimSpace(r))
		if r == addr || (strings.HasPrefix(r, "@") && strings.HasSuffix(addr, r)) {
			return true
		}
	}
	return false
}

// OutboundSendCap is the grant-only capability the outbound dispatcher needs
// to send an approved draft: its targets name the repos (owner/repo) a draft
// may be disclosed to, and its max_daily_actions caps sends per day. No skill
// run is ever authorized by it.
const OutboundSendCap = "outbound_send"

func grantHasCap(g Grant, cap string) bool {
	for _, c := range g.Capabilities {
		if c == cap {
			return true
		}
	}
	return false
}

func grantTargetOK(targets []string, want string) bool {
	want = strings.ToLower(strings.TrimSpace(want))
	want = strings.TrimSuffix(want, ".git")
	for _, t := range targets {
		t = strings.ToLower(strings.TrimSpace(t))
		t = strings.TrimSuffix(t, ".git")
		if t == "" {
			continue
		}
		if t == want {
			return true
		}
	}
	return false
}

// UnscopedCaps returns the capabilities that lack a narrowly-scoped grant. A
// capability is narrowly scoped only when an active grant carries it AND names
// explicit targets (a grant with no targets means "anywhere", which is not
// narrow). High-risk skills may run automatically only when every capability
// they declare is narrowly scoped (spec section 5).
func (f *File) UnscopedCaps(want []string, now time.Time) []string {
	var out []string
	seen := map[string]bool{}
	for _, cap := range want {
		if cap == "" || seen[cap] {
			continue
		}
		seen[cap] = true
		if !f.hasScopedGrant(cap, now) {
			out = append(out, cap)
		}
	}
	return out
}

func (f *File) hasScopedGrant(cap string, now time.Time) bool {
	for _, g := range f.Grants {
		if g.Revoked || grantExpired(g.Expires, now) {
			continue
		}
		if grantHasCap(g, cap) && len(g.Targets) > 0 {
			return true
		}
	}
	return false
}

// GrantStatus splits caps into those with an active authorizing grant and those
// without, resolved against the SAME (runtime, provider, targets) inputs the
// runtime gate uses: both call CapGranted. Repository capabilities are matched
// against origin and computer_use against every configured allow_domains entry.
// Both the envelope report and the scheduling gate go through this so a
// target-scoped grant can never authorize a run yet be reported (or gated) as
// missing (issue #217). A targeted capability with no resolved target fails
// closed because FindGrant receives an empty target and will not match a
// targeted grant.
func (f *File) GrantStatus(caps []string, runtime, provider, origin string, now time.Time) (granted, missing []string) {
	seen := map[string]bool{}
	for _, cap := range caps {
		if cap == "" || seen[cap] {
			continue
		}
		seen[cap] = true
		if f.CapGranted(cap, runtime, provider, origin, now) {
			granted = append(granted, cap)
		} else {
			missing = append(missing, cap)
		}
	}
	return granted, missing
}

// CapGranted reports whether an active grant authorizes cap for the runtime and
// provider. When the capability resolves to explicit targets (repository_* ->
// origin, computer_use -> each allowed domain) every target must be covered, so
// a narrowly-scoped grant is honored (issue #191). A capability with no
// resolvable target keeps the grant-only check: an unscoped grant matches and
// FindGrant fails a targeted grant closed. The runtime tool gate and GrantStatus
// both call this, so the run and its status report can never disagree.
func (f *File) CapGranted(cap, runtime, provider, origin string, now time.Time) bool {
	targets := f.CapTargets(cap, origin)
	if len(targets) == 0 {
		return f.FindGrant(GrantWant{Cap: cap, Runtime: runtime, Provider: provider}, now) != ""
	}
	for _, tgt := range targets {
		if f.FindGrant(GrantWant{Cap: cap, Runtime: runtime, Provider: provider, Target: tgt}, now) == "" {
			return false
		}
	}
	return true
}

// CapTargets returns the targets a capability is scoped to for this run: the
// origin repo for repository_read/write, and the configured domain allowlist for
// computer_use (every domain the run may reach, already enforced per navigation
// by the interceptor), so a grant must cover the full reachable surface. Any
// other capability, or a repo capability with no origin, returns nil. The cases
// must stay in sync with CapIsTargeted. Grant targets should mirror the
// allow_domains entries verbatim; grantTargetOK matches a domain exactly (a
// parent-domain grant does not cover a subdomain allowlist entry).
func (f *File) CapTargets(cap, origin string) []string {
	switch cap {
	case "repository_read", "repository_write":
		if origin != "" {
			return []string{origin}
		}
	case "computer_use":
		return f.ComputerUse.AllowDomains
	}
	return nil
}

func grantExpired(expires string, now time.Time) bool {
	expires = strings.TrimSpace(expires)
	if expires == "" {
		return false
	}
	t, err := time.Parse(time.RFC3339, expires)
	if err != nil {
		t, err = time.Parse("2006-01-02", expires)
		if err != nil {
			return true
		}
	}
	return !now.Before(t)
}

func (f *File) ResolveModel(tier string) string {
	switch strings.TrimSpace(tier) {
	case "", "standard":
		if f.Models.Standard != "" {
			return f.Models.Standard
		}
		return "standard"
	case "small":
		if f.Models.Small != "" {
			return f.Models.Small
		}
		return "small"
	case "top":
		if f.Models.Top != "" {
			return f.Models.Top
		}
		return "top"
	case "scorer":
		if f.Models.Scorer != "" {
			return f.Models.Scorer
		}
		if f.Models.Small != "" {
			return f.Models.Small
		}
		return "small"
	default:
		return tier
	}
}

// ThinkingFor returns the omp thinking level for a run of skill on tier (a
// tier word or a model selector): [skills.<skill>] thinking, else the
// [models.thinking] entry for tier (scorer falls back to small). Empty leaves
// omp's own default, as does a selector tier, which carries its own ":level"
// when it wants one.
func (f *File) ThinkingFor(skill, tier string) string {
	if v := f.Skill(skill).Thinking; skill != "" && v != "" {
		return v
	}
	t := f.Models.Thinking
	switch strings.TrimSpace(tier) {
	case "", "standard":
		return t.Standard
	case "small":
		return t.Small
	case "top":
		return t.Top
	case "scorer":
		if t.Scorer != "" {
			return t.Scorer
		}
		return t.Small
	}
	return ""
}

// HeartbeatOff says why the self-directed loop cannot tick, or "" when it can.
// The loop runs the monolith skill, so it needs that skill enabled as well as
// [heartbeat] enabled.
func (f *File) HeartbeatOff() string {
	if !f.Heartbeat.Enabled {
		return "heartbeat loop disabled (set [heartbeat] enabled = true)"
	}
	if !f.Skill("monolith").Enabled {
		return "heartbeat loop off: the monolith skill it runs is disabled (set [skills.monolith] enabled = true)"
	}
	return ""
}

func (f *File) Skill(name string) SkillConfig {
	if f.Skills == nil {
		return SkillConfig{}
	}
	return f.Skills[name]
}

// Allows reports whether a failure of class reason cascades: [cascade] on names
// it or its family (omp.Family).
func (c Cascade) Allows(reason string) bool {
	if reason == "" {
		return false
	}
	family := omp.Family(reason)
	for _, o := range c.On {
		if o == reason || o == family {
			return true
		}
	}
	return false
}

// ParseBytes parses and validates raw aeon.toml content without touching disk.
// It is used to verify a proposed config change before it is opened as a PR.
func ParseBytes(raw []byte, workspace string) (*File, error) {
	var f File
	if err := toml.Unmarshal(raw, &f); err != nil {
		return nil, err
	}
	f.WorkspaceDir = workspace
	if err := f.Validate(); err != nil {
		return nil, err
	}
	return &f, nil
}

// CheckStrict parses raw aeon.toml with unknown-field rejection on, then runs
// the same Validate() as Load. The normal load path is lenient - toml.Unmarshal
// silently ignores a key or table the config model does not define - so an edit
// that invents a plausible-looking table (e.g. [skills.x.vars] instead of the
// real `var` key under [skills.x]) parses fine and then does nothing. Callers
// that must confirm an edit means what it says (the settings chat before it
// commits) use this to reject such a no-op edit instead of trusting that the
// file merely parsed. Every field the config model defines is accepted; only an
// unmodeled key or table is an error.
// UnknownKeys lists the aeon.toml keys no config field reads. Load is lenient
// and drops them silently, so a typo (say, `schedul`) just loses the setting;
// doctor reports these so the operator sees it without making every run fail.
func UnknownKeys(raw []byte) ([]string, error) {
	var f File
	dec := toml.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	err := dec.Decode(&f)
	if err == nil {
		return nil, nil
	}
	var sm *toml.StrictMissingError
	if !errors.As(err, &sm) {
		return nil, err
	}
	var keys []string
	for _, de := range sm.Errors {
		keys = append(keys, strings.Join(de.Key(), "."))
	}
	return keys, nil
}

func CheckStrict(raw []byte, workspace string) error {
	// The default strict error is opaque ("fields ... are missing in the target
	// struct"); name the offending key(s) so the operator sees which invented
	// table/key was rejected.
	keys, err := UnknownKeys(raw)
	if err != nil {
		return err
	}
	if len(keys) > 0 {
		return fmt.Errorf("unknown config field(s): %s", strings.Join(keys, ", "))
	}
	var f File
	if err := toml.Unmarshal(raw, &f); err != nil {
		return err
	}
	f.WorkspaceDir = workspace
	return f.Validate()
}

// CanDelegate reports whether the parent skill may dispatch child with action.
// The parent must name child in its [skills.<parent>.delegate] skills list (or
// use "*") and name the action in its actions list. An empty reason means the
// delegation is allowed.
func (f *File) CanDelegate(parent, child, action string) (bool, string) {
	d := f.Skill(parent).Delegate
	if len(d.Skills) == 0 {
		return false, fmt.Sprintf("skill %s declares no delegate targets", parent)
	}
	if !listHas(d.Skills, child) && !listHas(d.Skills, "*") {
		return false, fmt.Sprintf("skill %s may not delegate to %s", parent, child)
	}
	if action == "" {
		action = "run"
	}
	if len(d.Actions) == 0 {
		return false, fmt.Sprintf("skill %s declares no delegate actions", parent)
	}
	if !listHas(d.Actions, action) && !listHas(d.Actions, "*") {
		return false, fmt.Sprintf("skill %s may not delegate action %q", parent, action)
	}
	return true, ""
}

// CanDelegateFrom is CanDelegate for a hand-off from a run whose origin is
// known. attended is true when the operator started the parent's chain by hand
// (`aeon run`, a resume). Otherwise the hand-off is unattended (the
// heartbeat loop, a schedule, an event, or a chain one of them started) and a
// disabled child refuses it, as the scheduler and events skip a disabled
// skill: a skill left off for review does not run until it is enabled. A
// hand-started chain may still hand off to it, as `aeon run` may run it.
func (f *File) CanDelegateFrom(parent, child, action string, attended bool) (bool, string) {
	if ok, reason := f.CanDelegate(parent, child, action); !ok {
		return false, reason
	}
	if !attended && !f.Skill(child).Enabled {
		return false, fmt.Sprintf("skill %s is disabled; set [skills.%s] enabled = true to let %s delegate to it", child, child, parent)
	}
	return true, ""
}

func listHas(list []string, want string) bool {
	for _, v := range list {
		if strings.TrimSpace(v) == want {
			return true
		}
	}
	return false
}

func (f *File) PrimarySubscription() Subscription {
	if f.Subscriptions == nil {
		return Subscription{}
	}
	if s, ok := f.Subscriptions["primary"]; ok {
		return s
	}
	for _, s := range f.Subscriptions {
		return s
	}
	return Subscription{}
}
