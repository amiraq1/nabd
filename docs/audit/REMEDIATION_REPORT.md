# Nabd Controlled Engineering Remediation Report

- **Repository:** `github.com/amiraq1/nabd`
- **Audited Baseline (`main`):** `bad09fe1f1a513be29afbf582462798beaf3a9a7` (untouched)
- **Remediation Branch:** `audit/remediate-20261203`
- **Approved Scope:** `F-001`, `F-002`, `F-003`, `F-004`, `F-005`, `F-006`
- **Toolchain & Host:** `go version go1.27.3 windows/amd64` (isolated `HOME`, `USERPROFILE`, `APPDATA`, `LOCALAPPDATA`, and `TMPDIR` under `%TEMP%\nabd-audit\iso`, `GOFLAGS=-mod=readonly`, provider API keys unset)

---

## 1. Executive Summary

| ID | Severity | Title | Status | Commit |
| :--- | :--- | :--- | :--- | :--- |
| F-001 | HIGH | Unsafe default configuration directory fallback | FIXED | `be59a42` |
| F-002 | HIGH | `browser_start` missing from manual approval enforcement & profile path confinement | FIXED | `28b66e7` |
| F-003 | MEDIUM | Windows private file permissions & ownership insufficiently enforced | FIXED | `26d2ad6` |
| F-004 | MEDIUM | Misleading `/tools` disclosure, MCP gating, and missing host-gated denial audit records | FIXED | `c8f635b` |
| F-005 | MEDIUM | Unbounded browser screenshot storage and symlink/partial-write risks | FIXED | `031e1e9` |
| F-006 | MEDIUM | Arabic/Unicode rendering non-positive clamp, zero-width wrap break, & fuzz invariant | FIXED | `e9361ac` |

Every approved finding is fixed and committed cleanly on `audit/remediate-20261203`. All 12 testable production packages under `./cmd/...` and `./internal/...` (`cmd/nabd-limit` has no test files), `go vet`, `gofmt -l`, 4-target cross-builds (`windows/amd64`, `linux/amd64`, `linux/arm64`, `android/arm64`), 3x `-shuffle=on` runs, and all 3 fuzz targets pass after the final code edit.

---

## 2. Finding-by-Finding Remediation Details

### F-001 — Unsafe Default Configuration Directory Fallback (`FIXED`, `be59a42`)
- **Root Cause:** `defaultConfigDir()` in `cmd/agent/setup.go` previously fell back to a relative workspace-local `".nabd"` path when user config directories could not be resolved, and callers such as `LoadEffectiveConfig` could accept workspace-contained or symlinked/malformed configuration paths without failing closed.
- **Remediation:**
  - Changed `defaultConfigDir()` to return `(string, error)` via `resolveDefaultConfigDir(workspaceDir string)`, removing the relative `".nabd"` fallback.
  - Rejected relative `XDG_CONFIG_HOME`, workspace-contained config directories, and paths with `.git` components (made `hasDotGitComponent` case-insensitive via `strings.EqualFold`).
  - Preserved legitimate Termux (`PREFIX`/`XDG_CONFIG_HOME`/`HOME/.config`) layouts while failing closed when no trusted user config directory can be resolved.
  - Enforced `validateConfigDirNotInWorkspace` inside `LoadEffectiveConfig` and handled `defaultConfigDir()` errors explicitly in `cmd/agent/main.go` (`setup` subcommand and startup exit code `2`).
- **Changed Files:**
  - `cmd/agent/setup.go`
  - `cmd/agent/main.go`
  - `cmd/agent/setup_test.go`
- **Before vs After:** Missing/invalid `HOME` or `XDG_CONFIG_HOME` previously risked loading untrusted workspace `.nabd/` config; now setup and startup fail closed and reject workspace-local, symlinked, or malformed config directories.
- **Regression Tests:** `TestSetupF001ConfigTrustAndFallback` in `cmd/agent/setup_test.go` covering missing `HOME`/config env, missing/relative `XDG_CONFIG_HOME`, workspace-local `.nabd`, malformed config files, symlinked config paths, and valid Termux layout.

