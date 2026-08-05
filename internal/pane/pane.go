// Package pane gives every phase agent an operator-visible pane, or refuses
// the phase.
//
// # WHY THE DAEMON DOES NOT OWN THE PANE
//
// The daemon has no controlling terminal by construction: it is started with
// Setsid on unix (internal/daemon/proc_unix.go) and DETACHED_PROCESS on Windows
// (proc_windows.go), and it is a machine-wide singleton service that can be
// running with no operator logged in. It has nothing to draw a pane on.
//
// Handing pane ownership to a terminal multiplexer instead would reparent every
// agent child to the multiplexer's server. The daemon would then no longer own
// the process group, cmd.Cancel could no longer SIGKILL the tree, and the
// leaked-grandchild leak that OOM-kills the daemon (issue #357, see
// internal/shellenv) would be reintroduced for every phase.
//
// So ownership is split, and each side keeps what it is actually able to
// guarantee:
//
//   - A companion process owns the WINDOW. It allocates a pane the operator can
//     see and reports the terminal device that pane displays.
//   - no-mistakes owns the PROCESS. It starts the agent as its own direct child,
//     in its own session, and reaps that session exactly as before.
//
// # WHAT MAKES THE VISIBILITY REAL
//
// The contract is not a flag. The agent is started with the companion's
// terminal as its standard input AND as its controlling terminal (Setsid plus
// Setctty). The launched process therefore has a genuine terminal ancestry: it
// is attached to a tty the operator is looking at, isatty reports true, and the
// process shows up against that tty in ps. A detached child with a "visible"
// label cannot satisfy any of those.
//
// Because Setsid makes the child a session leader, its process group id equals
// its pid, so the existing syscall.Kill(-pid, SIGKILL) reaping in
// internal/shellenv keeps working unchanged. Visibility costs nothing in
// cleanup.
//
// stdout and stderr stay on the daemon's own pipes: stdout carries the adapter
// protocol (codex exec --json, claude stream-json) and stderr carries the
// diagnostics adapters parse on failure. What the operator sees in the pane is
// a mirror of those streams, written by the daemon as it reads them. Redirecting
// the real streams into the pane would silently break both parsers.
//
// # FAIL CLOSED
//
// When the policy requires visibility, there is no headless path. A missing
// provider, an unreachable companion, an ambiguous or non-terminal answer, or a
// failure at any later launch step all refuse the phase with the concrete
// reason, and any pane already opened for the attempt is closed. Nothing is ever
// started without its pane.
package pane

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
)

// Mode is the operator's phase-visibility policy.
type Mode string

const (
	// ModeOff preserves the historical behavior: agents run headless as the
	// daemon's children with no pane. It is the default.
	ModeOff Mode = "off"
	// ModeRequire admits an agent process only when it could be attached to an
	// operator-visible pane. Every failure refuses the phase.
	ModeRequire Mode = "require"
)

// ParseMode validates an operator-supplied mode.
func ParseMode(value string) (Mode, error) {
	switch Mode(strings.ToLower(strings.TrimSpace(value))) {
	case "", ModeOff:
		return ModeOff, nil
	case ModeRequire:
		return ModeRequire, nil
	default:
		return "", fmt.Errorf("phase_visibility.mode %q is not valid; use %q or %q", value, ModeOff, ModeRequire)
	}
}

// Request describes the phase whose agent needs a pane. It carries no prompt,
// no diff, and no credential: a companion is an external process and receives
// only what it needs to label a window.
type Request struct {
	RunID string `json:"run_id"`
	// Phase is the pipeline duty (review, review-fix, test-evidence, ...), or
	// a stable label for an invocation that has no Purpose.
	Phase string `json:"phase"`
	// Agent is the provider whose process will occupy the pane.
	Agent string `json:"agent"`
	// Launch is a monotonic launch ordinal. It distinguishes retries, fix
	// rounds, rereviews, and the fresh-session retry that follows a failed
	// resume, so each gets its own pane rather than silently reusing the
	// previous one.
	Launch int `json:"launch"`
}

// Session is one open pane.
type Session struct {
	// ID is the companion's handle for the pane.
	ID string
	// TTYPath is the terminal device the pane displays. It is what makes the
	// visibility real rather than nominal.
	TTYPath string

	closer func() error
}

// Close releases the pane. It is safe to call more than once.
func (s *Session) Close() error {
	if s == nil || s.closer == nil {
		return nil
	}
	closer := s.closer
	s.closer = nil
	return closer()
}

// NewSession builds a Session. Providers use it so the close path is uniform.
func NewSession(id, ttyPath string, closer func() error) *Session {
	return &Session{ID: id, TTYPath: ttyPath, closer: closer}
}

