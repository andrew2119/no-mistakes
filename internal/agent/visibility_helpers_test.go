package agent

import (
	"context"
	"os/exec"
	"runtime"
	"testing"
)

// newSleepCommand builds a command that would run long enough to be observed if
// it were ever wrongly started, so "no process was left behind" is a meaningful
// assertion rather than a race against a fast exit.
func newSleepCommand(t *testing.T) *exec.Cmd {
	t.Helper()
	if runtime.GOOS == "windows" {
		return exec.CommandContext(context.Background(), "cmd", "/c", "timeout", "/t", "30")
	}
	return exec.CommandContext(context.Background(), "/bin/sh", "-c", "sleep 30")
}