### F-002 — `browser_start` Manual Approval Bypass & Profile Confinement (`FIXED`, `28b66e7`)
- **Root Cause:** `browser_start` was missing from `manuallyApprovedTools` (allowing `/auto all` auto-approval), and `user_data_dir` was passed directly without strict containment against arbitrary filesystem paths or post-approval mutation.
- **Remediation:**
  - Added `"browser_start"` to `manuallyApprovedTools` in `internal/tools/registry.go` and bound `browser_start` canonical request identities (`browserstart:sha256:...` via `CanonicalBrowserStart` in `internal/tools/browse.go`) in `approveWithState` and `expectedApprovalIdentity`.
  - Added `ResolveStartRequest`, `resolveConfinedProfileDir`, `validateHostProfileDir`, `ensureNoSymlinksUnderBase`, and `ensureNoSymlinksAbs` in `internal/browser/manager.go`, confining model-supplied `user_data_dir` to clean relative paths (depth 1–4, no `.git`/`.nabd`/`..`/symlinks) under `<Workspace>/.nabd/browse-profiles` created through `os.OpenRoot.MkdirAll(..., 0o700)`.
  - Added TUI preview formatting via `formatBrowserStartApprovalSummary` in `cmd/agent/approval.go`.
- **Changed Files:**
  - `internal/browser/manager.go`
  - `internal/tools/browse.go`
  - `internal/tools/registry.go`
  - `cmd/agent/approval.go`
  - `internal/browser/manager_test.go`
  - `internal/tools/browse_test.go`
  - `cmd/agent/auto_approve_restriction_test.go`
- **Before vs After:** Previously `/auto all` could approve `browser_start` and model-supplied `user_data_dir` lacked confinement; now `browser_start` requires per-call manual approval bound to canonicalized parameters, and profiles are isolated under `.nabd/browse-profiles`.
- **Regression Tests:** `TestF002StartRequestProfilePolicy` (`internal/browser`), `TestF002BrowserStartManualApprovalAndBinding` (`internal/tools`), and `TestF002AutoApproveAllDoesNotBypassBrowserStart` (`cmd/agent`).

### F-003 — Windows Private File Permissions & Ownership (`FIXED`, `26d2ad6`)
- **Root Cause:** `internal/safefs/safefs_windows.go` was previously a permissive stub, leaving `StrictPrivateMode`, `RequireOwner`, and `RejectGroupWrite` unenforced for Windows API key files, config files, and MCP allowlists opened via `safefs.OpenFileNoFollow`.
- **Remediation:**
  - Implemented `checkWindowsPolicy`, `queryWindowsFileSecurity`, `verifyWindowsOwner` (`TokenUser` + `TokenOwner` via `GetTokenInformation`), and `verifyWindowsDACL` in `internal/safefs/safefs_windows.go`.
  - Rejected `Everyone`, `BUILTIN\Users`, `ANONYMOUS LOGON`, `Authenticated Users`, null DACLs, and multi-link files (`NumberOfLinks > 1`) according to `StrictPrivateMode` (read+write) and `RejectGroupWrite` (write-only), distinguishing `ACCESS_DENIED_ACE_TYPE` vs `ACCESS_ALLOWED_ACE_TYPE` and checking primitive Win32 access bits so standard `READ_CONTROL|SYNCHRONIZE` in `FILE_GENERIC_READ` does not trigger false write rejections.
  - Mapped Windows `ERROR_ACCESS_DENIED` to `os.ErrPermission` in `internal/safefs/safefs.go`.
- **Changed Files:**
  - `internal/safefs/safefs.go`
  - `internal/safefs/safefs_windows.go`
  - `internal/safefs/safefs_windows_test.go`
  - `cmd/agent/setup_test.go`
- **Before vs After:** Windows previously accepted `Everyone`-readable/writable or foreign-owned key/config/allowlist files without ACL validation; now owner, DACL (explicit and inherited), and link counts are enforced against the requested `safefs.OpenPolicy`.
- **Regression Tests:** `TestWindowsPolicyEnforcement` in `internal/safefs/safefs_windows_test.go` (covering missing/inaccessible files, valid private ACLs, `Everyone` read/write under `StrictPrivateMode` and `RejectGroupWrite`, inherited `Users`/`Authenticated Users` ACLs, foreign owner via `windowsSecurityHook`, and hard links) and `reject_loose_key_and_config_acl_on_windows` in `cmd/agent/setup_test.go`.

