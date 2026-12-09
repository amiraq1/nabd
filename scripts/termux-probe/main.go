//go:build linux

// termux-probe checks, on a real Android/Termux device (or any Linux host),
// the filesystem and syscall behavior that Nabd's audit, shadow, memory and
// key-file code depend on. Each risky syscall runs in a child process so an
// Android seccomp SIGSYS kill (which cannot be recovered in-process) is
// reported as a result instead of ending the probe.
//
//	go run ./scripts/termux-probe [dir]
//
// The exit status is non-zero when any check fails or is killed.
package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"

	"golang.org/x/sys/unix"
)

type check struct {
	name string
	run  func(dir string) error
}

var checks = []check{
	{"mkdir-0700-and-file-0600-modes", modes},
	{"renameat2-RENAME_NOREPLACE", renameNoReplace},
	{"rename-over-existing-file", renameOver},
	{"openat2-RESOLVE_NO_SYMLINKS", openat2NoSymlinks},
	{"O_NOFOLLOW-rejects-symlink", noFollow},
	{"flock-exclusive-nonblocking", flockExclusive},
	{"fcntl-OFD-lock", ofdLock},
	{"fsync-file", fsyncFile},
	{"fsync-directory", fsyncDir},
	{"hard-link-count", hardLink},
	{"fifo-create-and-nonblock-open", fifo},
}

func main() {
	if len(os.Args) >= 3 && os.Args[1] == "-child" {
		dir := os.Args[3]
		for _, c := range checks {
			if c.name == os.Args[2] {
				if err := c.run(dir); err != nil {
					fmt.Fprintln(os.Stderr, err)
					os.Exit(3)
				}
				return
			}
		}
		os.Exit(4)
	}
	base := os.TempDir()
	if len(os.Args) > 1 {
		base = os.Args[1]
	}
	dir, err := os.MkdirTemp(base, "nabd-probe-")
	if err != nil {
		fmt.Println("FAIL cannot create probe directory:", err)
		os.Exit(1)
	}
	defer os.RemoveAll(dir)

	var st unix.Statfs_t
	if err := unix.Statfs(dir, &st); err == nil {
		fmt.Printf("INFO dir=%s fstype_magic=0x%x\n", dir, uint64(st.Type))
	}
	var u unix.Utsname
	if err := unix.Uname(&u); err == nil {
		fmt.Printf("INFO kernel=%s arch=%s\n", unix.ByteSliceToString(u.Release[:]), unix.ByteSliceToString(u.Machine[:]))
	}
	failed := 0
	for _, c := range checks {
		sub, _ := os.MkdirTemp(dir, "c-")
		cmd := exec.Command(os.Args[0], "-child", c.name, sub)
		out, err := cmd.CombinedOutput()
		switch {
		case err == nil:
			fmt.Printf("PASS %s\n", c.name)
		default:
			status := ""
			if ee, ok := err.(*exec.ExitError); ok {
				if ws, ok := ee.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
					status = fmt.Sprintf(" KILLED by signal %v (SIGSYS means the Android seccomp policy blocks this syscall)", ws.Signal())
				}
			}
			fmt.Printf("FAIL %s:%s %s\n", c.name, status, string(out))
			failed++
		}
	}
	if failed > 0 {
		os.Exit(1)
	}
}

func modes(dir string) error {
	d := filepath.Join(dir, "d")
	if err := os.Mkdir(d, 0o700); err != nil {
		return err
	}
	f := filepath.Join(d, "f")
	if err := os.WriteFile(f, []byte("x"), 0o600); err != nil {
		return err
	}
	if err := os.Chmod(f, 0o600); err != nil {
		return err
	}
	fi, err := os.Stat(f)
	if err != nil {
		return err
	}
	if fi.Mode().Perm() != 0o600 {
		return fmt.Errorf("file mode is %v, want 0600 (filesystem may not support POSIX modes)", fi.Mode().Perm())
	}
	di, _ := os.Stat(d)
	if di.Mode().Perm() != 0o700 {
		return fmt.Errorf("directory mode is %v, want 0700", di.Mode().Perm())
	}
	return nil
}

func renameNoReplace(dir string) error {
	a, b := filepath.Join(dir, "a"), filepath.Join(dir, "b")
	_ = os.WriteFile(a, []byte("a"), 0o600)
	_ = os.WriteFile(b, []byte("b"), 0o600)
	err := unix.Renameat2(unix.AT_FDCWD, a, unix.AT_FDCWD, b, unix.RENAME_NOREPLACE)
	if err == nil {
		return fmt.Errorf("RENAME_NOREPLACE overwrote an existing file")
	}
	if err == unix.EEXIST {
		return nil
	}
	if err == unix.ENOSYS || err == unix.EINVAL || err == unix.ENOTSUP {
		fmt.Println("note: renameat2 unsupported here; Nabd falls back to Lstat+Rename:", err)
		return nil
	}
	return err
}

