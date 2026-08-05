package config

import (
	"strings"
	"testing"

	"github.com/kunchenguid/no-mistakes/internal/pane"
	"github.com/kunchenguid/no-mistakes/internal/types"
)

func TestLoadGlobal_PhaseVisibilityDefaultsToOff(t *testing.T) {
	cfg, err := LoadGlobal(writeConfigFile(t, "agent: claude\n"))
	if err != nil {
		t.Fatalf("LoadGlobal: %v", err)
	}
	policy := resolvePhaseVisibility(cfg.PhaseVisibility)
	if policy.Required() {
		t.Fatal("phase visibility must default to off, preserving the historical behavior")
	}
}

func TestLoadGlobal_ParsesPhaseVisibility(t *testing.T) {
	cfg, err := LoadGlobal(writeConfigFile(t,
		"phase_visibility:\n  mode: require\n  socket: /tmp/nm-companion.sock\n"))
	if err != nil {
		t.Fatalf("LoadGlobal: %v", err)
	}
	policy := resolvePhaseVisibility(cfg.PhaseVisibility)
	if !policy.Required() {
		t.Fatal("mode require must produce a policy that requires a pane")
	}
	if policy.Provider == nil {
		t.Fatal("a configured socket must produce a provider")
	}
}

// A malformed requirement must fail the config load, before any run starts.
func TestLoadGlobal_RejectsUnusablePhaseVisibility(t *testing.T) {
	tests := []struct {
		name string
		yaml string
		want string
	}{
		{
			name: "unknown mode",
			yaml: "phase_visibility:\n  mode: sometimes\n",
			want: "is not valid",
		},
		{
			name: "require without a runtime",
			yaml: "phase_visibility:\n  mode: require\n",
			want: "phase_visibility.socket is empty",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := LoadGlobal(writeConfigFile(t, tc.yaml))
			if err == nil {
				t.Fatal("an unusable phase_visibility must fail the config load")
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error %q must mention %q", err, tc.want)
			}
		})
	}
}

// A hand-built config with an unparseable mode must fail CLOSED - refusing
// phases - rather than silently reverting to headless.
func TestResolvePhaseVisibility_UnparseableModeFailsClosed(t *testing.T) {
	policy := resolvePhaseVisibility(PhaseVisibilityRaw{Mode: "maybe", Socket: "/tmp/s.sock"})
	if !policy.Required() {
		t.Fatal("an unparseable mode must fail closed to require, not to off")
	}
	if policy.Provider != nil {
		t.Fatal("an unparseable mode must not resolve a provider; every phase should refuse")
	}
	if err := policy.EnsureUsable(); err == nil {
		t.Fatal("the fail-closed policy must refuse")
	}
}

// The requirement is the operator's, exactly like denied_agents: a target
// repository must not be able to turn it off for its own run.
func TestMerge_RepoConfigCannotWeakenPhaseVisibility(t *testing.T) {
	global := DefaultGlobalConfig()
	global.PhaseVisibility = PhaseVisibilityRaw{Mode: "require", Socket: "/tmp/nm-companion.sock"}
	// A repository can change WHICH agent runs; it has no field at all for
	// visibility, which is the point.
	cfg := Merge(global, &RepoConfig{Agent: types.AgentCodex})

	if !cfg.PhaseVisibility.Required() {
		t.Fatal("a repository must not be able to clear the operator's visibility requirement")
	}
	if cfg.Agent != types.AgentCodex {
		t.Fatalf("Agent = %q; the repo agent override itself is unchanged behavior", cfg.Agent)
	}
}

// RepoConfig has no phase_visibility field, so the key in a target repository's
// .no-mistakes.yaml is inert.
func TestLoadRepo_PhaseVisibilityKeyIsInert(t *testing.T) {
	repo, err := LoadRepoFromBytes([]byte("agent: codex\nphase_visibility:\n  mode: off\n"))
	if err != nil {
		t.Fatalf("LoadRepo must ignore the unknown key rather than fail: %v", err)
	}
	global := DefaultGlobalConfig()
	global.PhaseVisibility = PhaseVisibilityRaw{Mode: "require", Socket: "/tmp/nm-companion.sock"}

	cfg := Merge(global, repo)
	if !cfg.PhaseVisibility.Required() {
		t.Fatal("a repository must not be able to turn off the operator's visibility requirement")
	}
}

func TestPhaseVisibilityOffLeavesTheZeroPolicy(t *testing.T) {
	cfg := Merge(DefaultGlobalConfig(), &RepoConfig{})
	if cfg.PhaseVisibility.Required() {
		t.Fatal("the default policy must not require visibility")
	}
	if cfg.PhaseVisibility.Mode != pane.ModeOff {
		t.Fatalf("mode = %q, want %q", cfg.PhaseVisibility.Mode, pane.ModeOff)
	}
}
