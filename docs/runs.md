# What a run is

```
planned -> dispatched -> acknowledged -> running -> completed
```

Completed still splits into `skill_success`, `scope_ok`, publish, notify, score.
A run that dies before the engine starts is `lost` and safe to re-dispatch under
the same idempotency key; one that dies mid-engine is `partial`, held for an
operator (never auto-replayed, since a side effect may already have landed). A
green GitHub dispatch is not a run, omp exiting 0 is not a useful skill, and a
Telegram 200 is not skill success.

A run's budget is `--timeout`, else `[skills.<name>] timeout_minutes`, else the
skill's `timeout_minutes`, else 10 minutes (5 for a `small` skill), capped at
120 minutes except for `--timeout` (at least 1s); on Actions it is also cut to what the job
has left. omp gets it as `$AEON_RUN_DEADLINE` (UTC, RFC 3339) and
`$AEON_RUN_TIMEOUT_MINUTES`, so a long skill paces itself to the real
limit.

A skill can start a whole engine run from its own shell (`aeon run` in a
throwaway sub-workspace, as scanner-recall and injection-drill do). The nested
run's ledger dies with that sub-workspace, so it reports to the run that
started it through `$AEON_PARENT_USAGE_FILE` (the parent's
`.aeon/<run-id>/nested.jsonl`): its spend is added to the parent's
`cost_usd` and kept under `nested_runs` on the parent's record, so the daily
cost cap and `aeon usage` count it; it counts toward the parent's
`max_run_cost_usd` as soon as it exits and is never given a larger bound
(`$AEON_PARENT_MAX_RUN_COST_USD`); and its model calls appear in the
parent's Langfuse trace as a `nested run: <skill>` span under the tool call
that ran it. A run in the parent's own workspace (a delegated child) has its
own record there and is not reported twice.

Write scope is a post-run integrity check, not a sandbox. Default `own-memory`
(`output/<skill>/`, `memory/skills/<skill>/`, `memory/<skill>/`, that run's
event `memory/events/<run-id>.json`, and `memory/logs/`); illegal writes are
reverted after the fact. No change to `aeon.toml` made while a local run is
in flight is ever applied silently, whoever made it: the file is restored as
the run started, and the changed version is held under `held/` beside
`daemon.env` (outside the workspace, where no run writes, and unreadable to
a sandboxed run). `aeon status` and
`aeon doctor` list it, an alert goes to the notification channel if one is
set up, and you apply it with `aeon daemon trust-config --held` (refused if
`aeon.toml` changed again since; `--drop-held` discards it). Who made the
edit only decides blame: when one of the run's tool calls (omp's log of every
call and its arguments) names `aeon.toml`, or a `.toml` from a shell command,
the run wrote it, which is a scope violation and fails the run; so does a
changed `aeon.toml` that no longer loads. Otherwise,
including a run with no tool log (a `bash` runtime skill), the run is not
blamed and its record says "operator edit held" in `config_edit`. On Actions
any `aeon.toml` write stays a plain violation. The omp child gets an allowlist, not the whole
environment: provider keys for the resolved provider, `GH_TOKEN` only when the
skill declares `repository_read`/`repository_write` and that capability is
granted, plus the env names a skill lists in `skill.toml` `secrets`. GitHub, git
and ssh credentials (`GH_TOKEN`, `GITHUB_TOKEN`, `GH_GLOBAL`, `GH_CONFIG_DIR`,
`GIT_ASKPASS`, `SSH_AUTH_SOCK` and similar), and GitLab's (`GITLAB_TOKEN`,
`GITLAB_ACCESS_TOKEN`, `GITLAB_PRIVATE_TOKEN`, `CI_JOB_TOKEN`, `GLAB_CONFIG_DIR`),
need that grant even when listed in
`secrets`; the run record names any it withheld under `withheld_secrets`, and
`doctor` flags the skill. Model-provider credentials (`ANTHROPIC_*`,
`CLAUDE_CODE_OAUTH_TOKEN`, `OPENAI_*`, `OPENROUTER_API_KEY`, `XAI_*`,
`AEON_OAUTH_*`, `AEON_TOKEN_*` and every other provider key omp reads)
listed in `secrets` are withheld the same way unless a grant with the
`model_credentials` capability covers them; its `targets` name the providers
it allows (`targets = ["anthropic", "openrouter"]`, none = every provider).
A target covers every key of that vendor, the API key of omp's own provider
for it as well as its login's: `openai-codex` (or `openai`) lets
`OPENAI_API_KEY` through, `google-gemini-cli` (or `google`) `GEMINI_API_KEY`,
`minimax-code` (or `minimax`) `MINIMAX_API_KEY`, `kimi-code` (or `moonshot`)
`KIMI_API_KEY` and `MOONSHOT_API_KEY`, `zai-coding-plan` (or `zai`)
`ZAI_API_KEY`, `vercel-ai-gateway` `AI_GATEWAY_API_KEY`. A
skill never declares that capability, it only lists the key. The run's own
provider credential reaches omp either way, as the engine's login, and the
skill is told not to use it. A local omp login is never handed to a skill, so
a granted key must also be set on the laptop for a local run to use it
(`doctor` names the gap; for Claude, a `claude setup-token` value via `secrets
set CLAUDE_CODE_OAUTH_TOKEN`). Telegram and Slack secrets never reach omp. The
canonical result is written to `output/<skill>/`; channels render from that
file. Skills never send messages themselves.

