> **Archived report — historical evidence only.** This document applies only to the commits and branches identified below and does not represent the current state of `main`.

# SECURITY_AUDIT

Base: `main` @ `bad09fe`. Branch `audit/deep-review-2026` (worktree `D:\nabd-audit`). Raw logs: `D:\nabd-audit-evidence` (outside the repository).

Evidence status labels: **OBSERVED** (reproduced by execution), **INFERRED** (code analysis only), **UNKNOWN**, **FIXED** (fix plus a regression test that passed, and failed without the fix), **NOT REPRODUCIBLE**, **DESIGN LIMITATION**, **TEST GAP**.

Environments actually used: Windows 11 amd64 (standard user, not elevated), Go 1.27.3; Ubuntu 24.04 on WSL2 (kernel 6.18.58.1-microsoft-standard-WSL2, amd64, bubblewrap 0.9.0, gcc, uid 1000). Not available: Linux arm64, Android, Termux, an elevated Windows shell, GitHub Actions, Chrome.

## Coverage

| Area | Depth | Result |
|---|---|---|
| A approval and auto modes | code traced end to end; existing tests pass on Windows and Linux | no bypass found (INFERRED + existing tests OBSERVED passing) |
| B filesystem | safefs, approval state binding | see F-01 |
| C key files | Windows policy rewritten and tested | F-01 FIXED |
| D audit log | state write path read; existing crash/rotation/tamper tests pass on Windows and Linux; no new crash tests written | no new finding; checkpoint recommendation below |
| E shadow | structure read | DESIGN LIMITATION D-03 |
| F sandbox | production go_verify profile executed on Linux | F-03 FIXED (test gap closed) |
| G browser | `nabd-browse` v0.2.0-alpha source read in part; unit tests run | see G section |
| H LLM | no streaming exists | NOT APPLICABLE |
| I web | SSRF path read; HTML extractor attacked | F-04 FIXED |
| J memory, rules, skills | trust labeling, bounds, injection paths read; existing tests inventoried | no vulnerability found |

## Findings

### F-01 (P1) Windows private-file validation for OpenAI/Gemini keys and config.json: FIXED
- Original status: OBSERVED earlier (tests failed without the check). Root cause: `safefs.OpenFileNoFollow` on Windows ignored `RequireOwner` and `StrictPrivateMode`; `writeSecureFile` used `Chmod(0600)`, which does not set an ACL on Windows.
- Fix (commits a882046, bdf3a24): on Windows the policy is applied on the **same handle that is then read** (`CheckPrivateHandleWindows`, `GetFileInformationByHandle`, `GetSecurityInfo(handle)`), so there is no check-then-reopen window. Policy is an allowlist: only the current user, the token's default owner, SYSTEM, BUILTIN\Administrators and CREATOR OWNER may appear in allow ACEs that grant read, write, delete, WRITE_DAC, WRITE_OWNER, generic or MAXIMUM_ALLOWED access. INHERIT_ONLY ACEs are skipped; attribute-only and READ_CONTROL-only access is not flagged; a NULL DACL, an unreadable DACL and unsupported allow-ACE types fail closed; deny ACEs never excuse a later allow ACE. Owner must be the current user, the token default owner or Administrators. More than one hard link is rejected. Reparse points in any path component are rejected before the open.
- Newly saved keys: `HardenPrivateFile` writes a protected DACL (user and SYSTEM only) **before** secret bytes are written to the temp file; the file is then renamed over the target. `os.Rename` replaces atomically, with remove-and-rename only as a fallback.
- Error messages name the path, the reason (principal and mask), the `icacls` fix and the verification command, and never include key content (OBSERVED: `TestRejectedKeyErrorNamesPathAndRemediationWithoutSecret`).
- Evidence (Windows, standard user): all `internal/safefs` and `cmd/agent` ACL tests pass; disabling the policy call makes `TestPrivatePolicyRejectsBroadGroupRead`, `...ArbitraryForeignPrincipal`, `...HardLink`, `TestSavedKeyIsPrivateInBroadlyReadableDirectory`, `TestRejectedKeyError...` and `TestDocumentedManualMigration...` fail.
- **Compatibility impact (OBSERVED on this machine).** The allowlist rejected ordinary files in `%LOCALAPPDATA%\Temp` because that directory inherits Modify ACEs for per-user service accounts (`msg_*`), other SIDs and AppContainer SIDs, and `%APPDATA%` here carries a read ACE for a sandbox group. Hand-made key files in such directories are now refused until their ACL is tightened (the error shows how). Files written by Nabd's own setup are unaffected. The previous blacklist (Everyone/Users/Anonymous) accepted them. Test roots are now hardened (`HardenPrivateDir`) so tests do not depend on the host's temp ACL.
- Remaining risk: the check inspects the file's own DACL only. It does not evaluate the parent directory (a principal who can delete children can replace the file) or privileges such as SeBackupPrivilege. Foreign owners are tested on SDDL descriptors, not on a real file (assigning another owner needs privileges). The elevated-token test **was not executed** (the session is not elevated). Observed in the standard session: file owner = token default owner = user SID.

