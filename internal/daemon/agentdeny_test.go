package daemon

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/kunchenguid/no-mistakes/internal/agent"
	"github.com/kunchenguid/no-mistakes/internal/agentpolicy"
	"github.com/kunchenguid/no-mistakes/internal/config"
	"github.com/kunchenguid/no-mistakes/internal/types"
)

// recordingLookPath resolves every probed binary and records what was probed,
// so a test can prove a denied provider was never even looked up - the
// strongest available evidence that no process creation could have followed.
func recordingLookPath(probed *[]string) func(string) (string, error) {
	return func(bin string) (string, error) {
		*probed = append(*probed, bin)
		return "/fake/bin/" + bin, nil
	}
}

func denyList(t *testing.T, names ...string) agentpolicy.Deny {
	t.Helper()
	d, err := agentpolicy.NewDeny(names)
	if err != nil {
		t.Fatalf("NewDeny(%v): %v", names, err)
	}
	return d
}

func assertPolicyRefusal(t *testing.T, err error, agentName string) {
	t.Helper()
	if err == nil {
		t.Fatal("expected the run to be refused by operator policy")
	}
	var denied *agentpolicy.DeniedError
	if !errors.As(err, &denied) {
		t.Fatalf("refusal must be a *agentpolicy.DeniedError, got %T: %v", err, err)
	}
	if !strings.Contains(err.Error(), agentName) || !strings.Contains(err.Error(), "denied_agents") {
		t.Fatalf("refusal %q must name the denied agent and the policy source", err)
	}
}

// The August 2026 breach shape, at the daemon wiring: a target repository's
// trusted default-branch config selects codex (config.Merge lets a repo's
// `agent` overwrite the operator's), and the run must be refused before the
// codex binary is even located.
func TestNewPipelineAgent_RepoSelectedDeniedAgentNeverReachesProcessCreation(t *testing.T) {
	global := config.DefaultGlobalConfig()
	global.Agent = types.AgentClaude
	global.DeniedAgents = []string{"codex"}
	cfg := config.Merge(global, &config.RepoConfig{Agent: types.AgentCodex})

	var probed []string
	ag, err := newPipelineAgent(context.Background(), cfg, recordingLookPath(&probed))

	assertPolicyRefusal(t, err, "codex")
	if ag != nil {
		t.Fatal("no agent may be constructed for a denied provider")
	}
	for _, bin := range probed {
		if strings.Contains(bin, "codex") {
			t.Fatalf("the denied provider's binary must never be probed, probed %v", probed)
		}
	}
}

// The ACP spelling drives the same executable, so it must be refused too.
func TestNewPipelineAgent_DeniedProviderCannotBeReachedByItsACPSpelling(t *testing.T) {
	global := config.DefaultGlobalConfig()
	global.DeniedAgents = []string{"codex"}
	cfg := config.Merge(global, &config.RepoConfig{Agent: "acp:codex"})

	_, err := newPipelineAgent(context.Background(), cfg, fakeLookPath)
	assertPolicyRefusal(t, err, "acp:codex")
}

// A fallback list must not become a bypass. The denied entry is dropped, the
// allowed one runs, and no denied provider survives into the constructed agent.
func TestNewPipelineAgent_DeniedFallbackEntryCannotBeSelected(t *testing.T) {
	global := config.DefaultGlobalConfig()
	global.DeniedAgents = []string{"codex"}
	repo := &config.RepoConfig{
		Agent:  types.AgentCodex,
		Agents: []types.AgentName{types.AgentCodex, types.AgentClaude},
	}
	cfg := config.Merge(global, repo)

	var probed []string
	ag, err := newPipelineAgent(context.Background(), cfg, recordingLookPath(&probed))
	if err != nil {
		t.Fatalf("an allowed fallback member must still run: %v", err)
	}
	t.Cleanup(func() { _ = ag.Close() })

	if ag.Name() != "claude" {
		t.Fatalf("constructed agent = %q, want claude", ag.Name())
	}
	if agent.SupportsSessionProvider(ag, "codex") {
		t.Fatal("a denied provider must not be reachable through the fallback wrapper")
	}
	for _, bin := range probed {
		if strings.Contains(bin, "codex") {
			t.Fatalf("the denied provider's binary must never be probed, probed %v", probed)
		}
	}
	if len(cfg.DeniedAgentsRequested) == 0 {
		t.Fatal("dropping a denied fallback entry must be recorded, not silent")
	}
}