omp runs with an isolated `$HOME`: a private dir per workspace, profile and
real home, under `$XDG_RUNTIME_DIR/aeon-omp` on Linux when set, else
`<temp dir>/aeon-omp-<uid>`. That parent must be yours and mode 0700; if
another user created it or it is open to others, the run is refused (remove it,
or point `TMPDIR` at a private dir) rather than run with a home someone else
can plant files in. omp's daemon database there (it holds the run's env,
provider key included) is removed when the run ends (after waiting a few
seconds for omp's daemon to exit), or by the next run in any workspace if the
daemon was still up. Under the sandbox the whole parent is unreadable and only
the run's own home is reopened, so a run never reads another workspace's
daemon state. A home whose `.omp` a run replaced with a link (say, to your
real `~/.omp`) is rebuilt, never cleaned through the link, and dotfiles a run
leaves at the top of its home (`.bashrc`, `.gitconfig`, `.curlrc`, `.config/`)
are removed before the next run. A skill's shell can still name your
real one (`HOME=/Users/you gh auth token`, `security find-generic-password`,
`pass show`, mail through `/usr/sbin/sendmail`). On macOS, `[sandbox] mode =
"macos"` launches omp, and every tool and MCP server it starts, under
`sandbox-exec` with a generated profile that denies reads of `~/.config` (a run
gets an empty config dir of its own), `~/.ssh`, `~/.password-store`, `~/.gnupg`,
`~/Library/Keychains`, `~/Library/Cookies`, `~/.netrc`, `~/.git-credentials`,
the other agents' logins (`~/.claude`, `~/.codex`, `~/.gemini`, `~/.cursor`),
cloud and registry tokens (`~/.aws`, `~/.azure`, `~/.docker`, `~/.kube`,
`~/.railway`, `~/.vercel`, `~/.npmrc`, `~/.pypirc` and similar), shell and
REPL histories (`~/.zsh_history`, `~/.bash_history`, `~/.local/share/fish`,
`~/.python_history`, `~/.ipython`, `~/.local/state`, hishtory and McFly,
`$HISTFILE`, `$ZDOTDIR/.zsh_history` and similar, where a pasted `export TOKEN=...`
often sits), the browsers'
profiles and the `[computer_use] profile_dir`, denies running `security`, `ssh`, `scp`, `sftp`,
`ssh-add`, `git-credential-osxkeychain`, `pass`, `gpg`, `sendmail` and `mail`,
denies connecting to the ssh agent (`$SSH_AUTH_SOCK` and macOS's own launchd
agent socket), and denies outbound TCP to ports 25, 465, 587 and 2525.
It also denies writes where a later unsandboxed process runs or loads code:
the top-level dotfiles in your home (`~/.gitconfig`, shell rc files,
`~/.npmrc`), `~/.config`, `~/.local/bin` and the other user bin dirs, every
dir on the engine's PATH, the Homebrew prefixes, the config of other agents
and CLIs (`~/.claude`, `~/.codex`, `~/.docker`, `~/.aws`...) and
`~/Library/LaunchAgents`. Whatever the sandbox, the engine's own git commands
force their settings on the command line (no hooks, fsmonitor, signing,
custom ssh, pager, editor, askpass or global attributes file), so a planted
`~/.gitconfig` cannot make its commit or push run a program. On git 2.40 or
later they also read `.gitattributes` from an empty tree, so no filter, merge or
diff driver runs; an older git keeps the in-tree `.gitattributes` and
`aeon doctor` warns: upgrade git. Everything else (the workspace, toolchains, git over HTTPS, MCP servers, the
network) works as before, and a repository grant still hands the run its token
through the environment. It applies to local macOS runs only.

**Default: on with outbound off.** When neither `[sandbox] mode` nor
`[skills.<name>] sandbox` is set, a local run on macOS (with
`/usr/bin/sandbox-exec`) is sandboxed while `[security] outbound` is `off` (the
default) or `approve`. Outbound off strips the credentials from a run's
environment, but a prompt-injected skill can still name your real logins on
purpose (`GH_CONFIG_DIR=~/.config/gh gh auth token`, `HOME=/Users/you gh ...`,
`security find-generic-password -s gh:github.com -w`, `ssh -i ~/.ssh/<key>`,
`git credential-osxkeychain`, `~/.netrc`); only the sandbox denies those. With
`outbound = "on"` it stays off unless you set it. Off macOS, or without
`sandbox-exec`, nothing changes and `doctor` warns that this gap is open there.
An explicit setting always wins: opt out with `[sandbox] mode = "off"` for every
skill, or `[skills.<name>] sandbox = "off"` for one (for example a skill whose
MCP server needs your keychain or ssh). `doctor` shows which skills get the
sandbox and why. Where an explicit mode cannot apply (another OS, an Actions
run, or a shell already inside `sandbox-exec`, which macOS will not nest) the
run proceeds without it and its record says `sandbox: unsupported: ...`, unless
`[sandbox] required = true`, which refuses the run instead. `required` guards
an explicit mode only: with no mode set, off macOS there is no sandbox to
require, so the run goes on unsandboxed, its record says `sandbox: none: ...`
and `doctor` warns; set `[sandbox] mode = "macos"` to have such runs refused.
A local computer-use run is never sandboxed:
Chrome's own sandbox cannot start inside `sandbox-exec`, and Aeon Next does not
turn Chrome's sandbox off, so use a remote `computer_use` backend for a skill
that must stay sandboxed. Because of that, a `computer_use` skill may not
declare tools that run code (`bash`, `python`, `eval`, `task`, `ssh`...): the
manifest fails to load. Its browser server's command, like every tool server's,
must be on PATH outside the workspace or an absolute path outside it, since the
pre-run probe starts it unsandboxed. omp's own `~/.omp` stays readable (the run
links its profile from there), as does the run's own provider key. `[skills.<name>] sandbox` overrides the mode per
skill. Recommended for the security and crypto packs on a laptop (the default
covers them with outbound off); `doctor` suggests it when they run locally
without it.

