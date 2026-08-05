package agent

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/kunchenguid/no-mistakes/internal/pane"
	"github.com/kunchenguid/no-mistakes/internal/types"
)

type refusingProvider struct{ err error }

func (r *refusingProvider) Name() string { return "companion" }
func (r *refusingProvider) Open(context.Context, pane.Request) (*pane.Session, error) {
	return nil, r.err
}
func (r *refusingProvider) Probe() error { return r.err }

// requireWithBrokenProvider is a policy that requires visibility and can never
// deliver it - the shape every failure mode collapses to at construction time.
func requireWithBrokenProvider() pane.Policy {
	return pane.Policy{Mode: pane.ModeRequire, Provider: &refusingProvider{err: errors.New("socket refused")}}
}

// Construction is the first gate: a run whose visible runtime could never work
// is refused before any adapter exists, and therefore before any process.
func TestNewWithOptions_RefusesWhenVisibilityCannotBeDelivered(t *testing.T) {
	cases := []struct {
		name   string
		policy pane.Policy
		detail string
	}{
		{
			name:   "no provider configured",
			policy: pane.Policy{Mode: pane.ModeRequire},
			detail: "no visible runtime is configured",
		},
		{
			name:   "provider unreachable",
			policy: requireWithBrokenProvider(),
			detail: "not reachable",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for _, agentName := range []types.AgentName{types.AgentClaude, types.AgentCodex, types.AgentPi, "acp:gemini"} {
				ag, err := NewWithOptions(agentName, string(agentName), nil, Options{Visibility: tc.policy})
				if err == nil {
					_ = ag.Close()
					t.Fatalf("%s must be refused when visibility cannot be delivered", agentName)
				}
				if ag != nil {
					t.Fatalf("%s must not be constructed when visibility cannot be delivered", agentName)
				}
				if !errors.Is(err, pane.ErrNotVisible) {
					t.Fatalf("%s refusal must wrap ErrNotVisible, got %v", agentName, err)
				}
				if !strings.Contains(err.Error(), tc.detail) {
					t.Errorf("%s refusal %q must state the concrete reason %q", agentName, err, tc.detail)
				}
			}
		})
	}
}

// A provider that serves every phase from one long-lived server cannot give a
// phase its own pane. It must be refused, not silently accepted with a single
// window standing in for the whole run.
func TestNewWithOptions_RefusesServerBackedProvidersUnderRequire(t *testing.T) {
	policy := pane.Policy{Mode: pane.ModeRequire, Provider: &stubOKProvider{}}

	for _, agentName := range []types.AgentName{types.AgentOpenCode, types.AgentRovoDev} {
		ag, err := NewWithOptions(agentName, string(agentName), nil, Options{Visibility: policy})
		if err == nil {
			_ = ag.Close()
			t.Fatalf("%s serves every phase from one server and must be refused under require", agentName)
		}
		if !strings.Contains(err.Error(), "one long-lived server process") {
			t.Errorf("%s refusal %q must explain why it cannot satisfy the contract", agentName, err)
		}
		if !strings.Contains(err.Error(), string(agentName)) {
			t.Errorf("%s refusal %q must name the agent", agentName, err)
		}
	}
}

// Per-invocation providers - every native one plus every ACP target - are
// admitted, so the mechanism is genuinely provider-neutral rather than
// codex-and-claude-only.
func TestNewWithOptions_AdmitsEveryPerInvocationProviderUnderRequire(t *testing.T) {
	policy := pane.Policy{Mode: pane.ModeRequire, Provider: &stubOKProvider{}}

	for _, agentName := range []types.AgentName{
		types.AgentClaude, types.AgentCodex, types.AgentPi, types.AgentCopilot,
		types.AgentCursor, "acp:gemini",
	} {
		ag, err := NewWithOptions(agentName, string(agentName), nil, Options{Visibility: policy})
		if err != nil {
			t.Fatalf("%s launches one process per invocation and must be admitted: %v", agentName, err)
		}
		_ = ag.Close()
	}
}

// The default must be byte-for-byte the pre-contract behavior.
func TestNewWithOptions_VisibilityOffChangesNothing(t *testing.T) {
	for _, agentName := range []types.AgentName{types.AgentCodex, types.AgentOpenCode, types.AgentRovoDev} {
		ag, err := NewWithOptions(agentName, string(agentName), nil, Options{})
		if err != nil {
			t.Fatalf("%s must still be constructible with visibility off: %v", agentName, err)
		}
		_ = ag.Close()
	}
}

type stubOKProvider struct{}

func (s *stubOKProvider) Name() string { return "companion" }
func (s *stubOKProvider) Open(context.Context, pane.Request) (*pane.Session, error) {
	return nil, errors.New("not used in construction tests")
}
func (s *stubOKProvider) Probe() error { return nil }

