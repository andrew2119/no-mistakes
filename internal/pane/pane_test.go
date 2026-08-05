package pane

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type stubProvider struct {
	name    string
	session *Session
	err     error
	probe   error
	opened  []Request
}

func (s *stubProvider) Name() string { return s.name }

func (s *stubProvider) Open(_ context.Context, req Request) (*Session, error) {
	s.opened = append(s.opened, req)
	return s.session, s.err
}

type probingProvider struct {
	stubProvider
}

func (p *probingProvider) Probe() error { return p.probe }

func TestParseMode(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want Mode
		bad  bool
	}{
		{in: "", want: ModeOff},
		{in: "off", want: ModeOff},
		{in: "require", want: ModeRequire},
		{in: "REQUIRE", want: ModeRequire},
		{in: " require ", want: ModeRequire},
		{in: "optional", bad: true},
		{in: "yes", bad: true},
	} {
		t.Run(tc.in, func(t *testing.T) {
			got, err := ParseMode(tc.in)
			if tc.bad {
				if err == nil {
					t.Fatalf("ParseMode(%q) must reject an unknown mode", tc.in)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("ParseMode(%q) = %q, %v; want %q", tc.in, got, err, tc.want)
			}
		})
	}
}

// The default must be exactly the pre-contract behavior.
func TestZeroPolicyIsHeadlessAndNeverRefuses(t *testing.T) {
	var p Policy
	if p.Required() {
		t.Fatal("the zero policy must not require visibility")
	}
	if err := p.EnsureUsable(); err != nil {
		t.Fatalf("the zero policy must never refuse: %v", err)
	}
	session, err := p.Open(context.Background(), Request{Phase: "review"})
	if err != nil || session != nil {
		t.Fatalf("the zero policy must open no pane: %v, %v", session, err)
	}
}

// Refusal cases. Each is a launch step that can fail, and every one of them must
// refuse rather than let a headless agent through.
func TestRequireRefusesWhenAPaneCannotBeDelivered(t *testing.T) {
	realTTY := openTestTTY(t)
	notATerminal := filepath.Join(t.TempDir(), "regular-file")
	if err := os.WriteFile(notATerminal, []byte("not a tty"), 0o600); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name       string
		policy     Policy
		wantStage  string
		wantDetail string
	}{
		{
			name:       "no provider configured",
			policy:     Policy{Mode: ModeRequire},
			wantStage:  "provider",
			wantDetail: "no visible runtime is configured",
		},
		{
			name: "provider is unreachable",
			policy: Policy{Mode: ModeRequire, Provider: &probingProvider{
				stubProvider: stubProvider{name: "companion", probe: errors.New("socket refused")},
			}},
			wantStage:  "provider",
			wantDetail: "not reachable",
		},
		{
			name: "provider fails to open",
			policy: Policy{Mode: ModeRequire, Provider: &stubProvider{
				name: "companion", err: errors.New("no display"),
			}},
			wantStage:  "open",
			wantDetail: "could not open a pane",
		},
		{
			name:       "provider returns nothing",
			policy:     Policy{Mode: ModeRequire, Provider: &stubProvider{name: "companion"}},
			wantStage:  "open",
			wantDetail: "returned no pane",
		},
		{
			name: "pane has no identity",
			policy: Policy{Mode: ModeRequire, Provider: &stubProvider{
				name: "companion", session: NewSession("", realTTY, nil),
			}},
			wantStage:  "terminal",
			wantDetail: "no identity",
		},
		{
			name: "pane names no terminal",
			policy: Policy{Mode: ModeRequire, Provider: &stubProvider{
				name: "companion", session: NewSession("%1", "", nil),
			}},
			wantStage:  "terminal",
			wantDetail: "no terminal device",
		},
		{
			name: "pane terminal is a relative path",
			policy: Policy{Mode: ModeRequire, Provider: &stubProvider{
				name: "companion", session: NewSession("%1", "tty", nil),
			}},
			wantStage:  "terminal",
			wantDetail: "not an absolute device path",
		},
		{
			name: "pane terminal does not exist",
			policy: Policy{Mode: ModeRequire, Provider: &stubProvider{
				name: "companion", session: NewSession("%1", "/nonexistent/nm-pane-device", nil),
			}},
			wantStage:  "terminal",
			wantDetail: "cannot be opened",
		},
		{
			name: "pane terminal is not a character device",
			policy: Policy{Mode: ModeRequire, Provider: &stubProvider{
				name: "companion", session: NewSession("%1", notATerminal, nil),
			}},
			wantStage:  "terminal",
			wantDetail: "not a character device",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := tc.policy.Open(context.Background(), Request{Phase: "review", Agent: "codex"})
			if err == nil {
				t.Fatal("a pane that cannot be delivered must refuse the phase")
			}
			if !errors.Is(err, ErrNotVisible) {
				t.Fatalf("refusal must wrap ErrNotVisible so callers can classify it, got %v", err)
			}
			var refusal *RefusalError
			if !errors.As(err, &refusal) {
				t.Fatalf("refusal must be a *RefusalError, got %T", err)
			}
			if refusal.Stage != tc.wantStage {
				t.Errorf("stage = %q, want %q", refusal.Stage, tc.wantStage)
			}
			if !strings.Contains(err.Error(), tc.wantDetail) {
				t.Errorf("refusal %q must state the concrete reason %q", err, tc.wantDetail)
			}
			// Every refusal must say plainly that no headless fallback follows.
			if !strings.Contains(err.Error(), "never falls back to a headless agent") {
				t.Errorf("refusal %q must state that there is no headless fallback", err)
			}
		})
	}
}