### Outbound switch (security)

`[security] outbound` decides whether a skill run may contact a third party on
its own. `"off"` (the default, and what an unset value means) is for a vuln
instance that must never reach a maintainer: the engine withholds the
credentials that would let it (the `GH_GLOBAL` cross-repo PAT, GitLab tokens,
the email transports `RESEND_*`/`SENDGRID_API_KEY`/`POSTMARK_API_TOKEN`/`SMTP_*`,
and on a laptop the operator's own `gh auth token` plus the gh, git and ssh
logins stored on the machine: a local run gets an empty config home for gh and
git, no system or global git config, and ssh without the operator's keys,
config or agent), tells the model through the
system prompt and `$AEON_OUTBOUND` to stage drafts only, and then checks the
run's omp tool calls after the fact: a `gh pr create`, an issue or fork, a PVR
POST to `security-advisories/reports`, any `git push` (to origin too: the
engine publishes the run, so the agent never pushes), or a send to an email API
or over SMTP (a mailer such as `sendmail` run as a command, curl to an `smtp://`
URL, or `smtplib` in code the run executes; `grep sendmail` is only a search)
fails the run, so its output is neither published
nor delivered, and the attempt is recorded (`withheld`/`outbound tried` in the
TUI, `outbound_attempts` in the trace) and alerted. Outbound off is not a network
egress block: it withholds credentials and checks tool calls, so a run can
still open plain network connections. Reads are always allowed: a
GET of an advisory, an issue search, a clone, a dependency query, a GraphQL
query. A GraphQL body read from a file or stdin (`gh api graphql --input q.json`,
`-F query=@q.graphql`, `curl -d @q.json`) counts as a read only when the run
wrote that body itself and nothing it ran since could have changed it, and the
body holds no `mutation`; a body the check cannot see counts as a write. This is
enforced by the engine, not by trusting a skill's prompt: it holds for every
executor and every skill, whatever `arm_actions` or `auto_send` a pack sets.

