# Aeon Next Codex plugin

Thin wrapper around the `aeon` CLI. It does not replace Aeon Next execution.

The only required file is `.codex-plugin/plugin.json`. Skills teach Codex to shell out to `aeon`.

Needs `aeon` on your PATH first:
`curl -fsSL https://raw.githubusercontent.com/aeonfun/aeon-next/main/install.sh | sh`.
While the repo is private (for now) that URL returns 404: with a `gh auth login`
that can read it, run `gh api repos/aeonfun/aeon-next/contents/install.sh -H 'Accept: application/vnd.github.raw' | sh`
([details](../../docs/install.md#while-the-repo-is-private)).

Install from GitHub:

```bash
codex plugin marketplace add aeonfun/aeon-next
codex plugin add aeon@aeon
```

Or from a checkout of this repo (its root holds the Codex marketplace,
`.agents/plugins/marketplace.json`): `codex plugin marketplace add .`, then the
same `add` line.

What it adds: the `aeon-operator` skill, which has Codex run Aeon Next
through the CLI (`aeon status`, `aeon run <skill>`, `aeon doctor`
and so on) from inside an instance folder, instead of editing files or calling
omp itself.