// Provider allocates operator-visible panes. It is deliberately minimal so the
// mechanism stays provider-neutral: any companion that can show a terminal and
// name its device satisfies it, for every native and ACP agent alike.
type Provider interface {
	// Name identifies the provider in refusal messages.
	Name() string
	// Open allocates a pane for req.
	Open(ctx context.Context, req Request) (*Session, error)
}

// ErrNotVisible is the sentinel every refusal wraps, so callers can classify a
// visibility refusal without matching on message text.
var ErrNotVisible = errors.New("phase agent has no operator-visible pane")

// RefusalError is a concrete, operator-facing reason a phase was refused.
type RefusalError struct {
	// Stage is the launch step that failed (provider, open, terminal, attach,
	// start), so the operator can tell a missing companion from a broken one.
	Stage string
	// Provider is the configured provider name, when one was resolved.
	Provider string
	// Detail is the concrete cause.
	Detail string
}

func (e *RefusalError) Error() string {
	provider := e.Provider
	if provider == "" {
		provider = "none configured"
	}
	return fmt.Sprintf(
		"refusing to launch a phase agent: %s (phase_visibility is %q, stage %q, provider %q: %s). "+
			"no-mistakes never falls back to a headless agent; fix the visible runtime or set "+
			"phase_visibility.mode to %q",
		ErrNotVisible, ModeRequire, e.Stage, provider, e.Detail, ModeOff)
}

func (e *RefusalError) Unwrap() error { return ErrNotVisible }

func refuse(stage, provider, format string, args ...any) error {
	return &RefusalError{Stage: stage, Provider: provider, Detail: fmt.Sprintf(format, args...)}
}

// Policy is the resolved phase-visibility policy. The zero value is ModeOff
// with no provider, which is exactly the behavior that predates this contract.
type Policy struct {
	Mode     Mode
	Provider Provider
}

// Required reports whether every agent process must occupy a pane.
func (p Policy) Required() bool { return p.Mode == ModeRequire }

// EnsureUsable fails closed when the policy requires visibility but could never
// deliver it. Callers invoke it BEFORE constructing an agent, so a run with no
// reachable companion is refused before any adapter - and therefore any
// process - exists.
func (p Policy) EnsureUsable() error {
	if !p.Required() {
		return nil
	}
	if p.Provider == nil {
		return refuse("provider", "", "phase_visibility.mode is %q but no visible runtime is configured", ModeRequire)
	}
	if probe, ok := p.Provider.(Prober); ok {
		if err := probe.Probe(); err != nil {
			return refuse("provider", p.Provider.Name(), "the visible runtime is not reachable: %v", err)
		}
	}
	return nil
}

// Prober is the optional Provider capability for a cheap pre-flight check, so
// an unreachable companion is caught before a run starts rather than at the
// first phase.
type Prober interface {
	Probe() error
}

// Open allocates a pane for req and validates that what came back is really a
// terminal. It returns (nil, nil) when the policy does not require visibility,
// which is how every caller stays a single code path.
func (p Policy) Open(ctx context.Context, req Request) (*Session, error) {
	if !p.Required() {
		return nil, nil
	}
	if err := p.EnsureUsable(); err != nil {
		return nil, err
	}

	session, err := p.Provider.Open(ctx, req)
	if err != nil {
		return nil, refuse("open", p.Provider.Name(), "could not open a pane for phase %q: %v", req.Phase, err)
	}
	if session == nil {
		return nil, refuse("open", p.Provider.Name(), "the visible runtime returned no pane for phase %q", req.Phase)
	}
	if err := validateSession(session); err != nil {
		_ = session.Close()
		return nil, refuse("terminal", p.Provider.Name(), "%v", err)
	}
	return session, nil
}

// validateSession rejects an answer that only looks like a pane. An empty or
// relative device, a path that is not a character device, or a device that is
// not a terminal would all produce a process that reports success while the
// operator sees nothing - the "nominal flag" failure this contract exists to
// prevent.
func validateSession(s *Session) error {
	if strings.TrimSpace(s.ID) == "" {
		return errors.New("the visible runtime returned a pane with no identity")
	}
	path := strings.TrimSpace(s.TTYPath)
	if path == "" {
		return errors.New("the visible runtime returned a pane with no terminal device")
	}
	if !isAbsDevicePath(path) {
		return fmt.Errorf("pane terminal %q is not an absolute device path", path)
	}
	info, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("pane terminal %q cannot be opened: %v", path, err)
	}
	if info.Mode()&os.ModeCharDevice == 0 {
		return fmt.Errorf("pane terminal %q is not a character device", path)
	}
	return nil
}
