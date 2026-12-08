# Fork PoC recipe

Use this to turn a confirmed repo or onchain finding into one Foundry test that runs against real deployed state. Local (`local:`) and fixture targets never fork: they stay offline and use a plain `forge test` against the scratch copy instead.

## Inputs (stop if any is missing, never guess)
- The finding: root cause, the attacker path, and the impact type (below).
- The chain and an RPC: `RPC_URL`, else an authenticated provider URL from the env, else a public archive RPC. For history-heavy forks, public archive fallbacks such as drpc.org, mevblocker.io and eth-pokt.nodies.app keep older state; try them in that order and record which one served the fork.
- The real addresses by role (the vulnerable contract, the token, the pool, the oracle), read from the target's deployment files, the explorer, or the on-chain context file from step 2a.

## Pick the fork block first
Classify the finding before writing code:
- **Frozen historical** - the bad state already exists on chain. Fork at a block after it exists.
- **Forward-looking** - the bug fires on a future action. Fork at a block where the actor is still in the safe state, so the test shows the damage happening, not a replay of damage already done.
- Both - fork where the bad state exists but the victim has not yet been hit.
Write the class and the chosen block as the first comment in the test.

## Test shape
- The first statement in `setUp()` is `vm.createSelectFork(vm.envString("RPC_URL"), <BLOCK>)`. The RPC is read from the env inside the test, never typed on a command line.
- Every protocol address is a `constant`. The attacker is `makeAddr("attacker")`.
- `setUp()` may assert the fork looks as expected (a balance, an owner, a paused flag) so a drifting RPC fails loudly instead of proving nothing.
- Allowed: `vm.deal` for gas; `deal(token, attacker, amount)` only for capital the attacker could buy or flash-borrow; `vm.prank` of a real holder for one legitimate action they would take anyway; a real privileged call earlier in the test when a role must exist before a signature path.
- Not allowed: `deal` into a protocol contract, `vm.store` to force a mid-chain state, pranking a keeper, admin, or oracle downstream of the bug, or mocking the contract under test. If a shortcut cannot be avoided, add one comment saying exactly what is simulated and drop the finding's confidence to `medium`.

## Proof shape per impact
- **Theft:** record the attacker's balance before and after; `assertGt(attackerAfter, attackerBefore)` with the gain larger than any capital supplied.
- **Drain:** as theft, plus the victim pool or vault ends near empty (for example `assertLe(poolAfter, poolBefore / 50)`).
- **Freeze:** the recovery path that should work (withdraw, unlock, claim) is attempted and reverts, and nothing else can recover it.
- **DoS:** after the attacker's action, the next legitimate call of a core function reverts or becomes uneconomic.
- **Access control:** the gated action succeeds from the unprivileged caller and its effect is visible in state.
- **Accounting:** the invariant from step 3 is read before and after and breaks by a stated amount.
Never use `vm.expectRevert` as the core proof of a theft or drain.

## Run and record
Run `timeout 300 forge test --match-contract <Name> -vvvv` inside the scratch copy with `FOUNDRY_FFI=false`. Paste the command and the key trace lines into the finding. A passing test with none of the forbidden shortcuts earns `Confidence: high`. The test file goes into the private disclosure draft as the repro, never into a public repo or PR.
