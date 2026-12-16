package cli

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/aeonfun/diel/internal/approvals"
	"github.com/aeonfun/diel/internal/auth"
	"github.com/aeonfun/diel/internal/channels"
	"github.com/aeonfun/diel/internal/computeruse"
	"github.com/aeonfun/diel/internal/config"
	"github.com/aeonfun/diel/internal/configtrust"
	"github.com/aeonfun/diel/internal/daemon"
	"github.com/aeonfun/diel/internal/doctor"
	"github.com/aeonfun/diel/internal/due"
	"github.com/aeonfun/diel/internal/gitpub"
	"github.com/aeonfun/diel/internal/health"
	"github.com/aeonfun/diel/internal/heartbeat"
	"github.com/aeonfun/diel/internal/ledger"
	"github.com/aeonfun/diel/internal/mcpproxy"
	"github.com/aeonfun/diel/internal/omp"
	"github.com/aeonfun/diel/internal/outbound"
	"github.com/aeonfun/diel/internal/pack"
	"github.com/aeonfun/diel/internal/profile"
	"github.com/aeonfun/diel/internal/registry"
	"github.com/aeonfun/diel/internal/remedy"
	"github.com/aeonfun/diel/internal/retrieval"
	"github.com/aeonfun/diel/internal/rise"
	"github.com/aeonfun/diel/internal/runner"
	"github.com/aeonfun/diel/internal/scaffold"
	"github.com/aeonfun/diel/internal/secrets"
	"github.com/aeonfun/diel/internal/selfcheck"
	"github.com/aeonfun/diel/internal/setup"
	"github.com/aeonfun/diel/internal/skill"
	"github.com/aeonfun/diel/internal/tickwatch"
	"github.com/aeonfun/diel/internal/tui"
	"github.com/aeonfun/diel/internal/update"
	"github.com/aeonfun/diel/internal/version"
)

// Version is the release number; version.Short() adds the git build stamp so a
// stale binary is obvious.
var Version = version.Semver

func Main(args []string) int {
	// Skill helpers skip the workspace preamble below (see tool.go).
	if len(args) > 0 && args[0] == "tool" {
		return cmdTool(args[1:])
	}
	// The computer-use proxy is an MCP stdio child, not an operator command. OMP
	// snapshots a server's tools about 250ms after spawn, so running local env and
	// GitHub credential discovery first can make an already-probed server vanish
	// from a headless run. The proxy loads its explicit --workspace policy below;
	// it needs none of the general CLI preamble.
	if len(args) > 1 && args[0] == "computer-use" && args[1] == "proxy" {
		return cmdComputerUseProxy(args[2:])
	}
	if wd, err := os.Getwd(); err == nil {
		_ = daemon.LoadEnv(wd)
	}
	// A Claude setup-token kept as CLAUDE_CODE_OAUTH_TOKEN (the Actions secret
	// name) signs in locally too: omp reads it as ANTHROPIC_OAUTH_TOKEN.
	auth.MapClaudeCodeToken()
	// Local runs derive a GitHub token from `gh auth token` when none is set,
	// so a plain `git clone` + run works without exporting GH_TOKEN/GH_GLOBAL.
	auth.EnsureLocalGitHubToken()
	if len(args) < 1 {
		usage()
		return 2
	}
	if code, ok := subcommandHelp(args); ok {
		return code
	}
	switch args[0] {
	case "skills", "watchdog", "sync", "pull", "grants", "doctor", "resources", "health", "tui", "version":
		if !noArgs(args[0], args[1:]) {
			return 2
		}
	case "status":
		if _, _, ok := strictArgs("status", args[1:], 1); !ok {
			return 2
		}
	}
	switch args[0] {
	case "init":
		return cmdInit(args[1:])
	case "run":
		return cmdRun(args[1:])
	case "run-due":
		return cmdRunDue(args[1:])
	case "due":
		return cmdDue(args[1:])
	case "status":
		return cmdStatus(args[1:])
	case "trace":
		return cmdTrace(args[1:])
	case "delegate":
		return cmdDelegate(args[1:])
	case "logs":
		return cmdLogs(args[1:])
	case "skills":
		return cmdSkills(args[1:])
	case "auth":
		return cmdAuth(args[1:])
	case "secrets":
		return cmdSecrets(args[1:])
	case "reconcile":
		return cmdReconcile(args[1:])
	case "resume":
		return cmdResume(args[1:])
	case "watchdog":
		return cmdWatchdog()
	case "intentions":
		return cmdIntentions(args[1:])
	case "wake":
		return cmdWake(args[1:])
	case "computer-use":
		return cmdComputerUse(args[1:])
	case "mcp":
		return cmdMCP(args[1:])
	case "heartbeat":
		return cmdHeartbeat(args[1:])
	case "outbound":
		return cmdOutbound(args[1:])
	case "outbox":
		return cmdOutbox(args[1:])
	case "format":
		return cmdFormat(args[1:])
	case "health":
		return cmdHealth()
	case "usage":
		return cmdUsage(args[1:])
	case "resources":
		return cmdResources()
	case "recall":
		return cmdRecall(args[1:])
	case "history":
		return cmdHistory(args[1:])
	case "rank":
		return cmdRank(args[1:])
	case "profile":
		return cmdProfile(args[1:])
	case "grants":
		return cmdGrants()
	case "doctor":
		return cmdDoctor()
	case "provider":
		return cmdProvider(args[1:])
	case "circuit":
		return cmdCircuit(args[1:])
	case "evidence":
		return cmdEvidence(args[1:])
	case "campaign":
		return cmdCampaign(args[1:])
	case "langfuse":
		return cmdLangfuse(args[1:])
	case "omp":
		return cmdOMP(args[1:])
	case "sync":
		return cmdSync()
	case "publish":
		return cmdPublish(args[1:])
	case "pull":
		return cmdPull()
	case "fetch":
		return cmdFetch(args[1:])
	case "toolchain":
		return cmdToolchain(args[1:])
	case "source":
		return cmdSource(args[1:])
	case "choose":
		return cmdChoose(args[1:])
	case "react":
		return cmdReact(args[1:])
	case "approve":
		return cmdApprove(args[1:])
	case "approvals":
		return cmdApprovals(args[1:])
	case "selfcheck":
		return cmdSelfcheck(args[1:])
	case "run-event":
		return cmdRunEvent(args[1:])
	case "daemon":
		return cmdDaemon(args[1:])
	case "pack":
		return cmdPack(args[1:])
	case "update":
		return cmdUpdate(args[1:])
	case "tui":
		return cmdTUI()
	case "version", "-v", "--version":
		fmt.Println("diel", version.Short())
		return 0
	case "help", "-h", "--help":
		if len(args) > 1 && args[0] == "help" && args[1] != "-h" && args[1] != "--help" {
			if args[1] == "all" {
				fmt.Print(usageText())
				return 0
			}
			if !commandHelp(args[1]) {
				unknownCommand(args[1])
				return 2
			}
			return 0
		}
		fmt.Print(shortUsageText())
		return 0
	default:
		unknownCommand(args[0])
		return 2
	}
}

// subcommandHelp answers -h or --help given to a subcommand ("diel init
// --help") with that command's usage lines, before the command parses its
// flags: each used to reject the flag as unknown, and some would have acted.
// Flags after "--" belong to a wrapped command, and a value given to --var or
// --handoff is data, so neither counts. ok is false when no help was asked.
func subcommandHelp(args []string) (code int, ok bool) {
	asked := false
	for i := 1; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			break
		}
		if a == "--var" || a == "--handoff" {
			i++
			continue
		}
		if a == "-h" || a == "--help" {
			asked = true
			break
		}
	}
	if !asked {
		return 0, false
	}
	return 0, commandHelp(args[0])
}

// commandHelp prints cmd's usage lines to stdout, reporting false when cmd
// has none.
func commandHelp(cmd string) bool {
	switch cmd {
	case "daemon":
		daemonUsage(os.Stdout)
		return true
	case "update":
		fmt.Println(updateUsage)
		return true
	}
	lines := commandUsage(cmd)
	if lines == "" {
		return false
	}
	fmt.Print("Usage:\n" + lines)
	if d := commandDetails[cmd]; d != "" {
		fmt.Print("\n" + d)
	}
	return true
}

// commandDetails explains the flags of the commands a newcomer types first,
// printed under their usage lines by `diel <command> --help`.
var commandDetails = map[string]string{
	"init": `Makes a new agent folder: settings (diel.toml), STRATEGY.md, soul/, memory/
and the built-in skills. On a terminal it asks a few questions first.

  dir                 the folder to create (asked when not given; . = here)
  --provider name     the AI to use: anthropic (Claude), openai-codex (ChatGPT),
                      xai-oauth (Grok), openrouter (API key), ... or auto
  --interactive       ask the setup questions even without a terminal
  --no-interactive    never ask; write the defaults
  --heartbeat         run the heartbeat skill once right after
  --force             write over the files of an existing agent folder
`,
	"run": `Runs one skill now, whether or not it is enabled.

  --var value         the input a skill takes (digest: the topic to brief on)
  --model p/model     use this model for this run only
  --timeout 90m       stop the run after this long (no cap; a skill's own
                      timeout_minutes is capped at 120m)
  --confirm           allow a critical-risk skill to run
  --no-git            do not pull before or commit and push after
  --no-score          skip grading the result
  --no-notify         do not send the result to Telegram or Slack
  --json              print the run record as JSON
`,
	"logs": `Shows what a run did: its record, result and the last lines of its trace.
No run-id means the latest run.

  --follow            keep streaming the trace until the run ends
`,
	"pack": `Skills beyond the built-in ones come in packs. install copies a pack in with
its skills turned off; enable turns one skill on (a built-in one too).

  --ref tag           install from this tag or branch of a git source
  --allow-wide-scope  accept a pack whose skills ask to write widely
  --dry-run           show what update would change, change nothing
`,
}

// unknownCommand answers a command that does not exist: the nearest real
// one, when there is a close one, and the short help.
func unknownCommand(cmd string) {
	fmt.Fprintf(os.Stderr, "unknown command %q", cmd)
	if s := suggestCommand(cmd); s != "" {
		fmt.Fprintf(os.Stderr, ". Did you mean: diel %s?", s)
	}
	fmt.Fprint(os.Stderr, "\n\n")
	usage()
}

// commandAliases are words people type for a command that has another name.
var commandAliases = map[string]string{
	"list": "skills", "ls": "skills", "enable": "pack enable", "disable": "pack disable",
	"install": "pack install", "login": "auth login", "logout": "auth logout",
	"providers": "auth providers", "setup": "init", "start": "run", "check": "doctor",
}

// suggestCommand is the command cmd most likely meant, or "".
func suggestCommand(cmd string) string {
	c := strings.ToLower(strings.TrimSpace(cmd))
	if a, ok := commandAliases[c]; ok {
		return a
	}
	// One edit away, or two in a word of six letters or more: "bogus" is not
	// a typo of "logs".
	bestD := 2
	if len(c) >= 6 {
		bestD = 3
	}
	seen := map[string]bool{}
	best := ""
	for _, l := range strings.Split(usageText(), "\n") {
		f := strings.Fields(l)
		if len(f) < 2 || f[0] != "diel" || seen[f[1]] {
			continue
		}
		seen[f[1]] = true
		if d := editDistance(c, f[1]); d < bestD {
			best, bestD = f[1], d
		}
	}
	for _, word := range slices.Sorted(maps.Keys(commandAliases)) {
		if d := editDistance(c, word); d < bestD {
			best, bestD = commandAliases[word], d
		}
	}
	return best
}

// editDistance is the Levenshtein distance between a and b.
func editDistance(a, b string) int {
	prev := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		cur := make([]int, len(b)+1)
		cur[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
		}
		prev = cur
	}
	return prev[len(b)]
}

// commandUsage is the usage text's lines for one command, or "".
func commandUsage(cmd string) string {
	var b strings.Builder
	for _, l := range strings.Split(usageText(), "\n") {
		if f := strings.Fields(l); len(f) > 1 && f[0] == "diel" && f[1] == cmd {
			b.WriteString(l + "\n")
		}
	}
	return b.String()
}

func usage() {
	fmt.Fprint(os.Stderr, shortUsageText())
}

// splitArgs separates args into positionals and the boolean flags in allowed,
// which may come in any order. Any other flag is an error naming it.
func splitArgs(args []string, allowed ...string) (pos []string, set map[string]bool, err error) {
	set = map[string]bool{}
	for _, a := range args {
		if len(a) > 1 && strings.HasPrefix(a, "-") {
			if !slices.Contains(allowed, a) {
				return nil, nil, fmt.Errorf("unknown flag %s", a)
			}
			set[a] = true
			continue
		}
		pos = append(pos, a)
	}
	return pos, set, nil
}

// expandEq rewrites --flag=value as --flag value for the named value flags, so
// both forms parse the same.
func expandEq(args []string, flags ...string) []string {
	out := make([]string, 0, len(args))
	for _, a := range args {
		if k, v, ok := strings.Cut(a, "="); ok && slices.Contains(flags, k) {
			out = append(out, k, v)
			continue
		}
		out = append(out, a)
	}
	return out
}

// strictArgs is splitArgs for a command that takes at most n positionals. On
// an unknown flag or an extra word it prints why and cmd's usage lines, and ok
// is false: a stray word must not run the command as if it were not there.
func strictArgs(cmd string, args []string, n int, allowed ...string) (pos []string, set map[string]bool, ok bool) {
	pos, set, err := splitArgs(args, allowed...)
	if err == nil && len(pos) > n {
		err = fmt.Errorf("unexpected argument %s", pos[n])
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "%v\nusage:\n%s", err, commandUsage(cmd))
		return nil, nil, false
	}
	return pos, set, true
}

// noArgs reports whether cmd was given no arguments, printing its usage when
// it was.
func noArgs(cmd string, args []string) bool {
	_, _, ok := strictArgs(cmd, args, 0)
	return ok
}

// usageText is every command, grouped: `diel help all`. commandUsage
// reads a command's lines from it.
func usageText() string {
	return fmt.Sprintf(`diel %s - every command

Everyday:
  diel init [--force] [--provider name] [--heartbeat] [--interactive|--no-interactive] [dir]
  diel run <skill> [--model provider/model] [--var value] [--timeout 90m] [--confirm] [--no-git] [--no-score] [--no-notify] [--json]
  diel status [run-id]
  diel logs [run-id] [-f|--follow] [--full] [--json]   # record, result and omp.jsonl tail; --full keeps long lines, --json prints the record, --follow streams the trace until the run ends
  diel skills
  diel auth login [provider] [--profile name]
  diel auth list|status
  diel doctor
  diel tui
  diel secrets push [NAMES...|--missing|--all] [--repo owner/name] [--from env,daemon,pass] [--pass-prefix P] [--stdin] [--channels] [--force] [--yes]   # copy values from here to repo secrets (gh, on stdin); a source token must read source_repo
  diel update [--to <version>] [--pr|--here] [--dry-run] [--yes] [--no-packs]   # engine, engine-owned files, diel.toml and packs to the newest on the [update] channel

Skills, packs and memory:
  diel pack install <name|path|git-url[#dir]> [--ref tag] [--allow-wide-scope]   # a name comes from examples/ here, else the engine source ([actions] source_repo@source_ref)
  diel pack list
  diel pack catalog
  diel pack enable <skill>
  diel pack disable <skill>
  diel pack verify <name>
  diel pack update [name] [--dry-run]              # bring installed packs up to their source (three-way merge, never widens grants)
  diel pack remove <name>
  diel delegate <skill> [--parent <run-id>] [--action run] [--var value] [--handoff json]
  diel resume <run-id> [--force] [--timeout 90m] [--confirm] [--no-git] [--no-score] [--no-notify] [--json]   # local only: checkpoints live in the gitignored .diel/
  diel trace <run-id> [--report]
  diel recall [--k N] <query>                      # search memory/skills for the notes most relevant to a query
  diel history [--days N] [--project SUBSTR] [--headless] [--json]   # preview the scrubbed Claude Code / Codex history digest a local_history_read skill gets
  diel intentions list|add|tend|done|drop [id-or-note]

Scheduling:
  diel run-due [--no-git]
  diel due [--names]
  diel wake [now|set <duration|HH:MM> [reason]]     # show, clear, or set the next heartbeat wake
  diel heartbeat [tick]                            # run one self-directed loop iteration if due
  diel watchdog
  diel daemon install [--no-load] [--force] | uninstall [--legacy|--orphans] | status | trust-config [--held|--drop-held]   # this workspace's scheduler LaunchAgent (macOS)
  diel reconcile [--no-git]                        # settle stuck runs, retry the outbox, commit and push (--no-git: neither)
  diel circuit [status] | reset <skill> [--no-git]   # skills with a failure streak or paused by the circuit breaker; end a streak once fixed
  diel sync                                        # pull (settling any conflict), push, then mark published the runs that push carried
  diel publish <bundle>                            # Actions publish job: vet and push the commits the run job bundled
  diel publish --prs                               # Actions prs job: open staged pull requests, apply approval taps
  diel pull                                        # pull only: bring this workspace up to origin, never push
  diel fetch <run-id>                              # download a GitHub Actions run's dir (trace, transcript) so logs, trace and tui show it
  diel fetch --unpublished                         # apply and push the commits Actions ticks could not push (unpublished-* artifacts)

Review and approvals:
  diel choose <run-id> a|b|neither [--no-git]
  diel react <run-id> up|down [--pick a|b|neither] [--by <operator>] [--no-git]
  diel approve <run-id> [--reject] [--by <operator>] [--no-git]   # go/no-go on a held PR: approve merges it, --reject closes it
  diel approvals [poll]                            # list runs awaiting approval; "poll" ingests Telegram Approve/Reject taps
  diel rank [--top N]                              # rank pending candidate work by RISE (impact points, then total)
  diel profile [--json] [--limit N]                # operator reaction/approval history, the signal preference-profile learns from
  diel evidence claim|add|list|show   # claims and the evidence for and against them; a claim's status is derived from its entries
  diel campaign create|list|show|next|link|retry|reconcile|pause|resume|cancel   # durable objectives: dependent tasks linked to the runs that executed them
  diel selfcheck [--json]                          # check the success criteria (pass/fail/needs-live/no-data) against this workspace

Providers and auth:
  diel auth logout [provider] [--profile name]
  diel auth providers
  diel auth token [provider] [--repo owner/name] [--profile name]   # mint (claude setup-token) or pipe a durable token; push as CI secret
  diel auth export [provider] [--profile name]     # print the profile OAuth credential as base64 (for a CI secret)
  diel auth seed [provider] [--profile name]       # restore DIEL_OAUTH_<PROVIDER> into the vault (CI)
  diel auth gate                                   # CI: exit 0 with a provider credential, 3 with none, 1 for a provider a runner cannot sign in to
  diel auth push-secret [provider] [--repo owner/name] [--profile name]   # export the credential and store it as a CI secret via gh
  diel provider [status] | unpause <provider> [--no-git]   # paused providers and what to do; lift a pause once fixed
  diel usage [--since 7d|24h|30d|2w] [--by skill|provider|model|day] [--json]   # tokens, cost and subscription used, from the ledger
  diel resources
  diel health
  diel omp status|setup                            # show or install the pinned omp build

Security and grants:
  diel grants
  diel secrets [status] [--repo owner/name] [--json]   # what enabled skills, channels and the login need: set here, on the repo, mapped by the workflow
  diel secrets init [--prefix P] [--yes] [--no-hook] [--no-sync]   # make pass the secret store: install pass/gpg, set [secrets] pass_prefix, hook pass so each change reaches the repo
  diel secrets set NAME [--from pass] [--pass-prefix P] [--repo owner/name] [--no-push] [--store daemon]   # store a value (stdin) in pass, then daemon.env and the repo secret
  diel secrets sync [NAMES...] [--repo owner/name] [--no-push]   # send this instance's pass entries to daemon.env and the repo
  diel secrets verify [NAMES...] [--repo owner/name] [--fix] [--json]   # compare values here with the repo's by one-time fingerprint (a workflow run); --fix pushes over differences
  diel secrets workflow [--check]                  # map the enabled skills' secrets in the Run skill step and write the engine pin
  diel outbound [list]                             # staged disclosure drafts and their state under [security] outbound = "approve"
  diel outbound show <id>                          # a draft's current card: the full text and the version an approval names
  diel outbound approve <id> --version <hash8> [--retry] [--dry-run] [--by <operator>] [--key-from pass] [--no-git]   # record a signed approval of the carded version; only the schedule owner sends it
  diel outbound reject <id> [--by <operator>] [--key-from pass] [--no-git]   # decline a draft: marked operator-declined, nothing sent
  diel outbound dispatch [--dry-run] [--no-git]    # on the schedule owner: send approved drafts and card new ones (run-due and the Actions workflow call it)

Operator and CI plumbing:
  diel run-event [--no-git] [--no-score] [--no-notify] # Actions: run the skills whose on = [...] matches $GITHUB_EVENT_NAME
  diel toolchain key|stage                         # Actions: the toolchain cache key, and staging it before any skill runs
  diel source [show]                               # show the repo Actions builds diel from
  diel source set <owner/repo> [--ref <ref>]       # build diel from a separate source repo (state-only workspace)
  diel source clear                                # build from this repo (source co-located)
  diel secrets pass-hook [--store DIR]             # the pass store's post-commit hook runs this (secrets init installs it): apply changed entries to registered workspaces
  diel computer-use status|stop|resume|log
  diel computer-use proxy --workspace DIR [--run ID] [--log FILE] [--interactive] [--catalog FILE] [--server NAME] [--allow-tool NAME]... [--confirm-dir DIR] [--confirm-timeout 10m] [--config-dir DIR] [--key-file FILE] -- <cmd> [args...]   # omp launches this, not you
  diel mcp proxy [--catalog FILE] [--server NAME] [--allow-tool NAME]... -- <cmd> [args...]   # omp launches this, not you
  diel tool <name> [args...]                       # helpers skills call from a run's shell; bare "diel tool" lists them
  diel format --channel telegram|slack [--title T] [--severity info|warn|error] [--json] [--rich] [--footer TEXT] <file|->   # preview a result as Telegram HTML parts (--rich: rich message blocks) or the Slack payload
  diel langfuse [status] | check | send <run-id> [--force] | sync   # trace export to Langfuse: on/off, test the keys, send one run, send recent unsent runs
  diel update check [--json] [--quiet] [--auto]    # what the channel offers; --auto is the workflow's scheduled check (off when [update] check = false)
  diel update continue|abort|rollback              # finish an update stopped on conflicts, drop it, or undo the last one
  diel update migrate [--dry-run]                  # move an Aeon Next or MiniAeon instance to today's names
  diel outbox list|retry [run-id]
  diel version

Sign-ins live in Diel's own omp profile (default: diel), apart from
your interactive ~/.omp/agent.
`, Version)
}

