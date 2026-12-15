# sc-audit fixtures

Small, deliberately vulnerable Foundry projects for regression-testing the sc-audit
pipeline (Slither, the agentic pass, and the Echidna/Medusa fuzz arm) with no
external repo and no network target.

Run one with `diel run sc-audit --var fixture:<name>`. Fixture mode copies the
fixture into `$DIEL_SCAN_DIR`, audits the copy, and skips dedup, the findings
ledger and disclosure, so it can be rerun at will.

This README is the answer key. The skill copies only `fixtures/<name>/`, so the
auditing agent never sees it.

| Name | Bug | Expected result |
|---|---|---|
| `vault` | `Vault.claimBonus` credits balance with no deposit | Critical: unauthenticated balance mint that drains other depositors. Slither alone misses it; the fuzz arm falsifies `sum(balanceOf) <= totalDeposited` and a no-free-ETH property |

The pragma is a caret range (`^0.8.20`) and `foundry.toml` pins no compiler, so the
`solc` the toolchain stages (latest by default) builds it.

Ported from the Diel Cloud `sc-audit` fixture (`aeonfun/diel-cloud`, `skills/sc-audit/fixtures/vault`).
