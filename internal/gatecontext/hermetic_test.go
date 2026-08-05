package gatecontext_test

import (
	"os"
	"testing"

	"github.com/kunchenguid/no-mistakes/internal/testenv"
)

// TestMain installs the hermetic credential environment for this package's
// tests. Every package with tests carries this, fail-closed by default, so no
// test process or descendant can discover or request a real credential. The
// contract and its rationale live in internal/testenv;
// TestEveryTestPackageIsCredentialHermetic (repository root) is the drift check.
func TestMain(m *testing.M) {
	cleanup := testenv.MustHermetic()
	code := m.Run()
	cleanup()
	os.Exit(code)
}
