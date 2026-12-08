# Aeon Next Claude plugin

Thin wrapper around the `aeon` CLI. It does not replace Aeon Next execution.

Needs `aeon` on your PATH first:
`curl -fsSL https://raw.githubusercontent.com/aeonfun/aeon-next/main/install.sh | sh`.
While the repo is private (for now) that URL returns 404: with a `gh auth login`
that can read it, run `gh api repos/aeonfun/aeon-next/contents/install.sh -H 'Accept: application/vnd.github.raw' | sh`
([details](../../docs/install.md#while-the-repo-is-private)).

Install from GitHub:

```bash
claude plugin marketplace add aeonfun/aeon-next
claude plugin install aeon@aeon
```

Or from a checkout of this repo (its root holds the marketplace,
`.claude-plugin/marketplace.json`): `claude plugin marketplace add .`, then the
same `install` line.

What it adds, used from inside an instance folder:

- `/aeon <command>` runs an Aeon Next command (`status`, `doctor`, `skills`,
  `logs`, `pack ...` and so on); bare `/aeon` shows `aeon status`.
- `/aeon-run <skill>` runs one skill and reports the result.
- The `aeon-operator` skill, so Claude uses the CLI instead of editing
  files or calling omp itself.
