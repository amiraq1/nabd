# Phase A audit: Bubblewrap trust hardening

Branch `security/phase-a-bubblewrap-trust`, PR #74 (open, not merged).
Baseline `94ad7bfed590d953d904addbee821961e9881782`. Evidence commit `5e45456`.
Go: `go.mod` requires 1.27.5; CI runs 1.27.5; the authoring machine runs 1.27.3 and downloads the 1.27.5 toolchain on demand.

## Verdict: CONDITIONAL PASS

Conditions that remain open are listed under "Residual risks" and "Not verified". `PASS` is withheld because the independent human security review of the security files has not taken place (see A. Review). Three accepted risks remain (Residual risks 1, 2 and 7): a same-UID attacker can replace a user-owned helper install; the bubblewrap < 0.10 path-bind fallback is unit-tested only; and the full `Registry.Close` is not safe during concurrent tool execution.

## Evidence (first green run: CI run 50645673875, commit 5e45456; the current evidence is under A-14)

| Check | Linux AMD64 | Linux ARM64 | Windows AMD64 |
|---|---|---|---|
| gofmt, go vet, go mod verify | VERIFIED | VERIFIED | VERIFIED |
| go test ./... | VERIFIED | VERIFIED | VERIFIED |
| go test -race -short ./... -p 2 | VERIFIED (sandbox, regress, tools ok) | VERIFIED | NOT APPLICABLE |
| Named Phase A gate (33 tests, fails on skip) | VERIFIED | VERIFIED | NOT APPLICABLE |
| Real-bubblewrap isolation proof, go_verify and MCP tests | VERIFIED (no skip) | VERIFIED (no skip) | NOT APPLICABLE |
| Baseline-vs-Phase-A fake-bwrap regression | VERIFIED | VERIFIED | NOT APPLICABLE |
| staticcheck | VERIFIED | VERIFIED | n/a |
| govulncheck (4 targets, with and without dev tag) | VERIFIED | VERIFIED | n/a |
| Cross builds (linux amd64/arm64, android arm64, windows amd64), release-tag check | VERIFIED | VERIFIED | n/a |

Environment (both runners): Ubuntu 26.04.1, kernel 7.0.0 (aws on amd64, azure on aarch64), AppArmor loaded, bubblewrap 0.11.1 at `/usr/bin/bwrap` mode 0755 root:root (not setuid), `bwrap --help` advertises `--ro-bind-fd`. Execution through `/proc/self/fd/3` and `--ro-bind-fd` worked under that AppArmor configuration: the real proof passed on both architectures. No sysctl or AppArmor setting was changed.

Fake-bwrap regression output (same black-box test file, both architectures):

| Version | Fake-bwrap behaviour | Execution gate | Log line |
|---|---|---|---|
| Baseline 94ad7bf | selected, executed, output accepted | Prove returned nil | `BASELINE: VULNERABLE BEHAVIOUR DETECTED` (`available=true prove_err=<nil> fake_executed=true`) |
| Phase A | not selected, not executed | closed by trust policy / genuine bwrap only | `PHASE_A: FAKE BWRAP REJECTED` (`fake_executed=false`) |

On Phase A the run reports `available=true prove_err=<nil>` because the runner has a genuine root-owned bwrap that passes the full proof; the assertion is that the planted fake never ran.

## CI history

Each run below was checked on GitHub (`gh run view`). All three jobs (Linux AMD64, Linux ARM64, Windows AMD64) concluded `success` in every run listed except #189, which is kept as the race evidence.

| Run | ID | Commit | Purpose |
|---|---|---|---|
| #189 | 50644330794 | 0ce37d6 | Failed: `go test -race` reported the A-11 descriptor race on both Linux jobs |
| #192 | 50645673875 | 5e45456 | A-08..A-13 and the interim A-11 fix |
| #195 | 50656227869 | e8d262f | A-14 lifecycle design (code) |
| #196 | 50658098003 | 23b9912 | Documentation only |
| #197 | 50662590743 | 5c54b25 | A14-R1, R2, R3 (code) |
| #198 | 50664264487 | 974ca13 | Documentation only |
| #199 | 50666488993 | 13938ac | A14-R1b, R3b (code); latest code verification |
| #200 | 50668219305 | e1e0d95 | Documentation only: re-ran the full pipeline on unchanged code. It is not a new code test or a new fix. |