// shortUsageText is `diel --help`: the commands a first run and a normal
// day need, in plain words.
func shortUsageText() string {
	return fmt.Sprintf(`diel %s - your own AI agent that runs skills on a schedule

Getting started:
  diel init [dir]            make a new agent folder (asks a few questions)
  diel auth login            sign in to your AI subscription (Claude, ChatGPT, Grok...)
  diel auth status           show which AI accounts are signed in
  diel doctor                check the setup and say what to fix
  diel run <skill>           run one skill now, e.g. diel run heartbeat

Every day:
  diel status [run-id]       the latest runs, or one run in detail
  diel logs [run-id]         what a run did (--follow watches it live)
  diel skills                every skill, whether it is on and when it runs
  diel pack enable <skill>   turn a skill on (pack disable turns it off)
  diel tui                   the full-screen dashboard
  diel secrets push          copy your keys to the GitHub repo for Actions runs
  diel update                move to the newest Diel release

Everything else (scheduling, providers and auth, security and grants, CI
plumbing): diel help all
One command in detail: diel help <command>, or diel <command> --help
`, Version)
}

func cmdInit(args []string) int {
	force := false
	heartbeat := false
	noInteractive := false
	forceInteractive := false
	dir, dirSet := ".", false
	provider := ""
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--force":
			force = true
		case a == "--heartbeat":
			heartbeat = true
		case a == "--no-interactive":
			noInteractive = true
		case a == "--interactive":
			forceInteractive = true
		case a == "--provider":
			if i+1 >= len(args) {
				fmt.Fprintln(os.Stderr, "--provider needs a value")
				return 2
			}
			i++
			provider = args[i]
		case strings.HasPrefix(a, "-"):
			fmt.Fprintf(os.Stderr, "unknown flag %s\n", a)
			return 2
		case dirSet:
			fmt.Fprintf(os.Stderr, "unexpected argument %s\nusage:\n%s", a, commandUsage("init"))
			return 2
		default:
			dir, dirSet = a, true
		}
	}
	if forceInteractive && noInteractive {
		fmt.Fprintln(os.Stderr, "--interactive and --no-interactive conflict")
		return 2
	}
	interactive := forceInteractive || (stdinIsTTY() && !noInteractive)
	in := bufio.NewReader(initStdin)
	if !dirSet {
		// A bare init used to scaffold into the current directory, $HOME
		// included. On a terminal it asks; otherwise it refuses the places
		// nobody means.
		if interactive {
			dir = ask(in, os.Stdout, "Workspace directory (. = here)", "my-agent")
		} else if msg := bareInitRefusal(); msg != "" {
			fmt.Fprintln(os.Stderr, msg)
			return 2
		}
	}
	// A typo here used to scaffold a workspace whose first heartbeat failed
	// with "no model for requested tier".
	if provider != "" && !auth.KnownProvider(provider) {
		// diel auth providers lists omp's sign-in catalog, which differs:
		// a login there without a default model table here would fail the
		// first heartbeat the same way, so say how the two lists relate.
		fmt.Fprintf(os.Stderr, "unknown provider %q; init takes the ids Diel can run on: %s\n(diel auth providers lists every login omp offers; for one not here, init without --provider, then set [omp] provider and the tier models in diel.toml)\n", provider, strings.Join(auth.KnownProviders(), ", "))
		return 2
	}
	if provider != "" {
		// diel.toml takes the id: "claude" is written as "anthropic".
		provider = auth.CanonicalProvider(provider)
	}
	_, statErr := os.Stat(filepath.Join(dir, "diel.toml"))
	existed := statErr == nil && !force
	if err := scaffold.MustInit(dir, force); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if provider != "" {
		path := filepath.Join(dir, "diel.toml")
		raw, err := os.ReadFile(path)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		text := string(raw)
		if strings.Contains(text, `provider = "auto"`) {
			text = strings.Replace(text, `provider = "auto"`, `provider = "`+provider+`"`, 1)
			if err := ledger.WriteFileAtomic(path, []byte(text), 0o644); err != nil {
				fmt.Fprintln(os.Stderr, err)
				return 1
			}
		}
	}
	if err := initUpdateLock(dir, force); err != nil {
		fmt.Fprintf(os.Stderr, "warning: %s not written (%v); the first `diel update` merges without a base\n", update.LockFile, err)
	}
	if existed {
		// Init never overwrites without --force: say so instead of the
		// banner of a fresh workspace.
		fmt.Printf("Diel is already in %s: kept your files, only added missing ones (--force rewrites them)\n", dir)
	} else {
		fmt.Printf("initialized Diel in %s\n", dir)
	}

	if interactive {
		return interactiveInit(dir, in)
	}

	cfg, err := config.Load(filepath.Join(dir, "diel.toml"))
	if err == nil {
		printInitNext(os.Stdout, dir, cfg, initHasAuth(cfg))
		fmt.Print(doctor.Print(doctor.Run(cfg)))
	}
	if heartbeat {
		wd, _ := os.Getwd()
		if err := os.Chdir(dir); err == nil {
			code := cmdRun([]string{"heartbeat"})
			_ = os.Chdir(wd)
			return code
		}
	}
	return 0
}

// Seams for the init flow: where answers are read, whether a provider login
// exists, the login itself and the first run.
var (
	initStdin    io.Reader = os.Stdin
	initHasAuth            = auth.HasAuth
	initLogin              = auth.Login
	initFirstRun           = func(dir string) int {
		wd, _ := os.Getwd()
		if err := os.Chdir(dir); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		defer os.Chdir(wd)
		return cmdRun([]string{"heartbeat"})
	}
)

// bareInitRefusal is why a non-interactive `diel init` with no directory
// will not scaffold into the current one, or "" when it may.
func bareInitRefusal() string {
	wd, err := os.Getwd()
	if err != nil {
		return ""
	}
	wd = filepath.Clean(wd)
	home, _ := os.UserHomeDir()
	if wd == filepath.Dir(wd) || (home != "" && wd == filepath.Clean(home)) {
		return fmt.Sprintf("init: refusing to scaffold a workspace into %s; name a directory: diel init my-agent (or `diel init .` to really use this one)", wd)
	}
	return ""
}

// printFirstRunSteps prints the numbered commands from a fresh workspace to
// its first run: cd into it, sign in when needed, run heartbeat.
func printFirstRunSteps(w io.Writer, dir, provider string, loggedIn bool) {
	var steps [][2]string
	if dir != "." {
		steps = append(steps, [2]string{"cd " + dir, ""})
	}
	if !loggedIn {
		cmd, why := remedy.SignInStep(provider)
		steps = append(steps, [2]string{cmd, why})
	}
	steps = append(steps, [2]string{"diel run heartbeat", "a small first run that checks it all works"})
	width := 24
	for _, s := range steps {
		width = max(width, len(s[0])+1)
	}
	for i, s := range steps {
		if s[1] == "" {
			fmt.Fprintf(w, "  %d. %s\n", i+1, s[0])
			continue
		}
		fmt.Fprintf(w, "  %d. %-*s %s\n", i+1, width, s[0], s[1])
	}
}

// printInitNext prints what to do after a non-interactive init, in order:
// sign in, run, then the optional pieces.
func printInitNext(w io.Writer, dir string, cfg *config.File, loggedIn bool) {
	fmt.Fprintln(w, "Next, to a first run:")
	printFirstRunSteps(w, dir, cfg.OMP.Provider, loggedIn)
	fmt.Fprintln(w, "Then: write what it should work on in STRATEGY.md, turn on more skills with diel pack enable <skill> (diel skills lists them), and run diel doctor if something looks wrong.")
	fmt.Fprintln(w, "Optional: diel secrets init keeps your keys in pass (an encrypted store) and in step with GitHub.")
	engine := "this repo's own source"
	repo := strings.TrimSpace(cfg.Actions.SourceRepo)
	if repo != "" {
		engine = repo
		if ref := strings.TrimSpace(cfg.Actions.SourceRef); ref != "" {
			engine += "@" + ref
		}
	}
	fmt.Fprintf(w, "To run on GitHub Actions: push this folder to a repo, then %s. Actions builds engine %s (change it with diel source set).\n", actionsLoginStep(cfg.OMP.Provider), engine)
	if repo != "" {
		fmt.Fprintf(w, "A private source repo (a fork or mirror) needs %s: store a token that can READ %s with diel secrets push %s.\n", secrets.SourceToken, repo, secrets.SourceToken)
	}
}

// actionsLoginStep is how the model login reaches Actions for provider: a
// durable token for a subscription, else the provider's API key as a repo
// secret. auto and anthropic keep the Claude setup-token.
func actionsLoginStep(provider string) string {
	p := auth.CanonicalProvider(provider)
	if p == "" || p == "auto" || auth.DurableTokenEnv(p) != "" {
		if p == "" || p == "auto" {
			p = "anthropic"
		}
		return "diel auth token " + p + " --repo owner/name"
	}
	for _, k := range omp.ProviderEnvKeys(p) {
		if strings.HasSuffix(k, "_API_KEY") {
			return "gh secret set " + k + " --repo owner/name (or diel secrets push " + k + ")"
		}
	}
	return "diel auth token " + p + " --repo owner/name"
}

// interactiveInit runs the onboarding interview against the freshly
// scaffolded workspace, applies the answers, offers a provider login, prints
// the closing review, and runs the first heartbeat only once a login exists:
// without one it can only fail.
func interactiveInit(dir string, in *bufio.Reader) int {
	path := filepath.Join(dir, "diel.toml")
	cfg, err := config.Load(path)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	sub := cfg.PrimarySubscription()
	def := initAnswers{
		Provider:           cfg.OMP.Provider,
		RenewalDate:        sub.RenewalDate,
		UsageTarget:        sub.UsageTargetPercent,
		Reserve:            sub.ReservePercent,
		MaintenanceEnabled: cfg.Maintenance.Enabled,
		AllowPRs:           cfg.Maintenance.AllowPRs,
		SourceRepo:         cfg.Actions.SourceRepo,
		SourceRef:          cfg.Actions.SourceRef,
	}
	a := collectAnswers(in, os.Stdout, def)
	if err := setup.Apply(dir, a); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	cfg, err = config.Load(path)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	var enabled, dueNow []string
	if list, err := skill.List(cfg.WorkspaceDir, cfg); err == nil {
		for _, s := range list {
			if s.Enabled {
				enabled = append(enabled, s.Name)
			}
		}
	}
	if names, err := dueNames(cfg); err == nil {
		dueNow = names
	}
	if secrets.Prefix(cfg) == "" {
		fmt.Println("\n6. Secret store (optional)")
		fmt.Println("  pass keeps your keys encrypted and copies each change to the GitHub repo.")
		fmt.Println("  It needs a GPG key; setting one up asks for a passphrase.")
		if askYes(in, os.Stdout, "  set it up now?", false, false) {
			secretsInit(cfg, nil, in, os.Stdout)
			if fresh, err := config.Load(path); err == nil {
				cfg = fresh
			}
		} else {
			fmt.Println("  skipped; set it up any time with: diel secrets init")
		}
	}
	loggedIn := initLoginStep(in, os.Stdout, cfg, a.Provider)
	reviewInit(os.Stdout, cfg, enabled, dueNow)
	fmt.Println("\n8. First run")
	if !loggedIn {
		fmt.Println("  skipped: not signed in to an AI yet. Next:")
		printFirstRunSteps(os.Stdout, dir, cfg.OMP.Provider, false)
		return 0
	}
	if askYes(in, os.Stdout, "  run heartbeat now?", true, false) {
		return initFirstRun(dir)
	}
	fmt.Println("  later:")
	printFirstRunSteps(os.Stdout, dir, cfg.OMP.Provider, true)
	return 0
}

// initLoginStep is the interview's login section: it reports an existing
// login, or offers one for the chosen provider. It returns whether a login
// exists afterwards.
func initLoginStep(in *bufio.Reader, w io.Writer, cfg *config.File, provider string) bool {
	fmt.Fprintln(w, "\n7. Sign in")
	if initHasAuth(cfg) {
		fmt.Fprintln(w, "  an AI sign-in or API key is already set up")
		return true
	}
	if !askYes(in, w, "  not signed in to an AI yet; sign in now?", true, false) {
		fmt.Fprintln(w, "  later: diel auth login")
		return false
	}
	if p := auth.CanonicalProvider(provider); p == "auto" {
		provider = askValid(in, w, "  which one (claude, chatgpt, grok, openrouter; diel auth providers lists all)", "anthropic", checkProvider)
	}
	fmt.Fprintln(w, "  A browser opens to sign in. To stop, press Ctrl-C: setup goes on without it.")
	// Ctrl-C reaches omp and this process alike: only the login should end.
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt)
	err := initLogin(cfg, provider)
	signal.Stop(stop)
	if err != nil {
		fmt.Fprintf(w, "\n  sign-in did not finish (%v)\n  sign in later with: diel auth login %s\n", err, provider)
		return false
	}
	return initHasAuth(cfg)
}

func loadCfg() (*config.File, error) {
	wd, err := os.Getwd()
	if err != nil {
		return nil, err
	}
	path, err := config.Find(wd)
	if err != nil {
		return nil, err
	}
	return config.Load(path)
}

// runOne is runner.Run, a seam for tests.
var runOne = runner.Run

func cmdRun(args []string) int {
	if len(args) < 1 || strings.HasPrefix(args[0], "-") {
		fmt.Fprintln(os.Stderr, "usage: diel run <skill>")
		return 2
	}
	name := args[0]
	if !skill.ValidName(name) {
		fmt.Fprintf(os.Stderr, "invalid skill name %q\n", name)
		return 2
	}
	opts := runner.Options{Skill: name}
	asJSON := false
	args = expandEq(args, "--var", "--model", "--timeout")
	for i := 1; i < len(args); i++ {
		switch args[i] {
		case "--json":
			asJSON = true
		case "--no-git":
			opts.NoGit = true
		case "--no-score":
			opts.NoScore = true
		case "--no-notify":
			opts.NoNotify = true
		case "--confirm":
			opts.Confirm = true
		case "--model":
			if i+1 >= len(args) || !runner.ValidModelOverride(args[i+1]) {
				fmt.Fprintln(os.Stderr, "--model needs a provider/model selector")
				return 2
			}
			i++
			opts.Model = args[i]
		case "--var":
			if i+1 >= len(args) {
				fmt.Fprintln(os.Stderr, "--var needs a value")
				return 2
			}
			i++
			opts.Var = args[i]
			opts.VarSet = true
		case "--timeout":
			if i+1 >= len(args) {
				fmt.Fprintln(os.Stderr, "--timeout needs a duration (e.g. 90m, 10h)")
				return 2
			}
			i++
			d, err := runner.ParseRunTimeout(args[i])
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				return 2
			}
			opts.Timeout = d
		default:
			if !strings.HasPrefix(args[i], "-") {
				fmt.Fprintf(os.Stderr, "unexpected argument %s\n", args[i])
				return 2
			}
			fmt.Fprintf(os.Stderr, "unknown flag %s\n", args[i])
			return 2
		}
	}
	opts.Stream = runStreams(asJSON)
	cfg, err := loadCfg()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if err := runner.WorkspaceWritable(cfg.WorkspaceDir); err != nil {
		fmt.Fprintln(os.Stderr, "run: "+err.Error())
		return 1
	}
	lockToken, release, ok, err := runner.AcquireRunLockToken(cfg.WorkspaceDir, time.Now())
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if !ok {
		fmt.Fprintln(os.Stderr, "run: "+lockBusyMessage(cfg.WorkspaceDir))
		return 1
	}
	defer release()
	defer runner.StartLockRenewal(cfg.WorkspaceDir, lockToken)()
	deps := runner.Defaults()
	// Run against what the daemon and Actions already published, not a stale
	// clone: the run commits and pushes from this tree when it ends.
	if !opts.NoGit {
		if !pullBeforeRun(cfg, deps, "run") {
			return 1
		}
	}
	ctx, stop := interruptible()
	defer stop()
	// After the pull, so a tick that ran this skill while the dispatch was
	// queued is in the ledger the run checks.
	if at, ok := runner.DispatchQueuedAt(ctx); ok {
		opts.DispatchedAt = at
	}
	retryOutbox(ctx, cfg, deps, opts)
	rec, err := runOne(ctx, cfg, opts, deps)
	if rec != nil {
		writeRunResult(os.Stdout, cfg.WorkspaceDir, rec, asJSON, stdoutIsTerminal())
		if name == "monolith" && !asJSON {
			fmt.Fprintln(os.Stderr, monolithByHandNote)
		}
	}
	code, msg := runExitCode(rec, ctx.Err(), err)
	// The summary already gave the reason of a run that never started.
	summarized := !asJSON && (stdoutIsTerminal() || ledger.NotStarted(rec))
	if msg == "" {
		msg = failedRunLine(name, rec, code, summarized)
	}
	if summarized && rec != nil && msg == rec.Error {
		msg = ""
	}
	if msg != "" {
		fmt.Fprintln(os.Stderr, msg)
	}
	if code == 0 && ctx.Err() == nil && followUpFailed(os.Stderr, rec) {
		code = 1
	}
	return code
}

// outboxRetry is runner.RetryOutbox, a seam for tests.
var outboxRetry = runner.RetryOutbox

// retryOutbox sends the messages an earlier run left queued (a channel that
// was down, a bad chat id fixed since) before a run started by hand or by an
// event, which runs no scheduler tick to retry them. A --no-notify run sends
// nothing, queued messages included.
func retryOutbox(ctx context.Context, cfg *config.File, deps runner.Deps, opts runner.Options) {
	if opts.NoNotify {
		return
	}
	if n, err := outboxRetry(ctx, cfg, deps, opts.NoGit); err != nil {
		fmt.Fprintf(os.Stderr, "outbox retry: %v\n", err)
	} else if n > 0 {
		fmt.Fprintf(os.Stderr, "outbox retry: delivered %d queued message(s)\n", n)
	}
}

// followUpFailed reports a follow-up child of rec that did not succeed and
// says whether it failed the job. The child has already sent its own alert
// (or its own Error message) through the channels. A child that failed is
// a failed run, so the job exits 1 like one; a policy skip (a provider
// refusal with nowhere to cascade, a usage gate, a spend cap) keeps the job
// green, as the same skip of a top-level run does (runExitCode), and is
// marked with an ::error annotation on Actions so the run page shows it.
func followUpFailed(w io.Writer, rec *ledger.Record) bool {
	child, outcome := runner.FollowUpOutcome(rec)
	if child == nil {
		return false
	}
	line := fmt.Sprintf("follow-up %s %s of %s did not complete: %s", child.Skill, child.ID, rec.ID, outcome)
	if os.Getenv("GITHUB_ACTIONS") == "true" {
		fmt.Fprintf(w, "::error title=%s::%s\n", actionsProperty("follow-up "+child.Skill+" did not complete"), actionsData(line))
	} else {
		fmt.Fprintln(w, line)
	}
	return !ledger.IsPolicySkip(child.Error)
}

// actionsData escapes s for the message of a GitHub Actions workflow command.
func actionsData(s string) string {
	return strings.NewReplacer("%", "%25", "\r", "%0D", "\n", "%0A").Replace(s)
}

// actionsProperty escapes s for a property value of a workflow command.
func actionsProperty(s string) string {
	return strings.NewReplacer("%", "%25", "\r", "%0D", "\n", "%0A", ":", "%3A", ",", "%2C").Replace(s)
}

