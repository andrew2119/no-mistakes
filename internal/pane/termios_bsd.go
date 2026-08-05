//go:build dragonfly || freebsd || netbsd || openbsd

package pane

import "golang.org/x/sys/unix"

// termiosGetRequest is the ioctl that succeeds only on a real terminal. BSD
// derivatives spell it TIOCGETA.
const termiosGetRequest = unix.TIOCGETA