Step-level results for #199 (latest code commit), from the job step conclusions:

| Step | Linux AMD64 | Linux ARM64 | Windows AMD64 |
|---|---|---|---|
| go test | success | success | success |
| go race test (short) | success | success | not part of that job |
| go mod verify | success | success | success |
| staticcheck | success | success | not part of that job |
| govulncheck (all targets, text gate + JSON) | success | success | not part of that job |
| prove isolation (fails on skip) | success | success | not applicable |
| prove trusted bwrap chain and behavioural attestation (fails on skip) | success | success | not applicable |
| regression, planted fake bwrap (baseline vulnerable, Phase A secure) | success | success | not applicable |
| prove MCP process lifecycle (fails on skip) | success | success | not applicable |
| security regression tests (fails on skip) | success | success | not applicable |

The #199 Linux logs on both architectures report `--- PASS` for `TestCommandWaitRejectsAfterFailedStart`, `TestCommandWaitIsSingleUse`, `TestBackendCloseDuringProveFailsClosed`, `TestCommandStartSucceedsDespiteReleaseFailure`, `TestCommandKillProcessGroupOnCancelIsAtomic`, `TestRegistryDisableExecutionConcurrentWithGoVerify` and `TestLinuxSandboxProof`. Each log contains `BASELINE: VULNERABLE BEHAVIOUR DETECTED` and `PHASE_A: FAKE BWRAP REJECTED`, with no `WARNING: DATA RACE` and no `--- FAIL`. Run #200 shows the same step conclusions on e1e0d95.

Independent review: none has taken place. The only PR comment is an automated bot reporting that it could not run (out of credits). That is not a review.

## Findings

A-14 (backend shutdown and descriptor lifecycle) has its own section below.

| ID | Severity | Status | Summary |
|---|---|---|---|
| A-01 | High | VERIFIED | `exec.LookPath("bwrap")`: PATH-planted fake becomes the backend. Fixed: fixed candidates, root-owner policy, no fallback. Proven by the baseline/Phase A regression. |
| A-02 | High | VERIFIED | Path verified then executed by path (TOCTOU). Fixed: component-wise `openat(O_NOFOLLOW)` + `fstat`, execution via the held descriptor `/proc/self/fd/3`. `TestSandboxExecUsesVerifiedFileDescriptor` runs the original file after the path was replaced. |
| A-03 | High | VERIFIED | `sandbox-proof-ok` text accepted as proof. Fixed: nonce-bound structured report verified against host facts. |
| A-04 | Medium | VERIFIED | Helpers only checked as "regular, executable". Fixed: same no-follow policy, ELF check, not inside a writable workspace. |
| A-05 | Medium | VERIFIED | Host PATH/TMPDIR forwarded to bwrap. Fixed: fixed PATH, validated locale variables only. |
| A-06 | Low | VERIFIED | Inherited descriptors could reach the target. Fixed: `close_range` in `nabd-limit`; probe check `proc.fds_clean`. |
| A-07 | Low | VERIFIED | Probe covered too little. Fixed: six namespaces, canary, errno-explained dial failure, interfaces, rlimits, masks, env. |
| A-08 | Medium | VERIFIED | The first fd check used `os.ReadDir`, which starts the runtime poller (epoll fd + eventfd) and would have reported its own descriptors as a leak. Replaced by raw `getdents`. |
| A-09 | High | VERIFIED | `--ro-bind` of limiter/target re-resolved by path inside bwrap. Fixed: `--ro-bind-fd` when bwrap supports it (>= 0.10, detected by asking the verified binary). Older bwrap: refuse unless the limiter sits in a fully root-owned install. See TOCTOU assessment. |
| A-10 | Medium | VERIFIED | Missing evidence that the fix targets the real cause. Added the black-box regression run against the baseline commit (worktree, nothing added to its history). |
| A-11 | High | VERIFIED | Per-command descriptor lifecycle race, see below. |
| A-12 | Medium | VERIFIED | Mask check accepted `EACCES` blindly. Now requires an unmasked sibling to be readable with the exact host-written content (positive control) and the masked path to be the `/dev/null` character device 1:3. Unit tests cover missing sibling, wrong sibling, and non-devnull. |
| A-13 | Low | VERIFIED | The govulncheck artifact upload failed with "no files" when an earlier step failed, adding a misleading second error. Now `if-no-files-found: warn`; the scan step still fails on findings. |