// runExitCode maps a finished hand run to an exit code and an optional stderr
// line. A failed run is 1. A runtime skip is 1 too on a local machine: it is a
// policy skip for the scheduler, but the operator asked for this run on a
// machine the skill is pinned away from. On Actions (a workflow_dispatch of a
// runtime = "local" skill) it is 0 with a warning annotation: the job records
// the skip and commits it, and a red job there would read as a failed skill
// and page like one. Every other policy skip (a provider refusal or limit with
// nowhere to cascade, a usage gate, a spend cap) is 0: the record carries the
// reason and nothing is red, so a dispatched security skill the cyber filter
// refused goes green instead of paging. runOnce still hands back the underlying
// error, so the policy-skip check comes before err. An interrupt wins over all.
func runExitCode(rec *ledger.Record, ctxErr, err error) (int, string) {
	if ctxErr != nil {
		return exitInterrupted, ""
	}
	if skillFailed(rec) {
		return 1, ""
	}
	if rec != nil && strings.HasPrefix(rec.Error, "runtime:") {
		if os.Getenv("GITHUB_ACTIONS") == "true" {
			return 0, "::warning title=" + actionsProperty(rec.Skill+" not run here") + "::" + actionsData(rec.Error+" (recorded as a skip; run it on its machine)")
		}
		return 1, rec.Error
	}
	// A missing or rejected credential is a policy skip for the scheduler (it
	// must not trip every skill's circuit), but a hand run that could not
	// authenticate did not run: exit 1 so a script notices.
	if rec != nil && strings.HasPrefix(rec.Error, "provider auth: ") {
		return 1, rec.Error
	}
	if rec != nil && ledger.IsPolicySkip(rec.Error) {
		return 0, rec.Error
	}
	if err != nil {
		return 1, err.Error()
	}
	return 0, ""
}

// failedRunLine is the stderr line for a failed hand run whose reason sits
// only in the record. A terminal reader already sees it in the summary; a
// script reading the JSON on stdout gets it on stderr too, so a run that never
// started (no login) is not a silent exit 1.
func failedRunLine(skill string, rec *ledger.Record, code int, terminal bool) string {
	if terminal || code != 1 || rec == nil || strings.TrimSpace(rec.Error) == "" {
		return ""
	}
	return fmt.Sprintf("run %s failed: %s", skill, rec.Error)
}

// warnBadTriggers names each enabled skill whose schedule or when condition
// cannot be parsed: the scheduler skips it, so without this it never runs and
// nothing says why.
func warnBadTriggers(w io.Writer, cfg *config.File, cmd string) {
	list, err := skill.List(cfg.WorkspaceDir, cfg)
	if err != nil {
		return
	}
	for _, s := range list {
		if !s.Enabled {
			continue
		}
		if err := due.ScheduleError(s); err != nil {
			fmt.Fprintf(w, "%s: skill %s never runs: %v (a schedule is a 5-field cron, e.g. \"0 8 * * *\"; see diel doctor)\n", cmd, s.Name, err)
		}
	}
}

func cmdRunDue(args []string) int {
	opts := runner.Options{Scheduled: true}
	for _, a := range args {
		switch a {
		case "--no-git":
			opts.NoGit = true
		default:
			fmt.Fprintf(os.Stderr, "unknown flag %s\n", a)
			fmt.Fprintln(os.Stderr, "usage: diel run-due [--no-git]")
			return 2
		}
	}
	cfg, err := loadCfg()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if p, pending := update.LoadPending(cfg.WorkspaceDir); pending {
		// The workspace holds an update's uncommitted files with conflict
		// markers: a pull would stash them and a run would read them.
		fmt.Printf("run-due: the update to %s is waiting on conflicts in %s; finish it with `diel update continue` (or `update abort`), skipping tick\n", update.Display(p.To), strings.Join(p.Conflicts, ", "))
		return 0
	}
	// The LaunchAgent appends every tick to the operator workspace's
	// daemon.log; keep it bounded.
	_ = daemon.RotateLog(daemon.OwnerWorkspace(cfg.WorkspaceDir))
	lockToken, release, ok, err := runner.AcquireRunLockToken(cfg.WorkspaceDir, time.Now())
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	var wd runner.WatchdogResult
	if !ok {
		// Every Actions job starts from its own checkout, so a held lock there is
		// never a tick still running: it was committed or carried in. Exiting 0
		// made such a workspace look healthy while every tick did nothing, so on
		// Actions the skip fails the job instead.
		if os.Getenv("GITHUB_ACTIONS") == "true" {
			fmt.Fprintln(os.Stderr, "run-due: the workspace run lock is held in a fresh Actions checkout; no tick can run until .diel/run.lock is removed from the repository or its recorded lease goes stale")
			return 1
		}
		// The daemon only ever runs run-due, so the watchdog runs here: a holder
		// past its step deadline (or the hard ceiling) is wedged, not slow, and
		// is reaped so this tick can run (issue #472).
		res, werr := runner.Watchdog(cfg.WorkspaceDir, time.Now(), 0)
		wd = res
		if werr != nil {
			fmt.Fprintf(os.Stderr, "run-due: watchdog: %v\n", werr)
		} else if res.Action != "none" {
			fmt.Fprintf(os.Stderr, "run-due: watchdog: %s (%s)\n", res.Action, res.Detail)
			if lockToken, release, ok, err = runner.AcquireRunLockToken(cfg.WorkspaceDir, time.Now()); err != nil {
				fmt.Fprintln(os.Stderr, err)
				return 1
			}
		}
	}
	if !ok {
		// A previous tick is still running (it outlived the scheduler interval).
		// Skip cleanly instead of racing it on the shared workspace snapshot,
		// counting the streak so a holder that never lets go is reported.
		ctx, stop := interruptible()
		runner.NoteLockSkip(ctx, cfg, runner.Defaults(), wd, time.Now())
		stop()
		fmt.Println("run-due: another run active on this workspace, skipping tick")
		return 0
	}
	defer release()
	defer runner.StartLockRenewal(cfg.WorkspaceDir, lockToken)()
	runner.ResetLockSkips(cfg.WorkspaceDir)
	ctx, stop := interruptible()
	defer stop()
	deps := runner.Defaults()
	if !opts.NoGit {
		if !pullBeforeRun(cfg, deps, "run-due") {
			return 1
		}
	}
	if os.Getenv("GITHUB_ACTIONS") == "true" && !opts.NoGit {
		ingestUnpublished(ctx, cfg, deps, strings.TrimSpace(os.Getenv("GITHUB_REPOSITORY")), false)
	}
	runner.RecordTick(ctx, cfg, deps, time.Now(), os.Getenv("GITHUB_EVENT_NAME"))
	// Maintain can re-run lost runs (starting omp), so it runs under the same
	// interruptible ctx: a Ctrl-C here stops that work instead of being swallowed.
	if stuck, partial, retried, delivered, err := runner.Maintain(ctx, cfg, opts, deps); ctx.Err() != nil {
		return exitInterrupted
	} else if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	} else if stuck > 0 || partial > 0 || retried > 0 || delivered > 0 {
		fmt.Fprintf(os.Stderr, "reconcile: stuck=%d partial=%d retried=%d outbox_delivered=%d\n", stuck, partial, retried, delivered)
	}
	// Ingest any Telegram Approve/Reject taps before running new work, so an
	// operator's decision on a held PR lands promptly. No-op without Telegram env,
	// and on an executor that does not own the schedule.
	if n, perr := approvals.PollScheduled(ctx, cfg); perr != nil {
		fmt.Fprintf(os.Stderr, "approvals poll: %v\n", perr)
	} else if n > 0 {
		fmt.Fprintf(os.Stderr, "approvals: applied %d decision(s)\n", n)
	}
	// deps.Usage stays nil so the runner reads subscription usage fresh before
	// each due skill: a snapshot taken once here would go stale as earlier
	// skills in this batch spend quota, letting later ones run past the target.
	// skill.List drops a skill that does not load, so name each one here
	// rather than let it silently never run (#546).
	for _, p := range skill.LoadProblems(cfg.WorkspaceDir, cfg) {
		fmt.Fprintf(os.Stderr, "run-due: skill %s does not load, so it never runs: %v\n", p.Name, p.Err)
	}
	warnBadTriggers(os.Stderr, cfg, "run-due")
	names, err := dueNames(cfg)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	rc := 0
	if len(names) == 0 {
		fmt.Println("no skills due")
	} else {
		rc = runSkills(ctx, cfg, names, opts, deps, "due")
	}
	if ctx.Err() != nil {
		return exitInterrupted
	}
	runHeartbeatTick(cfg)
	runSelfcheck(cfg)
	runner.UpdateTick(ctx, cfg, deps, time.Now())
	outboundTick(ctx, cfg, deps, opts.NoGit)
	if !opts.NoGit {
		syncAfterTick(ctx, cfg, deps)
	}
	return rc
}

// outboundTick runs the outbound dispatcher at the end of a local tick on a
// local schedule owner, after the skills staged their drafts. On Actions the
// workflow's dispatch job runs it instead, on its own runner, since only
// that job holds the outbound credentials. With --no-git nothing is sent:
// a send must be claimed on origin first.
func outboundTick(ctx context.Context, cfg *config.File, deps runner.Deps, noGit bool) {
	if !cfg.OutboundApprove() || ledger.CurrentExecutor() == "actions" {
		return
	}
	d := outbound.Deps{Notify: deps.Notify}
	if !noGit {
		d.Sync = outboundSync(ctx, cfg, deps)
	}
	sent, carded, err := outbound.Tick(ctx, cfg, d)
	if err != nil {
		fmt.Fprintf(os.Stderr, "outbound: %v\n", err)
	} else if sent > 0 || carded > 0 {
		fmt.Fprintf(os.Stderr, "outbound: sent %d, carded %d\n", sent, carded)
	}
	if !noGit {
		if err := outbound.Commit(cfg, deps.Git, "diel: outbound dispatch"); err != nil {
			fmt.Fprintf(os.Stderr, "outbound: commit: %v\n", err)
		}
	}
}

// syncAfterTick pushes the engine commits a local tick left behind (a
// reconcile commit when no skill published after it), then, in a daemon
// checkout, fast-forwards the operator's own workspace to what was just
// published. Both are best effort: a failure is reported and retried next
// tick.
func syncAfterTick(ctx context.Context, cfg *config.File, deps runner.Deps) {
	if pushed, err := runner.PushPending(ctx, cfg, deps); err != nil {
		fmt.Fprintf(os.Stderr, "run-due: push pending commits: %v\n", err)
	} else if pushed {
		fmt.Fprintln(os.Stderr, "run-due: pushed pending engine commits")
	}
	if s, ok := runner.KeepOwnerCurrent(cfg.WorkspaceDir, time.Now()); ok {
		if p := s.Problem(); p != "" {
			fmt.Fprintln(os.Stderr, "run-due: "+p)
		} else if s.Updated {
			fmt.Fprintf(os.Stderr, "run-due: fast-forwarded %s to origin/%s\n", daemon.OwnerWorkspace(cfg.WorkspaceDir), s.Branch)
		}
	}
}

// runSelfcheck verifies the §18 success criteria each run-due cycle and reports
// only regressions (defects-only, like the health log). It never fails run-due:
// a criterion regression is surfaced, not allowed to stall scheduled work.
func runSelfcheck(cfg *config.File) {
	rep := selfcheck.Run(cfg.WorkspaceDir, cfg, time.Now())
	for _, c := range rep.Results {
		if c.Status == selfcheck.Fail {
			fmt.Fprintf(os.Stderr, "selfcheck FAIL %d (%s): %s\n", c.ID, c.Name, c.Detail)
		}
	}
}

// cmdIntentions inspects and edits the durable intention store (Phase B
// groundwork for the §17 heartbeat).
func cmdIntentions(args []string) int {
	cfg, err := loadCfg()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	sub := "list"
	if len(args) > 0 {
		sub = args[0]
	}
	switch sub {
	case "list":
		list, err := heartbeat.List(cfg.WorkspaceDir)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		if len(list) == 0 {
			fmt.Println("no intentions")
			return 0
		}
		fmt.Printf("%-28s %-9s %s\n", "ID", "STATUS", "NOTE")
		for _, in := range list {
			fmt.Printf("%-28s %-9s %s\n", in.ID, string(in.Status), in.Note)
		}
		return 0
	case "add":
		if len(args) < 2 {
			fmt.Fprintln(os.Stderr, "usage: diel intentions add <note>")
			return 2
		}
		note := strings.Join(args[1:], " ")
		// The store is under memory/, outside every skill's scope, so a live run
		// would revert the write: hold the run lock.
		return underRunLock(cfg.WorkspaceDir, "intentions", 1, func() int {
			in, err := heartbeat.Add(cfg.WorkspaceDir, note, "", time.Now())
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				return 1
			}
			fmt.Printf("added %s (%s)\n", in.ID, in.Status)
			return 0
		})
	case "tend", "done", "drop":
		if len(args) < 2 {
			fmt.Fprintf(os.Stderr, "usage: diel intentions %s <id>\n", sub)
			return 2
		}
		status := map[string]heartbeat.Status{"tend": heartbeat.Tending, "done": heartbeat.Done, "drop": heartbeat.Dropped}[sub]
		return underRunLock(cfg.WorkspaceDir, "intentions", 1, func() int {
			in, err := heartbeat.SetStatus(cfg.WorkspaceDir, args[1], status, time.Now())
			if os.IsNotExist(err) {
				fmt.Fprintf(os.Stderr, "no intention %q (list them: diel intentions list)\n", args[1])
				return 1
			}
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				return 1
			}
			fmt.Printf("%s is now %s\n", in.ID, in.Status)
			return 0
		})
	default:
		fmt.Fprintln(os.Stderr, "usage: diel intentions list|add|tend|done|drop")
		return 2
	}
}

// cmdMCP runs the plain MCP proxy omp launches in place of a tool server's own
// command, so a server slower than omp's discovery window still has its tools in
// the model's first prompt (see mcpproxy.RunProxy). It enforces the skill's
// per-tool allowlist (--allow-tool) and nothing else: a server whose capability
// needs a gate runs behind `computer-use proxy` instead.
//
//	diel mcp proxy [--catalog FILE] [--server NAME] [--allow-tool MOUNTED_NAME]... -- <cmd> [args...]
func cmdMCP(args []string) int {
	usage := "usage: diel mcp proxy [--catalog FILE] [--server NAME] [--allow-tool MOUNTED_NAME]... -- <cmd> [args...]"
	if len(args) == 0 || args[0] != "proxy" {
		fmt.Fprintln(os.Stderr, usage)
		return 2
	}
	rest := args[1:]
	var catalogFile, server, realCmd string
	var realArgs, allowTools []string
	for i := 0; i < len(rest); i++ {
		switch rest[i] {
		case "--catalog", "--server", "--allow-tool":
			if i+1 >= len(rest) || rest[i+1] == "--" {
				fmt.Fprintf(os.Stderr, "mcp proxy: %s needs a value\n", rest[i])
				fmt.Fprintln(os.Stderr, usage)
				return 2
			}
			i++
			switch rest[i-1] {
			case "--catalog":
				catalogFile = rest[i]
			case "--server":
				server = rest[i]
			default:
				allowTools = append(allowTools, rest[i])
			}
		case "--":
			if i+1 < len(rest) {
				realCmd = rest[i+1]
				realArgs = rest[i+2:]
			}
			i = len(rest)
		default:
			fmt.Fprintf(os.Stderr, "mcp proxy: unexpected argument %s before --\n", rest[i])
			fmt.Fprintln(os.Stderr, usage)
			return 2
		}
	}
	if realCmd == "" || (len(allowTools) > 0 && server == "") {
		fmt.Fprintln(os.Stderr, usage)
		return 2
	}
	var catalog *mcpproxy.Catalog
	if catalogFile != "" {
		c, err := mcpproxy.ReadCatalog(catalogFile)
		if err != nil {
			// Without the catalog the proxy still works, by waiting for the backend.
			fmt.Fprintln(os.Stderr, err)
		}
		catalog = c
	}
	opts := mcpproxy.Options{In: os.Stdin, Out: os.Stdout, Catalog: catalog, Server: server, AllowTools: allowTools}
	// A signal ends the backend's whole process tree, not just this proxy.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	if err := mcpproxy.RunProxy(ctx, opts, realCmd, realArgs); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}

// cmdComputerUse manages the local-only computer-use guardrails (§8): the
// emergency stop and the action log.
func cmdComputerUse(args []string) int {
	sub := "status"
	if len(args) > 0 {
		sub = args[0]
	}
	// proxy runs as an MCP server omp launches from its own working directory, so
	// it loads its policy from an explicit --workspace, not the cwd loadCfg uses.
	if sub == "proxy" {
		return cmdComputerUseProxy(args[1:])
	}
	cfg, err := loadCfg()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	switch sub {
	case "status":
		fmt.Printf("enabled: %v\n", cfg.ComputerUse.Enabled)
		fmt.Printf("profile: %s\n", empty(cfg.ComputerUse.ProfileDir))
		fmt.Printf("allow domains: %s\n", empty(strings.Join(cfg.ComputerUse.AllowDomains, ", ")))
		fmt.Printf("backend: %s\n", computeruse.EffectiveBackend(cfg.ComputerUse, "local"))
		fmt.Printf("confirm actions: %s\n", strings.Join(computeruse.ConfirmActions(cfg.ComputerUse), ", "))
		fmt.Printf("confirm channel: %s\n", confirmChannelLabel(cfg.ComputerUse))
		fmt.Printf("emergency stop: %v\n", computeruse.Stopped(cfg.WorkspaceDir))
		if err := computeruse.Preflight(cfg.ComputerUse, cfg.WorkspaceDir, "local"); err != nil {
			fmt.Printf("preflight: %v\n", err)
		} else {
			fmt.Println("preflight: runnable")
		}
		return 0
	case "stop":
		if err := computeruse.Stop(cfg.WorkspaceDir); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		fmt.Println("computer-use emergency stop engaged")
		return 0
	case "resume":
		if err := computeruse.Resume(cfg.WorkspaceDir); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		fmt.Println("computer-use emergency stop cleared")
		return 0
	case "log":
		raw, err := os.ReadFile(computeruse.LogPath(cfg.WorkspaceDir))
		if err != nil {
			if os.IsNotExist(err) {
				fmt.Println("no computer-use actions logged")
				return 0
			}
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		fmt.Print(string(raw))
		return 0
	default:
		fmt.Fprintln(os.Stderr, "usage: diel computer-use status|stop|resume|log")
		return 2
	}
}

// confirmChannelLabel describes where an unattended confirm goes.
func confirmChannelLabel(cu config.ComputerUse) string {
	if strings.TrimSpace(cu.ConfirmChannel) == "telegram" {
		return "telegram (" + cu.ConfirmTimeout().String() + ", then deny)"
	}
	return "terminal only (unattended confirms are denied)"
}

// cmdComputerUseProxy runs the MCP interceptor (§8) omp launches in place of a
// computer-use backend's own MCP server. It loads its policy from an explicit
// --workspace (omp launches MCP servers from its own working directory, so the
// cwd is not the run workspace). Usage:
//
//	diel computer-use proxy --workspace DIR [--run ID] [--log FILE] [--interactive]
//	    [--catalog FILE] [--server NAME] [--allow-tool MOUNTED_NAME]...
//	    [--confirm-dir DIR] [--confirm-timeout DURATION] [--config-dir DIR] [--key-file FILE] -- <cmd> [args...]
//
// --key-file names the run's interceptor key, which the proxy reads and
// removes at start (see computeruse.ReadKeyFile).
func cmdComputerUseProxy(rest []string) int {
	var runID, workspace, logFile, catalogFile, server, confirmDir, configDir, keyFile, realCmd string
	confirmTimeout := config.ComputerUse{}.ConfirmTimeout()
	var realArgs, allowTools []string
	interactive := false
	strs := map[string]*string{
		"--run": &runID, "--workspace": &workspace, "--log": &logFile,
		"--catalog": &catalogFile, "--server": &server, "--confirm-dir": &confirmDir,
		"--config-dir": &configDir, "--key-file": &keyFile,
	}
	for i := 0; i < len(rest); i++ {
		flag := rest[i]
		switch flag {
		case "--interactive":
			interactive = true
			continue
		case "--":
			if i+1 < len(rest) {
				realCmd = rest[i+1]
				realArgs = rest[i+2:]
			}
			i = len(rest)
			continue
		}
		dst, known := strs[flag]
		if !known && flag != "--allow-tool" && flag != "--confirm-timeout" {
			fmt.Fprintf(os.Stderr, "computer-use proxy: unknown flag %s\n", flag)
			return 2
		}
		if i+1 >= len(rest) || rest[i+1] == "--" {
			fmt.Fprintf(os.Stderr, "computer-use proxy: %s needs a value\n", flag)
			return 2
		}
		i++
		switch flag {
		case "--allow-tool":
			allowTools = append(allowTools, rest[i])
		case "--confirm-timeout":
			d, err := time.ParseDuration(rest[i])
			if err != nil || d <= 0 {
				fmt.Fprintln(os.Stderr, "computer-use proxy: --confirm-timeout needs a positive duration like 10m")
				return 2
			}
			confirmTimeout = d
		default:
			*dst = rest[i]
		}
	}
	if realCmd == "" || workspace == "" || (len(allowTools) > 0 && server == "") {
		fmt.Fprintln(os.Stderr, "usage: diel computer-use proxy --workspace DIR [--run ID] [--log FILE] [--interactive] [--catalog FILE] [--server NAME] [--allow-tool MOUNTED_NAME]... [--confirm-dir DIR] [--confirm-timeout DURATION] [--config-dir DIR] [--key-file FILE] -- <cmd> [args...]")
		return 2
	}
	var key []byte
	if keyFile != "" {
		k, err := computeruse.ReadKeyFile(keyFile)
		if err != nil {
			// Started again after the key was taken, or never given one: refuse
			// rather than run with confirms and the log unsealed.
			fmt.Fprintln(os.Stderr, "computer-use proxy:", err)
			return 1
		}
		key = k
	}
	var catalog *mcpproxy.Catalog
	if catalogFile != "" {
		c, err := mcpproxy.ReadCatalog(catalogFile)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		catalog = c
	}
	cfg, err := config.Load(filepath.Join(workspace, "diel.toml"))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	// A signal ends the backend's whole process tree (the browser with it),
	// not just this proxy.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	if err := computeruse.RunProxy(ctx, cfg, computeruse.ProxyOptions{
		RunID:          runID,
		Interactive:    interactive,
		LogFile:        logFile,
		Catalog:        catalog,
		Server:         server,
		AllowTools:     allowTools,
		ConfirmDir:     confirmDir,
		ConfirmTimeout: confirmTimeout,
		ConfigDir:      configDir,
		Key:            key,
		In:             os.Stdin,
		Out:            os.Stdout,
	}, realCmd, realArgs, nil); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}