### F-004 — Authoritative Tool Classification, Disclosure, & Denial Auditing (`FIXED`, `c8f635b`)
- **Root Cause:** `RequiresApproval` returned `false` for `HostGated` tools (preserving out-of-band execution semantics), which caused `/tools` in `cmd/agent/main.go`, `isMCPDeniedTool` in `cmd/mcp-server/main.go`, and `RecordDenied` in `internal/tools/registry.go` to misclassify `HostGated` mutating browser tools (`browser_goto`, `browser_click`, `browser_fill`, `browser_fill_form`, `browser_select`, `browser_press`, `browser_scroll`) as read-only or unrecordable for denial audits, while `execute()` logged `"failed"` instead of `"denied"` on `browser.ErrHumanRejected`.
- **Remediation:**
  - Introduced `ToolApprovalClass` (`ToolClassUnknown`, `ToolClassReadOnly`, `ToolClassApprovalRequired`, `ToolClassManualApproval`, `ToolClassHostGated`) and `(r *Registry) ApprovalClass(name string)` in `internal/tools/registry.go` as the single source of truth; derived `RequiresApproval`, `RequiresManualApproval` (failing closed on `ToolClassUnknown`), `IsHostGated`, and `IsReadOnly` from it.
  - Updated `RecordDenied` to accept any registered non-read-only tool (including `HostGated`), updated `execute()` to emit `"event":"denied"` on `browser.ErrHumanRejected`, and blocked `approveWithState` / `RunApproved` on `HostGated` tools.
  - Updated `formatTools()` (`cmd/agent/main.go`) and localized labels (`cmd/agent/i18n.go`: `msgToolsManualApproval`, `msgToolsHostGated`) to distinguish read-only, approval-required, manual-approval, and host-gated tools accurately.
  - Updated `isMCPDeniedTool` (`cmd/mcp-server/main.go`) to deny all tools where `ApprovalClass != ToolClassReadOnly` (blocking `HostGated` and `browser_start` as well).
- **Changed Files:**
  - `internal/tools/registry.go`
  - `internal/tools/browse_test.go`
  - `cmd/agent/i18n.go`
  - `cmd/agent/main.go`
  - `cmd/agent/browse_approval_test.go`
  - `cmd/mcp-server/main.go`
  - `cmd/mcp-server/policy_test.go`
- **Before vs After:** Mutating `HostGated` browser tools were labeled read-only in `/tools`, omitted from `isMCPDeniedTool`, rejected by `RecordDenied`, and audited as `"failed"` on human rejection; now one authoritative `ApprovalClass` governs UI disclosure, MCP filtering, pre-approval guards, and `"denied"` audit events.
- **Regression Tests:** `TestF004AuthoritativeApprovalClassificationAndHostDeniedAudit` (`internal/tools`), `TestF004HostRejectionLoggedAsDenied` & `TestF004FormatToolsDisclosureMatchesRuntimePolicy` (`cmd/agent`), and `TestF004MCPDeniesNonReadOnlyAndHostGatedBrowserTools` (`cmd/mcp-server`).

### F-005 — Unbounded Browser Screenshot Storage (`FIXED`, `031e1e9`)
- **Root Cause:** `Manager.Screenshot` in `internal/browser/manager.go` previously wrote arbitrary-sized PNG files directly with `os.WriteFile`, without concurrency serialization, size limits, per-session or total storage quotas, traversal/symlink containment on `ShotDir`, or atomic temp-file cleanup on write errors.
- **Remediation:**
  - Enforced explicit bounds in `internal/browser/manager.go`: `maxScreenshotBytes` (8 MiB), `maxScreenshotsPerSession` (20), `maxScreenshotTotalCount` (100), and `maxScreenshotTotalBytes` (32 MiB), serialized under `shotMu`.
  - Confined default `.nabd/browse-shots` and validated custom `ShotDir` paths (`openShotRoot`, `openValidatedShotDir`) via `os.OpenRoot`, rejecting control characters, `..` traversal, `.git` components, and directory/file symlinks.
  - Implemented deterministic oldest-first quota eviction and stale `.tmp-*` cleanup (`pruneScreenshotsLocked`) plus atomic temp-file write + `Sync` + `Rename` with synchronous cleanup on failure (`writeShotAtomic`).
- **Changed Files:**
  - `internal/browser/manager.go`
  - `internal/browser/manager_test.go`
- **Before vs After:** Unbounded unserialized writes could accumulate screenshots indefinitely or fail mid-write leaving partial files; now screenshots are size-checked, quota-evicted, symlink-confined via `os.Root`, and written atomically.
- **Regression Tests:** `TestF005ScreenshotStorageBoundsAndSafety` in `internal/browser/manager_test.go` covering max single size, per-session and global quota eviction, concurrent captures, invalid/traversal `ShotDir`, partial-write temp-file cleanup, and symlink attempts.

