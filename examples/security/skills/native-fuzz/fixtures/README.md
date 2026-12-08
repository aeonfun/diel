# native-fuzz fixtures

Regression fixtures for testing the `native-fuzz` skill pipeline with no external
repo and no network access.

Run one with `aeon run native-fuzz --var fixture:<name>`.

| Name | Language | Bug | Expected Result |
|---|---|---|---|
| `parser` | Go | Missing slice bounds check on payload length in `Decode` | Critical: Slice bounds out of range panic. Native `testing.F` fuzzing falsifies panic-freedom and captures crashing seed in `testdata/fuzz/` within seconds. |