// cmdWake shows the self-scheduled next wake (Phase B groundwork). `wake now`
// clears it, so the next `heartbeat tick` (by hand or the daemon's) runs.
func cmdWake(args []string) int {
	usage := "usage: diel wake [now|set <duration|HH:MM> [reason]]"
	if len(args) > 0 && args[0] != "now" && args[0] != "set" || len(args) > 1 && args[0] == "now" || len(args) == 1 && args[0] == "set" {
		fmt.Fprintln(os.Stderr, usage)
		return 2
	}
	var requested time.Time
	if len(args) > 1 {
		var err error
		requested, err = parseWakeTarget(args[1], time.Now())
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 2
		}
	}
	cfg, err := loadCfg()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if len(args) > 1 {
		reason := strings.Join(args[2:], " ")
		if reason == "" {
			reason = "set by operator"
		}
		return underRunLock(cfg.WorkspaceDir, "wake", 1, func() int {
			at, err := heartbeat.Schedule(cfg.WorkspaceDir, requested, time.Now(), heartbeat.WakeFloor, reason)
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				return 1
			}
			fmt.Println("wake set for " + at.Format(time.RFC3339))
			return 0
		})
	}
	if len(args) > 0 {
		// next-wake.json is under memory/, so the write holds the run lock.
		return underRunLock(cfg.WorkspaceDir, "wake", 1, func() int {
			if err := heartbeat.WakeNow(cfg.WorkspaceDir); err != nil {
				fmt.Fprintln(os.Stderr, err)
				return 1
			}
			if off := cfg.HeartbeatOff(); off != "" {
				fmt.Printf("wake cleared, but no tick runs: %s\n", off)
				return 0
			}
			fmt.Println("wake cleared; the next heartbeat tick runs (diel heartbeat tick, or the daemon's next run-due)")
			return 0
		})
	}
	nw, ok, err := heartbeat.Next(cfg.WorkspaceDir)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if !ok {
		fmt.Println("no wake scheduled")
		return 0
	}
	fmt.Println(nw.String())
	if off := cfg.HeartbeatOff(); off != "" {
		fmt.Println("due now: no, " + off)
		return 0
	}
	due, _ := heartbeat.Due(cfg.WorkspaceDir, time.Now())
	fmt.Printf("due now: %v\n", due)
	return 0
}

func parseWakeTarget(s string, now time.Time) (time.Time, error) {
	if d, err := time.ParseDuration(s); err == nil {
		if d <= 0 {
			return time.Time{}, fmt.Errorf("wake: duration must be positive, got %s", s)
		}
		return now.Add(d), nil
	}
	hm, err := time.ParseInLocation("15:04", s, now.Location())
	if err != nil {
		return time.Time{}, fmt.Errorf("wake: %q is neither a duration (45m) nor a time (HH:MM)", s)
	}
	at := time.Date(now.Year(), now.Month(), now.Day(), hm.Hour(), hm.Minute(), 0, 0, now.Location())
	if !at.After(now) {
		at = at.AddDate(0, 0, 1)
	}
	return at, nil
}

// runHeartbeatTick performs one loop iteration inside a run-due cycle, after the
// due skills so the monolith sees this cycle's runs. It reuses the run lock the
// caller already holds and is a no-op unless the loop is enabled. It reports a
// tick failure but does not fail run-due over it: a bad tick must not stall
// scheduled work.
func runHeartbeatTick(cfg *config.File) {
	if !cfg.Heartbeat.Enabled {
		return
	}
	if off := cfg.HeartbeatOff(); off != "" {
		fmt.Fprintln(os.Stderr, off)
		return
	}
	// The self-directed loop rides the local daemon only, never the scheduled
	// Actions path (§17): on the 5-minute Actions cycle each tick is a paid,
	// laggy dispatch. A run-due triggered by the Actions cron does not tick.
	if runner.Executor() != "local" {
		return
	}
	tc, deps := runner.HeartbeatWiring(cfg)
	out, err := heartbeat.Tick(context.Background(), cfg.WorkspaceDir, tc, deps)
	if err != nil {
		fmt.Fprintf(os.Stderr, "heartbeat tick: %v\n", err)
		return
	}
	if out.Ran {
		if out.RunFailure != "" {
			fmt.Fprintf(os.Stderr, "heartbeat: tick skipped - %s; next wake %s\n",
				out.RunFailure, out.NextWake.Format(time.RFC3339))
			return
		}
		fmt.Fprintf(os.Stderr, "heartbeat: %s [%s] (%s); next wake %s\n",
			out.Decision.Function, tickScoreLine(out.Score), out.Action, out.NextWake.Format(time.RFC3339))
	}
}

// cmdHeartbeat runs one iteration of the self-directed loop (§17): if the
// self-scheduled wake has arrived it runs the heartbeat skill, carries out the
// one function the run chose (act / share / think / learn / recall / goals /
// idle), and schedules the next wake. Meant to be invoked by the local daemon,
// never the scheduled Actions path.
func cmdHeartbeat(args []string) int {
	sub := "tick"
	if len(args) > 0 {
		sub = args[0]
	}
	if sub != "tick" {
		fmt.Fprintln(os.Stderr, "usage: diel heartbeat tick")
		return 2
	}
	cfg, err := loadCfg()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if off := cfg.HeartbeatOff(); off != "" {
		fmt.Println(off)
		return 0
	}

	lockToken, release, ok, err := runner.AcquireRunLockToken(cfg.WorkspaceDir, time.Now())
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if !ok {
		fmt.Fprintln(os.Stderr, "heartbeat: "+lockBusyMessage(cfg.WorkspaceDir))
		return 1
	}
	defer release()
	defer runner.StartLockRenewal(cfg.WorkspaceDir, lockToken)()

	tc, deps := runner.HeartbeatWiring(cfg)
	out, err := heartbeat.Tick(context.Background(), cfg.WorkspaceDir, tc, deps)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if !out.Ran {
		if out.Action != "" {
			fmt.Println(out.Action)
		} else if nw, ok, _ := heartbeat.Next(cfg.WorkspaceDir); ok {
			fmt.Printf("not due; %s\n", nw.String())
		} else {
			fmt.Println("not due")
		}
		return 0
	}
	if out.RunFailure != "" {
		fmt.Printf("heartbeat: tick skipped - %s\n", out.RunFailure)
		fmt.Printf("next wake: %s\n", out.NextWake.Format(time.RFC3339))
		return 0
	}

	fmt.Printf("decision: %s\n", out.Decision.Function)
	if out.ParseErr != nil {
		fmt.Printf("  backstop: %v\n", out.ParseErr)
	}
	if w := strings.TrimSpace(out.Decision.Why); w != "" {
		fmt.Printf("why: %s\n", w)
	}
	fmt.Printf("did: %s\n", out.Action)
	fmt.Printf("idle-honesty: %s\n", tickScoreLine(out.Score))
	fmt.Printf("next wake: %s\n", out.NextWake.Format(time.RFC3339))
	return 0
}

// tickScoreLine renders the idle-honesty judgment (§17) for the CLI.
func tickScoreLine(s heartbeat.TickScore) string {
	if s.Honest {
		return s.Kind + " (honest)"
	}
	return s.Kind + " (" + strings.Join(s.Flags, "; ") + ")"
}

// cmdWatchdog is the out-of-process reliability backstop (E11). Run it from a
// separate scheduler than the run loop so it can act when a run is wedged.
func cmdWatchdog() int {
	cfg, err := loadCfg()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	res, err := runner.Watchdog(cfg.WorkspaceDir, time.Now(), 0)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	fmt.Printf("watchdog: %s (%s)\n", res.Action, res.Detail)
	return 0
}

func cmdReconcile(args []string) int {
	opts := runner.Options{}
	for _, a := range args {
		if a != "--no-git" {
			fmt.Fprintf(os.Stderr, "unknown flag %s\nusage: diel reconcile [--no-git]\n", a)
			return 2
		}
		opts.NoGit = true
	}
	cfg, err := loadCfg()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	// Maintain marks runs past the stuck window partial and can re-dispatch
	// lost ones, so it must never overlap a live run (it would mark that run
	// partial, or re-run its skill beside it). Busy is a skip, like run-due's:
	// the next tick reconciles.
	return underRunLock(cfg.WorkspaceDir, "reconcile", 0, func() int {
		ctx, stop := interruptible()
		defer stop()
		before, _ := gitpub.Git{}.HeadSHA(cfg.WorkspaceDir)
		stuck, partial, retried, delivered, err := runner.Maintain(ctx, cfg, opts, runner.Defaults())
		if ctx.Err() != nil {
			return exitInterrupted
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		fmt.Printf("stuck=%d partial=%d retried=%d outbox_delivered=%d\n", stuck, partial, retried, delivered)
		// The reconcile commit goes to origin like a tick's, only when
		// reconcile committed something (off Actions, where the workflow's
		// sync step pushes). The reconcile itself succeeded, so a failed push
		// is a warning: the commit stays local until the next sync or tick.
		if !opts.NoGit {
			if n, err := runner.PushCommitted(ctx, cfg, runner.Defaults(), before); err != nil {
				fmt.Fprintf(os.Stderr, "reconcile: committed, not pushed (diel sync pushes it): %v\n", err)
			} else if n > 0 {
				fmt.Fprintf(os.Stderr, "reconcile: pushed %s to origin\n", aheadNote(n))
			}
		}
		return 0
	})
}

func cmdResume(args []string) int {
	if len(args) < 1 || strings.HasPrefix(args[0], "-") {
		fmt.Fprintln(os.Stderr, "usage: diel resume <run-id> [--force] [--timeout 90m] [--confirm] [--no-git] [--no-score] [--no-notify] [--json]")
		fmt.Fprintln(os.Stderr, "resume works only where the run ran: checkpoints live in the gitignored .diel/, so an Actions runner starts without them")
		fmt.Fprintln(os.Stderr, "--confirm is needed when the run had a var, a parent or a handoff, since the run could have rewritten them; the resume shows what it would restore")
		fmt.Fprintln(os.Stderr, "a resumed run that fails can itself be resumed only if it recorded its own checkpoint")
		return 2
	}
	runID := args[0]
	opts := runner.Options{}
	asJSON, force := false, false
	for i := 1; i < len(args); i++ {
		switch args[i] {
		case "--json":
			asJSON = true
		case "--force":
			force = true
		case "--no-git":
			opts.NoGit = true
		case "--no-score":
			opts.NoScore = true
		case "--no-notify":
			opts.NoNotify = true
		case "--confirm":
			opts.Confirm = true
		case "--timeout":
			if i+1 >= len(args) {
				fmt.Fprintln(os.Stderr, "--timeout needs a duration (e.g. 90m, 10h)")
				return 2
			}
			i++
			d, err := runner.ParseRunTimeout(args[i])
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				return 2
			}
			opts.Timeout = d
		default:
			if !strings.HasPrefix(args[i], "-") {
				fmt.Fprintf(os.Stderr, "unexpected argument %s\n", args[i])
				return 2
			}
			fmt.Fprintf(os.Stderr, "unknown flag %s\n", args[i])
			return 2
		}
	}
	cfg, err := loadCfg()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return underRunLock(cfg.WorkspaceDir, "resume", 1, func() int {
		ctx, stop := interruptible()
		defer stop()
		prior, err := ledger.New(cfg.WorkspaceDir).Resolve(runID)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		rec, err := runner.Resume(ctx, cfg, prior.ID, force, opts, runner.Defaults())
		if rec != nil {
			writeRunResult(os.Stdout, cfg.WorkspaceDir, rec, asJSON, stdoutIsTerminal())
		}
		if ctx.Err() != nil {
			return exitInterrupted
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		if skillFailed(rec) {
			return 1
		}
		return 0
	})
}

// underRunLock runs body under the workspace run lock, renewed while it runs,
// the way run and run-due hold it. A run in flight snapshots the whole
// workspace and at its end reverts every change outside its skill's scope
// (runner.Run's scope revert), so a ledger, memory, diel.toml or pack write
// made meanwhile would be silently undone. When another run holds the lock,
// body does not run: busyCode 0 reports a skip on stdout (maintenance the
// next tick redoes, as run-due skips a tick), anything else reports on stderr
// that the operator's action was not applied.
func underRunLock(workspace, cmd string, busyCode int, body func() int) int {
	lockToken, release, ok, err := runner.AcquireRunLockToken(workspace, time.Now())
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if !ok {
		if busyCode == 0 {
			fmt.Printf("%s: another run active on this workspace, skipping\n", cmd)
		} else {
			fmt.Fprintf(os.Stderr, "%s: another run active on this workspace, not applied; retry when it settles\n", cmd)
		}
		return busyCode
	}
	defer release()
	defer runner.StartLockRenewal(workspace, lockToken)()
	return body()
}

func cmdOutbox(args []string) int {
	cfg, err := loadCfg()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	sub := "list"
	if len(args) > 0 {
		sub = args[0]
	}
	switch sub {
	case "list":
		pending, err := channels.ListOutbox(cfg.WorkspaceDir)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		dead, err := channels.ListDead(cfg.WorkspaceDir)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		if len(pending) == 0 && len(dead) == 0 {
			fmt.Println("outbox empty")
			return 0
		}
		// The full id: `outbox retry` takes it verbatim, and a heartbeat share
		// (<run>-share) differs from its run's own item only at the end.
		w := len("RUN")
		for _, it := range append(append([]channels.OutboxItem{}, pending...), dead...) {
			w = max(w, len(it.RunID))
		}
		// EXECUTOR is the machine that drains the item: each retries only the
		// messages it queued.
		owner, _ := due.Owner(cfg)
		fmt.Printf("%-*s %-16s %-8s %-8s %-8s %s\n", w, "RUN", "SKILL", "STATE", "EXECUTOR", "ATTEMPTS", "LAST_ERROR")
		for _, it := range pending {
			fmt.Printf("%-*s %-16s %-8s %-8s %-8d %s\n", w, it.RunID, it.Skill, "pending", outboxDrainer(it, owner), it.Attempts, it.LastErr)
		}
		for _, it := range dead {
			fmt.Printf("%-*s %-16s %-8s %-8s %-8d %s\n", w, it.RunID, it.Skill, "dead", outboxDrainer(it, owner), it.Attempts, it.LastErr)
		}
		return 0
	case "retry":
		// The outbox lives under memory/, so the move holds the run lock like
		// every other workspace write.
		return underRunLock(cfg.WorkspaceDir, "outbox", 1, func() int {
			dead, err := channels.ListDead(cfg.WorkspaceDir)
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				return 1
			}
			// A requeue stamps an unstamped item with this executor.
			owner := ledger.CurrentExecutor()
			before, _ := gitpub.Git{}.HeadSHA(cfg.WorkspaceDir)
			if len(args) > 1 {
				if err := channels.RetryDead(cfg.WorkspaceDir, args[1]); os.IsNotExist(err) {
					fmt.Fprintf(os.Stderr, "no dead-lettered item for run %s (list them: diel outbox list)\n", args[1])
					return 1
				} else if err != nil {
					fmt.Fprintln(os.Stderr, err)
					return 1
				}
				for _, it := range dead {
					if it.RunID == args[1] {
						fmt.Printf("requeued %s; %s\n", args[1], outboxRetryHint(outboxDrainer(it, owner)))
					}
				}
				return publishRequeue(cfg, before)
			}
			if len(dead) == 0 {
				fmt.Println("no dead-lettered items")
				return 0
			}
			byDrainer := map[string]int{}
			for _, it := range dead {
				if err := channels.RetryDead(cfg.WorkspaceDir, it.RunID); err == nil {
					byDrainer[outboxDrainer(it, owner)]++
				}
			}
			for _, ex := range []string{ledger.CurrentExecutor(), "actions", "local"} {
				if n := byDrainer[ex]; n > 0 {
					fmt.Printf("requeued %d item(s); %s\n", n, outboxRetryHint(ex))
					delete(byDrainer, ex)
				}
			}
			return publishRequeue(cfg, before)
		})
	default:
		fmt.Fprintln(os.Stderr, "usage: diel outbox list|retry [run-id]")
		return 2
	}
}

// outboxDrainer is the executor that delivers an outbox item (see
// channels.OutboxItem.DrainsOn): the one that queued it, or the schedule
// owner for an item from before items were stamped.
func outboxDrainer(it channels.OutboxItem, owner string) string {
	if it.Executor != "" {
		return it.Executor
	}
	return owner
}

// outboxRetryHint says where a requeued item drained by executor ex is sent
// from: each machine delivers only the messages it queued.
func outboxRetryHint(ex string) string {
	if ex == ledger.CurrentExecutor() {
		return "the next run-due or reconcile here retries delivery"
	}
	if ex == "actions" {
		return "it was queued on Actions, so the next Actions tick sends it once the requeue is on origin (this retry commits and pushes it); a reconcile here does not send it"
	}
	return fmt.Sprintf("it was queued on %s, so it is retried there after it pulls (this retry commits and pushes the requeue), not here", ex)
}

// publishRequeue is runner.PublishRequeue for `outbox retry`. A push failure
// exits 1: until the requeue is on origin, another executor never retries it.
func publishRequeue(cfg *config.File, before string) int {
	n, err := runner.PublishRequeue(context.Background(), cfg, runner.Defaults(), before)
	if err != nil {
		fmt.Fprintf(os.Stderr, "outbox: %v\n", err)
		return 1
	}
	if n > 0 {
		fmt.Printf("pushed %s to origin\n", aheadNote(n))
	}
	return 0
}

// aheadNote names what a push after a command's own commit sent: every commit
// ahead of origin, which can include earlier unpushed ones.
func aheadNote(n int) string {
	if n == 1 {
		return "1 commit"
	}
	return fmt.Sprintf("%d commits (every commit ahead of origin, earlier unpushed ones included)", n)
}

func cmdDue(args []string) int {
	namesOnly := false
	for _, arg := range args {
		if arg != "--names" {
			fmt.Fprintln(os.Stderr, "usage: diel due [--names]")
			return 2
		}
		namesOnly = true
	}
	cfg, err := loadCfg()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	now := time.Now().UTC()
	items, err := dueItems(cfg, now)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	warnBadTriggers(os.Stderr, cfg, "due")
	if namesOnly {
		for _, item := range items {
			fmt.Println(item.Name)
		}
		return 0
	}
	if len(items) == 0 {
		fmt.Println("no skills due")
	} else {
		printDueItems(os.Stdout, items, now)
	}
	printCircuitPaused(os.Stdout, circuitPaused(cfg, now))
	if line, owns := ownerLine(cfg); !owns {
		fmt.Println(line)
	}
	return 0
}

// ownerLine says which executor owns scheduled work (due.Owner) and whether
// this one does.
func ownerLine(cfg *config.File) (string, bool) {
	owner, why := due.Owner(cfg)
	exec := runner.Executor()
	if owner == exec {
		return fmt.Sprintf("scheduler owner: %s (%s), this machine", owner, why), true
	}
	return fmt.Sprintf("scheduler owner: %s (%s); this machine (%s) schedules only runtime = %q skills", owner, why, exec, exec), false
}

func dueNames(cfg *config.File) ([]string, error) {
	list, err := skill.List(cfg.WorkspaceDir, cfg)
	if err != nil {
		return nil, err
	}
	st, err := ledger.New(cfg.WorkspaceDir).LoadCron()
	if err != nil {
		return nil, err
	}
	return due.Skills(cfg, list, st, time.Now().UTC())
}

func dueItems(cfg *config.File, now time.Time) ([]due.Item, error) {
	list, err := skill.List(cfg.WorkspaceDir, cfg)
	if err != nil {
		return nil, err
	}
	st, err := ledger.New(cfg.WorkspaceDir).LoadCron()
	if err != nil {
		return nil, err
	}
	return due.Items(cfg, list, st, now)
}

