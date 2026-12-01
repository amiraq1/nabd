# REMEDIATION_PLAN

| ID | Priority | Status | Item | Acceptance criteria |
|---|---|---|---|---|
| F-01 | P1 | Done on branch | Windows private-file validation for OpenAI/Gemini keys and config | New safefs and cmd/agent tests pass, fail without the fix; full Windows suite green |
| F-02 | P3 | Done on branch | CI runs dev-bypass tests and checks release binaries for the tag | Workflow executes on GitHub (not yet run) |
| F-03 | P1 | Open | Integration test for go_verify profile: process limit, memory limit, child cleanup on cancel | Test runs on Linux CI with bwrap and fails when a limit is removed. Needs a Linux host to develop |
| D-01 | P1 | Open, needs decision | External audit checkpoint | Optional `NABD_AUDIT_CHECKPOINT_FILE` (or similar) outside `.nabd/` stores last seq and hash, signed with the anchor. `Open` fails closed if the log is older than the checkpoint. Must not weaken current fail-closed behavior. Rollback test: restore old `.nabd/` and expect refusal |
| D-02 | P2 | Open, needs decision | In `/auto all`, require disclosure review when `advisorySecretWarnings` fires | Test: secret-like tool output pauses for review in `all` mode. Changes documented behavior, so the maintainer must approve |
| D-03 | P2 | Open | Inter-process lock for Shadow store (reuse the audit lock approach) | Two-process test showing quota is not overshot and no live backup is swept |
| CI-1 | P2 | Open | Scheduled active fuzzing (`go test -fuzz`) for the three Fuzz targets | Nightly job with time limit; corpus stored as artifacts |
| CI-2 | P2 | Open | Run `staticcheck` and `govulncheck` on the Windows job; add race run on Windows if cgo is available | Jobs green |
| CI-3 | P2 | Open | Android/Termux runtime job | Needs self-hosted device or emulator runner; until then document as not verified |
| J-1 | P2 | Open | Audit memory store, project rules and skills for trust labeling | Not reviewed in this pass |
| G-1 | P2 | Open | Review `nabd-browse` HumanControl and egress enforcement in its own repo | Not reviewed in this pass |

Branch protection (recommendation only; no GitHub settings were changed): require the `test (amd64)`, `test (arm64)` and `test (windows amd64)` checks, require review before merge to `main`, disallow force pushes.
