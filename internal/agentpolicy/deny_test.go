package agentpolicy

import (
	"errors"
	"strings"
	"testing"

	"github.com/kunchenguid/no-mistakes/internal/types"
)

func mustDeny(t *testing.T, raw ...string) Deny {
	t.Helper()
	d, err := NewDeny(raw)
	if err != nil {
		t.Fatalf("NewDeny(%v): %v", raw, err)
	}
	return d
}

func TestZeroDenyAllowsEverything(t *testing.T) {
	var d Deny
	if !d.IsEmpty() {
		t.Fatal("zero Deny must be empty so unconfigured machines behave exactly as before")
	}
	for _, name := range []types.AgentName{types.AgentCodex, types.AgentClaude, "acp:codex"} {
		if err := d.Check(name); err != nil {
			t.Fatalf("zero Deny refused %q: %v", name, err)
		}
	}
}

// A provider has several spellings; denying one must deny them all, or a
// repository routes around the policy by asking for the ACP form.
func TestDenyMatchesEveryProviderSpelling(t *testing.T) {
	tests := []struct {
		name      string
		entry     string
		candidate types.AgentName
		denied    bool
	}{
		{"native name", "codex", types.AgentCodex, true},
		{"explicit acp spelling of denied native", "codex", "acp:codex", true},
		{"native spelling of denied acp entry", "acp:codex", types.AgentCodex, true},
		{"case insensitive", "CoDeX", "CODEX", true},
		{"surrounding whitespace", "  codex  ", types.AgentCodex, true},
		{"first-class alias denied by its target", "cursor", "acp:cursor", true},
		{"first-class alias denied by its acp spelling", "acp:cursor", types.AgentCursor, true},
		{"unrelated native provider", "codex", types.AgentClaude, false},
		{"unrelated acp target", "codex", "acp:gemini", false},
		{"prefix is not a match", "codex", "codexish", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			d := mustDeny(t, tc.entry)
			entry, denied := d.Match(tc.candidate)
			if denied != tc.denied {
				t.Fatalf("Match(%q) with entry %q = %v, want %v", tc.candidate, tc.entry, denied, tc.denied)
			}
			if denied && entry == "" {
				t.Fatal("a denial must report which entry matched")
			}
			err := d.Check(tc.candidate)
			if tc.denied != (err != nil) {
				t.Fatalf("Check(%q) err = %v, want denied=%v", tc.candidate, err, tc.denied)
			}
		})
	}
}

func TestCheckReturnsTypedDeniedError(t *testing.T) {
	d := mustDeny(t, "codex")
	err := d.Check(types.AgentCodex)
	var denied *DeniedError
	if !errors.As(err, &denied) {
		t.Fatalf("Check must return *DeniedError so callers can classify it, got %T", err)
	}
	if denied.Agent != "codex" || denied.Entry != "codex" {
		t.Fatalf("unexpected DeniedError %+v", denied)
	}
}

// The refusal is written into step logs, runs.error, and IPC events. It must
// be concrete about what was refused and by which policy, and must not leak the
// operator's paths or configuration values.
func TestRefusalNamesAgentAndPolicySourceWithoutLeakingPaths(t *testing.T) {
	d := mustDeny(t, "codex")
	msg := d.Check(types.AgentCodex).Error()

	for _, want := range []string{`"codex"`, "denied_agents", "operator policy"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("refusal %q must mention %q", msg, want)
		}
	}
	if !strings.Contains(msg, "Repository configuration cannot override an operator deny") {
		t.Fatalf("refusal %q must state that repo config cannot weaken the deny", msg)
	}
	for _, leak := range []string{"/", "\\", "~", ".yaml", "agent_path_override"} {
		if strings.Contains(msg, leak) {
			t.Fatalf("refusal %q leaks %q", msg, leak)
		}
	}
}

func TestRefusalExplainsAnIndirectMatch(t *testing.T) {
	d := mustDeny(t, "codex")
	msg := d.Check("acp:codex").Error()
	if !strings.Contains(msg, `"acp:codex"`) {
		t.Fatalf("refusal %q must name the configured spelling", msg)
	}
	if !strings.Contains(msg, `denied provider "codex"`) {
		t.Fatalf("refusal %q must explain which denied provider it resolves to", msg)
	}
}

func TestNewDenyRejectsUnusableEntries(t *testing.T) {
	tests := []struct {
		name string
		raw  []string
		want string
	}{
		{"blank entry", []string{"codex", "  "}, "must not be blank"},
		{"auto", []string{"auto"}, "must name a provider"},
		{"auto with padding", []string{"  AUTO "}, "must name a provider"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := NewDeny(tc.raw); err == nil {
				t.Fatalf("NewDeny(%v) must fail", tc.raw)
			} else if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("NewDeny(%v) error %q must mention %q", tc.raw, err, tc.want)
			}
		})
	}
}

func TestNewDenyNormalizesAndDeduplicates(t *testing.T) {
	d := mustDeny(t, "Codex", " codex ", "claude")
	got := d.Entries()
	if len(got) != 2 || got[0] != "claude" || got[1] != "codex" {
		t.Fatalf("Entries() = %v, want [claude codex]", got)
	}
	got[0] = "mutated"
	if d.Entries()[0] != "claude" {
		t.Fatal("Entries() must return a copy so callers cannot mutate the policy")
	}
}

// An unknown provider name must still be denyable: the operator may quarantine
// a provider a given build does not know about yet, and refusing to accept the
// entry would leave them with no policy at all.
func TestNewDenyAcceptsProviderNamesThisBuildDoesNotKnow(t *testing.T) {
	d := mustDeny(t, "some-future-agent")
	if err := d.Check("some-future-agent"); err == nil {
		t.Fatal("an unknown but explicitly denied provider must still be refused")
	}
	if err := d.Check(types.AgentClaude); err != nil {
		t.Fatalf("denying an unknown provider must not affect others: %v", err)
	}
}