func printDueItems(w io.Writer, items []due.Item, now time.Time) {
	tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "SKILL\tSLOT\tLATE\tREASON\tPOLICY")
	for _, item := range items {
		slot := "-"
		late := "-"
		if item.Slot != nil {
			slot = item.Slot.UTC().Format("2006-01-02T15:04Z")
			late = formatLateness(now.Sub(*item.Slot))
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", item.Name, slot, late, item.Reason, item.Policy)
	}
	_ = tw.Flush()
}

func formatLateness(d time.Duration) string {
	if d < time.Minute {
		return "<1m"
	}
	s := strings.TrimSuffix(d.Truncate(time.Minute).String(), "0s")
	if strings.HasSuffix(s, "h0m") {
		s = strings.TrimSuffix(s, "0m")
	}
	return s
}

// exitInterrupted is the exit code of a run stopped by Ctrl-C or SIGTERM, the
// shell's convention for a SIGINT'd command.
const exitInterrupted = 130

// interruptible returns the context a run executes under. The first Ctrl-C or
// SIGTERM cancels it, which kills omp's whole process tree, omp and the tool
// commands it started (omp runs in its own group, so a terminal's Ctrl-C never
// reaches it), and lets the run take its scope snapshot and record itself
// before exiting. After that first signal the default handling is back, so a
// second one exits at once. Not on Actions: a cancelled job sends SIGINT, then
// SIGTERM about 7.5s later, then a kill, and that SIGTERM must not cut off the
// local commit the stopped run is still making.
func interruptible() (context.Context, context.CancelFunc) {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	go func() {
		<-ctx.Done()
		if os.Getenv("GITHUB_ACTIONS") != "true" {
			stop()
		}
	}()
	return ctx, stop
}

// runSkills runs each named skill in order, printing each record, and returns 1
// if any skill failed or errored (0 otherwise). label distinguishes the
// progress line written to stderr (e.g. "due", "event").
func runSkills(ctx context.Context, cfg *config.File, names []string, opts runner.Options, deps runner.Deps, label string) int {
	code, _ := runSkillRecords(ctx, cfg, names, opts, deps, label)
	return code
}

// runSkillRecords is runSkills that also returns the record of each skill it
// started or deferred, in order. A skill left unstarted by an interrupt has no
// record, and neither has a run that failed before it made one, so a caller
// can tell from the count alone that not every skill ran.
func runSkillRecords(ctx context.Context, cfg *config.File, names []string, opts runner.Options, deps runner.Deps, label string) (int, []*ledger.Record) {
	code := 0
	started := 0
	var recs []*ledger.Record
	for _, name := range names {
		if ctx.Err() != nil {
			fmt.Fprintf(os.Stderr, "interrupted; not starting %s skill %s\n", label, name)
			code = exitInterrupted
			continue
		}
		// On Actions the job has a deadline (runner.JobDeadlineEnv): a skill
		// that would run past it waits for the next tick instead.
		if why := runner.TickBudget(cfg, name, started, time.Now()); why != "" {
			fmt.Fprintf(os.Stderr, "not starting %s skill %s: %s\n", label, name, why)
			rec, err := runner.DeferForBudget(cfg, opts, deps, name, why)
			if rec != nil {
				printRecord(rec)
				recs = append(recs, rec)
			}
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
			}
			continue
		}
		started++
		opts.Skill = name
		fmt.Fprintf(os.Stderr, "running %s skill %s\n", label, name)
		rec, err := runner.Run(ctx, cfg, opts, deps)
		if rec != nil {
			printRecord(rec)
			recs = append(recs, rec)
		}
		if skillFailed(rec) {
			code = 1
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			code = 1
		}
		if ctx.Err() == nil && followUpFailed(os.Stderr, rec) {
			code = 1
		}
	}
	return code, recs
}

// printTickSummary prints what delivered the scheduler's ticks over the last
// three days, from the Actions run list in an Actions job and from this
// machine's local record otherwise. A failed read is reported, never fatal.
func printTickSummary(workspace string) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	ticks, live, err := tickwatch.History(ctx, gitpub.Git{}, workspace)
	if err != nil {
		fmt.Fprintf(os.Stderr, "tick history: %v\n", err)
		return
	}
	if sum := tickwatch.Summarize(ticks, time.Now(), tickwatch.SummaryWindow); sum.Count > 0 {
		fmt.Printf("ticks, last 3 days (%s): %s\n", tickwatch.Origin(live), sum.Line())
	}
}

func cmdStatus(args []string) int {
	cfg, err := loadCfg()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	store := ledger.New(cfg.WorkspaceDir)
	if len(args) > 0 {
		rec, err := store.Resolve(args[0])
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		printRecord(rec)
		return 0
	}
	list, bad, err := store.ListWithErrors()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if w := store.BadRecordsWarning(bad); w != "" {
		defer fmt.Println("warning: " + w)
	}
	printTickSummary(cfg.WorkspaceDir)
	line, _ := ownerLine(cfg)
	fmt.Println(line)
	if s, ok := daemon.LoadWorkspaceSync(cfg.WorkspaceDir); ok {
		if p := s.Problem(); p != "" {
			fmt.Println("warning: " + p)
		}
	}
	// What otherwise reaches only a notification channel: Actions commits
	// that would not apply, and notifications that gave up.
	for _, w := range doctor.SyncStateBrief(cfg.WorkspaceDir, time.Now()) {
		fmt.Println("warning: " + w)
	}
	for _, w := range configtrust.HeldBrief(cfg.WorkspaceDir) {
		fmt.Println("warning: " + w)
	}
	if len(list) == 0 {
		fmt.Println("no runs")
		return 0
	}
	if len(list) > 20 {
		list = list[:20]
	}
	// The full id: trace, logs, react and the rest take it as printed (a
	// unique prefix works too), and a long skill name pushes the hash past
	// any fixed width.
	idW, nameW := len("RUN"), 16
	for _, r := range list {
		idW = max(idW, len(r.ID))
		nameW = max(nameW, len(r.Skill))
	}
	fmt.Printf("%-*s %-*s %-12s %-8s %-8s %-10s %-10s\n", idW, "RUN", nameW, "SKILL", "STATUS", "OK", "SCOPE", "PUBLISH", "NOTIFY")
	for _, r := range list {
		ok := yn(r.SkillSuccess)
		if ledger.NotStarted(r) {
			ok = "-"
		}
		fmt.Printf("%-*s %-*s %-12s %-8s %-8s %-10s %-10s\n",
			idW, r.ID, nameW, r.Skill, ledger.DisplayStatus(r), ok, yn(r.ScopeOK), r.Publish, r.Notify)
		if ledger.NotStarted(r) {
			fmt.Printf("  why: %s\n", clipLine(r.Error, 160))
		}
	}
	return 0
}

func cmdTrace(args []string) int {
	report := false
	id := ""
	for _, a := range args {
		switch {
		case a == "--report":
			report = true
		case strings.HasPrefix(a, "-"):
			fmt.Fprintf(os.Stderr, "unknown flag %s\n", a)
			return 2
		default:
			id = a
		}
	}
	if id == "" {
		fmt.Fprintln(os.Stderr, "usage: diel trace <run-id> [--report]")
		return 2
	}
	cfg, err := loadCfg()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	store := ledger.New(cfg.WorkspaceDir)
	rec, err := store.Resolve(id)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	recs, err := store.List()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	root, target, err := ledger.BuildTrace(recs, rec.ID)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	fmt.Print(ledger.Format(root, target.ID, report, cfg.WorkspaceDir))
	if hint := runDirHint(cfg.WorkspaceDir, target); hint != "" {
		fmt.Fprintln(os.Stderr, hint)
	}
	return 0
}

func cmdDelegate(args []string) int {
	if len(args) < 1 || strings.HasPrefix(args[0], "-") {
		fmt.Fprintln(os.Stderr, "usage: diel delegate <skill> [--parent <run-id>] [--action run] [--var value] [--handoff json]")
		return 2
	}
	child := args[0]
	parent, action, varStr := "", "run", ""
	var handoff *ledger.Handoff
	args = expandEq(args, "--parent", "--action", "--var", "--handoff")
	for i := 1; i < len(args); i++ {
		switch args[i] {
		case "--parent":
			if i+1 >= len(args) {
				fmt.Fprintln(os.Stderr, "--parent needs a run-id")
				return 2
			}
			i++
			parent = args[i]
		case "--action":
			if i+1 >= len(args) {
				fmt.Fprintln(os.Stderr, "--action needs a value")
				return 2
			}
			i++
			action = args[i]
		case "--var":
			if i+1 >= len(args) {
				fmt.Fprintln(os.Stderr, "--var needs a value")
				return 2
			}
			i++
			varStr = args[i]
		case "--handoff":
			if i+1 >= len(args) {
				fmt.Fprintln(os.Stderr, "--handoff needs a JSON value")
				return 2
			}
			i++
			var err error
			handoff, err = ledger.ParseHandoff([]byte(args[i]))
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				return 2
			}
		default:
			fmt.Fprintf(os.Stderr, "unknown flag %s\n", args[i])
			return 2
		}
	}
	// Inside a run the parent defaults to that run, so the system prompt can
	// name the command without the run id and stay the same across runs. The
	// parent is still checked against the caller below like a named one.
	if parent == "" {
		parent = strings.TrimSpace(os.Getenv(runner.RunIDEnv))
	}
	if parent == "" {
		fmt.Fprintln(os.Stderr, "delegate needs --parent <run-id>")
		return 2
	}
	cfg, err := loadCfg()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	// No run lock here on purpose: a skill calls this from inside its own run,
	// and that parent run already holds the lock. Taking it again would
	// deadlock. That is safe because Delegate only accepts a parent that is in
	// flight (and, inside a run, the very run named by RunIDEnv); an operator
	// calling this with no run in flight is refused by that check.
	rec, err := runner.Delegate(context.Background(), cfg, parent, child, runner.DelegateOptions{
		Action: action, Var: varStr, Handoff: handoff,
		CallerRunID: os.Getenv(runner.RunIDEnv),
	}, runner.Defaults())
	if rec != nil {
		printRecord(rec)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if skillFailed(rec) {
		return 1
	}
	return 0
}

func cmdLogs(args []string) int {
	follow, full, asJSON, id := false, false, false, ""
	for _, a := range args {
		switch {
		case a == "--follow" || a == "-f":
			follow = true
		case a == "--full":
			full = true
		case a == "--json":
			asJSON = true
		case strings.HasPrefix(a, "-"):
			fmt.Fprintf(os.Stderr, "unknown flag %s\n", a)
			return 2
		default:
			id = a
		}
	}
	cfg, err := loadCfg()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	store := ledger.New(cfg.WorkspaceDir)
	var rec *ledger.Record
	if id != "" {
		rec, err = store.Resolve(id)
	} else {
		list, e := store.List()
		err = e
		if err == nil && len(list) > 0 {
			rec = list[0]
		}
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if rec == nil {
		fmt.Println("no runs")
		return 0
	}
	// A run a gate refused never started: its reason is all there is.
	if ledger.NotStarted(rec) && !asJSON {
		fmt.Printf("%s %s: not run\n  %s\n", rec.ID, rec.Skill, rec.Error)
		return 0
	}
	printRecord(rec)
	if rec.ResultPath != "" {
		b, err := os.ReadFile(rec.ResultFile(cfg.WorkspaceDir))
		if err == nil {
			fmt.Println("--- canonical ---")
			fmt.Print(string(b))
		}
	}
	raw := filepath.Join(cfg.WorkspaceDir, ".diel", rec.ID, "omp.jsonl")
	b, err := os.ReadFile(raw)
	if err == nil {
		fmt.Println("--- omp jsonl (tail) ---")
		t := tail(string(b), 40)
		if !full {
			t = clipLines(t, logLineMax)
		}
		fmt.Print(t)
	} else if hint := runDirHint(cfg.WorkspaceDir, rec); hint != "" {
		fmt.Println("--- " + hint + " ---")
	}
	if !follow || !runInFlight(rec) {
		return 0
	}
	if err != nil {
		fmt.Println("--- omp jsonl (tail) ---")
	}
	inFlight := func() bool {
		r, err := store.Load(rec.ID)
		return err == nil && runInFlight(r)
	}
	followFile(raw, int64(len(b)), inFlight, os.Stdout, logsFollowPoll)
	if r, err := store.Load(rec.ID); err == nil {
		fmt.Printf("--- %s %s ---\n", r.ID, r.Status)
	}
	return 0
}

// logLineMax is how much of each omp.jsonl line `logs` shows without --full:
// one event can carry a whole prompt, many KB on one line.
const logLineMax = 300

// clipLines cuts every line of s to n runes, saying how much was left out.
func clipLines(s string, n int) string {
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		if r := []rune(l); len(r) > n {
			lines[i] = string(r[:n]) + fmt.Sprintf(" ... (%d more chars; --full shows all)", len(r)-n)
		}
	}
	return strings.Join(lines, "\n")
}

// logsFollowPoll is how often `logs --follow` checks the trace and the record.
var logsFollowPoll = 500 * time.Millisecond

// runInFlight reports whether a run has not settled yet, so its omp.jsonl can
// still grow.
func runInFlight(r *ledger.Record) bool {
	switch r.Status {
	case ledger.StatusPlanned, ledger.StatusDispatched, ledger.StatusAcknowledged, ledger.StatusRunning:
		return true
	}
	return false
}

// followFile copies what is appended to path after offset to w, whole lines
// only, until inFlight turns false, then copies the rest. omp writes the trace
// as the run goes and rewrites it whole at exit with the same lines, so a file
// that comes back shorter than offset was replaced and is read from where it
// now ends.
func followFile(path string, offset int64, inFlight func() bool, w io.Writer, poll time.Duration) {
	var partial []byte
	read := func(final bool) {
		f, err := os.Open(path)
		if err != nil {
			return
		}
		defer f.Close()
		if st, err := f.Stat(); err == nil && st.Size() < offset {
			offset, partial = st.Size(), nil
		}
		b, err := io.ReadAll(io.NewSectionReader(f, offset, 1<<62))
		if err != nil {
			return
		}
		offset += int64(len(b))
		partial = append(partial, b...)
		if final {
			_, _ = w.Write(partial)
			partial = nil
			return
		}
		if i := bytes.LastIndexByte(partial, '\n'); i >= 0 {
			_, _ = w.Write(partial[:i+1])
			partial = append([]byte(nil), partial[i+1:]...)
		}
	}
	for inFlight() {
		read(false)
		time.Sleep(poll)
	}
	read(true)
}

func cmdSkills(args []string) int {
	cfg, err := loadCfg()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	list, err := skill.List(cfg.WorkspaceDir, cfg)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	// Size the name and scope columns to the longest value so a long skill
	// name (preference-profile) or scope (shared-memory) does not shift every
	// later column on its row.
	// A skill that does not load (a bad skill.toml, an [skills.<name>] entry
	// with no folder) used to be left out without a word; doctor named it,
	// but `diel skills` is where an operator looks for it.
	problems := skill.LoadProblems(cfg.WorkspaceDir, cfg)
	paused := circuitPaused(cfg, time.Now().UTC())
	nameW, scopeW := 16, 12
	for _, s := range list {
		nameW = max(nameW, len(s.Name))
		scopeW = max(scopeW, len(s.WriteScope))
	}
	for _, p := range problems {
		nameW = max(nameW, len(p.Name))
	}
	fmt.Printf("%-*s %-8s %-16s %-*s %-10s %s\n", nameW, "SKILL", "ON", "SCHEDULE", scopeW, "SCOPE", "MODEL", "TOOLS")
	for _, s := range list {
		on := "no"
		if s.Enabled {
			on = "yes"
			if _, ok := paused[s.Name]; ok {
				on = "paused"
			}
		}
		fmt.Printf("%-*s %-8s %-16s %-*s %-10s %s\n", nameW, s.Name, on, empty(s.Schedule), scopeW, s.WriteScope, s.Model, strings.Join(s.Tools, ","))
	}
	for _, p := range problems {
		fmt.Printf("%-*s %-8s %-16s %-*s %-10s %s\n", nameW, p.Name, "broken", empty(cfg.Skill(p.Name).Schedule), scopeW, "-", "-", "load error: "+p.Err.Error())
	}
	printCircuitPaused(os.Stdout, paused)
	return 0
}

// circuitPaused maps each enabled skill the circuit breaker has paused to the
// time the pause ends. Only `diel circuit status` used to show it, so a
// paused skill read as ON in `diel skills` and simply never came due.
func circuitPaused(cfg *config.File, now time.Time) map[string]time.Time {
	cron, err := ledger.New(cfg.WorkspaceDir).PeekCron()
	if err != nil {
		return nil
	}
	list, _ := skill.List(cfg.WorkspaceDir, cfg)
	out := map[string]time.Time{}
	for _, s := range list {
		if !s.Enabled {
			continue
		}
		if until, open := due.CircuitOpen(cfg, cron[s.Name], now); open {
			out[s.Name] = until
		}
	}
	return out
}

// printCircuitPaused names each paused skill, when it resumes, and the reset.
func printCircuitPaused(w io.Writer, paused map[string]time.Time) {
	names := make([]string, 0, len(paused))
	for name := range paused {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		fmt.Fprintf(w, "%s: paused by the circuit breaker until %s (failed too many times in a row); `diel circuit reset %s` resumes it now\n", name, paused[name].Local().Format("2006-01-02 15:04 MST"), name)
	}
}

func cmdDoctor() int {
	cfg, err := loadCfg()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	findings := doctor.Run(cfg)
	fmt.Print(doctor.Print(findings))
	for _, f := range findings {
		if f.Level == "error" {
			return 1
		}
	}
	return 0
}

func cmdSync() int {
	cfg, err := loadCfg()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	// The pull can bring in files a live run would revert as out-of-scope at its
	// end, so sync waits for the run lock like every other workspace write. Busy
	// exits 1: the Actions publish step reads a non-zero sync as
	// publication-pending and uploads the state artifact, where a quiet exit 0
	// would hide an unpublished run.
	return underRunLock(cfg.WorkspaceDir, "sync", 1, func() int {
		// PushResolving is a quiet no-op without an origin, which printed
		// "synced" for a local-only workspace that has nowhere to sync to.
		if gitpub.OriginURL(cfg.WorkspaceDir) == "" {
			fmt.Println("nothing to sync: this workspace has no git remote named origin")
			return 0
		}
		ctx, stop := interruptible()
		defer stop()
		if err := runner.SyncWorkspace(ctx, cfg, runner.Defaults()); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		fmt.Println("synced")
		return 0
	})
}

