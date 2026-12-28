//go:build linux

package tools

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// A waitable leader reserves its PID/PGID until after the group is killed.
// The mutex prevents cancellation or cleanup from signalling after reaping.
type mcpProcess struct {
	cmd        procCmd
	mu         sync.Mutex
	reaped     bool
	done       chan struct{}
	waitErr    error
	stopCancel func() bool
	// pipes are the parent-side stdio ends. closeAndWait closes them so a
	// caller that returns early cannot leak descriptors.
	pipes []*os.File
}

// mcpProcessStderrHook is a test-only seam. Production discards child stderr
// because it may contain sensitive data.
var mcpProcessStderrHook func() io.Writer

// execProc adapts a plain *exec.Cmd to procCmd. It is used only where no
// sandbox is involved (lifecycle unit tests); production MCP calls always pass
// a sandbox.Command.
type execProc struct{ *exec.Cmd }

func (e execProc) SetStdin(r io.Reader) error  { e.Cmd.Stdin = r; return nil }
func (e execProc) SetStdout(w io.Writer) error { e.Cmd.Stdout = w; return nil }
func (e execProc) SetStderr(w io.Writer) error { e.Cmd.Stderr = w; return nil }
func (e execProc) Process() *os.Process        { return e.Cmd.Process }
func (e execProc) Close() error                { return nil }
func (e execProc) SetProcessGroup() error {
	if e.Cmd.SysProcAttr == nil {
		e.Cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	e.Cmd.SysProcAttr.Setpgid = true
	return nil
}

// startMCPProcessWithCmd starts a caller-supplied command (for example one
// built by the sandbox backend) with the same bounded, killable stdio wiring.
func startMCPProcessWithCmd(ctx context.Context, cmd procCmd) (*mcpProcess, *os.File, *os.File, error) {
	// A command that is not started here is released here, on every path.
	started := false
	defer func() {
		if !started {
			_ = cmd.Close()
		}
	}()
	if err := cmd.SetProcessGroup(); err != nil {
		return nil, nil, nil, err
	}
	inR, inW, err := os.Pipe()
	if err != nil {
		return nil, nil, nil, err
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		inR.Close()
		inW.Close()
		return nil, nil, nil, err
	}
	closeAll := func() {
		inR.Close()
		inW.Close()
		outR.Close()
		outW.Close()
	}
	var stderr io.Writer
	if mcpProcessStderrHook != nil {
		stderr = mcpProcessStderrHook()
	}
	if err := errors.Join(cmd.SetStdin(inR), cmd.SetStdout(outW), cmd.SetStderr(stderr)); err != nil {
		closeAll()
		return nil, nil, nil, err
	}
	started = true // Start releases the command's descriptors whatever happens
	if err = cmd.Start(); err != nil {
		closeAll()
		return nil, nil, nil, fmt.Errorf("failed to start MCP guard: %w", err)
	}
	inR.Close()
	outW.Close()
	p := &mcpProcess{cmd: cmd, done: make(chan struct{}), pipes: []*os.File{inW, outR}}
	p.stopCancel = context.AfterFunc(ctx, p.terminate)
	go p.watch()
	return p, inW, outR, nil
}

func (p *mcpProcess) terminate() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.reaped {
		_ = syscall.Kill(-p.cmd.Process().Pid, syscall.SIGKILL)
	}
}
func (p *mcpProcess) watch() {
	var info unix.Siginfo
	var err error
	for {
		err = unix.Waitid(unix.P_PID, p.cmd.Process().Pid, &info, unix.WEXITED|unix.WNOWAIT, nil)
		if err != unix.EINTR {
			break
		}
	}
	// If waitid is unsupported or fails, fail closed by killing before Wait.
	p.mu.Lock()
	if err != nil {
		p.waitErr = fmt.Errorf("waiting for MCP guard: %w", err)
	}
	_ = syscall.Kill(-p.cmd.Process().Pid, syscall.SIGKILL)
	// No further signalling once reaping can begin. Wait is outside the lock,
	// so a stuck Wait cannot block the bounded shutdown path.
	p.reaped = true
	p.mu.Unlock()
	// An ExitError is expected (the group was just killed). Anything else, such
	// as a failed stderr copy or a lost child, is a real cleanup failure and
	// must reach the caller instead of being reported as a clean shutdown.
	waitErr := p.cmd.Wait()
	var exitErr *exec.ExitError
	if waitErr != nil && !errors.As(waitErr, &exitErr) {
		p.mu.Lock()
		p.waitErr = errors.Join(p.waitErr, fmt.Errorf("reaping MCP process: %w", waitErr))
		p.mu.Unlock()
	}
	close(p.done)
}
func (p *mcpProcess) closeAndWait() error {
	p.terminate()
	p.stopCancel()
	for _, f := range p.pipes {
		_ = f.Close() // idempotent: the caller may already have closed it
	}
	select {
	case <-p.done:
		p.mu.Lock()
		defer p.mu.Unlock()
		return p.waitErr
	case <-time.After(4 * time.Second):
		return fmt.Errorf("timed out waiting for MCP process cleanup")
	}
}
