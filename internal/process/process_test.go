package process

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
	"testing"
	"time"
)

func TestStartReapsExitedChild(t *testing.T) {
	cmd := exec.Command("sh", "-c", "exit 0")
	pid, err := Start(cmd)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if pid <= 0 {
		t.Fatalf("pid = %d", pid)
	}
	// Não chamar cmd.Wait aqui: o reaper é o dono do Wait.
	deadline := time.Now().Add(5 * time.Second)
	for {
		err := syscall.Kill(pid, 0)
		if errors.Is(err, syscall.ESRCH) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("filho %d não foi recolhido: Kill(pid, 0) = %v", pid, err)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestStartPropagatesStartError(t *testing.T) {
	cmd := exec.Command("/caminho/que/nao/existe/aiw-test")
	pid, err := Start(cmd)
	if err == nil {
		t.Fatal("Start deveria falhar para binário inexistente")
	}
	if pid != 0 {
		t.Fatalf("pid = %d, quer 0", pid)
	}
}

func TestAliveRejectsNonPositivePID(t *testing.T) {
	for _, pid := range []int{0, -1} {
		if Alive(pid) {
			t.Fatalf("Alive(%d) = true", pid)
		}
	}
}

func TestAliveSelf(t *testing.T) {
	if !Alive(os.Getpid()) {
		t.Fatal("Alive(próprio PID) = false")
	}
}
