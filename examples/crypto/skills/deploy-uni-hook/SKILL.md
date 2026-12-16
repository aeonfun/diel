# deploy-uni-hook

Turn a one-line brief into a Uniswap v4 hook, or take an operator's own already-audited Foundry project, then mine a CREATE2 salt so the address bits carry the right hook flags, simulate a full deploy + pool init + swaps on a fork, audit it, and deploy only when explicitly armed with a funded burner key. Safe by construction: dry-run by default, a mandatory fork simulation before any broadcast, testnet by default, and mainnet behind a triple lock. Without a deploy key it builds, simulates, and audits only - it never broadcasts.

## Config (defaults; override from `${var}` or `memory/skills/deploy-uni-hook/config.md`)

```
chain         = base-sepolia    # any Uniswap v4 chain in chains_file; testnets: base-sepolia, unichain-sepolia, arbitrum-sepolia
template      = auto            # auto | dynamic | noop | skim | freeform (template mode only)
mainnet_ok    = false          # operator lock: must be true before ANY mainnet broadcast
max_gas_gwei  =                # optional gas-price ceiling for a mainnet broadcast
max_float_eth = 0.25           # warn if the deployer holds more than gas float (a deploy key holds gas only)
chains_file   = memory/skills/deploy-uni-hook/chains.tsv if it exists, else <skill_root>/templates/chains.tsv
fee_bps       = 0              # optional swap fee in bps (0..100; 10 = 0.10%), template + freeform only. 0 = off
fee_recipient =                # address that receives the fee; required when fee_bps > 0, ignored when 0
```

The fee is off by default: a hook built with `fee_bps = 0` takes nothing and sends value nowhere. It is the operator's choice to turn it on.

## Bundled files

`skill_root` in your context envelope is this skill's own directory (`<workspace>/skills/deploy-uni-hook`). Every bundled file is read from there; below, `$SK` means that path. Nothing is fetched or installed from the pack at run time.

