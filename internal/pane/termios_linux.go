//go:build linux

package pane

import "golang.org/x/sys/unix"

// termiosGetRequest is the ioctl that succeeds only on a real terminal. Linux
// spells it TCGETS.
const termiosGetRequest = unix.TCGETS
