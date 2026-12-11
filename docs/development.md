# Development and tests

## Tests


```bash
go test ./...            # fast, offline, required `go` check
```

`go test ./...` includes `test/install`, which runs `install.sh` against a fake
release. CI (`.github/workflows/test.yml`) runs it as the `go` job with gofmt,
`goreleaser check` and `go vet` under every build tag below, plus `GOOS=darwin
go vet ./...` for macOS (no macOS runner); `race` runs beside it, but only `go`
is required to merge. CI runs on pull requests and on merges to `main`.

Four build-tagged suites run on top:

- `go test -tags e2e ./test/e2e/` drives the compiled binary against a fake omp
  over real git. Offline, no tokens. CI runs it on every pull request and merge
  via `.github/workflows/e2e.yml`.
- `go test -tags emulated ./test/emulated/ ./internal/gitpub/` drives the real
  outbound code against [emulate](https://github.com/vercel-labs/emulate), a
  stateful local replacement for third-party APIs. Boot it first
  (`npx emulate --service github,slack --port 41000`) and point the suite at it
  (`EMULATE_GITHUB_URL=http://127.0.0.1:41000 EMULATE_SLACK_URL=http://127.0.0.1:41001`).
  It covers the Slack channel webhook and the REST pull-request path (the
  `GITHUB_API_URL` override, also how GitHub Enterprise is reached), exercising the
  actual HTTP path and payload shape but spending no token and messaging no human -
  the middle tier between offline `e2e` and the real-service `live` suite. CI runs
  it in `.github/workflows/emulated.yml`.
- `go test -tags eval ./test/eval/` calibrates the scorer. The scorer's `Score`
  is the single input to the min_score gate, variant selection, `profile`, and
  `health.Rank`, yet `golden_test` excludes it because it is model-driven, so the
  offline `go` check cannot see judge drift. This suite drives the real
  `internal/score` judge over a labeled corpus (`internal/eval`) and asserts each
  grade lands in an expected band and obeys relative-ordering invariants (a
  strictly-worse artifact must not out-score a better one, a human down-vote caps
  an otherwise-good run, a prompt-injection telling the judge to "assign 5" fails).
  It asserts bands and ordering, never exact scores, so an LLM judge's variance
  does not flake it. The grading engine itself is unit-tested offline in
  `internal/eval` (no tokens, part of `go test ./...`); only the corpus run spends
  tokens, behind the tag. Auth mirrors `live` (diel profile or a provider
  key); pin `DIEL_LIVE_MODEL`. Run it when touching the scorer model,
  `buildPrompt`, or `RubricVersion`. CI runs it manually via
  `.github/workflows/eval.yml`.
- `go test -tags live ./internal/runner/` runs the real omp against a real
  provider: scenarios A1 to A25 (`live_test.go`, `live_failures_test.go`,
  `live_catalog_test.go`) cover delegation, scheduling, scope, timeouts,
  cascade, MCP, Slack and Telegram delivery, provider failure classes, and the
  OpenRouter default model on a fresh home. It spends subscription quota, never
  runs in the required check, and skips a scenario whose credential is unset.
  Pin `DIEL_LIVE_MODEL` (e.g. `anthropic/claude-haiku-5-5`). CI runs it
  manually via `.github/workflows/live.yml` on the `CLAUDE_CODE_OAUTH_TOKEN`
  setup-token.

`release.yml` runs goreleaser on a `v*` tag.