- `$SK/templates/chains.tsv` - the chain table (TAB-separated `name chainId testnet poolManager stateView rpc explorer alchemy verifier`). Default `chains_file`. To add or change a chain, the operator copies it to `memory/skills/deploy-uni-hook/chains.tsv` and edits the copy; that copy wins when present.
- `$SK/templates/` - template mode project: `AeonFee.sol` (the optional swap-fee base every template and freeform hook inherits; off unless `fee_bps` is set), `DynamicFeeHook.sol`, `NoOpHook.sol`, `HookFeeHook.sol` (pre-audited), `Hook.sol` + `Hook.t.sol` + `hook.env.example` (freeform scaffold, behavioral-test gate, manifest), `MockERC20.sol`, `DeployHook.s.sol`, `foundry.toml`, `remappings.txt`.
- `$SK/local/` - local mode sim project: `LocalHookDeploy.s.sol` (zero-dependency miner + fork sim + armed deploy that reads the operator project's own compiled artifact) and its `foundry.toml`.

`$DIEL_SCAN_DIR` is a fresh scratch dir outside the workspace (`external_scratch`), removed after the run. Build everything there. Each bash call may be a fresh shell, so keep the run's non-secret values in `$DIEL_SCAN_DIR/run.env` and start every command with `. "$DIEL_SCAN_DIR/run.env"`.

## Brief grammar (`${var}`)

```
[arm:][template:<name>] [chain:<name>] <brief>                                    # template / freeform mode
[arm:] [chain:<name>] local:<path> hook:<Contract> [args:<v1>,<v2>,...]            # local mode
```

Empty -> print both lines and exit `DEPLOY_HOOK_EMPTY`. `arm:` broadcasts (after a passing dry-run); no prefix = dry-run. `chain:<name>` resolves in `chains_file` (default `chain`). A mainnet chain (`testnet = false`) requires BOTH `arm:` and an explicit `chain:` AND `mainnet_ok = true`.

- **Template / freeform:** the brief is free text. Picker when `template:` is not given: fee/volatility/dynamic/surge -> `dynamic`; skim/take-a-cut/revenue -> `skim`; minimal/starter/empty -> `noop`; anything novel -> `freeform`.
- **Local:** `local:<path>` is a Foundry project root (has `foundry.toml`), absolute or relative to the workspace root, no spaces. `hook:` names the contract to deploy: `<Contract>`, or `<path/File.sol>:<Contract>` when two sources define that name. `args:` are the constructor values AFTER the PoolManager, in ABI order, comma-separated, no spaces, in `cast` syntax (`0.001ether`, `1000000000000000`, `0xabc...`, `true`). The PoolManager is never in `args:`: it always comes from the chain table. No `args:` = a constructor that takes only the PoolManager. `template:` and a free-text brief are not allowed in local mode (`DEPLOY_HOOK_BAD_BRIEF`).

Example: `chain:base local:/home/op/xcl hook:ComboBreaker args:0.001ether,0.01ether`.

## Safety contract (do not skip)

1. **Mainnet needs a triple lock:** `arm:` + explicit `chain:<mainnet>` + `mainnet_ok = true`. Missing any -> never broadcast (`DEPLOY_HOOK_MAINNET_NOT_AUTHORIZED`). Only run this skill on an owner-gated instance - a mainnet deploy spends real gas.
2. **Simulate before every broadcast.** A reverting simulation aborts (`DEPLOY_HOOK_SIM_FAILED`); never broadcast after a failed sim.
3. **Dry-run is the default.** Broadcast only when the brief starts with `arm:`.
4. **Key hygiene.** The deployer is a burner holding gas float only (warn above `max_float_eth`). Never print it and never put it on any command line: `--private-key "$DEPLOYER_PRIVATE_KEY"` looks env-only but the shell expands it into argv, where any process listing can read it. Both bundled scripts read it themselves (`vm.envOr("DEPLOYER_PRIVATE_KEY", ...)`, `vm.startBroadcast(pk)`), only while forge is really broadcasting, and log only its address (`deployer <addr>`). Never pass a wallet flag (`--private-key`, `--account`, `--mnemonic`). The RPC URL (it can carry an Alchemy key) also stays off argv: export it as `FOUNDRY_ETH_RPC_URL`, which forge uses to fork, simulate and broadcast with no `--fork-url`/`--rpc-url` flag, and give it to `cast` as `ETH_RPC_URL="$FOUNDRY_ETH_RPC_URL" cast ...`. On a mainnet chain, read that deployer address's balance with `cast balance` first and abort `DEPLOY_HOOK_UNDERFUNDED` if it cannot cover the simulation's `Estimated amount required`; abort `DEPLOY_HOOK_GAS_TOO_HIGH` if the gas price exceeds `max_gas_gwei`.
5. **Idempotency.** Before broadcasting, read `memory/skills/deploy-uni-hook/hook-deploys.json`; skip an identical `(chain, mode, brief)` deployed within the last hour. Deploy to the canonical address (the first flag-matching CREATE2 salt, skipping the `0x91` prefix, for this exact `(initcode, flags)` with deployer `0x4e59b44847b379578588920cA78FbF26c0B4956C`); if that address already holds code, the scripts log `ALREADY_DEPLOYED <addr>` and deploy nothing - report the live address, never a duplicate.
6. **Local mode never edits the operator's project.** Not its source, not its `foundry.toml`, not its `lib/`, not even a comment: any edit changes the bytecode and so the CREATE2 address. Build output is redirected into the scratch dir. The source tree hash before and after must match (`DEPLOY_HOOK_SOURCE_CHANGED` otherwise; report it, never deploy).

## Labs routing (auto-route vs allowlist)

Uniswap Labs auto-routes a hooked pool unless the address starts with `0x91`, or the hook uses `beforeSwapReturnsDelta` / `afterSwapReturnsDelta` / `dynamicFees` (those need the Labs allowlist form or a UniswapX filler). A swap `take()` requires `afterSwapReturnsDelta`, so it is always allowlist. Every template and freeform hook inherits `AeonFee`, an optional `afterSwap` `take()` of `fee_bps` to `fee_recipient` that is off by default. Fee off: `noop` = `0x80` (auto-route), `skim` = `0x44`, `dynamic` = `0x10C0` + dynamic fee, freeform default = `0x40` (auto-route). Fee on: the fee adds `0x44`, so every hook is allowlist (`noop` = `0xC4`, `dynamic` = `0x10C4`, freeform default = `0x44`). For a game + fee on one hook: run extra post-swap logic in `_afterSwapExtra`, never a second `afterSwap`; run the game only when `hookData` names a player (empty `hookData` must be a normal paid swap, never a revert); never encode game logic in `amountSpecified`, block number, or a required direction (those revert the router); `sender` is the router, not the trader. Do not generate amount-suffix / block-echo / exact-out-only / direction-gate hooks unless the brief explicitly asks for a revert-gate; the miner skips `0x91...` addresses so an otherwise auto-route hook is not accidentally gated.

## Hook correctness rules (a freeform hook MUST NOT recreate these defects; read a local project against them too)

**Fee / `take()`:** charge the MAGNITUDE of the unspecified delta (exact-out makes that delta negative; `if (unspecifiedAmount <= 0) return` silently skips the fee on every exact-output swap). Widen to `int256` before negating (`-type(int128).min` panics and bricks the swap). `poolManager.take(..., feeRecipient, ...)` to an immutable recipient, NEVER `address(this)`, and no `withdraw()` (self-custody is a HIGH). A skim helper must not copy a `<= 0` early return.

**Gates (only if the brief demands a revert-gate):** a value that moves on its own (`block.number`) read by a `view` helper is wrong one block later - target the execution block. An exact-match + zero-tolerance gate is a contention DoS - use a band or do not gate. Never compare raw `amountSpecified` to a token-denominated constant (the caller picks the specified currency via exact-in vs exact-out) - use a dimensionless bound (tick move / liquidity fraction). A "balance"/"skew"/"heavier-side" gate on the two virtual reserves is a raw-PRICE gate in disguise (`amount0/amount1 = 1/price`, liquidity cancels), so it is permanently one-directional on any real pair; fix by snapshotting the pool's OWN reference (`sqrtPriceX96` at `afterInitialize`, or an explicit target ratio) and gating against that, never a hard-coded 1.0 - which requires adding the `afterInitialize` callback (flag bit `0x1000`). Never `balanceOf(poolManager)` (that is the v4 singleton's global inventory) - use `StateLibrary`. `sender` is the router, not the trader.

