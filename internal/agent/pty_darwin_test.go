//go:build darwin

package agent

import (
	"os"
	"strings"
	"unsafe"

	"golang.org/x/sys/unix"
)

func grantAndUnlockPTY(master *os.File) error {
	if err := unix.IoctlSetInt(int(master.Fd()), unix.TIOCPTYGRANT, 0); err != nil {
		return err
	}
	return unix.IoctlSetInt(int(master.Fd()), unix.TIOCPTYUNLK, 0)
}

func ptyReplicaName(master *os.File) (string, error) {
	var buf [128]byte
	if _, _, errno := unix.Syscall(unix.SYS_IOCTL, master.Fd(),
		uintptr(unix.TIOCPTYGNAME), uintptr(unsafe.Pointer(&buf[0]))); errno != 0 {
		return "", errno
	}
	return strings.TrimRight(string(buf[:]), "\x00"), nil
}
