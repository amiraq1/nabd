# SECURITY_AUDIT

Base: `main` @ `bad09fe1f1a513be29afbf582462798beaf3a9a7`. Branch: `audit/deep-review-2026` (worktree `D:\nabd-audit`).
Auditor environment: Windows amd64, Go 1.27.3. Only code paths named below were read end to end; areas not listed in "Coverage" were not audited.

## Coverage

| Area | Depth |
|---|---|
| A. Approval system | Read `internal/tools/approval.go`, `registry.go` 940-1280, `cmd/agent/main.go` 795-1010 |
| B. Filesystem | Read `internal/safefs` (all platforms' entry points) and `approval.go` state binding. Linux `open_file_linux.go`, `file_safety_*` not re-read |
| C. API keys | Read `safefs_windows.go`, `web_keyfile_windows.go`, `setup.go`, `llm.go` key-file path. Tests run natively on Windows |
| D. Audit log | Read package header and anchor logic only. Not fuzzed, not crash-tested |
| E. Shadow | Read `Backup`, orphan sweep, locking structure |
| F. Sandbox/MCP | Read `bwrap_args.go`, `sandbox_linux.go` Prove, test inventory. **Nothing was executed**: no bubblewrap on this host |
| G. Browser | Read `internal/browser/dev_bypass_*.go` and the `nabd-browse` v0.2.0-alpha module's bypass tests. HumanControl internals not audited |
| H. LLM | Read `parseResponse` (OpenAI), finish-reason handling (Gemini), grep for streaming |
| I. Web | Read `safeDialContext`, transport and redirect setup. HTML extraction not audited |
| J. Memory / skills | Not audited beyond grep. **No findings should be inferred from this** |

## Confirmed findings

### F-01 (High, confirmed vulnerability): Windows private-file checks were not applied to OpenAI/Gemini key files or config.json
- Files: `internal/safefs/safefs_windows.go:152-199` (`OpenFileNoFollow`, before fix), callers `cmd/agent/setup.go:145` (`readSavedKey`), `setup.go:272` (`loadSavedConfig`), `internal/llm/llm.go:363` (`readAPIKeyFile`).
- Root cause: callers pass `RequireOwner` and `StrictPrivateMode`. The Unix implementation enforces them. The Windows implementation ignored both. Only the web-search key path added a separate Windows DACL check (`internal/tools/web_keyfile_windows.go`). Documentation said confidentiality "depends on NTFS ACLs", but nothing verified them for these files.
- Scenario: `NABD_API_KEY_FILE` or a saved `api_key` sits in a directory whose inherited ACL grants Users or Authenticated Users read. On a multi-user machine another local user reads the key, and Nabd accepts the file silently. A hard-linked key file (second name in a readable directory) was also accepted.
- Impact: credential disclosure to local users on shared Windows hosts. Single-user machines with a default profile ACL are not affected.
- Secondary: `writeSecureFile` called `Chmod(0600)`, which is a no-op for ACLs on Windows, so keys saved into a directory with inheritable broad-read ACEs were created world-readable.
- Existing protection: web key files checked Everyone/Users/Anonymous (not Authenticated Users) plus hard links.
- Reproduction: `internal/safefs/private_windows_test.go` and `cmd/agent/setup_windows_test.go`. With the fix disabled these tests fail (verified).
- Fix: see CHANGELOG_SECURITY.md (F-01).
- Confidence: high (code read plus failing tests without the fix).
- Not covered: the owner check cannot be exercised in an unprivileged test, so a foreign-owner file is untested.

### F-02 (Low, missing test coverage): CI never ran the `nbrowse_dev_bypass` tests or checked release binaries for the tag
- File: `.github/workflows/ci.yml`.
- The tag weakens browser egress/sandbox checks. Default builds are a no-op (`dev_bypass_off.go`), and the `nabd-browse` module also refuses `DevBypassEgress` in default builds (its `browse_bypass_off_test.go`). Nothing in CI proved a release artifact lacked the tag.
- Fix: see CHANGELOG_SECURITY.md (F-02). Confidence: high.

### F-03 (Medium, missing test coverage): `sandbox.Prove` covers only the read-only profile; go_verify uses the writable profile
- `internal/sandbox/sandbox_linux.go:171` proves `WritableWorkspace:false`; `internal/tools/registry.go:2051` runs go_verify with `WritableWorkspace:true`.
- The writable profile is exercised by `TestSandboxBoundaries` / `TestGoVerifySandboxHidesWorkspaceSecrets` (secret masking, `/etc` and `/usr` write blocked, network namespace). That test runs in CI, so the property is covered, but only on Linux CI. Process-count and memory limits for the go_verify profile have no integration test found by grep (MCP has `TestF24*`). Cancellation of go_verify children was not located either.
- Status: not remediated; needs Linux with bubblewrap. Confidence: medium (grep-based inventory).

## Design limitations and documented accepted risks (not new findings)

- **D-01 Audit rollback across restarts.** Documented in `internal/audit/audit.go` header: deleting or restoring `.nabd/` is undetectable across runs, and a holder of `NABD_AUDIT_ANCHOR` can recompute tags. An external checkpoint (see REMEDIATION_PLAN) would close it. Not implemented because it needs a product decision on where the checkpoint lives.
- **D-02 `/auto all` auto-discloses tool output.** `cmd/agent/main.go:812` sets `canAutoDisclose = true` for mode `all` even when `advisorySecretWarnings` fires. `readonly` mode does check them. The `/auto all` confirmation text states that output disclosure review is bypassed, so this is documented. A hardening option: require review in `all` mode when secret warnings fire. Left unchanged because it alters a documented, user-confirmed behavior.
- **D-03 Shadow has an in-process mutex only.** Cross-process writes rely on `orphanGrace`. Quota checks can be overshot by concurrent processes. No data-loss path was demonstrated; classified as unverified hypothesis for loss, design limitation for quota.
- **D-04 Windows directory-swap window** between verifying an intermediate directory and opening the child (no `openat(dirfd)`). Documented in README and in the code comment.

## Disproved or not applicable

- `/auto read`: no such mode. Valid values are `off`, `readonly`, `all` (`cmd/agent/auto_approve.go`).
- SSE / streaming: the OpenAI and Gemini clients read whole responses (`io.ReadAll` with a 4 MiB limit). No SSE parser exists, so partial streamed tool calls cannot be accumulated or executed. Tool-call arguments must parse as a JSON object (`openai.go` `parseResponse`).
- Approval bypass by a model-generated call: `Run` refuses `HostGated` tools and `mcp_call`; `approveWithState` refuses any auto tag for tools where `RequiresManualApproval` is true (go_verify, mcp_call, web_search, web_fetch, memory_save, host-gated tools). Tokens are 128-bit random, single-use, expiring, bound to tool, argument hash and identity. Existing tests cover this.
- SSRF/DNS rebinding in web tools: resolution and IP validation happen inside the dialer, the validated IP is dialed, proxies are disabled, redirects drop `Authorization`/`Cookie`. Not found exploitable.

## Informational

- I-01: the `nabd-browse` v0.2.0-alpha module directory contains no LICENSE file in the Go module cache. Confirm licensing with the author before distribution.
- I-02: OpenAI `finish_reason` is returned but not checked for `length` or `content_filter`. Truncated arguments fail JSON parsing, so no execution risk was found.