Set `outbound = "on"` to let skills act externally when their own grants and
arming allow it. Installing the security pack never flips this: an instance
stays stage-only until you turn it on deliberately.

`outbound = "approve"` keeps every skill run exactly as `"off"` and adds an
engine-side dispatcher (internal/outbound, deterministic Go): each draft a skill
stages in `memory/pending-disclosures/` with `channel: pvr` or `channel: email`
becomes one approval card carrying the full text that would be sent (Telegram
Send/Decline buttons, Slack with the commands, `aeon outbound show <id>`
anywhere). A Send tap or `aeon outbound approve <id> --version <hash8>`
records a signed decision on that exact carded version; the dispatcher then
files the GitHub private vulnerability report with `GH_GLOBAL`, or emails it
through Resend (`RESEND_API_KEY`, `RESEND_FROM`, optional `RESEND_REPLY_TO`),
appends `memory/pvr-log.json` / `memory/email-log.json`, marks the draft
`submitted`/`email-sent`, and replies. A decline is marked `operator-declined` on the dispatcher's next pass.
Rules:

- Every decision is signed with `AEON_OUTBOUND_KEY` (generate it with
  `openssl rand -hex 32`, keep it in pass). A record's state never authorizes
  a send: the dispatcher sends only on a signed approve of the draft's current
  bytes that no earlier send used, so a record a run forged or pushed (no
  decision, a bad signature, another version, a used approval) is refused,
  re-carded and reported. Each card has its own random nonce and each button
  its own keyed token, so a tap on an earlier card matches nothing and a
  Decline tap never carries the Send token. An approve tap applies once per
  card (its tag in git history refuses a replay), and taps are read, signed
  and confirmed with Telegram only where the key is. On Actions the key is a
  repo secret mapped only into the dispatch job. To approve from a terminal,
  map its pass entry (`[secrets.pass] AEON_OUTBOUND_KEY = "<path>"`) and
  add `--key-from pass`, which reads it for that one command; doctor errors
  when daemon.env holds it on a machine whose skill runs are not all
  sandboxed. Optionally set `AEON_OUTBOUND_BOT_TOKEN` to a second bot in
  the same chat: only the dispatch job holds it, so the run job's bot never
  sees a disclosure tap.
- `[scheduler] owner` must be set (config refuses approve without it), and only
  that executor sends: on Actions the workflow's separate dispatch job, which
  runs after the run job on a fresh runner, only under approve; locally
  `run-due`, with the key in daemon.env, and only when the macOS sandbox
  covers every skill run (`[sandbox] mode = "macos"`, or unset on a Mac, where
  the outbound-off default turns it on), so none can read daemon.env (doctor
  errors and the dispatcher refuses otherwise). A CLI decision on any machine only
  records it and reaches the owner through git.
- The dispatch job builds the engine the workflow pins (`ENGINE_PIN`) and
  refuses a `self` pin: it never builds the instance repo's own code. The mode
  is pinned beside it (`OUTBOUND_MODE`, written by `aeon secrets
  workflow`): the run job gates the dispatch job on it, and on Actions the
  engine uses the stricter of it and aeon.toml's, so a run that pushed
  `outbound = "on"` changes nothing. The dispatch job deletes a committed
  `.aeon/` before its engine step.
