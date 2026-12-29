> **Archived report — historical evidence only.** This document applies only to the commits and branches identified below and does not represent the current state of `main`.

# Nabd — Targeted Security Remediation, Hardening & Verification

Date: 2026-12-24
Platform: Windows (native), `go1.27.5 windows/amd64`
Repository: `amiraq1/nabd`
Local workspace: `D:\nabd`

## A. Executive Summary

### Initial state

- Branch: `main`, tracking `origin/main`, ahead by 1 commit.
- Baseline commit: `c80e2822776ee8ec9570729acd58c28d9a3324b9`
  (`fix(net): reject non-443 ports, gate Content-Type, sanitize provider errors (M-01, M-05, M-08, M-09)`).
- The working tree already contained uncommitted, in-progress remediation edits in all five target
  files, plus new untracked helper and test files. These pre-existing edits were preserved.
- Pre-existing unrelated untracked work (audit notes, a non-module Arabic-named audit directory,
  `bootstrap.js`, `.agents/skills/context7/`, existing binaries) was left untouched.

### Findings and hardening items

1. **AUDIT-001** — audit log final newline integrity.
2. **LLM-001** — total streaming wire-size limit.
3. **CONFIG-001** — temporary API key file cleanup.
4. **STREAM-REGRESSION-001** — prompt completion after the stream end marker.
5. **AUDIT-HARDENING-001** — verify the previous tail before fast append.
6. **CONFIG-HARDENING-001** — validate the config directory before `ResetConfig` deletes.
7. **Report-only items** — temp-file lock release before rename; fail-closed behavior on
   non-Unix, non-Windows platforms (Plan 9). No code change (no defect demonstrated).

### Changes implemented (final behavior)

- AUDIT-001: removed the relaxed `requireFinalNewline` load path; every non-empty audit record must
  end with `\n` in every scan path (Open, Verify, rotation, fast append verification). Unterminated
  or malformed trailing records are rejected fail-closed and never silently accepted or repaired.
- AUDIT-HARDENING-001: `verifyAppendPoint` now checks the previously anchored tail with
  `verifyTailAtOffset` before scanning newly appended bytes in the `size > anchor.offset` fast path.
  A mismatch fails closed. Locking, hash chain, and rotation behavior are unchanged.
- LLM-001: added a total per-response wire-byte budget (`maxStreamWireBytes = 8 MiB`) enforced by
  `wireLimitReader` on the HTTP response body for OpenAI-compatible and Gemini streams, including
  comments, metadata, framing, and delimiters. Overflow is reported as `ErrStreamWireTooLarge`.
- STREAM-REGRESSION-001: OpenAI stops reading at `[DONE]`, returns the completed result at once, and
  closes the response body. Gemini sends no `[DONE]`; it stops at `finishReason` after a fixed grace
  wait (`streamUsageGrace`) for a late usage chunk. Keep-alive comments no longer extend that wait,
  so an open keep-alive connection cannot hold the call to the total deadline. Late usage chunks
  within the grace window are kept. The wire-byte budget covers every byte read before stopping,
  including bytes read during the Gemini grace wait.
- CONFIG-001: `writeSecureFile` holds an exclusive per-file lock while its temp file exists;
  `ResetConfig` calls `cleanupStaleSecureTempFiles`, which removes only exact-convention temp files
  for `config.json`, `api_key`, and `gemini_api_key` that are older than 24 hours, are regular
  non-symlink files, pass private-file checks, and are not locked by an active operation.
- CONFIG-HARDENING-001: `ResetConfig` calls `os.Lstat(configDir)` before removing any file. An
  empty path keeps its error; a nonexistent directory returns `nil` as before; a symlink or
  non-directory returns an error that names the path and says no keys were deleted. Existing
  directory removal, stale-temp cleanup, and error aggregation are preserved.
- Completed integration that was missing from the pre-existing partial edits: `ResetConfig` cleanup
  call and empty-path validation; fixed the Windows temp lock to use the temp file's own handle
  (a second handle blocked writes with a sharing/lock violation); corrected one test's genesis
  hash expectation.

### Final verification verdict