// cmdPublish is the Actions publish job: it replays the run job's bundle
// (runner.PublishBundle refuses one that changes a path a tick may not
// publish) and pushes it. The run job's token cannot write, so this job, where
// no skill runs, is where a tick's commits reach origin.
func cmdPublish(args []string) int {
	if len(args) == 1 && args[0] == "--prs" {
		return cmdPublishPRs()
	}
	if len(args) != 1 || strings.HasPrefix(args[0], "-") {
		fmt.Fprintln(os.Stderr, "usage: diel publish <bundle> | diel publish --prs")
		return 2
	}
	cfg, err := loadCfg()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return underRunLock(cfg.WorkspaceDir, "publish", 1, func() int {
		ctx, stop := interruptible()
		defer stop()
		n, err := runner.PublishBundle(ctx, cfg, runner.Defaults(), args[0])
		if n > 0 {
			fmt.Printf("published %d commit(s)\n", n)
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		if n == 0 {
			fmt.Println("published 0 commit(s)")
		}
		return 0
	})
}

// cmdPublishPRs is the Actions prs job, which runs no skill: it opens the pull
// requests the run job staged (runner.OpenStagedPRs), applies the operator's
// Approve/Reject taps to the pull requests this instance opened
// (approvals.PollApprovals), and pushes the records. It exits 1 when a staged
// request was refused or could not be opened, so the job alerts.
func cmdPublishPRs() int {
	cfg, err := loadCfg()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if runner.PublishDeferred() {
		fmt.Fprintf(os.Stderr, "publish --prs: %s=%s is set, so this job cannot push\n", runner.PublishEnv, runner.PublishDefer)
		return 1
	}
	return underRunLock(cfg.WorkspaceDir, "publish", 1, func() int {
		ctx, stop := interruptible()
		defer stop()
		repo := secrets.InstanceRepo(cfg.WorkspaceDir)
		git := gitpub.Git{}
		deps := runner.Defaults()
		code := 0
		n, problems, err := runner.OpenStagedPRs(ctx, cfg, deps, git, repo)
		if n > 0 {
			fmt.Printf("opened %d pull request(s)\n", n)
			if strings.TrimSpace(os.Getenv(runner.ApprovalBotEnv)) == "" {
				fmt.Printf("no %s: review and merge them on GitHub (https://github.com/%s/pulls)\n", runner.ApprovalBotEnv, repo)
			}
		}
		for _, p := range problems {
			fmt.Fprintln(os.Stderr, "publish --prs: "+p)
			code = 1
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			code = 1
		}
		var confirm func(context.Context) error
		if def, derr := git.DefaultBranch(ctx, repo); derr != nil {
			fmt.Fprintf(os.Stderr, "publish --prs: approvals: default branch of %s: %v\n", repo, derr)
			code = 1
		} else {
			applied, c, perr := approvals.PollApprovals(ctx, cfg, repo, def)
			if perr != nil {
				fmt.Fprintf(os.Stderr, "publish --prs: approvals poll: %v\n", perr)
				code = 1
			}
			if applied > 0 {
				fmt.Printf("applied %d decision(s)\n", applied)
			}
			confirm = c
		}
		if ahead, _, aerr := gitpub.AheadBehind(cfg.WorkspaceDir); aerr == nil && ahead > 0 {
			if err := runner.PushWorkspace(ctx, cfg, deps); err != nil {
				fmt.Fprintf(os.Stderr, "publish --prs: push: %v\n", err)
				return 1
			}
		}
		if confirm != nil {
			if err := confirm(ctx); err != nil {
				fmt.Fprintf(os.Stderr, "publish --prs: confirm taps: %v\n", err)
			}
		}
		return code
	})
}

// cmdPull brings the workspace up to origin without pushing anything: the
// pull half of sync, for a laptop clone that should match what the daemon and
// Actions published before the operator runs or reads anything. A conflict is
// settled the way sync settles it (see runner.PullWorkspace). It holds the run
// lock for the same reason sync does.
func cmdPull() int {
	cfg, err := loadCfg()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return underRunLock(cfg.WorkspaceDir, "pull", 1, func() int {
		if gitpub.OriginURL(cfg.WorkspaceDir) == "" {
			fmt.Println("nothing to pull: this workspace has no git remote named origin")
			return 0
		}
		before, _ := (gitpub.Git{}).HeadSHA(cfg.WorkspaceDir)
		ctx, stop := interruptible()
		defer stop()
		if err := runner.PullWorkspace(ctx, cfg, runner.Defaults()); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		after, _ := (gitpub.Git{}).HeadSHA(cfg.WorkspaceDir)
		if before == after {
			fmt.Println("already up to date")
		} else {
			fmt.Println("pulled")
		}
		if ahead, _, err := gitpub.AheadBehind(cfg.WorkspaceDir); err == nil && ahead > 0 {
			fmt.Printf("%d local commit(s) not on origin yet; diel sync pushes them\n", ahead)
		}
		return 0
	})
}

// cmdSource shows or changes the repo the generated Actions workflow builds
// diel from. With no args (or "show") it reports the current source; "set"
// points it at a separate "owner/repo" (so a state-only workspace can build on
// Actions); "clear" reverts to building from this repo.
func cmdSource(args []string) int {
	cfg, err := loadCfg()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if len(args) == 0 || args[0] == "show" {
		repo := strings.TrimSpace(cfg.Actions.SourceRepo)
		if repo == "" {
			fmt.Println("source: this repo (diel source co-located with the workspace)")
		} else {
			ref := strings.TrimSpace(cfg.Actions.SourceRef)
			if ref == "" {
				ref = "(default branch)"
			}
			fmt.Printf("source: %s  ref %s\n", repo, ref)
		}
		if msg := update.PinMismatch(cfg.WorkspaceDir, cfg); msg != "" {
			fmt.Println("warning: " + msg)
		}
		return 0
	}
	switch args[0] {
	case "set":
		if len(args) < 2 || strings.HasPrefix(args[1], "-") {
			fmt.Fprintln(os.Stderr, "usage: diel source set <owner/repo> [--ref <ref>]")
			return 2
		}
		repo := args[1]
		ref := ""
		for i := 2; i < len(args); i++ {
			if args[i] != "--ref" {
				fmt.Fprintf(os.Stderr, "unknown flag %s\n", args[i])
				return 2
			}
			if i+1 >= len(args) || strings.HasPrefix(args[i+1], "-") {
				fmt.Fprintln(os.Stderr, "--ref needs a value")
				return 2
			}
			i++
			ref = args[i]
		}
		// diel.toml is outside an ordinary skill's scope, so a live run would
		// revert the edit: hold the run lock.
		return underRunLock(cfg.WorkspaceDir, "source", 1, func() int {
			if err := setup.SetActionsSource(cfg.WorkspaceDir, repo, ref); err != nil {
				fmt.Fprintln(os.Stderr, err)
				return 1
			}
			if ref != "" {
				fmt.Printf("source set to %s@%s\n", repo, ref)
			} else {
				fmt.Printf("source set to %s\n", repo)
			}
			fmt.Printf("note: if %s is private, the instance repo needs a %s secret: %s. Store it in pass, then run diel secrets push %s --from pass\n", repo, secrets.SourceToken, secrets.SourceHint(repo), secrets.SourceToken)
			printPinNote(cfg.WorkspaceDir)
			return 0
		})
	case "clear":
		return underRunLock(cfg.WorkspaceDir, "source", 1, func() int {
			if err := setup.SetActionsSource(cfg.WorkspaceDir, "", ""); err != nil {
				fmt.Fprintln(os.Stderr, err)
				return 1
			}
			fmt.Println("source cleared - the workflow builds from this repo")
			printPinNote(cfg.WorkspaceDir)
			return 0
		})
	default:
		fmt.Fprintln(os.Stderr, "usage: diel source [show|set <owner/repo> [--ref <ref>]|clear]")
		return 2
	}
}

// printPinNote tells the operator to publish the workflow `source set` just
// re-pinned: Actions builds the workflow's pin, not diel.toml.
func printPinNote(ws string) {
	pin, exists, pinned := setup.WorkflowEnginePin(ws)
	switch {
	case !exists:
	case !pinned:
		fmt.Println("note: this workflow predates the engine pin and still reads diel.toml; run diel update to get the pinned workflow")
	default:
		fmt.Printf("the workflow now builds %s: commit and push diel.toml and %s together\n", pin, scaffold.WorkflowPath(ws))
	}
}

func cmdHealth() int {
	cfg, err := loadCfg()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	// memory/skill-health/ranking.* is written only under the run lock: a run
	// in flight would see the files change and fail its scope check for them.
	// While a run holds the workspace the ranking is shown, not saved.
	_, release, ok, err := runner.AcquireRunLockToken(cfg.WorkspaceDir, time.Now())
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	var rows []health.Row
	if ok {
		defer release()
		rows, err = health.Refresh(cfg.WorkspaceDir)
	} else {
		rows, err = health.Compute(cfg.WorkspaceDir)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	fmt.Print(health.Markdown(rows))
	if !ok {
		fmt.Fprintln(os.Stderr, "health: a run holds this workspace; ranking shown, not saved (the run refreshes it when it ends)")
	}
	return 0
}

func cmdResources() int {
	cfg, err := loadCfg()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	store := ledger.New(cfg.WorkspaceDir)
	recs, err := store.List()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	cron, err := store.LoadCron()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	var skills []registry.SkillRef
	if list, err := skill.List(cfg.WorkspaceDir, cfg); err == nil {
		for _, s := range list {
			if !s.Enabled {
				continue
			}
			skills = append(skills, registry.SkillRef{Name: s.Name, Detail: strings.TrimSpace(s.WriteScope + " " + s.Model)})
		}
	}
	var packs []registry.PackRef
	if lock, err := pack.LoadLock(cfg.WorkspaceDir); err == nil {
		for _, p := range lock.Packs {
			packs = append(packs, registry.PackRef{Name: p.Name, Version: p.Version, Commit: p.Commit, Verified: p.Verified})
		}
	}
	retrievalDocs := 0
	if idx, err := retrieval.Index(retrieval.DefaultRoots(cfg.WorkspaceDir)...); err == nil {
		retrievalDocs = idx.Len()
	}
	autoProvider := ""
	if p := auth.CanonicalProvider(cfg.OMP.Provider); p == "auto" {
		autoProvider = auth.AutoProvider(cfg)
	}
	rs := registry.Build(registry.Inputs{
		Cfg:           cfg,
		Skills:        skills,
		Records:       recs,
		Cron:          cron,
		Packs:         packs,
		LookPath:      exec.LookPath,
		HasCred:       providerCredentialed(cfg),
		AutoProvider:  autoProvider,
		RetrievalDocs: retrievalDocs,
	})
	fmt.Print(registry.Table(rs))
	return 0
}

// cmdRecall searches the workspace's markdown knowledge (memory/, skills/, and
// the root contract files) and prints the most relevant notes for a query. It is
// the operator-facing face of the retrieval slot; a skill uses the same index via
// internal/retrieval. It works even without a full config (falls back to the
// current directory) so it is usable while scaffolding a workspace.
func cmdRecall(args []string) int {
	k := 5
	var terms []string
	for i := 0; i < len(args); i++ {
		if args[i] == "--k" || args[i] == "-k" {
			if i+1 >= len(args) {
				fmt.Fprintln(os.Stderr, "--k needs a value")
				return 2
			}
			i++
			n, err := strconv.Atoi(args[i])
			if err != nil || n <= 0 {
				fmt.Fprintln(os.Stderr, "--k needs a positive integer")
				return 2
			}
			k = n
			continue
		}
		terms = append(terms, args[i])
	}
	query := strings.TrimSpace(strings.Join(terms, " "))
	if query == "" {
		fmt.Fprintln(os.Stderr, "usage: diel recall [--k N] <query>")
		return 2
	}
	ws := "."
	if cfg, err := loadCfg(); err == nil {
		ws = cfg.WorkspaceDir
	}
	idx, err := retrieval.Index(retrieval.DefaultRoots(ws)...)
	if err != nil {
		fmt.Fprintf(os.Stderr, "index: %v\n", err)
		return 1
	}
	hits := idx.Search(query, k)
	if len(hits) == 0 {
		fmt.Printf("no matches for %q across %d indexed docs\n", query, idx.Len())
		return 0
	}
	for _, h := range hits {
		rel := h.Path
		if r, err := filepath.Rel(ws, h.Path); err == nil {
			rel = r
		}
		fmt.Printf("%.2f  %s\n      %s\n      %s\n", h.Score, h.Title, rel, h.Snippet)
	}
	return 0
}

// cmdRank prints the pending candidate work items ordered by RISE (impact points,
// then full total, then recency) - the pre-selection view of what is most worth
// running next. A discovery skill writes candidates under memory/candidates/;
// this reads and orders them without running anything.
func cmdRank(args []string) int {
	n := 0 // 0 = all
	for i := 0; i < len(args); i++ {
		if args[i] == "--top" || args[i] == "-n" {
			if i+1 >= len(args) {
				fmt.Fprintln(os.Stderr, "--top needs a value")
				return 2
			}
			i++
			v, err := strconv.Atoi(args[i])
			if err != nil || v <= 0 {
				fmt.Fprintln(os.Stderr, "--top needs a positive integer")
				return 2
			}
			n = v
			continue
		}
		fmt.Fprintf(os.Stderr, "unknown flag %s\nusage: diel rank [--top N]\n", args[i])
		return 2
	}
	cfg, err := loadCfg()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	cands, err := rise.Load(cfg.WorkspaceDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "load candidates: %v\n", err)
		return 1
	}
	if len(cands) == 0 {
		fmt.Printf("no candidates in %s\n", rise.CandidatesDir(cfg.WorkspaceDir))
		return 0
	}
	cands = rise.Top(cands, n)
	w := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
	fmt.Fprintln(w, "IMPACT\tRISE\tSKILL\tTITLE")
	for _, c := range cands {
		skillName := c.Skill
		if skillName == "" {
			skillName = "-"
		}
		fmt.Fprintf(w, "%d/10\t%d\t%s\t%s\n", c.Score.ImpactPoints(), c.Score.Total(), skillName, c.Title)
	}
	_ = w.Flush()
	return 0
}

// cmdProfile prints the operator's reaction/approval history as a signal for the
// preference-profile skill (and the operator) to read - which skills are
// consistently upvoted or approved, which rejected. --json emits the raw summary.
func cmdProfile(args []string) int {
	asJSON := false
	limit := 20
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--json":
			asJSON = true
		case "--limit":
			v, err := 0, error(nil)
			if i+1 < len(args) {
				v, err = strconv.Atoi(args[i+1])
			}
			if i+1 >= len(args) || err != nil || v < 1 {
				fmt.Fprintln(os.Stderr, "--limit needs a whole number of 1 or more\nusage: diel profile [--json] [--limit N]")
				return 2
			}
			limit = v
			i++
		default:
			fmt.Fprintf(os.Stderr, "unknown flag %s\nusage: diel profile [--json] [--limit N]\n", args[i])
			return 2
		}
	}
	cfg, err := loadCfg()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	recs, err := ledger.New(cfg.WorkspaceDir).List()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	sum := profile.Summarize(recs, limit)
	if asJSON {
		raw, _ := json.MarshalIndent(sum, "", "  ")
		fmt.Println(string(raw))
		return 0
	}
	fmt.Print(sum.Text())
	return 0
}

// providerCredentialed reports, for a provider id, whether a credential is
// reachable: a durable/oauth token in the environment, a known API key, or a
// login for that provider in the isolated profile vault. Health is a
// real check, not a config claim.
func providerCredentialed(cfg *config.File) func(string) bool {
	return func(provider string) bool {
		p := auth.CanonicalProvider(provider)
		if k := auth.DurableTokenEnv(p); k != "" && os.Getenv(k) != "" {
			return true
		}
		if k := auth.OAuthEnvKey(p); k != "" && os.Getenv(k) != "" {
			return true
		}
		if len(omp.ProvidersWithCreds([]string{p}, nil)) > 0 {
			return true
		}
		// A login to some other provider is no credential for this one: the
		// vault must hold a row for p itself.
		return auth.HasLogin(cfg, p)
	}
}

func cmdGrants() int {
	cfg, err := loadCfg()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if len(cfg.Grants) == 0 {
		fmt.Println("no grants")
		return 0
	}
	fmt.Printf("%-16s %-24s %s\n", "GRANT", "EXPIRES", "CAPABILITIES")
	for name, g := range cfg.Grants {
		exp := g.Expires
		if exp == "" {
			exp = "-"
		}
		fmt.Printf("%-16s %-24s %s\n", name, exp, strings.Join(g.Capabilities, ","))
	}
	return 0
}

func cmdChoose(args []string) int {
	if len(args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: diel choose <run-id> a|b|neither [--no-git]")
		return 2
	}
	noGit := false
	for _, a := range args[2:] {
		if a != "--no-git" {
			fmt.Fprintf(os.Stderr, "unknown flag %s\nusage: diel choose <run-id> a|b|neither [--no-git]\n", a)
			return 2
		}
		noGit = true
	}
	cfg, err := loadCfg()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	// A live run would revert the ledger edit and the promoted latest.md.
	return underRunLock(cfg.WorkspaceDir, "choose", 1, func() int {
		target, err := ledger.New(cfg.WorkspaceDir).Resolve(args[0])
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		rec, err := runner.Choose(cfg, target.ID, args[1], gitpub.Git{}, noGit)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		printRecord(rec)
		return 0
	})
}

// cmdSelfcheck maps each §18 success criterion to observable evidence and prints
// a pass/fail/needs-live/no-data table. It exits non-zero on any hard failure so
// it can gate a continuous check, not just a manual audit.
func cmdSelfcheck(args []string) int {
	_, set, ok := strictArgs("selfcheck", args, 0, "--json")
	if !ok {
		return 2
	}
	asJSON := set["--json"]
	cfg, err := loadCfg()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	rep := selfcheck.Run(cfg.WorkspaceDir, cfg, time.Now())
	if asJSON {
		b, _ := json.MarshalIndent(rep, "", "  ")
		fmt.Println(string(b))
	} else {
		for _, c := range rep.Results {
			fmt.Printf("%-10s %2d. %s\n            %s\n", c.Status, c.ID, c.Name, c.Detail)
		}
	}
	if rep.Failed() {
		return 1
	}
	return 0
}

func cmdReact(args []string) int {
	if len(args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: diel react <run-id> up|down [--pick a|b|neither] [--by <operator>] [--no-git]")
		return 2
	}
	runID, rank := args[0], args[1]
	noGit := false
	pick, by := "", ""
	for i := 2; i < len(args); i++ {
		switch args[i] {
		case "--no-git":
			noGit = true
		case "--pick", "--by":
			if i+1 >= len(args) || strings.HasPrefix(args[i+1], "-") {
				fmt.Fprintf(os.Stderr, "%s needs a value\n", args[i])
				return 2
			}
			if args[i] == "--pick" {
				pick = args[i+1]
			} else {
				by = args[i+1]
			}
			i++
		default:
			fmt.Fprintf(os.Stderr, "unknown flag %s\nusage: diel react <run-id> up|down [--pick a|b|neither] [--by <operator>] [--no-git]\n", args[i])
			return 2
		}
	}
	// Reject a bad verdict before touching the ledger: `react <id> sideways`
	// printed the whole run record and only then said "react up or down".
	if r := strings.ToLower(strings.TrimSpace(rank)); r != "up" && r != "down" {
		fmt.Fprintf(os.Stderr, "react %q: want up or down\n", rank)
		return 2
	}
	if p := strings.ToLower(strings.TrimSpace(pick)); p != "" && p != "a" && p != "b" && p != "neither" {
		fmt.Fprintf(os.Stderr, "--pick %q: want a, b or neither\n", pick)
		return 2
	}
	cfg, err := loadCfg()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	// A live run would revert the ledger edit (and a pick's latest.md).
	return underRunLock(cfg.WorkspaceDir, "react", 1, func() int {
		target, err := ledger.New(cfg.WorkspaceDir).Resolve(runID)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		rec, err := runner.React(cfg, target.ID, rank, pick, by, time.Now(), gitpub.Git{}, noGit)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		printRecord(rec)
		return 0
	})
}

// cmdApprove records an operator's go/no-go on a run awaiting approval. Approving
// a self-evolution PR merges it; --reject closes it. Diel never auto-merges,
// so this (or a channel button) is the human gate.
func cmdApprove(args []string) int {
	if len(args) < 1 {
		fmt.Fprintln(os.Stderr, "usage: diel approve <run-id> [--reject] [--by <operator>] [--no-git]")
		return 2
	}
	runID := args[0]
	decision := "approve"
	by := ""
	noGit := false
	for i := 1; i < len(args); i++ {
		switch args[i] {
		case "--reject":
			decision = "reject"
		case "--no-git":
			noGit = true
		case "--by":
			if i+1 >= len(args) || strings.HasPrefix(args[i+1], "-") {
				fmt.Fprintln(os.Stderr, "--by needs a value")
				return 2
			}
			by = args[i+1]
			i++
		default:
			fmt.Fprintf(os.Stderr, "unknown flag %s\n", args[i])
			return 2
		}
	}
	cfg, err := loadCfg()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	// A live run would revert the ledger edit after the PR was already merged
	// or closed, flipping the approval back to pending.
	return underRunLock(cfg.WorkspaceDir, "approve", 1, func() int {
		target, err := ledger.New(cfg.WorkspaceDir).Resolve(runID)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		rec, err := runner.Approve(cfg, target.ID, decision, by, time.Now(), gitpub.Git{}, gitpub.Git{}, noGit)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		printRecord(rec)
		if rec.Approval != nil && rec.Approval.Detail != "" {
			fmt.Println(rec.Approval.Detail)
		}
		return 0
	})
}

// cmdApprovals lists the runs awaiting a human go/no-go, or with "poll" ingests
// pending Telegram Approve/Reject taps once.
func cmdApprovals(args []string) int {
	if len(args) > 1 || (len(args) == 1 && args[0] != "poll") {
		fmt.Fprintf(os.Stderr, "unexpected argument %s\nusage:\n%s", args[len(args)-1], commandUsage("approvals"))
		return 2
	}
	cfg, err := loadCfg()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if len(args) > 0 && args[0] == "poll" {
		// Applying a decision is an approve's ledger write, so it holds the run
		// lock; busy is a skip, since run-due polls again every tick.
		return underRunLock(cfg.WorkspaceDir, "approvals poll", 0, func() int {
			n, err := approvals.Poll(context.Background(), cfg)
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				return 1
			}
			fmt.Printf("applied %d decision(s)\n", n)
			return 0
		})
	}
	pending, err := runner.PendingApprovals(cfg)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if len(pending) == 0 {
		fmt.Println("no runs awaiting approval")
		return 0
	}
	// The full id, which approve takes as printed; tabwriter sizes the column.
	w := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
	fmt.Fprintln(w, "RUN\tSKILL\tPROMPT\tREF")
	for _, r := range pending {
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", r.ID, r.Skill, r.Approval.Prompt, r.Approval.Ref)
	}
	_ = w.Flush()
	return 0
}

