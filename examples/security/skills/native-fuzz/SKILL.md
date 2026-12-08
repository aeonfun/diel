# native-fuzz

Autonomous language-native fuzzing and invariant testing for Go and Rust software.
Unlike smart contracts, general software entry points are diverse: serialization codecs,
CLI parsers, network wire protocols, and state machines. Native-fuzz discovers these
interfaces, models their safety invariants, synthesizes native fuzz harnesses, runs a
bounded fuzzing campaign in userland, and proves any discovered crash with a deterministic
unit-test reproducer.

No Docker or root containers are used. All compilation and fuzzing runs inside
the scratch directory Aeon Next provisioned in `$AEON_SCAN_DIR`.

## Config (defaults; override from `${var}` or `memory/skills/native-fuzz/config.md`)

```
target        = ${var}    # owner/repo; local:<path>; fixture:<name>
fuzz_time     = 5m        # time budget per fuzz target (e.g. 2m, 5m, 10m)
max_targets   = 3         # max distinct parser/interface targets to synthesize harnesses for
language      = auto      # auto|go|rust (auto-detects project language)
engine        = auto      # auto|native|cargo-fuzz|proptest
disclose      = stage     # stage finding drafts, never auto-file
```

`${var}` forms: `owner/repo` (clone and fuzz); `local:<path>` (codebase on disk);
`fixture:<name>` (bundled regression fixture, e.g. `fixture:parser`, no dedup, no disclosure).
After the target, `${var}` may carry `key=value` overrides separated by spaces,
e.g. `local:/path fuzz_time=3m max_targets=1`.

## Pipeline

### 1. Staging and Toolchain Verification
1. Resolve the target into `$AEON_SCAN_DIR/target`:
   - If `fixture:<name>`, copy `skills/native-fuzz/fixtures/<name>` to `$AEON_SCAN_DIR/fixture-<name>`.
   - If `local:<path>`, copy `<path>` to `$AEON_SCAN_DIR/local-target`.
   - If `owner/repo`, clone with `git clone --depth 1 https://github.com/<owner>/<repo> "$AEON_SCAN_DIR/repo"`.
2. Detect language:
   - Go: presence of `go.mod` or `.go` files. Verify `go version`.
   - Rust: presence of `Cargo.toml`. Verify `cargo --version` and `rustc --version`; a rustup shim on PATH is not an installed toolchain. If either fails and `rustup` exists, run `rustup toolchain install stable --profile minimal` once and `rustup default stable`, then verify both commands again. If installation fails, record the Rust arm as `needs_env` with the real error; do not claim a Rust fuzz pass.
3. Verify the target builds before fuzzing:
   - Go: `go test -run=^$ ./...` (compilation check without running tests).
   - Rust: `cargo check --tests`.
   - If the build fails, you did not fuzz anything: record the failure reason in scratch and end your final message with `AEON_STATUS: fail target did not build (<reason>)`. Do not exit as if a clean run found no crashes - a build failure and a real fuzz campaign that found nothing must not look identical.

### 2. Attack Surface Discovery
Search the codebase for untrusted input ingestion interfaces:
- **Parsers & Decoders**: `Unmarshal`, `Decode`, `Parse`, `FromBytes`, `ReadFrom`, `serde::Deserialize`.
- **Wire Codecs & Binary Protocols**: Slicing logic, length-prefixed buffers, bitwise unpacking.
- **State Transition Functions**: Validations where invalid inputs can trigger panics, unhandled errors, or resource exhaustion.
Rank the top `max_targets` candidates based on:
1. Untrusted input reachability (public package APIs or external data handlers).
2. Complex boundary operations (slice index arithmetic, pointer manipulation, unsafe blocks).
3. Lack of existing fuzz coverage in the repo.

### 3. Invariant & Safety Modeling
For each selected target function, define the properties that must hold:
- **Panic-Freedom**: `target(data)` must never trigger a runtime panic (nil pointer dereference, slice bounds out of range, divide by zero) on arbitrary inputs.
- **Round-Trip Equivalence**: If both encoder and decoder exist, `Decode(Encode(x)) == x` for all valid `x`.
- **Memory & Allocation Bounds**: Parsing rejected inputs must not allocate unbounded memory.