// Every candidate denied is a policy refusal, and it must never degrade into
// "no runnable agent found" (which would read as a missing install) or fall
// through to auto and pick something else.
func TestNewPipelineAgent_EveryCandidateDeniedRefusesOnPolicy(t *testing.T) {
	global := config.DefaultGlobalConfig()
	global.DeniedAgents = []string{"codex"}
	repo := &config.RepoConfig{
		Agent:  types.AgentCodex,
		Agents: []types.AgentName{types.AgentCodex, "acp:codex"},
	}
	cfg := config.Merge(global, repo)

	_, err := newPipelineAgent(context.Background(), cfg, fakeLookPath)
	assertPolicyRefusal(t, err, "codex")
}

// A crash-recovered run rebuilds its agent through the same constructor, so a
// deny added while the run was parked refuses the resume rather than resuming
// into the denied provider. The recovered run's persisted codex fixer session
// is then unreachable by construction: validateRecoveredSessionProviders
// rejects it because no configured adapter can resume that provider.
func TestNewPipelineAgent_RecoveredRunCannotResumeIntoADeniedProvider(t *testing.T) {
	global := config.DefaultGlobalConfig()
	global.DeniedAgents = []string{"codex"}
	cfg := config.Merge(global, &config.RepoConfig{Agent: types.AgentCodex})

	_, err := newPipelineAgent(context.Background(), cfg, fakeLookPath)
	assertPolicyRefusal(t, err, "codex")

	// And with only an allowed provider configured, a persisted codex session
	// has no adapter that can resume it.
	allowed := config.Merge(global, &config.RepoConfig{Agent: types.AgentClaude})
	ag, err := newPipelineAgent(context.Background(), allowed, fakeLookPath)
	if err != nil {
		t.Fatalf("an allowed provider must still run: %v", err)
	}
	t.Cleanup(func() { _ = ag.Close() })
	if agent.SupportsSessionProvider(ag, "codex") {
		t.Fatal("a denied provider's session must not be resumable")
	}
}

// auto must skip denied providers while probing rather than land on one.
func TestNewPipelineAgent_AutoNeverResolvesToADeniedProvider(t *testing.T) {
	global := config.DefaultGlobalConfig()
	global.DeniedAgents = []string{"codex"}
	cfg := config.Merge(global, &config.RepoConfig{Agent: types.AgentAuto})

	var probed []string
	ag, err := newPipelineAgent(context.Background(), cfg, recordingLookPath(&probed))
	if err != nil {
		t.Fatalf("auto must still resolve an allowed provider: %v", err)
	}
	t.Cleanup(func() { _ = ag.Close() })

	if ag.Name() == "codex" {
		t.Fatal("auto resolved to the denied provider")
	}
	for _, bin := range probed {
		if strings.Contains(bin, "codex") {
			t.Fatalf("auto must not probe a denied provider, probed %v", probed)
		}
	}
}

// Backward compatibility: with no deny configured, nothing changes.
func TestNewPipelineAgent_NoDenyLeavesSelectionUnchanged(t *testing.T) {
	cfg := config.Merge(config.DefaultGlobalConfig(), &config.RepoConfig{Agent: types.AgentCodex})

	ag, err := newPipelineAgent(context.Background(), cfg, fakeLookPath)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	t.Cleanup(func() { _ = ag.Close() })
	if ag.Name() != "codex" {
		t.Fatalf("agent = %q, want codex", ag.Name())
	}
}

// The deny must not weaken the gate-neutralization contract: under the trusted
// opt-out, an allowed-but-unverified harness is still refused.
func TestNewPipelineAgent_DenyDoesNotWeakenGateNeutralization(t *testing.T) {
	global := config.DefaultGlobalConfig()
	global.DeniedAgents = []string{"codex"}
	cfg := config.Merge(global, &config.RepoConfig{
		Agent:                  types.AgentOpenCode,
		DisableProjectSettings: true,
	})

	_, err := newPipelineAgent(context.Background(), cfg, fakeLookPath)
	if err == nil {
		t.Fatal("an unverified harness must still be refused under the opt-out")
	}
	if !strings.Contains(err.Error(), "does not neutralize") {
		t.Fatalf("refusal %q must still be the neutralization contract", err)
	}
}
