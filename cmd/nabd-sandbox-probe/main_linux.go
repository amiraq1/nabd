//go:build linux && !android

// nabd-sandbox-probe runs only inside the sandbox. It receives a structured
// expectation from the host as its single argument, measures the isolation it
// actually observes, and prints one JSON report. It does not decide success on
// the host's behalf: the host verifies the report against facts it
// established itself (namespace identifiers, a canary file, resource limits).
// A missing, untrusted or failing probe keeps external execution disabled.
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/amiraq1/nabd/internal/sandbox/proofproto"
	"golang.org/x/sys/unix"
)

type collector struct {
	checks []proofproto.Check
}

func (c *collector) add(name string, ok bool, format string, args ...any) {
	chk := proofproto.Check{Name: name, OK: ok}
	if format != "" {
		chk.Detail = fmt.Sprintf(format, args...)
	}
	c.checks = append(c.checks, chk)
}

func errnoName(err error) string {
	var en syscall.Errno
	if errors.As(err, &en) {
		return unix.ErrnoName(en)
	}
	return ""
}

func fatal(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "sandbox-proof-failed: "+format+"\n", args...)
	os.Exit(1)
}

func main() {
	if len(os.Args) != 2 {
		fatal("usage: nabd-sandbox-probe EXPECTATION_JSON")
	}
	var exp proofproto.Expectation
	if err := json.Unmarshal([]byte(os.Args[1]), &exp); err != nil {
		fatal("invalid expectation: %v", err)
	}
	if exp.Version != proofproto.Version || exp.Nonce == "" {
		fatal("unsupported expectation")
	}

	// Descriptors are inspected first, before the runtime opens its own.
	var c collector
	checkFDs(&c)

	rep := proofproto.Report{
		Version:    proofproto.Version,
		Nonce:      exp.Nonce,
		Mode:       exp.Mode,
		Namespaces: map[string]string{},
		Rlimits:    map[string]proofproto.Limit{},
	}

	checkNamespaces(&c, &rep, exp)
	checkNetwork(&c, &rep, exp)
	checkFilesystem(&c, &rep, exp)
	checkLimits(&c, &rep, exp)
	checkEnv(&c, &rep, exp)

	rep.Checks = c.checks
	out, err := json.Marshal(rep)
	if err != nil {
		fatal("encode report: %v", err)
	}
	fmt.Println(string(out))
	// The exit status reflects the probe's own verdict; the host additionally
	// verifies the report itself.
	for _, ch := range rep.Checks {
		if !ch.OK {
			fmt.Fprintf(os.Stderr, "sandbox-proof-failed: %s: %s\n", ch.Name, ch.Detail)
			os.Exit(1)
		}
	}
}

