> **Archived report — historical evidence only.** This document applies only to the commits and branches identified below and does not represent the current state of `main`.

# Final Release Hardening & Readiness Report — Nabd

- **Repository:** `github.com/amiraq1/nabd`
- **Base Branch (`main`):** `bad09fe1f1a513be29afbf582462798beaf3a9a7` (unmodified)
- **Working Branch (`audit/remediate-20261203`):** `600ad50ce7c2a2be85123205b96e3498914cf03b` (plus this report commit)
- **Hosts Verified:**
  - Windows native: `go version go1.27.3 windows/amd64` (isolated `%TEMP%\nabd-audit\review-iso`)
  - Real Linux (WSL2 `Ubuntu-24.04`): `Linux 6.18.58.1-microsoft-standard-WSL2 x86_64`, `go1.27.0 linux/amd64`, `gcc 13.3.0`, `bubblewrap 0.9.0`, `Google Chrome 158.0.8127.88` (clean `git archive HEAD` tree on Linux ext4 under `/tmp/nabd-linux-ci*`)
  - `GOFLAGS=-mod=readonly`, provider API keys unset

---

## 1. Overall Release Decision

### **CONDITIONALLY READY**

All six audited findings (`F-001`–`F-006`) and all four release-hardening fixes (Tasks 1–4) are implemented cleanly, committed on `audit/remediate-20261203`, and verified across native Windows (`gofmt`, `go vet`, `-count=1 -cover`, `-count=3 -shuffle=on`, 4-target cross-compilation, and 3 fuzz targets) as well as real `linux/amd64` (`Ubuntu-24.04` WSL2: `gofmt`, `go vet`, `-race` on `internal/tools`, `internal/sandbox`, kernel-enforced `cmd/mcp-guard` seccomp, `cmd/nabd-sandbox-probe`, `bwrap` execution, and live `Google Chrome 158.0.8127.88` `nabd-browse` integration).

Release remains **`CONDITIONALLY READY`** (not yet unconditionally `RELEASE READY`) because:
1. **Android ARM64 / Termux runtime verification (Task 6) is `BLOCKED`** (`adb devices` lists zero devices; no Android SDK emulator image present).
2. **`govulncheck` is `BLOCKED`** (binary unavailable in both Windows and Ubuntu-24.04 WSL2 environments).
3. **One pre-existing WSLg clipboard test failure (`TestClipboardDefaultCmdRunnerHangAndForkCleanup` at `cmd/agent/clipboard_unix_test.go:242`)** occurred in Linux `cmd/agent` runs when both `WAYLAND_DISPLAY` and `DISPLAY` are present without `xclip`/`xsel`.

---

## 2. Complete Remediation & Hardening Commits (`main..audit/remediate-20261203`)

