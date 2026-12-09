//go:build linux

package process

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestAliveZombieChild(t *testing.T) {
	cmd := exec.Command("sh", "-c", "exit 0")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	pid := cmd.Process.Pid
	t.Cleanup(func() {
		_ = cmd.Wait()
	})

	deadline := time.Now().Add(5 * time.Second)
	for {
		state, err := procState(pid)
		if err == nil && state == "Z" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("filho %d não entrou em estado Z: state=%q err=%v", pid, state, err)
		}
		time.Sleep(20 * time.Millisecond)
	}

	if Alive(pid) {
		t.Fatalf("Alive(%d) = true para processo zumbi", pid)
	}
}

func procState(pid int) (string, error) {
	data, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "stat"))
	if err != nil {
		return "", err
	}
	fields := strings.Fields(string(data))
	if len(fields) < 3 {
		return "", nil
	}
	return fields[2], nil
}