**Tests:** a fee hook must assert the take on exact-in AND exact-out; a gate needs a hookless negative control (`hooks = address(0)`); do not cache `block.number` across `vm.roll` (use `vm.getBlockNumber()`); a price/balance/skew gate MUST be asserted at a price away from 1:1 (a pool at `sqrtPriceX96 = 2^96` is the one price where a raw-price-vs-1.0 gate always looks correct) - assert both legs off parity (`_freshPoolAt` in `Hook.t.sol`).

## Flags (both modes; never hand-set)

Callback bits come from the callbacks the contract implements, inherited ones included: `beforeInitialize 0x2000, afterInitialize 0x1000, beforeAddLiquidity 0x800, afterAddLiquidity 0x400, beforeRemoveLiquidity 0x200, afterRemoveLiquidity 0x100, beforeSwap 0x80, afterSwap 0x40, beforeDonate 0x20, afterDonate 0x10`. Return-delta bits come from reading what those callbacks return: `beforeSwapReturnsDelta 0x8` when `beforeSwap` can return a `BeforeSwapDelta` other than `ZERO_DELTA`, `afterSwapReturnsDelta 0x4` when `afterSwap` can return a non-zero `int128` (a `_afterSwapExtra` delta, or always when `fee_bps > 0`). `AeonFee`'s `afterSwap` only runs when the address carries `0x40`: with the fee off it needs `0x40` only if the hook overrides `_afterSwapExtra`; with a fee set it needs `0x44` always (`DeployHook.s.sol` refuses freeform flags without it), `afterAddLiquidityReturnsDelta 0x2` / `afterRemoveLiquidityReturnsDelta 0x1` likewise. A delta the address does not flag is ignored by the PoolManager and leaves the hook's `take()` unsettled, so the fork sim reverts; that is the check that the derivation is right.

## Do

