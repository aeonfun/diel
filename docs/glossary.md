# Words used here

Short meanings for the terms the README and docs use. Each links to where it
is explained in full.

| Word | What it means |
| --- | --- |
| **omp** | [oh-my-pi](https://github.com/can1357/oh-my-pi), an open-source coding-agent CLI. It is the agent loop that does the work in a run: it talks to the model and uses the tools. The installer fetches the exact omp version Aeon Next is tested with (`aeon omp status`). You never run it yourself. |
| **instance** (workspace) | The folder `aeon init` makes: `aeon.toml`, `skills/`, `memory/`, `output/`. One agent. It can live on your laptop, in a GitHub repo, or both. |
| **skill** | One job the agent can do: a folder in `skills/` with a `SKILL.md` prompt and a `skill.toml` manifest (model size, tools, what it may change). `aeon skills` lists them. |
| **pack** | An optional group of skills you add with `aeon pack install <name>`, for example `security` or `crypto`. Skills from a pack install turned off. [Packs](packs.md). |
| **write scope** | What files a skill's run may change (`write_scope` in `skill.toml`, `own-memory` by default: its own output and memory). After the run, any change outside it is undone and the run is flagged. [What a run is](runs.md). |
| **run record** | The file Aeon Next keeps for every run, in `memory/events/`: its state, whether the skill succeeded, the scope check, the git push, the message sent, the score, cost and errors. It is the real answer to "did it work", not an exit code or a green check. `aeon status <run-id>` shows one. |
| **tick** | One pass of the scheduler (`aeon run-due`): it starts the skills that are due, retries lost runs and sends queued messages. On GitHub Actions a tick is one workflow run; locally the daemon or your cron starts it. |
| **schedule** | When a skill runs on its own: a 5-field cron line in `[skills.<name>] schedule`, read in `[scheduler] timezone`. |
| **provider** | Who serves the model: `anthropic` (Claude), `openai-codex` (ChatGPT), `xai-oauth` (Grok), `openrouter` and more. Set in `[omp] provider`; `aeon auth providers` lists them all. [Models and providers](models.md). |
| **coding-plan subscription** | A monthly AI plan you sign in to (Claude Pro or Max, ChatGPT, Grok...) instead of paying per call with an API key. `aeon auth login` signs in to one. |
| **tiers** | The three model sizes a skill asks for: `top`, `standard` and `small`. `[models]` picks the model for each. |
| **cascade** | The fallback order of providers (`[cascade] order`). When one is down, rate-limited or out of quota, the run moves to the next. [When a provider fails](models.md#when-a-provider-fails). |
| **circuit breaker** | After 3 unattended failures in a row (`[scheduler] circuit_fails`), a skill's scheduled runs pause for 6 hours (`circuit_pause_hours`). `aeon circuit` shows paused skills; `aeon circuit reset <skill>` ends the pause once you fixed it. |
| **grant** | A permission you give skills in `aeon.toml` under `[grants.<name>]`: `capabilities` (for example `repository_read` to get a GitHub token) and optional `targets` (which repos or providers). A skill that needs a capability with no matching grant runs without it, and `doctor` says so. `aeon grants` lists them. |
| **outbound** | Whether a skill may contact third parties on its own (send email, open issues elsewhere): `[security] outbound`, `off` by default. `approve` keeps drafts until you approve each one. [Outbound switch](runs.md#outbound-switch-security). |
| **channel** | Where results are sent: Telegram or Slack. [Channels](channels.md). |
| **owner** (scheduler owner) | Which machine runs the schedule when an instance lives both on your laptop and on Actions: `[scheduler] owner = "actions"` or `"local"`, so a skill never runs twice. [Actions](actions.md). |
| **engine pin** | The Aeon Next version GitHub Actions builds, set at the top of `.github/workflows/aeon.yml`. `aeon update` moves it. [Updating](updating.md). |
| **heartbeat** (the skill) | The tiny built-in test skill: it writes `HEARTBEAT_OK`. `aeon run heartbeat` proves the setup works. |
| **heartbeat loop** (`[heartbeat]`) | A different thing with the same name: an advanced, self-directed loop that runs the `monolith` skill and picks its own work. Off by default. Turning on `[heartbeat]` does not schedule the heartbeat skill. |
| **RISE** | The score `aeon rank` uses to order proposed work (impact points, then total). [Ranking work](operating.md#ranking-work-rise). |
| **thinker, worker, verifier** | A label for a skill's part in a chain of runs (`role`): a thinker plans, a worker does the work (the default), a verifier checks another run's work. [Configuration](configuration.md). |
