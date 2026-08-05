//go:build darwin

package pane

import (
	"os"
	"strings"
	"testing"
	"unsafe"

	"golang.org/x/sys/unix"
)

func openTestTTY(t *testing.T) string {
	t.Helper()
	master, err := os.OpenFile("/dev/ptmx", os.O_RDWR, 0)
	if err != nil {
		t.Skipf("no pty available on this host: %v", err)
	}
	t.Cleanup(func() { _ = master.Close() })

	if err := unix.IoctlSetInt(int(master.Fd()), unix.TIOCPTYGRANT, 0); err != nil {
		t.Skipf("cannot grant pty: %v", err)
	}
	if err := unix.IoctlSetInt(int(master.Fd()), unix.TIOCPTYUNLK, 0); err != nil {
		t.Skipf("cannot unlock pty: %v", err)
	}

	var buf [128]byte
	if _, _, errno := unix.Syscall(unix.SYS_IOCTL, master.Fd(),
		uintptr(unix.TIOCPTYGNAME), uintptr(unsafe.Pointer(&buf[0]))); errno != 0 {
		t.Skipf("cannot name pty: %v", errno)
	}
	name := strings.TrimRight(string(buf[:]), "\x00")

	drainPTYMaster(t, master)
	return name
}
