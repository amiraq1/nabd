//go:build !linux

package tools

import (
	"context"
	"fmt"
	"os"
)

type mcpProcess struct{}

func startMCPProcessWithCmd(_ context.Context, cmd procCmd) (*mcpProcess, *os.File, *os.File, error) {
	_ = cmd.Close()
	return nil, nil, nil, fmt.Errorf("MCP process isolation unsupported on this platform")
}
func (*mcpProcess) terminate()          {}
func (*mcpProcess) closeAndWait() error { return nil }