func renameOver(dir string) error {
	a, b := filepath.Join(dir, "a"), filepath.Join(dir, "b")
	_ = os.WriteFile(a, []byte("new"), 0o600)
	_ = os.WriteFile(b, []byte("old"), 0o600)
	if err := os.Rename(a, b); err != nil {
		return err
	}
	got, err := os.ReadFile(b)
	if err != nil || string(got) != "new" {
		return fmt.Errorf("rename did not replace the target: %q %v", got, err)
	}
	return nil
}

func openat2NoSymlinks(dir string) error {
	target := filepath.Join(dir, "t")
	_ = os.WriteFile(target, []byte("x"), 0o600)
	link := filepath.Join(dir, "l")
	_ = os.Symlink(target, link)
	how := unix.OpenHow{Flags: unix.O_RDONLY, Resolve: unix.RESOLVE_NO_SYMLINKS}
	fd, err := unix.Openat2(unix.AT_FDCWD, link, &how)
	if err == nil {
		unix.Close(fd)
		return fmt.Errorf("openat2 followed a symlink despite RESOLVE_NO_SYMLINKS")
	}
	if err == unix.ENOSYS {
		fmt.Println("note: openat2 unavailable (kernel older than 5.6)")
		return nil
	}
	return nil
}

func noFollow(dir string) error {
	target := filepath.Join(dir, "t")
	_ = os.WriteFile(target, []byte("x"), 0o600)
	link := filepath.Join(dir, "l")
	if err := os.Symlink(target, link); err != nil {
		fmt.Println("note: symlinks unsupported on this filesystem:", err)
		return nil
	}
	fd, err := unix.Open(link, unix.O_RDONLY|unix.O_NOFOLLOW, 0)
	if err == nil {
		unix.Close(fd)
		return fmt.Errorf("O_NOFOLLOW opened a symlink")
	}
	return nil
}

func flockExclusive(dir string) error {
	p := filepath.Join(dir, "lock")
	f1, err := os.OpenFile(p, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer f1.Close()
	f2, err := os.OpenFile(p, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	defer f2.Close()
	if err := unix.Flock(int(f1.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		return err
	}
	if err := unix.Flock(int(f2.Fd()), unix.LOCK_EX|unix.LOCK_NB); err == nil {
		return fmt.Errorf("second exclusive flock succeeded: locking is not enforced on this filesystem")
	}
	return nil
}

func ofdLock(dir string) error {
	p := filepath.Join(dir, "ofd")
	f, err := os.OpenFile(p, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	lk := unix.Flock_t{Type: unix.F_WRLCK, Whence: 0, Start: 0, Len: 0}
	if err := unix.FcntlFlock(f.Fd(), unix.F_OFD_SETLK, &lk); err != nil {
		if err == unix.EINVAL || err == unix.ENOSYS {
			fmt.Println("note: OFD locks unsupported:", err)
			return nil
		}
		return err
	}
	return nil
}

func fsyncFile(dir string) error {
	f, err := os.Create(filepath.Join(dir, "s"))
	if err != nil {
		return err
	}
	defer f.Close()
	_, _ = f.WriteString("x")
	return f.Sync()
}

func fsyncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	if err := d.Sync(); err != nil {
		fmt.Println("note: directory fsync unsupported (Nabd reports this in /status):", err)
	}
	return nil
}

func hardLink(dir string) error {
	a, b := filepath.Join(dir, "a"), filepath.Join(dir, "b")
	_ = os.WriteFile(a, []byte("x"), 0o600)
	if err := os.Link(a, b); err != nil {
		fmt.Println("note: hard links unsupported on this filesystem:", err)
		return nil
	}
	var st unix.Stat_t
	if err := unix.Stat(a, &st); err != nil {
		return err
	}
	if st.Nlink != 2 {
		return fmt.Errorf("st_nlink is %d after a hard link, want 2: the hard-link check would be blind", st.Nlink)
	}
	return nil
}

func fifo(dir string) error {
	p := filepath.Join(dir, "fifo")
	if err := unix.Mkfifo(p, 0o600); err != nil {
		fmt.Println("note: mkfifo unsupported:", err)
		return nil
	}
	fd, err := unix.Open(p, unix.O_RDONLY|unix.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	return unix.Close(fd)
}
