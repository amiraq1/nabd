//go:build linux && !android

package sandbox

import (
	"debug/elf"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"golang.org/x/sys/unix"
)

// ErrUntrusted marks a binary or directory that failed the trust policy. It is
// distinct from "not found" so that resolution never degrades from an
// untrusted candidate to a different search location.
var ErrUntrusted = errors.New("untrusted executable")

// trustPolicy states which owners are acceptable for a binary and for every
// directory on its path. Group/other write permission is never acceptable
// (except the sticky-directory case described in openTrusted).
type trustPolicy struct {
	uids map[uint32]bool
}

func newTrustPolicy(uids ...uint32) trustPolicy {
	m := make(map[uint32]bool, len(uids))
	for _, u := range uids {
		m[u] = true
	}
	return trustPolicy{uids: m}
}

// rootOnlyPolicy is the production policy for Bubblewrap: a system install
// owned by root. Anything else (a user-writable prefix, a Nix profile owned by
// the user, a Termux prefix) is rejected rather than trusted.
func rootOnlyPolicy() trustPolicy { return newTrustPolicy(0) }

// helperPolicy is the production policy for nabd-limit and nabd-sandbox-probe.
// They live next to the agent, which is installed either system-wide (root) or
// per user. The effective user is accepted because it already owns the agent
// itself, so a same-user attacker gains nothing new. The sandboxed child runs
// inside a mount namespace and never has these paths writable.
func helperPolicy() trustPolicy { return newTrustPolicy(0, uint32(os.Geteuid())) }

// fileID is the identity of an opened file, captured from fstat on the
// descriptor itself.
type fileID struct {
	dev, ino uint64
	mode     uint32
	uid      uint32
	size     int64
	mtimeNs  int64
	ctimeNs  int64
}

func idFromStat(st *unix.Stat_t) fileID {
	return fileID{
		dev: uint64(st.Dev), ino: uint64(st.Ino), mode: uint32(st.Mode), uid: st.Uid,
		size: st.Size, mtimeNs: st.Mtim.Nano(), ctimeNs: st.Ctim.Nano(),
	}
}

// trustedFile is an executable that passed the trust policy. The descriptor is
// the object that was verified; it is also the object that gets executed.
type trustedFile struct {
	f    *os.File
	path string // canonical path used for verification (diagnostics + replacement check)
	id   fileID
	// systemOwned is true when the file and every directory on its path are
	// owned by root (TRUSTED_SYSTEM_INSTALL). When false the install is
	// protected only against principals other than its owning user.
	systemOwned bool
}

func (t *trustedFile) close() error {
	if t == nil || t.f == nil {
		return nil
	}
	return t.f.Close()
}

// stillSame re-reads fstat on the held descriptor. A change in size, mtime,
// ctime, mode or owner means the verified file was altered in place.
func (t *trustedFile) stillSame() error {
	var st unix.Stat_t
	if err := unix.Fstat(int(t.f.Fd()), &st); err != nil {
		return fmt.Errorf("fstat verified executable: %w", err)
	}
	if idFromStat(&st) != t.id {
		return fmt.Errorf("%w: verified executable %s was modified after verification", ErrUntrusted, t.path)
	}
	return nil
}

// pathStillBound reports whether the verified path still names the verified
// file. It is advisory: execution always uses the descriptor.
func (t *trustedFile) pathStillBound() error {
	var st unix.Stat_t
	if err := unix.Lstat(t.path, &st); err != nil {
		return fmt.Errorf("%w: verified executable path %s no longer resolves: %v", ErrUntrusted, t.path, err)
	}
	if uint64(st.Dev) != t.id.dev || uint64(st.Ino) != t.id.ino {
		return fmt.Errorf("%w: %s was replaced after it was verified", ErrUntrusted, t.path)
	}
	return nil
}

func untrusted(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrUntrusted, fmt.Sprintf(format, args...))
}

