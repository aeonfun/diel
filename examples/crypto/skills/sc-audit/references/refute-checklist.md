# Refute checklist

Hand this file to every step 6 verifier. Walk each question that applies and cite the line or number that answers it. A question you cannot answer from code, docs or on-chain data is marked `uncertain`, never assumed.

## Does the attack pay?
- Cost versus gain: flash-loan fees, swap fees, slippage, gas, and capital lockup against the value extracted, with real numbers for the deployed pools and tokens.
- Liquidity: is there enough depth on chain to move the price or borrow the capital the path needs?
- Timing: does the path need to land in a specific block, beat a keeper, or survive a delay, cooldown, or TWAP window?
- Repetition: if one round gains dust, does a loop amplify it past dust within gas limits?

## Does something already stop it?
- A guard on this path, or on a path that always runs first (modifier, `nonReentrant`, pause, cap, allowlist).
- A dependency that behaves differently than assumed - only after reading that dependency's source.
- Deployed configuration: decimals, oracle heartbeat, fee settings, role holders, and paused state as they are on chain now, not as the source defaults suggest.

## Is it in scope?
- Documented as a known issue, accepted risk, or design trade-off in the README, docs, or a prior audit.
- Needs a trusted role to act maliciously. This suppresses the finding only when the harm REQUIRES a trusted actor to deliberately misbehave. It does not suppress when the trusted actor behaves normally and the code misbehaves, or when an unprivileged caller can amplify an honest privileged action (sandwiching it, front-running it, or exploiting a retroactive sweep it triggers).
- Needs a trusted oracle, bridge, or keeper to lie, and the docs do not promise tolerance.
- The fix costs as much as the harm it prevents (a real trade-off): cap at low.

## Signature and replay claims
- A replay needs a signature that is actually reusable: confirm from the struct and the consume step that the message is not consumed once (no sequential nonce, used-digest map, bitmap nonce or fill status) and that no chain-id or contract binding scopes the digest on the exact path; a check in a wrapper that always runs first refutes it. A deadline that is merely absent, while the message is still single-use, is low/info, not a replay.
- The replayed signature must be one a victim actually produces over something exploitable (a real approval, withdrawal, or position), not a value the attacker already controls or can sign themselves.
- A cross-chain or post-fork replay needs a second deployment that shares the digest. Refute only when the docs or deploy scripts positively show a single chain and no CREATE2 same-address deploy; in repo mode, absent that evidence, the same source is routinely deployed to several chains (often at one CREATE2 address), so an unobserved second deployment leaves the finding `plausible`, it does not refute it.
- For EIP-1271: name a concrete contract signer that can be made to return the magic value for a message the protocol did not intend; a hypothetical one leaves the finding `plausible`.
- For malleability or an `ecrecover` returning `address(0)`: trace the second valid signature or the zero address to a branch that moves value from an external caller; if it only reverts or is checked first, it is refuted.

## Numbers must be real
Any verdict that rests on a number nobody checked (gas cost, pool depth, decimals, heartbeat, fee) is `plausible`, not `confirmed` and not `refuted`.

## Re-grade after verifying
State the severity from the verified path alone, from scratch. It may go down or up; the hunter's grade does not carry over.
