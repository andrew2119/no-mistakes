package main

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// Two operator contracts ride on agent.Options and share this guard: the agent
// deny policy and the phase-visibility policy. Both are fail-closed only if the
// caller actually hands them over.
//
// The agent-deny contract has two enforcement points: config selection
// (config.(*Config).ResolveAgent) and adapter creation (agent.NewWithOptions).
// The creation point is the one that guarantees "never reaches process
// creation", and it can only fire if the caller actually hands it the policy.
//
// A new launch path that calls agent.NewWithOptions with a bare agent.Options{}
// - or agent.New, which has no Options at all - would compile, pass every
// behavioral test, and silently reopen the hole this contract closed. This
// static scan is the drift check: it is the same technique the repository
// already uses for contracts that cannot be exercised from a unit test
// (TestReleaseWorkflow*, TestCIWorkflow_*, TestDefaultConfigYAML_MatchesGoDefaults).
//
// Scope: production Go sources only. Tests deliberately construct adapters
// without a policy, and the e2e harness swaps in a fake-agent constructor.

var (
	// The invariant is on the Options VALUE, not on the call: internal/cli
	// reaches the constructor through a package-level function variable
	// (newWizardAgent), so scanning for agent.NewWithOptions( alone would miss
	// it. Every agent.Options literal in production code is a launch path.
	agentOptionsLiteral = regexp.MustCompile(`agent\.Options\{`)
	agentNewCall        = regexp.MustCompile(`\bagent\.New\(`)
)

func TestEveryProductionAgentConstructionPassesTheOperatorPolicies(t *testing.T) {
	sites := scanAgentConstructionSites(t)
	// Guard the guard: if the scan stops finding the known launch paths, it has
	// silently stopped protecting anything.
	if len(sites) < 3 {
		t.Fatalf("found only %d production agent.Options literals; the scan is broken "+
			"(expected at least the two daemon sites and the wizard)", len(sites))
	}

	for _, site := range sites {
		if !strings.Contains(site.optionsBlock, "Deny:") {
			t.Errorf("%s:%d builds agent.Options without the operator deny policy.\n"+
				"Every production launch path must set Deny: <config>.AgentDeny, or a denied provider "+
				"can be created here.\nOptions literal:\n%s",
				site.file, site.line, site.optionsBlock)
		}
		if !strings.Contains(site.optionsBlock, "Visibility:") {
			t.Errorf("%s:%d builds agent.Options without the phase-visibility policy.\n"+
				"Every production launch path must set Visibility: <config>.PhaseVisibility, or an "+
				"agent can be launched headless here while the operator requires a pane.\n"+
				"Options literal:\n%s",
				site.file, site.line, site.optionsBlock)
		}
	}
}

// agent.New has no Options parameter, so it can never carry the deny policy. It
// must not appear in production code.
func TestProductionCodeDoesNotUseTheOptionlessAgentConstructor(t *testing.T) {
	for _, file := range productionGoFiles(t) {
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for i, line := range strings.Split(string(data), "\n") {
			code := line
			if idx := strings.Index(code, "//"); idx >= 0 {
				code = code[:idx]
			}
			if agentNewCall.MatchString(code) {
				t.Errorf("%s:%d uses agent.New, which cannot carry the operator deny policy; "+
					"use agent.NewWithOptions with Deny: cfg.AgentDeny", file, i+1)
			}
		}
	}
}

type agentConstructionSite struct {
	file         string
	line         int
	optionsBlock string
}

// scanAgentConstructionSites returns every production agent.Options literal
// together with its body, from the opening brace through the line that closes
// it. A one-line empty literal (agent.Options{}) is reported as its own body,
// which correctly fails the Deny check.
func scanAgentConstructionSites(t *testing.T) []agentConstructionSite {
	t.Helper()
	var sites []agentConstructionSite
	for _, file := range productionGoFiles(t) {
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		lines := strings.Split(string(data), "\n")
		for i, line := range lines {
			if !agentOptionsLiteral.MatchString(line) {
				continue
			}
			end := i
			for end < len(lines) && end < i+30 {
				trimmed := strings.TrimSpace(lines[end])
				if end > i && (strings.HasPrefix(trimmed, "}") || strings.HasPrefix(trimmed, "})")) {
					break
				}
				end++
			}
			sites = append(sites, agentConstructionSite{
				file:         file,
				line:         i + 1,
				optionsBlock: strings.Join(lines[i:min(end+1, len(lines))], "\n"),
			})
		}
	}
	return sites
}

// productionGoFiles lists the repository's non-test Go sources, excluding the
// e2e harness (which installs a fake-agent constructor by design).
func productionGoFiles(t *testing.T) []string {
	t.Helper()
	var files []string
	err := filepath.WalkDir(".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			switch d.Name() {
			case ".git", "bin", "docs", "node_modules", "e2e":
				return fs.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		files = append(files, path)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}