Other test and design problems found by CI and fixed: nodev `/dev/null` mount (masked `.env` cannot be opened, reads as EACCES); bwrap exports `PWD` for `--chdir` (environment proof now expects exactly `HOME` + `PWD=/workspace`); the replaced-path check now runs before the in-place-modification check, since renaming over a file also changes the old inode's ctime.

### A-11: per-command descriptor lifecycle race

- Evidence: CI run 50644330794, `go test -race`, both architectures. `(*linuxBackend).wrap.func1` calling `os.(*File).Close` raced with `os.startProcess` -> `os.(*File).Fd` in `Cmd.Start` (`TestGoVerifySandboxCancellationKillsTheWholeTree`).
- Root cause: the per-call target descriptor was closed by `context.AfterFunc(ctx, ...)`. A cancellation during `Cmd.Start` closed the file while `os/exec` was reading its descriptor.
- Before: target descriptor owned by the command, released by an asynchronous callback that nothing ordered against `Start`.
- After (A-11 interim, commit 5e45456): no command owned a descriptor; bwrap, limiter, probe and targets were held by the backend until `Backend.Close`, and replaced targets were retired until `Close`. **Superseded by A-14:** that design let `Backend.Close` invalidate a created command and let retired targets accumulate. The current model is described under A-14: each `Command` owns private duplicates plus its own target descriptor, and targets are not cached.
- Design choice at the time: keep `Backend.Wrap` returning `*exec.Cmd`. **Superseded by A-14**, which changed `Wrap` to return `*sandbox.Command` because a raw `*exec.Cmd` gives the backend no way to know when a command is done with its descriptors.
- Descriptors are now blocking (`O_NONBLOCK` cleared before `os.NewFile`) so `Fd()` does not alter file mode or register with the poller.
- Regression tests: `TestSandboxFDLifecycleChildKeepsInheritedFD` (child reads its inherited fd after the parent copy was released), `...StartFailureLeavesBackendIntact`, `...CancelBeforeStart`, `...CancellationDuringStart` (barrier released, 60 iterations), `...CancellationAfterStart`, `...AbandonedCommandsReleasedByClose` (replaced `...UnstartedCommandsOwnNothing` when ownership moved to the Command), `...CloseIsIdempotent`, `...RepeatedRunsDoNotLeak`, `TestSandboxWrapFDLifecycleRaceFree`, `TestSandboxTargetDescriptorSurvivesCancellation`.
- Kill-tree test `TestGoVerifySandboxCancellationKillsTheWholeTree` is unchanged and passes. The message "gone 0ms after cancellation returned" is its normal success output.
- Limitation: `Backend.Close` must not run while commands are still being started; the registry never closes the backend while in use. A leaked target descriptor stays open until `Close` (one per distinct target path).
- The interim limitation ("`Backend.Close` must not run while commands are being started"; "one leaked target descriptor per path until `Close`") was removed by A-14.
## A-14 — Backend Shutdown and Descriptor Lifecycle

Status: **VERIFIED**. Code evidence: run #195 (A-14 design), #197 (A14-R1..R3) and #199 (A14-R1b/R3b). See "CI history" below for the full run-to-commit mapping. For e8d262f (#195):

### Problems found in the A-11 design (commit 5e45456)