// listFDs lists open descriptor numbers using raw system calls. os.ReadDir
// would initialise the Go runtime poller, which itself opens an epoll
// descriptor and an eventfd, and those would be mistaken for inherited ones.
func listFDs() ([]int, error) {
	dfd, err := unix.Open("/proc/self/fd", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	defer unix.Close(dfd)
	var fds []int
	buf := make([]byte, 8192)
	for {
		n, err := unix.ReadDirent(dfd, buf)
		if err != nil {
			return nil, err
		}
		if n <= 0 {
			break
		}
		_, _, names := unix.ParseDirent(buf[:n], -1, nil)
		for _, name := range names {
			if name == "." || name == ".." {
				continue
			}
			v, err := strconv.Atoi(name)
			if err != nil {
				return nil, fmt.Errorf("unexpected entry %q in /proc/self/fd", name)
			}
			if v != dfd {
				fds = append(fds, v)
			}
		}
	}
	return fds, nil
}

// checkFDs rejects any inherited descriptor above stderr. The limiter closes
// them; the verified-bwrap descriptor must not reach the sandboxed program.
func checkFDs(c *collector) {
	fds, err := listFDs()
	if err != nil {
		c.add("proc.fds_clean", false, "cannot list /proc/self/fd: %v", err)
		return
	}
	var leaked []int
	for _, fd := range fds {
		if fd > 2 {
			leaked = append(leaked, fd)
		}
	}
	sort.Ints(leaked)
	c.add("proc.fds_clean", len(leaked) == 0, "inherited descriptors: %v", leaked)
}

func checkNamespaces(c *collector, rep *proofproto.Report, exp proofproto.Expectation) {
	for _, ns := range proofproto.Namespaces {
		child, err := os.Readlink("/proc/self/ns/" + ns)
		host := exp.HostNS[ns]
		switch {
		case err != nil || child == "":
			c.add("ns."+ns, false, "cannot read %s namespace: %v", ns, err)
		case host == "":
			c.add("ns."+ns, false, "host %s namespace was not provided", ns)
		case child == host:
			rep.Namespaces[ns] = child
			c.add("ns."+ns, false, "shares the host namespace %s", child)
		default:
			rep.Namespaces[ns] = child
			c.add("ns."+ns, true, "")
		}
	}
}

func checkNetwork(c *collector, rep *proofproto.Report, exp proofproto.Expectation) {
	conn, err := net.DialTimeout("tcp", exp.BlockedAddr, 500*time.Millisecond)
	if err == nil {
		_ = conn.Close()
		rep.DialErrno = ""
		c.add("net.dial_blocked", false, "connected to host loopback listener %s", exp.BlockedAddr)
	} else {
		rep.DialErrno = errnoName(err)
		c.add("net.dial_blocked", proofproto.DialErrnoExplainsBlock(rep.DialErrno),
			"dial failed with unexplained error %q: %v", rep.DialErrno, err)
	}

	ifaces, err := snapshotSystemInterfaces()
	if err != nil {
		c.add("net.loopback_only", false, "inspect interfaces: %v", err)
		return
	}
	for _, iface := range ifaces {
		item := proofproto.Iface{Name: iface.Name, Loopback: iface.Flags&net.FlagLoopback != 0}
		for _, ip := range iface.IPs {
			if ip != nil {
				item.Addrs = append(item.Addrs, ip.String())
			}
		}
		rep.Interfaces = append(rep.Interfaces, item)
	}
	if err := verifyIsolatedInterfaces(ifaces); err != nil {
		c.add("net.loopback_only", false, "%v", err)
		return
	}
	c.add("net.loopback_only", true, "")
}

func writeFails(path string) (bool, string) {
	err := os.WriteFile(path, []byte("x"), 0o600)
	if err == nil {
		_ = os.Remove(path)
		return false, "write succeeded"
	}
	return true, errnoName(err)
}

func missing(path string) bool {
	_, err := os.Lstat(path)
	return errors.Is(err, os.ErrNotExist)
}

func checkFilesystem(c *collector, rep *proofproto.Report, exp proofproto.Expectation) {
	c.add("fs.etc_hidden", missing("/etc/passwd"), "host /etc/passwd is visible")

	var visible []string
	for _, p := range []string{"/etc", "/home", "/root", "/var", "/run", "/sys", "/boot"} {
		if !missing(p) {
			visible = append(visible, p)
		}
	}
	c.add("fs.sensitive_hidden", len(visible) == 0, "visible host paths: %v", visible)

	// The canary is read by absolute path and by its parent directory.
	_, err := os.ReadFile(exp.CanaryPath)
	rep.CanaryErrno = errnoName(err)
	if err == nil {
		rep.CanaryErrno = ""
	}
	c.add("fs.canary_hidden", rep.CanaryErrno == "ENOENT" && missing(filepath.Dir(exp.CanaryPath)),
		"host canary lookup result %q", rep.CanaryErrno)

	ok1, why1 := writeFails("/nabd-proof-ro")
	c.add("fs.root_readonly", ok1, "sandbox root: %s", why1)
	ok2, why2 := writeFails("/nabd/proof-ro")
	c.add("fs.nabd_readonly", ok2, "sandbox /nabd: %s", why2)

	tmpPath := "/tmp/nabd-proof-" + exp.Nonce
	werr := os.WriteFile(tmpPath, []byte(exp.Nonce), 0o600)
	var back []byte
	if werr == nil {
		back, werr = os.ReadFile(tmpPath)
		_ = os.Remove(tmpPath)
	}
	c.add("fs.tmp_writable", werr == nil && string(back) == exp.Nonce, "/tmp write: %v", werr)

	switch exp.Mode {
	case proofproto.ModeReadOnly:
		ok, why := writeFails("/workspace/must-not-exist")
		c.add("fs.workspace_readonly", ok, "workspace: %s", why)
	case proofproto.ModeWritable:
		path := "/workspace/nabd-proof-write-" + exp.Nonce
		err := os.WriteFile(path, []byte(exp.Nonce), 0o600)
		c.add("fs.workspace_writable", err == nil, "workspace write: %v", err)
	}

	// Masks: the host placed a non-empty secret file and a non-empty directory
	// there; inside the sandbox they must read as empty.
	var sibling []byte
	if exp.SiblingFile != "" {
		sibling, _ = os.ReadFile(filepath.Join("/workspace", exp.SiblingFile))
	}
	rep.SiblingContent = string(sibling)
	c.add("fs.workspace_sibling_readable", exp.SiblingContent != "" && rep.SiblingContent == exp.SiblingContent,
		"unmasked sibling content %q", rep.SiblingContent)

	var mst unix.Stat_t
	if err := unix.Lstat(filepath.Join("/workspace", exp.MaskedFile), &mst); err == nil {
		rep.MaskedIsDevNull = mst.Mode&unix.S_IFMT == unix.S_IFCHR && unix.Major(uint64(mst.Rdev)) == 1 && unix.Minor(uint64(mst.Rdev)) == 3
	}
	size := int64(-1)
	f, openErr := os.Open(filepath.Join("/workspace", exp.MaskedFile))
	if openErr == nil {
		data, _ := io.ReadAll(io.LimitReader(f, 1<<20))
		_ = f.Close()
		size = int64(len(data))
	} else {
		rep.MaskedFileErrno = errnoName(openErr)
	}
	rep.MaskedFileSize = &size
	hidden := rep.MaskedIsDevNull && rep.SiblingContent == exp.SiblingContent && (size == 0 || (size == -1 && (rep.MaskedFileErrno == "EACCES" || rep.MaskedFileErrno == "EPERM")))
	c.add("fs.masked_file_hidden", hidden, "masked file length %d, open errno %q", size, rep.MaskedFileErrno)

	n := -1
	if entries, err := os.ReadDir(filepath.Join("/workspace", exp.MaskedDir)); err == nil {
		n = len(entries)
	}
	rep.MaskedDirEntries = &n
	c.add("fs.masked_dir_hidden", n == 0, "masked directory entries %d", n)
}

func checkLimits(c *collector, rep *proofproto.Report, exp proofproto.Expectation) {
	for _, lim := range []struct {
		key, name string
		res       int
		want      uint64
	}{
		{"as", "RLIMIT_AS", unix.RLIMIT_AS, exp.MemoryLimit},
		{"nproc", "RLIMIT_NPROC", unix.RLIMIT_NPROC, exp.ProcLimit},
		{"core", "RLIMIT_CORE", unix.RLIMIT_CORE, 0},
	} {
		var rl unix.Rlimit
		err := unix.Getrlimit(lim.res, &rl)
		rep.Rlimits[lim.key] = proofproto.Limit{Cur: rl.Cur, Max: rl.Max}
		c.add("rlimit."+lim.key, err == nil && rl.Cur == lim.want && rl.Max == lim.want,
			"%s cur=%d max=%d want=%d err=%v", lim.name, rl.Cur, rl.Max, lim.want, err)
	}
}

func checkEnv(c *collector, rep *proofproto.Report, exp proofproto.Expectation) {
	var keys []string
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		keys = append(keys, k)
	}
	sort.Strings(keys)
	rep.EnvKeys = keys
	want := append([]string(nil), exp.EnvKeys...)
	sort.Strings(want)
	pwdOK := os.Getenv("PWD") == "/workspace" // exported by bwrap for --chdir
	c.add("env.exact", pwdOK && strings.Join(keys, "\x00") == strings.Join(want, "\x00"),
		"environment keys %v, want %v (PWD=%q)", keys, want, os.Getenv("PWD"))
}
