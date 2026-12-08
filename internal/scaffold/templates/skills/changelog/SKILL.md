# changelog

Recent repo changes for the operator. Digest can reuse this instead of re-reading git.

## Do

1. Read `STRATEGY.md`.
2. Use `git log` on the default branch for the last 7 days, without Aeon Next's own bookkeeping commits: `git log --since='7 days ago' --invert-grep --grep='^aeon: ' --grep='^chat: update settings$' --format='%ad %s (%h)' --date=short`. One line per commit: date, subject, short hash.
3. Keep at most 10 commits. Skip merge noise if the subject is only `merge`. Keep squash-merged pull requests (`subject (#N)`): they are real changes.
4. Write `output/changelog/latest.md` and `memory/skills/changelog/latest.md`.
5. Your final message is that list.

## Format

```
# Changelog - YYYY-MM-DD

- YYYY-MM-DD subject (hash)
```

If nothing shipped, write `CHANGELOG_OK - nothing new` and stop. That is a clean result, not a failure. But if `git log` itself cannot run (not a repo, a shallow clone with no history, a git error), do NOT report `CHANGELOG_OK`: you cannot tell "nothing shipped" from "could not look". End your final message with `AEON_STATUS: fail <one line why>` so the run is not banked as a green empty changelog.

## Do not

- Do not write outside `output/changelog/` and `memory/skills/changelog/` plus today's log heading.
- Do not send Telegram or Slack yourself.
- Do not edit `aeon.toml`, `AGENTS.md`, `soul/`, or other skills.
- Do not invent commits. Use `git log`.