| ID | Severity | Location | Root cause | Remediation | Tests |
|---|---|---|---|---|---|
| A-14a | High | `linuxBackend.Close` / `Wrap` returning `*exec.Cmd` | `Wrap` returned a raw `*exec.Cmd` whose `ExtraFiles` were the backend's own `*os.File`s. A `Close` between `Wrap` and `Start` (or during `Start`) closed descriptors the command was about to read: use-after-close, a data race, and possibly a reused descriptor number pointing at an unrelated file. A raw `*exec.Cmd` gives the backend no hook to know when the command is done with them. | `Wrap` returns `*sandbox.Command`, which owns private `F_DUPFD_CLOEXEC` duplicates of every descriptor its child inherits and hides the `*exec.Cmd`. | `TestBackendCloseDoesNotInvalidateUnstartedCommand`, `...ConcurrentWithStart`, `...ConcurrentWithWrap`, `...WhileCommandRuns` |
| A-14b | Medium | `linuxBackend.targetFile`, `retired` | Every replacement of a target path moved the old descriptor to `retired`, kept until backend `Close`: unbounded growth for a long-lived backend whose targets change (each `go` upgrade, each rebuilt MCP server). | Targets are not cached. Each `Command` opens and owns its target descriptor. `targets` and `retired` were removed. | `TestSandboxTargetReplacementWhileCommandActive` |
| A-14c | Medium | `Registry.Close` | Did not release `r.sandbox`: the verified bwrap and helper descriptors leaked for the life of the process. | `Close` marks the registry closed and releases the backend once. | `TestRegistryCloseReleasesSandboxBackend` |
| A-14d | Medium | `Registry.EnableExecution` | A second call overwrote `r.sandbox` without closing the previous backend. A failed re-proof left the old, previously proven backend enabled (stale proof). | Replacement closes the previous backend; a failed re-proof clears and closes it. | `TestRegistryEnableExecutionDoesNotLeakPreviousBackend` |
| A-14e | Medium | `Registry` field `sandbox` | Read and written by different goroutines without synchronization; `EnableExecution` racing `Close` could install a backend into a closed registry. | `execMu` guards `sandbox` and `execClosed`; the slow proof runs unlocked; a backend produced after `Close` is closed instead of installed. | `TestRegistryEnableExecutionConcurrentWithClose` |

### Review follow-ups A14-R1 to A14-R3 (commit 5c54b25)

These were raised by the reviewer of A-14, not by the author.

| ID | Severity | Location | Problem | Fix | Test | Status |
|---|---|---|---|---|---|---|
| A14-R1 | Medium | `Command.Start` | `errors.Join(startErr, releaseErr)` could return an error after the process had started. A caller such as `startMCPProcessWithCmd` would then skip `Wait` and its watcher, leaving an unreaped, unsupervised child. | Contract: `Start` returns an error if and only if no process started. A release failure after a successful start is kept in `ReleaseErr()` (diagnostic only; on Linux `close(2)` frees the descriptor even when it reports an error). | `TestCommandStartSucceedsDespiteReleaseFailure` (injected close failure: Start returns nil, Wait succeeds, ReleaseErr carries the error; a failed start still joins both errors) | VERIFIED |
| A14-R2 | Low | `KillProcessGroupOnCancel` | Two separate critical sections: a concurrent `Start` could run between them, leaving `Setpgid` applied without the group-kill `Cancel` while the call reported failure. | One critical section checks state, sets `Setpgid` and installs `Cancel`. | `TestCommandKillProcessGroupOnCancelIsAtomic` (200 barrier-released races: an error never leaves a partial configuration) | VERIFIED |
| A14-R3 | Medium | `linuxBackend.Prove` | `Available()` was checked only at the start. The probe's Command keeps its own descriptors, so a `Close` during the proof could still end with `Prove` returning nil for a closed backend. The earlier `TestBackendCloseConcurrentWithProve` used a fake bwrap that always fails, so it could not detect this. | `Prove` succeeds only if the backend is still open after the last probe run; otherwise `ErrUnavailable`. | `TestBackendCloseDuringProveFailsClosed`: real bwrap, with a deterministic hook that closes the backend after the probe succeeded and before the result is accepted. `TestLinuxSandboxProof` is the positive control. | VERIFIED |