| Commit | Task / Finding | Summary of Changes |
| :--- | :--- | :--- |
| `be59a42` | `F-001` | Fail closed on missing/invalid/workspace-contained config dirs; remove `".nabd"` fallback (`cmd/agent/setup.go`, `cmd/agent/main.go`, `cmd/agent/setup_test.go`). |
| `28b66e7` | `F-002` | Require manual approval for `browser_start`, bind canonical args via `CanonicalBrowserStart`, confine `user_data_dir` under `.nabd/browse-profiles` via `os.OpenRoot` (`internal/browser/manager.go`, `internal/tools/browse.go`, `internal/tools/registry.go`, `cmd/agent/approval.go`, tests). |
| `26d2ad6` | `F-003` | Implement Windows owner (`TokenUser`/`TokenOwner`), DACL (explicit/inherited, deny ordering, primitive masks), null-DACL, and hard-link checks (`internal/safefs/safefs_windows.go`, `internal/safefs/safefs.go`, `internal/safefs/safefs_windows_test.go`, `cmd/agent/setup_test.go`). |
| `c8f635b` | `F-004` | Introduce authoritative `ToolApprovalClass` (`ApprovalClass`), unify `/tools`, `isMCPDeniedTool`, `RecordDenied`, `RunApproved` host-gated guards, and `"denied"` events on `browser.ErrHumanRejected` (`internal/tools/registry.go`, `cmd/agent/main.go`, `cmd/agent/i18n.go`, `cmd/mcp-server/main.go`, tests). |
| `031e1e9` | `F-005` | Enforce serialized, `os.OpenRoot`-confined, bounded atomic screenshot writes (`8 MiB` single, `20` per session, `100` files / `32 MiB` total) (`internal/browser/manager.go`, `internal/browser/manager_test.go`). |
| `e9361ac` | `F-006` | Normalize `avail <= 0` to `1` in `renderArabicParagraphSpans`/`renderArabicStyledText`, keep zero-width combining clusters attached in `appendWordHardWrapped`, and enforce single-oversized-cluster width invariant (`cmd/agent/arabic_render.go`, `cmd/agent/arabic_golden_test.go`). |
| `e4a3cc2` | Docs | Add initial `docs/audit/REMEDIATION_REPORT.md`. |
| `bf9abf8` | **Task 1** | Make scan timeouts observable (`SkillsIncomplete`/`CommandsIncomplete = true`, `"scan timeout reached"`, error set), add `loadProjectContextWithTimeout` & `initialModelWithOptions`, inject 15s test scan budget in `TestProjectSkillsDiscoveryOrderingAndBounds`, and add `TestProjectSkillsScanTimeoutIsObservableAndMarksIncomplete` (`cmd/agent/project_rules.go`, `cmd/agent/skills.go`, `cmd/agent/main.go`, `cmd/agent/project_rules_test.go`, `cmd/agent/skills_test.go`). |
| `32474ba` | **Task 2** | Add `WinBuiltinGuestsSid` (`S-1-5-32-546`) and fail-closed `ACCESS_ALLOWED_OBJECT_ACE_TYPE` (`5`) rejection in `verifyWindowsDACL`; clarify Windows hard-link policy doc comment (`internal/safefs/safefs.go`, `internal/safefs/safefs_windows.go`, `internal/safefs/safefs_windows_test.go`). |
| `441247c` | **Task 3** | Replace string-path `os.ReadDir(resolvedDir)` in `Manager.pruneScreenshotsLocked` with root-relative `root.Open(".")` -> `ReadDir(-1)` and add quota-exhaustion / ENOSPC cleanup tests (`internal/browser/manager.go`, `internal/browser/manager_test.go`). |
| `600ad50` | **Task 4** | Add `(r *Registry) ToolNamesByClass`, derive `protectedToolsSummary` dynamically from `ApprovalClass`, and unify startup warnings (`msgWarnAutoAllStartup`), `/auto` usage (`msgAutoManualAlwaysNote`), `/auto all` confirm prompt (`msgAutoConfirmPrompt`), and activation warnings (`msgAutoAllSetWarning`) across EN & AR (`internal/tools/registry.go`, `cmd/agent/main.go`, `cmd/agent/i18n.go`, `cmd/agent/browse_approval_test.go`). |

---

## 3. Hardening Tasks Review & Accepted Limitations

### Task 1 — Skill Discovery Reliability (`bf9abf8`)
- **Root cause:** `TestProjectSkillsDiscoveryOrderingAndBounds` previously failed with `expected 32 skills, got 28` under 13-package parallel `-count=3` disk contention because `projectScanTimeout` (`2 * time.Second`) expired during sequential NTFS `CreateFile`/`GetFileInformationByHandle` scans across 35 newly created skill directories, and `discoverProjectSkills` returned early on `context.DeadlineExceeded` without setting `SkillsIncomplete = true` or a timeout skip reason.
- **Resolution:** Production `projectScanTimeout` remains `2 * time.Second`, timeouts now unconditionally mark `SkillsIncomplete` / `CommandsIncomplete = true` and record `"scan timeout reached"`, and `newProjectTestModelWithTimeout(..., 15*time.Second)` provides a deterministic scan budget for the 35-skill NTFS test fixture.

### Task 2 — Windows Security Final Review (`32474ba`)
- **Verified controls:** Handle-bound `GetSecurityInfo` owner check (`TokenUser` + `TokenOwner`), `ACCESS_DENIED_ACE_TYPE` evaluated before `ACCESS_ALLOWED_ACE_TYPE` matching Win32 order, primitive rights masks avoiding `READ_CONTROL|SYNCHRONIZE` false positives, `WinWorldSid`, `WinBuiltinUsersSid`, `WinBuiltinGuestsSid`, `WinAnonymousSid`, `WinAuthenticatedUserSid`, null-DACL rejection, `ACCESS_ALLOWED_OBJECT_ACE_TYPE` (`5`) fail-closed rejection, and `NumberOfLinks > 1` rejection.
- **Accepted platform limitations:** Win32 lacks `openat(dirfd)` for intermediate directory traversal (documented in `VerifyDirNoReparseWindows`, mitigated by holding directory handles open); foreign-owner rejection is verified via `windowsSecurityHook` when running without `SeRestorePrivilege`.

