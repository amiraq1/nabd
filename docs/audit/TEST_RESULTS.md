> **Archived report — historical evidence only.** This document applies only to the commits and branches identified below and does not represent the current state of `main`.

# TEST_RESULTS

All numbers below were computed from `go test -json` events (per-test `pass`/`fail`/`skip` actions), not from console summaries. Package outcomes are listed separately. Raw files are in `D:\nabd-audit-evidence` (outside the repository).

HEAD under test: branch `audit/deep-review-2026`, commits a882046, c091521, bdf3a24, 6a1fe06, 4b8847f, dd1f723 on base bad09fe.

## Environments

| Id | OS / arch | Go | Notes |
|---|---|---|---|
| W | Windows 11 amd64, standard user (not elevated) | 1.27.3 | CGO disabled, no gcc |
| L | Ubuntu 24.04 on WSL2, kernel 6.18.58.1-microsoft-standard-WSL2, linux/amd64, uid 1000 | 1.27.3 | bubblewrap 0.9.0, gcc present; tests ran on ext4 copy of the tree. This is a real Linux kernel but not a GitHub runner |

Start times: L baseline 2026-12-01T17:31Z; later runs the same day. Not available: Linux arm64, Android, Termux, elevated Windows, GitHub Actions, Chrome.

## Final runs (after all changes)

| Command | Env | Exit | Tests PASS / FAIL / SKIP | Packages |
|---|---|---|---|---|
| `gofmt -l .` | W, L | 0, no files | n/a | n/a |
| `go vet ./...` | W, L | 0, 0 | n/a | n/a |
| `GOOS=android GOARCH=arm64 go vet ./...` and `GOOS=linux GOARCH=arm64 go vet ./...` | W | 0 | compile check only | n/a |
| `go mod verify` | W, L | 0 | n/a | all modules verified |
| `go test ./... -count=1 -json` | W | 0 | 1251 / 0 / 11 | 12 pass, 0 fail, 1 without tests |
| `go test ./... -count=1 -json` | L | 1 | 1291 / 1 / 3 | 11 pass, 1 fail (`cmd/agent`), 2 without tests |
| `go test -race -short ./... -count=1 -p 2 -json` (`CGO_ENABLED=1`) | L | 1 | 1290 / 1 / 4 | same single failure; no data race reported |
| `go test -tags nbrowse_dev_bypass ./internal/browser/...` | W, L | 0 | 19 / 0 / 0 each | pass |
| bounded fuzz 15 s each (`FuzzResolveSafePath`, `FuzzApplyEdit`, `FuzzArabicRenderInvariants`) | L | 0 | see note | pass |
| YAML parse of `ci.yml` (yaml.v3, structure only) and `bash -n` of every `run` block | W, L | 0 | 23 bash blocks ok; one PowerShell block excluded by design | n/a |
| tag-check logic against 5 real binaries | L | n/a | outcomes 0,1,1,0,2 as designed | n/a |
| `go test` of `nabd-browse` v0.2.0-alpha (safety, egress, agent, audit, session, root), with and without the tag | W | 0 | pass | pass |

Fuzz note: `FuzzResolveSafePath` did **not** finish gathering baseline coverage in 29 s (0 of 47 seeds), so the 15 s run performed no mutation. `FuzzApplyEdit` ran 2201 executions and `FuzzArabicRenderInvariants` 15032. CI now gives the first target 90 s; whether that suffices is UNKNOWN.

## The single failing test

`cmd/agent TestClipboardDefaultCmdRunnerHangAndForkCleanup` fails on L every time (6 of 6 runs; `clipboard_unix_test.go:242`, expected `exec.ErrWaitDelay`, got `no available clipboard tool found` or `xsel timed out or cancelled`). Whether it passes on the project's CI runners was not checked. Root cause not established; not related to any change in this branch (it failed identically on the untouched baseline commit `a882046`).

## Skipped tests

