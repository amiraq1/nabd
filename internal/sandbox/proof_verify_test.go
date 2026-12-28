package sandbox

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/amiraq1/nabd/internal/sandbox/proofproto"
)

// These tests exercise the host-side verification of the structured proof. They
// need no Bubblewrap and run on every platform. A failure here is a security
// failure (a bad report was accepted), never an environment problem.

func testExpectation(mode string) proofproto.Expectation {
	return proofproto.Expectation{
		Version: proofproto.Version,
		Nonce:   "0123456789abcdef0123456789abcdef",
		Mode:    mode,
		HostNS: map[string]string{
			"net": "net:[1]", "pid": "pid:[2]", "mnt": "mnt:[3]",
			"user": "user:[4]", "ipc": "ipc:[5]", "uts": "uts:[6]",
		},
		BlockedAddr: "127.0.0.1:1",
		CanaryPath:  "/tmp/nabd-canary/host-canary",
		MemoryLimit: 2 << 30,
		ProcLimit:   64,
		EnvKeys:     []string{"HOME"},
		MaskedFile:  ".env",
		MaskedDir:   ".git",

		SiblingFile:    "visible.txt",
		SiblingContent: "visible-0123456789abcdef",
	}
}

func goodReport(exp proofproto.Expectation) proofproto.Report {
	zero64, zero := int64(0), 0
	rep := proofproto.Report{
		Version: proofproto.Version,
		Nonce:   exp.Nonce,
		Mode:    exp.Mode,
		Namespaces: map[string]string{
			"net": "net:[101]", "pid": "pid:[102]", "mnt": "mnt:[103]",
			"user": "user:[104]", "ipc": "ipc:[105]", "uts": "uts:[106]",
		},
		Rlimits: map[string]proofproto.Limit{
			"as":    {Cur: exp.MemoryLimit, Max: exp.MemoryLimit},
			"nproc": {Cur: exp.ProcLimit, Max: exp.ProcLimit},
			"core":  {Cur: 0, Max: 0},
		},
		EnvKeys:          []string{"HOME"},
		DialErrno:        "ENETUNREACH",
		Interfaces:       []proofproto.Iface{{Name: "lo", Loopback: true, Addrs: []string{"127.0.0.1"}}},
		CanaryErrno:      "ENOENT",
		MaskedFileSize:   &zero64,
		MaskedIsDevNull:  true,
		SiblingContent:   exp.SiblingContent,
		MaskedDirEntries: &zero,
	}
	for _, name := range proofproto.RequiredChecks(exp.Mode) {
		rep.Checks = append(rep.Checks, proofproto.Check{Name: name, OK: true})
	}
	return rep
}

