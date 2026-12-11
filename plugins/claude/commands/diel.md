---
description: Run an Diel CLI command in the current workspace
argument-hint: "<status|run|logs|trace|skills|due|health|doctor|approvals|outbound|usage|pack ...>"
---

Run Diel through its CLI. Do not invoke omp, do not edit diel.toml as a side path, and do not send Telegram yourself.

If $ARGUMENTS is empty, run `diel status`.

Otherwise:

```bash
diel $ARGUMENTS
```

The workspace must contain `diel.toml`. If `diel` is not on PATH, use the workspace launcher `./diel`, or `<diel repo>/dev.sh` from inside the workspace for a fresh source build. Never run it from the Diel source repo itself: that is not a workspace.