W (11): `TestElevatedProcessCreatedFile` (needs an elevated process; **NOT EXECUTED**), `TestAPIKeyHandling/open_permissions_0644_error`, `TestSetupConfigSecurityFailsClosed/reject_loose_config_json_on_unix`, `TestWebFirecrawlKeyFileAndTimeouts/{intermediate_directory_symlink_rejected_on_unix,loose_permissions_rejected_on_unix}` (Unix-only permission tests; the new Windows ACL tests cover the same property), `TestGoVerifyRunWithoutApprovalDoesNotExecute`, `TestGoVerifyRunApprovedExecutes`, `TestGoVerifyReceivesMemoryLimits`, `TestGoVerifyTimeoutKillsChildProcesses`, `TestReliabilityGoVerifyBoundsOutput` (Linux/Unix only), `TestArabicSGRMouseEndToEndBubbleTeaProgram`.

L (3, plus `TestF24RealSixtySecondTimeout` skipped under `-short` in the race run): `shadow TestUnsupportedDirectorySyncStaysUsable`, `tools TestIntegrationFIFOSubprocess`, `tools TestIntegrationModeFixture`. None of them is an isolation test.

No sandbox or go_verify isolation test skipped on L; the CI step that requires named PASS lines was **not executed** on GitHub.

## New regression tests and their evidence

| Test | Env | Result | Fails without the fix |
|---|---|---|---|
| `internal/safefs`: `TestPrivatePolicyAcceptsHardenedFile`, `...RejectsBroadGroupRead` (Everyone, Users, Authenticated Users, Anonymous, Interactive), `...ArbitraryForeignPrincipal`, `...HardLink`, `...ReparsePointInPath` (junction), `...FileSymlink`, `TestNonPrivatePolicyDoesNotCheckACL`, `TestDACLPolicyFromSDDL` (19 cases), `TestOwnerPolicyFromSDDL` (6 cases), `TestOwnerOfNewlyCreatedFileIsAccepted` | W | pass (including the file-symlink case: symlink creation was permitted in this session) | yes (policy call disabled: broad group, foreign principal, hard link failed) |
| `TestElevatedProcessCreatedFile` | W | **SKIP, not executed** | not applicable |
| `cmd/agent`: `TestSavedKeyIsPrivateInBroadlyReadableDirectory`, `TestRejectedKeyErrorNamesPathAndRemediationWithoutSecret`, `TestDocumentedManualMigrationFixesRejectedKey`, `TestWriteSecureFileReplacesExistingKeyAtomically`, `TestWriteSecureFileNeverLosesKeyWhileTargetIsOpen` | W | pass (the last one logged: with an open reader the replacement fails and the old key stays intact) | first three: yes |
| `internal/tools` Linux: `TestGoVerifySandboxConfinesFilesystemPrivilegesAndEnvironment`, `...EnforcesProcessLimit`, `...EnforcesMemoryLimit`, `...CancellationKillsTheWholeTree`, `TestGoVerifyFailsClosedWhenBubblewrapDisappears` | L | pass | process limit, cancellation, capabilities: yes. Memory limit and fail-closed: not mutation-tested |
| `internal/tools`: `TestExtractHTMLTextIsLinearOnAdversarialInput` (11 shapes), `...CommentSemanticsUnchanged`, `...KeepsNormalDocuments`, `TestFetchOutputKeepsPageInstructionsAsBoundedUntrustedData` | W (and in the L full run) | pass | 8 of 11 shapes fail on the old code at the 1 s ceiling |

## Not executed

- GitHub Actions run of the edited `ci.yml`; `actionlint` (a download of a prebuilt binary was blocked by the environment and not worked around).
- `staticcheck`, `govulncheck` (not installed; installing means fetching and building third-party code, not done without your approval).
- Linux arm64 (native), Ubuntu 26.04 runner behavior, Android and Termux runtime (`scripts/termux-validate.sh` is prepared, never run on a device), PRoot.
- Elevated Windows tests.
- Chrome-dependent browser tests; the library's netns egress canary.
- Windows `go test -race` (no cgo toolchain).
