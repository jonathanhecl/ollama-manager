# Battery: skip model on fatal server failure

## Request

- L1: User requested verbatim: "al suceder esto, el bench deberia cortarse, no guardar resultados, saltar el modelo." Context: draft at 6 on Muse-Glimmer produced empty bench responses and `Error: ollama 500 Internal Server Error: {"error":"llama-server completion error: decode() failed: failed to process speculative batch"}`.

## Change

- Added `isFatalModelFailure` / `discardModelResults` in `internal/runner/runner.go`.
- Battery run loop detects model-level failures (`failed to process speculative batch`, `llama-server completion error`, `Compute error`, `decode() failed`), stops the current model immediately, removes any results already collected for that model in the run, updates progress, unloads, and continues with the next model.
- Added `TestBatterySkipsModelAfterFatalSpeculativeFailureWithoutSavingResults` and `TestIsFatalModelFailureMatchesServerLevelErrors` in `internal/runner/fatal_model_test.go`.
- Documented behavior in `docs/test-panel-guide.md`.

## Verification

- `go test ./internal/runner -run 'TestBatterySkipsModelAfterFatalSpeculativeFailureWithoutSavingResults|TestIsFatalModelFailureMatchesServerLevelErrors' -count=1`