- Every send is claimed on origin first. The owner pulls (a failed pull sends
  nothing; cards still go out), commits the record as `sending` with a signed
  claim that uses up the approval, and pushes that as a plain fast-forward;
  only a claim that landed is sent, and the outcome is committed and pushed
  right after. A second owner process, a re-run job or a stale checkout has
  its claim refused or sees `sending`, and a decline that reached origin first
  always wins. An approval whose claim is in the record's git history is never
  used again, even if a run put the record back. A send whose outcome is
  unknown (`sending`) or that failed is never retried on its own.
- Nothing is sent without a signed decision on the current bytes: an edit to
  a draft after its card voids that card and any approval of it, and a new card
  follows; the terminal must name the carded version. Sent, failed and
  declined stick: a re-staged draft gets a card without buttons that says the
  earlier send may have landed, and only `outbound approve <id> --version
  <hash8> --retry` sends it. The records live in `memory/outbound/`
  (committed, and pinned around every run). When two machines decided before
  a sync, the merge keeps one record: identical approvals become one send, and
  an approve against a decline resolves to the decline (unless the owner
  already sent) with an alert.
- A grant carrying the grant-only capability `outbound_send` must cover the
  draft's repo in `targets` (exact `owner/repo`; none means any repo, which
  doctor flags), its optional `recipients` (exact address or `@domain`) must
  cover an email's address, and its `max_daily_actions` caps sends per day (3
  when unset), counted from the signed claims. An email draft names exactly one
  plain address, and the card flags in bold a recipient whose domain does not
  look like the repo owner's. The send never follows an HTTP redirect.
  `outbound_dry_run = true` holds approved drafts instead of sending; `outbound
  approve ... --dry-run` prints the exact request and changes nothing.
- A draft must name its channel. One with no `channel:` is listed as unrouted,
  flagged by doctor and noticed once on the channels, and never guessed at or
  sent; `portal`, `public-pr` and any other channel are listed as manual. A pvr
  or email draft that cannot be sent as written (a key set twice, a control or
  bidi character in the title, subject or recipient, an ecosystem GitHub does
  not take, a summary over 1024 characters) is listed as blocked and noticed
  once per version.

Under `"off"` and `"approve"` no outbound key (`GH_GLOBAL`, `RESEND_*`,
`SENDGRID_API_KEY`, `POSTMARK_API_TOKEN`, `SMTP_*`, GitLab tokens) is mapped
into any step of the workflow's run job: `secrets workflow` leaves them out of
Run skill, under approve the dispatcher's keys go only to the dispatch job,
and doctor flags one still mapped in the run job. Reads keep using
`AEON_GH_READ_TOKEN` locally and `github.token` on Actions. Under `"on"` the
mapping is unchanged.

```bash
aeon outbound [list]                  # staged drafts and their state
aeon outbound show <id>               # the current card, full text and version
aeon outbound approve <id> --version <hash8> [--retry] [--dry-run] [--by <name>] [--key-from pass] [--no-git]
aeon outbound reject <id> [--by <name>] [--key-from pass] [--no-git]
aeon outbound dispatch [--dry-run] [--no-git]   # the owner's send pass; run-due and the workflow call it
```

`--by` names who decided (default `AEON_OPERATOR`). `dispatch` is what the
schedule owner runs each tick: it reads card taps, sends approved drafts and
cards new ones. `--dry-run` prints what it would send and changes nothing;
`--no-git` cards but sends nothing, since a send needs its claim on origin.

A local run with outbound off still needs a token for authenticated GitHub
reads (the keyless limit is low). Export `AEON_GH_READ_TOKEN` to a
fine-grained, read-only PAT; the engine maps it to `GH_TOKEN` for the run and to
nothing that can write. Without it, reads go keyless. On Actions `GH_TOKEN`
stays `github.token`, the job's own instance-scoped token: by GitHub's design it
can write only to the repository the workflow runs in, never fork, open a PR on,
or file an advisory against another repo, so it is left in place even with
outbound off. Residual risk outbound off does not cover: the run's own model
provider key (the engine's credential, which a skill could misuse to call a
model) and a token the model finds in scanned code and passes to `curl` itself;
`[sandbox] mode = "macos"` and giving `bash` only to trusted skills remain the
backstops for those.