The reviewer also noted that `TestRegistryCloseDoesNotBreakInflightSandboxCommand` only covers a command created before `Close`. I added `TestRegistryDisableExecutionConcurrentWithGoVerify`, which runs the real sandboxed `go_verify` concurrently with disabling execution, released by a barrier, under `-race` in CI. Every outcome is either a completed sandboxed run or a closed-gate error. The sandbox part of shutdown is now the separate `closeExecution`. The rest of `Registry.Close` (workspace root, browser sessions) is **not** designed to run concurrently with tool execution. That is a pre-existing limitation outside Phase A: ACCEPTED RISK.

Evidence: CI run 50662590743 on `5c54b25`. Linux AMD64, Linux ARM64 and Windows AMD64 all succeeded. All six new or critical tests report PASS on both Linux architectures, with no `DATA RACE` and no `--- FAIL`.

### Second review follow-ups (A14-R1b, A14-R3b)

| ID | Problem | Fix | Test | Status |
|---|---|---|---|---|
| A14-R1b | `Command.Start` set `started` before knowing the result, so after a failed start `Wait` called `exec.Cmd.Wait` on a command that never ran. `Wait` could also be called twice or concurrently, although `exec.Cmd.Wait` supports one caller. | `attempted` (Start was called; a second Start is refused) is separate from `started` (a process exists). `Wait` returns `ErrNotStarted` unless a process started, and `ErrWaitCalled` on every call after the first. | `TestCommandWaitRejectsAfterFailedStart`, `TestCommandWaitIsSingleUse` (8 concurrent Waits: exactly one reaps the process) | VERIFIED |
| A14-R3b | `TestBackendCloseDuringProveFailsClosed` closed the backend after the first probe, so the second mode failed to start and the test passed even without the final `Available` check. | The hook closes the backend only after the second (last) probe. Both modes complete, and the test requires the specific "closed during the proof" error, which only the final check produces. | `TestBackendCloseDuringProveFailsClosed` | VERIFIED |

