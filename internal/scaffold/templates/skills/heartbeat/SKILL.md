# heartbeat

Fixture skill. Proves the Aeon Next runner, write scope, ledger, and (if configured) channels.

## Do

1. Read `memory/MEMORY.md` if it exists. Do not act on it.
2. Write exactly this line to `output/heartbeat/status.txt`:

```
HEARTBEAT_OK
```

3. Overwrite `output/heartbeat/latest.md` with the same line.
4. If both writes succeeded, your final message must be exactly `HEARTBEAT_OK`.

## Do not

- Do not notify.
- Do not edit `aeon.toml`, `AGENTS.md`, `STRATEGY.md`, `soul/`, or any other skill's files.
- Do not use bash, web search, or git.
- Do not invent health findings. This is not a fleet-status skill.

If you cannot write the file, do NOT say `HEARTBEAT_OK`: end your final message with `AEON_STATUS: fail <one line why>` instead. This skill exists to catch exactly that failure, so reporting green when the write failed defeats it. Aeon Next reads that line and records the run as failed.
