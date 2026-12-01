# PLATFORM_COMPATIBILITY

Legend: **RUN** = executed natively in this audit. **CI** = CI configuration executes it on that platform (not re-run here). **BUILD** = cross-compiled or vetted only. **N/A** = not supported by design. **NOT VERIFIED** = nothing was executed.

Audit host: Windows amd64, Go 1.27.3. No Linux, bubblewrap, Android or Termux environment was available.

| Capability | Linux AMD64 | Linux ARM64 | Windows AMD64 | Android ARM64 | Termux |
|---|---|---|---|---|---|
| Build | CI, BUILD (vet) | CI, BUILD (vet) | RUN | BUILD (vet; CI cross-build) | NOT VERIFIED |
| Tests | CI | CI (native arm64 runner) | RUN (all packages pass) | NOT VERIFIED | NOT VERIFIED |
| File safety | CI | CI | RUN (safefs, tools) | NOT VERIFIED | NOT VERIFIED |
| Key-file ACL / mode check | CI (mode bits) | CI | RUN (new tests) | NOT VERIFIED | NOT VERIFIED |
| Audit | CI | CI | RUN | NOT VERIFIED | NOT VERIFIED |
| Shadow | CI | CI | RUN (no directory fsync on Windows, documented) | NOT VERIFIED | NOT VERIFIED |
| Browser | CI (unit tests) | CI | RUN (unit tests, incl. dev-bypass tag) | NOT VERIFIED | NOT VERIFIED; dev bypass exists for PRoot |
| Sandbox (bwrap) | CI (proof must not skip) | CI | N/A (fails closed) | N/A | N/A (fails closed) |
| MCP | CI (F24 tests) | CI | N/A | N/A | N/A |
| Streaming | N/A: no streaming implemented | same | same | same | same |

## Notes

- A green cross-build for `android/arm64` proves compilation only. It says nothing about Android file locking, directory fsync, rename semantics, DNS/TLS, terminal mouse input or Arabic rendering.
- CI skips: the sandbox proof step fails on any skipped sandbox test. Other skips (65 `t.Skip` call sites in the repo) were not individually reviewed.
- Requires real Android/Termux hardware: atomic key-file write with mode `0600` on app-private storage, directory fsync semantics, rename over existing files, advisory locking (`flock`) on Android filesystems, `/proc` availability, TLS roots, SGR mouse input, Arabic shaping.