### Task 3 — Screenshot Filesystem Hardening (`441247c`)
- **Verified controls:** Directory enumeration (`root.Open(".")` -> `ReadDir(-1)`), `root.Lstat`, `root.Remove`, `root.OpenFile`, and `root.Rename` all execute via `*os.Root` under disjoint `shotMu`, with symlink rejection, 8 MiB single / 20 per-session / 100 files / 32 MiB total quotas, deterministic oldest-first eviction, and synchronous temp-file cleanup on write/ENOSPC failures.
- **Accepted limitation:** Host-configured `Config.ShotDir` (non-model) validates symlinks before `os.OpenRoot(abs)`.

### Task 4 — Approval Disclosure Consistency (`600ad50`)
- **Verified controls:** `Registry.ApprovalClass` -> `ToolNamesByClass` -> `protectedToolsSummary` drives startup warnings, `/auto` status, `/auto all` confirm prompts, and `/auto all` activation warnings in both English and Arabic, matching `/tools`, runtime policy (`RequiresApproval`, `RequiresManualApproval`, `IsHostGated`), MCP (`isMCPDeniedTool`), and `.nabd/audit.log` `"denied"` events.

---

## 4. Verification Matrix & Exact Command Results (Commit `600ad50`)

### A. Windows Native (`windows/amd64`, `go1.27.3`)
| Check | Scope | Result | Timing / Notes |
| :--- | :--- | :--- | :--- |
| `gofmt -l cmd internal` | Repo Go files | **PASS** | `EXIT 0` (no unformatted files) |
| `go vet ./cmd/... ./internal/...` | All 13 packages | **PASS** | `EXIT 0` |
| `go test -count=1 -cover ./cmd/... ./internal/...` | All 13 packages (`nabd-limit` has no test files) | **PASS** | `EXIT 0` (`cmd/agent` `20.691s` `83.4%`, `internal/tools` `38.918s` `72.0%`, `internal/browser` `5.534s` `66.3%`, `internal/safefs` `3.227s` `70.4%`) |
| `go test -count=3 -shuffle=on ./cmd/... ./internal/...` | All 12 testable packages x3 shuffled | **PASS** | `EXIT 0` (`cmd/agent` `89.035s`, `internal/tools` `164.201s`, all ok) |
| Cross-builds (`./cmd/agent`, `mcp-guard`, `mcp-server`, `nabd-limit`, `nabd-sandbox-probe`) | `windows/amd64`, `linux/amd64`, `linux/arm64`, `android/arm64` | **PASS** | `EXIT 0` on all 4 target architectures |
| `go test -fuzz=FuzzArabicRenderInvariants -fuzztime=5s ./cmd/agent` | Unicode wrapping fuzzer | **PASS** | `10835` execs (`20.704s`), `EXIT 0` |
| `go test -fuzz=FuzzResolveSafePath -fuzztime=5s ./internal/tools` | Path confinement fuzzer | **PASS** | `2847` execs (`33.258s`), `EXIT 0` |
| `go test -fuzz=FuzzApplyEdit -fuzztime=5s ./internal/tools` | Edit integrity fuzzer | **PASS** | `38234` execs (`31.160s`), `EXIT 0` |
| `CGO_ENABLED=1 go test -race -count=1 ./internal/safefs` | Windows `-race` | **BLOCKED** | `cgo: C compiler "gcc" not found in %PATH%` |

