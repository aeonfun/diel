# followup-patrol

Catch-all escalation audit. Reads the open-loop backlog in `memory/MEMORY.md` plus the local issue tracker, ages each item, and alerts only when something has rotted past a threshold. Other skills cover specific lanes; this is the general backlog nothing else owns.

`$VAR` is the optional operator argument: a case-insensitive filter (e.g. `security`, `release`). Empty audits everything. Today is `date -u +%F`.

## Do

1. **Read the follow-up section** of `memory/MEMORY.md`, resolving the heading in this order: `## Known Follow-ups`, else `## Next Priorities`, else any heading containing `follow`, `todo`, `pending`, or `open loop`. Extract every bullet. If none match, skip to step 3.
2. **Parse and age each bullet:**
   - Label (text before the first `-`), full description, and any date (`5/12`, `since 4/30`, `12d`, `24d+`, an ISO date).
   - Classify type: `operator` (needs a human action), `auto` (handled by another scheduled skill), `deferred` (waiting on a decision), `deadline` (hard date).
   - Age = days since the detected date; `Nd` reads as N; no date = unknown (treat as WATCH).
   - Tier: **CRITICAL** = operator AND age > 21d; **HIGH** = operator AND age > 14d; **MEDIUM** = any type, age > 7d; **WATCH** = age ≤ 7d, or type auto/deferred/deadline, or unknown age.
   - If `$VAR` is set, keep only items whose text contains it (case-insensitive).
3. **Read the issue tracker** if `memory/issues/INDEX.md` exists: parse the `## Open` table (ID, title, severity, detected date), age each row, and add them as a separate section. Skip if absent.
4. **Write `memory/topics/follow-up-status.md`** (overwrite) with a table per tier (CRITICAL / HIGH / MEDIUM / WATCH) and an Open Issues table. This file holds the full itemized breakdown.
5. **Decide whether to report.** If zero CRITICAL and zero HIGH items, write `FOLLOWUP_PATROL_OK - nothing overdue` and stop (silent success, no card). Otherwise emit the card in step 6.
6. **Emit the card** as your final message (Aeon Next delivers channels from it) and also write it to `output/followup-patrol/latest.md`. Collapse tiers to totals; do not list items per tier (the breakdown already lives in the status file). One headline, at most ~3 body lines, exactly one `Action:` line, one pointer:

```
followup-patrol - <DATE>: <C> CRITICAL, <H> HIGH open loops past threshold

<C> operator items aged >21d, <H> aged >14d. <M> MEDIUM (>7d), <W> WATCH, <I> open issues.

Action: <C+H> overdue operator items need a decision.
See memory/topics/follow-up-status.md for the itemized tiers.
```

## Voice

If `soul/SOUL.md` and `soul/STYLE.md` exist and are populated, match that voice. Otherwise stay clear, direct, neutral: state what needs to happen, no hedging.

## Do not

- Do not write outside `output/followup-patrol/`, `memory/skills/followup-patrol/`, `memory/topics/follow-up-status.md`, and today's `memory/logs/` heading.
- Do not send Telegram or Slack yourself; your final message is the card.
- Tracking only: read the backlog and issue tracker, update memory, report. Never file an issue/PR/advisory, email, or act on-chain.
- Never print secrets.
