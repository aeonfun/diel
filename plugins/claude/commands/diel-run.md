---
description: Run one Diel skill via the CLI
argument-hint: "<skill>"
---

Run an Diel skill. Diel is the orchestrator. omp is the agent loop Diel execs. You are not that loop.

```bash
diel run $ARGUMENTS
```

If $ARGUMENTS is empty, ask which skill. After it exits, `diel status` for the ledger row.
