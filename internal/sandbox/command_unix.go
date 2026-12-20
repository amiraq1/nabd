//go:build unix

package sandbox

import (
	"os"
	"syscall"
)

// SetProcessGroup puts the child in its own process group. Only valid before
// Start.
func (c *Command) SetProcessGroup() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.configurable(); err != nil {
		return err
	}
	if c.cmd.SysProcAttr == nil {
		c.cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	c.cmd.SysProcAttr.Setpgid = true
	return nil
}

// KillProcessGroupOnCancel puts the child in its own process group and kills
// the whole group when the command's context ends, so grandchildren cannot
// outlive a cancelled call. Only valid before Start.
func (c *Command) KillProcessGroupOnCancel() error {
	if err := c.SetProcessGroup(); err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	cmd := c.cmd
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return os.ErrProcessDone
		}
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if err == syscall.ESRCH {
			return os.ErrProcessDone
		}
		return err
	}
	return nil
}
