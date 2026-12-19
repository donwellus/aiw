//go:build !unix

package process

import (
	"os/exec"
	"time"
)

const (
	DefaultKillGrace = 1 * time.Second
	DefaultWaitDelay = 3 * time.Second
)

// ConfigureCommand aplica apenas waitDelay em plataformas não-Unix, mantendo o
// cancelamento padrão do exec.CommandContext.
func ConfigureCommand(cmd *exec.Cmd, grace, waitDelay time.Duration) (cleanup func()) {
	if grace <= 0 {
		grace = DefaultKillGrace
	}
	if waitDelay <= grace {
		waitDelay = grace + DefaultWaitDelay
	}
	cmd.WaitDelay = waitDelay
	return func() {}
}
