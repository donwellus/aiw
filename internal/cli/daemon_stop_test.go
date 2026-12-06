package cli

import (
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/control"
)

func TestDaemonStopCommandNoDaemonReturnsNil(t *testing.T) {
	tmp := t.TempDir()
	stopCmd := newDaemonStopCommand(&rootOptions{root: tmp})
	stopCmd.SetArgs([]string{"--timeout", "100ms"})
	stopCmd.SetOut(io.Discard)
	stopCmd.SetErr(io.Discard)
	if err := stopCmd.Execute(); err != nil {
		t.Fatalf("stop sem daemon deveria retornar nil: %v", err)
	}
	if _, err := os.Stat(filepath.Join(tmp, ".aiw", "daemon.json")); !os.IsNotExist(err) {
		t.Fatalf("daemon.json deveria estar ausente: %v", err)
	}
}

func TestDaemonStopCommandExitNonZeroOnDrainTimeout(t *testing.T) {
	if testing.Short() {
		t.Skip("teste de drain leva alguns segundos")
	}
	tmp := t.TempDir()
	proc := exec.Command("sleep", "60")
	if err := proc.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = proc.Process.Kill()
		_ = proc.Wait()
	}()

	cfg := &config.Config{Root: tmp}
	if err := control.WriteDaemonInfo(cfg, control.DaemonInfo{
		PID:       proc.Process.Pid,
		StartedAt: time.Now().UTC(),
		Workers:   1,
	}); err != nil {
		t.Fatal(err)
	}

	stopCmd := newDaemonStopCommand(&rootOptions{root: tmp})
	stopCmd.SetArgs([]string{"--timeout", "200ms"})
	stopCmd.SetOut(io.Discard)
	stopCmd.SetErr(io.Discard)
	err := stopCmd.Execute()
	if err == nil {
		t.Fatal("stop com drain excedido deveria retornar erro (exit != 0)")
	}
	if !strings.Contains(err.Error(), "200ms") {
		t.Fatalf("erro deveria citar o timeout: %v", err)
	}
	if err := proc.Process.Signal(syscall.Signal(0)); err != nil {
		t.Fatalf("processo deveria continuar vivo após timeout sem --force: %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(tmp, ".aiw", "daemon.json")); statErr != nil {
		t.Fatalf("daemon.json deveria ser preservado: %v", statErr)
	}
	if _, statErr := os.Stat(filepath.Join(tmp, ".aiw", "control", "draining.json")); !os.IsNotExist(statErr) {
		t.Fatalf("draining.json deveria ter sido removido: %v", statErr)
	}
}

func TestDaemonStopThenStartAppliesWorkers(t *testing.T) {
	if testing.Short() {
		t.Skip("teste de integração com daemon real")
	}
	moduleRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	binDir := t.TempDir()
	bin := filepath.Join(binDir, "aiw")
	build := exec.Command("go", "build", "-o", bin, "github.com/donwellus/aiw/cmd/aiw")
	build.Dir = moduleRoot
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build: %v: %s", err, out)
	}

	repo := t.TempDir()
	runGitCommand(t, repo, "init", "-b", "main")
	runGitCommand(t, repo, "config", "user.email", "test@example.com")
	runGitCommand(t, repo, "config", "user.name", "Test")
	if err := os.MkdirAll(filepath.Join(repo, ".aiw"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(repo, "tasks"), 0o755); err != nil {
		t.Fatal(err)
	}
	cfgYAML := "default_source: folder\ndefaults:\n  workers: 1\n"
	if err := os.WriteFile(filepath.Join(repo, ".aiw", "config.yaml"), []byte(cfgYAML), 0o644); err != nil {
		t.Fatal(err)
	}

	stopDaemon := func() {
		_, _ = runAiw(t, bin, repo, "daemon", "stop", "--force", "--timeout", "30s")
	}
	defer stopDaemon()

	if out, err := runAiw(t, bin, repo, "daemon", "start", "--workers", "1", "--timeout", "30s"); err != nil {
		t.Fatalf("iniciar workers=1: %v: %s", err, out)
	}
	if got := readDaemonWorkers(t, repo); got != 1 {
		t.Fatalf("workers = %d, quer 1", got)
	}

	if out, err := runAiw(t, bin, repo, "daemon", "stop", "--timeout", "30s"); err != nil {
		t.Fatalf("stop: %v: %s", err, out)
	}
	if _, err := os.Stat(filepath.Join(repo, ".aiw", "daemon.json")); !os.IsNotExist(err) {
		t.Fatalf("daemon.json deveria estar ausente após stop: %v", err)
	}

	if out, err := runAiw(t, bin, repo, "daemon", "start", "--workers", "3", "--timeout", "30s"); err != nil {
		t.Fatalf("iniciar workers=3: %v: %s", err, out)
	}
	if got := readDaemonWorkers(t, repo); got != 3 {
		t.Fatalf("workers = %d, quer 3 (novos args não aplicados)", got)
	}
}

func readDaemonWorkers(t *testing.T, repo string) int {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(repo, ".aiw", "daemon.json"))
	if err != nil {
		t.Fatalf("lendo daemon.json: %v", err)
	}
	var info struct {
		Workers int `json:"workers"`
	}
	if err := json.Unmarshal(data, &info); err != nil {
		t.Fatalf("daemon.json inválido: %v", err)
	}
	return info.Workers
}

func runAiw(t *testing.T, bin, repo string, args ...string) (string, error) {
	t.Helper()
	full := append([]string{"--root", repo}, args...)
	cmd := exec.Command(bin, full...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func runGitCommand(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
}