Evidence: CI run 50666488993 (#199) on `13938ac`. Linux AMD64, Linux ARM64 and Windows AMD64 all succeeded. Both Linux logs report PASS for `TestCommandWaitRejectsAfterFailedStart`, `TestCommandWaitIsSingleUse`, `TestBackendCloseDuringProveFailsClosed`, `TestCommandStartSucceedsDespiteReleaseFailure`, `TestCommandKillProcessGroupOnCancelIsAtomic`, `TestRegistryDisableExecutionConcurrentWithGoVerify` and `TestLinuxSandboxProof`. Both logs also contain the two regression markers, with no `DATA RACE` and no `--- FAIL`.

### Ownership model

| Descriptor | Owner | Acquired | Released |
|---|---|---|---|
| Verified bwrap | backend | `newLinuxBackend` (`openTrusted`) | `Backend.Close` |
| Limiter, probe | backend (cache per canonical path) | first `helperFile` | `Backend.Close` |
| Duplicate of bwrap / helpers | `Command` | `newBwrapCommandLocked`, under `b.mu` read lock after the closed check | when `Start` returns (success or failure), or `Command.Close` |
| Target | `Command` | `openTarget` per `Wrap` | same as above; closed by `bwrapCommand` itself if building the command fails |

Duplicates share the open file description, so the verified object identity (same inode, same open) is preserved.

### State transitions

- Backend: `open → closed` (one way). `Close` holds `b.mu` exclusively; every read of a backend `*os.File` holds `b.mu` and checks `closed` first. After `Close`, `Wrap` and `Prove` return `ErrUnavailable`.
- Command: `created → started` (owned descriptors released when `Start` returns) or `created → closed` (released by `Close`). A second `Start`, or `Start` after `Close`, is an error. Context cancellation never closes a descriptor.
- Registry: `open → closed`. `sandbox` changes only under `execMu`: `nil → B1 → B2 → nil`, each replaced or dropped backend closed exactly once by whoever removed it.

### Concurrency guarantees

| Pair | Behaviour |
|---|---|
| Wrap vs Close | Either `Wrap` duplicates first and its `Command` runs normally, or `Close` wins and `Wrap` returns `ErrUnavailable`. |
| Start vs Close | The `Command` uses only its own duplicates; backend `Close` cannot affect it. |
| Wait/Run vs Close | The child and its `Wait` are unaffected. |
| Prove vs Close | `Prove` fails (closed backend, or no valid proof); it never succeeds on a closed backend. |
| Close vs Close | Idempotent. |
| EnableExecution vs Close | After `Close`, no backend is installed; one produced concurrently is closed. |
| Repeated EnableExecution | The previous backend is closed when replaced; a failed proof disables execution. |
| `closeExecution` vs in-flight sandbox command | **Supported and tested.** `closeExecution` takes `execMu`, removes the backend from the registry, and closes it after releasing the lock. A call that already holds a `sandbox.Command` keeps running on its private descriptors; a call that has not yet wrapped fails closed. Tested by `TestRegistryDisableExecutionConcurrentWithGoVerify` (real sandboxed `go_verify` racing `closeExecution`, under `-race`) and `TestRegistryCloseDoesNotBreakInflightSandboxCommand` (command created before shutdown). |
| Full `Registry.Close` vs in-flight tool execution | **Not supported (ACCEPTED RISK).** Besides `closeExecution`, `Registry.Close` closes the workspace root and browser sessions and stops shadow retention. Those resources are not synchronized for concurrent shutdown, and Phase A adds no global tool quiescence. Callers must not call `Registry.Close` while a tool call is running. |

Lock order: `Registry.execMu` is never held while calling into the backend except `Close` after release of the field (it is released before `Close` runs). `b.mu` is never held while calling `Command` methods. `Command.mu` is held across `cmd.Start` only.

### API change

`Backend.Wrap` now returns `*sandbox.Command` instead of `*exec.Cmd`, and `Backend` gained `Close() error`. The `*exec.Cmd` is not reachable from outside the package, so lifecycle tracking cannot be bypassed. Callers configure the command through `SetStdin/SetStdout/SetStderr/SetProcessGroup/KillProcessGroupOnCancel` before `Start`, and must `Close` a command they do not start. Updated callers: `Registry.goVerifyCommand` / `runGoVerify` (go_verify), `callExternalMCPServer` → `startMCPProcessWithCmd` (mcp_call; releases the command on every non-start path). Windows and Android keep the unavailable backend, which now also implements `Close`; the process-group methods return `ErrUnavailable` there, where no `Command` is ever created.

### Limitations and assumptions

- A caller that neither starts nor closes a `Command` keeps its descriptors until the garbage collector finalizes them. This is a documented contract, not a correctness mechanism; all production callers close on every path.
- Each running child holds one pidfd in the parent until `Wait`; that belongs to `os/exec`, not to the backend.
- The guarantee that the parent copies can be closed when `Start` returns rests on `os/exec` behaviour (a successful `Start` returns after the child has exec'd). It is exercised by `TestSandboxFDLifecycleChildKeepsInheritedFD` but is an assumption about the Go standard library, documented here.
- The author wrote the tests. This section is not an independent review.

## A. Review

I read the full diff while writing and fixing it, and CI exercised the paths on real hardware. A separate human line-by-line review of `trust_linux.go`, `sandbox_linux.go`, `proofproto.go` and the probe has **not** been done by anyone other than the author. This is the main reason the verdict is not `PASS`.

Test changes versus the baseline: `TestGoVerifyFailsClosedWhenBubblewrapDisappears` used an empty PATH to hide bwrap; PATH is no longer consulted, so it now sets `NABD_BWRAP_PATH` to a missing file (same assertions). It is complemented by `TestGoVerifyFailsClosedForMissingAndUntrustedBwrap` (missing and world-writable candidates; no fallback; project code never runs). No assertion was weakened; the PWD, nodev and ctime adjustments each came with positive controls or unit tests.

## Trust classification

| Install | Class | Notes |
|---|---|---|
| bwrap `/usr/bin/bwrap` root-owned, root-owned parents | TRUSTED_SYSTEM_INSTALL | required for bwrap |
| Helpers root-owned throughout | TRUSTED_SYSTEM_INSTALL | `systemOwned` recorded per file |
| Helpers owned by the agent's own user | ACCEPTED RISK | blocks the sandboxed child, the workspace and PATH; does not block another process running as the same user |
| Helper inside a writable workspace, symlink, non-ELF, group/other-writable | rejected | `ErrUntrusted` |
| Android/Termux, Windows | UNSUPPORTED_CONFIGURATION | `ErrUnavailable` |

## TOCTOU assessment

- bwrap executable: descriptor-bound (A-02), VERIFIED.
- Limiter and target: bound with `--ro-bind-fd` on bubblewrap >= 0.10 (A-09). CI ran with 0.11.1 and the real proof and go_verify/MCP tests passed through descriptor binds. VERIFIED on that version.
- bubblewrap < 0.10 (for example Ubuntu 24.04's 0.9.0): path binds are refused unless the limiter is in a fully root-owned install, where no non-root principal can swap it. This path was exercised only by a unit test (`TestSandboxOldBubblewrapRequiresSystemInstall`), not against a real old bwrap: NOT RUN.
- Target of a path-bind fallback on old bwrap: still bound by path (the Go toolchain or MCP server is outside this phase's trust chain): ACCEPTED RISK.
- A same-user attacker who can write the helpers' directory can replace helpers between sessions; within a session the cached descriptors and the replacement checks refuse a changed file. ACCEPTED RISK.
- TOCTOU is not claimed eliminated for the whole chain, only for the descriptors listed as VERIFIED.

## Behavioural proof and its limits

Two runs (read-only, writable workspace). Required checks: six namespaces, `net.dial_blocked` (errno must be a stated cause, a timeout is rejected), `net.loopback_only`, `fs.etc_hidden`, `fs.sensitive_hidden`, `fs.canary_hidden` (only `ENOENT`), `fs.root_readonly`, `fs.nabd_readonly`, `fs.tmp_writable`, `fs.masked_file_hidden` (with sibling positive control and devnull identity), `fs.masked_dir_hidden`, `fs.workspace_sibling_readable`, `fs.workspace_readonly`/`fs.workspace_writable`, `rlimit.{as,nproc,core}`, `proc.fds_clean`, `env.exact`. The host also verifies host-side effects (canary and masked file unchanged, written file visible only in rw mode). The nonce prevents replay and mix-ups; it does not authenticate the probe binary, which is protected by the trust chain. `RLIMIT_AS` limits address space, not RSS. The proof does not cover seccomp.

## Residual risks

1. Same-user compromise of a user-owned helper install (ACCEPTED RISK).
2. bubblewrap < 0.10 path-bind fallback and its target (ACCEPTED RISK; fallback not run on a real old bwrap).
3. Package upgrade of bwrap or a helper during a session disables execution until restart (by design).
4. `/proc` must be mounted in the host.
5. The proof is point-in-time and does not prove seccomp.
6. No cryptographic signature of the install; trust rests on ownership and permissions.
7. Full `Registry.Close` is not safe to run concurrently with tool execution (workspace root, browser sessions and shadow retention are not synchronized for shutdown). Only its sandbox part, `closeExecution`, is concurrency-safe and tested. Pre-existing; not addressed in Phase A (ACCEPTED RISK).
   - Backend shutdown itself is not a residual risk: after A-14 the backend owns only its verified bwrap and cached helper descriptors, each `sandbox.Command` owns private duplicates and its own (uncached) target descriptor, and `Backend.Close` does not invalidate a command that has already been created.
8. setuid bwrap (some distributions) was not exercised; CI's bwrap is not setuid.

## Not verified

- Local Linux execution (WSL broken on the authoring machine); everything Linux is verified by CI only.
- Local `go test -race` (no C toolchain locally); verified by CI.
- A clean-module-cache `go mod verify` on the authoring machine: the first attempt stalled while downloading the 1.27.5 toolchain into an empty cache and was stopped; a retry with the installed toolchain was started and its result is NOT RUN here. `go mod verify` passed in CI on all three runners. The earlier local failure (`golang.org/x/text@v0.41.0` "dir has been modified") is a property of the author's module cache and was not reproduced in CI.
- Line-by-line independent human review (see A).
