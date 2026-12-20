package tools

import (
	"io"
	"os"
)

// procCmd is the part of a process command the MCP lifecycle needs. Both a
// sandbox.Command (production) and a plain exec.Cmd adapter (unit tests of the
// lifecycle itself) satisfy it. Close releases a command that was never
// started and is a no-op afterwards.
type procCmd interface {
	SetStdin(io.Reader) error
	SetStdout(io.Writer) error
	SetStderr(io.Writer) error
	SetProcessGroup() error
	Start() error
	Wait() error
	Process() *os.Process
	Close() error
}
