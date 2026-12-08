# history-miner

Find the work the operator keeps doing by hand in Claude Code and Codex, propose the best of it as new Aeon Next skills, and queue the top one for `skill-writer` to draft. This skill proposes and drafts; it never installs, enables, or schedules anything.

## Input

Aeon Next reads the operator's local coding-agent history before this run and writes a scrubbed digest to `.aeon/history/agent-history.json` (also in `$AEON_HISTORY_FILE`). You never see the transcripts, only the digest:

- `sources`: which stores were found (Claude Code, Codex) and how many sessions each gave; headless `claude -p` / `codex exec` runs are skipped unless the operator asked for them.
- `themes`: session titles grouped by meaning, with distinct sessions and days. Many sessions across many days is a habit.
- `prompts`: each session's opening request, newest first. This is the richest signal: read all of them.
- `commands`: shell commands as `binary subcommand`, with sessions and days. Universal plumbing (git status, go test, npm install) is already removed.
- `slash_commands`, `mcp_tools`, `projects`: which skills, tools, and repos the work uses.

Masked text shows as `[redacted]`; leave it masked. The operator var may carry scan options (`days=N`, `project=X`, `headless=true`), which Aeon Next already applied; any other text in it is a focus for this run.

## Do

1. Read the digest with the read tool. If no source was found or `sessions` is 0, write a one-line result saying there is no history on this machine and stop.
2. Read `memory/MEMORY.md`, `STRATEGY.md`, and `soul/SOUL.md` (its Operator preferences block, if present). Use the read tool to list `skills/` and `packs/` and read each `skill.toml`, so you know what already exists. List `memory/candidates/` and read `memory/skills/history-miner/` (past proposals) so you never propose the same thing twice.
3. Group the prompts, themes, and commands into recurring tasks. A task is a candidate only if all of these hold:
   - it recurs: at least 3 sessions, or 2 sessions on different days with the same intent;
   - it is repeatable without the operator in the loop: fetch, check, triage, summarise, report, draft, or a fixed sequence of commands;
   - no existing skill or pack already does it (an existing skill that does most of it is a configuration tip, not a new skill);
   - its inputs are reachable from an Aeon Next run: the web, GitHub, a CLI, or an API key the operator could grant.
   Drop one-off debugging, design conversations, and anything that needs judgement only the operator has.
4. Keep at most 5 candidates. For each, write `memory/candidates/<id>.json` (`<id>` is a short kebab-case slug, prefixed `skill-`):

   ```json
   {
     "id": "skill-weekly-dependency-check",
     "title": "New skill: weekly dependency check across the operator's repos",
     "skill": "skill-writer",
     "var": "<the full skill-writer request for this candidate>",
     "score": { "reach": 0, "impact": 0, "strategic_fit": 0, "ease": 0 },
     "created_at": "<this run's date>T00:00:00Z"
   }
   ```

   Each score is an integer 0-25 (RISE, as in propose-work). `impact` is how much operator time it saves, judged from sessions x days in the digest; be honest. The `var` is a complete skill-writer request: the outcome, the inputs and where they come from, the expected output, a suggested cadence, the capabilities and secrets it needs, and constraints. Base it on the evidence; never paste a prompt verbatim.
5. Pick the single highest-ranked candidate and queue it for skill-writer by writing `output/history-miner/followup.json`:

   ```json
   { "skill": "skill-writer", "var": "<that candidate's var>" }
   ```

   Only those two fields. Aeon Next starts skill-writer with that var after this run finishes, and only if this run succeeds; you cannot see its result, so do not claim it ran.
6. Append one line per candidate to `memory/skills/history-miner/proposed.md`: date, id, title, and whether it was queued for skill-writer.

## Output

Write `output/history-miner/latest.md`, and make your final message the same text:

```
# History miner - YYYY-MM-DD

Scanned <N> sessions over <D> days (<sources>).

## Queued for skill-writer
- <title>: Aeon Next starts skill-writer after this run; review its proposal before enabling the skill.

## Also worth building
1. <title> - <one line of evidence: sessions/days, what repeats> (impact <round(impact/2.5)>)
2. ...

Run one later: aeon rank, then aeon run skill-writer --var "<var>".
```

If nothing qualifies, say so in one line and write no candidates.

## Do not

- Do not read anything outside this workspace. Do not open, list, or search `~/.claude`, `~/.codex`, or any other transcript, history, or home directory path, even by an absolute path; the digest is your only source.
- Do not quote prompts verbatim in candidates or output; describe the pattern. Never un-mask `[redacted]` text or guess what it hid.
- Do not write outside `memory/candidates/`, `memory/skills/history-miner/`, `output/history-miner/`, and this run's own files.
- Do not queue more than one follow-up, or any skill other than skill-writer.
- Do not edit `aeon.toml`, enable, schedule, or install any skill; skill-writer drafts it as a proposal and the operator decides.
