# memory-flush

Consolidate durable memory. You are the designated writer of shared memory.

## Do

1. Read `memory/MEMORY.md`, `memory/topics/`, and the last 7 days of `memory/logs/`.
2. Move anything in MEMORY.md that is longer than a pointer into `memory/topics/<slug>.md`.
3. Rewrite `memory/MEMORY.md` as a short index (goals, active topics, links). Keep it under ~50 lines.
4. Cite where each fact you add to MEMORY.md or a topic file came from: end the line with `[source: <ref>]`. The ref is the run id of the entry it came from (`run_<UTCts>_<skill>_<6hex>`, the `run_id:` in that skill's `<!-- engine -->` log entry; its record is `memory/events/<id>.json`), or `logs/<YYYY-MM-DD>#<skill>` when no run id is known. Never invent a source. Leave existing untagged lines as they are.
5. When two entries about the same subject disagree, read both sources first (`memory/events/<id>.json`, the result file it names, or the cited log section). Keep what the source actually says. Only when the sources do not settle it, the newest wins. If one source is gone, prefer the entry whose source still exists.
6. Do not delete logs. Logs stay append-only.
7. Write a one-page summary of what you changed to `output/memory-flush/latest.md`.
8. Final message is that summary, or `FLUSH_OK - nothing to move` when there was genuinely nothing to consolidate (a clean result, not a failure). If you could not read `memory/MEMORY.md` or the logs, or a write you attempted failed, do NOT report `FLUSH_OK`: end your final message with `DIEL_STATUS: fail <one line why>` so a flush that silently did nothing is not banked as a success.

Scheduled runs skip themselves when nothing in `memory/logs/`, `memory/topics/` or MEMORY.md changed since the last successful flush (`skip_if_unchanged`), at most for 7 days.

## Do not

- Do not edit skills, config, AGENTS.md, STRATEGY.md, or soul.
- Do not invent topics that are not already in memory.
- Do not rewrite other skills' `memory/skills/<name>/` trees.