1. **Parse the brief** into `arm`, the mode (`local:` present -> local, else template), `chain`, and the rest. Empty -> `DEPLOY_HOOK_EMPTY`. Local mode without `hook:`, or with `template:` or free text -> `DEPLOY_HOOK_BAD_BRIEF`.
2. **Resolve the chain.** `chains_file` row by name -> `chainId testnet poolManager stateView rpc explorer alchemy verifier`. Unknown -> `DEPLOY_HOOK_BAD_CHAIN`. If `testnet = false`, enforce the triple lock now for an armed brief (a dry-run on mainnet is fine). Write `$DIEL_SCAN_DIR/run.env` with the non-secret values and the RPC line UNEXPANDED (quote the heredoc), so the key is read from the env each time and never written down:
   ```bash
   cat > "$DIEL_SCAN_DIR/run.env" <<'EOF'
   SK=<skill_root>; CHAIN=<name>; CHAIN_ID=<chainId>; PM=<poolManager>; EXPLORER=<explorer>; VERIFIER=<verifier>
   export FOUNDRY_ETH_RPC_URL="${RPC_URL:-}"
   [ -z "$FOUNDRY_ETH_RPC_URL" ] && [ -n "${ALCHEMY_API_KEY:-}" ] && [ -n "<alchemy slug>" ] && FOUNDRY_ETH_RPC_URL="https://<alchemy slug>.g.alchemy.com/v2/$ALCHEMY_API_KEY"
   [ -z "$FOUNDRY_ETH_RPC_URL" ] && FOUNDRY_ETH_RPC_URL="<public rpc>"
   EOF
   ```
   A lying public node can fake a clean sim, so prefer an authenticated RPC for mainnet. Never echo `FOUNDRY_ETH_RPC_URL`; report the host only.
3. **Confirm the toolchain.** `command -v forge cast` (the runner stages Foundry from `toolchain = ["foundry"]`). Missing -> `DEPLOY_HOOK_NO_TOOLCHAIN`: emit the source (template mode) or the plan (local mode) and stop. Do not install a toolchain in-run.

### Template mode (T)

T1. **Stage the project** in `$P = $DIEL_SCAN_DIR/hookbuild`: `mkdir -p $P/src $P/script $P/test`; copy `foundry.toml remappings.txt` to `$P/`, `AeonFee.sol DynamicFeeHook.sol NoOpHook.sol HookFeeHook.sol MockERC20.sol Hook.sol` to `$P/src/`, `DeployHook.s.sol` to `$P/script/`, `Hook.t.sol` to `$P/test/`, `hook.env.example` to `$P/hook.env`. **Fee (opt-in):** if `fee_bps` is empty or `0`, leave `src/AeonFee.sol` as shipped (no fee, no recipient). Otherwise `fee_bps` must be an integer 1..100 and `fee_recipient` a non-zero `0x` address (else `DEPLOY_HOOK_BAD_FEE`); write both in: `R=$(cast to-check-sum-address <fee_recipient>); FEE_BPS=<fee_bps> FEE_RECIPIENT=$R perl -pi -e 's/^uint256 constant AEON_FEE_BPS = 0;/uint256 constant AEON_FEE_BPS = $ENV{FEE_BPS};/; s/^address constant AEON_FEE_RECIPIENT = address\(0\);/address constant AEON_FEE_RECIPIENT = $ENV{FEE_RECIPIENT};/' $P/src/AeonFee.sol`, then `grep '^uint256 constant AEON_FEE_BPS\|^address constant AEON_FEE_RECIPIENT' $P/src/AeonFee.sol` must show both values. Append `FEE_BPS=<n>; FEE_RECIPIENT=<addr or none>` to `run.env` and print `fee: <n> bps (<n/100>%) of every swap to <addr>` (or `fee: off`) in the plan before any build, sim or deploy. Then the one network fetch, pinned: `cd $P && forge install --no-git --shallow uniswap/v4-core@v4.0.0 foundry-rs/forge-std@v1.11.0` (v4.0.0 is the core the templates are written for; later core moved `SwapParams` out of `IPoolManager`). Install failure -> `DEPLOY_HOOK_NO_TOOLCHAIN`.
T2. **Build the hook.** Template mode (`dynamic`/`noop`/`skim`): edit only the `DIEL:LOGIC` region, keep the callback signatures and flag set. Freeform: write `src/Hook.sol`'s `DIEL:BODY` region - keep `contract Hook is AeonFee` and `constructor(IPoolManager _pm) AeonFee(_pm)`, do not implement `afterSwap`/`poolManager`/`onlyPoolManager`/`NotPoolManager` (they are AeonFee's) and do not edit `AeonFee.sol` beyond the T1 fee values, put post-swap logic in `_afterSwapExtra`, give every other callback the exact `IHooks` signature, `onlyPoolManager` and the right selector return. Fill `hook.env` (`HOOK_POOL_FEE`, `HOOK_RETURNS_DELTA`). Write `test/Hook.t.sol`'s `DIEL:ASSERT` region: a positive and a negative case per rule (a swap the hook must REJECT via `_expectSwapRevert`, one it must ALLOW via `_swap`), price/reserve gates asserted off parity. `forge build` must pass (fix and retry, max 3).
T3. **Static audit (freeform).** Derive flags (see Flags) from `src/Hook.sol` plus AeonFee's `afterSwap` (`0x44` when `FEE_BPS > 0`; nothing when the fee is off); require `contract Hook is AeonFee` (the base, whether or not a fee is set), no redeclared `afterSwap`, >=1 callback or `_afterSwapExtra`, every callback carries `onlyPoolManager`, the test has >=1 `test` function; `selfdestruct`/`delegatecall`/`take(..., address(this), ...)` are hard fails; `tx.origin`/raw value-call/inline `assembly`/`unspecifiedAmount <= 0`/`balanceOf(poolManager)` warn. Fail -> `DEPLOY_HOOK_AUDIT_FAILED`.
T4. **Behavioral test (freeform):** `. run.env; cd $P; set -a; . ./hook.env; set +a; POOL_MANAGER=$PM HOOK_FLAGS=<flags> forge test --match-contract HookBehaviorTest`. Failing or non-compiling -> `DEPLOY_HOOK_TEST_FAILED`.
T5. **Fork simulation:** `POOL_MANAGER=$PM HOOK_KIND=<kind> [HOOK_FLAGS=<flags>] forge script script/DeployHook.s.sol:DeployHook` (no `--broadcast`, no wallet flag). It mines, deploys, inits a mock pool, adds liquidity and runs one swap as the deployer. A revert, or `SEED_SWAP_SKIPPED` on a hook that is not a brief-requested revert-gate -> `DEPLOY_HOOK_SIM_FAILED`. Capture `hook`, the derived flags, `Estimated amount required`, and `ALREADY_DEPLOYED` if printed. For freeform, also read the source for steal/brick/reentrancy risk before arming; if unsure, stop at the dry-run.

