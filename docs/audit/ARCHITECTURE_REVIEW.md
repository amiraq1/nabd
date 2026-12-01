# ARCHITECTURE_REVIEW

Scope: what was traced in code. Items marked "not traced" were not followed end to end.

## Modules

```
cmd/agent (TUI, approval UI, LLM loop)
  ├─ internal/llm        OpenAI-compatible + Gemini clients (non-streaming, 4 MiB cap)
  ├─ internal/tools      Registry: tool specs, approval tokens, file tools, web, MCP, go_verify, memory tools
  │    ├─ internal/safefs     no-follow opens, private-file policy
  │    ├─ internal/audit      hash-chained log (.nabd/audit.log), optional HMAC via NABD_AUDIT_ANCHOR
  │    ├─ internal/shadow     pre-edit backups (.nabd/shadow)
  │    ├─ internal/sandbox    bubblewrap profile + Prove (Linux only)
  │    ├─ internal/memory     workspace memory store
  │    └─ internal/browser    host manager around github.com/amiraq1/nabd-browse
  ├─ cmd/mcp-guard       seccomp filter wrapping MCP servers (Linux)
  ├─ cmd/nabd-limit      memory/process limiter run inside the sandbox
  └─ cmd/nabd-sandbox-probe  isolation probe used by sandbox.Prove
cmd/mcp-server           NabdCoder's own MCP server (not traced)
```

## Approval and authorization (traced)

1. The model returns tool calls. `parseResponse` rejects non-object arguments, duplicate IDs, more than 64 calls.
2. `advance()` (`cmd/agent/main.go:~900`) queues one call. `RequiresApproval` is true for any non-read-only, non-host-gated tool.
3. Manual path: UI shows `prepareApprovalPreview`; on accept `Registry.Approve*` writes `requested` and `approved` audit events, then issues a 128-bit single-use token bound to tool, argument SHA-256, optional identity (MCP server digest, canonical web URL/query, memory_save canonical form) and, for edit/create, the file state hash the user saw.
4. Auto path (`/auto all`): same `Approve*Auto`, which refuses when `RequiresManualApproval(name)` and only applies to calls queued while the mode was active (`toolQueueMode`).
5. `RunApproved` recomputes the argument hash and identity, consumes the token, re-verifies file state (`verifyEditState` / `verifyCreateState`), then executes.
6. `Run` (no token) refuses `mcp_call` and host-gated tools. `RunHostGated` exists for browser tools whose human gate sits inside `internal/browser`.
7. Output disclosure: tool output is held until the user reviews it, except `/auto all` (always auto) and `/auto readonly` (read-only tools without secret warnings).

## Trust boundaries

| Boundary | Enforcement |
|---|---|
| Model output → host | Approval tokens, argument hash binding, manual-only tools |
| Workspace → host files | `os.Root` confinement, safefs no-follow opens, hard-link check, sensitive-file filtering |
| Host → secrets | Key files via safefs private policy (Windows ACL check added by this audit), env vars, `llm.Secret` redaction |
| Host → network | Web tools dial through `safeDialContext` (validated public IPs, no proxy); external MCP and go_verify run with `--unshare-net` |
| Host → child processes | bubblewrap (user/pid/net/ipc/uts namespaces, cleared env, masked secrets), limiter, seccomp guard for MCP. Linux only; fails closed elsewhere |
| Browser | Separate module `nabd-browse`; host keeps `HumanControl` private; dev bypass only with build tag |

## Audit and Shadow lifecycle

- Audit: every request/approval/denial/result is appended under `.nabd/audit.lock`; rotation and prune state in `audit.state.json`. A write failure aborts approval (fail closed).
- Shadow: `Backup` writes the original bytes, fsyncs the store directory, writes metadata, then sweeps. Store mutex is per process; cross-process safety depends on `orphanGrace`.

## Platform-specific code

`*_windows.go`, `*_unix.go`, `*_linux.go`, `*_other.go` pairs exist in safefs, audit, tools, memory, shadow, sandbox. Windows lacks `openat(dirfd)` (documented race window) and sandbox/go_verify/mcp_call.

## Not traced

LLM request building and history compaction, Arabic rendering, memory ranking, project rules and skills trust labeling, `cmd/mcp-server` policy, `nabd-browse` internals.


## Addendum (second pass)

- Windows key and config files are validated on the opened handle with an allowlist ACL policy (F-01). `HardenPrivateFile` and `HardenPrivateDir` live in `internal/safefs/private_windows.go`.
- The production go_verify profile (writable workspace, 64 processes, 2 GiB address space) is exercised on Linux by `internal/tools/go_verify_sandbox_limits_linux_test.go` (F-03). The in-sandbox status shows `NoNewPrivs: 1`, `Seccomp: 0`.
- `nabd-browse` is pinned to v0.2.0-alpha, revision `c8ae87796abdb2906a7d9ee3f10bb9220b450dd8`. Its development egress bypass exists only behind `nbrowse_dev_bypass`, in the library and in Nabd. CI verifies the recorded build tags of release binaries.
- HTML extraction has a work budget (F-04).
- Termux validation: `scripts/termux-validate.sh`. No result exists yet.