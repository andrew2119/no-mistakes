//go:build unix && !darwin && !linux

package pane

import "testing"

// openTestTTY has no implementation for this unix variant. The contract itself
// is platform-neutral; only allocating a pty for the test is not.
func openTestTTY(t *testing.T) string {
	t.Helper()
	t.Skip("no pty allocation helper for this platform")
	return ""
}