**CONDITIONAL PASS** — all six remediation/hardening items are implemented and their targeted test
suites pass natively on Windows, and Linux-only code passes `GOOS=linux CGO_ENABLED=0 go vet` for
`./cmd/... ./internal/...`. Two pre-existing non-remediation issues remain: `go vet ./...` and
`go test ./...` at the repository root are blocked by a pre-existing untracked directory with an
Arabic package import path, and one pre-existing untracked clipboard test fails because its expected
error text differs from the implementation. The module packages (`./cmd/... ./internal/...`) pass
except that one clipboard test. Nothing was committed, staged, or pushed. Linux CI is **NOT RUN**
until pushed.

## B. Finding-by-Finding Evidence

### AUDIT-001 — Audit Log Final Newline Integrity

- **Original behavior**: `loadChain` called `verifyDiskLocked(listing, false)`. `scanFrom` treated
  an unterminated final JSON line as acceptable when `requireFinalNewline=false`. On a later
  `Write`, `prepareWriteStateLocked` → `tryFastAppendVerifyLocked` → `verifyAppendPoint` could take
  the fast path (same inode, same size, matching tail bytes) without confirming the previous record
  ended in `\n`, so the next JSON object could be appended directly onto the previous one.
- **Root cause**: the `requireFinalNewline` switch allowed the initial load to accept a record whose
  commit status is ambiguous (missing delimiter), and the fast append path relied on the accepted
  anchor without enforcing the trailing newline.
- **Affected functions**: `loadChain`, `verifyDiskLocked`, `readAndScanLogFile`,
  `readAndScanLogFileWith`, `scanFrom`, `verifyAppendPoint`, `tryFastAppendVerifyLocked`,
  `applySnapshot`, `prepareWriteStateLocked`, `Write`.
- **Source files**: `internal/audit/audit.go`
- **Correction**: `scanFrom` rejects any non-empty trailing data that does not end in `\n`
  (`audit: incomplete trailing record at offset ...`). The `requireFinalNewline` parameter and
  relaxed paths were removed. Every path that reads the active log or an archive (Open, Verify,
  rotation seal, pending-archive check, append verification) uses the same strict scanner. The
  decision was to reject, not auto-repair: modifying the log outside the commit protocol could
  hide tampering or ambiguity; an operator can restore the delimiter deliberately and re-verify.
  Existing valid newline-terminated records and hash-chain semantics are unchanged.
- **Regression tests** (`internal/audit/audit_newline_test.go`):
  - `TestOpenAndVerifyRejectUnterminatedValidFinalRecord`
  - `TestAppendAfterRestoringAuditDelimiterPreservesChain`
  - `TestOpenRejectsMalformedOrTruncatedAuditTail`

### AUDIT-HARDENING-001 — Verify the Previous Tail Before Fast Append

- **Root cause**: in `verifyAppendPoint`, case `size > anchor.offset` scanned only the new bytes
  from `anchor.offset`. It did not check the previously anchored tail. A same-length rewrite of the
  last newline, followed by a chain-valid record at `anchor.offset`, was accepted.
- **Source file**: `internal/audit/audit.go`
- **Correction**: the `size > anchor.offset` branch calls
  `verifyTailAtOffset(f, l.anchor.offset, l.anchor.tail)` before `scanFrom`. Any mismatch returns
  the error and fails closed. The fast path stays enabled, and locking, hash-chain, and rotation
  behavior are preserved.
- **Regression tests** (`internal/audit/append_tail_hardening_test.go`):
  - `TestAppendRejectsRewrittenAnchorTail` (subtests `unanchored`, `authenticated`) — before the
    fix both failed with `fast append accepted a rewritten anchor tail`; after the fix both pass
    and the rejected write does not change the log size.
  - `TestAppendSucceedsWithUntouchedTail` (subtests `unanchored`, `authenticated`) — passed before
    and after the fix.
- **Test evidence**: `go test ./internal/audit -count=1` → `ok ... 9.710s` (exit 0).

### LLM-001 — Total Streaming Wire-Size Limit

- **Original behavior**: streaming had per-line, per-event, accumulated-content, event-count, idle,
  and total-duration limits, but no total limit on raw bytes read from the HTTP response body.
  Comments, metadata, usage, and SSE framing could consume unbounded bandwidth.
- **Root cause**: the body reader was wrapped only with `touchReader`; no aggregate byte budget
  existed at the transport-read layer.
