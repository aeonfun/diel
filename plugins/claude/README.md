# Diel Claude plugin

Thin wrapper around the `diel` CLI. It does not replace Diel execution.

Needs `diel` on your PATH first:
`curl -fsSL https://raw.githubusercontent.com/aeonfun/diel/main/install.sh | sh`.
While the repo is private (for now) that URL returns 404: with a `gh auth login`
that can read it, run `gh api repos/aeonfun/diel/contents/install.sh -H 'Accept: application/vnd.github.raw' | sh`
([details](../../docs/install.md#while-the-repo-is-private)).

Install from GitHub:

```bash
claude plugin marketplace add aeonfun/diel
claude plugin install diel@diel
```

Or from a checkout of this repo (its root holds the marketplace,
`.claude-plugin/marketplace.json`): `claude plugin marketplace add .`, then the
same `install` line.

Had the Aeon Next plugin (`aeon@aeon`)? Remove it and its marketplace first,
then install this one as above:

```bash
claude plugin uninstall aeon@aeon
claude plugin marketplace remove aeon
claude plugin marketplace add aeonfun/diel
claude plugin install diel@diel
```

What it adds, used from inside an instance folder:

- `/diel <command>` runs a Diel command (`status`, `doctor`, `skills`,
  `logs`, `pack ...` and so on); bare `/diel` shows `diel status`.
- `/diel-run <skill>` runs one skill and reports the result.
- The `diel-operator` skill, so Claude uses the CLI instead of editing
  files or calling omp itself.
