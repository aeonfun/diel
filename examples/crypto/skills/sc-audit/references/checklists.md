# Target-class checklists

Load the sections that match the target. Each item is a question to answer with file:line, not a finding by itself.

## Hostile and unusual tokens
Name the exact token (and chain) that behaves this way; a finding that needs "some token that does X" without naming one on the supported list stays `plausible`.
- Fee-on-transfer and rebasing balances versus amounts recorded before the transfer.
- Transfers that revert on zero value, on transfer to self, or to blocked addresses; missing return values; return values of `false` instead of a revert.
- Tokens with hooks on transfer (ERC777 style, ERC1155/ERC721 receivers) that re-enter.
- Decimals other than 18, decimals that can change, and tokens with very large or very small supply.
- Native-currency placeholders (a sentinel address for ETH) handled differently from ERC20 on some paths.
- Upgradeable or pausable tokens whose issuer can freeze the protocol's balance.
- Permit support that differs from the standard (no `permit`, non-reverting fallback, different domain).

## Lending, liquidation, and solvency
- Health check and liquidation check use the same prices, the same rounding direction, and agree at the boundary.
- The maximum liquidatable amount accounts for the liquidation bonus, so a liquidation cannot leave the position worse or seize more collateral than exists.
- Bad debt: what happens when collateral is worth less than debt; who absorbs it, and can a user avoid it by leaving first?
- Interest accrual is applied before every balance-changing action, including liquidation and repayment.
- Liquidation stays possible while paused, when an oracle is stale, and when the collateral token blocks transfers.

## Cross-chain messaging and bridges
- Every revert in the receive path: what happens to the amount already debited on the source chain? Is there a retry or refund, and can anyone trigger it?
- Message replay, ordering, and nonce handling across chains; messages delivered twice or out of order.
- Trusted remote and peer configuration per chain; unset peers; the same address meaning different things on different chains.
- Gas limits for the destination call, and what happens when the destination runs out of gas.

## Paused, cancelled, and terminal states
- Which functions must stay available while paused (repay, withdraw, liquidate, claim), and are they?
- Cancellation, refund, and retry paths fully undo what the forward path did (balances, allowances, counters, queued entries).
- After a market, vault, or auction ends, can every participant still exit with what they are owed?
- Last user out: have every user exit in the worst order; does the last one get paid in full?

## Chain environment (onchain mode knows the chain)
- Hardcoded addresses (tokens, routers, oracles, the CREATE2 deployer) exist and mean the same thing on this chain.
- L2 specifics: sequencer downtime and grace periods for oracle reads, `block.number` and `block.timestamp` semantics, precompiles that differ.
- zkSync-style chains: different CREATE/CREATE2 address derivation and native transfer behavior.
- Opcode or precompile availability for the EVM version the contract was compiled for.

## Signatures, authorization, and replay
- The EIP-712 domain separator reflects the current `block.chainid` and `address(this)`: recomputed each use, or cached with a rebuild when either changes (the OpenZeppelin `EIP712` pattern). A separator cached once at deploy with no such check is replayable after a chain fork.
- Every signed message is consumed once (a sequential per-signer nonce, a used-digest map, a Permit2-style bitmap nonce, or order fill status all qualify), and its digest is scoped so a signature cannot replay across chains, contracts, functions, or users. A missing deadline, while the message is still single-use, is low/info rather than a replay bug.
- The signed struct binds every value the call then uses (recipient, amount, token, and the caller or relayer where one is paid), so a signature authorizing one set of effects cannot be applied to another.
- EIP-712 encoding is correct: the type hash matches the struct and its field order, every dynamic field (`string`, `bytes`, arrays, nested structs) is `keccak256`-hashed before encoding, and `abi.encodePacked` is not used where two distinct messages can collide into one digest.
- An `ecrecover` that returns `address(0)` on a malformed signature is rejected before it counts as a signer; prefer a checked library (OpenZeppelin `ECDSA`) over raw `ecrecover`.
- Signature malleability is prevented (`s` in the lower half-order, `v` restricted), so a second valid signature cannot be derived from one already seen. Include the EIP-2098 compact-signature form (OpenZeppelin `ECDSA` 4.1.0 to 4.7.2, CVE-2022-35961): the 64-byte compact encoding recovers the same signer as the 65-byte one and slips past a used-signature check that keys on raw bytes.
- `EIP-1271` `isValidSignature` paths: a contract signer can return a different answer over time (the check is a `staticcall`, so it cannot re-enter), and the returned magic value is matched exactly. A digest that does not bind the account address lets a smart-account signature replay against another account the same key controls.
- `permit`, Permit2, and meta-transaction relayers: a griefer front-runs the `permit` so the paired call reverts; a relayer reorders, alters, or omits the sponsored inner call, or forwards too little gas so the inner call fails while the nonce is still consumed; an allowance is left dangling after the action.
- The same signature is valid on more than one chain or deployment (no chain-id or contract binding), or replayable after an upgrade that resets or migrates away the nonce / used-digest storage, or that keeps the same EIP-712 name and version across an incompatible struct change.
