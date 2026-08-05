package config

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kunchenguid/no-mistakes/internal/agentpolicy"
	"github.com/kunchenguid/no-mistakes/internal/types"
)

// allAvailable is a lookPath that reports every binary as installed, so a test
// failure can only come from the deny policy and never from availability.
func allAvailable(bin string) (string, error) { return "/usr/local/bin/" + bin, nil }

// recordingLookPath reports every binary as installed and records what was
// probed, so a test can prove a denied provider was never even looked up.
func recordingLookPath(probed *[]string) func(string) (string, error) {
	return func(bin string) (string, error) {
		*probed = append(*probed, bin)
		return "/usr/local/bin/" + bin, nil
	}
}

func denyOf(t *testing.T, names ...string) agentpolicy.Deny {
	t.Helper()
	d, err := agentpolicy.NewDeny(names)
	if err != nil {
		t.Fatalf("NewDeny(%v): %v", names, err)
	}
	return d
}

func assertDenied(t *testing.T, err error, agent string) {
	t.Helper()
	if err == nil {
		t.Fatal("expected a deny refusal, got nil")
	}
	var denied *agentpolicy.DeniedError
	if !errors.As(err, &denied) {
		t.Fatalf("expected *agentpolicy.DeniedError so the refusal is classifiable, got %T: %v", err, err)
	}
	if !strings.Contains(err.Error(), agent) {
		t.Fatalf("refusal %q must name the denied agent %q", err, agent)
	}
	if strings.Contains(err.Error(), "no runnable agent") {
		t.Fatalf("a policy refusal must not be reported as an availability failure: %v", err)
	}
}

// The breach shape: a target repository's trusted default branch says
// `agent: codex`, which config.Merge writes over the operator's own choice.
// The deny must refuse it before any binary is probed.
func TestResolveAgent_SingleDeniedAgentRefusesWithPolicyReason(t *testing.T) {
	var probed []string
	cfg := &Config{Agent: types.AgentCodex, AgentDeny: denyOf(t, "codex")}

	err := cfg.ResolveAgent(context.Background(), recordingLookPath(&probed))

	assertDenied(t, err, "codex")
	if len(probed) != 0 {
		t.Fatalf("a denied agent must be refused before selection probes anything, probed %v", probed)
	}
}

func TestResolveAgent_DeniedACPSpellingCannotBypass(t *testing.T) {
	for _, name := range []types.AgentName{"acp:codex", types.AgentCodex} {
		t.Run(string(name), func(t *testing.T) {
			cfg := &Config{Agent: name, AgentDeny: denyOf(t, "codex")}
			assertDenied(t, cfg.ResolveAgent(context.Background(), allAvailable), string(name))
		})
	}
}

// A fallback list must not become a bypass: the denied entry is dropped, the
// run continues on the first allowed provider, and the drop is never silent.
func TestResolveAgent_DeniedAgentInFallbackListCannotBeChosen(t *testing.T) {
	var probed []string
	cfg := &Config{
		Agents:    []types.AgentName{types.AgentCodex, types.AgentClaude},
		AgentDeny: denyOf(t, "codex"),
	}

	if err := cfg.ResolveAgent(context.Background(), recordingLookPath(&probed)); err != nil {
		t.Fatalf("an allowed fallback must still resolve: %v", err)
	}

	if cfg.Agent != types.AgentClaude {
		t.Fatalf("Agent = %q, want claude", cfg.Agent)
	}
	for _, name := range cfg.Agents {
		if name == types.AgentCodex {
			t.Fatal("a denied provider must never survive into the resolved fallback list")
		}
	}
	for _, bin := range probed {
		if bin == "codex" {
			t.Fatal("a denied provider must not be probed")
		}
	}
	if len(cfg.DeniedAgentsRequested) != 1 || cfg.DeniedAgentsRequested[0] != "codex" {
		t.Fatalf("DeniedAgentsRequested = %v, want [codex] so the substitution is reported, not silent", cfg.DeniedAgentsRequested)
	}
}

// Every candidate denied is a policy refusal, not "nothing was installed".
func TestResolveAgent_AllCandidatesDeniedRefusesWithPolicyReason(t *testing.T) {
	cfg := &Config{
		Agents:    []types.AgentName{types.AgentCodex, "acp:codex"},
		AgentDeny: denyOf(t, "codex"),
	}
	assertDenied(t, cfg.ResolveAgent(context.Background(), allAvailable), "codex")
}