func encodeReport(t *testing.T, rep proofproto.Report) []byte {
	t.Helper()
	b, err := json.Marshal(rep)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func wantRejected(t *testing.T, exp proofproto.Expectation, raw []byte, contains string) {
	t.Helper()
	err := proofproto.Verify(exp, raw)
	if err == nil {
		t.Fatalf("security failure: report was accepted, want rejection containing %q", contains)
	}
	if !strings.Contains(err.Error(), contains) {
		t.Fatalf("rejected for the wrong reason: %v (want %q)", err, contains)
	}
}

func TestSandboxProofAcceptsCompleteReport(t *testing.T) {
	for _, mode := range []string{proofproto.ModeReadOnly, proofproto.ModeWritable} {
		exp := testExpectation(mode)
		if err := proofproto.Verify(exp, encodeReport(t, goodReport(exp))); err != nil {
			t.Fatalf("positive control failed for mode %s: %v", mode, err)
		}
	}
}

func TestSandboxProofRejectsHostNamespace(t *testing.T) {
	for _, ns := range proofproto.Namespaces {
		t.Run(ns, func(t *testing.T) {
			exp := testExpectation(proofproto.ModeReadOnly)
			rep := goodReport(exp)
			rep.Namespaces[ns] = exp.HostNS[ns]
			wantRejected(t, exp, encodeReport(t, rep), "shares the host "+ns)
		})
	}
	t.Run("missing", func(t *testing.T) {
		exp := testExpectation(proofproto.ModeReadOnly)
		rep := goodReport(exp)
		delete(rep.Namespaces, "pid")
		wantRejected(t, exp, encodeReport(t, rep), "namespace")
	})
}

func TestSandboxProofRejectsVisibleHostCanary(t *testing.T) {
	exp := testExpectation(proofproto.ModeReadOnly)
	for _, errno := range []string{"", "EACCES", "EPERM", "EISDIR"} {
		rep := goodReport(exp)
		rep.CanaryErrno = errno
		wantRejected(t, exp, encodeReport(t, rep), "canary")
	}
	// A probe that claims the check passed while reporting a visible canary.
	rep := goodReport(exp)
	rep.CanaryErrno = ""
	for i := range rep.Checks {
		rep.Checks[i].OK = true
	}
	wantRejected(t, exp, encodeReport(t, rep), "canary")
}

func TestSandboxProofRejectsHostNetworkAccess(t *testing.T) {
	exp := testExpectation(proofproto.ModeReadOnly)
	t.Run("connected", func(t *testing.T) {
		rep := goodReport(exp)
		rep.DialErrno = ""
		wantRejected(t, exp, encodeReport(t, rep), "dial")
	})
	t.Run("timeout is not an explanation", func(t *testing.T) {
		rep := goodReport(exp)
		rep.DialErrno = "ETIMEDOUT"
		wantRejected(t, exp, encodeReport(t, rep), "dial")
	})
	t.Run("external interface", func(t *testing.T) {
		rep := goodReport(exp)
		rep.Interfaces = append(rep.Interfaces, proofproto.Iface{Name: "eth0", Addrs: []string{"10.0.0.2"}})
		wantRejected(t, exp, encodeReport(t, rep), "non-loopback")
	})
	t.Run("external address on loopback flag", func(t *testing.T) {
		rep := goodReport(exp)
		rep.Interfaces = []proofproto.Iface{{Name: "lo", Loopback: true, Addrs: []string{"192.0.2.9"}}}
		wantRejected(t, exp, encodeReport(t, rep), "non-loopback")
	})
	t.Run("no interfaces reported", func(t *testing.T) {
		rep := goodReport(exp)
		rep.Interfaces = nil
		wantRejected(t, exp, encodeReport(t, rep), "interfaces")
	})
}

func TestSandboxProofVerifiesResourceLimits(t *testing.T) {
	exp := testExpectation(proofproto.ModeReadOnly)
	for _, key := range []string{"as", "nproc", "core"} {
		for _, field := range []string{"cur", "max"} {
			rep := goodReport(exp)
			l := rep.Rlimits[key]
			if field == "cur" {
				l.Cur++
			} else {
				l.Max++
			}
			rep.Rlimits[key] = l
			wantRejected(t, exp, encodeReport(t, rep), "RLIMIT "+key)
		}
	}
	rep := goodReport(exp)
	delete(rep.Rlimits, "core")
	wantRejected(t, exp, encodeReport(t, rep), "RLIMIT core")
}

func TestSandboxFailsClosedWhenProofIsIncomplete(t *testing.T) {
	exp := testExpectation(proofproto.ModeWritable)

	t.Run("fixed success text is not a proof", func(t *testing.T) {
		wantRejected(t, exp, []byte("sandbox-proof-ok\n"), "structured")
	})
	t.Run("empty", func(t *testing.T) { wantRejected(t, exp, nil, "empty") })
	t.Run("truncated", func(t *testing.T) {
		raw := encodeReport(t, goodReport(exp))
		wantRejected(t, exp, raw[:len(raw)/2], "structured")
	})
	t.Run("trailing data", func(t *testing.T) {
		raw := append(encodeReport(t, goodReport(exp)), []byte(`{"x":1}`)...)
		wantRejected(t, exp, raw, "trailing")
	})
	t.Run("unknown field", func(t *testing.T) {
		raw := strings.Replace(string(encodeReport(t, goodReport(exp))), `"version":1`, `"version":1,"extra":true`, 1)
		wantRejected(t, exp, []byte(raw), "structured")
	})
	t.Run("wrong nonce (replayed report)", func(t *testing.T) {
		rep := goodReport(exp)
		rep.Nonce = "ffffffffffffffffffffffffffffffff"
		wantRejected(t, exp, encodeReport(t, rep), "nonce")
	})
	t.Run("wrong version", func(t *testing.T) {
		rep := goodReport(exp)
		rep.Version = 2
		wantRejected(t, exp, encodeReport(t, rep), "version")
	})
	t.Run("wrong mode", func(t *testing.T) {
		rep := goodReport(exp)
		rep.Mode = proofproto.ModeReadOnly
		wantRejected(t, exp, encodeReport(t, rep), "mode")
	})
	t.Run("oversized", func(t *testing.T) {
		wantRejected(t, exp, []byte(strings.Repeat(" ", proofproto.MaxReportSize()+1)), "exceeds")
	})
	for _, name := range proofproto.RequiredChecks(exp.Mode) {
		name := name
		t.Run("missing check "+name, func(t *testing.T) {
			rep := goodReport(exp)
			kept := rep.Checks[:0]
			for _, c := range rep.Checks {
				if c.Name != name {
					kept = append(kept, c)
				}
			}
			rep.Checks = kept
			wantRejected(t, exp, encodeReport(t, rep), "missing check")
		})
		t.Run("failed check "+name, func(t *testing.T) {
			rep := goodReport(exp)
			for i := range rep.Checks {
				if rep.Checks[i].Name == name {
					rep.Checks[i].OK = false
				}
			}
			wantRejected(t, exp, encodeReport(t, rep), "failed")
		})
	}
	t.Run("duplicate check", func(t *testing.T) {
		rep := goodReport(exp)
		rep.Checks = append(rep.Checks, rep.Checks[0])
		wantRejected(t, exp, encodeReport(t, rep), "duplicate")
	})
	t.Run("unexpected check", func(t *testing.T) {
		rep := goodReport(exp)
		rep.Checks = append(rep.Checks, proofproto.Check{Name: "fs.extra", OK: true})
		wantRejected(t, exp, encodeReport(t, rep), "unexpected")
	})
	t.Run("mask observations missing", func(t *testing.T) {
		rep := goodReport(exp)
		rep.MaskedFileSize = nil
		wantRejected(t, exp, encodeReport(t, rep), "masked")
	})
	t.Run("masked file unopenable is hidden", func(t *testing.T) {
		rep := goodReport(exp)
		n := int64(-1)
		rep.MaskedFileSize = &n
		rep.MaskedFileErrno = "EACCES"
		if err := proofproto.Verify(exp, encodeReport(t, rep)); err != nil {
			t.Fatalf("a nodev /dev/null mask refused with EACCES must be accepted: %v", err)
		}
		rep.MaskedFileErrno = "EIO"
		wantRejected(t, exp, encodeReport(t, rep), "masked")
		rep.MaskedFileErrno = ""
		wantRejected(t, exp, encodeReport(t, rep), "masked")
	})
	t.Run("mask refusal without the workspace positive control", func(t *testing.T) {
		rep := goodReport(exp)
		n := int64(-1)
		rep.MaskedFileSize = &n
		rep.MaskedFileErrno = "EACCES"
		rep.SiblingContent = ""
		wantRejected(t, exp, encodeReport(t, rep), "positive control")
		rep.SiblingContent = "something else"
		wantRejected(t, exp, encodeReport(t, rep), "positive control")
	})
	t.Run("masked path is not the dev-null bind", func(t *testing.T) {
		rep := goodReport(exp)
		n := int64(-1)
		rep.MaskedFileSize = &n
		rep.MaskedFileErrno = "EACCES" // e.g. a permission problem on the parent directory
		rep.MaskedIsDevNull = false
		wantRejected(t, exp, encodeReport(t, rep), "dev/null")
	})
	t.Run("masked file not empty", func(t *testing.T) {
		rep := goodReport(exp)
		n := int64(12)
		rep.MaskedFileSize = &n
		wantRejected(t, exp, encodeReport(t, rep), "masked")
	})
	t.Run("environment differs", func(t *testing.T) {
		rep := goodReport(exp)
		rep.EnvKeys = []string{"HOME", "NABD_SECRET_MARKER"}
		wantRejected(t, exp, encodeReport(t, rep), "environment")
	})
	t.Run("missing host namespace record", func(t *testing.T) {
		bad := exp
		bad.HostNS = map[string]string{"net": "net:[1]"}
		wantRejected(t, bad, encodeReport(t, goodReport(exp)), "host namespace")
	})
	t.Run("short nonce", func(t *testing.T) {
		bad := exp
		bad.Nonce = "abc"
		rep := goodReport(bad)
		wantRejected(t, bad, encodeReport(t, rep), "nonce")
	})
}
