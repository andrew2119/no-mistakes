package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The credential-hermeticity contract is only worth what its coverage is worth.
// Go has no repository-wide TestMain - TestMain is per package, by language
// design - so "every test process is hermetic" cannot be expressed once in
// code. This test expresses it instead: it enumerates every package that has
// tests and fails if any of them can run without installing the contract.
//
// It is deliberately fail-closed and has no classifier. A new package with
// tests is uncovered until someone wires it, rather than covered until someone
// notices it shells out. That matters because the reach is not obvious from a
// package's name: internal/scm reads ~/.config/gh/hosts.yml directly during
// provider detection, so a package that merely calls into it inherits a real
// credential store without ever naming git or gh.

// hermeticExemptPackages are the packages that must NOT auto-install the
// contract, with the reason. Anything not listed must install it.
var hermeticExemptPackages = map[string]string{
	// The canary has to start from a NON-hermetic process to prove that
	// installing the contract is what neutralizes a hostile environment.
	// Installing it in a TestMain would make every canary assertion vacuous.
	"github.com/kunchenguid/no-mistakes/internal/testenv": "owns and proves the contract; its canary must start non-hermetic",
}

type goListPackage struct {
	ImportPath   string
	Dir          string
	TestGoFiles  []string
	XTestGoFiles []string
}

func TestEveryTestPackageIsCredentialHermetic(t *testing.T) {
	packages := listPackagesWithTests(t)
	if len(packages) < 20 {
		t.Fatalf("found only %d packages with tests; the enumeration is broken", len(packages))
	}

	for _, pkg := range packages {
		if reason, exempt := hermeticExemptPackages[pkg.ImportPath]; exempt {
			if installsHermeticEnvironment(t, pkg) {
				t.Errorf("%s is listed as exempt (%s) but installs the hermetic environment; "+
					"remove it from hermeticExemptPackages or stop installing", pkg.ImportPath, reason)
			}
			continue
		}
		if !installsHermeticEnvironment(t, pkg) {
			t.Errorf("%s has tests but never installs the hermetic credential environment.\n"+
				"Add a TestMain that calls testenv.MustHermetic() (see any hermetic_test.go), "+
				"or justify an entry in hermeticExemptPackages.", pkg.ImportPath)
		}
	}
}

// installsHermeticEnvironment reports whether the package's test sources call
// into internal/testenv to install the contract.
func installsHermeticEnvironment(t *testing.T, pkg goListPackage) bool {
	t.Helper()
	files := append(append([]string{}, pkg.TestGoFiles...), pkg.XTestGoFiles...)
	for _, name := range files {
		data, err := os.ReadFile(filepath.Join(pkg.Dir, name))
		if err != nil {
			t.Fatal(err)
		}
		body := string(data)
		if strings.Contains(body, "testenv.MustHermetic(") || strings.Contains(body, "testenv.Hermetic(") {
			return true
		}
	}
	return false
}

// Build-tagged test files (the e2e suite) are invisible to a default `go list`,
// so they get their own check: the e2e suite is the launch path that starts
// real daemons, and it must not be the one package the contract misses.
func TestBuildTaggedE2ESuiteIsCredentialHermetic(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("internal", "e2e", "main_test.go"))
	if err != nil {
		t.Fatalf("read e2e TestMain: %v", err)
	}
	body := string(data)
	if !strings.Contains(body, "testenv.MustHermetic(") {
		t.Fatal("internal/e2e TestMain must install the hermetic credential environment; " +
			"it spawns real daemons that inherit its environment")
	}
	if strings.Index(body, "testenv.MustHermetic(") > strings.Index(body, "e2edaemon.Open(") {
		t.Error("internal/e2e must install the hermetic environment BEFORE any daemon inventory work")
	}
}

func listPackagesWithTests(t *testing.T) []goListPackage {
	t.Helper()
	cmd := exec.Command("go", "list", "-json", "./...")
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go list: %v", err)
	}
	dec := json.NewDecoder(strings.NewReader(string(out)))
	var packages []goListPackage
	for dec.More() {
		var pkg goListPackage
		if err := dec.Decode(&pkg); err != nil {
			t.Fatalf("decode go list output: %v", err)
		}
		if len(pkg.TestGoFiles)+len(pkg.XTestGoFiles) == 0 {
			continue
		}
		packages = append(packages, pkg)
	}
	return packages
}
