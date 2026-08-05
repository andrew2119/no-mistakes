package pane

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"strings"
	"time"
)

// The companion protocol.
//
// One JSON object per line, request then response, on a local stream socket.
// It is deliberately tiny and transport-plain so any pane-owning program can
// implement it - a terminal multiplexer wrapper, an IDE plugin, a purpose-built
// companion - without depending on no-mistakes internals. That is what keeps
// the mechanism provider-neutral across every native and ACP agent: the
// companion is told which phase needs a window and answers with a terminal.
//
// Request:
//
//	{"method":"open_pane","run_id":"...","phase":"review","agent":"codex","launch":1}
//	{"method":"close_pane","pane_id":"..."}
//
// Response:
//
//	{"pane_id":"%3","tty":"/dev/ttys012"}
//	{"error":"no display available"}
//
// The request carries no prompt, diff, path, or credential. A companion is an
// external process, and it only needs enough to label a window.
const (
	MethodOpenPane  = "open_pane"
	MethodClosePane = "close_pane"
)

// companionTimeout bounds every companion exchange. A wedged companion must
// refuse the phase promptly rather than stall the pipeline: with no headless
// fallback, a hang here would otherwise be indistinguishable from a hung agent.
const companionTimeout = 10 * time.Second

type companionRequest struct {
	Method string `json:"method"`
	RunID  string `json:"run_id,omitempty"`
	Phase  string `json:"phase,omitempty"`
	Agent  string `json:"agent,omitempty"`
	Launch int    `json:"launch,omitempty"`
	PaneID string `json:"pane_id,omitempty"`
}

type companionResponse struct {
	PaneID string `json:"pane_id"`
	TTY    string `json:"tty"`
	Error  string `json:"error"`
}

// Companion is a Provider backed by a pane-owning process listening on a local
// socket.
type Companion struct {
	socket string
	// dial is overridable so tests can drive the protocol without a real
	// socket path; production always uses the unix dialer.
	dial func(ctx context.Context) (net.Conn, error)
}

// NewCompanion returns a Provider that talks to the pane-owning process
// listening at socket.
func NewCompanion(socket string) *Companion {
	c := &Companion{socket: strings.TrimSpace(socket)}
	c.dial = c.dialUnix
	return c
}

// Name identifies the provider in refusal messages. It deliberately does NOT
// include the socket path: refusals reach step logs and runs.error.
func (c *Companion) Name() string { return "companion" }

func (c *Companion) dialUnix(ctx context.Context) (net.Conn, error) {
	var d net.Dialer
	return d.DialContext(ctx, "unix", c.socket)
}

// Probe is the pre-flight check. It runs before a run starts, so an operator
// who required visibility without a working companion learns immediately
// instead of at the first phase.
func (c *Companion) Probe() error {
	if c.socket == "" {
		return fmt.Errorf("no companion socket is configured")
	}
	info, err := os.Stat(c.socket)
	if err != nil {
		if os.IsNotExist(err) {
			return fmt.Errorf("the companion socket does not exist")
		}
		return fmt.Errorf("the companion socket cannot be inspected: %v", err)
	}
	if info.Mode()&os.ModeSocket == 0 {
		return fmt.Errorf("the configured companion path is not a socket")
	}
	ctx, cancel := context.WithTimeout(context.Background(), companionTimeout)
	defer cancel()
	conn, err := c.dial(ctx)
	if err != nil {
		return fmt.Errorf("the companion is not accepting connections")
	}
	return conn.Close()
}

// Open asks the companion for a pane and returns it. Every error path is a
// refusal: there is no degraded mode in which the phase proceeds without a pane.
func (c *Companion) Open(ctx context.Context, req Request) (*Session, error) {
	resp, err := c.exchange(ctx, companionRequest{
		Method: MethodOpenPane,
		RunID:  req.RunID,
		Phase:  req.Phase,
		Agent:  req.Agent,
		Launch: req.Launch,
	})
	if err != nil {
		return nil, err
	}
	if resp.Error != "" {
		return nil, fmt.Errorf("the companion refused: %s", resp.Error)
	}
	paneID := resp.PaneID
	return NewSession(paneID, resp.TTY, func() error {
		closeCtx, cancel := context.WithTimeout(context.Background(), companionTimeout)
		defer cancel()
		_, err := c.exchange(closeCtx, companionRequest{Method: MethodClosePane, PaneID: paneID})
		return err
	}), nil
}

func (c *Companion) exchange(ctx context.Context, req companionRequest) (companionResponse, error) {
	var zero companionResponse
	if c.socket == "" && c.dial == nil {
		return zero, fmt.Errorf("no companion socket is configured")
	}

	dialCtx, cancel := context.WithTimeout(ctx, companionTimeout)
	defer cancel()
	conn, err := c.dial(dialCtx)
	if err != nil {
		return zero, fmt.Errorf("the companion is unreachable")
	}
	defer conn.Close()

	if deadline, ok := dialCtx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	}

	payload, err := json.Marshal(req)
	if err != nil {
		return zero, fmt.Errorf("encode companion request: %v", err)
	}
	if _, err := conn.Write(append(payload, '\n')); err != nil {
		return zero, fmt.Errorf("the companion closed the connection while being asked")
	}

	// Bound the response: a companion is an external program, and an unbounded
	// read here would let a broken one exhaust the daemon's memory.
	reader := bufio.NewReaderSize(conn, 8192)
	line, err := reader.ReadString('\n')
	if err != nil && line == "" {
		return zero, fmt.Errorf("the companion sent no answer")
	}
	if len(line) > 8192 {
		return zero, fmt.Errorf("the companion sent an oversized answer")
	}

	var resp companionResponse
	if err := json.Unmarshal([]byte(strings.TrimSpace(line)), &resp); err != nil {
		return zero, fmt.Errorf("the companion sent an answer that is not valid JSON")
	}
	return resp, nil
}
