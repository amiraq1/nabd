# Phase A audit: Bubblewrap trust hardening

Branch: `security/phase-a-bubblewrap-trust`. Baseline: `94ad7bfed590d953d904addbee821961e9881782` (clean tree, equal to `origin/main` at the start).

## Verdict

**BLOCKED (not PASS).** The implementation is complete and compiles for linux/amd64, linux/arm64, android/arm64 and windows/amd64. All platform-independent tests pass on Windows. The Linux-only tests (trust policy, descriptor-bound execution, fake-bwrap rejection, real Bubblewrap proof) were **not executed** in the authoring environment because WSL is broken there (`ext4.vhdx` missing) and no Docker is installed. They must run green in GitHub CI (amd64 and arm64) before Phase A can be declared PASS. Nothing in this document claims a result that was not observed.

## Findings

| ID | Severity | Location (baseline) | Scenario | Fix |
|---|---|---|---|---|
| A-01 | High | `sandbox_linux.go` `current()` (`exec.LookPath("bwrap")`) | A writable directory early in `PATH` supplies a fake `bwrap`; it becomes the isolation backend and the proof. | PATH is never consulted. Fixed candidates `/usr/bin/bwrap`, `/bin/bwrap`, or `NABD_BWRAP_PATH`, all under one root-owner policy; no fallback after a rejection. |
| A-02 | High | `Wrap`/`Prove` (`exec.CommandContext(b.bwrapPath())`) | Path verified or resolved, then executed by path later (TOCTOU). | Component-wise `openat(O_NOFOLLOW)` + `fstat` on the opened descriptors. The held descriptor is executed via `/proc/self/fd/3`. Pre-run `fstat` and path-identity check. |
| A-03 | High | `Prove` (`strings.Contains(out, "sandbox-proof-ok")`) | A fake backend prints the string; no namespace exists. | Structured, nonce-bound JSON report verified by the host against its own namespace ids, canary, listener, limits (`internal/sandbox/proofproto`). |
| A-04 | Medium | `siblingBinary` | Helper only checked for "regular, executable"; any owner, any permissions, symlinks followed; could sit inside the writable workspace. | Same no-follow policy (owner root or euid, no group/other write, ELF), and rejected when inside a writable workspace. |
| A-05 | Medium | `bwrapHostEnv` | Host `PATH` and `TMPDIR` forwarded to bwrap. | Fixed `PATH=/usr/bin:/bin`; only validated `LANG`, `LC_ALL`, `LC_CTYPE`, `TZ`. |
| A-06 | Low | `nabd-limit` | An inherited descriptor (now the verified bwrap fd) could reach the sandboxed target. | `close_range(3, ~0)` before exec, asserted by the probe (`proc.fds_clean`). |
| A-07 | Low | probe | Probe checked only network ns id, no canary/ns/mask/env checks. | Added the checks listed under "Behavioural proof". |

## Implementation

Added: `internal/sandbox/trust_linux.go`, `internal/sandbox/proofproto/proofproto.go`, `internal/sandbox/trust_linux_test.go`, `internal/sandbox/proof_verify_test.go`, this report.
Modified: `internal/sandbox/sandbox_linux.go`, `bwrap_args.go`, `sandbox.go` (reason + descriptor release), `cmd/nabd-sandbox-probe/main_linux.go`, `cmd/nabd-limit/main_linux.go`, `proof_linux_test.go`, `internal/tools/go_verify_sandbox_limits_linux_test.go`, `.github/workflows/ci.yml`, `docs/THREAT_MODEL.md`, `docs/SECCOMP_ARCH.md`.

Decisions:

- **Execution through `/proc/self/fd/3`, not `execveat`.** `os/exec` offers no `execveat(AT_EMPTY_PATH)`. `ExtraFiles[0]` becomes fd 3 in the child before `execve`, so the path names the verified open file. This keeps the dynamic loader behaviour of a normal ELF (no memfd). The descriptor is owned by the backend (one per backend, shared by all commands, `Close()` releases it), so callers of `Wrap` cannot leak it.
- **Replacement is refused, not tolerated.** If the installed path no longer names the verified inode, `Wrap` fails until the agent restarts and re-proves. A package upgrade during a session therefore disables execution; this was chosen over silently running an unproven file.
- **Policy.** bwrap: owner root. Helpers: owner root or the euid that owns the agent. Directories on the path: trusted owner, no group/other write except sticky. setuid accepted only for root-owned files (distribution packaging); setgid rejected.
- **Test seams.** Policies and candidate paths are injected through the unexported `backendConfig` / `newLinuxBackend`. Production uses `productionConfig()`. `SetHelpersForTesting` (pre-existing, exported) still exists but its paths go through the helper policy.
- **Existing test changed.** `TestGoVerifyFailsClosedWhenBubblewrapDisappears` simulated loss of bwrap by emptying `PATH`; PATH no longer matters, so it now sets `NABD_BWRAP_PATH` to a missing file. The assertions are unchanged.

