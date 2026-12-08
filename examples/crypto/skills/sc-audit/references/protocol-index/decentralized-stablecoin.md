# decentralized-stablecoin

Detection heuristics and false positives per bug category, from audit findings on decentralized-stablecoin protocols. See README.md for the source.

## ERC4626 Vault Edge Cases (3 findings, medium)

*Detection Heuristics:*
1. Check if `totalAssets()` uses raw `balanceOf` on the vault address, which is manipulable via direct token transfers
2. Look for minimum share thresholds and calculate the cost to inflate the vault to deny new depositors
3. Verify that `_decimalsOffset()` provides sufficient protection against first-depositor inflation attacks
4. Trace cooldown/delay state transitions: when global settings change, do existing user-specific timers respect the new settings?
5. Check for asymmetric native token handling: can users receive native tokens but not deposit them (or vice versa)?
6. Verify that `receive()` or `fallback()` functions exist if any withdrawal path sends native ETH

*False Positives:*
- When the vault is initialized atomically with a meaningful first deposit that prevents inflation (e.g., in the deployment transaction)
- When the protocol always uses virtual shares/assets offset to mitigate first-depositor attacks
- When cooldown settings are documented as immutable after deployment and the toggle scenario is impractical

## Role Restriction Bypass (5 findings, medium)

*Detection Heuristics:*
1. Enumerate all role-based restriction checks and verify they cover all relevant addresses: `msg.sender`, `from`, `to`, and `owner`/`controller`
2. Check whether blacklist and whitelist roles are mutually exclusive (adding one should remove the other) or if overlapping roles are possible
3. Trace the ERC4626 `withdraw`/`redeem` paths with the three-address signature (`caller`, `receiver`, `owner`) and verify restrictions on all three
4. Look for Sybil bypass opportunities: can a restricted address simply transfer their tokens to a second address they control?
5. Check that `_beforeTokenTransfer` hooks enforce restrictions consistently across all transfer states (normal, whitelist-enabled, fully restricted)
6. Verify that the minter/redeemer contract path also checks the `from` address role, not just `msg.sender`

*False Positives:*
- When the protocol intentionally allows restricted addresses to perform certain operations as documented (e.g., soft-restricted can trade on secondary markets)
- When the bypass requires cooperation from a trusted party (e.g., the redeemer must submit the on-chain transaction)
- When the economic impact of the bypass is net-positive for the protocol (e.g., burning reduces supply)
