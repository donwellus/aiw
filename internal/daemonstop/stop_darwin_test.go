//go:build darwin

package daemonstop

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/draining"
)

// TestZombieDaemonHelper implementa dois papéis do cenário do MCP:
//   - parent: inicia o filho "daemon", imprime CHILD_PID e nunca chama Wait,
//     permanecendo vivo (como o processo do MCP);
//   - child: espera o drain ser criado e sai, virando zumbi do parent.
//
// Só age quando invocado pelos testes abaixo.
func TestZombieDaemonHelper(t *testing.T) {
	mode := os.Getenv("AIW_ZOMBIE_DAEMON_MODE")
	switch mode {
	case "parent":
		drainPath := os.Getenv("AIW_ZOMBIE_DRAIN")
		child := exec.Command(os.Args[0], "-test.run=^TestZombieDaemonHelper$")
		child.Env = setEnv(os.Environ(), "AIW_ZOMBIE_DAEMON_MODE", "child")
		child.Env = setEnv(child.Env, "AIW_ZOMBIE_DRAIN", drainPath)
		child.Stdout = io.Discard
		child.Stderr = io.Discard
		if err := child.Start(); err != nil {
			fmt.Fprintf(os.Stderr, "iniciando filho: %v\n", err)
			os.Exit(1)
		}
		fmt.Printf("CHILD_PID=%d\n", child.Process.Pid)
		_ = os.Stdout.Sync()
		for {
			time.Sleep(time.Second)
		}
	case "child":
		drainPath := os.Getenv("AIW_ZOMBIE_DRAIN")
		for {
			if _, err := os.Stat(drainPath); err == nil {
				os.Exit(0)
			}
			time.Sleep(20 * time.Millisecond)
		}
	default:
		t.Skip("helper de teste; iniciado por TestStopDetectsZombieDaemon")
	}
}

func setEnv(env []string, key, value string) []string {
	prefix := key + "="
	result := make([]string, 0, len(env)+1)
	for _, entry := range env {
		if strings.HasPrefix(entry, prefix) {
			continue
		}
		result = append(result, entry)
	}
	return append(result, prefix+value)
}

func TestStopDetectsZombieDaemon(t *testing.T) {
	cfg := testConfig(t)
	drainPath := draining.Path(cfg.DataDir())

	parent := exec.Command(os.Args[0], "-test.run=^TestZombieDaemonHelper$")
	parent.Env = setEnv(os.Environ(), "AIW_ZOMBIE_DAEMON_MODE", "parent")
	parent.Env = setEnv(parent.Env, "AIW_ZOMBIE_DRAIN", drainPath)
	stdout, err := parent.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	parent.Stderr = os.Stderr
	if err := parent.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = parent.Process.Kill()
		_ = parent.Wait()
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
	writeInfo(t, cfg, childPID)
	if err := syscall.Kill(parent.Process.Pid, 0); err != nil {
		t.Fatalf("helper pai deveria estar vivo: %v", err)
	}

	started := time.Now()
	result, err := Stop(context.Background(), cfg, Options{Timeout: 10 * time.Second})
	elapsed := time.Since(started)
	if err != nil {
		t.Fatalf("Stop: %v (após %s)", err, elapsed)
	}
	if !result.Drained || result.TimedOut {
		t.Fatalf("result = %+v", result)
	}
	if result.Elapsed >= 5*time.Second {
		t.Fatalf("stop esperou o timeout do zumbi: %s", result.Elapsed)
	}
	if draining.Active(cfg.DataDir()) {
		t.Fatal("estado de draining deveria ter sido removido")
	}
	assertStateRemoved(t, cfg)
	if err := syscall.Kill(parent.Process.Pid, 0); err != nil {
		t.Fatalf("helper pai deveria continuar vivo (filho era zumbi de outro processo): %v", err)
	}
}
