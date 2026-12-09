//go:build linux && !android

// nabd-sandbox-probe runs only inside the sandbox and exits successfully only
// if every promised restriction is actually enforced. It is shipped next to
// the agent and used by sandbox.Prove at startup, so failing to install it
// keeps external execution disabled.
package main

import (
	"errors"
	"fmt"
	"os"
	"strconv"

	"golang.org/x/sys/unix"
)

func fail(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "sandbox-proof-failed: "+format+"\n", args...)
	os.Exit(1)
}

func main() {
	if _, err := os.Stat("/etc/passwd"); !errors.Is(err, os.ErrNotExist) {
		fail("host /etc/passwd is visible: %v", err)
	}
	if err := os.WriteFile("/nabd-proof-ro", []byte("x"), 0o600); err == nil {
		fail("sandbox root was writable")
	}
	if err := os.WriteFile("/nabd/proof-ro", []byte("x"), 0o600); err == nil {
		fail("sandbox /nabd parent was writable")
	}
	if _, err := os.Stat("/usr"); err == nil {
		if err := os.WriteFile("/usr/nabd-proof-ro", []byte("x"), 0o600); err == nil {
			fail("sandbox /usr parent was writable")
		}
	}
	if err := os.WriteFile("/workspace/must-not-exist", []byte("x"), 0o600); err == nil {
		fail("workspace was writable in a read-only profile")
	}
	if err := verifyNetIsolation(
		os.Getenv("EXPECT_BLOCKED_ADDR"),
		os.Getenv("EXPECT_HOST_NETNS"),
		func() (string, error) { return os.Readlink("/proc/self/ns/net") },
		snapshotSystemInterfaces,
	); err != nil {
		fail("%v", err)
	}
	expectMem, err := strconv.ParseUint(os.Getenv("EXPECT_MEM"), 10, 64)
	if err != nil || expectMem == 0 {
		fail("missing expected memory limit")
	}
	expectProcs, err := strconv.ParseUint(os.Getenv("EXPECT_PROCS"), 10, 64)
	if err != nil || expectProcs == 0 {
		fail("missing expected process limit")
	}
	var rl unix.Rlimit
	if err := unix.Getrlimit(unix.RLIMIT_AS, &rl); err != nil || rl.Cur != expectMem || rl.Max != expectMem {
		fail("RLIMIT_AS is cur=%d max=%d, want %d (err=%v)", rl.Cur, rl.Max, expectMem, err)
	}
	if err := unix.Getrlimit(unix.RLIMIT_NPROC, &rl); err != nil || rl.Cur != expectProcs || rl.Max != expectProcs {
		fail("RLIMIT_NPROC is cur=%d max=%d, want %d (err=%v)", rl.Cur, rl.Max, expectProcs, err)
	}
	if err := unix.Getrlimit(unix.RLIMIT_CORE, &rl); err != nil || rl.Cur != 0 || rl.Max != 0 {
		fail("RLIMIT_CORE is cur=%d max=%d, want 0 (err=%v)", rl.Cur, rl.Max, err)
	}
	fmt.Println("sandbox-proof-ok")
}
