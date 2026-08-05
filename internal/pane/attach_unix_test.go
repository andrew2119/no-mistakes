//go:build unix

package pane

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// openTestTTY allocates a real pty and returns the replica's path, standing in
// for the terminal a companion's pane would display. It lives in the per-OS
// files beside this one, because allocating a pty is the one genuinely
// platform-specific step.

// The core claim of this contract: the launched process really is attached to
// the OPERATOR'S terminal, not merely labelled as visible.
//
// Three facts together establish it, and each is read from the child's own
// kernel state rather than from anything the parent asserted:
//
//  1. the child is started with Setsid, so it begins with NO controlling
//     terminal and can only have one it actively acquired;
//  2. it can nevertheless open /dev/tty, which resolves to a process's own
//     controlling terminal and fails outright when there is none;
//  3. the device on its descriptor 0 - the only terminal it was ever given, and
//     the one named in the Setctty request - is the pane's device.
//
// TestUnattachedChildHasNoControllingTerminal is the negative control for (1)
// and (2): the same launch without a pane cannot open /dev/tty at all.
//
// The window size is deliberately NOT read back through the child's /dev/tty.
// On macOS that indirection does not forward terminal ioctls to the underlying
// pty (it answers 0x0), so an assertion built on it would fail on a correct
// attachment - a false negative, not a real check.
func TestAttachGivesTheChildTheOperatorsControllingTerminal(t *testing.T) {
	tty := openTestTTY(t)

	var paneStat unix.Stat_t
	if err := unix.Stat(tty, &paneStat); err != nil {
		t.Fatalf("stat the pane terminal: %v", err)
	}

	cmd := exec.Command(os.Args[0], "-test.run=^TestControllingTerminalHelper$")
	cmd.Env = append(os.Environ(), "NM_PANE_TTY_HELPER=1")

	attachment, err := Attach(cmd, NewSession("%1", tty, nil))
	if err != nil {
		t.Fatalf("Attach: %v", err)
	}
	t.Cleanup(func() { _ = attachment.Close() })

	if !cmd.SysProcAttr.Setsid {
		t.Fatal("the child must start with no controlling terminal (Setsid), or fact (1) does not hold")
	}

	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("helper failed: %v (%s)", err, out)
	}
	report := strings.TrimSpace(string(out))

	if !strings.HasPrefix(report, "has-controlling-terminal") {
		t.Fatalf("the attached child holds no controlling terminal: %q", report)
	}
	wantDevice := fmt.Sprintf("terminal-rdev=%d", paneStat.Rdev)
	if !strings.Contains(report, wantDevice) {
		t.Fatalf("the child's terminal is %q, want %q (the operator's pane %s)", report, wantDevice, tty)
	}
}

// TestControllingTerminalHelper runs as a child and reports whether it holds a
// controlling terminal, plus the device behind the terminal it was given.
func TestControllingTerminalHelper(t *testing.T) {
	if os.Getenv("NM_PANE_TTY_HELPER") != "1" {
		t.Skip("helper process only")
	}
	ctty, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
	if err != nil {
		fmt.Fprintf(os.Stdout, "no-controlling-terminal: %v\n", err)
		os.Exit(0)
	}
	_ = ctty.Close()

	var st unix.Stat_t
	if err := unix.Fstat(0, &st); err != nil {
		fmt.Fprintf(os.Stdout, "has-controlling-terminal fstat-failed=%v\n", err)
		os.Exit(0)
	}
	fmt.Fprintf(os.Stdout, "has-controlling-terminal terminal-rdev=%d\n", st.Rdev)
	os.Exit(0)
}

