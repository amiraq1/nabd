// Package proofproto defines the structured protocol between the host process
// (sandbox.Prove) and the in-sandbox probe (cmd/nabd-sandbox-probe).
//
// The host sends an Expectation as the probe's single argument. The probe
// replies with one JSON Report on stdout. The host never accepts a fixed
// success string: Verify rejects any report that is incomplete, carries
// unknown fields, echoes the wrong nonce, or whose raw observations disagree
// with what the host independently knows (its own namespace identifiers, its
// own resource limits, its own canary file). The probe's own verdicts (Checks)
// are necessary but never sufficient.
package proofproto

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net"
	"sort"
	"strings"
)

// Version is the protocol version. A mismatch is a rejection.
const Version = 1

// Modes of a proof run.
const (
	ModeReadOnly  = "ro"
	ModeWritable  = "rw"
	maxReportSize = 64 << 10
)

// Namespaces that the sandbox profile claims to isolate.
var Namespaces = []string{"net", "pid", "mnt", "user", "ipc", "uts"}

// Expectation is everything the probe needs to know, chosen by the host.
type Expectation struct {
	Version     int               `json:"version"`
	Nonce       string            `json:"nonce"`
	Mode        string            `json:"mode"`
	HostNS      map[string]string `json:"host_ns"`
	BlockedAddr string            `json:"blocked_addr"`
	CanaryPath  string            `json:"canary_path"`
	MemoryLimit uint64            `json:"memory_limit"`
	ProcLimit   uint64            `json:"proc_limit"`
	EnvKeys     []string          `json:"env_keys"`
	MaskedFile  string            `json:"masked_file"`
	MaskedDir   string            `json:"masked_dir"`
	// SiblingFile is an unmasked file the host placed next to the masked one.
	// Reading it proves /workspace itself is reachable, so a refusal on the
	// masked path is attributable to the mask and not to a general failure.
	SiblingFile    string `json:"sibling_file"`
	SiblingContent string `json:"sibling_content"`
}

// Limit is one observed rlimit pair.
type Limit struct {
	Cur uint64 `json:"cur"`
	Max uint64 `json:"max"`
}

// Iface is one observed network interface inside the sandbox.
type Iface struct {
	Name     string   `json:"name"`
	Loopback bool     `json:"loopback"`
	Addrs    []string `json:"addrs"`
}

// Check is one named verdict reached by the probe.
type Check struct {
	Name   string `json:"name"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail,omitempty"`
}

// Report is the probe's structured answer.
type Report struct {
	Version          int               `json:"version"`
	Nonce            string            `json:"nonce"`
	Mode             string            `json:"mode"`
	Namespaces       map[string]string `json:"namespaces"`
	Rlimits          map[string]Limit  `json:"rlimits"`
	EnvKeys          []string          `json:"env_keys"`
	DialErrno        string            `json:"dial_errno"`
	Interfaces       []Iface           `json:"interfaces"`
	CanaryErrno      string            `json:"canary_errno"`
	MaskedFileSize   *int64            `json:"masked_file_size"`
	MaskedFileErrno  string            `json:"masked_file_errno"`
	MaskedIsDevNull  bool              `json:"masked_is_dev_null"`
	SiblingContent   string            `json:"sibling_content"`
	MaskedDirEntries *int              `json:"masked_dir_entries"`
	Checks           []Check           `json:"checks"`
}

// RequiredChecks lists exactly the checks a report for mode must contain.
func RequiredChecks(mode string) []string {
	names := []string{
		"ns.net", "ns.pid", "ns.mnt", "ns.user", "ns.ipc", "ns.uts",
		"net.dial_blocked", "net.loopback_only",
		"fs.etc_hidden", "fs.sensitive_hidden", "fs.canary_hidden",
		"fs.root_readonly", "fs.nabd_readonly", "fs.tmp_writable",
		"fs.masked_file_hidden", "fs.masked_dir_hidden", "fs.workspace_sibling_readable",
		"rlimit.as", "rlimit.nproc", "rlimit.core",
		"proc.fds_clean", "env.exact",
	}
	switch mode {
	case ModeReadOnly:
		names = append(names, "fs.workspace_readonly")
	case ModeWritable:
		names = append(names, "fs.workspace_writable")
	}
	sort.Strings(names)
	return names
}

// allowedDialErrnos are the only dial failures that explain a blocked
// connection. A timeout or an unknown error is not an explanation.
var allowedDialErrnos = map[string]bool{
	"ENETUNREACH":   true,
	"ECONNREFUSED":  true,
	"EHOSTUNREACH":  true,
	"EADDRNOTAVAIL": true,
	"ENETDOWN":      true,
}

// DialErrnoExplainsBlock reports whether name is an accepted blocked-dial errno.
func DialErrnoExplainsBlock(name string) bool { return allowedDialErrnos[name] }