### 4. Harness Synthesis
Synthesize a standalone native fuzz test inside the target's scratch package:

#### Go (`testing.F`)
Create a test file `fuzz_autogen_test.go` beside the target package:
```go
package <pkg>

import "testing"

func Fuzz<TargetName>(f *testing.F) {
    // Seed corpus with valid samples found in repo tests or doc examples
    f.Add([]byte("initial_seed_data"))

    f.Fuzz(func(t *testing.T, data []byte) {
        // Assert panic-freedom or property invariants
        _, _ = <TargetFunction>(data)
    })
}
```

#### Rust (`proptest` or `cargo-fuzz`)
If `cargo-fuzz` is installed and the project supports libFuzzer:
```rust
#![no_main]
use libfuzzer_sys::fuzz_target;

fuzz_target!(|data: &[u8]| {
    let _ = <target_module>::parse(data);
});
```
Otherwise, synthesize a `proptest` property test:
```rust
use proptest::prelude::*;

proptest! {
    #[test]
    fn prop_no_panic(data in proptest::collection::vec(any::<u8>(), 0..4096)) {
        let _ = <target_module>::parse(&data);
    }
}
```

### 5. Bounded Fuzz Execution
Run each synthesized harness inside `$AEON_SCAN_DIR` with a strict time cap:
- **Go**:
  ```bash
  export GOCACHE="$AEON_SCAN_DIR/.gocache"
  timeout 360 go test -fuzz=Fuzz<TargetName> -fuzztime=${fuzz_time} ./<pkg_path>
  ```
- **Rust**:
  ```bash
  timeout 360 cargo test --test <harness_name>
  ```
Watch for crash exits:
- Non-zero exit with panic trace (e.g. `panic: runtime error: index out of range`).
- Signal termination: SIGSEGV (139), SIGABRT (134), SIGBUS.
- In Go, a crashing input is automatically saved to `testdata/fuzz/Fuzz<TargetName>/<hash>`.

### 6. Crash Triage and Adversarial Verification
When a crash or invariant failure occurs:
1. Isolate the failing input bytes / seed.
2. Replay the failing input in isolation:
   - Go: `go test -run=Fuzz<TargetName>/<hash> ./<pkg_path>`
3. Launch 2 refuter subagents via omp `task` to review the crash:
   - Check if the crash represents a real defect (unhandled panic, memory corruption, DoS vector) versus an intentional test-only assertion or harness bug.
   - Require 2/2 consensus that the failure is reproducible and reachable.

### 7. Deterministic Regression Repro
For every confirmed bug, synthesize a minimal, self-contained unit test `TestRepro_<BugName>`:
- Encodes the crashing payload as a literal byte slice.
- Executes the target function without fuzzing machinery.
- Proves the defect triggers in under 1 second.
- Serves as the proof-of-concept attached to the disclosure draft.

### 8. Output and Reporting
Write the full findings to `output/native-fuzz/<run_id>.md` and `output/native-fuzz/latest.md`, plus an operator card under 500 characters in the card shape of `AGENTS.md` (the outcome in one plain sentence, then at most 3 one-line items) to `output/native-fuzz/card.md`. **Fixture label:** on a `fixture:<name>` target the card's first line starts with `[fixture] ` and says it is a test run on a deliberately broken bundled fixture, so the operator never reads it as a finding in real code (for example `[fixture] Test run: the bundled parser fixture's planted bug was caught.`); keep severity words out of that first line. The full findings cover:
- Target and language.
- Synthesized harnesses and duration fuzzed.
- Total iterations / executions.
- Confirmed bugs with backtrace and repro test.
Every distinct crash mechanism named in the card or report must have its own replay command and deterministic regression test. A second mechanism without that evidence is a hypothesis, not another confirmed bug. Say explicitly when only Go or only Rust was exercised.

## Do not

- Do not create or run test code outside `$AEON_SCAN_DIR`. Never write to a workspace-local `.scan/` directory.
- Do not auto-file, report, or submit findings externally. Stage disclosure drafts only, whatever `$AEON_OUTBOUND` says.
- Do not touch or modify the target's original repository files outside the copy in `$AEON_SCAN_DIR`.
- Do not attempt to install or execute Docker or root-requiring fuzzers.
- If fixture mode, skip disclosure and ledger.