- **Affected functions**: `runStream`, new `wireLimitReader`, `readEvents`, `streamSpec`.
- **Source files**: `internal/llm/stream.go`, `internal/llm/openai_stream.go`,
  `internal/llm/gemini_stream.go`
- **Correction**:
  - `maxStreamWireBytes = 8 << 20` (8 MiB) per streaming HTTP response. Rationale: it is 2× the
    existing 4 MiB accumulated-content limit, which covers JSON string escaping (up to ~2× for
    control characters), SSE `data:`/field framing, comments, usage metadata, and event separators,
    while bounding worst-case memory/bandwidth. Both OpenAI-compatible and Gemini stream specs set
    `wireLimit: maxStreamWireBytes`; the driver clamps invalid/oversized values to the cap.
  - `wireLimitReader` counts all bytes returned by the response body, applies the limit across the
    whole response, enforces it during reads before unbounded accumulation, handles arbitrary read
    split boundaries, and probes at most one extra byte beyond the budget to distinguish exact EOF
    from overflow. Overflow returns `ErrStreamWireTooLarge` and is sticky.
  - `result()` is only called on success, so no partial tool invocation is returned or executed
    after overflow.
  - The content-size limit (`maxStreamContent`), line/event limits, `maxStreamEvents`, idle timeout,
    maximum duration, and cancellation behavior remain as separate defenses.

### STREAM-REGRESSION-001 — Completion After the Stream End Marker

- **Root cause**: `readEvents` continued reading after OpenAI `[DONE]` (`doneSeen` + `continue`).
  A silent server waited for the grace timer; keep-alive comments reset the idle timer until the
  total deadline, so the call failed even though the provider had completed. Gemini sends no
  `[DONE]`; the first part of this round wrongly assumed a `[DONE]` sentinel and stopped Gemini at
  `finishReason`. That lost late usage chunks and skipped wire-limit bytes read after `finishReason`.
- **Behavior checks with no `[DONE]` on Gemini**:
  - Old behavior (stop only on clean close or idle grace; idle timer reset by every read):
    silent open connection after `finishReason` → **PASS** after grace (0.13 s with a 120 ms test
    grace); keep-alive comments after `finishReason` → **FAIL** with `stream exceeded the maximum
    duration` (2.00 s test cap); late usage chunk → **PASS**; wire overflow after finish → **PASS**
    (rejected). The old code did not succeed in both parts of (a), so a full revert was not right.
  - Stop-at-finish behavior: (a) silent and keep-alive both returned immediately; (b) late usage
    chunk was **LOST** (`Reported:false`); wire overflow after finish was not read. This failed the
    late-usage and post-finish wire tests.
- **Final correction** (`internal/llm/stream.go`, `internal/llm/gemini_stream.go`):
  - `readEvents` returns at once when `event()` reports `done`. OpenAI reports `done` at `[DONE]`;
    its deferred `resp.Body.Close()` closes the body.
  - Gemini keeps returning `done=false` at `finishReason`; after the finish signal, `streamWatch`
    starts a fixed grace timer (`freezeGrace`). Later reads, including keep-alive comments, do not
    reset that timer. If a late usage chunk arrives within the grace window it is processed; when
    the grace timer fires, `ErrStreamIdle` with `finished()` is treated as success and the body
    closes. Keep-alives no longer extend the wait to the total deadline.
  - The 8 MiB wire limit covers every byte read before stopping, including bytes read during the
    Gemini grace wait. OpenAI stops before reading any byte after `[DONE]`.
  - Stale comments in `stream.go` and `gemini_stream.go` were updated to match this verified
    behavior.
