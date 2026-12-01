# CHANGELOG_SECURITY

Branch `audit/deep-review-2026`.

## F-01 Windows private-file validation for key files and config

| Change | File |
|---|---|
| New `CheckPrivateHandleWindows`: rejects hard-linked files, a foreign owner (current user or BUILTIN\Administrators allowed), a NULL DACL, and allow-ACEs granting read to Everyone, BUILTIN\Users, Anonymous or Authenticated Users | `internal/safefs/private_windows.go` |
| New `HardenPrivateFile`: protected DACL, full control for current user and SYSTEM only | `internal/safefs/private_windows.go` |
| No-op `HardenPrivateFile` on non-Windows | `internal/safefs/private_other.go` |
| `OpenFileNoFollow` runs the check when `RequireOwner` or `StrictPrivateMode` is set. Workspace reads without those flags are unchanged | `internal/safefs/safefs_windows.go` |
| `writeSecureFile` calls `HardenPrivateFile` on the temp file before rename | `cmd/agent/setup.go` |

Regression tests (Windows native):
- `TestPrivatePolicyAcceptsHardenedFile`, `TestPrivatePolicyRejectsBroadGroupRead` (Everyone, Users, Authenticated Users), `TestPrivatePolicyRejectsHardLink`, `TestNonPrivatePolicyDoesNotCheckACL` in `internal/safefs/private_windows_test.go`.
- `TestSavedKeyIsPrivateInBroadlyReadableDirectory` in `cmd/agent/setup_windows_test.go`.
- Fix disabled: `RejectsBroadGroupRead`, `RejectsHardLink` and the cmd/agent test fail. Fix enabled: all pass.

Behavior change: a key or config file on Windows whose ACL grants broad read is now rejected with `ErrPermission`. Files written by Nabd's setup are hardened and keep working. Users who created key files by hand in a directory with inherited Users/Authenticated Users read must restrict the ACL (for example `icacls <file> /inheritance:r /grant:r "%USERNAME%:F"`).

Not tested: foreign-owner rejection (needs privileges to assign another owner).

## F-02 CI: dev-bypass tag

| Change | File |
|---|---|
| New step `go test -tags nbrowse_dev_bypass ./internal/browser/...` (Linux job) | `.github/workflows/ci.yml` |
| New step failing if any release binary's `go version -m` output contains `nbrowse_dev_bypass` | `.github/workflows/ci.yml` |

Verified locally: the tagged tests pass, and `go version -m` shows `build -tags=nbrowse_dev_bypass` for a tagged build and no tag line for an untagged build. The workflow YAML was not run on GitHub and no YAML parser was available locally, so the workflow syntax is unvalidated.
