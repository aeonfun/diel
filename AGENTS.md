# Diel source

This repo is the Diel engine source (Go module `github.com/aeonfun/diel`,
binary `diel`). It is not an instance: there is no `diel.toml`, `skills/` or
`memory/` here. To try a change against a workspace, scaffold one outside the
repo (`./dev.sh init /tmp/ws`) and run the fresh build there (`cd /tmp/ws &&
<repo>/dev.sh doctor`).

## Layout

- `cmd/diel/` entry point, `internal/` engine packages, `test/` e2e, emulated,
  eval and install suites. `cmd/aeon/` is only a stub that tells old Aeon Next
  binaries and workflows to move to diel; releases do not ship it.
- `internal/scaffold/templates/` is what `diel init` writes, including the
  built-in skills. It is the only copy: edit skills there.
- `examples/` optional packs, `plugins/` the Claude and Codex wrappers (their
  marketplaces are `.claude-plugin/` and `.agents/plugins/`), `docs/` reference
  notes. `README.md` is the front page and `docs/` the user reference.

## Checks

Run what the required `go` check runs before you push:

```bash
test -z "$(gofmt -l .)"
go vet ./...
for t in live e2e emulated eval; do go vet -tags $t ./...; done
go test ./...
```

`go test -tags e2e ./test/e2e/` drives the built binary against a fake omp
(offline). The `live` and `eval` suites spend real tokens; run them only when
asked.

## Rules

- Match the surrounding code; keep comments as sparse as the file around them.
- Every omp download in `.github/workflows/` and the scaffold workflow template
  stays on `internal/omp` `PinnedVersion` (a test enforces it).
- No em or en dashes in code, comments, docs or commit messages.
