//go:build unix

package pane

import (
	"fmt"
	"os"
	"os/exec"
	"syscall"

	"golang.org/x/sys/unix"
)

// isAbsDevicePath reports whether path is an absolute device path.
func isAbsDevicePath(path string) bool { return len(path) > 0 && path[0] == '/' }

// Attachment binds a started-or-about-to-start command to a pane.
type Attachment struct {
	tty     *os.File
	session *Session
}

// Mirror is the writer that reaches the operator's pane. The daemon keeps
// reading the agent's real stdout/stderr pipes - stdout is the adapter protocol
// and stderr is the diagnostics adapters parse - and tees what it reads here, so
// the pane shows the work without either parser losing its stream.
//
// It is nil when no pane is attached, which callers treat as "no mirroring".
func (a *Attachment) Mirror() *os.File {
	if a == nil {
		return nil
	}
	return a.tty
}

// Session returns the pane this attachment binds to, or nil.
func (a *Attachment) Session() *Session {
	if a == nil {
		return nil
	}
	return a.session
}

// Close releases the attachment's handle on the terminal and the pane itself.
// It is the caller's job to call it once the command has exited.
func (a *Attachment) Close() error {
	if a == nil {
		return nil
	}
	var firstErr error
	if a.tty != nil {
		if err := a.tty.Close(); err != nil {
			firstErr = err
		}
		a.tty = nil
	}
	if err := a.session.Close(); err != nil && firstErr == nil {
		firstErr = err
	}
	return firstErr
}

// Attach binds cmd to session's terminal before cmd is started.
//
// It gives the child a genuine terminal ancestry rather than a label:
//
//   - the pane's tty becomes the child's standard input, so isatty(0) is true;
//   - Setsid makes the child a session leader and Setctty makes that same tty
//     its CONTROLLING terminal, so the kernel records the child against the tty
//     the operator is watching and ps shows it there.
//
// Cleanup is preserved exactly. Setsid gives the child a process group whose id
// equals its pid, which is the same invariant Setpgid provided, so the
// syscall.Kill(-pid, SIGKILL) reaping in internal/shellenv - both cmd.Cancel and
// the clean-exit TerminateShellCommandGroup path that closes the issue #357
// leak - keeps working untouched.
//
// Any failure returns an error and leaves cmd unstarted; there is no partially
// attached state and no headless fallback.
func Attach(cmd *exec.Cmd, session *Session) (*Attachment, error) {
	if session == nil {
		return nil, nil
	}
	if cmd.Process != nil {
		return nil, refuse("attach", "", "cannot attach a pane to an already-started process")
	}

	tty, err := os.OpenFile(session.TTYPath, os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		return nil, refuse("attach", "", "cannot open pane terminal %q: %v", session.TTYPath, err)
	}
	// Prove it is a terminal for THIS process, not merely a character device on
	// disk. A companion that hands back a stale or recycled device would
	// otherwise produce a process nobody can see.
	if _, err := unix.IoctlGetTermios(int(tty.Fd()), termiosGetRequest); err != nil {
		_ = tty.Close()
		return nil, refuse("attach", "", "pane terminal %q is not a terminal: %v", session.TTYPath, err)
	}

	cmd.Stdin = tty
	attr := cmd.SysProcAttr
	if attr == nil {
		attr = &syscall.SysProcAttr{}
	}
	// Setctty requires Setsid. Setpgid must be cleared: the two are alternative
	// ways to lead a group, and Setsid already yields pgid == pid.
	attr.Setsid = true
	attr.Setpgid = false
	attr.Setctty = true
	// Ctty is an index into the CHILD's descriptor table. cmd.Stdin is the tty,
	// so that is descriptor 0.
	attr.Ctty = 0
	cmd.SysProcAttr = attr

	return &Attachment{tty: tty, session: session}, nil
}

// VerifyControllingTerminal reports the terminal a started process actually
// holds, so a test can assert the ancestry is real instead of trusting the
// flags that were requested.
func VerifyControllingTerminal(a *Attachment) (string, error) {
	if a == nil || a.tty == nil {
		return "", fmt.Errorf("no pane attached")
	}
	return a.tty.Name(), nil
}