### Local mode (L)

L1. **Resolve the project.** `P=$(cd "<path>" && pwd -P)`; it must hold `foundry.toml` (else `DEPLOY_HOOK_BAD_PROJECT`). Read it in place and never write inside it. Its dependencies must already be there: if `.gitmodules` names a path that is missing or empty, stop with `DEPLOY_HOOK_BAD_PROJECT` (the operator installs dependencies; the skill never does, and forge must not be left to fetch them into the tree). Append `P=...; S=$DIEL_SCAN_DIR/local` to `run.env`. Read the project's README, deploy scripts and `foundry.toml` for how it is meant to be deployed (constructor meaning, pool shape, declared flags) but follow these steps, not its scripts.
L2. **Hash the source tree before anything runs**, and keep it:
   ```bash
   . "$DIEL_SCAN_DIR/run.env"; mkdir -p "$S"
   (cd "$P" && find . -type f ! -path './.git/*' ! -path '*/.git/*' ! -name .git ! -path './out/*' ! -path './cache/*' ! -path './broadcast/*' ! -path './node_modules/*' -print0 | LC_ALL=C sort -z | xargs -0 shasum -a 256) | shasum -a 256 | cut -d' ' -f1 > "$S/tree.before"
   ```
L3. **Build and test with the project's own config**, output redirected so nothing is written into `$P` (no RPC injected: unset `FOUNDRY_ETH_RPC_URL`, so its tests run exactly as the project defines them, its own fork tests skipping or using its own env):
   ```bash
   . "$DIEL_SCAN_DIR/run.env"; cd "$P"; unset FOUNDRY_ETH_RPC_URL
   export FOUNDRY_OUT="$S/out" FOUNDRY_CACHE_PATH="$S/cache" FOUNDRY_BROADCAST="$S/broadcast" FOUNDRY_FUZZ_FAILURE_PERSIST_DIR="$S/fuzz" FOUNDRY_INVARIANT_FAILURE_PERSIST_DIR="$S/invariant"
   forge build && forge test
   ```
   Build failure -> `DEPLOY_HOOK_BUILD_FAILED`; any failing test -> `DEPLOY_HOOK_TEST_FAILED`. Never fix, skip or filter the project's tests. A via_ir build can take minutes; let it finish.