// checkDir applies the policy to one directory fstat result.
func (p trustPolicy) checkDir(path string, st *unix.Stat_t) error {
	if st.Mode&unix.S_IFMT != unix.S_IFDIR {
		return untrusted("%s is not a directory", path)
	}
	if !p.uids[st.Uid] {
		return untrusted("directory %s is owned by uid %d, which is not trusted", path, st.Uid)
	}
	if st.Mode&0o022 != 0 {
		// A group/other-writable directory is only acceptable when it is a
		// sticky directory (like /tmp): other users cannot rename or replace
		// entries they do not own, and the next path component is verified to
		// be owned by a trusted uid.
		if st.Mode&unix.S_ISVTX == 0 {
			return untrusted("directory %s is writable by group or others (mode %04o)", path, st.Mode&0o7777)
		}
	}
	return nil
}

func (p trustPolicy) checkFile(path string, st *unix.Stat_t) error {
	if st.Mode&unix.S_IFMT != unix.S_IFREG {
		return untrusted("%s is not a regular file", path)
	}
	if !p.uids[st.Uid] {
		return untrusted("%s is owned by uid %d, which is not trusted", path, st.Uid)
	}
	if st.Mode&0o022 != 0 {
		return untrusted("%s is writable by group or others (mode %04o)", path, st.Mode&0o7777)
	}
	if st.Mode&0o111 == 0 {
		return untrusted("%s is not executable", path)
	}
	if st.Mode&unix.S_ISGID != 0 {
		return untrusted("%s has the setgid bit", path)
	}
	// A set-uid binary is legitimate for Bubblewrap on some distributions, but
	// only when root owns it.
	if st.Mode&unix.S_ISUID != 0 && st.Uid != 0 {
		return untrusted("%s is set-uid but not owned by root", path)
	}
	return nil
}

var elfMachines = map[string]elf.Machine{
	"amd64":   elf.EM_X86_64,
	"arm64":   elf.EM_AARCH64,
	"386":     elf.EM_386,
	"arm":     elf.EM_ARM,
	"riscv64": elf.EM_RISCV,
	"ppc64le": elf.EM_PPC64,
	"s390x":   elf.EM_S390,
}

// checkELF verifies, through the open descriptor, that the file is an ELF
// executable (or PIE) for this architecture.
func checkELF(f *os.File, path string) error {
	ef, err := elf.NewFile(f)
	if err != nil {
		return untrusted("%s is not an ELF executable: %v", path, err)
	}
	if ef.Type != elf.ET_EXEC && ef.Type != elf.ET_DYN {
		return untrusted("%s is an ELF file but not an executable (type %v)", path, ef.Type)
	}
	if want, ok := elfMachines[runtime.GOARCH]; ok && ef.Machine != want {
		return untrusted("%s is built for %v, not %v", path, ef.Machine, want)
	}
	return nil
}

