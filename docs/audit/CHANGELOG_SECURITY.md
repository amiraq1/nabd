# CHANGELOG_SECURITY

Branch `audit/deep-review-2026`, base `bad09fe`. Nothing is pushed or merged.

## F-01 Windows private-file validation (P1) - FIXED (a882046, bdf3a24)

| Change | File |
|---|---|
| Allowlist policy on the opened handle: owner, hard-link count, DACL (principal allowlist, access-mask risk set, INHERIT_ONLY skipped, NULL/unreadable DACL and unsupported ACE types fail closed) | `internal/safefs/private_windows.go` |
| `OpenFileNoFollow` applies it when `RequireOwner` or `StrictPrivateMode` is set; workspace reads are unchanged | `internal/safefs/safefs_windows.go` |
| `HardenPrivateFile` (protected DACL, user and SYSTEM), `HardenPrivateDir` (inheritable, used for test roots), `PermissionHint` (path, `icacls` fix and verification) | `internal/safefs/private_windows.go`, `private_other.go` (no-op and chmod hint) |
| `writeSecureFile` hardens the temp file before writing secret bytes, replaces with `os.Rename` first and removes the target only as a fallback | `cmd/agent/setup.go` |
| Rejection messages carry the remediation | `cmd/agent/setup.go`, `internal/llm/llm.go` |
| Test roots point at a hardened temp directory so tests do not depend on host ACLs | `*/private_tmp_windows_test.go` in safefs, llm, tools, cmd/agent |

Tests: see TEST_RESULTS.md. Behavior change: hand-made key or config files whose ACL grants access to any principal outside the allowlist are rejected on Windows. Remediation printed in the error: `icacls "<file>" /inheritance:r /grant:r "%USERNAME%:(F)"`, then `icacls "<file>"`.

Not tested: foreign owner on a real file; elevated token (`TestElevatedProcessCreatedFile` skipped).

## F-02 CI build-tag verification (P3) - FIXED, not yet run on GitHub (a882046, 6a1fe06)

| Change | File |
|---|---|
| Dev-bypass tests step | `.github/workflows/ci.yml` |
| Release binaries: parse the recorded `build -tags=` list exactly, require metadata, count at least 12 binaries | same |
| Positive control: a tagged build must be detected | same |
| Required named PASS lines for every go_verify isolation test; fail on any SKIP | same |
| Windows job: private-file policy tests must pass by name, only the file-symlink case may skip; dev-bypass tests | same |
| Bounded fuzz step and `go vet` for android/arm64 | same |

## F-03 go_verify writable-profile proof (P1 test gap) - FIXED (c091521)

New `internal/tools/go_verify_sandbox_limits_linux_test.go`; `sandboxGoVerifySetup` split into `sandboxGoVerifyPrepare` (gate closed) plus `EnableExecution` in `go_verify_sandbox_integration_linux_test.go`. No production code changed. Findings from the new tests: no boundary was missing; `Seccomp: 0` is recorded as a hardening candidate.

## F-04 Quadratic HTML extraction (P2) - FIXED (4b8847f)

| Change | File |
|---|---|
| `commentEnd` single pass; work budget charged by failed forward searches (64x input + 1 MiB) | `internal/tools/web_html.go` |
| Adversarial and semantic regression tests | `internal/tools/web_html_adversarial_test.go` |

Behavior change: for a document whose failed searches exceed the budget (hostile input only), content after that point is dropped. Comment recognition is unchanged for `-->` and `--!>` (tested).

## Tooling added (dd1f723)

`scripts/termux-validate.sh`, `scripts/termux-probe/main.go` (Linux-tagged; builds for android/arm64). Run on a device before claiming Termux support. Never run on Android in this audit.

## Process note

One edit to a tracked test file was accidentally written to the `main` checkout (`D:\nabd`) because a .NET file call used the process directory. It was detected immediately, reverted by reverse-applying the exact diff (kept as `accidental-main-edit.patch`), and `git status` of `main` shows no tracked changes. HEAD of `main` stayed `bad09fe`.