## Behavioural proof

Two runs (`ro`, `rw` workspace). Required checks: `ns.{net,pid,mnt,user,ipc,uts}`, `net.dial_blocked`, `net.loopback_only`, `fs.etc_hidden`, `fs.sensitive_hidden`, `fs.canary_hidden`, `fs.root_readonly`, `fs.nabd_readonly`, `fs.tmp_writable`, `fs.masked_file_hidden`, `fs.masked_dir_hidden`, `fs.workspace_readonly` (ro) / `fs.workspace_writable` (rw), `rlimit.{as,nproc,core}`, `proc.fds_clean`, `env.exact`. The host rejects missing, duplicate, extra or failed checks, wrong nonce/version/mode, unknown JSON fields, trailing data, and raw observations that contradict its own facts. `RLIMIT_AS` bounds virtual address space, not RSS.

## Test matrix

| Test | Expected | Actual | Result |
|---|---|---|---|
| `TestSandboxProofAcceptsCompleteReport`, `...RejectsHostNamespace`, `...RejectsVisibleHostCanary`, `...RejectsHostNetworkAccess`, `...VerifiesResourceLimits`, `TestSandboxFailsClosedWhenProofIsIncomplete` | pass | passed (windows/amd64, `go test ./internal/sandbox/...`) | PASS (local) |
| `go test ./internal/tools/...` | pass | passed on windows/amd64 | PASS (local) |
| `TestSandboxIgnoresMaliciousPATHBwrap`, `TestSandboxExplicitBwrapPathGetsNoExtraTrust`, `TestSandboxRejectsUntrustedBwrapPermissions`, `TestSandboxRejectsUntrustedBwrapParentDirectory` | pass | not run (Linux only) | BLOCKED |
| `TestSandboxExecUsesVerifiedFileDescriptor`, `TestSandboxRejectsReplacedBwrapPath`, `TestSandboxClosesHandlesOnSuccessFailureAndCancel`, `TestSandboxRunsDynamicELFFromVerifiedFileDescriptor` | pass | not run | BLOCKED |
| `TestSandboxRejectsFakeBwrapProof`, `TestSandboxRejectsUntrustedProbeBinary`, `TestSandboxRejectsUntrustedLimiterBinary`, `TestSandboxHostEnvIsHardened`, `TestSandboxDoesNotLeakHostSecrets`, `TestSandboxUnavailableBackendFailsClosed` | pass | not run | BLOCKED |
| `TestLinuxSandboxProof`, `TestLinuxSandboxDoesNotLeakHostSecrets` (real bwrap) | pass, not skipped | not run | BLOCKED |
| `TestSandboxUnavailableKeepsRestrictedToolsDisabled` (pre-existing, tools) | pass | passed on windows/amd64 | PASS (local) |
| Cross-build / `go vet` linux/amd64, linux/arm64, android/arm64, windows/amd64 | clean | see final command output in the session summary | see below |
| `go test -race`, `govulncheck`, `staticcheck` | pass | not run locally | BLOCKED |

## Residual risks

1. **bwrap reopens bind sources by path.** `--ro-bind limiter /nabd/limiter` and the target are opened by bwrap itself. They are protected by the directory trust policy and a check just before launch, not by descriptors. `--ro-bind-fd` would close this but depends on a newer bubblewrap; not adopted.
2. **The target program** (Go toolchain, MCP server) is outside this phase's trust chain.
3. **Same-user attacker on the host** can alter the agent and its helpers (the helper policy accepts the euid as owner). Phase A defends against the sandboxed child, the workspace and PATH, not against the agent's own user.
4. **Lexical symlinks** in the configured candidate or `NABD_BWRAP_PATH` are resolved once; trust rests on the final canonical path being verified with no-follow, not on the symlink chain.
5. **`/proc` is required** in the host for descriptor execution.
6. **AppArmor** profiles attached to `/usr/bin/bwrap` (Ubuntu 24.04+) should match the real path when executing via `/proc/self/fd/3`; this is unverified until CI runs.
7. **Proof is point-in-time.** It shows behaviour of the proof run, not of later runs with different profiles. It does not prove seccomp.
8. **TOCTOU is not claimed to be eliminated** across the whole chain: execution of bwrap is descriptor-bound (tested by `TestSandboxExecUsesVerifiedFileDescriptor`, pending a Linux run), helper binds are not (item 1).
9. Android/Termux and Windows remain `ErrUnavailable`; no backend was added.
