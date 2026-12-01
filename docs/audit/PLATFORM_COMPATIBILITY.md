# PLATFORM_COMPATIBILITY

Legend: **RUN** executed natively in this audit (environment in parentheses, see TEST_RESULTS.md: W = Windows 11 amd64 standard user, L = Ubuntu 24.04 on WSL2 amd64). **BUILD** compiled or vetted only. **CI** configured in `ci.yml` but not executed by me. **N/A** unsupported by design. **NOT VERIFIED** nothing was executed.

| Capability | Linux amd64 | Linux arm64 | Windows amd64 | Android arm64 | Termux / PRoot |
|---|---|---|---|---|---|
| Build | RUN (L), CI | BUILD (vet), CI native runner | RUN (W) | BUILD (vet; probe binary builds, 3.1 MB) | NOT VERIFIED |
| Unit and integration tests | RUN (L): 1291 pass, 1 fail (clipboard), 3 skip | NOT VERIFIED (CI only) | RUN (W): 1251 pass, 0 fail, 11 skip | NOT VERIFIED | NOT VERIFIED |
| Race detector | RUN (L): no race; same single failure | NOT VERIFIED | NOT RUN (no cgo) | NOT VERIFIED | NOT VERIFIED |
| File safety (no-follow, hard links, FIFOs) | RUN (L) | CI | RUN (W), including new ACL, owner SDDL, junction and symlink tests | NOT VERIFIED | NOT VERIFIED |
| Private key and config file policy | RUN (L, mode bits and owner) | CI | RUN (W); elevated token **NOT EXECUTED** | NOT VERIFIED (mode bits depend on the filesystem) | NOT VERIFIED |
| Audit log | RUN (L) | CI | RUN (W) | NOT VERIFIED (`renameat2` SIGSYS risk, see below) | NOT VERIFIED |
| Shadow | RUN (L) | CI | RUN (W); no directory fsync, reported by `/status` | NOT VERIFIED | NOT VERIFIED |
| Memory store | RUN (L) | CI | RUN (W) | NOT VERIFIED | NOT VERIFIED |
| Browser | unit tests RUN (L, W); Chrome path NOT EXECUTED | NOT VERIFIED | unit tests RUN (W) | NOT VERIFIED | NOT VERIFIED; dev bypass exists for PRoot |
| Sandbox (bubblewrap) | **RUN (L)**: go_verify production profile proven, see SECURITY_AUDIT F-03 | NOT VERIFIED | N/A (fails closed) | N/A (fails closed) | N/A (fails closed) |
| MCP (sandbox + guard + seccomp) | RUN (L): `TestF24*`, `TestSandboxMCP*` pass | NOT VERIFIED | N/A | N/A | N/A |
| Streaming | N/A: the clients read whole responses; no SSE parser exists | | | | |
| Web fetch and HTML extraction | RUN (L, W) | CI | RUN (W) | NOT VERIFIED (DNS and TLS roots) | NOT VERIFIED |

## Why Android/Termux stays NOT VERIFIED

- Android builds use the `linux` files (`GOOS=android` implies the `linux` tag), so Linux-only calls reach Android: `renameat2` in `internal/audit/rename_linux.go`, `flock`, directory `fsync`, `O_NOFOLLOW` opens. The audit code falls back on ENOSYS/EINVAL, but an Android app seccomp policy kills a process with SIGSYS for a blocked syscall, and that cannot be recovered in process. Whether the policy of the target Android version allows these syscalls is **UNKNOWN** until `scripts/termux-probe` runs on the device.
- The sandbox, `nabd-limit`, `nabd-sandbox-probe` and `mcp-guard` are excluded on Android by build tags (checked in source), so `go_verify` and `mcp_call` are expected to be absent there. The expectation was never observed on a device.
- PRoot rewrites paths and uses ptrace; `O_NOFOLLOW`, hard-link counts, file locks and rename semantics must be measured inside PRoot, not assumed. The probe reports each, and the TracerPid line identifies PRoot.
- Filesystems matter: on this audit's own `/mnt/d` (9p) the probe's mode check failed (files appear as 0777), which shows the strict 0600 policy would refuse key files on shared-storage-like mounts. Nabd fails closed there.
- Not exercised anywhere: SGR mouse input, Arabic shaping on a real terminal, `termux-clipboard-set`, TLS root store, DNS.

## How to verify on a device

`bash scripts/termux-validate.sh` from the repository root on Termux (and again inside PRoot). It records the environment (SDK level, TracerPid), runs vet, build, probe (per syscall, child process, SIGSYS-aware), the full test suite in JSON with pass/fail/skip counts, and prints a manual checklist (Arabic rendering, mouse, `/auto` confirmation, 0644 key refusal, TLS/DNS, kill-and-restart recovery). Until its output exists, Termux is not verified.