- **Regression tests**:
  - `internal/llm/stream_completion_regression_test.go`:
    - `TestOpenAIStreamReturnsPromptlyAfterDone` (subtests `silent`, `keepalive`) — before the fix
      failed with `stream exceeded the maximum duration`; now passes in about 0.1 s and checks that
      usage before `[DONE]` is kept and the body closes.
    - `TestGeminiStreamReturnsAfterFinishWithoutDone` (subtests `silent`, `keepalive`, no `[DONE]`)
      — old code passed silent (0.13 s) and failed keepalive (2.00 s deadline); final code passes
      both in about 0.12–0.13 s with a 120 ms grace.
    - `TestGeminiStreamKeepsLateUsageAfterFinish` — failed (`late usage after finish was lost`)
      with stop-at-finish; passes with the fixed grace timer and reports the late usage.
  - `internal/llm/stream_wire_limit_test.go`:
    - `TestWireLimitReaderExactLimitAndArbitrarySplits`
    - `TestWireLimitReaderProbesOnlyOneOverflowByte`
    - `TestSSEWireLimitCountsCommentsMetadataAndEvents`
    - `TestSSEWireLimitPreservesLFAndCRLFParsing`
    - `TestWireLimitReaderReturnsInterruptedReadError`
    - `TestOpenAIStreamStopsAtDoneWithinWireLimit` — update of the old test that expected overflow
      from bytes after `[DONE]`; now expects success and the full tool call from the bytes read up
      to `[DONE]`.
    - `TestOpenAIStreamRejectsWireOverflowBeforeDone`
    - `TestGeminiStreamRejectsWireOverflowAfterFinishWithoutReturningPartialTool` — proves overflow
      during the Gemini grace wait is rejected and no partial result is returned.
    - `TestGeminiStreamRejectsWireOverflowBeforeFinish`
    - `TestStreamCancellationAtWireLimit`
- **Test evidence**: `go test ./internal/llm -count=1` → `ok ... 5.678s` (exit 0).
- **Remaining limitations**: after finish without an end marker, completion is delayed by up to
  `streamUsageGrace` (default 3 s) in the worst case; it is not extended by keep-alive comments.
  Bytes that arrive during the Gemini grace wait count toward the 8 MiB wire budget. An 8 MiB wire
  cap can reject a legitimate response whose raw SSE size exceeds 8 MiB even if decoded content is
  under 4 MiB (intentional tradeoff). HTTP headers are bounded by `net/http` limits.

### CONFIG-001 — Temporary API Key File Cleanup

- **Original behavior**: `writeSecureFile` used `os.CreateTemp(dir, filename+".tmp-*")` and cleaned
  up only on ordinary error paths via `defer`. Abrupt termination could leave temp files containing
  API key material. `ResetConfig` removed only `config.json`, `api_key`, and `gemini_api_key`.
- **Root cause**: no lifecycle cleanup for stale temp files and no way to distinguish active temp
  files from abandoned ones.
- **Affected functions**: `writeSecureFile`, `SaveConfigAndKey`, `ResetConfig`; new
  `cleanupStaleSecureTempFiles`, `isSecureTempName`, `tryLockSecureTempFile`.
- **Source files**: `cmd/agent/setup.go`, `cmd/agent/setup_temp_cleanup.go`,
  `cmd/agent/setup_temp_lock_unix.go`, `cmd/agent/setup_temp_lock_windows.go`,
  `cmd/agent/setup_temp_lock_other.go`
- **Correction**:
  - Exact-name matching only: `<base>.tmp-<canonical decimal digits>` where `<base>` is one of
    `config.json`, `api_key`, `gemini_api_key` (the bases passed to `writeSecureFile`), matching
    `os.CreateTemp`'s numeric random suffix. No recursive scan; only the configuration directory.
  - Cleanup requires the directory itself to be a real, non-symlink directory; each candidate is
    checked with `Lstat` (rejecting symlinks and non-regular files, including directories), must be
    older than `staleSecureTempAge = 24h`, is opened with `safefs.OpenFileNoFollow` +
    `StrictPrivateMode`, revalidated with `os.SameFile` before removal, and is locked non-blocking
    (`flock` on Unix, `LockFileEx` with fail-immediately on Windows) before deletion.
  - `writeSecureFile` locks its own temp-file handle while the temp file exists, so a concurrent
    cleanup skips active operations. Closing/renaming releases the lock.
  - `ResetConfig` rejects an empty config directory, validates the directory as a real non-symlink
    directory, removes the three primary files, and runs the stale-temp cleanup. Errors are joined;
    messages report the file name only and never read or include file contents. Restrictive
    ACL/permission handling from `writeSecureFile` and `safefs` is unchanged.
  - Documented policy: cleanup runs at `ResetConfig`, retention threshold 24 hours, active locked
    files and recent files are preserved. Deletion is ordinary file deletion; it does **not**
    guarantee physical secure erasure on NTFS (or on SSD/CoW storage).
