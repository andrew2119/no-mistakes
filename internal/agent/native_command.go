package agent

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"sync"
	"sync/atomic"
	"time"

	"github.com/kunchenguid/no-mistakes/internal/pane"
	"github.com/kunchenguid/no-mistakes/internal/shellenv"
)

type nativeAgentCommand struct {
	cmd            *exec.Cmd
	stdout         *nativeAgentPipe
	stderr         *nativeAgentPipe
	waitCh         chan error
	terminateOnce  sync.Once
	closePipesOnce sync.Once
	pipeMu         sync.Mutex
	remainingPipes int
	pipesDone      chan struct{}
	// attachment holds the operator-visible pane this command occupies, or nil
	// when phase visibility is not required.
	attachment *pane.Attachment
}

type nativeAgentPipe struct {
	file     *os.File
	done     func()
	doneOnce sync.Once
	// mirror is the operator's pane, or nil. Every byte the daemon reads is
	// echoed there so the pane shows the agent working, while the byte itself
	// still reaches the adapter's parser unchanged.
	mirror *os.File
}

func (p *nativeAgentPipe) Read(b []byte) (int, error) {
	n, err := p.file.Read(b)
	if n > 0 && p.mirror != nil {
		// Best effort by design: the operator's view must never be able to
		// fail an agent invocation. A closed or full pane loses display, not
		// data - the parser has already been handed these bytes.
		_, _ = p.mirror.Write(b[:n])
	}
	if err != nil {
		p.markDone()
	}
	return n, err
}

func (p *nativeAgentPipe) Close() error {
	err := p.file.Close()
	p.markDone()
	return err
}

func (p *nativeAgentPipe) markDone() {
	p.doneOnce.Do(p.done)
}

// startNativeAgentCommand is the single process-creation chokepoint for every
// phase agent: claude, codex, pi, copilot, and acpx - which covers every ACP
// target and first-class alias. Routing the visibility contract through here is
// what makes it provider-neutral instead of per-adapter.
//
// ctx bounds the pane request; visibility is the policy from RunOpts, and req
// labels the pane with the phase it serves.
func startNativeAgentCommand(ctx context.Context, cmd *exec.Cmd, visibility pane.Policy, req pane.Request) (*nativeAgentCommand, error) {
	// The pane is opened and ATTACHED before the process exists. A failure at
	// any step below returns without starting anything, so a refused phase can
	// never leave a headless child behind.
	session, err := visibility.Open(ctx, req)
	if err != nil {
		return nil, err
	}
	attachment, err := pane.Attach(cmd, session)
	if err != nil {
		_ = session.Close()
		return nil, err
	}
	closeAttachment := func() {
		if attachment != nil {
			_ = attachment.Close()
			return
		}
		_ = session.Close()
	}

	stdoutR, stdoutW, err := os.Pipe()
	if err != nil {
		closeAttachment()
		return nil, fmt.Errorf("stdout pipe: %w", err)
	}
	stderrR, stderrW, err := os.Pipe()
	if err != nil {
		_ = stdoutR.Close()
		_ = stdoutW.Close()
		closeAttachment()
		return nil, fmt.Errorf("stderr pipe: %w", err)
	}

	cmd.Stdout = stdoutW
	cmd.Stderr = stderrW
	if err := shellenv.StartShellCommand(cmd); err != nil {
		_ = stdoutR.Close()
		_ = stdoutW.Close()
		_ = stderrR.Close()
		_ = stderrW.Close()
		closeAttachment()
		return nil, err
	}
	_ = stdoutW.Close()
	_ = stderrW.Close()

	started := &nativeAgentCommand{
		cmd:            cmd,
		waitCh:         make(chan error, 1),
		remainingPipes: 2,
		pipesDone:      make(chan struct{}),
		attachment:     attachment,
	}
	// stdout keeps carrying the adapter protocol and stderr the diagnostics
	// adapters parse on failure; the pane sees a mirror of both. Redirecting
	// the real streams into the pane would break either parser.
	started.stdout = &nativeAgentPipe{file: stdoutR, done: started.markPipeDone, mirror: attachment.Mirror()}
	started.stderr = &nativeAgentPipe{file: stderrR, done: started.markPipeDone, mirror: attachment.Mirror()}
	go func() {
		err := cmd.Wait()
		started.terminate()
		started.waitCh <- started.waitForPipes(err)
	}()
	return started, nil
}

func (c *nativeAgentCommand) markPipeDone() {
	c.pipeMu.Lock()
	defer c.pipeMu.Unlock()
	c.remainingPipes--
	if c.remainingPipes == 0 {
		close(c.pipesDone)
	}
}

func (c *nativeAgentCommand) pid() int {
	if c == nil || c.cmd == nil || c.cmd.Process == nil {
		return 0
	}
	return c.cmd.Process.Pid
}

func (c *nativeAgentCommand) waitForPipes(waitErr error) error {
	if c.cmd.WaitDelay <= 0 {
		<-c.pipesDone
		return waitErr
	}
	timer := time.NewTimer(c.cmd.WaitDelay)
	defer timer.Stop()
	select {
	case <-c.pipesDone:
		return waitErr
	case <-timer.C:
		c.closePipes()
		if waitErr == nil {
			return exec.ErrWaitDelay
		}
		return waitErr
	}
}

func (c *nativeAgentCommand) terminate() {
	c.terminateOnce.Do(func() {
		shellenv.TerminateShellCommandGroup(c.cmd)
	})
}

func (c *nativeAgentCommand) waitAfterParseError(parseErr error) error {
	c.terminate()
	c.closePipes()
	waitErr := c.wait()
	if errors.Is(waitErr, exec.ErrWaitDelay) {
		return waitErr
	}
	return parseErr
}

func (c *nativeAgentCommand) wait() error {
	return <-c.waitCh
}

// closePipes is the deterministic teardown every adapter defers right after a
// successful start, so it is also where the pane is released: the operator's
// window closes when the invocation it was opened for is finished, on the
// success path and on every failure path alike.
func (c *nativeAgentCommand) closePipes() {
	c.closePipesOnce.Do(func() {
		_ = c.stdout.Close()
		_ = c.stderr.Close()
		_ = c.attachment.Close()
	})
}

// agentLaunchSeq is a monotonic launch ordinal. Every concrete process launch
// gets its own value, so a retry, a fix round, a rereview, and the fresh-session
// retry that follows a failed resume each get their OWN pane rather than
// silently reusing the previous phase's window.
var agentLaunchSeq atomic.Int64

// paneRequestFor labels the operator's pane for one concrete adapter launch.
// It deliberately carries no prompt, diff, path, or credential: the companion
// is an external process and needs only enough to title a window.
func paneRequestFor(agentName string, opts RunOpts) pane.Request {
	phase := opts.Purpose
	if phase == "" {
		phase = opts.StepName
	}
	if phase == "" {
		phase = "agent"
	}
	return pane.Request{
		RunID:  opts.RunID,
		Phase:  phase,
		Agent:  agentName,
		Launch: int(agentLaunchSeq.Add(1)),
	}
}
