# TEST_RESULTS

Environment: Windows amd64, Go 1.27.3, worktree `D:\nabd-audit`, branch `audit/deep-review-2026` (base `bad09fe`). `CGO_ENABLED=0`, no gcc. No bubblewrap, `staticcheck` or `govulncheck` installed.

| Command | Result |
|---|---|
| `gofmt -l .` | no output (clean) |
| `go vet ./...` (windows/amd64) | pass |
| `GOOS=linux GOARCH=amd64 go vet ./...` | pass (compile check only) |
| `GOOS=linux GOARCH=arm64 go vet ./...` | pass (compile check only) |
| `GOOS=android GOARCH=arm64 go vet ./...` | pass (compile check only) |
| `go mod verify` | all modules verified |
| `go test ./... -count=1` | all packages `ok`: 1199 PASS, 0 FAIL, 10 SKIP |
| `go test -tags nbrowse_dev_bypass ./internal/browser/... -count=1` | ok |
| New tests: `go test ./internal/safefs -run Private`, `go test ./cmd/agent -run SavedKeyIsPrivate` | pass |
| Same new tests with the fix disabled | `TestPrivatePolicyRejectsBroadGroupRead`, `TestPrivatePolicyRejectsHardLink`, `TestSavedKeyIsPrivateInBroadlyReadableDirectory` fail (expected) |

## Not executed

- `go test -race -short ./... -p 2`: no cgo toolchain on this host.
- `staticcheck`, `govulncheck`: not installed, and not installed from the network.
- All Linux-only tests, including sandbox proof, go_verify sandbox integration, MCP `TestF24*`, seccomp guard: need Linux with bubblewrap. Only compiled (`go vet` with `GOOS=linux`). Cross-compiled test binaries cannot run on this host.
- Anything on Android or Termux hardware.
- Fuzzing (`go test -fuzz`): not run; fuzz targets only ran their seed corpus inside `go test`.
- The edited `.github/workflows/ci.yml`: not run on GitHub, YAML not parsed locally.

## Skipped on Windows (10)

`TestAPIKeyHandling/open_permissions_0644_error`, `TestArabicSGRMouseEndToEndBubbleTeaProgram`, `TestGoVerifyReceivesMemoryLimits`, `TestGoVerifyRunApprovedExecutes`, `TestGoVerifyRunWithoutApprovalDoesNotExecute`, `TestGoVerifyTimeoutKillsChildProcesses`, `TestReliabilityGoVerifyBoundsOutput`, `TestSetupConfigSecurityFailsClosed/reject_loose_config_json_on_unix`, `TestWebFirecrawlKeyFileAndTimeouts/intermediate_directory_symlink_rejected_on_unix`, `TestWebFirecrawlKeyFileAndTimeouts/loose_permissions_rejected_on_unix`.

The Unix permission-rejection tests were skipped on Windows, which is why F-01 went unnoticed. The new Windows tests cover that gap.
