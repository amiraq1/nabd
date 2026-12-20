//go:build !unix

package sandbox

// SetProcessGroup is a no-op on platforms without POSIX process groups. No
// backend exists there, so no Command is ever created.
func (c *Command) SetProcessGroup() error { return ErrUnavailable }

// KillProcessGroupOnCancel is unavailable on platforms without a backend.
func (c *Command) KillProcessGroupOnCancel() error { return ErrUnavailable }