### F-02 (P3) CI never ran dev-bypass tests nor checked release artifacts: FIXED (workflow not yet executed on GitHub)
- The check now parses the compiler-recorded `build -tags=` line of `go version -m` as a comma-separated list, fails on missing metadata, and a positive control builds a tagged binary and requires detection. Logic OBSERVED on Linux against five real binaries (clean, tagged, tag in a list, look-alike `nbrowse_dev_bypass_not`, non-Go file): exit 0, 1, 1, 0, 2 as intended. Tagged tests of `internal/browser` pass on Windows and Linux (19 tests each).
- Not proven: that the workflow runs green on GitHub. `actionlint` was not run (see TEST_RESULTS).

### F-03 (P1 for proof, no vulnerability found) go_verify writable sandbox profile: FIXED as a test gap
- OBSERVED: `sandbox.Prove` exercises the read-only profile (`sandbox_linux.go:171`) while go_verify runs `WritableWorkspace:true`, `ProcessLimit:64`, default 2 GiB `RLIMIT_AS`, extra read-only binds and workspace masks (`registry.go` `goVerifyCommand`). Timeout/cancellation tests for go_verify used the unsandboxed fake-`go` path only.
- New Linux tests run the production `go_verify` path inside real bubblewrap (WSL2): workspace write persists on the host; `..`, symlink-to-`..` and `/tmp` writes do not reach the host; `/etc`, `/root`, `/var`, `/proc/1/root` are invisible; no user dotfiles; no host environment secret; `CapEff=0`; process limit stops a 300-child fork bomb at ~10 children; memory hog stops at 768 MiB under a 2048 MiB address-space limit and go_verify reports failure; cancellation leaves no process from the sandbox (3 processes visible before, 0 after); removing bwrap after configuration makes go_verify fail closed without running project code.
- Mutation evidence: ProcessLimit 64 to 4096 fails the process test; dropping `--die-with-parent` fails the cancellation test (two processes survived); adding `--cap-add ALL` fails the capability test.
- OBSERVED design facts: `NoNewPrivs: 1`, **`Seccomp: 0`**. The go_verify profile has no seccomp filter (the MCP path has one through `mcp-guard`). Namespaces and zero capabilities are the boundary. **DESIGN LIMITATION / hardening candidate (P3).**
- Not proven: the memory test was not mutation-checked; Linux arm64; Ubuntu 26.04 runners with AppArmor user-namespace policy; the network-isolation case is covered by the pre-existing `TestGoVerifySandboxHidesWorkspaceSecrets` (still passing), DNS-specific cases are not separately tested (no network namespace interfaces, so resolvers cannot reach anything: INFERRED).

### F-04 (P2) Quadratic HTML extraction allows a CPU-bound hang from a hostile page: FIXED
- OBSERVED before the fix: `extractHTMLText` on 1 MiB of `<!--x-->` took 42.5 s; 1 MiB of `<a ` ran past 9 minutes (killed by test timeout). `web_fetch` caps bodies at 512 KiB but extraction runs after the request, outside the 15 s timeout. At 512 KiB, old code needed 2.3 s for comments and more than 5 s for unclosed tags, and 8 of 11 adversarial shapes exceeded 1 s.
- Root cause: every comment searched the whole remaining document for `--!>`; every failed tag, declaration or processing-instruction search rescanned to EOF and was retried at the next `<`.
- Fix: single-pass `commentEnd`; a work budget (64x input plus 1 MiB) charged by failed forward searches, after which the rest of the document is dropped. Output stays a bounded untrusted excerpt.
- Regression tests: `TestExtractHTMLTextIsLinearOnAdversarialInput` (11 shapes at 512 KiB, 1 s ceiling, runs in 0.2 s total after the fix), `TestExtractHTMLTextCommentSemanticsUnchanged`, `TestExtractHTMLTextKeepsNormalDocuments`, `TestFetchOutputKeepsPageInstructionsAsBoundedUntrustedData`.
- Pinned limitation: the extractor does not evaluate CSS, so `display:none` text is returned as untrusted data (test logs it).

## Browser (`nabd-browse` v0.2.0-alpha)
- Pinned: go.sum h1 `npx2Jq6S...`, upstream `https://github.com/amiraq1/nabd-browse`, tag `v0.2.0-alpha`, revision `c8ae87796abdb2906a7d9ee3f10bb9220b450dd8` (from the module cache `.info`). The module cache hash matched go.sum (OBSERVED by `go mod verify`).
- Licensing: the module archive contains no LICENSE file. The Nabd repository is MIT (same owner). **UNKNOWN** whether `nabd-browse` carries a license upstream; not concluded.
- INFERRED from source: approvals are bound to a 7-tuple (session, target, snapshot, action, ref, fingerprint, URL), single use, at most 120 s, and the agent-facing `AgentGate` has no Approve method. The development egress bypass exists only behind `//go:build nbrowse_dev_bypass` in the library as well (`internal/egress/bypass_off.go` constant false) and its default-build test expects `POLICY_DENIED`. `NoSandbox` is a runtime option recorded in the library's audit as `SandboxDisabled`; Nabd sets it only through the tagged `applyDevBypass`.
- OBSERVED: the library's unit tests for safety, egress, agent, audit, session and the root package pass on Windows, with and without the tag.
- UNKNOWN / not executed: anything that needs Chrome (CDP, renderer isolation, proxy authentication, real navigation and redirect enforcement), the netns egress canary on Linux, and whether the human-approval channel in the Nabd TUI cannot be reached by the model (host integration was read only at its header).