- **Regression tests** (`cmd/agent/setup_temp_cleanup_test.go`):
  - `TestResetConfigRemovesStaleSecureTemps`
  - `TestCleanupSkipsSymlinkAndDirectoryTemps`
  - `TestCleanupPreservesRecentAndActiveSecureTemps`
  - `TestCleanupReportsPermissionDeniedWithoutReadingSecret`
  - `TestResetConfigWithNoTemporaryFiles`

### CONFIG-HARDENING-001 — Validate the Directory Before `ResetConfig` Deletes

- **Root cause**: `ResetConfig` removed `config.json`, `api_key`, and `gemini_api_key` before any
  directory check. A symlinked config path followed the link to its target and deleted the
  target's key files. The directory check in cleanup ran too late.
- **Source file**: `cmd/agent/setup.go`
- **Correction**: `ResetConfig` calls `os.Lstat(configDir)` before removing any file.
  - Empty path keeps the current error.
  - Nonexistent directory keeps the current `nil` result.
  - Symlink or non-directory returns
    `refusing to reset configuration in <path>: not a real directory; no keys were deleted`.
  - Existing directory keeps primary removal, stale-temp cleanup, and `errors.Join` aggregation.
- **Regression tests** (`cmd/agent/setup_reset_validation_test.go`,
  `cmd/agent/setup_reset_validation_windows_test.go`,
  `cmd/agent/setup_reset_validation_unix_test.go`):
  - `TestResetConfigValidatesDirectoryBeforeRemoving`:
    - `normal` — primary files removed.
    - `nonexistent` — returns `nil`, directory stays missing.
    - `empty` — returns an error.
    - `symlinked` — before the fix failed with `error must say no keys were deleted: refusing to
      scan...`; sentinel `config.json`, `api_key`, and `gemini_api_key` in the target were deleted.
      After the fix, the error names the link path and says no keys were deleted, and all sentinel
      files stay unchanged. **This symlink subtest ran on Windows; it was not skipped.**
    - `permission` — injects a real permission error (Windows: ACL deny of `DELETE` on the file and
      `FILE_DELETE_CHILD` on the directory; Unix: directory mode `0500`, skipped for root). Asserts
      the error is reported via `errors.Is(err, os.ErrPermission)` and the file remains. The first
      test version used a read-only file; Windows still allowed deletion, so the test setup was
      corrected. This subtest verifies preserved error reporting; it did not demonstrate a pre-fix
      application defect.
- **Test evidence**:
  `go test ./cmd/agent -count=1 -run 'TestResetConfig|TestCleanup|TestSetup|TestWriteSecureFile|TestSavedKey|TestAuditFixes' -v`
  → `ok ... 0.751s` (exit 0). New test in this run:
  `TestResetConfigValidatesDirectoryBeforeRemoving` with subtests `normal`, `nonexistent`, `empty`,
  `symlinked`, `permission`. Symlink subtest status: PASS (ran, not skipped).

### Report-Only Items (no change)

- **Temp-file lock release just before rename**: `writeSecureFile` closes the temp handle
  (releasing the lock) before `os.Rename`. No defect was demonstrated. Cleanup only removes
  exact-name temp files older than 24 h, and the temp file was just written. Residual risk: a very
  long pause or clock change beyond 24 h between close and rename could let cleanup remove the temp
  file; the rename would then fail and no key would be exposed. No change made.
- **Non-Unix, non-Windows (Plan 9)**: `setup_temp_lock_other.go` returns an error.
  `writeSecureFile` and stale-temp cleanup fail closed. No defect was demonstrated. Setup and reset
  that need temp locking do not work on Plan 9. No change made.

## C. Verification Matrix

