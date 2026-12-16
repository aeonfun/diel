# Changelog

What changed in each Diel release. Newest first. Binaries and full notes for
each tag: [Releases](https://github.com/aeonfun/diel/releases).

History: Diel started as MiniAeon, was renamed Aeon Next, and became Diel on
2026-12-11 (versions restarted at 0.1.0 then). Its hosted sister product is
[Diel Cloud](https://github.com/aeonfun/diel-cloud).

## 1.0.0 (2026-12-15)

The first stable release, and the first with a public repo.

What Diel is at 1.0: a local-first skill runner. One Go binary (`diel`), one
config file (`diel.toml`), and skills written as Markdown (`SKILL.md` plus a
`skill.toml` manifest). It runs them on your laptop, from a background daemon
on macOS, or on your own GitHub Actions, through the
[omp](https://github.com/can1357/oh-my-pi) agent loop and any of its model
providers.

- Every run is a record in a ledger (planned, dispatched, running, completed),
  not just an exit code, and a cheap model scores each result.
- Memory and results are files in your git repo, committed by the engine.
- Guardrails: per-skill write scope (other writes are reverted), secrets by
  name only, a macOS sandbox for local runs, outbound off by default, grants
  for risky work, run limits and optional dollar caps.
- Results go to Telegram or Slack, with Approve and Reject buttons for drafts.
- Built-in skills (digest, github-monitor, heartbeat, the self-improvement
  loop and more) plus optional packs: security, crypto, growth, research,
  integrations.
- Claude Code and Codex plugins to drive an instance from the chat.

Changes since 0.1.1:

- The repo is public: the `curl` install line works with no GitHub login, and
  the engine job on Actions needs no `DIEL_SOURCE_TOKEN` for `aeonfun/diel`
  (a private fork or mirror still does).
- `diel update migrate` no longer takes an Aeon (Diel Cloud) fork's `./aeon`
  and `aeon.yml` for an Aeon Next instance (#25).
- OpenRouter requests carry the app title Diel (#26).
- Links point to `aeonfun/diel-cloud`, and the docs call the hosted product
  Diel Cloud, started with `./diel-cloud init` (#27, #28).
- Fix: on Actions, skills run with a read-only GitHub token; a separate publish job checks each commit (per skill paths, no config, skills, scripts or git files) and pushes the rest (#32).
- Fix: on Actions, the run job never gets a write token, also with `allow_prs` or a `repository_write` grant: it stages proposal pull requests, and a new prs job checks, opens and merges them on approval (#32, #34).
- Fix: on Actions, the run job, where skills run, never names a secret that
  can write the instance repo or that the engine uses (`GH_GLOBAL`,
  `GH_OPERATOR_TOKEN`, `DIEL_UPDATE_TOKEN`, `DIEL_SOURCE_TOKEN`, the outbound
  and approvals bots); `diel secrets workflow` and `diel update` remove such
  lines, and `--check` and `diel doctor` flag them (#34).
- Changed: a skill with a repository grant that works on other repos on
  Actions now gets its token from a new repo secret, `DIEL_CROSS_REPO_TOKEN`
  (as `GH_GLOBAL` in the run), not from `GH_GLOBAL`. A cross-repo-check job
  stops the tick when that token can push to the instance repo, so use a
  token that cannot: a machine account's, or a fine-grained token that leaves
  the instance repo out (#34).
- Changed: on Actions, a pull request a skill opened itself and registered is
  no longer merged from Telegram: merge it on GitHub, or run `diel approve` on
  your machine (a Reject tap is still recorded) (#32, #34).
- Changed: on Actions, Approve buttons for the self-evolution pull requests
  the prs job opens come from a second Telegram bot, `DIEL_APPROVAL_BOT_TOKEN`,
  which only that job holds; each button is signed for its pull request and
  head and works once. Without that bot the pull request is still opened and
  you merge it on GitHub; the run job's bot only notifies
  ([setup](docs/channels.md#approvals-bot-for-actions)) (#34).
- The prs job says where to merge when no approvals bot is set (#36).
- `diel secrets push DIEL_CROSS_REPO_TOKEN` reads only that name, never your `GH_GLOBAL` (#34).
- Actions: Z.ai, DeepSeek and Moonshot keys reach the run, other `[omp]` and `[cascade]` provider keys join the managed secrets block, and a new `diel auth gate` skips a tick with no model key (naming the secret) or fails it for vault-only providers (Kimi Code, GitHub Copilot) instead of a silent green run; see the providers table in [Actions](docs/actions.md) (#41).
- Telegram forum topics: `TELEGRAM_MESSAGE_THREAD_ID` is passed on Actions; per-skill `TELEGRAM_THREAD_<KEY>` names use `_` for a dash (#41).
- Security tools that `diel tool` installs (trufflehog, osv-scanner, echidna, medusa, slither, semgrep, solc) are pinned, and downloads are checked against SHA-256 (#39).
- `diel help all` lists `diel update migrate`; dead code removed; flags documented (#40).
- Docs: `CHANGELOG.md` and `llms.txt` added.

## 0.1.1 (2026-12-11)

- `scripts/release.sh` skips test fixtures and pack versions (#24).
- `diel update migrate` follow-ups: renames in edited engine files, exit 1 on
  update conflicts, MiniAeon leftovers (#23).
- README banner for Diel; CI gates drop the old aeon-next repo name (#22).

## 0.1.0 (2026-12-11)

First release under the name Diel (Aeon Next is now Diel). Versions restart
at 0.1.0.

- Binary `diel` (was `aeon`), config `diel.toml`, env and secrets `DIEL_*`,
  runtime folder `.diel/`, lockfile `diel.lock`, workflows `diel.yml` and
  `diel-secrets.yml`, plugins `diel@diel`.
- Repo moved to `aeonfun/diel`; the old address redirects.
- `diel update` never offers the old 0.7.x (Aeon Next) releases.
- `diel update migrate` moves an Aeon Next instance over; see
  [Updating](docs/updating.md).
- Fixes: refusal handling without `--confirm`, quiet engine tag fetch, the
  scorer never grades its own run.

## Before Diel

Aeon Next 0.7.1 to 0.7.3 (2026-12-08 to 2026-12-09) and the MiniAeon releases
before them shipped from the same code under the old names.