## Memory, project rules and skills (J)
- INFERRED + existing tests: project rules (NABD.md/AGENTS.md, 8 KiB) and skills are read through `os.Root` or no-follow opens, injected as **user-role** messages labeled lower priority and untrusted, never as system messages; skills load only on explicit `/skill`; the user is notified when rules are loaded; `NABD_NO_PROJECT_RULES=1` disables them. Memory is workspace-scoped (`.nabd/memory`), bounded (500 entries, 2 MiB, 2 KiB body), strictly parsed, secret-screened on save, saved only after human approval, and returned tagged `[UNTRUSTED WORKSPACE MEMORY]`.
- DESIGN LIMITATION: labels are advisory to the model; auto-loaded project rules arrive as a user-role message. The control that matters is the approval layer, which does not depend on model obedience (existing `TestProjectPromptInjectionPreservesTrustAndApprovalGates`).
- No concrete vulnerability established. No new tests were added for J. TEST GAP: no test for cross-workspace memory leakage beyond `TestMemoryToolsSecretRejectionAndNabdIsolation`.

## Approval and `/auto` modes (A)
- Modes are exactly `off`, `readonly`, `all`. Tool execution requires either a manual token or `Approve*Auto`, which refuses `go_verify`, `mcp_call`, `web_search`, `web_fetch`, `memory_save` and host-gated tools at a single enforcement point (`approveWithState`), and `all` mode only covers calls queued after it was enabled.
- **Residual risk (DESIGN LIMITATION, documented, unchanged):** in `all` mode tool output is disclosed to the model without review even when `advisorySecretWarnings` fires (`main.go:812`); `readonly` pauses for review on secret-like output. Existing test `TestAutoApprove_AllMode` (Case B) pins this. Redaction before disclosure is possible without changing execution semantics, but the heuristic list is explicitly incomplete (`advisorySecretPatterns`), so redaction would reduce, not remove, the exposure.
- Proposal, needs your approval, not implemented: in `all` mode, when `advisorySecretWarnings` is non-empty, fall back to the review prompt for that one result (same behavior as `readonly`). Compatibility: this adds an occasional prompt in `all` mode; users who rely on fully unattended runs would see the pause on outputs that match the patterns (for example `token = ...` strings in config files). An opt-out env var could keep current behavior.

## Audit log (D) and rollback
- OBSERVED: existing tests for tamper, truncation, rotation crash injection, concurrent processes, lock contention and archive collisions pass on Windows and Linux. State is written by temp file, fsync, rename, directory sync (code read).
- Not tested by me: new crash points, ENOSPC, power loss. UNKNOWN beyond the existing tests.
- Rollback of the whole `.nabd/` directory remains a documented DESIGN LIMITATION, not a new finding.
- Checkpoint recommendation (not implemented): store `{seq, hash, time}` after each rotation and at clean exit in a file outside the workspace (for example under the user's config directory), HMAC it with the anchor key when set, and refuse `Open` when `.nabd` is behind the checkpoint. Trade-offs: protects against deletion/restore of `.nabd/` by workspace-level attackers only if the checkpoint directory is not writable by them; a user who legitimately moves a workspace or reinstalls loses the checkpoint and must acknowledge a reset; shared checkpoint files need locking; it does not help when the attacker owns the user account. A remote or append-only service would add stronger guarantees but needs infrastructure and an approved design.

## Shadow (E)
- DESIGN LIMITATION D-03: in-process mutex only; `orphanGrace` protects a second process's in-flight backup; the quota check can be overshot by concurrent processes. No data-loss path was demonstrated. TEST GAP: no two-process test.

## Open items from the first pass
- D-01 audit rollback: DESIGN LIMITATION, unchanged.
- D-04 Windows directory swap window between verifying a parent directory and opening the child: DESIGN LIMITATION (no `openat(dirfd)` in Win32). The private-file check itself is done on the opened handle.
- Android seccomp (UNKNOWN, needs a device): Android applies a per-API-level seccomp policy to app processes; a blocked syscall kills the process with SIGSYS and cannot be handled in process. Nabd uses `renameat2(RENAME_NOREPLACE)` in the audit package and `flock`, directory `fsync` and (on Linux builds, which include `GOOS=android`) other Linux-only calls. The fallback for ENOSYS/EINVAL does not help against SIGSYS. `scripts/termux-probe` checks this per syscall in a child process.
- Clipboard test failure on WSL2: `TestClipboardDefaultCmdRunnerHangAndForkCleanup` failed 6 of 6 runs on Ubuntu 24.04/WSL2 (ErrWaitDelay expected; got `no available clipboard tool found` or a timeout). Root cause not established. UNKNOWN whether it fails on a standard Ubuntu CI runner. It is a clipboard process-cleanup test, not a security control.