func cmdRunEvent(args []string) int {
	opts := runner.Options{}
	for _, a := range args {
		switch a {
		case "--no-git":
			opts.NoGit = true
		case "--no-score":
			opts.NoScore = true
		case "--no-notify":
			opts.NoNotify = true
		default:
			fmt.Fprintf(os.Stderr, "unknown flag %s\n", a)
			fmt.Fprintln(os.Stderr, "usage: diel run-event [--no-git] [--no-score] [--no-notify]")
			return 2
		}
	}
	event := os.Getenv("GITHUB_EVENT_NAME")
	if event == "" {
		fmt.Fprintln(os.Stderr, "GITHUB_EVENT_NAME unset")
		return 2
	}
	// An event whose payload cannot be read has no action, so it would match
	// only a bare `on` entry, or match nothing and exit 0 with no record: the
	// event is lost and the job is green. On Actions, or whenever a payload is
	// named, that is a failed job. A local run-event with no payload at all
	// goes ahead on the event name alone.
	if path := os.Getenv("GITHUB_EVENT_PATH"); path != "" || os.Getenv("GITHUB_ACTIONS") == "true" {
		if err := due.CheckGitHubEvent(path); err != nil {
			fmt.Fprintf(os.Stderr, "run-event: event payload %s unreadable: %v\n", path, err)
			return 1
		}
	}
	action, summary := due.GitHubEvent(os.Getenv("GITHUB_EVENT_PATH"))
	eventInput := due.GitHubEventInput(os.Getenv("GITHUB_EVENT_PATH"), os.Getenv("GITHUB_REPOSITORY"), event)
	cfg, err := loadCfg()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	list, err := skill.List(cfg.WorkspaceDir, cfg)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	names := due.EventSkills(list, event, action)
	if len(names) == 0 {
		fmt.Printf("no skills for %s.%s\n", event, action)
		return 0
	}
	names, skipped, sender := eventAuthorSkills(cfg, names, os.Getenv("GITHUB_EVENT_PATH"))
	if len(skipped) > 0 {
		fmt.Printf("skipped %s for %s.%s: sender %q is not the repository's owner, a member or a collaborator (set [skills.<name>] event_authors = \"any\" to run for anyone)\n", strings.Join(skipped, ", "), event, action, sender)
	}
	if len(names) == 0 {
		return 0
	}
	// Hold the run lock from the dedupe write through the runs, so a local
	// run-event cannot race a scheduled run or the daemon (on Actions each job
	// has its own checkout, so this never waits there). Busy exits 1 so the
	// event is reported as not handled rather than silently dropped.
	return underRunLock(cfg.WorkspaceDir, "run-event", 1, func() int {
		// Pull first, as run-due does: a re-run or a second event for the same
		// subject must see the dedupe and cron state an earlier job pushed, or
		// it runs the skill again and its commit conflicts on push.
		deps := runner.Defaults()
		if !opts.NoGit {
			if !pullBeforeRun(cfg, deps, "run-event") {
				return 1
			}
		}
		ctx, stop := interruptible()
		retryOutbox(ctx, cfg, deps, opts)
		stop()
		return runEventDispatch(cfg, names, event, action, summary, eventInput, opts, deps)
	})
}

// eventAuthorSkills splits the skills an event matched into those that may run
// for its sender and those skipped: an event from someone without a standing
// in the repository (any GitHub user, on a public one) starts only skills
// with event_authors = "any". It is decided before any model call. A local
// run-event with no payload is the operator's own.
func eventAuthorSkills(cfg *config.File, names []string, path string) (run, skipped []string, sender string) {
	if path == "" {
		return names, nil, ""
	}
	trusted, sender := due.GitHubEventSender(path)
	if trusted {
		return names, nil, sender
	}
	for _, n := range names {
		if cfg.Skill(n).EventAuthors == "any" {
			run = append(run, n)
		} else {
			skipped = append(skipped, n)
		}
	}
	return run, skipped, sender
}

// pullBeforeRun brings the workspace up to the remote before a tick, an event
// or a manual run. A conflict is settled (runner.PullWorkspace); a pull that
// still fails (offline, or git refused something unexpected and the rebase was
// aborted) is reported and the run goes ahead on the local state, which the
// publish step later rebases.
//
// Off Actions it returns false, and the caller runs nothing, while a pulled
// change to diel.toml's security settings waits for the operator
// (configtrust): a skill run on Actions can push diel.toml.
func pullBeforeRun(cfg *config.File, deps runner.Deps, what string) bool {
	ctx, stop := interruptible()
	defer stop()
	local := os.Getenv("GITHUB_ACTIONS") != "true"
	var before map[string]string
	if local {
		if f, err := configtrust.Load(cfg.WorkspaceDir); err == nil {
			before = configtrust.Fingerprint(f)
		}
	}
	if err := runner.PullWorkspace(ctx, cfg, deps); err != nil {
		fmt.Fprintf(os.Stderr, "pull before %s: %v; running on the local state\n", what, err)
	}
	if !local {
		return true
	}
	if err := configtrust.AfterPull(cfg.WorkspaceDir, before); err != nil {
		fmt.Fprintf(os.Stderr, "%s: not running: %v\n", what, err)
		return false
	}
	return true
}

// runEventDispatch is dispatchEvent, a seam for tests.
var runEventDispatch = dispatchEvent

// dispatchEvent dedupes a GitHub event and runs its skills; run-event calls it
// under the run lock.
func dispatchEvent(cfg *config.File, names []string, event, action, summary string, eventInput *ledger.RunEvent, opts runner.Options, deps runner.Deps) int {
	// Semantic dedupe: a repeated event for the same subject (an issue edited
	// repeatedly, a PR synchronized on each push) is the same work. Skip the
	// dispatch when this key was already seen within the window, so a skill does
	// not re-run and re-propose on cosmetic churn. Never blocks on error.
	//
	// The sighting is written before the skills run, so the run's own commit
	// carries it. A sighting whose work did not get done is put back after
	// the run (releaseEventDedupe), or a retry of the event would be deduped.
	store := due.NewDedupeStore(cfg.WorkspaceDir)
	key, label := due.GitHubEventDedupe(os.Getenv("GITHUB_EVENT_PATH"), os.Getenv("GITHUB_REPOSITORY"), event)
	var prev *due.DedupeEntry
	recorded := false
	if key != "" {
		p, perr := store.Entry(key)
		seen, derr := store.Seen(key, label, time.Now(), 0)
		if derr == nil && seen {
			fmt.Printf("deduped %s.%s (%s): seen within %s, skipping\n", event, action, label, due.DedupeWindow)
			return 0
		}
		prev, recorded = p, derr == nil && perr == nil
	}
	opts.Var = "github_event=" + event + " " + summary
	opts.VarSet = true
	opts.TriggerKind = "event"
	opts.EventInput = eventInput
	opts.TriggerRef = event
	if action != "" {
		opts.TriggerRef = event + "." + action
	}
	ctx, stop := interruptible()
	defer stop()
	code, recs := runSkillRecords(ctx, cfg, names, opts, deps, "event")
	if recorded && (ctx.Err() != nil || !eventHandled(names, recs)) {
		releaseEventDedupe(cfg, deps, store, key, prev, opts.NoGit)
	}
	return code
}

// eventHandled reports whether every skill an event triggered ran and
// succeeded. A failed run, a policy skip (spend cap, usage gate, paused
// provider, interrupt), a tick-budget deferral or a skill that never got a
// record all leave the event unhandled. It reads the records, not the exit
// code: a policy skip exits 0 but did none of the event's work.
func eventHandled(names []string, recs []*ledger.Record) bool {
	if len(recs) != len(names) {
		return false
	}
	for _, rec := range recs {
		if rec == nil || rec.SkillSuccess == nil || !*rec.SkillSuccess {
			return false
		}
		if ledger.IsPolicySkip(rec.Error) || ledger.IsTickDeferral(rec) {
			return false
		}
	}
	return true
}

// releaseEventDedupe puts an event's dedupe entry back to what it was before
// this dispatch, so a retry of the event runs again, then commits that
// (and, off Actions, pushes it), since the run's own commit already carried
// the sighting. A failure is reported, never fatal: the run's exit code
// stands.
func releaseEventDedupe(cfg *config.File, deps runner.Deps, store *due.DedupeStore, key string, prev *due.DedupeEntry, noGit bool) {
	if err := store.Restore(key, prev); err != nil {
		fmt.Fprintf(os.Stderr, "run-event: release dedupe key %s: %v\n", key, err)
		return
	}
	fmt.Fprintf(os.Stderr, "run-event: event not handled; released its dedupe key so a retry runs\n")
	if noGit || deps.Git == nil {
		return
	}
	path := filepath.Join("memory", "dedupe", key+".json")
	if _, err := deps.Git.Commit(cfg.WorkspaceDir, []string{path}, "diel: release event dedupe "+key); err != nil {
		fmt.Fprintf(os.Stderr, "run-event: commit dedupe release: %v\n", err)
		return
	}
	if _, err := runner.PushPending(context.Background(), cfg, deps); err != nil {
		fmt.Fprintf(os.Stderr, "run-event: push dedupe release: %v; it is retried with the next push\n", err)
	}
}

func daemonUsage(w io.Writer) {
	fmt.Fprintln(w, `usage: diel daemon install|uninstall|status|trust-config

  install [--no-load] [--force]
                        write this workspace's scheduler LaunchAgent and an
                        isolated checkout, then load it; --no-load writes
                        without starting it. Each workspace gets its own label
                        (fun.aeon.diel.<name>-<hash>), so installing for a
                        second workspace leaves the first one ticking. A
                        workspace in ~/Desktop, ~/Documents, ~/Downloads or
                        iCloud Drive is refused (macOS keeps launchd out of
                        them); --force installs anyway
  uninstall [--legacy]  unload and remove this workspace's LaunchAgent and
                        the engine build it kept (daemon.env stays, named);
                        --legacy also removes the shared fun.aeon.aeon
                        agent Aeon Next before v0.2.3 wrote; --orphans
                        removes every agent whose workspace is gone
                        (one on an unmounted /Volumes disk is kept)
  status                report whether it is installed and loaded, and any
                        orphaned agent whose workspace is gone
  trust-config          accept a pulled change to diel.toml's security
                        settings (outbound, sandbox, grants, secrets, runtime,
                        maintenance, tools, owner); until then no local run
                        starts, since a skill run on Actions can push diel.toml
  trust-config --held   apply the newest diel.toml edit held from a run: any
                        change to diel.toml made while a local run was in
                        flight is reverted and held, never applied silently
                        (diel status and doctor list it); --drop-held discards
                        every held edit`)
}

func cmdDaemon(args []string) int {
	if len(args) < 1 {
		daemonUsage(os.Stderr)
		return 2
	}
	// A help flag anywhere must print usage and touch nothing: `daemon install`
	// writes a plist, an env file, and a git checkout, so exploring it with
	// --help must not install the scheduler as a side effect.
	for _, a := range args {
		if a == "help" || a == "-h" || a == "--help" {
			daemonUsage(os.Stdout)
			return 0
		}
	}
	allowed := map[string][]string{"status": nil, "uninstall": {"--legacy", "--orphans"}, "install": {"--no-load", "--force"}, "trust-config": {"--held", "--drop-held"}}
	if flags, ok := allowed[args[0]]; ok {
		if pos, _, err := splitArgs(args[1:], flags...); err != nil || len(pos) > 0 {
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
			} else {
				fmt.Fprintf(os.Stderr, "unexpected argument %s\n", pos[0])
			}
			daemonUsage(os.Stderr)
			return 2
		}
	}
	switch args[0] {
	case "status":
		fmt.Println(daemon.Status(daemonWorkspace()))
		return 0
	case "trust-config":
		ws := daemonWorkspace()
		if slices.Contains(args[1:], "--drop-held") {
			list, _ := configtrust.PendingHeld(ws)
			if err := configtrust.DropHeld(ws); err != nil {
				fmt.Fprintln(os.Stderr, err)
				return 1
			}
			fmt.Printf("dropped %d held diel.toml edit(s); diel.toml is unchanged\n", len(list))
			return 0
		}
		if slices.Contains(args[1:], "--held") {
			h, err := configtrust.ApplyHeld(ws)
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				return 1
			}
			if h.RunID == "" {
				fmt.Println("no diel.toml edit is held")
				return 0
			}
			fmt.Println("applied the diel.toml edit held from run", h.RunID)
			// A held edit can change security settings too: those are the
			// operator's own now, so no pull hold should block them.
			if _, err := configtrust.Trust(ws); err != nil {
				fmt.Fprintln(os.Stderr, err)
				return 1
			}
			return 0
		}
		changed, err := configtrust.Trust(ws)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		if len(changed) == 0 {
			fmt.Println("no pulled diel.toml security change is held")
			return 0
		}
		fmt.Println("accepted the pulled diel.toml security settings:", strings.Join(changed, ", "))
		return 0
	case "uninstall":
		ws := daemonWorkspace()
		if runtime.GOOS != "darwin" {
			fmt.Println(daemon.LinuxUninstallNote(ws))
			return 0
		}
		if slices.Contains(args[1:], "--orphans") {
			gone, skipped, err := daemon.RemoveOrphans()
			for _, a := range gone {
				fmt.Println("removed orphaned", a.Plist, "(ticked", a.Workspace+")")
			}
			for _, a := range skipped {
				fmt.Println(daemon.UnmountedNote(a))
			}
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				return 1
			}
			if len(gone) == 0 && len(skipped) == 0 {
				fmt.Println("no orphaned LaunchAgent found")
			}
			return 0
		}
		removedAgent, kept, err := daemon.Uninstall(ws)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		// The legacy shared agent goes with this workspace's own when it ticks
		// this workspace, or on --legacy; one that ticks another workspace is
		// only named.
		removed, note, err := daemon.CleanLegacy(ws, slices.Contains(args[1:], "--legacy"))
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		if removed {
			fmt.Println("removed legacy", daemon.LegacyPlistPath())
		} else if note != "" {
			fmt.Println(note)
		}
		if !removedAgent && !removed {
			fmt.Println("nothing installed for", ws, "(no LaunchAgent", daemon.PlistPath(ws)+")")
			if note := daemon.OrphanNote(); note != "" {
				fmt.Println(note)
			}
			return 0
		}
		fmt.Println("uninstalled")
		for _, k := range kept {
			fmt.Println("kept", k, "(your saved keys; the operator's own commands read it too: delete it yourself if you no longer need it)")
		}
		return 0
	case "install":
		cfg, err := loadCfg()
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		bin, err := os.Executable()
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		interval := cfg.Scheduler.TickSeconds
		if runtime.GOOS != "darwin" {
			fmt.Print(daemon.LinuxSchedule(bin, cfg.WorkspaceDir, interval))
			return 0
		}
		load, force := !slices.Contains(args[1:], "--no-load"), slices.Contains(args[1:], "--force")
		pin, err := daemonEnginePin(cfg)
		if err != nil {
			fmt.Fprintln(os.Stderr, "daemon not installed:", err)
			return 1
		}
		path, err := daemon.Install(bin, cfg.WorkspaceDir, pin, interval, load, force)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		fmt.Println("installed", path)
		if note := daemon.HomeOverrideNote(path); note != "" {
			fmt.Println(note)
		}
		if pin == scaffold.PinSelf {
			fmt.Println("engine: this binary,", bin)
		} else {
			fmt.Println("engine:", pin, "(a pulled change to diel.toml or the workflow does not move it; run diel daemon install again to take a new one)")
		}
		// Aeon Next before v0.2.3 used one shared label. When it ticks this
		// workspace, the new per-workspace agent replaces it; otherwise it
		// belongs to another workspace and is left running.
		if removed, note, err := daemon.CleanLegacy(cfg.WorkspaceDir, false); err != nil {
			fmt.Fprintln(os.Stderr, "remove legacy LaunchAgent:", err)
		} else if removed {
			fmt.Println("replaced legacy", daemon.LegacyPlistPath())
		} else if note != "" {
			fmt.Println(note)
		}
		if co := daemon.CheckoutDir(cfg.WorkspaceDir); co != cfg.WorkspaceDir {
			if _, err := os.Stat(filepath.Join(co, ".git")); err == nil {
				fmt.Println("checkout", co)
			}
		}
		if _, err := os.Stat(daemon.EnvPath(cfg.WorkspaceDir)); err == nil {
			fmt.Println("wrote", daemon.EnvPath(cfg.WorkspaceDir), "(mode 0600, outside the workspace)")
		}
		return 0
	default:
		fmt.Fprintf(os.Stderr, "unknown daemon command %s\n", args[0])
		daemonUsage(os.Stderr)
		return 2
	}
}

// daemonEnginePin is the engine `daemon install` pins the LaunchAgent to: the
// workflow's engine pin, or [actions] in diel.toml when the workflow has
// none. Running install is the operator accepting it; it is refused while the
// two disagree, since diel.toml is what a skill run can push.
func daemonEnginePin(cfg *config.File) (string, error) {
	want := setup.EnginePin(cfg.Actions.SourceRepo, cfg.Actions.SourceRef)
	pin, _, pinned := setup.WorkflowEnginePin(cfg.WorkspaceDir)
	switch {
	case pinned && pin != "" && pin != want:
		return "", fmt.Errorf("%s", setup.PinAdvice(pin, want))
	case pinned && pin != "":
		return pin, nil
	case want == "":
		return "", fmt.Errorf("[actions] source_repo %q / source_ref %q in diel.toml is not a valid engine source", cfg.Actions.SourceRepo, cfg.Actions.SourceRef)
	}
	return want, nil
}

// daemonWorkspace is the workspace status and uninstall act on: the loaded
// config's, else the current directory, so `daemon uninstall --legacy` still
// works outside a workspace.
func daemonWorkspace() string {
	if cfg, err := loadCfg(); err == nil {
		return cfg.WorkspaceDir
	}
	wd, _ := os.Getwd()
	return wd
}

