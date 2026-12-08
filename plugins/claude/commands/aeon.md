---
description: Run an Aeon Next CLI command in the current workspace
argument-hint: "<status|run|logs|trace|skills|due|health|doctor|approvals|outbound|usage|pack ...>"
---

Run Aeon Next through its CLI. Do not invoke omp, do not edit aeon.toml as a side path, and do not send Telegram yourself.

If $ARGUMENTS is empty, run `aeon status`.

Otherwise:

```bash
aeon $ARGUMENTS
```

The workspace must contain `aeon.toml`. If `aeon` is not on PATH, use the workspace launcher `./aeon`, or `<aeon repo>/dev.sh` from inside the workspace for a fresh source build. Never run it from the Aeon Next source repo itself: that is not a workspace.
