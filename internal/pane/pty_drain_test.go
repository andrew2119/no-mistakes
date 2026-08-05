//go:build unix

package pane

import (
	"os"
	"testing"
)

// drainPTYMaster keeps reading the master so a child writing to the replica can
// never block on a full buffer and wedge the test.
func drainPTYMaster(t *testing.T, master *os.File) {
	t.Helper()
	go func() {
		buf := make([]byte, 4096)
		for {
			if _, err := master.Read(buf); err != nil {
				return
			}
		}
	}()
}
