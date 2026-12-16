# Dashboard (TUI)

`diel tui` is a full-screen dashboard: the skills and runs lists and a
sidebar over a settings chat. It runs skills in-process, one at a time, under
the same run lock as the CLI. A run started while another is going (or while
the daemon holds the lock) waits in a queue, shown in the sidebar, and starts
on its own when the lock frees.

Keys in the lists: `enter` runs the selected skill (on the runs list, opens
that run's output), `v` runs it with a var, `o` output, `L` live console, `d`
detail, `t` trace, `e` permissions, `+`/`-` react, `x` enable or disable, `w`
watchdog, `ctrl+x` cancel the run, `c` chat, `p` or `ctrl+p` command palette,
`r` refresh, `ctrl+d` status sidebar, `/` filter the runs, `tab` next panel,
`?` the full key reference, `q` quit. `L` and `t` act on the selected run on
the runs list, and on the highlighted skill's latest run on the skills list. The chat has focus at start: press `tab` to reach the lists, then `?` for
every key. In the runs list `?` marks a choose-best run awaiting a pick and `!`
a run awaiting approval.

Anything that changes the workspace or reaches outside it asks `y`/`n` first
(`y` or `enter` to go ahead, `n` or `esc` to cancel): running a disabled or
`risk = "critical"` skill (from `enter`, `/run` or `/<skill>`), enable and
disable, choose, approve, reject, sync, watchdog, reconcile, run-due, tick,
resume, pack install, verify, remove and update, outbound approve and reject,
and update apply. Enable and disable also re-render the Actions workflow's
skill secret list, as `diel pack enable` does.

In the chat a line starting with `/` is a local command (`/help` lists them,
`tab` completes, `/<skill>` runs a skill); anything else goes to the settings
assistant, which may edit only `diel.toml`. Each change it makes is shown as a
diff and held until you confirm it (`y` writes and commits it as `chat: update
settings`, `n` discards it and leaves the file as it was). `up`/`down` scroll
the transcript, `ctrl+p`/`ctrl+n` recall earlier input (a recalled `/command`
keeps the popup closed so you can keep stepping) and `ctrl+r` searches it. A command that takes a run id and is
given none uses the newest run (`/detail`, `/trace`, `/logs`, `/react`,
`/console`), or for `/choose`, `/approve` and `/reject` the only run awaiting
one, and says which run it used; with several it asks for an id.

The CLI's operator commands are in the chat too: `/outbound` (list, `show`,
`approve` shows the version and the card before it records anything, `reject`),
`/provider` (status, `unpause <provider>`), `/circuit` (status, `reset
<skill>`), `/resume <run-id>`, `/pull`, `/fetch <run-id|--unpublished>`,
`/update` (check, apply, continue, abort, rollback), `/pack update [name]
[--dry-run]`, `/langfuse` (status, check, send, sync), `/daemon` (status,
install, uninstall), `/secrets` (status only), `/history`, `/approvals poll`
and `/usage --since <window>`. `/run-due` performs a full scheduler tick;
`/run-due-skills` queues only the due skills. `secrets set`, `init` and `push`
and `format` stay CLI-only.

`/model` prints the provider runs use (what `auto` resolves to on this machine)
and the model each tier runs on, then how to switch: `[omp] provider` and
`[models]` in `diel.toml` (or ask the chat to change them) for good, or
`/run <skill> --model provider/model` for one run.
