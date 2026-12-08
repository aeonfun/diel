---
description: Run one Aeon Next skill via the CLI
argument-hint: "<skill>"
---

Run an Aeon Next skill. Aeon Next is the orchestrator. omp is the agent loop Aeon Next execs. You are not that loop.

```bash
aeon run $ARGUMENTS
```

If $ARGUMENTS is empty, ask which skill. After it exits, `aeon status` for the ledger row.
