//go:build unix

package sandbox

import (
	"os"
	"syscall"
)

func (c *Command) setProcessGroupLocked() {
	if c.cmd.SysProcAttr == nil {
		c.cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	c.cmd.SysProcAttr.Setpgid = true
}

// SetProcessGroup puts the child in its own process group. Only valid before
// Start.
func (c *Command) SetProcessGroup() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.configurable(); err != nil {
		return err
	}
	c.setProcessGroupLocked()
	return nil
}

// KillProcessGroupOnCancel puts the child in its own process group and kills
// the whole group when the command's context ends, so grandchildren cannot
// outlive a cancelled call. Only valid before Start. Both settings are applied
// in one critical section: a concurrent Start sees either neither or both.
func (c *Command) KillProcessGroupOnCancel() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.configurable(); err != nil {
		return err
	}
	c.setProcessGroupLocked()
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