func cmdTUI() int {
	cfg, err := loadCfg()
	firstRun := false
	if err != nil {
		// No diel.toml anywhere up the tree: on a terminal, offer to scaffold a
		// fresh workspace in the cwd and open straight into the dashboard,
		// where the TUI runs its first-run setup wizard. It used to do so
		// unasked, $HOME included, which made every folder under it look like
		// part of a workspace. A config that exists but fails to load
		// (parse/validate error) is a real problem, not a missing workspace, so
		// report it instead of scaffolding over it.
		wd, _ := os.Getwd()
		if _, findErr := config.Find(wd); findErr != nil {
			if !tuiScaffoldHere(bufio.NewReader(initStdin), os.Stdout, wd) {
				fmt.Fprintln(os.Stderr, "diel tui: no Diel workspace here (no diel.toml in this folder or above). Make one with: diel init my-agent, then cd my-agent && diel tui")
				return 2
			}
			if scErr := scaffold.MustInit(".", false); scErr != nil {
				fmt.Fprintln(os.Stderr, scErr)
				return 1
			}
			fmt.Println("scaffolded a new Diel workspace here; opening the dashboard")
			firstRun = true
			cfg, err = loadCfg()
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
	}
	if err := tui.Run(cfg, firstRun); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}

// tuiScaffoldHere asks whether to make a workspace in wd for the dashboard. It
// never does off a terminal, nor in $HOME or /, which init refuses too.
func tuiScaffoldHere(in *bufio.Reader, w io.Writer, wd string) bool {
	if !stdinIsTTY() || bareInitRefusal() != "" {
		return false
	}
	return askYN(in, w, fmt.Sprintf("No Diel workspace here. Create one in %s?", wd), false)
}

func cmdPack(args []string) int {
	if len(args) < 1 {
		fmt.Fprintln(os.Stderr, "usage: diel pack install|list|catalog|enable|disable|verify|update|remove")
		return 2
	}
	// The most words each takes, the subcommand included.
	most := map[string]int{"list": 1, "catalog": 1, "enable": 2, "disable": 2, "verify": 2, "remove": 2}
	if n, ok := most[args[0]]; ok && len(args) > n {
		fmt.Fprintf(os.Stderr, "unexpected argument %s\nusage:\n%s", args[n], commandUsage("pack"))
		return 2
	}
	cfg, err := loadCfg()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	switch args[0] {
	case "update":
		return underRunLock(cfg.WorkspaceDir, "pack update", 1, func() int { return packUpdate(cfg, args[1:]) })
	case "enable", "disable", "install", "verify", "remove":
		// These write skills/, packs/ and diel.toml, outside an ordinary
		// skill's scope, so a live run would revert them: hold the run lock.
		// A missing argument still gets its usage line without it.
		if len(args) >= 2 {
			return underRunLock(cfg.WorkspaceDir, "pack "+args[0], 1, func() int { return packCmd(cfg, args) })
		}
	}
	return packCmd(cfg, args)
}

// packCmd carries out one `pack` subcommand; cmdPack holds the run lock
// around the ones that write.
func packCmd(cfg *config.File, args []string) int {
	switch args[0] {
	case "enable", "disable":
		if len(args) < 2 {
			fmt.Fprintf(os.Stderr, "usage: diel pack %s <skill>\n", args[0])
			return 2
		}
		if err := pack.SetSkillEnabled(cfg.WorkspaceDir, args[1], args[0]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		// The workflow maps exactly the secrets the enabled skills get on
		// Actions, so it follows the change.
		if fresh, err := config.Load(cfg.Path); err == nil {
			printSkillToggled(os.Stdout, fresh, args[1], args[0] == "enable")
			if items, err := secrets.Required(fresh, fresh.WorkspaceDir); err == nil {
				syncSkillSecretsWorkflow(fresh, items, os.Stdout)
			}
		}
		return 0
	case "catalog":
		fmt.Printf("%-16s %-28s %s\n", "PACK", "SOURCE", "SUMMARY")
		for _, n := range pack.Catalog {
			fmt.Printf("%-16s %-28s %s\n", n.Name, n.Path, empty(n.Summary))
		}
		repo, ref := pack.EnginePin(cfg.WorkspaceDir)
		fmt.Printf("install by name (research, integrations, security, crypto, growth): from examples/ in the workspace or current directory, else from the engine source %s@%s ([actions] source_repo and source_ref); or by path, or git URL (url#dir for a pack in a subdirectory). Then diel pack enable <skill> and give it a schedule in diel.toml\n", repo, ref)
		return 0
	case "list":
		lock, err := pack.LoadLock(cfg.WorkspaceDir)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		if len(lock.Packs) == 0 {
			fmt.Println("no packs")
			return 0
		}
		fmt.Printf("%-16s %-10s %-10s %-16s %s\n", "PACK", "VERSION", "VERIFIED", "COMMIT", "SKILLS")
		for _, p := range lock.Packs {
			verified := "no"
			if p.Verified {
				verified = "yes"
			}
			fmt.Printf("%-16s %-10s %-10s %-16s %s\n", p.Name, empty(p.Version), verified, empty(p.Commit), strings.Join(p.Skills, ","))
		}
		fmt.Println("VERIFIED: whether diel pack verify <pack> passed (an optional test run; a pack works without it)")
		return 0
	case "install":
		if len(args) < 2 {
			fmt.Fprintln(os.Stderr, "usage: diel pack install <name|path|git-url[#dir]> [--ref tag] [--allow-wide-scope]")
			return 2
		}
		src := pack.ResolveSource(args[1], cfg.WorkspaceDir)
		ref := ""
		var opts pack.InstallOptions
		for i := 2; i < len(args); i++ {
			switch args[i] {
			case "--ref":
				if i+1 >= len(args) {
					fmt.Fprintln(os.Stderr, "--ref needs a value")
					return 2
				}
				i++
				ref = args[i]
			case "--allow-wide-scope":
				opts.AllowWideScope = true
			default:
				fmt.Fprintf(os.Stderr, "unexpected argument %s\nusage: diel pack install <name|path|git-url[#dir]> [--ref tag] [--allow-wide-scope]\n", args[i])
				return 2
			}
		}
		ent, err := pack.InstallWith(cfg.WorkspaceDir, src, ref, opts)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		fmt.Printf("installed pack %s %s (disabled)\n", ent.Name, ent.Version)
		if ent.Source != args[1] {
			fmt.Printf("source: %s\n", ent.Source)
		}
		fmt.Printf("skills: %s\n", strings.Join(ent.Skills, ", "))
		if len(ent.Capabilities) > 0 {
			fmt.Printf("capabilities: %s\n", strings.Join(ent.Capabilities, ", "))
		}
		if len(ent.Scan) > 0 {
			fmt.Println("scan findings:")
			for _, s := range ent.Scan {
				fmt.Println(" -", s)
			}
		}
		fmt.Println("installed settings (diel.toml):")
		for _, sk := range ent.Installed {
			if sk.Kept {
				fmt.Printf("  %s: [skills.%s] already existed and was kept as is; a reinstall does not refresh settings or grants, edit them by hand\n", sk.Name, sk.Name)
				continue
			}
			grants := "none"
			if len(sk.Write) > 0 {
				grants = strings.Join(sk.Write, ", ")
			}
			fmt.Printf("  %s: write_scope=%s role=%s risk=%s model=%s\n", sk.Name, sk.WriteScope, sk.Role, sk.Risk, sk.Model)
			fmt.Printf("    write grants: %s\n", grants)
		}
		var off []string
		for _, sk := range ent.Installed {
			if !sk.Kept {
				off = append(off, sk.Name)
			}
		}
		if len(off) > 0 {
			fmt.Println("turn a skill on with:")
			for _, n := range off {
				fmt.Printf("  diel pack enable %s\n", n)
			}
		}
		return 0
	case "verify":
		if len(args) < 2 {
			fmt.Fprintln(os.Stderr, "usage: diel pack verify <name>")
			return 2
		}
		rep, err := pack.VerifyInstalled(cfg.WorkspaceDir, args[1], time.Now())
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		for _, s := range rep.Steps {
			mark := "ok"
			if !s.OK {
				mark = "FAIL"
			}
			fmt.Printf("  %-10s %-4s %s\n", s.Step, mark, s.Detail)
		}
		if rep.Passed {
			fmt.Printf("pack %s passed the lifecycle contract; now available\n", rep.Pack)
			return 0
		}
		fmt.Printf("pack %s failed at %q; stays verification-pending\n", rep.Pack, rep.Failed)
		return 1
	case "remove":
		if len(args) < 2 {
			fmt.Fprintln(os.Stderr, "usage: diel pack remove <name>")
			return 2
		}
		rm, err := pack.Remove(cfg.WorkspaceDir, args[1])
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		fmt.Printf("removed pack %s\n", args[1])
		for _, sk := range rm.Dirs {
			fmt.Printf("  removed skills/%s\n", sk)
		}
		for _, sk := range rm.Kept {
			fmt.Printf("  kept skills/%s (edited, delete it by hand if you want it gone)\n", sk)
		}
		return 0
	default:
		fmt.Fprintf(os.Stderr, "unknown pack command %s\n", args[0])
		return 2
	}
}

// commonProviders are the sign-ins most people use, listed first by
// `auth providers`.
var commonProviders = []string{"anthropic", "openai-codex", "xai-oauth", "openrouter", "github-copilot", "google-gemini-cli"}

// printLoginCatalog lists the providers omp can sign in to: the common ones
// first, then the rest in omp's order.
func printLoginCatalog(w io.Writer, cat []auth.Provider) {
	var top, rest []auth.Provider
	for _, id := range commonProviders {
		for _, p := range cat {
			if p.ID == id {
				top = append(top, p)
			}
		}
	}
	for _, p := range cat {
		if !slices.Contains(commonProviders, p.ID) {
			rest = append(rest, p)
		}
	}
	if len(top) > 0 {
		fmt.Fprintln(w, "Most used (sign in with diel auth login <id>):")
		for _, p := range top {
			fmt.Fprintf(w, "  %-22s %s\n", p.ID, p.Name)
		}
		fmt.Fprintln(w, "\nAll others:")
	}
	for _, p := range rest {
		fmt.Fprintf(w, "  %-22s %s\n", p.ID, p.Name)
	}
}

// monolithByHandNote follows diel run monolith: only the heartbeat loop acts on
// the decision (queues a share, delegates an act), so a run by hand records it
// and nothing else.
const monolithByHandNote = "note: diel run monolith only records its decision in output/monolith/latest.md; nothing acts on it (no share is queued, no worker is delegated). Use diel heartbeat tick to run one step that acts on it."

// varSkills are the built-in skills that take a var, with what it is.
var varSkills = map[string]string{
	"digest":        "It works on the topics in STRATEGY.md, or on a var: diel run digest --var \"<topic>\" (or var = \"<topic>\" under [skills.digest])",
	"learning-loop": "Its var is your latest message to the tutor: diel run learning-loop --var \"<what you want to learn, or your answer>\"",
	"proof":         "Its var is the claim to audit with its evidence: diel run proof --var \"<claim, surface, commands and their output>\"",
	"verify":        "Its var is the claim to check: diel run verify --var \"<what was done and the command that proves it>\" (or var = \"<claim>\" under [skills.verify])",
}

// printSkillToggled says what turning name on or off changed: when it runs
// now, and what it needs.
func printSkillToggled(w io.Writer, cfg *config.File, name string, on bool) {
	if !on {
		fmt.Fprintf(w, "%s is off: it no longer runs on a schedule (diel run %s still runs it by hand)\n", name, name)
		return
	}
	sc := cfg.Skill(name)
	sk, err := skill.Load(cfg.WorkspaceDir, name, sc)
	sched := strings.TrimSpace(sc.Schedule)
	switch {
	case err == nil && sk.Risk == "critical":
		// The runner never starts a critical skill unattended, so never suggest a schedule.
		fmt.Fprintf(w, "%s is on. It is a critical-risk skill: it runs only by hand with diel run %s --confirm, never on a schedule, from a delegate or from an event\n", name, name)
		if sched != "" {
			fmt.Fprintf(w, "Its schedule %q under [skills.%s] is ignored: every scheduled run is skipped. Remove it from diel.toml\n", sched, name)
		}
	case sched != "":
		fmt.Fprintf(w, "%s is on: it runs on the schedule %q (%s time) and by hand with diel run %s\n", name, sched, cfg.Scheduler.Timezone, name)
	default:
		fmt.Fprintf(w, "%s is on. It has no schedule, so it runs when you ask: diel run %s (add schedule = \"0 9 * * *\" under [skills.%s] in diel.toml to run it daily)\n", name, name, name)
	}
	if err != nil {
		return
	}
	if hint := varSkills[name]; hint != "" {
		fmt.Fprintln(w, hint)
	}
	// A capability with no grant is not an error (the skill runs without it),
	// so say it here, with the block that grants it.
	if _, missing := cfg.GrantStatus(sk.Capabilities, "", cfg.OMP.Provider, gitpub.OriginRepo(cfg.WorkspaceDir), time.Now().UTC()); len(missing) > 0 {
		fmt.Fprintf(w, "It declares %s, which no grant in diel.toml gives, so it runs without it. To allow it, add:\n  [grants.%s]\n  capabilities = [%s]\n", strings.Join(missing, ", "), name, quoteList(missing))
	}
	var need []string
	for _, sec := range sk.Secrets {
		if !strings.HasSuffix(sec, "?") {
			need = append(need, sec)
		}
	}
	if len(need) > 0 {
		fmt.Fprintf(w, "It needs %s: diel secrets shows which are set\n", strings.Join(need, ", "))
	}
}

// quoteList renders caps as a TOML string list body: "a", "b".
func quoteList(caps []string) string {
	q := make([]string, len(caps))
	for i, c := range caps {
		q[i] = strconv.Quote(c)
	}
	return strings.Join(q, ", ")
}

func cmdAuth(args []string) int {
	if len(args) < 1 {
		args = []string{"list"}
	}
	cfg, err := loadCfg()
	if err != nil {
		// Most auth subcommands are profile-scoped and need no workspace: they
		// read and write the profile vault (keyed by --profile or the default),
		// not diel.toml, so they run from any directory. Only defaulting a CI
		// repo from the git origin needs the workspace, and only when
		// push-secret/token is run without --repo.
		needsWorkspace := false
		switch args[0] {
		case "token", "push-secret":
			if _, repo := parseProviderRepoProfile(args[1:], &config.File{}); repo == "" {
				needsWorkspace = true
			}
		}
		if needsWorkspace {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		cfg = &config.File{}
	}
	switch args[0] {
	case "login":
		provider := authProfileFlag(args[1:], cfg)
		// omp's login picker needs a terminal; without one it crashed with a
		// raw stack trace.
		if !stdinIsTTY() {
			fmt.Fprintln(os.Stderr, "auth login needs a terminal (it opens a browser sign-in). On a server, make a Claude setup-token with `claude setup-token` on any machine and set it here as CLAUDE_CODE_OAUTH_TOKEN (`diel secrets set CLAUDE_CODE_OAUTH_TOKEN --store daemon`, value on stdin), or set a provider API key such as OPENROUTER_API_KEY. For GitHub Actions, diel auth token <provider> --repo owner/name stores the token as a repo secret.")
			return 1
		}
		// An unknown id crashed omp with its bundled source and a stack trace.
		if err := auth.CheckLoginProvider(cfg, provider); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 2
		}
		fmt.Fprintf(os.Stderr, "signing in for Diel (kept in its own omp profile %q, apart from your ~/.omp/agent)\n", auth.Profile(cfg))
		if err := auth.Login(cfg, provider); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		return 0
	case "logout":
		provider := authProfileFlag(args[1:], cfg)
		if err := auth.CheckLoginProvider(cfg, provider); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 2
		}
		if err := auth.Logout(cfg, provider); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		return 0
	case "list", "status":
		authProfileFlag(args[1:], cfg)
		subs, err := auth.List(cfg)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		subs = withEnvKeys(subs, os.Getenv)
		if len(subs) == 0 {
			fmt.Println("Not signed in to an AI yet. Run: diel auth login (Claude, ChatGPT, Grok, ...), or set a provider API key such as OPENROUTER_API_KEY")
			fmt.Printf("(Diel keeps its sign-ins apart from your own omp setup, in the omp profile %q.)\n", auth.Profile(cfg))
			return 0
		}
		fmt.Printf("profile %s\n", auth.Profile(cfg))
		fmt.Printf("%-22s %-44s %-12s %s\n", "PROVIDER", "NAME", "PLAN", "ACCOUNT")
		for _, s := range subs {
			fmt.Printf("%-22s %-44s %-12s %s\n", s.Provider, empty(s.Name), empty(s.Plan), empty(s.Account))
		}
		return 0
	case "providers":
		cat, err := auth.LoginCatalog(cfg)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		printLoginCatalog(os.Stdout, cat)
		return 0
	case "export":
		// Capture the profile's OAuth credential as a base64 blob to store as a
		// CI secret, so a runner can seed the vault and run against the
		// subscription (no API keys). The plaintext token goes to stdout only as
		// base64; guidance goes to stderr so `... | gh secret set` stays clean.
		provider := authProfileFlag(args[1:], cfg)
		cred, err := auth.ExportCredential(cfg, provider)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		key := auth.OAuthEnvKey(firstNonEmpty(provider, "anthropic"))
		fmt.Fprintf(os.Stderr, "# base64 credential for profile %s. Store it as a CI secret named %s, e.g.:\n", auth.Profile(cfg), key)
		fmt.Fprintf(os.Stderr, "#   diel auth export %s | gh secret set %s --repo <owner>/<repo>\n", provider, key)
		fmt.Println(base64.StdEncoding.EncodeToString(cred))
		return 0
	case "gate":
		// The Actions Run skill step's gate (authGate): 0 runs, 3 skips the
		// tick, 1 fails it.
		return cmdAuthGate(cfg)
	case "seed":
		// Restore a credential captured by `auth export` into the vault, reading
		// the base64 blob from DIEL_OAUTH_<PROVIDER>. Used by CI before a run.
		provider := firstNonEmpty(authProfileFlag(args[1:], cfg), "anthropic")
		key := auth.OAuthEnvKey(provider)
		blob := strings.TrimSpace(os.Getenv(key))
		if blob == "" {
			fmt.Fprintf(os.Stderr, "%s is empty; nothing to seed\n", key)
			return 1
		}
		cred, err := base64.StdEncoding.DecodeString(blob)
		if err != nil {
			fmt.Fprintf(os.Stderr, "decode %s: %v\n", key, err)
			return 1
		}
		if err := auth.SeedCredential(cfg, provider, cred); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		fmt.Fprintf(os.Stderr, "seeded %s credential into profile %s\n", auth.CanonicalProvider(provider), auth.Profile(cfg))
		return 0
	case "push-secret":
		// One shot: export the credential and store it as the CI secret via gh,
		// so the token never lands in the shell or transcript. Targets the
		// origin repo unless --repo owner/name is given.
		provider, repo := parseProviderRepoProfile(args[1:], cfg)
		if repo == "" {
			repo = gitpub.OriginRepo(cfg.WorkspaceDir)
		}
		key, err := auth.PushSecret(cfg, provider, repo)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		fmt.Fprintf(os.Stderr, "set secret %s on %s from profile %s\n", key, repo, auth.Profile(cfg))
		return 0
	case "token":
		// Store a DURABLE, refresh-free provider token as the CI secret, so CI
		// auth does not rot like the rotating /login vault grant that push-secret
		// captures. Two ways to supply the token:
		//   diel auth token anthropic --repo owner/name            # mint: runs `claude setup-token`
		//   claude setup-token | diel auth token anthropic --repo owner/name  # pipe a token
		// For anthropic with no piped token it runs `claude setup-token` itself
		// (opens the browser, captures the sk-ant-oat), like diel does. A piped
		// token is read from stdin (never argv), validated (rejecting placeholders
		// and paid API keys), and pushed via gh. One command, mint + store on CI.
		provider, repo := parseProviderRepoProfile(args[1:], cfg)
		if provider == "" {
			provider = "anthropic"
		}
		if err := auth.CheckTokenProvider(cfg, provider); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 2
		}
		if repo == "" {
			repo = gitpub.OriginRepo(cfg.WorkspaceDir)
		}
		// Read a piped token only when stdin is not a terminal, so an interactive
		// invocation falls through to minting instead of blocking on a read.
		token := ""
		if fi, _ := os.Stdin.Stat(); fi != nil && (fi.Mode()&os.ModeCharDevice) == 0 {
			data, err := io.ReadAll(os.Stdin)
			if err != nil {
				fmt.Fprintf(os.Stderr, "read token from stdin: %v\n", err)
				return 1
			}
			token = strings.TrimSpace(string(data))
		}
		if token == "" {
			if auth.CanonicalProvider(provider) != "anthropic" {
				fmt.Fprintf(os.Stderr, "no token on stdin; only anthropic can be minted (claude setup-token). Pipe a token for %s.\n", provider)
				return 1
			}
			fmt.Fprintln(os.Stderr, "minting a durable setup-token via `claude setup-token` (a browser will open)...")
			minted, err := auth.MintSetupToken()
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				return 1
			}
			token = minted
		}
		name, err := auth.PushToken(provider, token, repo)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		env := auth.DurableTokenEnv(provider)
		fmt.Fprintf(os.Stderr, "set durable secret %s on %s\n", name, repo)
		if env != "" {
			fmt.Fprintf(os.Stderr, "workflow maps it: %s: ${{ secrets.%s }}\n", env, name)
		}
		return 0
	default:
		fmt.Fprintf(os.Stderr, "unknown auth command %s\n", args[0])
		fmt.Fprintln(os.Stderr, "usage: diel auth login|logout|list|status|providers|export|seed|push-secret|token [provider] [--repo owner/name] [--profile name]")
		return 2
	}
}

// firstNonEmpty returns the first non-empty string, or "".
func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

// parseProviderRepoProfile scans push-secret/token args for --repo and
// --profile (both `--flag value` and `--flag=value` forms), applying --profile
// to cfg, and returns the first positional argument as the provider id and the
// --repo value. Both are "" when absent.
func parseProviderRepoProfile(args []string, cfg *config.File) (provider, repo string) {
	for i := 0; i < len(args); i++ {
		switch {
		case args[i] == "--repo" && i+1 < len(args):
			repo = args[i+1]
			i++
		case strings.HasPrefix(args[i], "--repo="):
			repo = strings.TrimPrefix(args[i], "--repo=")
		case args[i] == "--profile" && i+1 < len(args):
			cfg.OMP.Profile = args[i+1]
			i++
		case strings.HasPrefix(args[i], "--profile="):
			cfg.OMP.Profile = strings.TrimPrefix(args[i], "--profile=")
		case !strings.HasPrefix(args[i], "-") && provider == "":
			provider = args[i]
		}
	}
	return provider, repo
}

// authProfileFlag scans auth-subcommand args for `--profile <name>` (overriding
// the omp profile on cfg) and returns the first positional argument (the
// provider id), or "".
func authProfileFlag(args []string, cfg *config.File) string {
	provider := ""
	for i := 0; i < len(args); i++ {
		switch {
		case args[i] == "--profile" && i+1 < len(args):
			cfg.OMP.Profile = args[i+1]
			i++
		case strings.HasPrefix(args[i], "--profile="):
			cfg.OMP.Profile = strings.TrimPrefix(args[i], "--profile=")
		case !strings.HasPrefix(args[i], "-") && provider == "":
			provider = args[i]
		}
	}
	return provider
}

// lockBusyMessage is the refusal when another process holds the run lock,
// naming the holder (runner.LockHolder) when it is known.
func lockBusyMessage(workspace string) string {
	msg := "another run holds this workspace"
	if h := runner.LockHolder(workspace); h != "" {
		msg += " (" + h + ")"
	}
	return msg + "; retry when it ends - a crashed holder is reclaimed on the next attempt"
}

func printRecord(r *ledger.Record) {
	b, _ := json.MarshalIndent(withDisplayStatus(r), "", "  ")
	fmt.Println(string(b))
}

// withDisplayStatus is the record as printed: every stored field plus
// display_status (ledger.DisplayStatus), so a refused or failed run does not
// read as just "completed". The file on disk is not changed.
func withDisplayStatus(r *ledger.Record) any {
	if r == nil {
		return r
	}
	return struct {
		*ledger.Record
		DisplayStatus string `json:"display_status"`
	}{r, ledger.DisplayStatus(r)}
}

// skillFailed reports whether a run's skill body failed. A nil record or a nil
// SkillSuccess (the run has not decided yet) is not a failure, and neither is a
// policy skip (ledger.IsPolicySkip): it records skill_success=false but nothing
// the skill did went wrong. Counting skips turned every tick red while a
// provider was paused, and a red job is what the operator is told to look at.
// A run that started and hit the provider's limit ("provider limited:") is not
// counted here either, but runner.Run still returns its error, so that tick
// still exits 1; only the later ticks skipped while the provider is paused go
// green.
func skillFailed(rec *ledger.Record) bool {
	return rec != nil && rec.SkillSuccess != nil && !*rec.SkillSuccess && !ledger.IsPolicySkip(rec.Error)
}

func yn(v *bool) string {
	if v == nil {
		return "-"
	}
	if *v {
		return "ok"
	}
	return "no"
}

func empty(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func tail(s string, n int) string {
	lines := strings.Split(s, "\n")
	if len(lines) <= n {
		return s
	}
	return strings.Join(lines[len(lines)-n:], "\n")
}
