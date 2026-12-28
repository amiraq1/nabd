package sandbox

import (
	"bytes"
	"errors"
	"io"
	"os"
	"os/exec"
	"sync"
)

// ErrCommandClosed is returned by a Command that was closed before Start.
var ErrCommandClosed = errors.New("sandbox command is closed")

var errCommandStarted = errors.New("sandbox command already started")

// Command is a sandboxed process prepared by Backend.Wrap.
//
// Ownership: a Command owns private duplicates of every descriptor its child
// inherits (the verified bubblewrap, the limiter and the target). The backend
// keeps its own copies, so Backend.Close never invalidates a Command, and a
// Command never closes a descriptor the backend or another Command uses.
//
// Lifecycle:
//
//	created --Start--> started (owned descriptors released when Start returns)
//	created --Close--> closed  (owned descriptors released; Start fails)
//
// The owned descriptors are released exactly once, under the Command's mutex,
// either when Start returns (the child has its own copies after a successful
// exec, and there is no child after a failed one) or by Close. Cancelling the
// context never closes a descriptor, so nothing can race with Start.
//
// The underlying *exec.Cmd is never exposed: every Start goes through this
// type. Callers must call Close on a Command they do not start; calling Close
// after Start is a harmless no-op.
type Command struct {
	mu         sync.Mutex
	cmd        *exec.Cmd
	owned      []*os.File
	attempted  bool // Start was called; a second Start is refused
	started    bool // a process was actually started
	waitCalled bool // Wait was called; exec.Cmd.Wait supports one caller
	closed     bool
	releaseErr error
}

// closeOwnedFile closes one owned descriptor. It is a variable only so tests
// can inject a close failure.
var closeOwnedFile = (*os.File).Close

func newCommand(cmd *exec.Cmd, owned []*os.File) *Command {
	return &Command{cmd: cmd, owned: owned}
}

// releaseLocked closes the owned descriptors. Callers hold c.mu.
func (c *Command) releaseLocked() error {
	var errs []error
	for _, f := range c.owned {
		if err := closeOwnedFile(f); err != nil {
			errs = append(errs, err)
		}
	}
	c.owned = nil
	return errors.Join(errs...)
}

func (c *Command) configurable() error {
	if c.closed {
		return ErrCommandClosed
	}
	if c.attempted {
		return errCommandStarted
	}
	return nil
}

// SetStdin sets the child's standard input. Only valid before Start.
func (c *Command) SetStdin(r io.Reader) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.configurable(); err != nil {
		return err
	}
	c.cmd.Stdin = r
	return nil
}

// SetStdout sets the child's standard output. Only valid before Start.
func (c *Command) SetStdout(w io.Writer) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.configurable(); err != nil {
		return err
	}
	c.cmd.Stdout = w
	return nil
}

// SetStderr sets the child's standard error. Only valid before Start.
func (c *Command) SetStderr(w io.Writer) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.configurable(); err != nil {
		return err
	}
	c.cmd.Stderr = w
	return nil
}

// Start starts the process. It may be called once. The owned descriptors are
// released before Start returns, whatever the outcome.
//
// Contract: Start returns a non-nil error if and only if no process was
// started. A failure to release a parent-side descriptor after a successful
// start is not reported here (the process is running and the caller must
// Wait for it); it is kept for ReleaseErr. On Linux close(2) frees the
// descriptor even when it reports an error, so nothing stays allocated.
func (c *Command) Start() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.configurable(); err != nil {
		return err
	}
	c.attempted = true
	startErr := c.cmd.Start()
	// os/exec returns from a successful Start only after the child has
	// exec'd with its own copies of ExtraFiles; after a failed Start there is
	// no child. Either way the parent copies are no longer needed.
	relErr := c.releaseLocked()
	if startErr != nil {
		return errors.Join(startErr, relErr)
	}
	c.started = true
	c.releaseErr = relErr
	return nil
}

// ReleaseErr reports a failure to release parent-side descriptors after a
// successful Start. It is diagnostic only.
func (c *Command) ReleaseErr() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.releaseErr
}

// ErrNotStarted is returned by Wait when no process was started, including
// after a failed Start.
var ErrNotStarted = errors.New("sandbox command was not started")

// ErrWaitCalled is returned by a second Wait. exec.Cmd.Wait supports exactly
// one caller; a second, possibly concurrent, call would race on its state.
var ErrWaitCalled = errors.New("sandbox command: Wait already called")

// Wait waits for a started process to exit. It may be called once, and only
// after a successful Start.
func (c *Command) Wait() error {
	c.mu.Lock()
	if !c.started {
		c.mu.Unlock()
		return ErrNotStarted
	}
	if c.waitCalled {
		c.mu.Unlock()
		return ErrWaitCalled
	}
	c.waitCalled = true
	c.mu.Unlock()
	return c.cmd.Wait()
}

// Run starts the process and waits for it.
func (c *Command) Run() error {
	if err := c.Start(); err != nil {
		return err
	}
	return c.Wait()
}

// Output runs the process and returns its standard output.
func (c *Command) Output() ([]byte, error) {
	var out bytes.Buffer
	c.mu.Lock()
	if err := c.configurable(); err != nil {
		c.mu.Unlock()
		return nil, err
	}
	if c.cmd.Stdout != nil {
		c.mu.Unlock()
		return nil, errors.New("sandbox command: Stdout already set")
	}
	c.cmd.Stdout = &out
	c.mu.Unlock()
	err := c.Run()
	return out.Bytes(), err
}

// CombinedOutput runs the process and returns standard output and error.
func (c *Command) CombinedOutput() ([]byte, error) {
	var out bytes.Buffer
	c.mu.Lock()
	if err := c.configurable(); err != nil {
		c.mu.Unlock()
		return nil, err
	}
	if c.cmd.Stdout != nil || c.cmd.Stderr != nil {
		c.mu.Unlock()
		return nil, errors.New("sandbox command: Stdout or Stderr already set")
	}
	c.cmd.Stdout = &out
	c.cmd.Stderr = &out
	c.mu.Unlock()
	err := c.Run()
	return out.Bytes(), err
}

// Process returns the started process, or nil before Start.
func (c *Command) Process() *os.Process {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.cmd.Process
}

// Args returns a copy of the command line (for diagnostics).
func (c *Command) Args() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.cmd.Args...)
}

// Close releases the descriptors of a Command that was never started. It is
// idempotent and does not signal a started process.
func (c *Command) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return nil
	}
	c.closed = true
	return c.releaseLocked()
}

// ownedCount reports how many descriptors the Command still owns (tests).
func (c *Command) ownedCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.owned)
}
