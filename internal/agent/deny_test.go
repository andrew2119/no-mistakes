package agent

import (
	"errors"
	"strings"
	"testing"

	"github.com/kunchenguid/no-mistakes/internal/agentpolicy"
	"github.com/kunchenguid/no-mistakes/internal/types"
)

func denyPolicy(t *testing.T, names ...string) agentpolicy.Deny {
	t.Helper()
	d, err := agentpolicy.NewDeny(names)
	if err != nil {
		t.Fatalf("NewDeny(%v): %v", names, err)
	}
	return d
}

// The creation backstop: even a caller that skipped config.ResolveAgent, or
// passed a hard-coded name, must not obtain an adapter for a denied provider.
// No adapter value means no exec.Command and no ACP shim can follow.
func TestNewWithOptions_DeniedAgentIsRefusedBeforeConstruction(t *testing.T) {
	names := []types.AgentName{
		types.AgentClaude,
		types.AgentCodex,
		types.AgentRovoDev,
		types.AgentOpenCode,
		types.AgentPi,
		types.AgentCopilot,
		types.AgentCursor,
		"acp:gemini",
	}
	for _, name := range names {
		t.Run(string(name), func(t *testing.T) {
			opts := Options{Deny: denyPolicy(t, string(name))}

			ag, err := NewWithOptions(name, "/usr/local/bin/"+string(name), nil, opts)

			if err == nil {
				t.Fatalf("NewWithOptions(%q) must refuse a denied provider", name)
			}
			if ag != nil {
				t.Fatalf("NewWithOptions(%q) must not return an adapter when denied", name)
			}
			var denied *agentpolicy.DeniedError
			if !errors.As(err, &denied) {
				t.Fatalf("refusal must be a *agentpolicy.DeniedError, got %T: %v", err, err)
			}
		})
	}
}

// A provider has several spellings; denying the native name must also refuse
// the ACP form that drives the same executable.
func TestNewWithOptions_DeniedProviderCannotBeReachedByItsACPSpelling(t *testing.T) {
	opts := Options{Deny: denyPolicy(t, "codex")}

	ag, err := NewWithOptions("acp:codex", "acpx", nil, opts)

	if err == nil || ag != nil {
		t.Fatalf("acp:codex must be refused under a codex deny (agent=%v err=%v)", ag, err)
	}
}

func TestNewWithOptions_RefusalNamesTheAgentAndPolicySource(t *testing.T) {
	opts := Options{Deny: denyPolicy(t, "codex")}

	_, err := NewWithOptions(types.AgentCodex, "codex", nil, opts)
	if err == nil {
		t.Fatal("expected refusal")
	}
	for _, want := range []string{`"codex"`, "denied_agents", "operator policy"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("refusal %q must mention %q", err, want)
		}
	}
}

func TestNewWithOptions_AllowedAgentsAreUnaffectedByADeny(t *testing.T) {
	opts := Options{Deny: denyPolicy(t, "codex")}

	ag, err := NewWithOptions(types.AgentClaude, "claude", nil, opts)
	if err != nil {
		t.Fatalf("an allowed provider must still be constructible: %v", err)
	}
	if ag == nil || ag.Name() != "claude" {
		t.Fatalf("unexpected agent %v", ag)
	}
	t.Cleanup(func() { _ = ag.Close() })
}

// An unconfigured machine must behave exactly as it did before this contract.
func TestNewWithOptions_EmptyDenyChangesNothing(t *testing.T) {
	ag, err := New(types.AgentCodex, "codex", nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if ag == nil || ag.Name() != "codex" {
		t.Fatalf("unexpected agent %v", ag)
	}
	t.Cleanup(func() { _ = ag.Close() })
}

// The deny must be evaluated before the unknown-agent branch, so a denied name
// this build does not recognize is still reported as a policy refusal.
func TestNewWithOptions_DeniedUnknownProviderIsAPolicyRefusal(t *testing.T) {
	opts := Options{Deny: denyPolicy(t, "some-future-agent")}

	_, err := NewWithOptions("some-future-agent", "some-future-agent", nil, opts)
	if err == nil {
		t.Fatal("expected refusal")
	}
	var denied *agentpolicy.DeniedError
	if !errors.As(err, &denied) {
		t.Fatalf("expected a policy refusal, got %T: %v", err, err)
	}
}