// Marshal encodes an Expectation for the probe's argv.
func (e Expectation) Marshal() (string, error) {
	b, err := json.Marshal(e)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// MaxReportSize is the largest stdout the host will read from the probe.
func MaxReportSize() int { return maxReportSize }

// Verify decides whether raw is an acceptable proof for exp. It returns nil
// only when every required check is present and passed and every raw
// observation agrees with the host's expectation.
func Verify(exp Expectation, raw []byte) error {
	if len(raw) == 0 {
		return fmt.Errorf("empty proof report")
	}
	if len(raw) > maxReportSize {
		return fmt.Errorf("proof report exceeds %d bytes", maxReportSize)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var rep Report
	if err := dec.Decode(&rep); err != nil {
		return fmt.Errorf("proof report is not valid structured output: %w", err)
	}
	if dec.More() {
		return fmt.Errorf("proof report has trailing data")
	}

	if exp.Nonce == "" || len(exp.Nonce) < 16 {
		return fmt.Errorf("host expectation has no usable nonce")
	}
	if rep.Version != Version || exp.Version != Version {
		return fmt.Errorf("proof protocol version mismatch (report %d, host %d)", rep.Version, exp.Version)
	}
	if rep.Nonce != exp.Nonce {
		return fmt.Errorf("proof nonce mismatch: report was not produced for this run")
	}
	if rep.Mode != exp.Mode {
		return fmt.Errorf("proof mode mismatch: report %q, expected %q", rep.Mode, exp.Mode)
	}

	// Checks: exact set, no duplicates, all passed.
	want := RequiredChecks(exp.Mode)
	if len(want) == 0 || (exp.Mode != ModeReadOnly && exp.Mode != ModeWritable) {
		return fmt.Errorf("unknown proof mode %q", exp.Mode)
	}
	got := make(map[string]Check, len(rep.Checks))
	for _, c := range rep.Checks {
		if _, dup := got[c.Name]; dup {
			return fmt.Errorf("duplicate proof check %q", c.Name)
		}
		got[c.Name] = c
	}
	for _, name := range want {
		c, ok := got[name]
		if !ok {
			return fmt.Errorf("proof is incomplete: missing check %q", name)
		}
		if !c.OK {
			return fmt.Errorf("proof check %q failed: %s", name, c.Detail)
		}
	}
	if len(got) != len(want) {
		for name := range got {
			if !contains(want, name) {
				return fmt.Errorf("unexpected proof check %q", name)
			}
		}
	}

	// Namespaces: host comparison, independent of the probe's verdict.
	for _, ns := range Namespaces {
		host := exp.HostNS[ns]
		if host == "" {
			return fmt.Errorf("host namespace %q was not recorded", ns)
		}
		child := rep.Namespaces[ns]
		if child == "" {
			return fmt.Errorf("proof does not report namespace %q", ns)
		}
		if child == host {
			return fmt.Errorf("sandbox shares the host %s namespace (%s)", ns, host)
		}
	}

	// Network: the dial failure must have an explicit, accepted cause.
	if !DialErrnoExplainsBlock(rep.DialErrno) {
		return fmt.Errorf("host loopback dial was not blocked for an accepted reason (errno %q)", rep.DialErrno)
	}
	if len(rep.Interfaces) == 0 {
		return fmt.Errorf("proof reports no network interfaces to inspect")
	}
	for _, iface := range rep.Interfaces {
		if !iface.Loopback {
			return fmt.Errorf("non-loopback interface %q inside the sandbox", iface.Name)
		}
		for _, a := range iface.Addrs {
			ip := net.ParseIP(a)
			if ip == nil || !ip.IsLoopback() {
				return fmt.Errorf("non-loopback address %q on %q inside the sandbox", a, iface.Name)
			}
		}
	}

	// Canary: only "does not exist" proves the host file is not visible.
	if rep.CanaryErrno != "ENOENT" {
		return fmt.Errorf("host canary was not hidden (errno %q)", rep.CanaryErrno)
	}

	// Masks.
	// Positive control: the unmasked sibling must be readable with the exact
	// content the host wrote, otherwise a refusal on the masked path could be a
	// general access failure rather than the mask.
	if exp.SiblingContent == "" || rep.SiblingContent != exp.SiblingContent {
		return fmt.Errorf("workspace positive control failed: the unmasked sibling file was not readable, so the mask result is not attributable")
	}
	// The masked path must be the /dev/null bind itself (character device 1:3).
	if !rep.MaskedIsDevNull {
		return fmt.Errorf("masked workspace file is not the /dev/null bind")
	}
	// A bind of /dev/null is mounted nodev, so opening it may be refused
	// (EACCES). Either way the host file content must be unreachable: it reads
	// as empty, or it cannot be opened at all.
	switch {
	case rep.MaskedFileSize == nil:
		return fmt.Errorf("proof does not report the masked workspace file")
	case *rep.MaskedFileSize == 0:
	case *rep.MaskedFileSize == -1 && (rep.MaskedFileErrno == "EACCES" || rep.MaskedFileErrno == "EPERM"):
	default:
		return fmt.Errorf("masked workspace file is readable inside the sandbox (length %d, errno %q)", *rep.MaskedFileSize, rep.MaskedFileErrno)
	}
	if rep.MaskedDirEntries == nil || *rep.MaskedDirEntries != 0 {
		return fmt.Errorf("masked workspace directory is not empty inside the sandbox")
	}

	// Resource limits: compare the observed values with the host's choice.
	for _, lim := range []struct {
		key  string
		want uint64
	}{
		{"as", exp.MemoryLimit},
		{"nproc", exp.ProcLimit},
		{"core", 0},
	} {
		got, ok := rep.Rlimits[lim.key]
		if !ok {
			return fmt.Errorf("proof does not report RLIMIT %s", lim.key)
		}
		if got.Cur != lim.want || got.Max != lim.want {
			return fmt.Errorf("RLIMIT %s is cur=%d max=%d, want %d", lim.key, got.Cur, got.Max, lim.want)
		}
	}

	// Environment: exactly the variables the host passed, nothing else.
	wantKeys := append([]string(nil), exp.EnvKeys...)
	gotKeys := append([]string(nil), rep.EnvKeys...)
	sort.Strings(wantKeys)
	sort.Strings(gotKeys)
	if strings.Join(wantKeys, "\x00") != strings.Join(gotKeys, "\x00") {
		return fmt.Errorf("sandbox environment keys %v differ from the profile %v", gotKeys, wantKeys)
	}
	return nil
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}
