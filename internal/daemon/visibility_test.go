package daemon

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/kunchenguid/no-mistakes/internal/config"
	"github.com/kunchenguid/no-mistakes/internal/pane"
	"github.com/kunchenguid/no-mistakes/internal/types"
)

// requireVisibility builds the operator config an operator writes when they
// require every phase to be visible but the companion is not running.
func requireVisibilityWithNoRuntime() *config.GlobalConfig {
	global := config.DefaultGlobalConfig()
	global.PhaseVisibility = config.PhaseVisibilityRaw{
		Mode:   string(pane.ModeRequire),
		Socket: "/nonexistent/nm-companion.sock",
	}
	return global
}

// The run is refused at agent construction, before the pipeline runs a single
// step - so no phase agent is ever created headless.
func TestNewPipelineAgent_RefusesWhenTheVisibleRuntimeIsUnreachable(t *testing.T) {
	cfg := config.Merge(requireVisibilityWithNoRuntime(), &config.RepoConfig{Agent: types.AgentCodex})

	var probed []string
	ag, err := newPipelineAgent(context.Background(), cfg, recordingLookPath(&probed))

	if err == nil {
		_ = ag.Close()
		t.Fatal("a run that requires visibility with no reachable runtime must be refused")
	}
	if ag != nil {
		t.Fatal("no agent may be constructed when visibility cannot be delivered")
	}
	if !errors.Is(err, pane.ErrNotVisible) {
		t.Fatalf("refusal must wrap pane.ErrNotVisible so it is classifiable, got %T: %v", err, err)
	}
	if !strings.Contains(err.Error(), "never falls back to a headless agent") {
		t.Fatalf("refusal %q must state that there is no headless fallback", err)
	}
}

// The refusal reaches step logs and runs.error, so it must not leak where the
// operator's companion lives.
func TestNewPipelineAgent_VisibilityRefusalDoesNotLeakTheSocketPath(t *testing.T) {
	global := requireVisibilityWithNoRuntime()
	cfg := config.Merge(global, &config.RepoConfig{})

	_, err := newPipelineAgent(context.Background(), cfg, fakeLookPath)
	if err == nil {
		t.Fatal("expected a refusal")
	}
	if strings.Contains(err.Error(), global.PhaseVisibility.Socket) {
		t.Fatalf("refusal %q must not embed the companion socket path", err)
	}
}

// A repository selects the agent, but it has no say in whether that agent is
// allowed to run unseen.
func TestNewPipelineAgent_RepoConfigCannotEscapeTheVisibilityRequirement(t *testing.T) {
	global := requireVisibilityWithNoRuntime()

	// Every shape a repository can express: a single agent, a fallback list,
	// and auto.
	repos := []*config.RepoConfig{
		{Agent: types.AgentCodex},
		{Agent: types.AgentClaude, Agents: []types.AgentName{types.AgentClaude, types.AgentCodex}},
		{Agent: types.AgentAuto},
	}
	for _, repo := range repos {
		cfg := config.Merge(global, repo)
		if _, err := newPipelineAgent(context.Background(), cfg, fakeLookPath); err == nil {
			t.Fatalf("repo config %+v escaped the operator's visibility requirement", repo)
		}
	}
}

// A crash-recovered run rebuilds its agent through the same constructor, so a
// resumed run cannot slip past the requirement either.
func TestNewPipelineAgent_RecoveredRunCannotResumeHeadless(t *testing.T) {
	cfg := config.Merge(requireVisibilityWithNoRuntime(), &config.RepoConfig{Agent: types.AgentCodex})

	if _, err := newPipelineAgent(context.Background(), cfg, fakeLookPath); err == nil {
		t.Fatal("a recovered run must be refused rather than resumed headless")
	}
}

// Backward compatibility: with the default policy nothing changes.
func TestNewPipelineAgent_VisibilityOffLeavesLaunchUnchanged(t *testing.T) {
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

// The two operator boundaries are independent and both fail closed. A denied
// agent is refused whether or not visibility is required, and vice versa.
func TestNewPipelineAgent_DenyAndVisibilityAreIndependentBoundaries(t *testing.T) {
	global := requireVisibilityWithNoRuntime()
	global.DeniedAgents = []string{"codex"}
	cfg := config.Merge(global, &config.RepoConfig{Agent: types.AgentCodex})

	_, err := newPipelineAgent(context.Background(), cfg, fakeLookPath)
	if err == nil {
		t.Fatal("a denied agent under a visibility requirement must still be refused")
	}
	// The deny is checked during selection, which happens first, so that is the
	// reason the operator sees. Either refusal is correct; silence is not.
	if !strings.Contains(err.Error(), "denied_agents") && !errors.Is(err, pane.ErrNotVisible) {
		t.Fatalf("refusal %q must come from one of the two operator boundaries", err)
	}
}