L4. **Pick the artifact.** `$S/out/<File>.sol/<Contract>.json`, the default-profile one (a project with `additional_compiler_profiles` also emits `<Contract>.<profile>.json`; never use those). None, or more than one source defining `<Contract>` without a `File.sol:` qualifier -> `DEPLOY_HOOK_BAD_PROJECT`. Require `.bytecode.object` non-empty (not abstract) and `.bytecode.linkReferences` empty (no external libraries to link).
L5. **Constructor args.** From the artifact ABI `constructor` inputs: the PoolManager is the first input whose `internalType` is `contract IPoolManager` (or an `address` named like the pool manager / `_pm`); it takes `$PM`. The `args:` values fill the remaining inputs in order; a count or type mismatch -> `DEPLOY_HOOK_BAD_ARGS`. Encode with `cast abi-encode "constructor(<types>)" <values with $PM in place>` and store `CTOR_ARGS=0x...` in `run.env`.
L6. **Static audit + flags.** The hook's own sources are `jq -r '.metadata.sources | keys[]'` of the artifact, minus dependency paths (`lib/`, `node_modules/`, `dependencies/`). Derive the flags (see Flags) from the callbacks in the artifact ABI (`jq -r '.abi[] | select(.type=="function") | .name'`) and the return-delta reading of those sources; store `FLAGS=0x...` in `run.env`. If the project declares flags anywhere (a `FLAGS` constant, `getHookPermissions()`, its README), they must equal the derived ones, else `DEPLOY_HOOK_AUDIT_FAILED` (one side is wrong; do not pick). Run the template-mode checks on those sources: >=1 callback, every callback carries `onlyPoolManager` (or an equivalent `msg.sender == poolManager` check), the project has >=1 test; `selfdestruct`/`delegatecall`/`take(..., address(this), ...)` are hard fails unless the source shows the funds are pull-claimable by users (state that reasoning); `tx.origin`, raw value-calls, `assembly` warn. Note whether it inherits `AeonFee` and, if so, its `aeonFeeConfig()` rate and recipient (report them; never required in local mode, and `fee_bps`/`fee_recipient` never apply to a local project). Then read the hook against the correctness rules above for steal/brick/reentrancy risk; if a finding is serious, stop at the dry-run.
L7. **Fork simulation:** stage `$DIEL_SCAN_DIR/sim` from `$SK/local/` (`foundry.toml` -> `sim/`, `LocalHookDeploy.s.sol` -> `sim/script/`) and copy the artifact to `sim/hook/artifact.json`. Choose the sim pool from the hook's `beforeInitialize` rules: `SIM_PAIR=0` native ETH / mock token (default), `SIM_PAIR=1` two mock tokens; `SIM_FEE` (default 3000, `8388608` for a dynamic-fee hook), `SIM_TICK_SPACING` (default 60), `SIM_SWAP_AMOUNT` (default 0.1e18, raise it above the hook's minimums). Then:
   ```bash
   . "$DIEL_SCAN_DIR/run.env"; cd "$DIEL_SCAN_DIR/sim"
   POOL_MANAGER=$PM HOOK_FLAGS=$FLAGS HOOK_CTOR_ARGS=$CTOR_ARGS [SIM_...] forge script script/LocalHookDeploy.s.sol:LocalHookDeploy
   ```
   It mines the canonical salt, deploys through the factory in the fork (or uses the live code when `ALREADY_DEPLOYED`), checks the address bits, inits a pool on the real PoolManager, adds liquidity and runs all four swap shapes (exact-in and exact-out, both directions) with empty `hookData`. Any revert -> `DEPLOY_HOOK_SIM_FAILED` (with the decoded reason). Capture `hook`, `salt`, `flags`, `ALREADY_DEPLOYED`, the `SIM swap` deltas, `SIM_OK`, and `Estimated amount required`.
L8. **Hash again** (the L2 command into `$S/tree.after`) and compare. Any difference -> `DEPLOY_HOOK_SOURCE_CHANGED`: name the changed files if you can, never deploy.

### Both modes

