# Diel Codex plugin

Thin wrapper around the `diel` CLI. It does not replace Diel execution.

The only required file is `.codex-plugin/plugin.json`. Skills teach Codex to shell out to `diel`.

Needs `diel` on your PATH first:
`curl -fsSL https://raw.githubusercontent.com/aeonfun/diel/main/install.sh | sh`.
While the repo is private (for now) that URL returns 404: with a `gh auth login`
that can read it, run `gh api repos/aeonfun/diel/contents/install.sh -H 'Accept: application/vnd.github.raw' | sh`
([details](../../docs/install.md#while-the-repo-is-private)).

Install from GitHub:

```bash
codex plugin marketplace add aeonfun/diel
codex plugin add diel@diel
```

Or from a checkout of this repo (its root holds the Codex marketplace,
`.agents/plugins/marketplace.json`): `codex plugin marketplace add .`, then the
same `add` line.

Had the Aeon Next plugin (`aeon@aeon`)? Remove it and its marketplace first,
then add this one as above:

```bash
codex plugin remove aeon@aeon
codex plugin marketplace remove aeon
codex plugin marketplace add aeonfun/diel
codex plugin add diel@diel
```

What it adds: the `diel-operator` skill, which has Codex run Diel
through the CLI (`diel status`, `diel run <skill>`, `diel doctor`
and so on) from inside an instance folder, instead of editing files or calling
omp itself.