// A pane opened for an attempt that then fails validation must be closed, or a
// refused phase leaks the operator's window.
func TestRefusedPaneIsClosed(t *testing.T) {
	closed := false
	policy := Policy{Mode: ModeRequire, Provider: &stubProvider{
		name:    "companion",
		session: NewSession("%1", "/nonexistent/nm-pane-device", func() error { closed = true; return nil }),
	}}

	if _, err := policy.Open(context.Background(), Request{Phase: "review"}); err == nil {
		t.Fatal("expected refusal")
	}
	if !closed {
		t.Fatal("a pane that failed validation must be closed, not leaked")
	}
}

func TestRequireOpensAPaneAndLabelsThePhase(t *testing.T) {
	tty := openTestTTY(t)
	provider := &stubProvider{name: "companion", session: NewSession("%7", tty, nil)}
	policy := Policy{Mode: ModeRequire, Provider: provider}

	req := Request{RunID: "run-1", Phase: "review-fix", Agent: "codex", Launch: 4}
	session, err := policy.Open(context.Background(), req)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if session == nil || session.ID != "%7" || session.TTYPath != tty {
		t.Fatalf("unexpected session %+v", session)
	}
	if len(provider.opened) != 1 || provider.opened[0] != req {
		t.Fatalf("provider must receive the phase label verbatim, got %+v", provider.opened)
	}
}

// The refusal reaches step logs and runs.error. It must be concrete about the
// phase without leaking the operator's socket path or layout.
func TestRefusalDoesNotLeakTheOperatorsLayout(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "companion.sock")
	policy := Policy{Mode: ModeRequire, Provider: NewCompanion(socket)}

	err := policy.EnsureUsable()
	if err == nil {
		t.Fatal("a missing companion socket must refuse")
	}
	if strings.Contains(err.Error(), socket) {
		t.Fatalf("refusal %q must not embed the companion socket path", err)
	}
	if !strings.Contains(err.Error(), "companion") {
		t.Fatalf("refusal %q must still name the provider", err)
	}
}

func TestSessionCloseIsIdempotent(t *testing.T) {
	calls := 0
	s := NewSession("%1", "/dev/null", func() error { calls++; return nil })
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("close called %d times, want 1", calls)
	}
	var nilSession *Session
	if err := nilSession.Close(); err != nil {
		t.Fatalf("closing a nil session must be safe: %v", err)
	}
}
