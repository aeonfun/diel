# Post-run checks

A skill opts into engine validation by adding `post_run_checks` to its
`skill.toml`. The engine checks changed files and the run trace after the model
exits, before it accepts or publishes the result. An unknown check name is an
error. The accepted names are:

| Name | Contract |
| --- | --- |
| `vulnerability-state-v1` | Reconciles scan history, coverage, findings ledger and disclosure drafts. |
| `vulnerability-evidence-v1` | Requires current-run scanner receipts and the hunter then independent-verifier trace for a completed vulnerability scan: a batch of hunter sub-agents in which at least two completed (a refused hunter does not void the rest), then an independent verifier call whose every child completed. |
| `independent-review-v1` | Requires an audit's coverage manifest to name fresh-context task hunters and a verifier. |
| `investigation-receipt-v1` | Requires the per-run receipt and recall record described below. |

Checks are opt-in. `sc-audit` declares `independent-review-v1`. No shipped
skill declares the two vulnerability checks; they are for a repository scanner
skill you add that writes evidence each run. The evidence check expects task
labels named after the skill (`<skill>:hunt` for the hunter batch,
`<skill>:verify` for the verifier) and receipts under
`output/<skill>/evidence/<run-id>/`. A skill that declares
`vulnerability-state-v1` also gets shadow mode: a var of
`shadow:<owner/repo>` runs locally with outbound off, no git publication, no
notification and no repository credentials, and keeps only writes under
`output/<skill>/` (its `shadow-*.md` comparison report is the evidence). The
investigation receipt check is not enabled by any shipped skill either. Add it
only after that skill writes both required files on every completed run.

## Investigation receipt v1

For skill `<skill>` and run ID `<run-id>`, write two regular files during that
run:

- `output/<skill>/receipt-<run-id>.json`
- `output/<skill>/recall-<run-id>.json`

Both paths must be changed by the current run. The receipt is a JSON object
with the following fields:

```json
{
  "schema": 1,
  "run_id": "<run-id>",
  "target": "owner/repo",
  "recall": {
    "path": "output/<skill>/recall-<run-id>.json",
    "sha256": "<SHA-256 of the recall file bytes>"
  },
  "sources_consulted": ["memory/findings-ledger.json"],
  "candidates": [
    {
      "fingerprint": "<unique candidate fingerprint>",
      "status": "new",
      "reason": "<why this status applies>"
    }
  ],
  "coverage": {
    "completed": ["<work finished>"],
    "resumed": [],
    "outstanding": []
  },
  "limitations": [],
  "artifacts": ["output/<skill>/latest.md"],
  "errors": []
}
```

`target` must be the canonical repository key and must match the run's repo
argument when one was provided. `sources_consulted` must contain at least one
nonblank entry. Each candidate needs a unique fingerprint, a nonblank reason,
and one of `new`, `known-confirmed`, `known-open`, `known-rejected`, or
`rejected-file-changed`. The top-level arrays `sources_consulted`,
`candidates`, `limitations`, `artifacts`, and `errors` must be arrays, even
when empty; `coverage` and `recall` must be objects. Every path in `artifacts` must
be a workspace-relative regular file. The recall file's bytes must match the
receipt's SHA-256. The engine rejects a receipt or recall file copied from an
older run.
