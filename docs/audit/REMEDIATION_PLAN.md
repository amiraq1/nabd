# REMEDIATION_PLAN

Priority: P0 critical, P1 high impact or broken isolation boundary, P2 important, P3 hardening.

| ID | Pri | Status | Item | Acceptance criteria |
|---|---|---|---|---|
| F-01 | P1 | DONE on branch | Windows private-file policy (allowlist, handle-based, hardened writes) | Passed on W; fails when the policy is disabled. Pending: elevated-token run, GitHub Windows runner |
| F-03 | P1 | DONE (test gap closed) | Prove the real go_verify profile on Linux | Passed on L (WSL2). Pending: GitHub ubuntu-26.04 and ubuntu-26.04-arm runs |
| F-04 | P2 | DONE on branch | Linear HTML extraction | Passed; old code fails 8 of 11 shapes |
| F-02 | P3 | DONE on branch, not executed on GitHub | CI tag verification and required-PASS gates | First green GitHub run of `ci.yml` |
| CI-1 | P2 | OPEN, needs approval | Run `actionlint`, `staticcheck`, `govulncheck` (the latter two already run in the Linux job, absent on Windows) | Tools run in CI and locally. I could not run them here |
| CI-2 | P2 | OPEN | Active fuzzing beyond smoke length; `FuzzResolveSafePath` needs a faster setup (baseline gathering took over 29 s) | Nightly job with corpus artifacts |
| A-1 | P2 | OPEN, needs your decision | In `/auto all`, pause for review when `advisorySecretWarnings` fires (see SECURITY_AUDIT). Option: env opt-out | Test where secret-like output in `all` mode produces a review prompt |
| D-01 | P1 | OPEN, needs approved design | External audit checkpoint (see SECURITY_AUDIT for design and trade-offs) | Restoring an older `.nabd/` is refused; legitimate reset requires an explicit acknowledgement |
| D-03 | P2 | OPEN | Inter-process lock for Shadow | Two-process test: no quota overshoot, no live backup swept |
| H-1 | P3 | OPEN | Add a seccomp filter to the go_verify profile (as the MCP path has) | `Seccomp: 2` in the in-sandbox status test; go build and test still pass in the sandbox. Risk: Go toolchain syscall needs differ by version |
| W-1 | P3 | OPEN | Evaluate the parent directory ACL for key files on Windows | Test: a directory that lets another principal delete children is reported |
| AND-1 | P1 for Termux | BLOCKED (needs device) | Run `scripts/termux-validate.sh` natively and in PRoot; decide on a `renameat2` guard based on SIGSYS results | Output archived; any SIGSYS result becomes a finding with a fix |
| ARM-1 | P2 | BLOCKED (needs arm64 Linux) | Native run of the new Linux isolation tests | Pass on `ubuntu-26.04-arm` |
| BR-1 | P2 | BLOCKED (needs Chrome and the upstream repo) | `nabd-browse` runtime audit: CDP, renderer isolation, proxy auth, redirects, egress canary, HumanControl channel | Upstream integration tests green; Nabd TUI approval path shown unreachable from tool output |
| LIC-1 | P3 | UNKNOWN | Confirm the license of `nabd-browse` | A LICENSE file or an explicit statement upstream |
| CLP-1 | P3 | OPEN | Root-cause `TestClipboardDefaultCmdRunnerHangAndForkCleanup` failure on WSL2 | Passes on WSL2 or is gated with a documented reason |

Branch protection (recommendation only; no GitHub setting was touched): require `test (amd64)`, `test (arm64)` and `test (windows amd64)`, require a review, forbid force pushes to `main`.

## Decisions needed from you
1. Approve or reject A-1 (changes `/auto all` behavior).
2. Approve a design for D-01 before any implementation.
3. Allow installing `actionlint`, `staticcheck`, `govulncheck` (third-party code fetched from the network) so CI-1 can be verified locally.
4. Provide an Android device (or a log from one) for AND-1.
5. Decide whether the stricter Windows policy may break existing hand-made key files, or whether setup should offer to repair the ACL of files it owns.