| Check | Command | Status | Evidence |
|---|---|---|---|
| Formatting | `gofmt -l .` | PASS | No files listed, exit 0 |
| Vet (Windows, module packages) | `go vet ./cmd/... ./internal/...` | PASS | Exit 0 |
| Vet (Linux, Unix-only files) | `GOOS=linux CGO_ENABLED=0 go vet ./cmd/... ./internal/...` | PASS | Exit 0; `go env GOOS CGO_ENABLED` reported `windows` / `0` before and after (inline env only, restored) |
| Vet (whole tree) | `go vet ./...` | BLOCKED | Pre-existing untracked `تدقيق-أمني-NabdCoder-2026-11-28/poc/...` causes `malformed import path ... invalid char 'ت'`; directory preserved |
| Module verify | `go mod verify` | PASS | `all modules verified` |
| Audit tests | `go test ./internal/audit -count=1` | PASS | `ok ... 9.710s` |
| LLM tests | `go test ./internal/llm -count=1` | PASS | `ok ... 5.678s` |
| Agent targeted tests | `go test ./cmd/agent -count=1 -run 'TestResetConfig\|TestCleanup\|TestSetup\|TestWriteSecureFile\|TestSavedKey\|TestAuditFixes'` | PASS | `ok ... 0.751s`; new `TestResetConfigValidatesDirectoryBeforeRemoving` ran including `symlinked` and `permission` |
| Agent full package | `go test ./cmd/agent -count=1` | FAIL (pre-existing, out of scope) | Only `TestClipboardNoToolErrorWithoutTTY` in untracked `clipboard_waitdelay_test.go` expects `"no available clipboard tool succeeded"`; implementation returns `"no available clipboard tool found on this system"` |
| Full module suite | `go test ./cmd/... ./internal/... -count=1` | FAIL (same pre-existing test) | Exit 1; all other packages `ok`; `cmd/agent` fails only the clipboard test above |
| Full root suite | `go test ./... -count=1` | FAIL (known pre-existing causes) | Exit 1; same clipboard failure plus `malformed import path ... invalid char 'ت'` from the untracked Arabic directory; all other packages `ok` |
| Build agent | `CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o nabdcoder.exe ./cmd/agent` | PASS | Exit 0 |
| Build MCP server | `CGO_ENABLED=0 go build ... -o nabd-mcp.exe ./cmd/mcp-server` | PASS | Exit 0 |
| Build MCP guard | `CGO_ENABLED=0 go build ... -o nabd-mcp-guard.exe ./cmd/mcp-guard` | PASS | Exit 0 |
| Build limit | `CGO_ENABLED=0 go build ... -o nabd-limit.exe ./cmd/nabd-limit` | PASS | Exit 0 |
| Build sandbox probe | `CGO_ENABLED=0 go build ... -o nabd-sandbox-probe.exe ./cmd/nabd-sandbox-probe` | PASS | Exit 0 |
| Linux CI | GitHub Actions | NOT RUN | Not pushed; no results fetched |

Environment note: the earlier reported Windows `renameat: The handle is invalid` / `Access is
denied` restrictions did not recur in this native run. GitHub Actions `ci.yml` has a
`test-windows` job (`windows-latest`) and a Linux job (`ubuntu-26.04`); their run results were not
fetched or verified in this session. Windows native results and Linux CI results remain separate
evidence categories.

## D. Security Impact

- **Audit chain integrity**: Improved. Every committed record must end with a newline across load,
  verify, rotate, and append paths. The fast append path now also re-checks the previously anchored
  tail before scanning new bytes, so a same-length tail rewrite plus a chain-valid appended record
  is rejected fail-closed. Existing valid chains keep their hashes and sequences.
- **JSONL recoverability**: Fail-closed rejection makes an ambiguous tail visible as an error rather
  than allowing later appends to merge records. Recovery is an explicit operator action (restore the
  delimiter or archive the incomplete tail), after which full verification succeeds.
- **Memory/resource exhaustion resistance**: Improved. Streaming response bodies are bounded to
  8 MiB total regardless of event count, comments, metadata, or delimiter style, with a one-byte
  probe and no unbounded buffering above the existing line/event/content caps. OpenAI consumes no
  bytes after `[DONE]`; Gemini keeps the cap during its grace wait.
- **Stream completion correctness**: Improved. OpenAI returns at `[DONE]` and closes the body.
  Gemini returns after `finishReason` plus a fixed, non-extendable grace wait; keep-alive comments
  cannot hold a completed call open to the total deadline, while a late usage chunk within the
  grace window is still captured.
- **Secret persistence and exposure**: Improved. Abandoned temp secret files older than 24 hours are
  removed on config reset, with strict name matching, symlink/directory rejection, private-file
  checks, and active-file locking. `ResetConfig` rejects a symlinked or non-directory config path
  before deleting any key file and reports that no keys were deleted. Errors do not reveal file
  contents. Ordinary deletion is not physical secure erasure.
- **Windows platform limitations**: The Windows lock uses `LockFileEx` on the temp file's own handle;
  this works with the same process writes and releases on close. On this host the symlink test ran.
  NTFS free-space remnants and 24-hour retention remain.

