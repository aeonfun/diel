# Models and providers

## Default models

Pin models provider-qualified (`anthropic/claude-sonnet-5-5`), not bare: a bare
id is matched against omp's catalog and can silently fall back to a retired
default. A tier left empty in `[models]` runs on its provider's default. The
interactive `aeon init` offers these for the provider you pick and pins
the ones you accept; `init --provider` sets only `[omp] provider` and leaves
`[models]` empty (source of truth:
`internal/config/defaultmodels.go`, checked against the pinned omp catalog):

| provider | top | standard | small / scorer |
| --- | --- | --- | --- |
| anthropic | `claude-opus-5-5` | `claude-sonnet-5-5` | `claude-haiku-5-5` |
| openai-codex | `gpt-6-astra` | `gpt-6.1-sol` | `gpt-6-luna` |
| cursor | `claude-opus-5-5` | `claude-sonnet-5-5` | `composer-2.5-fast` |
| kimi-code | `k3` | `kimi-for-coding` | `kimi-for-coding-highspeed` |
| zai | `glm-5.3` | `glm-5-turbo` | `glm-5.3-flash` |
| xai-oauth | `grok-4.7` | `grok-4.6` | `grok-4.20-0309-non-reasoning` |
| openrouter | `anthropic/claude-opus-5.5` | `anthropic/claude-sonnet-5.5` | `anthropic/claude-haiku-5.5` |
| bankr | `claude-opus-5.5` | `claude-sonnet-5.5` | `claude-haiku-5.5` |
| github-copilot | `claude-opus-5.5` | `claude-sonnet-5.5` | `claude-haiku-4.5` |
| moonshot | `kimi-k3` | `kimi-k2.7-code` | `kimi-k2.7-code-highspeed` |
| deepseek | `deepseek-v4-pro` | `deepseek-v4-pro` | `deepseek-v4-flash` |

Each id is `<provider>/<id>`. An id the pinned omp does not list is not an
error: omp runs a near match instead (the older omp v18.6.3 ran Haiku 4.5 for
`claude-haiku-5-5`; `aeon omp status` shows the current pin, v18.8.3), and
the run records it as `model_swap`. `aeon doctor` checks every `[models]`
and per-skill pin against the catalog of the omp a run uses and prints the line
to fix a stale one.

