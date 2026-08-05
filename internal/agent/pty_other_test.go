//go:build unix && !darwin && !linux

package agent

import (
	"fmt"
	"os"
)

func grantAndUnlockPTY(*os.File) error { return fmt.Errorf("no pty helper for this platform") }

func ptyReplicaName(*os.File) (string, error) {
	return "", fmt.Errorf("no pty helper for this platform")
}
