# variant-hunt

Turn one already-confirmed bug into more leads. Starting from a single verified finding, variant-hunt distills its root cause into a structural signature, proves that signature re-matches the original bug, then searches sibling repositories and packages that reuse the same code for the same shape. Every match is written as a CANDIDATE for `vuln-verify` to settle, never as a vulnerability on its own: a variant is a lead until a fresh check confirms it at its own HEAD with its own proof. This skill reads and stages only; it never discloses, files, or claims a repo is vulnerable.

## Config (defaults; override from `${var}` or `memory/skills/variant-hunt/config.md`)

```
seed         =            # ${var}: a report_key (mk-...), a GHSA id (GHSA-....), or owner/repo#path/to/file.ext:line. Empty => pick the most recent verdict:confirmed row in memory/findings-ledger.json not yet variant-hunted
max_targets  = 10         # cap on reuse sites inspected this run
scope_orgs   =            # comma/space-separated GitHub orgs to prefer; empty => search all of GitHub within the seed's ecosystem
ecosystems   =            # comma/space-separated language/package ecosystems to stay within (e.g. go, npm, pip); empty => infer from the seed file
min_stars    = 25         # star floor for a reuse-site candidate
queue_top    = 3          # how many top leads to queue to vuln-verify this run
```

`${var}`, when set, is the exact seed: resolve exactly it or abort - never substitute another bug. Today is `${today}`.

**Outbound gate (engine-enforced).** Read `$AEON_OUTBOUND`: this skill makes no third-party writes regardless. It reads public code and advisories (always fine), writes candidate leads to the workspace, and at most QUEUES a child `vuln-verify` run. It never POSTs, opens an issue or PR, forks, pushes, or discloses. The engine withholds write credentials and fails the run if a tool call tries anyway.

## Target identity

Canonicalize every repository before any fetch or clone with Aeon Next's helper, `aeon tool repo-target <target>` (the engine running this skill is first on your shell PATH). It prints JSON with `provider`, `path`, `key`, `slug`, `web_url`, `clone_url`, `api`, and exits 2 on any host that is not github.com or gitlab.com. `key` is the ledger identity used everywhere below (bare `owner/repo` on GitHub). A seed or reuse site the helper rejects is skipped; an explicit `${var}` seed it rejects aborts the run with a one-line error card.

## Do

1. Read `memory/MEMORY.md` and the last 2 days of `memory/logs/`. Capture the workspace root as `STATE_ROOT="$PWD"` and require `$STATE_ROOT/aeon.toml` to exist or abort. Resolve `seed` and config. Check the deadline: read `$AEON_RUN_TIMEOUT_MINUTES` and keep the last 5 minutes for writing state and the card.

2. **Resolve the seed to a precise root cause.** Produce `{key, attack_class, file, symbol, root_cause, vulnerable_ref}` and a short STRUCTURAL description of the faulty shape (what untrusted value reaches which sink past which missing or broken check), in code terms, not prose about impact.
   - `report_key` / ledger row: load the matching `verdict: confirmed` row from `memory/findings-ledger.json` (fields `fingerprint, repo, attack_class, file, symbol, root_cause, report_key`). Use its `head_sha` or `file_blob` as the vulnerable reference.
   - GHSA id: fetch the advisory read-only (`gh api /advisories/<id>` or `curl -sf https://api.github.com/advisories/<id>`), read its linked fix commit, and take the PARENT of the fix commit as the vulnerable reference; the removed/guarded lines are the root cause.
   - `owner/repo#path:line`: canonicalize the repo, fetch the file at the default branch (or a given ref), and read the exact location.
   - If the seed cannot be resolved to a concrete file and symbol, stop with a one-line card; never invent a shape.

3. **Write the signature.** Express the root cause as a structural pattern with a stable `pattern_id` (`vh-<seed-slug>-NN`): ideally a language-aware pattern (if `ast-grep` is available on PATH, an `ast-grep` pattern for the seed language; confirm with `ast-grep --version`), otherwise a precise multi-signal match: the required tokens/call shape as a language-scoped grep plus a READ-AND-CONFIRM rule a reviewer applies to each hit (the exact condition that makes the shape faulty, so a textual match that is actually guarded is rejected). Record the signature, its language, and the confirm rule in `$STATE_ROOT/memory/skills/variant-hunt/scratch/` (external scratch) so step 5 and later runs reuse it.