The local daemon's keys (Telegram and Slack, provider API keys) live in
`daemon.env` outside the workspace, in a 0700 per-workspace folder under your
user config dir (`~/Library/Application Support/aeon/<hash>/` on macOS,
`~/.config/aeon/<hash>/` on Linux), file mode 0600. An older
`.aeon/daemon.env` in the workspace is no longer read: anything in the
workspace can come from the repo (a skill run can commit `.aeon/`, or
`.aeon` as a symlink into a directory it controls). `doctor` names one that
is still there; move its keys with `aeon secrets set NAME`. It also flags
anything git tracks under `.aeon/`. On Actions no `daemon.env` is read at
all; the workflow maps every key. A `daemon.env` only sets credentials: names
that change what a process runs, trusts or talks to (`GIT_*`, `LD_*`, `DYLD_*`,
`*_PROXY`, `*_BASE_URL`, `*_API_BASE`, `PATH`, `BASH_ENV`, CA bundles and the
like) are never loaded from it. The LaunchAgent's shell does not export it
either: the engine loads it itself, and the launcher reads only
`AEON_SOURCE_TOKEN` from it. A skill runs as you, so the file mode does not stop it: the
macOS sandbox denies that folder (and the old path), and without the sandbox a
skill with `read` or `bash` can still open it. Every value in it is masked from
what a run commits or sends, whatever the provider, and `doctor` warns while
skills this machine schedules (see `[scheduler] owner`) run unsandboxed next
to it. A child a skill starts with `aeon
delegate` does not send anything itself: its result, its provider and run
failure alerts and its approval card are queued, and the parent run sends them
after its own omp call, so the child never needs the channel keys. A queued
approval card is rebuilt from the child's record, so its buttons still approve
the child's run, and a card whose approval was already decided is dropped.

The engine itself holds every key it loaded, and a skill's shell runs as the
same user under it. On Linux any process of a user can read another's
environment and memory through `/proc`, so the engine makes itself
non-dumpable at start: a non-root skill can no longer read
`/proc/$PPID/environ` (or its memory) from omp's tree. Root still can, so on a
GitHub-hosted runner, where every step has sudo, the job's secrets stay
readable (see [Actions](actions.md)). Helpers the engine starts during a run
(sqlite3, ps) and toolchain installs get only the base env, never its keys.

The model login has the same limit. omp needs the run profile's vault
(`~/.omp/profiles/<profile>/agent/agent.db`, or `~/.omp/agent/agent.db` on the
default profile) to call the model, so any skill with `bash` can read every
login stored in it, refresh tokens included, not only the run's own provider,
sandbox or not. Keep a separate omp profile holding only the logins skills
need. Its token values
are masked from output, but masking does not stop a skill from using or
sending them out over the network. The real fix is to run skills as a separate
user or in a container, which Aeon Next does not do yet; until then, give `bash`
only to skills you trust, or pin untrusted ones to `runtime = "actions"`.

A skill run on Actions can push to the instance repo. The run job holds
`github.token` with contents and pull-request write, and a skill there has
sudo, so it can read that token from the engine's process and push straight to
main, past the write scope and the proposal review: changed skills, scripts,
`aeon.toml` or `soul/`. Only the workflow itself is out of reach (the token has
no workflows permission), which is why the engine pin and the outbound mode
live there. Two guards cover the rest on your own machine: before every local
tick the daemon compares the security settings of `aeon.toml` (outbound,
sandbox, grants, secrets, per-skill runtime and sandbox, maintenance gate,
tools, computer use, `[actions]`, scheduler owner) with what it ran under
before the pull, and a pull that changed them is held, so no local run starts
until you review it and run `aeon daemon trust-config` (or revert it);
and on Actions the stricter of the workflow's outbound mode and `aeon.toml`'s
holds. A changed `SKILL.md`, `skill.toml` or script is not held: treat a
prompt-injectable skill on Actions as able to change what later runs do, keep
skills that read untrusted input free of secrets they do not need, and review
`git log` on the instance repo.