### B. Real Linux (`Ubuntu-24.04` WSL2, `go1.27.0 linux/amd64`, `gcc 13.3.0`, `bwrap 0.9.0`, `Chrome 158.0.8127.88`)
| Check | Scope | Result | Timing / Notes |
| :--- | :--- | :--- | :--- |
| `gofmt -l cmd internal` & `go vet ./cmd/... ./internal/...` | All 13 packages | **PASS** | `EXIT 0` |
| `go test -race -count=1 ./cmd/... ./internal/...` (full parallel batch) | All packages | **PARTIAL FAIL** | `cmd/mcp-guard` (`61.179s`), `cmd/mcp-server` (`1.662s`), `cmd/nabd-sandbox-probe` (`1.174s`), `internal/audit`, `internal/browser`, `internal/llm`, `internal/memory`, `internal/safefs`, `internal/sandbox` (`74.250s`), `internal/shadow` all **PASS**; `cmd/agent` failed in `TestClipboardDefaultCmdRunnerHangAndForkCleanup` (`clipboard_unix_test.go:242`); `internal/tools` timed out under 13-pkg parallel `-race` load (`TestGoVerifySandboxHidesWorkspaceSecrets` `120.74s`, `TestIntegrationFIFORejectedWithoutBlocking` `2.01s`) |
| `go test -race -count=1 ./internal/tools` (package-isolated) | `internal/tools` (`TestIntegrationFIFO*`, `TestGoVerifySandbox*`, & full pkg) | **PASS** | Targeted `68.746s` **PASS**; full `./internal/tools` `152.757s` `EXIT 0` |
| `go test -race -v -count=1 -run 'TestSetup\|TestF00\|TestAutoApprove\|TestProjectSkills\|TestArabicGolden\|TestI18n' ./cmd/agent` | All F-001..F-006 & reliability suites in `cmd/agent` | **PASS** | `2.235s`, `EXIT 0` (Windows-only ACL subtest skipped cleanly) |
| `go test -count=3 -shuffle=on ./cmd/... ./internal/...` | All 12 testable packages | **PARTIAL FAIL** | 11/12 packages **PASS** (including `internal/tools` `491.711s` and `internal/sandbox` `78.610s`); `cmd/agent` failed solely on `TestClipboardDefaultCmdRunnerHangAndForkCleanup` (WSLg `WAYLAND_DISPLAY` + `DISPLAY` with missing `xclip`/`xsel` overwrites `lastLocalErr`) |
| `go test -v -count=1 ./internal/sandbox ./cmd/mcp-guard ./cmd/nabd-sandbox-probe` | Real `bwrap`, kernel seccomp BPF, RLIMIT/cgroups/namespaces | **PASS** | `EXIT 0` (`internal/sandbox` `8.756s`, `cmd/mcp-guard` `3.425s`, `cmd/nabd-sandbox-probe` `0.040s`) |
| `bwrap --ro-bind / / ... /bin/true` & `google-chrome --headless=new ...` | Standalone binary checks | **PASS** | Both `EXIT 0` |
| Live `nabd-browse` + `Google Chrome 158.0.8127.88` smoke test (`TestLiveChromeBrowserManagerSmoke`) | `Manager.Start` -> `Goto(127.0.0.1)` SSRF check -> `Snapshot` -> `Screenshot` -> `CloseSession` | **PASS** | `7.124s`, `EXIT 0` (confirmed `SSRF_BLOCKED` on `127.0.0.1` + real `4745`-byte PNG written under `.nabd/browse-shots/`) |
| `govulncheck` | Vulnerability scan | **BLOCKED** | Not installed on Windows or WSL2 |

### C. Android ARM64 / Termux (`android/arm64`)
| Check | Result | Notes |
| :--- | :--- | :--- |
| Cross-compilation (`GOOS=android GOARCH=arm64`) | **PASS** | All 5 binaries built cleanly (`EXIT 0`) |
| Actual Termux runtime execution (startup, config dir, permissions, workspace confinement, rlimits, `proot`, Arabic terminal rendering, browser) | **BLOCKED** | `adb devices` shows zero connected devices; no Android SDK emulator installed |

---

## 5. Remaining Blockers & Recommended Next Actions

1. **Android ARM64 / Termux Hardware Smoke Test (Required for `RELEASE READY`):** Copy cross-built `android/arm64` binaries (`nabd-agent`, `nabd-mcp-guard`, `nabd-mcp-server`, `nabd-limit`, `nabd-sandbox-probe`) to an actual Termux ARM64 environment and verify startup, `$HOME/.config/nabd` resolution, POSIX `0600` key checks, `.nabd` workspace isolation, rlimits/`proot`, and Arabic TUI rendering.
2. **`govulncheck` Scan (Required for `RELEASE READY`):** Run `govulncheck ./cmd/... ./internal/...` in CI where `govulncheck` is installed.
3. **WSLg Clipboard Test (`cmd/agent/clipboard.go` / `clipboard_unix_test.go:242`, non-blocking for F-001..F-006):** Preserve `exec.ErrWaitDelay` instead of letting missing fallback `xclip`/`xsel` overwrite `lastLocalErr` when both `WAYLAND_DISPLAY` and `DISPLAY` are set.
4. **Root `go test ./...` Workspace Hygiene (User action):** Move untracked `تدقيق-أمني-NabdCoder-2026-11-28/` outside the Go module root (or add a nested `go.mod` / `_` prefix) so root `go test ./...` does not fail import-path validation on Arabic characters.
5. **Merge Gate:** Do **not** merge `audit/remediate-20261203` into `main` until Termux ARM64 runtime checks and `govulncheck` complete cleanly.