// Cleanup must be unchanged by visibility. Setsid gives pgid == pid, which is
// the same invariant Setpgid provided, so the internal/shellenv reaping that
// closes the issue #357 leak still addresses the whole tree.
func TestAttachKeepsTheChildReapableAsItsOwnProcessGroup(t *testing.T) {
	tty := openTestTTY(t)
	cmd := exec.Command("/bin/sh", "-c", "sleep 30")

	attachment, err := Attach(cmd, NewSession("%1", tty, nil))
	if err != nil {
		t.Fatalf("Attach: %v", err)
	}
	t.Cleanup(func() { _ = attachment.Close() })

	if !cmd.SysProcAttr.Setsid {
		t.Error("Setsid must be set: Setctty requires it, and it is what yields pgid == pid")
	}
	if cmd.SysProcAttr.Setpgid {
		t.Error("Setpgid must be cleared: Setsid already leads the group, and both together are contradictory")
	}
	if !cmd.SysProcAttr.Setctty {
		t.Error("Setctty must be set, or the terminal is not the child's CONTROLLING terminal")
	}
	if cmd.SysProcAttr.Ctty != 0 {
		t.Errorf("Ctty = %d, want 0 (cmd.Stdin is the pane terminal)", cmd.SysProcAttr.Ctty)
	}

	if err := cmd.Start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	t.Cleanup(func() {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		_, _ = cmd.Process.Wait()
	})

	pgid, err := syscall.Getpgid(cmd.Process.Pid)
	if err != nil {
		t.Fatalf("getpgid: %v", err)
	}
	if pgid != cmd.Process.Pid {
		t.Fatalf("pgid = %d, want it to equal the pid %d so Kill(-pid) still reaps the whole tree",
			pgid, cmd.Process.Pid)
	}

	// And prove the group kill actually works on the attached child.
	if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); err != nil {
		t.Fatalf("group kill of an attached child failed: %v", err)
	}
	done := make(chan struct{})
	go func() { _, _ = cmd.Process.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("attached child survived the process-group kill; cleanup regressed")
	}
}

func TestAttachRefusesANonTerminalDevice(t *testing.T) {
	// /dev/null is a character device but not a terminal - exactly the shape a
	// broken companion could return and the reason validation is not just a
	// stat().
	_, err := Attach(exec.Command("/bin/sh", "-c", "true"), NewSession("%1", os.DevNull, nil))
	if err == nil {
		t.Fatal("attaching a non-terminal character device must refuse")
	}
	if !strings.Contains(err.Error(), "not a terminal") {
		t.Fatalf("refusal %q must say the device is not a terminal", err)
	}
}

func TestAttachRefusesAnUnopenableDevice(t *testing.T) {
	_, err := Attach(exec.Command("/bin/sh", "-c", "true"),
		NewSession("%1", filepath.Join(t.TempDir(), "missing"), nil))
	if err == nil {
		t.Fatal("attaching a device that cannot be opened must refuse")
	}
}

func TestAttachWithNoSessionIsANoOp(t *testing.T) {
	cmd := exec.Command("/bin/sh", "-c", "true")
	attachment, err := Attach(cmd, nil)
	if err != nil || attachment != nil {
		t.Fatalf("no session means no attachment: %v, %v", attachment, err)
	}
	if cmd.SysProcAttr != nil {
		t.Fatal("an unattached command must keep its original process attributes")
	}
	if attachment.Mirror() != nil {
		t.Fatal("a nil attachment must expose no mirror")
	}
}

// Closing the attachment must release the operator's pane, not just the local
// descriptor.
func TestAttachmentCloseReleasesThePane(t *testing.T) {
	tty := openTestTTY(t)
	closed := false
	session := NewSession("%1", tty, func() error { closed = true; return nil })

	attachment, err := Attach(exec.Command("/bin/sh", "-c", "true"), session)
	if err != nil {
		t.Fatalf("Attach: %v", err)
	}
	if err := attachment.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if !closed {
		t.Fatal("closing the attachment must close the pane")
	}
}

// The mirror is what the operator actually sees. It must be the pane's
// terminal, so bytes written to it land on screen.
func TestAttachmentMirrorIsThePaneTerminal(t *testing.T) {
	tty := openTestTTY(t)
	attachment, err := Attach(exec.Command("/bin/sh", "-c", "true"), NewSession("%1", tty, nil))
	if err != nil {
		t.Fatalf("Attach: %v", err)
	}
	t.Cleanup(func() { _ = attachment.Close() })

	mirror := attachment.Mirror()
	if mirror == nil {
		t.Fatal("an attached command must expose a mirror for the operator's view")
	}
	if _, err := mirror.Write([]byte("visible\n")); err != nil {
		t.Fatalf("the mirror must be writable: %v", err)
	}
}

func TestAttachRefusesAnAlreadyStartedProcess(t *testing.T) {
	tty := openTestTTY(t)
	cmd := exec.Command("/bin/sh", "-c", "sleep 5")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _, _ = cmd.Process.Wait() })

	if _, err := Attach(cmd, NewSession("%1", tty, nil)); err == nil {
		t.Fatal("attaching to an already-started process must refuse rather than pretend")
	}
}

var _ = context.Background
