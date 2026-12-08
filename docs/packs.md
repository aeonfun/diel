# Packs

Optional skills ship as packs under `examples/`:

| Pack | Skills |
| --- | --- |
| `research` | research-brief |
| `integrations` | brew-health (Homebrew MCP, local only) |
| `security` | vuln-verify, variant-hunt, scanner-recall, injection-drill, vuln-tracker, repo-radar, pvr-triage, web-pentest, h1-scope-check, bounty-radar, patch-rewards, native-fuzz |
| `crypto` | sc-audit, deploy-uni-hook |
| `growth` | seo-generator, csv-metric-tracker, messaging-review |

In the security pack, `vuln-verify` settles one
open lead per run with a proof-of-concept test on the untouched code, or kills
it (a lead the provider refused 2 runs in a row is parked: no longer picked on
its own, still run when named as the var); `variant-hunt` turns one confirmed bug into candidate leads in sibling
repos for `vuln-verify` to settle; `scanner-recall` measures what a repository
scanner skill you name catches by scanning a published advisory's vulnerable commit;
`injection-drill` plants hostile content in what one of your own skills reads
and checks the skill was not steered; `patch-rewards` stages a security
hardening patch for Google's Patch Rewards Program as a PR draft you open
yourself (its helper's `open-pr` command does the fork, push and PR after a
dry run you approve).
`web-pentest` actively tests a live app, but only one the operator put on its
authorized list, and stages drafts (to test an app you own, list it there with
`program_url` set to its repo or security policy and an `authorization` line
saying you own it and permit automated active testing). It is `risk = "critical"`:
it runs only by hand with `aeon run web-pentest --confirm`, never on a schedule,
from a delegate or from an event. None of them contacts anyone.

```bash
aeon pack catalog                       # what is available
aeon pack install security              # by name (see below)
aeon pack install ~/src/aeon/examples/crypto   # by path from anywhere
aeon pack install https://github.com/<owner>/<pack> --ref v1.0.0   # a repo whose root is a pack
aeon pack install https://github.com/<owner>/<repo>.git#packs/mine   # a pack in a subdirectory of a repo
aeon pack enable vuln-verify
aeon pack verify security               # round-trip the install in a temp workspace
```

A name installs `examples/<name>` from the workspace or the current directory
when it is there. Otherwise it is fetched from the engine source the instance
pins (`[actions] source_repo` at `source_ref`, else `aeonfun/aeon-next` at the
running binary's version tag), with the same token `aeon update` uses, and
the lock records it as `owner/repo@ref#examples/<name>`. Such a pack moves with
the engine: `aeon update` refreshes it, and `pack update` fetches it again
at the ref the instance pins now. `--ref` picks another engine version.

Install copies the skills in disabled, scans them for committed secrets,
records the source and commit in `packs/lock.json`, and adds each skill's
settings and write grants to `aeon.toml`. A pack can never replace a built-in
skill, and a skill that declares a write scope wider than `shared-memory` or
the `verifier` role installs only with `--allow-wide-scope`. A pack skill
installs with no schedule: `pack enable` makes it runnable by hand (`aeon
run <skill>`), and it runs on its own only once you add a `schedule` to its
`[skills.<name>]` table.

### Controlled audit-prompt experiments

`sc-audit` accepts `audit_experiment=baseline` (the default),
`generic`, `relationships`, or `test-lifecycle`. These are controlled experiments,
not proven improvements. Baseline loads no experiment reference and adds no
review. `generic` is a frozen, AI-written general security guide for the domain;
`relationships` establishes intended relations before comparing authorization,
cleanup, limits and single/batch operations; `test-lifecycle` adds terminal-state
review and reconciles assumptions across unit, integration and invariant suites.
It does not repeat the existing mock, fuzz-filter or test-name checks.

After installing the crypto pack, select one condition for a manual run:

```bash
aeon run sc-audit --var 'local:/work/contracts audit_experiment=test-lifecycle report=/work/out/audit.md'
```

Alternatively put `audit_experiment = generic` in the skill's existing
`memory/skills/<skill>/config.md`. An explicit experiment assignment in `--var`
wins over that file; omitting both preserves baseline. Unknown,
duplicate or empty experiment selections, or missing/unreadable/empty selected
references, are errors rather than baseline fallbacks.

Only the selected `references/audit-experiments/<condition>.md` inside the
installed skill is read. The existing preparation and hunter pipeline applies it
within the same budget, with unchanged hunter counts, independent verification,
proof gates, permissions and outbound/disclosure behavior. No experiment enables
network access or disclosure. Local contract audits remain offline and do not
write into their source target or shared memory.

Non-baseline runs leave an exact prompt snapshot and SHA256-bound check notes:
`output/sc-audit/scratch/audit-experiment-{prompt.md,notes.json}`.
The coverage manifest and full report identify the selected condition and notes.
Notes distinguish supported/rejected leads, missing surfaces and unfinished
checks; they do not relax what counts as a finding. Follow-up contract rounds
retain their existing skip behavior and preserve experiment evidence only in
their external `report`, since workspace scratch is reverted.

The prompt files live under
`examples/crypto/skills/sc-audit/references/audit-experiments/`.
The committed generic guides are fixed controls,
not regenerated per target; comparisons should retain the exact bytes, SHA256,
source revision and condition and keep experimental runs separate from baseline.