4. **Precision gate (mandatory).** Run the signature against the ORIGINAL vulnerable code at `vulnerable_ref` and confirm it matches the exact known location (file and symbol) and that the confirm rule fires there. If it does not match its own seed, refine the signature ONCE and retry. If it still fails, ABORT and write a card saying the signature could not find its own seed: never emit candidates from a pattern that cannot find the bug it was built from. If the signature also matches many clearly-safe sites in the seed repo, it is too loose - tighten the confirm rule before proceeding.

5. **Find reuse sites within scope.** Gather repositories and packages that reuse the same code or the same shape, canonicalizing each with the helper and dropping archived repos and anything below `min_stars`:
   - Direct reuse: forks of the seed repo, and (for a library seed) its dependents and packages that vendor the file. List forks read-only with `gh api -X GET 'repos/<owner>/<repo>/forks?per_page=100'` (or `curl -sf`): a bare `gh api .../forks -f ...` turns the call into a POST that forks the repo - a third-party write the outbound gate rejects. Use GitHub code search when `GH_TOKEN` is set (`gh api -X GET search/code -f q=...`), the package registry's dependents, and `web_search` as a public fallback.
   - Same-shape reuse: search `scope_orgs` (or all of GitHub within `ecosystems`) for the signature's distinctive tokens, preferring repositories that handle untrusted input.
   Save the eligible site keys and already checked keys for this seed in `memory/skills/variant-hunt/scratch/progress.json`. On a later run of the same seed, resume the unchecked sites instead of searching the first site again. For each candidate site, fetch only the relevant file(s) read-only (raw file API or a shallow `git archive`/sparse fetch; do not clone whole repos), apply the signature, then apply the confirm rule by reading the code. Stop at `max_targets` inspected sites or when the time budget runs low. Record both the total eligible sites and the number actually inspected; one inspected site out of 25 is partial coverage, never a negative result for all 25.

6. **Write leads and dedup.** For every site that passes the signature AND the confirm rule, append a row to `$STATE_ROOT/memory/variant-candidates.json` (create if absent): `{repo, file, symbol, attack_class, pattern_id, seed_report_key, confidence, matched_at}` where `repo` is the helper `key`, `confidence` is `low|medium` (a read-confirmed structural match is at most `medium`; only `vuln-verify` promotes it). Dedup before writing: skip a site already present for this `pattern_id`, already a `confirmed`/`rejected` row for the same file and symbol in `memory/findings-ledger.json`, or scanned within 30 days in `memory/vuln-scanned.json`.

7. **Hand off to vuln-verify.** For the top `queue_top` leads by confidence, queue a child check: `aeon delegate vuln-verify --var <owner/repo>`. `delegate` only ENQUEUES a child run for the scheduler to pick up; it does not run it inline and returns no finding here. When this instance has no scheduler or `$AEON_OUTBOUND` is off, skip the delegate calls and leave the candidate rows for the operator or the next `vuln-verify` run to consume (it reads `memory/variant-candidates.json` as leads). Never treat a queued or written lead as a confirmed bug.

8. **Record state.** Finish `memory/variant-candidates.json` and the progress file. Mark the seed as variant-hunted in `memory/skills/variant-hunt/scratch/seen.json` only when every eligible site was inspected or explicitly excluded with a reason. Until then the same seed remains available for continuation. Append a `### variant-hunt` entry to `memory/logs/${today}.md` naming the seed, `pattern_id`, sites checked versus eligible, remaining, and leads written.

9. Write the full result to `output/variant-hunt/latest.md` and an operator card under 500 characters in the card shape of `AGENTS.md` (the outcome in one plain sentence, then at most 3 one-line items) to `output/variant-hunt/card.md`: the seed (what bug, which repo), whether the precision gate passed, reuse sites checked / eligible / remaining, leads written and queued, and an `Action:` line only when the operator must act. If no site matched but sites remain unchecked, say "no lead in the sites checked so far", never "no variants found". Use paths instead of code.

## Do not

- Do not call a variant a vulnerability. Leads carry at most `medium` confidence and no severity; only `vuln-verify` verifying at HEAD makes a finding.
- Do not emit candidates from a signature that failed the precision gate, and do not loosen the confirm rule just to produce hits.
- Do not clone or scan whole repositories here (a scanner's job): fetch only the files the signature needs.
- Do not take any external write action or disclose anything, whatever `$AEON_OUTBOUND` says.
