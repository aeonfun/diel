# Secrets

`diel secrets` works out what this instance needs: every secret an enabled
skill lists in `skill.toml` `secrets = []`, the keys of each enabled channel,
the model login an Actions run uses, `GH_GLOBAL` when a skill with a repository
grant asks for a GitHub token (on Actions `github.token` reaches only this
repo, and in the job where skills run it only reads, see
[Actions](actions.md#how-the-jobs-are-split); there the skill's `GH_GLOBAL`
comes from the `DIEL_CROSS_REPO_TOKEN` repo secret, a token that must not be
able to push to this repo), and the engine's keys (`DIEL_SOURCE_TOKEN`, required when
`source_repo` is a private repo other than this one, such as a private fork
or mirror, see [Actions](actions.md#secrets-the-workflow-reads), `DIEL_UPDATE_TOKEN`,
`DIEL_LANGFUSE_*`). A skill cannot claim a reserved env name in `secrets`
(`PATH`, `HOME`, `BASH_ENV`, `NODE_OPTIONS`, `GITHUB_*`, `RUNNER_*`,
`ACTIONS_*`, `DIEL_*`, `GIT_*`, `INPUT_*`, `LD_*`, `DYLD_*`, ...): the
engine never maps one into a run or the workflow, and `diel doctor` names
the skill. `GH_TOKEN`, `GITHUB_TOKEN` and the other credentials a grant decides
on are unaffected.

`pass` is the secret store. `diel secrets init` sets it up once per
workspace, and from then on every change you make in `pass` reaches the repo
and `daemon.env` on its own:

```bash
diel secrets init                      # install pass/gnupg if needed, pick the folder, hook pass, send what is there
diel secrets set RESEND_API_KEY        # value on stdin: into pass, daemon.env and the repo secret
pass insert diel/myinst/RESEND_API_KEY # the same, through pass: the hook sends it
diel secrets verify                    # does the repo hold the same values? (fingerprints, never values)
diel secrets status                    # NAME | NEEDED BY | LOCAL | REPO | WORKFLOW
```

- `init` installs `pass`, `gnupg` and `pinentry-mac` with Homebrew when they
  are missing (it asks first; elsewhere it says which package to install),
  gives an empty store a gpg key (the first one you have, or a new one; gpg
  asks for its passphrase), makes the store a git repo (`pass git init`) so
  pass records each change, and sets `[secrets] pass_prefix` in `diel.toml`
  (default `diel/<repo name>`). It then adds a block to the store's
  `post-commit` hook and lists the workspace in
  `<user config dir>/diel/pass-workspaces`, copies keys already in
  `daemon.env` into pass, and sends every entry once. `--prefix P` picks the
  folder, `--no-hook` skips the hook, `--no-sync` the first send, `--yes`
  answers every question.
- The hook: pass commits every `insert`, `edit`, `generate`, `mv` and `rm`;
  the block runs `diel secrets pass-hook`, which reads what the commit
  changed and, for each registered workspace holding that entry (directly
  under its `pass_prefix`, or mapped in `[secrets.pass]`), decrypts it, merges
  it into `daemon.env` and pipes it to `gh secret set` on the repo. It prints
  one `diel: NAME -> daemon.env and owner/repo` line per entry. A removed
  entry is reported, never deleted from the repo. An existing shell
  `post-commit` hook keeps its lines; the block sits between
  `# diel:pass-hook begin` and `end`. `DIEL_PASS_HOOK=off` skips it.
- `set NAME` reads the value on stdin (hidden on a terminal), stores it in
  pass, then sends it (`--no-push` keeps it off the repo). `--from pass`
  sends an entry already in pass (`--pass-prefix P` reads `P/<NAME>`).
  `--store daemon` is the old store: `daemon.env` only, nothing pushed.
- `sync [NAMES...]` sends this instance's pass entries again, all of them or
  the ones named.
- `verify [NAMES...]` checks every secret Actions needs plus every pass entry
  of the instance. It dispatches `.github/workflows/diel-secrets.yml` with
  a one-time key; that job (no checkout, no permissions, no skill) prints
  HMAC-SHA256(key, value) cut to 16 hex characters for each secret, 4 for a
  value under 16 bytes so a short one cannot be guessed from it. The CLI
  computes the same from the value here (pass, then the environment, then
  `daemon.env`) and prints `match`, `DIFFERENT`, `missing on GitHub` or
  `missing here`; it exits 1 on a difference. When none of the names has a
  value here there is nothing to compare: it exits 1 before dispatching a
  run. `--fix` pushes this machine's value over each difference. The workflow ships with `init` and `diel
  update`; commit and push it before the first `verify`.

The commands below still work with values outside pass:

```bash
diel secrets push DIEL_CROSS_REPO_TOKEN ETHERSCAN_API_KEY --from pass   # [secrets.pass] entries to repo secrets
diel secrets push --missing --from pass --pass-prefix api/myinstance
```

- `status` never shows a value. LOCAL is the environment or `daemon.env`
  (`gh auth` when it is only your gh login; for the model login, `omp login`
  when the omp profile vault is signed in to that provider, see `diel auth
  list`), REPO comes from `gh secret list` (names only, plus the organization's
  secrets the repo can use), WORKFLOW is whether the workflow hands it to the
  run. A name ending in `?` is optional. It exits 1 when a required secret is
  missing where a skill runs. Each `[cascade].order` provider is listed as an
  optional login with the command that stores it; for `openai-codex` either
  `DIEL_TOKEN_OPENAI_CODEX` (`diel auth token`) or the vault login
  `DIEL_OAUTH_OPENAI_CODEX` (`diel auth push-secret`) counts. Repo secrets
  left from MiniAeon (`MINIAEON_*`, which Diel never reads) are listed as
  `leftover:` lines with the `DIEL_*` name to store the value under and the
  `gh secret delete` that removes them; they do not change the exit code.
- `DIEL_SOURCE_TOKEN` must be able to READ the engine source repo
  (`source_repo`), not the instance repo: a fine-grained token must select that
  engine repo with Contents: Read. `status` asks `gh` whether `source_repo` is
  private: public needs no token, private makes it required, unknown leaves it
  optional.
- `push` reads each value from the environment and `daemon.env`
  (`--from env,daemon`, the default), and from `pass` when you ask
  (`--from pass` or `--pass-prefix`; without `--pass-prefix` it reads
  `pass_prefix/<NAME>`). `--stdin` reads the value of one NAME
  from stdin instead (hidden on a terminal; piped, it needs `--yes`). It pipes
  the value to `gh secret set` on stdin, never in argv, and asks per secret on a
  terminal unless `--yes`. Name secrets, or use `--missing` (the default) or
  `--all`. `--missing` and `--all` leave channel keys out unless
  `--channels`; naming a channel key pushes it. It never pushes your own gh
  login as `GH_GLOBAL` or `DIEL_CROSS_REPO_TOKEN`: store a scoped PAT first.
  For `DIEL_CROSS_REPO_TOKEN` (what a granted skill gets as `GH_GLOBAL` on
  Actions) pick one that cannot push to this repo, such as a fine-grained
  token that leaves it out: the workflow's cross-repo-check job stops the
  tick otherwise. It is read only under its own name
  (`DIEL_CROSS_REPO_TOKEN` in the env, `daemon.env` or `[secrets.pass]`),
  never from your `GH_GLOBAL`. The target is origin unless
  `--repo owner/name`.
- Before it stores `DIEL_SOURCE_TOKEN` (or `GH_OPERATOR_TOKEN` when the
  repo has nothing ahead of it, so the build would fall back on it), `push` asks GitHub with that token for the engine source repo and
  refuses a token that cannot read it, naming the repo. `--force` pushes it
  anyway.
- `pass` paths: `[secrets] pass_prefix` is the instance's folder (`P/<NAME>`);
  `[secrets.pass]` maps a name to an entry elsewhere and wins (paths only,
  safe to commit); `--pass-prefix P` reads `P/<NAME>` for one command. The
  first line of the entry is the value.

  ```toml
  [secrets]
  pass_prefix = "diel/myinstance"

  [secrets.pass]
  RESEND_API_KEY = "api/resend"
  DIEL_CROSS_REPO_TOKEN = "api/github-pat-other-repos"
  DIEL_SOURCE_TOKEN = "api/diel-source-read"
  ```

- `daemon.env` (0600, outside the workspace) is what local runs read; `set`,
  `sync` and the hook merge into it, and so do `daemon install` and `init`,
  so keys you add survive them.

GitHub never returns a secret's value, so values go one way, from pass to the
repo; `verify` is how you check the two still agree.

How Actions gets them: the workflow maps named secrets only, never the whole
store. The Run skill step has a block between `# diel:skill-secrets begin`
and `end` that `diel secrets workflow` fills with one `NAME: ${{
secrets.NAME }}` line per skill secret an enabled skill gets on Actions (its
runtime is `actions` or `any`, and its grant lets the secret through), plus
one per `[omp] provider` or `[cascade] order` API key the template does not
already map (for example `MISTRAL_API_KEY`; see
[Providers on Actions](actions.md#providers-on-actions)). `secrets
push` and `pack enable`/`disable` refresh it; commit the workflow afterwards
(`github.token` cannot push workflow changes). `secrets workflow` also fills an
empty engine pin (it never moves one; see [Actions](actions.md)) and writes
the run job's token block (always read-only: the prs job opens and merges
pull requests, see [Actions](actions.md#how-the-jobs-are-split)). It never
maps a secret that can write this repo or that the engine uses into the run
job (`GH_GLOBAL`, `GH_OPERATOR_TOKEN`, `DIEL_UPDATE_TOKEN`,
`DIEL_SOURCE_TOKEN`, `DIEL_OUTBOUND_KEY`, `DIEL_OUTBOUND_BOT_TOKEN`,
`DIEL_APPROVAL_BOT_TOKEN`), and removes such a line it finds there.
`secrets workflow --check` exits 1 when the block is stale or missing (no
`# diel:run-token` markers), when the run job names one of those secrets,
when `[maintenance] allow_prs` is on and the workflow has no prs job, or the
pin is empty or disagrees with diel.toml, and `doctor` warns about a run job
token Diel does not manage and about a missing or unmapped secret (and fails
on an engine secret in the run job). With `allow_prs` and Telegram on,
`status` and `doctor` also list `DIEL_APPROVAL_BOT_TOKEN`, the optional
second bot whose Approve taps merge the prs job's pull requests on Actions
([setup](channels.md#approvals-bot-for-actions)). A secret a skill lists but the workflow does not map is dropped
silently on Actions when it is optional, so keep the block current. Every
value a skill lists is masked from what a run writes or sends from 4 bytes
(other credentials from 8), and so is a run of half the value or more (at
least 12 bytes) at its start or end, so a value echoed in two halves keeps at
most half readable; a slice from its middle or a split into three or more
short pieces is not caught. Credentials with a well-known shape are masked
too even when no skill declared them (a token read from a page or a file):
GitHub (`ghp_`, `gho_`, `github_pat_`...), OpenRouter (`sk-or-v1-`),
Anthropic (`sk-ant-`), OpenAI project keys, AWS key ids (`AKIA`, `ASIA`),
Slack tokens (`xoxb-`...) and webhooks, Google API keys, Stripe live keys,
GitLab, npm, Hugging Face, Groq, xAI and Telegram bot tokens, and private key
blocks. That covers the result, notifications, git commits, traces, the
scorer prompt and the Langfuse export. In a file the run changed, a
well-known shape the file already held before the run (a doc quoting an
example key, a test fixture) is left as it was, and a binary file is not
rewritten; each file the engine masked is listed in the run record
(`scrubbed_files`).
