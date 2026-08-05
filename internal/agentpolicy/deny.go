// Package agentpolicy owns the operator's agent deny policy: the machine-wide
// list of agent providers that must never be selected or launched, whatever a
// target repository's configuration asks for.
//
// It exists as its own package so both halves of the launch path can consult
// one policy without an import cycle: internal/config enforces it during agent
// SELECTION, and internal/agent enforces it again before adapter CREATION.
//
// Why a separate boundary is needed at all: the repo-config trust boundary in
// internal/daemon protects the MAINTAINER of a target repository from a
// contributor's pushed branch, by reading the code-executing selection fields
// (commands.* and agent) from the trusted default branch. It has no concept of
// protecting the OPERATOR of the daemon from the target repository. A repository
// whose trusted default branch says `agent: codex` therefore selects codex on
// the operator's machine, with the operator's credentials, and the operator has
// no field with which to refuse. denied_agents is that field, and it lives only
// in the operator's own global config: RepoConfig deliberately carries no such
// key, so a repository can neither set a deny nor clear one.
package agentpolicy

import (
	"fmt"
	"sort"
	"strings"

	"github.com/kunchenguid/no-mistakes/internal/types"
)

// Deny is a resolved, normalized operator deny policy. The zero value denies
// nothing, so every code path that has no policy configured behaves exactly as
// it did before.
type Deny struct {
	entries []string
}

// DeniedError reports that an agent was refused by operator policy. It names
// the refused agent and the policy source and deliberately carries no
// filesystem path, no configuration value, and no repository identity: the
// refusal is surfaced in step logs, runs.error, and IPC events, which are
// operator-visible but not private.
type DeniedError struct {
	// Agent is the agent name that was refused, as configured.
	Agent string
	// Entry is the denied_agents entry that matched it. It equals Agent
	// whenever the configured name matched the policy entry directly.
	Entry string
}

func (e *DeniedError) Error() string {
	if e == nil {
		return ""
	}
	via := ""
	if !strings.EqualFold(e.Agent, e.Entry) {
		via = fmt.Sprintf(" (it resolves to the denied provider %q)", e.Entry)
	}
	return fmt.Sprintf(
		"agent %q is blocked by operator policy%s: it is listed in denied_agents in the global "+
			"no-mistakes config. Repository configuration cannot override an operator deny; "+
			"remove the entry from denied_agents to allow it again.",
		e.Agent, via)
}

// NewDeny normalizes and validates an operator deny list. Entries are trimmed
// and lower-cased; blanks are rejected rather than ignored so a typo cannot
// quietly shrink the policy, and "auto" is rejected because it names no
// provider - accepting it would turn a targeted deny into a total outage
// reported with a misleading reason.
//
// The returned Deny always carries every entry that DID parse, even when err is
// non-nil. Config loading rejects the whole file on any error, so that only
// matters for a caller that builds the policy by hand: there, ignoring the error
// still leaves the valid entries enforced instead of collapsing a quarantine
// into "deny nothing".
func NewDeny(raw []string) (Deny, error) {
	if len(raw) == 0 {
		return Deny{}, nil
	}
	seen := make(map[string]bool, len(raw))
	entries := make([]string, 0, len(raw))
	var firstErr error
	fail := func(err error) {
		if firstErr == nil {
			firstErr = err
		}
	}
	for i, value := range raw {
		entry := strings.ToLower(strings.TrimSpace(value))
		if entry == "" {
			fail(fmt.Errorf("denied_agents[%d] must not be blank", i))
			continue
		}
		if entry == string(types.AgentAuto) {
			fail(fmt.Errorf(
				"denied_agents[%d] must name a provider, not %q; %q selects whichever provider is "+
					"available, so denying it would refuse every agent",
				i, types.AgentAuto, types.AgentAuto))
			continue
		}
		if seen[entry] {
			continue
		}
		seen[entry] = true
		entries = append(entries, entry)
	}
	sort.Strings(entries)
	return Deny{entries: entries}, firstErr
}

// IsEmpty reports whether the policy denies nothing.
func (d Deny) IsEmpty() bool { return len(d.entries) == 0 }

// Entries returns the normalized deny entries in a stable order.
func (d Deny) Entries() []string {
	out := make([]string, len(d.entries))
	copy(out, d.entries)
	return out
}

// Check returns a *DeniedError when name is refused by policy, else nil.
func (d Deny) Check(name types.AgentName) error {
	if entry, denied := d.Match(name); denied {
		return &DeniedError{Agent: string(name), Entry: entry}
	}
	return nil
}

// Match reports whether name is denied and, if so, which entry matched.
//
// Matching is by resolved provider IDENTITY rather than string equality,
// because one provider has several spellings: a native name ("codex"), the
// explicit ACP form ("acp:codex"), and any first-class ACP alias that drives
// the same target (types.ACPTargetFor). Comparing only the literal strings
// would let a repository route around `denied_agents: [codex]` by asking for
// the ACP spelling of the same executable.
func (d Deny) Match(name types.AgentName) (string, bool) {
	if len(d.entries) == 0 {
		return "", false
	}
	candidate := identityKeys(string(name))
	if len(candidate) == 0 {
		return "", false
	}
	for _, entry := range d.entries {
		for key := range identityKeys(entry) {
			if candidate[key] {
				return entry, true
			}
		}
	}
	return "", false
}

// identityKeys returns every spelling that resolves to the same provider as
// value, so two values denote one provider exactly when their key sets
// intersect.
func identityKeys(value string) map[string]bool {
	normalized := strings.ToLower(strings.TrimSpace(value))
	if normalized == "" {
		return nil
	}
	keys := map[string]bool{normalized: true}
	if target, ok := types.ACPTargetFor(types.AgentName(normalized)); ok {
		target = strings.ToLower(strings.TrimSpace(target))
		if target != "" {
			keys[target] = true
			keys["acp:"+target] = true
		}
	}
	return keys
}
