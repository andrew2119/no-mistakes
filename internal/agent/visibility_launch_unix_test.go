//go:build unix

package agent

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/kunchenguid/no-mistakes/internal/pane"
	"github.com/kunchenguid/no-mistakes/internal/shellenv"
	"golang.org/x/sys/unix"
)

// paneProvider hands out a fixed terminal, standing in for a companion.
type paneProvider struct {
	tty    string
	closed bool
}

func (p *paneProvider) Name() string { return "companion" }
func (p *paneProvider) Open(context.Context, pane.Request) (*pane.Session, error) {
	return pane.NewSession("%1", p.tty, func() error { p.closed = true; return nil }), nil
}
func (p *paneProvider) Probe() error { return nil }

func newTestPTY(t *testing.T) string {
	t.Helper()
	master, err := os.OpenFile("/dev/ptmx", os.O_RDWR, 0)
	if err != nil {
		t.Skipf("no pty available on this host: %v", err)
	}
	t.Cleanup(func() { _ = master.Close() })
	if err := grantAndUnlockPTY(master); err != nil {
		t.Skipf("cannot prepare pty: %v", err)
	}
	name, err := ptyReplicaName(master)
	if err != nil {
		t.Skipf("cannot name pty: %v", err)
	}
	go func() {
		buf := make([]byte, 4096)
		for {
			if _, err := master.Read(buf); err != nil {
				return
			}
		}
	}()
	return name
}

// The whole contract, end to end at the chokepoint every phase agent uses: a
// real process is launched, it really holds the operator's terminal, and the
// adapter's stdout protocol is untouched.
func TestStartNativeAgentCommand_LaunchesIntoTheOperatorsPane(t *testing.T) {
	tty := newTestPTY(t)
	provider := &paneProvider{tty: tty}
	policy := pane.Policy{Mode: pane.ModeRequire, Provider: provider}

	// The child proves its own terminal ancestry: it opens /dev/tty (which only
	// a process WITH a controlling terminal can do) and reports the device on
	// its descriptor 0, then writes a protocol line on stdout.
	script := `if [ -e /dev/tty ] && exec 9<>/dev/tty 2>/dev/null; then echo "ctty=yes"; else echo "ctty=no"; fi`
	cmd := exec.CommandContext(context.Background(), "/bin/sh", "-c", script)
	shellenv.ConfigureShellCommand(cmd)

	started, err := startNativeAgentCommand(context.Background(), cmd, policy, pane.Request{
		RunID: "run-1", Phase: "review", Agent: "codex", Launch: 1,
	})
	if err != nil {
		t.Fatalf("launch into a pane failed: %v", err)
	}
	t.Cleanup(started.closePipes)

	if started.attachment == nil {
		t.Fatal("a required pane must be attached to the launched command")
	}

	// stdout must still be the daemon's own pipe, carrying the adapter protocol.
	// Both pipes are drained, exactly as every real adapter does: waitForPipes
	// waits for both, so leaving stderr unread would trip the WaitDelay backstop.
	stderrDone := make(chan struct{})
	go func() { _, _ = io.ReadAll(started.stderr); close(stderrDone) }()
	out, err := io.ReadAll(started.stdout)
	if err != nil {
		t.Fatalf("read protocol stream: %v", err)
	}
	<-stderrDone
	if err := started.wait(); err != nil {
		t.Fatalf("wait: %v", err)
	}
	if !strings.Contains(string(out), "ctty=yes") {
		t.Fatalf("the launched process reported %q; it must hold a controlling terminal", out)
	}

	// And the mirror really is the pane, so the operator sees the work.
	if started.attachment.Mirror() == nil {
		t.Fatal("an attached launch must expose the pane as a mirror")
	}
}

// Cleanup is unchanged by visibility: an attached child is still its own
// process group and is still reaped as a whole tree - the issue #357 guarantee.
func TestStartNativeAgentCommand_AttachedChildIsStillReapedAsAGroup(t *testing.T) {
	tty := newTestPTY(t)
	policy := pane.Policy{Mode: pane.ModeRequire, Provider: &paneProvider{tty: tty}}

	dir := t.TempDir()
	escaped := filepath.Join(dir, "grandchild.pid")
	// The child spawns a grandchild that would outlive it, then exits. Group
	// reaping is what stops the grandchild accumulating.
	script := `sh -c 'echo $$ > ` + escaped + `; sleep 60' & echo started; sleep 0.2`
	cmd := exec.CommandContext(context.Background(), "/bin/sh", "-c", script)
	shellenv.ConfigureShellCommand(cmd)

	started, err := startNativeAgentCommand(context.Background(), cmd, policy, pane.Request{Phase: "test-evidence"})
	if err != nil {
		t.Fatalf("launch: %v", err)
	}

	pgid, err := syscall.Getpgid(cmd.Process.Pid)
	if err != nil {
		t.Fatalf("getpgid: %v", err)
	}
	if pgid != cmd.Process.Pid {
		t.Fatalf("attached child pgid = %d, want its own pid %d so Kill(-pid) still reaps the tree",
			pgid, cmd.Process.Pid)
	}

	drainBoth(started)
	_ = started.wait()
	started.closePipes()

	// terminate() ran on the wait path; the grandchild must be gone.
	pidBytes, err := os.ReadFile(escaped)
	if err != nil {
		t.Skip("grandchild never recorded its pid; nothing to assert")
	}
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if !processAlive(strings.TrimSpace(string(pidBytes))) {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("a grandchild of an attached agent survived; visibility broke the process-group reaping (#357)")
}

// Closing the launch releases the operator's pane.
func TestStartNativeAgentCommand_ClosingTheLaunchReleasesThePane(t *testing.T) {
	tty := newTestPTY(t)
	provider := &paneProvider{tty: tty}
	policy := pane.Policy{Mode: pane.ModeRequire, Provider: provider}

	cmd := exec.CommandContext(context.Background(), "/bin/sh", "-c", "true")
	shellenv.ConfigureShellCommand(cmd)

	started, err := startNativeAgentCommand(context.Background(), cmd, policy, pane.Request{Phase: "lint"})
	if err != nil {
		t.Fatalf("launch: %v", err)
	}
	drainBoth(started)
	_ = started.wait()
	started.closePipes()

	if !provider.closed {
		t.Fatal("finishing an invocation must close the pane it opened")
	}
}

// drainBoth reads stdout and stderr to EOF, the way every real adapter does.
func drainBoth(started *nativeAgentCommand) {
	done := make(chan struct{})
	go func() { _, _ = io.ReadAll(started.stderr); close(done) }()
	_, _ = io.ReadAll(started.stdout)
	<-done
}

func processAlive(pid string) bool {
	out, err := exec.Command("ps", "-p", pid).CombinedOutput()
	if err != nil {
		return false
	}
	return strings.Count(string(out), "\n") > 1
}

var _ = errors.New
var _ = unix.Stat_t{}
