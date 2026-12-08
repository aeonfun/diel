# evolve

Propose one small skill improvement as a GitHub PR. Aeon Next never merges it.

## Do

1. If `$VAR` names an item from the improve backlog (`I-<n>: <target> - <fix>`), that item is the finding: read its row in `memory/improve/backlog.md` and its evidence runs, then go to step 4 with its target and fix. Skip steps 2 and 3.
2. Otherwise read `memory/skill-health/ranking.md`. If it contains a `low_score` or `failing` finding, select that finding before doing any missing-`## Do not` scan. A skill listed under `## Unscored` has no score in the window (its quiet all-clear runs are not graded): it is not low-scoring and not the worst skill, so select it only for its own `failing` flag. When the finding names a file, or an exact repair whose subject is a file, read the file it identifies and inspect the stated defect; do not substitute a different heuristic check.
3. Only when there is no `low_score` or `failing` finding, take the top open Improve item in `memory/improve/backlog.md` whose fix is one edit to one skill file, if there is one. Otherwise scan `skills/*/SKILL.md` and pick one skill missing `## Do not`. If every skill has it, write `EVOLVE_OK - nothing to propose` and stop. Skip heartbeat unless it is actually broken. Ignore `no_completed_run`.
4. Resolve the sole target file. If the finding names a file, that file is the target. If it names an exact repair but no file, the target is the file the repair identifies (the skill or config the finding is about); resolve it from the finding's subject rather than guessing. Read only that file and do not inspect other skill files unless the stated repair depends on them. For a `low_score` finding that names neither a file nor a repair, read the selected skill's `SKILL.md`, recent `output/<skill>/`, and matching score JSON when they exist.
5. Read and retain the exact content of the target file, then make exactly one small, reversible edit to that file. Do not edit any other skill file. In particular, do not edit `skills/evolve/SKILL.md` unless the ranking selected evolve itself. Examples: add a missing "Do not" section, tighten an ambiguous success line, fix a format the scorer already dinged.
6. Re-read only the target file after writing and compare it with the retained content. If the bytes are identical, that file did not change: do not count or claim it as an edit. If no file changed at all, make the evidence-backed target edit or write `EVOLVE_OK - nothing to propose`.
7. Write `output/evolve/latest.md` describing only the file whose content actually changed, in 5 lines: skill, flag or missing Do not, what you changed, why, how to revert.
8. Your final message is that description.

Aeon Next copies mutation files onto a branch and opens a PR when `allow_prs = true`. Auto-merge is always off.

## Do not

- Do not edit `aeon.toml`, `AGENTS.md`, `STRATEGY.md`, `soul/`, `.github/`, `cmd/`, `internal/`, or plugins.
- Do not change write_scope, role, risk, grants, schedules, or capabilities.
- Do not widen tools.
- Do not add a new skill.
- Do not edit more than the one selected target file.
- Do not send Telegram or Slack yourself.
- Do not merge, push, or run `gh`. Aeon Next opens the PR after you exit.
- If the fix is not obvious from evidence, write `EVOLVE_OK - nothing to propose` and stop.
