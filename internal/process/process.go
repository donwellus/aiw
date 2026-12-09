// Package process centraliza o ciclo de vida de processos do daemon: consulta
// de liveness portátil (incluindo zumbis) e spawn com reaper.
package process

import (
	"errors"
	"os/exec"
	"syscall"
)

// Start inicia cmd exatamente uma vez e inicia uma goroutine que recolhe o
// filho com Wait. O chamador continua responsável por Dir, Env, Stdout,
// Stderr e SysProcAttr (incluindo Setsid), mas não deve chamar Release nem
// Wait novamente no mesmo Cmd. O PID é capturado antes de iniciar o reaper.
func Start(cmd *exec.Cmd) (int, error) {
	if err := cmd.Start(); err != nil {
		return 0, err
	}
	pid := cmd.Process.Pid
	go func() {
		_ = cmd.Wait()
	}()
	return pid, nil
}

// Alive informa se pid existe e ainda não encerrou. Processo zumbi conta como
// encerrado. A checagem inicial por Kill(pid, 0) preserva o tratamento de
// EPERM como processo existente; a decisão depende da plataforma.
func Alive(pid int) bool {
	if pid <= 0 {
		return false
	}
	if err := syscall.Kill(pid, 0); err != nil && !errors.Is(err, syscall.EPERM) {
		return false
	}
	return platformAlive(pid)
}