### F-006 — Arabic/Unicode Wrapping & Fuzz Invariant (`FIXED`, `e9361ac`)
- **Root Cause:**
  1. `FuzzArabicRenderInvariants` in `cmd/agent/arabic_golden_test.go` normalized `width < 1` to `1` (`"뱓"`, `int(-143)`) and asserted `lipgloss.Width(l) <= width`, which is physically impossible when a single indivisible 2-column cluster (Hangul/CJK/Emoji) is rendered at `width = 1` without dropping user content.
  2. In `cmd/agent/arabic_render.go`, `appendWordHardWrapped` broke zero-width clusters (`c.width == 0`) onto separate lines when `curW > maxWidth`, and `renderArabicParagraphSpans` failed to normalize `avail <= 0` before calling `clampClustersToWidth(..., avail)` (which wiped Arabic text to `nil` when `avail <= 0`).
- **Remediation:**
  - Normalized `avail <= 0` to `1` at the entry of `renderArabicParagraphSpans` and `renderArabicStyledText` in `cmd/agent/arabic_render.go`.
  - Guarded `appendWordHardWrapped` in `wrapClustersByWidth` with `c.width > 0` before flushing so trailing zero-width combining clusters stay attached.
  - Refined `FuzzArabicRenderInvariants` in `cmd/agent/arabic_golden_test.go` (`assertWrappedLineWidthInvariant`) so a line may exceed `width` only when it consists of a single indivisible positive-width cluster whose own width exceeds `width`, preserving multi-cluster wrapping enforcement and zero content loss.
- **Changed Files:**
  - `cmd/agent/arabic_render.go`
  - `cmd/agent/arabic_golden_test.go`
- **Before vs After:** Fuzzing aborted on 2-column wide runes at `width = 1`, zero-width marks split across lines after wide runes, and `avail <= 0` wiped Arabic paragraphs; now all fuzz runs and wide/combining/non-positive-width edge cases preserve cluster integrity and content.
- **Regression Tests:** `TestF006UnicodeWrappingBoundaryAndWideClusterInvariants` (16 subtests) and `FuzzArabicRenderInvariants` in `cmd/agent/arabic_golden_test.go`.

---

## 3. Full Verification Results (Run After Final Code Edit `e9361ac`)

### Passing Checks
- **`gofmt -l cmd internal` / `git ls-files '*.go' | gofmt -l`:** Clean (`0` unformatted files).
- **`go vet ./cmd/... ./internal/...`:** `EXIT 0`.
- **`go test -count=1 -cover ./cmd/... ./internal/...`:** `EXIT 0`
  - `github.com/amiraq1/nabd/cmd/agent`: `ok` (`18.174s`, `83.3%` statements)
  - `github.com/amiraq1/nabd/cmd/mcp-guard`: `ok` (`7.888s`, `0.0%` statements)
  - `github.com/amiraq1/nabd/cmd/mcp-server`: `ok` (`0.627s`, `66.0%` statements)
  - `github.com/amiraq1/nabd/cmd/nabd-limit`: `[no test files]` (`0.0%` statements)
  - `github.com/amiraq1/nabd/cmd/nabd-sandbox-probe`: `ok` (`1.887s`, `58.3%` statements)
  - `github.com/amiraq1/nabd/internal/audit`: `ok` (`26.383s`, `76.5%` statements)
  - `github.com/amiraq1/nabd/internal/browser`: `ok` (`4.458s`, `65.9%` statements)
  - `github.com/amiraq1/nabd/internal/llm`: `ok` (`4.967s`, `87.2%` statements)
  - `github.com/amiraq1/nabd/internal/memory`: `ok` (`4.434s`, `76.4%` statements)
  - `github.com/amiraq1/nabd/internal/safefs`: `ok` (`2.802s`, `70.5%` statements)
  - `github.com/amiraq1/nabd/internal/sandbox`: `ok` (`1.720s`, `81.1%` statements)
  - `github.com/amiraq1/nabd/internal/shadow`: `ok` (`11.738s`, `80.7%` statements)
  - `github.com/amiraq1/nabd/internal/tools`: `ok` (`37.093s`, `72.2%` statements)
