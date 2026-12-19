//go:build unix

package eval

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func setVerifyTimeouts(t *testing.T, grace, waitDelay time.Duration) {
	t.Helper()
	oldGrace, oldWait := verifyKillGrace, verifyWaitDelay
	verifyKillGrace, verifyWaitDelay = grace, waitDelay
	t.Cleanup(func() {
		verifyKillGrace, verifyWaitDelay = oldGrace, oldWait
	})
}

func waitEvalPIDFile(t *testing.T, path string) int {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		data, err := os.ReadFile(path)
		if err == nil {
			pid, parseErr := strconv.Atoi(strings.TrimSpace(string(data)))
			if parseErr == nil && pid > 0 {
				return pid
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("PID não apareceu em %s: %v", path, err)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func assertEvalPIDGone(t *testing.T, pid int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		err := syscall.Kill(pid, 0)
		if errors.Is(err, syscall.ESRCH) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("descendente %d sobreviveu ao timeout: Kill(pid, 0) = %v", pid, err)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestRunVerifyTimeoutKillsProcessGroup(t *testing.T) {
	setVerifyTimeouts(t, 50*time.Millisecond, 300*time.Millisecond)
	timeout := 200 * time.Millisecond
	dir := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	start := time.Now()
	_, exitCode, err := runVerify(ctx, dir, `sh -c '(sleep 600) & echo $! > child.pid; sleep 600'`)
	elapsed := time.Since(start)
	if limit := timeout + verifyWaitDelay + time.Second; elapsed > limit {
		t.Fatalf("runVerify demorou %s, limite %s", elapsed, limit)
	}
	if exitCode == 0 && err == nil {
		t.Fatal("timeout não pode virar sucesso")
	}

	pid := waitEvalPIDFile(t, filepath.Join(dir, "child.pid"))
	t.Cleanup(func() {
		_ = syscall.Kill(-pid, syscall.SIGKILL)
		_ = syscall.Kill(pid, syscall.SIGKILL)
	})
	assertEvalPIDGone(t, pid)
}

func TestRunVerifyNormallySucceedsAndFails(t *testing.T) {
	dir := t.TempDir()
	out, exitCode, err := runVerify(context.Background(), dir, "printf oi")
	if err != nil || exitCode != 0 || out != "oi" {
		t.Fatalf("sucesso: out=%q exit=%d err=%v", out, exitCode, err)
	}
	out, exitCode, err = runVerify(context.Background(), dir, "printf erro; exit 7")
	if err != nil || exitCode != 7 || out != "erro" {
		t.Fatalf("falha: out=%q exit=%d err=%v", out, exitCode, err)
	}
}
