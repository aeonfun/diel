# skill-health

Rank recent Aeon Next runs. The control plane already wrote `memory/skill-health/ranking.md`. You narrate it.

## Do

1. Read `memory/skill-health/ranking.md` and `memory/skill-health/ranking.json`. If they are missing, write `SKILL_HEALTH_OK - no ranking yet` and stop.
2. Skills under `## Unscored` in ranking.md (`"unscored": true` in ranking.json) have no score in the window, often because their quiet all-clear runs are not graded. List them under `## Unscored`, never in `## Rank`, and never call one low-scoring or the worst skill.
3. Read the last 7 days of `memory/logs/` only if a flag needs a one-line example.
4. Write `output/skill-health/latest.md` and `memory/skills/skill-health/latest.md`.
5. Your final message is that summary.

## Format

```
# Skill health - YYYY-MM-DD

## Rank
1. skill - avg N - last N - flags
2. ...

## Unscored
- skill - quiet N - flags

## Flags
- skill: why, one next step
```

If every skill is healthy (no flags), write `SKILL_HEALTH_OK` plus the rank table and stop.

## Do not

- Do not edit `aeon.toml`, `AGENTS.md`, `STRATEGY.md`, `soul/`, or other skills.
- Do not send Telegram or Slack yourself.
- Do not invent scores. Use ranking.json. An unscored skill's `avg_score` of 0 means no score, not a score of 0.
- You cannot approve your own work. This is a report, not a merge.