## E. Residual Risks

1. **Incomplete tail requires manual action** (Low/Medium) — `Open`/`Verify` fail closed on an
   unterminated record; availability is reduced until an operator restores the newline or archives
   the tail. Evidence: `TestOpenAndVerifyRejectUnterminatedValidFinalRecord`.
2. **Cleanup only on `ResetConfig`** (Low) — stale temp files are not removed on normal startup or
   on every save; they persist until a later reset or manual removal. Retention is 24 hours.
3. **No secure erasure guarantee** (Low/Medium) — deleted temp/key files may remain in NTFS free
   space, journal, backups, or SSD remapped blocks. Evidence: documented OS behavior; no attempt to
   claim physical erasure.
4. **Advisory locking only** (Low) — active-temp detection relies on cooperating Nabd processes
   honoring file locks; another process with sufficient filesystem rights can still delete or read
   files.
5. **Grace delay and grace-window bytes** (Low) — a Gemini or OpenAI stream that sends a finish
   signal without an end marker can take up to `streamUsageGrace` (default 3 s) to return; keep-alive
   comments do not extend it, but bytes received during the Gemini grace wait count toward the
   8 MiB wire budget.
6. **8 MiB wire cap tradeoff** (Low) — legitimate high-escaping SSE responses above 8 MiB are
   rejected with `ErrStreamWireTooLarge`.
7. **Temp lock release before rename** (Low) — a pause or clock change beyond 24 h between close and
   rename could let stale-cleanup remove the temp file; the rename fails without exposing a key.
8. **Plan 9 fail-closed** (Low) — temp-file setup and reset that need locking fail on non-Unix,
   non-Windows platforms instead of running without a lock.
9. **`ResetConfig` final-component check** (Low) — parent symlinks are allowed (needed for temp
   paths); a small race window remains between `Lstat` and primary removal. Stale-temp cleanup
   re-checks the opened directory identity.
10. **Pre-existing repository tree issues** (Low) — the untracked Arabic-named directory breaks
    `go vet ./...` / `go test ./...`; the untracked clipboard test fails on wording. Both predate
    this remediation and were preserved untouched.

## F. Final Git State

- Branch: `main` (tracking `origin/main`, ahead 1)
- Baseline commit: `c80e2822776ee8ec9570729acd58c28d9a3324b9`
- Final commit: none created (no commit authorized)
- Staged changes: none
- Pushed: no
- Modified tracked files:
  - `cmd/agent/setup.go`
  - `internal/audit/audit.go`
  - `internal/llm/gemini_stream.go`
  - `internal/llm/openai_stream.go`
  - `internal/llm/stream.go`
- New files (this remediation and hardening):
  - `cmd/agent/setup_reset_validation_test.go`
  - `cmd/agent/setup_reset_validation_unix_test.go`
  - `cmd/agent/setup_reset_validation_windows_test.go`
  - `cmd/agent/setup_temp_cleanup.go`
  - `cmd/agent/setup_temp_cleanup_test.go`
  - `cmd/agent/setup_temp_lock_other.go`
  - `cmd/agent/setup_temp_lock_unix.go`
  - `cmd/agent/setup_temp_lock_windows.go`
  - `internal/audit/append_tail_hardening_test.go`
  - `internal/audit/audit_newline_test.go`
  - `internal/llm/stream_completion_regression_test.go`
  - `internal/llm/stream_wire_limit_test.go`
  - `docs/audits/2026-12-targeted-security-remediation.md`
- Build outputs created at repo root: `nabdcoder.exe`, `nabd-mcp.exe`, `nabd-mcp-guard.exe`,
  `nabd-limit.exe`, `nabd-sandbox-probe.exe` (untracked; not removed).
- Pre-existing untracked items preserved: `.agents/skills/context7/`, `AUDIT.md`, `bootstrap.js`,
  `cmd/agent/clipboard_waitdelay_test.go`, `docs/audit/CODE_QUALITY_AUDIT.md`, `nabd-agent`,
  `nabd-agent.exe`, `nabd-mcp-guard`, `nabd-mcp-guard-linux-arm64`, the Arabic-named audit directory,
  and any earlier binaries.
- Working tree: uncommitted changes present, no staged changes.
