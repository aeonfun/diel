# Contributing

Bug fixes, new skills and doc fixes are all welcome. Small, focused pull
requests are easiest to review.
Everyone taking part follows the [Code of Conduct](CODE_OF_CONDUCT.md).

## Before you start

- For a bug, open an issue with `diel --version`, your OS, and the steps to
  reproduce it, unless the fix is small enough to send straight away.
- For a security problem, do not open an issue: see [SECURITY.md](SECURITY.md).
- For a larger change (a new command, a config key, a change to how runs are
  guarded), open an issue first so we can agree on the shape.

## Try a change

This repo is the engine source, not an instance. Scaffold a workspace outside
the repo and run the fresh build there:

```bash
./dev.sh init /tmp/ws
cd /tmp/ws && <repo>/dev.sh doctor
```

Built-in skills live in `internal/scaffold/templates/` (the only copy: edit
them there). Optional packs live in `examples/`. The layout is in
[AGENTS.md](AGENTS.md).

## Checks

Run what the required `go` check runs before you push:

```bash
test -z "$(gofmt -l .)"
go vet ./...
for t in live e2e emulated eval; do go vet -tags $t ./...; done
go test ./...
```

`go test -tags e2e ./test/e2e/` drives the built binary against a fake omp,
offline. The `live` and `eval` suites spend real model tokens; you do not need
to run them. More in [Development and tests](docs/development.md).

## Style

- Match the code around your change, and keep comments as sparse as the file
  you are in.
- Plain words in docs and messages; no em or en dashes anywhere (code,
  comments, docs, commit messages).
- Every omp download in `.github/workflows/` and the scaffold workflow template
  stays on `internal/omp` `PinnedVersion` (a test checks it).
- Add or update a test with every behaviour change.

## Skills that touch other people

A skill that contacts a third party (opens a pull request or issue, files a
report, sends an email or message, probes a host) must stay behind
`[security] outbound` and only act on targets the operator listed. Pull
requests that add unattended outreach or scanning of hosts the operator does
not own will not be merged.

By contributing you agree your work is released under the [MIT
license](LICENSE).