// The second gate: even past construction, an individual launch that cannot get
// a pane must refuse - and must leave no process behind.
func TestStartNativeAgentCommand_RefusesLaunchWithoutAPaneAndStartsNothing(t *testing.T) {
	policy := pane.Policy{Mode: pane.ModeRequire, Provider: &refusingProvider{err: errors.New("no display")}}
	cmd := newSleepCommand(t)

	started, err := startNativeAgentCommand(context.Background(), cmd, policy, pane.Request{Phase: "review"})

	if err == nil {
		t.Fatal("a launch that cannot get a pane must refuse")
	}
	if started != nil {
		t.Fatal("a refused launch must return no command handle")
	}
	if cmd.Process != nil {
		t.Fatal("a refused launch must leave NO process behind; a headless child is exactly what this contract forbids")
	}
	if !errors.Is(err, pane.ErrNotVisible) {
		t.Fatalf("refusal must wrap ErrNotVisible, got %v", err)
	}
}

// Every failure stage refuses, and none of them starts a process.
func TestStartNativeAgentCommand_EveryVisibilityFailureLeavesNoChild(t *testing.T) {
	stages := map[string]pane.Provider{
		"provider unreachable": &refusingProvider{err: errors.New("socket refused")},
		"open fails":           &openFailingProvider{},
		"returns no pane":      &emptyProvider{},
		"terminal is bogus":    &bogusTerminalProvider{},
	}
	for name, provider := range stages {
		t.Run(name, func(t *testing.T) {
			cmd := newSleepCommand(t)
			policy := pane.Policy{Mode: pane.ModeRequire, Provider: provider}

			started, err := startNativeAgentCommand(context.Background(), cmd, policy, pane.Request{Phase: "test-evidence"})
			if err == nil {
				if started != nil {
					started.closePipes()
				}
				t.Fatal("expected a refusal")
			}
			if cmd.Process != nil {
				t.Fatal("no process may be started when visibility fails")
			}
		})
	}
}

type openFailingProvider struct{}

func (o *openFailingProvider) Name() string { return "companion" }
func (o *openFailingProvider) Open(context.Context, pane.Request) (*pane.Session, error) {
	return nil, errors.New("no display available")
}

type emptyProvider struct{}

func (e *emptyProvider) Name() string { return "companion" }
func (e *emptyProvider) Open(context.Context, pane.Request) (*pane.Session, error) {
	return nil, nil
}

type bogusTerminalProvider struct{}

func (b *bogusTerminalProvider) Name() string { return "companion" }
func (b *bogusTerminalProvider) Open(context.Context, pane.Request) (*pane.Session, error) {
	return pane.NewSession("%1", "/nonexistent/nm-pane-device", nil), nil
}

// With visibility off, the chokepoint behaves exactly as it did before: the
// process starts, headless, as the daemon's child.
func TestStartNativeAgentCommand_VisibilityOffStartsHeadlessAsBefore(t *testing.T) {
	cmd := newSleepCommand(t)

	started, err := startNativeAgentCommand(context.Background(), cmd, pane.Policy{}, pane.Request{})
	if err != nil {
		t.Fatalf("visibility off must not change the launch path: %v", err)
	}
	t.Cleanup(func() { started.closePipes() })

	if cmd.Process == nil {
		t.Fatal("the process must have started")
	}
	if started.attachment != nil {
		t.Fatal("no pane must be attached when visibility is off")
	}
}

// Each launch is labelled with the phase it serves, and each gets its OWN pane -
// including a retry, a fix round, and the fresh-session retry after a failed
// resume, which are exactly the paths the August 2026 breach exercised.
func TestPaneRequestLabelsEveryLaunchDistinctly(t *testing.T) {
	first := paneRequestFor("codex", RunOpts{RunID: "run-1", Purpose: "review"})
	second := paneRequestFor("codex", RunOpts{RunID: "run-1", Purpose: "review-fix"})
	resumeRetry := paneRequestFor("codex", RunOpts{RunID: "run-1", Purpose: "review-fix", SessionFallback: true})

	if first.Phase != "review" || second.Phase != "review-fix" {
		t.Fatalf("phases = %q/%q, want the invocation purposes", first.Phase, second.Phase)
	}
	if first.RunID != "run-1" || first.Agent != "codex" {
		t.Fatalf("unexpected label %+v", first)
	}
	if first.Launch == second.Launch || second.Launch == resumeRetry.Launch {
		t.Fatalf("every launch needs its own pane; got launches %d, %d, %d",
			first.Launch, second.Launch, resumeRetry.Launch)
	}
}

func TestPaneRequestFallsBackToTheStepName(t *testing.T) {
	req := paneRequestFor("claude", RunOpts{RunID: "run-1", StepName: "pr"})
	if req.Phase != "pr" {
		t.Fatalf("phase = %q, want the step name when no purpose is set", req.Phase)
	}
	bare := paneRequestFor("claude", RunOpts{})
	if bare.Phase != "agent" {
		t.Fatalf("phase = %q, want a stable label when neither is set", bare.Phase)
	}
}