// auto probes providers in order; it must skip denied ones rather than land on
// one, and must not silently fall through to a second denied provider either.
func TestResolveAgent_AutoNeverResolvesToADeniedAgent(t *testing.T) {
	var probed []string
	cfg := &Config{Agent: types.AgentAuto, AgentDeny: denyOf(t, "claude", "codex")}

	if err := cfg.ResolveAgent(context.Background(), recordingLookPath(&probed)); err != nil {
		t.Fatalf("auto must still resolve to an allowed provider: %v", err)
	}

	if denied, _ := cfg.AgentDeny.Match(cfg.Agent); denied != "" {
		t.Fatalf("auto resolved to denied agent %q", cfg.Agent)
	}
	for _, bin := range probed {
		if bin == "codex" || bin == "claude" {
			t.Fatalf("auto probed denied binary %q", bin)
		}
	}
}

func TestResolveAgent_AutoWithEveryProviderDeniedRefusesWithPolicyReason(t *testing.T) {
	all := []string{"claude", "codex", "rovodev", "opencode", "pi", "copilot", "cursor"}
	cfg := &Config{Agent: types.AgentAuto, AgentDeny: denyOf(t, all...)}

	err := cfg.ResolveAgent(context.Background(), allAvailable)
	if err == nil {
		t.Fatal("expected refusal when every candidate is denied")
	}
	if !strings.Contains(err.Error(), "denied_agents") {
		t.Fatalf("refusal %q must name the policy that caused it", err)
	}
}

func TestResolveAgent_EmptyDenyLeavesResolutionUnchanged(t *testing.T) {
	cfg := &Config{Agent: types.AgentCodex}
	if err := cfg.ResolveAgent(context.Background(), allAvailable); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.Agent != types.AgentCodex {
		t.Fatalf("Agent = %q, want codex", cfg.Agent)
	}
}

// config.Merge lets a repository's `agent` overwrite the operator's. It must
// never let a repository touch the deny.
func TestMerge_RepoConfigCannotWeakenOperatorDeny(t *testing.T) {
	global := DefaultGlobalConfig()
	global.Agent = types.AgentClaude
	global.DeniedAgents = []string{"codex"}
	repo := &RepoConfig{Agent: types.AgentCodex}

	cfg := Merge(global, repo)

	if cfg.Agent != types.AgentCodex {
		t.Fatalf("Agent = %q; the repo override itself is unchanged behavior", cfg.Agent)
	}
	if cfg.AgentDeny.IsEmpty() {
		t.Fatal("the operator deny must survive a repo agent override")
	}
	assertDenied(t, cfg.AgentDeny.Check(cfg.Agent), "codex")
}

func TestLoadGlobal_ParsesDeniedAgents(t *testing.T) {
	path := writeConfigFile(t, "denied_agents:\n  - codex\n  - acp:cursor\n")

	cfg, err := LoadGlobal(path)
	if err != nil {
		t.Fatalf("LoadGlobal: %v", err)
	}
	deny, err := agentpolicy.NewDeny(cfg.DeniedAgents)
	if err != nil {
		t.Fatalf("NewDeny: %v", err)
	}
	for _, name := range []types.AgentName{types.AgentCodex, "acp:codex", types.AgentCursor} {
		if err := deny.Check(name); err == nil {
			t.Fatalf("%q must be denied by the loaded policy", name)
		}
	}
}

// A malformed policy must fail the config load, before any run starts, rather
// than resolve to an empty policy that silently denies nothing.
func TestLoadGlobal_RejectsUnusableDeniedAgents(t *testing.T) {
	tests := []struct {
		name string
		yaml string
		want string
	}{
		{"auto", "denied_agents:\n  - auto\n", "must name a provider"},
		{"blank", "denied_agents:\n  - codex\n  - \"  \"\n", "must not be blank"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := LoadGlobal(writeConfigFile(t, tc.yaml))
			if err == nil {
				t.Fatal("expected an unusable denied_agents list to fail the config load")
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error %q must mention %q", err, tc.want)
			}
		})
	}
}

// The deny is operator-only by construction: RepoConfig carries no such field,
// so the key in a target repository's .no-mistakes.yaml is inert.
func TestLoadRepo_DeniedAgentsKeyIsInert(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".no-mistakes.yaml"),
		[]byte("agent: codex\ndenied_agents:\n  - claude\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	repo, err := LoadRepo(dir)
	if err != nil {
		t.Fatalf("LoadRepo must ignore the unknown key rather than fail: %v", err)
	}

	global := DefaultGlobalConfig()
	global.DeniedAgents = []string{"codex"}
	cfg := Merge(global, repo)

	if err := cfg.AgentDeny.Check(types.AgentClaude); err != nil {
		t.Fatalf("a repository must not be able to ADD a deny: %v", err)
	}
	assertDenied(t, cfg.AgentDeny.Check(types.AgentCodex), "codex")
}

func writeConfigFile(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}