// openTrusted opens the absolute, clean path component by component from "/",
// never following a symlink, and verifies every directory and the final file
// with fstat on the opened descriptors. The returned descriptor is the
// verified object. There is no moment at which a path is re-resolved after
// verification, so a rename or symlink swap cannot redirect the check.
func openTrusted(path string, pol trustPolicy) (*trustedFile, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || path == "/" {
		return nil, fmt.Errorf("%w: %q is not an absolute clean path", ErrUntrusted, path)
	}
	parts := strings.Split(strings.TrimPrefix(path, "/"), "/")

	dirfd, err := unix.Open("/", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, fmt.Errorf("open /: %w", err)
	}
	closeDir := func() { _ = unix.Close(dirfd) }

	var st unix.Stat_t
	if err := unix.Fstat(dirfd, &st); err != nil {
		closeDir()
		return nil, err
	}
	if err := pol.checkDir("/", &st); err != nil {
		closeDir()
		return nil, err
	}

	systemOwned := st.Uid == 0
	cur := ""
	for i, name := range parts {
		last := i == len(parts)-1
		cur += "/" + name
		flags := unix.O_RDONLY | unix.O_NOFOLLOW | unix.O_CLOEXEC
		if !last {
			flags |= unix.O_DIRECTORY
		} else {
			flags |= unix.O_NONBLOCK
		}
		fd, err := unix.Openat(dirfd, name, flags, 0)
		if err != nil {
			closeDir()
			switch {
			case errors.Is(err, unix.ELOOP):
				return nil, untrusted("path component %s is a symlink", cur)
			case errors.Is(err, unix.ENOTDIR) && !last:
				return nil, untrusted("path component %s is not a directory or is a symlink", cur)
			case errors.Is(err, unix.ENOENT):
				return nil, &fs.PathError{Op: "open", Path: cur, Err: fs.ErrNotExist}
			}
			return nil, fmt.Errorf("open %s: %w", cur, err)
		}
		closeDir()
		dirfd = fd
		if err := unix.Fstat(fd, &st); err != nil {
			closeDir()
			return nil, err
		}
		if st.Uid != 0 {
			systemOwned = false
		}
		if last {
			if err := pol.checkFile(cur, &st); err != nil {
				closeDir()
				return nil, err
			}
			break
		}
		if err := pol.checkDir(cur, &st); err != nil {
			closeDir()
			return nil, err
		}
	}

	// O_NONBLOCK was only to avoid blocking on a FIFO while checking the type.
	// Clear it so the descriptor is a plain blocking file: os.NewFile then does
	// not register it with the runtime poller and Fd() never changes its mode.
	if err := unix.SetNonblock(dirfd, false); err != nil {
		closeDir()
		return nil, err
	}
	f := os.NewFile(uintptr(dirfd), path)
	if f == nil {
		closeDir()
		return nil, fmt.Errorf("wrap descriptor for %s", path)
	}
	if err := checkELF(f, path); err != nil {
		_ = f.Close()
		return nil, err
	}
	// Re-stat after the ELF read: identity is captured from the same fd.
	if err := unix.Fstat(int(f.Fd()), &st); err != nil {
		_ = f.Close()
		return nil, err
	}
	if err := pol.checkFile(path, &st); err != nil {
		_ = f.Close()
		return nil, err
	}
	return &trustedFile{f: f, path: path, id: idFromStat(&st), systemOwned: systemOwned}, nil
}

// canonicalDir resolves symlinks in the directory part of path only. The final
// element is never resolved here: openTrusted refuses it if it is a symlink.
func canonicalDir(path string) (string, error) {
	if !filepath.IsAbs(path) {
		return "", fmt.Errorf("%w: %q is not absolute", ErrUntrusted, path)
	}
	path = filepath.Clean(path)
	dir, err := filepath.EvalSymlinks(filepath.Dir(path))
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, filepath.Base(path)), nil
}

// pathWithin reports whether child is equal to or below parent, after both are
// made canonical.
func pathWithin(child, parent string) bool {
	rel, err := filepath.Rel(parent, child)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

// defaultBwrapCandidates are the system install locations. They are resolved
// without consulting PATH. /bin is usually a symlink to /usr/bin; the
// canonical location is what gets verified and executed.
var defaultBwrapCandidates = []string{"/usr/bin/bwrap", "/bin/bwrap"}

// bwrapPathEnv is an explicit administrative selection. It receives no extra
// trust: the selected file must pass exactly the same policy.
const bwrapPathEnv = "NABD_BWRAP_PATH"

// resolveBwrap selects and opens Bubblewrap. A candidate that exists but fails
// the policy is a hard failure: there is no fallback to another location and
// never a PATH search.
func resolveBwrap(getenv func(string) string, candidates []string, pol trustPolicy) (*trustedFile, error) {
	if explicit := getenv(bwrapPathEnv); explicit != "" {
		candidates = []string{explicit}
	}
	var missing []string
	for _, c := range candidates {
		if !filepath.IsAbs(c) {
			return nil, untrusted("bubblewrap path %q is not absolute", c)
		}
		canon, err := canonicalDir(c)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				missing = append(missing, c)
				continue
			}
			return nil, fmt.Errorf("resolve bubblewrap %s: %w", c, err)
		}
		// The candidate itself may be a symlink to the real binary (some
		// distributions). Resolve it once, then verify the canonical target
		// with no-follow semantics.
		if target, lerr := filepath.EvalSymlinks(canon); lerr == nil {
			canon = target
		}
		tf, err := openTrusted(canon, pol)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) && !errors.Is(err, ErrUntrusted) {
				missing = append(missing, c)
				continue
			}
			return nil, fmt.Errorf("bubblewrap candidate %s: %w", c, err)
		}
		return tf, nil
	}
	return nil, fmt.Errorf("bubblewrap not found in trusted locations %v", missing)
}
