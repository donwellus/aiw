//go:build darwin

package process

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// TestProcessZombieParentHelper é o pai de vida longa do cenário do MCP: ele
// inicia um filho que sai imediatamente, imprime o PID do filho e nunca chama
// Wait, permanecendo vivo. Só age quando invocado pelo teste principal.
func TestProcessZombieParentHelper(t *testing.T) {
	if os.Getenv("AIW_PROCESS_ZOMBIE_PARENT") != "1" {
		t.Skip("helper de teste; iniciado por TestAliveZombieOtherParent")
	}
	child := exec.Command("sh", "-c", "exit 0")
	if err := child.Start(); err != nil {
		fmt.Fprintf(os.Stderr, "iniciando filho: %v\n", err)
		os.Exit(1)
	}
	fmt.Printf("CHILD_PID=%d\n", child.Process.Pid)
	_ = os.Stdout.Sync()
	for {
		time.Sleep(time.Second)
	}
}

func TestAliveZombieOtherParent(t *testing.T) {
	helper := exec.Command(os.Args[0], "-test.run=^TestProcessZombieParentHelper$")
	helper.Env = append(os.Environ(), "AIW_PROCESS_ZOMBIE_PARENT=1")
	stdout, err := helper.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	helper.Stderr = os.Stderr
	if err := helper.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = helper.Process.Kill()
		_ = helper.Wait()
	})

	childPID := 0
	scanner := bufio.NewScanner(stdout)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if strings.HasPrefix(line, "CHILD_PID=") {
			childPID, err = strconv.Atoi(strings.TrimPrefix(line, "CHILD_PID="))
			if err != nil {
				t.Fatalf("PID inválido em %q: %v", line, err)
			}
			break
		}
	}
	if err := scanner.Err(); err != nil {
		t.Fatalf("lendo stdout do helper: %v", err)
	}
	if childPID <= 0 {
		t.Fatalf("child pid = %d", childPID)
	}

	// O filho deve virar zumbi porque o helper é seu pai e nunca chama Wait.
	deadline := time.Now().Add(5 * time.Second)
	for {
		info, err := unix.SysctlKinfoProc("kern.proc.pid", childPID)
		if err != nil {
			if errors.Is(err, unix.ESRCH) {
				break
			}
			t.Fatalf("sysctl kern.proc.pid: %v", err)
		}
		if info.Proc.P_stat == statZombie {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("filho %d não entrou em estado zumbi (state=%d)", childPID, info.Proc.P_stat)
		}
		time.Sleep(20 * time.Millisecond)
	}

	if Alive(childPID) {
		t.Fatalf("Alive(%d) = true para zumbi de outro processo", childPID)
	}
	if err := syscall.Kill(helper.Process.Pid, 0); err != nil {
		t.Fatalf("helper pai deveria continuar vivo: %v", err)
	}
}
