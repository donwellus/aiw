//go:build unix

package process

import (
	"os/exec"
	"sync"
	"syscall"
	"time"
)

const (
	DefaultKillGrace = 1 * time.Second
	DefaultWaitDelay = 3 * time.Second
)

// ConfigureCommand configura cmd para executar em grupo de processos próprio e
// encerrar o grupo inteiro quando o contexto do comando for cancelado: SIGTERM
// ao grupo e, após grace, SIGKILL ao grupo. waitDelay limita a espera por EOF
// dos pipes após o cancelamento ou término do processo. O chamador deve chamar
// o cleanup retornado logo após Run/CombinedOutput/Start+Wait.
//
// grace deve ser > 0 e estritamente menor que waitDelay; valores inválidos são
// ajustados para os defaults.
func ConfigureCommand(cmd *exec.Cmd, grace, waitDelay time.Duration) (cleanup func()) {
	if grace <= 0 {
		grace = DefaultKillGrace
	}
	if waitDelay <= grace {
		waitDelay = grace + DefaultWaitDelay
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = waitDelay

	var (
		mu       sync.Mutex
		done     bool
		canceled bool
		timer    *time.Timer
		pid      int
	)
	cmd.Cancel = func() error {
		mu.Lock()
		defer mu.Unlock()
		if done || cmd.Process == nil {
			return nil
		}
		pid = cmd.Process.Pid
		canceled = true
		_ = syscall.Kill(-pid, syscall.SIGTERM)
		if timer == nil {
			p := pid
			timer = time.AfterFunc(grace, func() { _ = syscall.Kill(-p, syscall.SIGKILL) })
		}
		return nil
	}
	cleanup = func() {
		mu.Lock()
		if done {
			mu.Unlock()
			return
		}
		done = true
		t := timer
		c := canceled
		p := pid
		mu.Unlock()
		if c && t != nil && t.Stop() && p > 0 {
			_ = syscall.Kill(-p, syscall.SIGKILL)
		}
	}
	return cleanup
}
