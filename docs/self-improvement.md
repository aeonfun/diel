# Self-improvement skills

Five built-in skills let an instance notice what goes wrong and propose fixes
to itself. All are off in a fresh install; turn one on with
`diel pack enable <name>` after reading its `skills/<name>/SKILL.md`. None of
them merges anything: the most they do is open a pull request for you.

| Skill | Default schedule (UTC) | What it does | Writes |
| --- | --- | --- | --- |
| `improve` | daily 08:30 | merges the notes runs left into one backlog, reminds you of what only you can do, hands the top skill fix to `evolve` | `memory/improve/backlog.md`, `output/improve/` |
| `evolve` | weekly, Monday 18:00 | makes one small edit to one skill file and proposes it as a pull request | one `skills/<name>/SKILL.md` (via a PR) |
| `skill-health` | weekly, Monday 16:00 | narrates the skill ranking the engine already wrote | `output/skill-health/`, `memory/skills/skill-health/` |
| `search-skill` | on demand | looks for public skill packs or skill ideas for a need you name | `memory/skills/search-skill/candidates.md` |
| `learning-loop` | on demand | tutors you on a topic, keeping the course in files | `memory/skills/learning-loop/courses/` |

The schedules are the `diel.toml` defaults, in the time zone set there; an
empty schedule runs only with `diel run <name>`.

## The improve, evolve loop

1. **Runs leave notes.** A run can report what went wrong or what needs you;
   a failed run gets a `run_failed` note from the engine. Each run's notes land
   in `memory/improve/inbox/`.
2. **`improve` merges them** into `memory/improve/backlog.md`: one row per
   problem, with a count and the run ids as evidence. Rows go in one of two
   lists:
   - **Needs you** (`N-<n>`): only you can do it (a secret or login, money,
     a send or disclosure decision, or any change to `diel.toml`,
     `STRATEGY.md`, `AGENTS.md`, `soul/`, `.github/`, grants, schedules or the
     engine). Its card on Telegram or Slack names the file and the exact
     change, and it reminds you again every 3 days at most.
   - **Improve** (`I-<n>`): a fix that is one edit to one skill file.
3. **Handoff.** When an Improve item was seen at least twice, `improve` hands
   it to `evolve` (one per run, marked `proposed`). This needs
   `[skills.evolve]` enabled and `[maintenance] allow_prs = true`; otherwise
   the item stays `open` and the result says it is ready.
4. **`evolve` proposes it.** It makes exactly one small edit to that skill
   file and Diel opens a pull request. Auto-merge is always off: you
   review and merge it, or close it. Write `wontfix` in the item's status to
   stop it coming back.
5. **Closing.** An item closes once its skill has succeeded twice since it was
   last seen, with no new matching note and no mention of the problem in the
   skill's last outputs.
6. **Pausing.** While an item's skill has `enabled = false` in `diel.toml`, the
   item is `paused`: no reminder and no handoff. It opens again when you turn
   the skill back on.

On its own weekly run (no handoff), `evolve` picks the worst flag in the
skill-health ranking (`low_score` or `failing`), then the top open Improve
item, then a skill missing its `## Do not` section, and stops with
`EVOLVE_OK - nothing to propose` when there is nothing backed by evidence.

## Skill health

The engine scores runs and writes `memory/skill-health/ranking.md` and
`ranking.json`; `diel health` shows the same ranking locally. The
`skill-health` skill only narrates it: rank, flags, one next step per flag.
A skill under **Unscored** has no score in the window (quiet all-clear runs
are not graded), which is not the same as a low score. `evolve` requires
`skill-health` (it reads its ranking): a scheduled run of a skill with
`requires` is skipped until each required skill has a score of at least
`min_score` (3), and the skip says `has no score yet` when it was never
scored. When both are due in one tick, the required skill runs first.

## Finding new skills

`search-skill` (needs the `public_web_read` grant) searches public sources for
packs or ideas matching the `--var` you give it, or your `STRATEGY.md`. It
keeps a ledger of candidates so repeated runs refine rather than repeat, and
prints the exact `diel pack install <source>` command for each pick. It never
installs anything. A need better served by a new local skill is pointed at
`skill-writer`. See [Packs](packs.md) for installing.

## Learning loop

`learning-loop` is a tutor, not part of the fix loop: give it a topic or your
answer with `diel run learning-loop --var "..."` and it keeps one course
folder per topic (mission, resources, lessons, records) under
`memory/skills/learning-loop/courses/`. It needs `public_web_read` for its
web searches.
