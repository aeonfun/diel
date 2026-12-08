#!/bin/sh
# dev.sh - always rebuild from source before running, so you never test a stale
# binary. `./dev.sh` opens the TUI; `./dev.sh <cmd> [args...]` runs any
# subcommand freshly built. It builds from this checkout but runs in the
# directory you call it from, so point it at a workspace (this repo is not one):
# `cd /tmp/ws && ~/src/aeon/dev.sh doctor`. The TUI header shows the git SHA
# (it matches `git rev-parse --short HEAD`, with a "-dirty" suffix when the tree
# has uncommitted changes), so you can confirm at a glance that the build is fresh.
set -e
src="$(cd "$(dirname "$0")" && pwd)"
bin="$(mktemp -t aeon-dev.XXXXXX)"
trap 'rm -f "$bin"' EXIT
(cd "$src" && go build -o "$bin" ./cmd/aeon)
"$bin" "${@:-tui}"