- **`go test -count=3 -shuffle=on ./cmd/... ./internal/...`:** `EXIT 0` across all 12 testable packages (`cmd/agent` `58.491s`, `cmd/mcp-guard` `13.405s`, `cmd/mcp-server` `2.010s`, `cmd/nabd-sandbox-probe` `1.823s`, `internal/audit` `78.056s`, `internal/browser` `9.145s`, `internal/llm` `10.128s`, `internal/memory` `10.988s`, `internal/safefs` `5.200s`, `internal/sandbox` `1.611s`, `internal/shadow` `29.620s`, `internal/tools` `209.242s`).
- **Cross-Compilation (`./cmd/agent`, `./cmd/mcp-guard`, `./cmd/mcp-server`, `./cmd/nabd-limit`, `./cmd/nabd-sandbox-probe`):**
  - `windows/amd64`: `EXIT 0`
  - `linux/amd64`: `EXIT 0`
  - `linux/arm64`: `EXIT 0`
  - `android/arm64`: `EXIT 0`
- **Fuzz Regressions (`-fuzztime=5s -fuzzminimizetime=2s`):**
  - `FuzzArabicRenderInvariants` (`./cmd/agent`): `PASS` (`4932` execs, `26.965s`)
  - `FuzzResolveSafePath` (`./internal/tools`): `PASS` (`652` execs, `49.766s`)
  - `FuzzApplyEdit` (`./internal/tools`): `PASS` (`15853` execs, `53.463s`)

### Blocked Verification & Mitigations
- **`go test -race`:** `BLOCKED` on this host (`CGO_ENABLED` defaults disabled; with `CGO_ENABLED=1`, fails with `cgo: C compiler "gcc" not found: executable file not found in %PATH%`). Mitigated locally with `go test -count=3 -shuffle=on ./cmd/... ./internal/...` (`EXIT 0`); run `go test -race` in CI on `linux/amd64` with `gcc` enabled.
- **`govulncheck`:** `BLOCKED` (`govulncheck` executable not installed in host environment).
- **Linux/Android runtime execution (seccomp/rlimits, POSIX `0600` key checks, live Chromium integration):** `BLOCKED` on Windows host (`windows/amd64`); cross-compilation verified cleanly for `linux/amd64`, `linux/arm64`, and `android/arm64`.

---

## 4. Root `go test ./...` Failure Diagnosis (Untracked `poc/` Directory)

Running `go test ./...` at the repository root exits with code `1` after passing every `cmd/*` and `internal/*` package due to pre-existing untracked files inside the module tree:
```
# github.com/amiraq1/nabd/تدقيق-أمني-NabdCoder-2026-11-28/poc/cmd/agent
malformed import path "github.com/amiraq1/nabd/تدقيق-أمني-NabdCoder-2026-11-28/poc/cmd/agent": invalid char 'ت'
FAIL	github.com/amiraq1/nabd/تدقيق-أمني-NabdCoder-2026-11-28/poc/cmd/agent [setup failed]
# github.com/amiraq1/nabd/تدقيق-أمني-NabdCoder-2026-11-28/poc/internal/tools
malformed import path "github.com/amiraq1/nabd/تدقيق-أمني-NabdCoder-2026-11-28/poc/internal/tools": invalid char 'ت'
FAIL	github.com/amiraq1/nabd/تدقيق-أمني-NabdCoder-2026-11-28/poc/internal/tools [setup failed]
```
**Cause:** The `go` toolchain's `./...` pattern expands all subdirectories inside the Go module root that lack their own `go.mod` or `.go` ignore rule (`_` / `.` prefix or `go.mod` boundary) and synthesizes Go import paths containing the Arabic characters `تدقيق-أمني-...`, which are invalid in Go import paths.
**Preservation:** Untouched during this remediation in accordance with user-state safety rules.
**Recommended Safe Options (user action):**
1. Move `تدقيق-أمني-NabdCoder-2026-11-28` outside `d:\nabd` (or under an underscore-prefixed archival folder such as `_audit_archive/`), or
2. Place an empty/module `go.mod` inside `تدقيق-أمني-NabdCoder-2026-11-28/` if it must stay inside the workspace so `./...` treats it as a separate module boundary, or
3. Continue running explicit package scopes (`go test ./cmd/... ./internal/...`).

---

## 5. Remaining Risks & Pre-Existing Untracked State

- **Preserved Untracked Workspace Items:** `.agents/skills/context7/`, `bootstrap.js`, `docs/audit/CODE_QUALITY_AUDIT.md`, `nabd-agent`, `nabd-agent.exe`, `nabd-mcp-guard`, `nabd-mcp-guard-linux-arm64`, and `تدقيق-أمني-NabdCoder-2026-11-28/` were left intact.
- **Unverified Runtime Targets:** Linux seccomp / Termux runtime behavior and live `nabd-browse` Chromium end-to-end execution remain to be verified on target hosts (`linux/amd64`, `android/arm64`) prior to merging `audit/remediate-20261203`.
