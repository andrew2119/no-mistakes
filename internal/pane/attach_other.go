//go:build !unix

package pane

import (
	"os"
	"os/exec"
	"path/filepath"
)

// isAbsDevicePath reports whether path is an absolute device path.
func isAbsDevicePath(path string) bool { return filepath.IsAbs(path) }

// Attachment is the non-unix stand-in. It is never constructed: Attach always
// refuses, so the type exists only to keep call sites platform-neutral.
type Attachment struct{}

// Mirror always returns nil: no pane can be attached on this platform.
func (a *Attachment) Mirror() *os.File { return nil }

// Session always returns nil: no pane can be attached on this platform.
func (a *Attachment) Session() *Session { return nil }

// Close is a no-op: nothing was ever attached.
func (a *Attachment) Close() error { return nil }

// Attach refuses on platforms without a controlling-terminal primitive.
//
// Windows is the case that matters. The daemon there runs console-less by
// design (DETACHED_PROCESS, plus internal/winproc suppressing a console per
// child for issue #287), and Windows has no equivalent of Setsid+Setctty that
// would give a child a controlling terminal owned by another process. Rather
// than start the agent anyway and call an invisible child "visible", the phase
// is refused - which is the whole point of a fail-closed contract.
func Attach(cmd *exec.Cmd, session *Session) (*Attachment, error) {
	if session == nil {
		return nil, nil
	}
	return nil, refuse("attach", "",
		"this platform has no controlling-terminal primitive, so a phase agent cannot be given "+
			"real pane ancestry here")
}

// VerifyControllingTerminal always fails: nothing can be attached.
func VerifyControllingTerminal(a *Attachment) (string, error) {
	return "", refuse("attach", "", "this platform cannot attach a controlling terminal")
}