Codex refuses security work (`code=cyber_policy`) without OpenAI's Daybreak
cyber access. Daybreak is a request field (`access_programs.cyber`, what
`codex exec --cyber-access-program daybreak_blue` sends), not a model. omp
sends it by itself only when its model cache lists it for the account and
model, which a fresh omp home (every Actions run) does not have. A skill's
`cyber_access_program = "daybreak_blue"` makes every codex request of its runs
ask for it, task children included, through an omp extension the engine writes
in the run dir; requests to other providers are left alone, and the run record
keeps `cyber_access_program`. The security and crypto pack skills set it. The
default codex top and standard models do not take it (403 "Daybreak isn't
available for this model", read as a `refusal`), so those skills carry a
`model_hints` entry that runs them on `openai-codex/gpt-6-sol`, and doctor
warns when a security skill would still run on a codex model without that
access, reading it from omp's model cache.

On OpenRouter, omp sends no output-token ceiling, so OpenRouter reserves the
model's whole completion window against the key's credit and a long run can
fail late with `402 ... fewer max_tokens`. `[models] max_output_tokens` (or
`[skills.<name>] max_output_tokens`) caps `openrouter/` runs; the value is
clamped to the model's omp catalog ceiling. Aeon Next applies it through a
per-run `models.yml` override; if your omp profile already has a `models.yml`,
it is left alone and the run logs the override to add there.

[Bankr's LLM gateway](https://docs.bankr.bot/llm-gateway/overview/) runs as
provider `bankr` on a `BANKR_API_KEY` (prepaid credits, one key for Claude, GPT,
Gemini, GLM, Kimi and more). omp has no built-in bankr provider, so a
`bankr/<id>` run gets the same per-run `models.yml`, declaring the gateway's
Anthropic Messages endpoint (it keeps prompt caching) with model ids from its
live listing (`bankr llm models`). Ids use dots (`bankr/claude-sonnet-5.5`).
Add `"bankr"` to `[cascade] order` to fall back to it, and set the
`BANKR_API_KEY` repo secret for Actions. With a `models.yml` already in your omp
profile, declare `bankr` there (`baseUrl: https://llm.bankr.bot`,
`api: anthropic-messages`, `apiKey: BANKR_API_KEY`).

Thinking level is unset by default, so every run uses omp's own default
(`high`). Set it per tier or per skill when a tier is cheap work or a skill
needs more:

```toml
[models.thinking]
small = "low"      # scorer falls back to small
top = "xhigh"

[skills.digest]
thinking = "medium"
```

Values: `off`, `minimal`, `low`, `medium`, `high`, `xhigh`, `max`, `auto`. A
skill's `thinking` wins over the tier's. omp also accepts a `:level` suffix on a
model id (`anthropic/claude-sonnet-5:low`); config that sets both a suffix and a
`thinking` for the same tier or skill is rejected, since `--thinking` would
silently override the suffix.

## Which provider auto picks

With `[omp] provider = "auto"` (the default) a run goes to a signed-in login
first (in the order Claude, ChatGPT, Cursor, Kimi, Z.ai, Grok), else the only
provider whose own key is in the environment (`OPENROUTER_API_KEY`...). Two
kinds of credential never move auto off what the instance already runs on:

- `OPENAI_API_KEY`, `GEMINI_API_KEY` and `MINIMAX_API_KEY` are the keys of
  omp's `openai`, `google` and `minimax` API providers, not a ChatGPT, Gemini
  CLI or MiniMax Code login. They are used only by a model pinned as
  `openai/...`, `google/...` or `minimax/...` (in `[models]`, a skill's
  `model`, or `--model`), and such a run is billed as an API-key run: it counts
  toward `daily_cost_cap_usd`. An instance with only one of these keys runs
  fine as long as its models are pinned to that vendor.
- `CLAUDE_CODE_OAUTH_TOKEN` (a `claude setup-token` value many people keep in
  their shell for Claude Code itself) is handed to omp as
  `ANTHROPIC_OAUTH_TOKEN`, but it only makes Claude usable: a run on
  `provider = "anthropic"` (or `claude`), a model pinned as `anthropic/...`,
  or auto when it is the only credential. With any other login or key present,
  auto keeps that one. Set `ANTHROPIC_OAUTH_TOKEN` yourself to rank the token
  like any Claude login. `aeon auth status` names the var and where it came
  from (`CLAUDE_CODE_OAUTH_TOKEN (daemon.env)` or `(environment)`).

## When a provider fails

Every failed attempt is classified, and the run record (`remedy`), the
`aeon run` summary, `aeon doctor` and an Error alert on the configured
channel say what to do. The alert goes out once per provider and class, until
that provider works again.

| Class | Typical cause | What happens | What to do |
|---|---|---|---|
| `subscription_exhausted` | Claude or Codex window used up | paused until the reset the error names (max 24h) | nothing; or add another subscription provider to `[cascade].order` |
| `auth_invalid` | expired or revoked token, `invalid_grant`, bad key | paused 6h | Actions: `aeon auth token anthropic --repo <owner/name>`; local: `aeon auth login <p>`; a key provider: rotate its key |
| `auth_missing` | no key or login for a cascade provider | not paused when there is no key or login at all (the next run uses a key as soon as it is set); paused 6h when one is there but omp cannot use it | set the key or sign in, or remove it from `[cascade].order` |
| `credits_exhausted` | OpenRouter 402 or key limit, prepaid credit gone | paused 6h | top up at https://openrouter.ai/settings/credits (or the provider's console) |
| `model_not_found` | retired or mistyped model id | falls back, no pause | repin `[models]`; for `aeon run --model`, fix the flag (doctor does not list it) |
| `rate_limited`, `quota_exceeded`, `unavailable`, `timeout` | transient | paused 10 to 30 min or retried | nothing |
| `refusal` | the model declined the work under its usage policy (`Refusal (cyber): ...`) | the run fails, no pause; with `refusal` in `[cascade] on` it falls back to the next provider, and if every provider also refuses the run is a policy skip (not a skill failure, no circuit move, no page) | narrow the target or brief, or add another provider to `[cascade].order` and `refusal` to `[cascade] on` |

A paused provider is skipped by scheduled runs (a policy skip, not a skill
failure) and moved past by the cascade; a manual `aeon run` still tries it,
and a success lifts the pause. `aeon provider` lists pauses with their fix;
`aeon provider unpause <p>` lifts one after the fix. `[cascade] on` takes
the family names above (`quota_exceeded`, `auth`, `unavailable`), which cover
the finer classes, or a finer name to narrow it. `refusal` is in no default
family and off by default; `aeon doctor` lists recent refusals.
A run whose time ran out while omp was still retrying a 429 or a 5xx (its
retry saga never recovered) is recorded as that `rate_limited` or
`unavailable`, not as a `timeout`, and is no longer told to raise
`--timeout`. The provider is paused only for a sustained pattern: two or more
retries, or a provider-requested wait of a minute or more; a single retried
blip at the very end of a slow run is labeled but not paused. When the
cascade has another provider to try, omp may spend at most a third of the
attempt's time (at least 30s) retrying a 429 or 5xx storm: the attempt then
ends as that failure and the next provider runs with the time that is left. A 429 whose `Retry-After` is longer than the whole
run leaves no trace in omp's stream and still reads as a `timeout`.

### Switch subscriptions before they fill up

Opt in to a quota check before every skill run, including manual runs and
verifiers. A run with `aeon run --model provider/model` is the exception: it
goes to the model you named with no quota check or switch (and records no
reading). The engine checks each provider's highest reported usage window,
chooses the first provider below the threshold, and records the readings and
switch reason with the run. At 95% used, 5% remains:

```toml
[omp]
provider = "anthropic"

[cascade]
order = ["anthropic", "openai-codex"]
usage_threshold_percent = 95
```

Both providers must already be authenticated. This replaces the legacy
scheduled-only subscription target/reserve gate for this workspace. Unknown
quota is never treated as 0%: the next provider with readable headroom is used.
Only when every readable provider is at its threshold or paused does the run
fall back to a provider whose quota cannot be read but that has a login (a
provider key or durable token in the environment, or a credential in the
profile vault, such as a seeded Codex login), in cascade order, recorded as
`usage_unknown`. With neither, the run is a policy skip. Every new run starts from the
preferred provider again, so it returns to Claude after its usage resets.
Error-based fallback remains active and cannot retry a provider the quota check
already found full. When a run falls back, its scorer follows the selected
provider instead of using the original provider's scorer pin.

A run is not graded by its own model unless `[models] scorer` says so: when
the scorer would fall back to a `small` pin that equals the model the run used,
it moves to the provider's scorer default. Pin `scorer` to one model when you
compare models in trials, so every run has the same judge. The run record keeps
the judge as `score_model`.

Claude setup-tokens cannot read the OAuth profile usage endpoint. When omp has
no reading for the environment token, Aeon Next sends a zero-output request to the configured Anthropic standard model and
reads its subscription quota headers. This uses a small input prompt (34 input
tokens and zero output tokens in a live Sonnet 5.5 check), counted against the
subscription. It does not need a new login or an API key. The probe also accepts
usable quota headers on a quota-limit response; a plain HTTP 429 without quota
headers stays unknown. With this setting enabled the probe is used directly;
without it the legacy gate asks the profile endpoint first and probes only when
that gives no reading.

On Actions, push a stored Codex login with
`aeon auth push-secret openai-codex --repo owner/name`; the workflow restores
it before running skills. Failed probes remain unknown, and expired login
credentials still require renewal.
