#!/data/data/com.termux/files/usr/bin/bash
# Nabd runtime validation for Android / Termux (native, and under PRoot).
#
# Cross-compiling for android/arm64 proves only that the code builds. Run this
# on the device and keep the output: it is the only evidence that counts for
# Termux. Nothing here modifies the repository.
#
#   pkg install golang git            # Termux
#   bash scripts/termux-validate.sh [workdir-outside-repo]
#
# Run it twice when PRoot is used: once in plain Termux and once inside the
# proot environment, and compare.
set -u
cd "$(dirname "$0")/.." || exit 2
OUT="${1:-$HOME/nabd-termux-evidence}"
mkdir -p "$OUT"
LOG="$OUT/summary.txt"
: >"$LOG"
say() { echo "$*" | tee -a "$LOG"; }

say "== environment"
say "date: $(date -u +%FT%TZ)"
say "uname: $(uname -a)"
say "android sdk: $(getprop ro.build.version.sdk 2>/dev/null || echo unknown)"
say "android release: $(getprop ro.build.version.release 2>/dev/null || echo unknown)"
say "termux version: ${TERMUX_VERSION:-unset}  PREFIX=${PREFIX:-unset}"
say "proot: ${PROOT_TMP_DIR:+yes}${PROOT_TMP_DIR:-no}  (also check: cat /proc/self/status | grep TracerPid)"
say "TracerPid: $(grep TracerPid /proc/self/status 2>/dev/null | tr -d '\t')"
say "go: $(go version 2>&1)  GOOS=$(go env GOOS) GOARCH=$(go env GOARCH)"
say "git HEAD: $(git rev-parse HEAD 2>/dev/null)  dirty files: $(git status --short 2>/dev/null | wc -l)"
say "locale/terminal: LANG=${LANG:-unset} TERM=${TERM:-unset} COLORTERM=${COLORTERM:-unset}"

fail=0
run() {
  name="$1"; shift
  say "== $name"
  if "$@" >"$OUT/$name.log" 2>&1; then say "PASS $name"; else say "FAIL $name (see $OUT/$name.log)"; fail=1; fi
}

run gofmt        sh -c 'test -z "$(gofmt -l .)"'
run vet          go vet ./...
run build        go build ./...

say "== syscall and filesystem probe (SIGSYS => Android seccomp blocks the syscall)"
for d in "$TMPDIR" "$HOME" "$PWD" "/sdcard" "/storage/emulated/0"; do
  [ -n "$d" ] && [ -d "$d" ] && [ -w "$d" ] || continue
  say "-- probe in $d"
  plog="$OUT/probe-$(echo "$d" | tr / _).log"
  go run ./scripts/termux-probe "$d" >"$plog" 2>&1 || fail=1
  cat "$plog" | tee -a "$LOG"
done

say "== go test (JSON kept for per-test counting)"
go test ./... -count=1 -json >"$OUT/test.json" 2>"$OUT/test.err"
say "go test exit code: $?"
passed=$(grep '"Test":' "$OUT/test.json" | grep -c '"Action":"pass"')
failed=$(grep '"Test":' "$OUT/test.json" | grep -c '"Action":"fail"')
skipped=$(grep '"Test":' "$OUT/test.json" | grep -c '"Action":"skip"')
say "tests: pass=$passed fail=$failed skip=$skipped"
grep '"Test":' "$OUT/test.json" | grep '"Action":"skip"' | sed 's/.*"Package":"\([^"]*\)".*"Test":"\([^"]*\)".*/SKIP \1 \2/' | tee -a "$LOG"
[ "$failed" -eq 0 ] || fail=1

say "== sandbox expectations (must be 'unavailable', never silently enabled)"
say "bwrap present: $(command -v bwrap || echo no)"
say "Expected: go_verify and mcp_call are absent on Termux/Android; see /status inside nabd."

say "== manual checks (record the result in $OUT/manual.txt)"
cat <<'EOF' | tee -a "$LOG"
 [ ] nabd starts; Arabic text renders joined and right-to-left (inline mode is the default on Termux).
 [ ] Mouse: scroll and tap work (SGR mouse), and Ctrl+C exits cleanly.
 [ ] /auto prints 'off'; /auto all asks for a y confirmation and Esc cancels.
 [ ] Setup saves api_key with mode 0600:  ls -l ~/.config/nabd  (or the configured directory)
 [ ] Start with a key file of mode 0644: nabd must refuse it and print the chmod hint.
 [ ] TLS and DNS: web_fetch https://example.com succeeds after approval; http://127.0.0.1 and http://[::1] are refused.
 [ ] Kill the app mid edit (swipe it away) then restart: .nabd/audit.log verifies and .nabd/shadow has no half file.
 [ ] Browser (only with chromium installed): tools need a human approval for every navigation.
EOF

say "== result: $([ $fail -eq 0 ] && echo 'ALL AUTOMATED CHECKS PASSED' || echo 'AUTOMATED CHECKS FAILED')"
exit $fail
