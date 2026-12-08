# digest

Daily briefing for the operator: a compact metrics card plus topic signal from the public web, aligned to STRATEGY.md. The metrics card is a dashboard (always shown when configured, even when flat); the topic section is an alert (omit when there is no real signal).

## Config (defaults; override from `${var}` or `memory/skills/digest/config.md`)

```
metrics        = auto          # auto = show the card when a GitHub owner resolves; off = topic-only
metrics_owners = <operator>    # comma-separated GitHub orgs/users to summarise; empty => derive from STRATEGY.md / git remote
window         = 1             # days back for merged-PR / CI-run counts
analytics_cmd  =               # optional operator-supplied shell one-liner that prints one web-traffic line; empty => skip
```

Nothing here is hardcoded to a specific operator. If `metrics_owners` is empty, infer owners from STRATEGY.md or the repo's `git remote`; if none resolve, skip the metrics card and produce the topic briefing only.

## Do

1. Read `STRATEGY.md` and `memory/MEMORY.md`. Scan the last 3 days of `memory/logs/` and skip anything already reported.
2. **Metrics card** (skip entirely if `metrics = off` or no owner resolves). Use `gh` when `GH_TOKEN` is set (Aeon Next sets it only when a repository grant covers this run; listing it in `secrets` is not enough). Without it `gh` cannot authenticate, so read the same public data with `curl -sf "https://api.github.com/<path>"` (60 requests per hour) and skip any source that needs the token:
   - **Stars:** top repos of each owner by recent push, with total stars and the day's delta. Lead with any repo that gained stars. `gh repo list <owner> --no-archived --json nameWithOwner,stargazerCount,pushedAt` (no token: `users/<owner>/repos?sort=pushed&per_page=30`, which serves orgs too).
   - **Merged PRs / CI:** count PRs merged and workflow runs in the last `window` day(s) across those owners. Report as counts, not a list (no token: `search/issues?q=user:<owner>+is:pr+is:merged+merged:>=<date>` and `repos/<repo>/actions/runs?created=>=<date>`).
   - **Traffic:** if `analytics_cmd` is set, run it and include the single line it prints. If it errors or is unset, skip the line and note the gap once.
   - Keep every number exactly as measured. Skip any source whose tool/key is missing rather than failing the run.
3. If `output/github-monitor/latest.md` exists, treat it as native input; do not re-fetch those GitHub facts from the web.
4. **Topic section:** use `web_search` (and `read` on a few primary URLs) for current signal on the operator's priorities. `var` (if set) is the topic; otherwise use STRATEGY.md. Keep at most 5 items; each item = what happened, why it matters, one URL. If `var` is empty and STRATEGY.md is still the unedited default (it says `Status: unconfigured defaults`) or names no topic you can search for, there is no topic: skip the search and put this line under `## Top` instead: `No topic yet: write the topics to follow in STRATEGY.md, or set var = "<topic>" under [skills.digest] in aeon.toml (one run: aeon run digest --var "<topic>").`
5. Write the briefing to `output/digest/latest.md` and `memory/skills/digest/latest.md`. Your final message is that briefing verbatim (Aeon Next delivers channels) - print the full card, not a summary of it.

## Format

```
# Digest - YYYY-MM-DD

## Metrics
- stars: <repo> <total> (+<today>), ...            | flat if none moved
- merged: <N> PRs, <M> CI runs (last <window>d)
- traffic: <line from analytics_cmd>                | omit if unset

## Top
1. ... - why: ... - url
2. ...

## Watch
- ...
```

Omit empty sections. No filler intro.

## Do not

- Do not write outside `output/digest/` and `memory/skills/digest/` plus today's log heading.
- Do not send Telegram or Slack yourself.
- If the metrics card is off/empty AND there is no topic (step 4), your whole message is the `No topic yet: ...` line from step 4, not `DIGEST_OK`. If there is a topic but no real signal, write `DIGEST_OK - nothing new` and stop. If metrics are shown, always produce the card even when every number is flat.
- If you had to skip one or more metric sources because a tool or key was missing (no `GH_TOKEN`, `analytics_cmd` unset or errored), the card is not full coverage: after it, end your final message with `AEON_STATUS: partial <which sources were skipped>`. The briefing still counts as a success; the line just records that it is incomplete so a flat-looking card is not mistaken for "nothing happened".
- Never print secrets; keep any key inside `analytics_cmd`, never on a logged command line.