4. **Dry-run stop.** If the brief did NOT start with `arm:`, STOP: report the mode, contract, mined address (with flag bits decoded), the fee (`<n> bps to <addr>` or `off`), the routing class (auto-route vs allowlist + reason), constructor args, the sim result (and, local mode, the source tree hash and whether `ALREADY_DEPLOYED`). Exit `DEPLOY_HOOK_DRY_RUN`.
5. **Arm checks (only if `arm:`).** Confirm `DEPLOYER_PRIVATE_KEY` is set (else degrade to the dry-run report, `DEPLOY_HOOK_NO_KEY`). Re-check idempotency (safety contract 5). On mainnet, re-check the lock, balance (`ETH_RPC_URL="$FOUNDRY_ETH_RPC_URL" cast balance <deployer> --ether`, the deployer address from the sim's `deployer` line) against the estimate, and gas price (`cast gas-price` the same way).
6. **Broadcast** the same script command with `--broadcast` added and nothing else: no wallet flag and no `--rpc-url` (forge broadcasts to `FOUNDRY_ETH_RPC_URL`). Template mode deploys the hook plus a mock demo pool and one swap; local mode deploys the hook only. Read the hook address and tx hashes from the script log and `broadcast/<Script>.s.sol/<chainId>/run-latest.json` (local mode: under `$DIEL_SCAN_DIR/sim/broadcast/`). `ALREADY_DEPLOYED` -> report that address, nothing was sent.
7. **Verify source, best-effort** (a failed verify never fails a completed deploy). Local mode runs it in `$P` with the same `FOUNDRY_OUT`/`FOUNDRY_CACHE_PATH` exports as L3; template mode in `$P = hookbuild`. Add `--compilation-profile default` whenever `foundry.toml` declares `additional_compiler_profiles` (else forge cannot pick which build to submit).
   - `verifier = etherscan`: `ETHERSCAN_API_KEY="${ETHERSCAN_API_KEY:-$BASESCAN_API_KEY}" forge verify-contract <addr> <File.sol>:<Contract> --chain $CHAIN_ID --constructor-args $CTOR_ARGS [--compilation-profile default] --skip-is-verified-check --retries 10 --delay 15 --watch`. The key goes in through the env (forge reads `ETHERSCAN_API_KEY`), never as a flag. Etherscan v2 allows about 3 calls/sec and a fresh CREATE2 deploy takes a minute or two to index, so `bytecode does NOT match` or a rate-limit reply right after the deploy means wait 30s and run it again (max 6 tries). No key -> skip and say so.
   - `verifier = sourcify` (Robinhood: its Blockscout API sits behind Cloudflare): `forge verify-contract <addr> <File.sol>:<Contract> --verifier sourcify --chain $CHAIN_ID --constructor-args $CTOR_ARGS [--compilation-profile default] --skip-is-verified-check`. No key needed.
   - `verifier = none` (no verifier confirmed for that chain yet: ink, soneium, xlayer): skip verification and say so in the card. Set a real verifier in the operator's `chains.tsv` copy once one is known to work.
8. **Confirm on chain** with `cast`: code exists at the address, its low 14 bits equal the flags, and (template mode) the demo pool reads back through `StateView.getSlot0(poolId)` and the swap emitted the hook event.
9. **Record + report.** Append to `memory/skills/deploy-uni-hook/hook-deploys.json` (chain, mode, contract, brief, address, flags, fee bps and recipient, constructor args, salt, tx hashes, timestamp; template mode also poolId and poolKey; local mode also the project path and source tree hash). Copy the deployed source to `output/deploy-uni-hook/hooks/<address>.sol` (freeform also the behavioral test; local mode the hook's own source files from L6, flattened with `forge flatten` run in `$P` with the L3 exports, or listed by path if that fails). Append-only history, no PR. Your final message is the card (mode, contract, address, explorer link, fee (`<n> bps to <addr>` or `off`), routing class, verify result, dry-run vs live), also written to `output/deploy-uni-hook/latest.md`. Exit `DEPLOY_HOOK_OK` or `DEPLOY_HOOK_DRY_RUN`.

## Do not

- Never broadcast without an armed brief, a `DEPLOYER_PRIVATE_KEY`, and (for mainnet) the triple lock. Never spend gas on your own - arming is the operator's call.
- Never print the deployer key, the RPC URL, or any explorer/Alchemy key, and keep them off command lines (no `--private-key`, no `--etherscan-api-key`); with no keys set the skill still runs on public RPCs, dry-run and unverified.
- Never edit, format, `forge install` into, build into its own `out/`/`cache/`, or commit to a local-mode project; never change its tests or config to make them pass.
- Do not hand-set hook flags (derive them from the callbacks) and do not generate non-Labs-routable revert-gate hooks unless the brief demands one.
- Do not install a heavy toolchain in-run; degrade to `DEPLOY_HOOK_NO_TOOLCHAIN` and emit the source + plan.
- Stay within this skill's `memory/skills/deploy-uni-hook/` (incl. `hook-deploys.json`), `output/deploy-uni-hook/`, the scratch dir, and today's log heading.
