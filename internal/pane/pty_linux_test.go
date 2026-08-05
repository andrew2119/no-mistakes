//go:build linux

package pane

import (
	"fmt"
	"os"
	"testing"

	"golang.org/x/sys/unix"
)

func openTestTTY(t *testing.T) string {
	t.Helper()
	master, err := os.OpenFile("/dev/ptmx", os.O_RDWR, 0)
	if err != nil {
		t.Skipf("no pty available on this host: %v", err)
	}
	t.Cleanup(func() { _ = master.Close() })

	// devpts grants permissions on open; only the lock has to be cleared.
	if err := unix.IoctlSetPointerInt(int(master.Fd()), unix.TIOCSPTLCK, 0); err != nil {
		t.Skipf("cannot unlock pty: %v", err)
	}
	n, err := unix.IoctlGetInt(int(master.Fd()), unix.TIOCGPTN)
	if err != nil {
		t.Skipf("cannot name pty: %v", err)
	}

	drainPTYMaster(t, master)
	return fmt.Sprintf("/dev/pts/%d", n)
}
