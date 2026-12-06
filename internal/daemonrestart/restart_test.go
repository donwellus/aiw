package daemonrestart

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/control"
)

func TestSpecFromInfo(t *testing.T) {
	spec, err := specFromInfo(control.DaemonInfo{
		PID:     123,
		Binary:  "/usr/local/bin/aiw",
		Args:    []string{"daemon", "--workers", "3"},
		WorkDir: "/tmp/project",
		LogPath: "/tmp/aiw.log",
	})
	if err != nil {
		t.Fatal(err)
	}
	if spec.Binary != "/usr/local/bin/aiw" || len(spec.Args) != 3 || spec.WorkDir != "/tmp/project" || spec.LogPath != "/tmp/aiw.log" {
		t.Fatalf("spec = %+v", spec)
	}
}

func TestRunFailsWithoutDaemonAndReleasesLock(t *testing.T) {
	cfg := &config.Config{Root: t.TempDir()}
	err := Run(cfg, "restart-test", time.Second)
	if err == nil {
		t.Fatal("restart sem daemon deveria falhar")
	}
	state, ok := Latest(cfg)
	if !ok || state.Status != "failed" {
		t.Fatalf("state = %+v ok=%v", state, ok)
	}
	if _, err := os.Stat(filepath.Join(cfg.DataDir(), "control", "restart.lock")); !os.IsNotExist(err) {
		t.Fatalf("lock deveria ter sido liberado: %v", err)
	}
}

func TestFakeDaemonHelper(t *testing.T) {
	if os.Getenv("AIW_FAKE_DAEMON") != "1" {
		return
	}
	root := os.Getenv("AIW_FAKE_ROOT")
	configPath := os.Getenv("AIW_FAKE_CONFIG")
	cfg, err := config.Load(root, configPath)
	if err != nil {
		os.Exit(1)
	}
	data, err := os.ReadFile(cfg.Path)
	if err != nil {
		os.Exit(1)
	}
	sum := sha256.Sum256(data)
	info := control.DaemonInfo{
		PID:        os.Getpid(),
		StartedAt:  time.Now().UTC(),
		Workers:    1,
		Interval:   "1s",
		Root:       cfg.Root,
		ConfigPath: cfg.Path,
		ConfigHash: hex.EncodeToString(sum[:]),
		Binary:     os.Args[0],
		Args:       []string{"-test.run=TestFakeDaemonHelper"},
		WorkDir:    cfg.Root,
		LogPath:    filepath.Join(cfg.DataDir(), "daemon.log"),
	}
	if err := control.WriteDaemonInfo(cfg, info); err != nil {
		os.Exit(1)
	}
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGINT, syscall.SIGTERM)
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-signals:
			os.Exit(0)
		case <-ticker.C:
			_ = control.WriteDaemonInfo(cfg, info)
		}
	}
}

const restartTestConfig = `engines:
  fake:
    driver: fake
defaults:
  engine: fake
sources:
  folder:
    driver: folder
default_source: folder
`

func startFakeDaemon(t *testing.T, cfg *config.Config) *exec.Cmd {
	t.Helper()
	t.Setenv("AIW_FAKE_DAEMON", "1")
	t.Setenv("AIW_FAKE_ROOT", cfg.Root)
	t.Setenv("AIW_FAKE_CONFIG", cfg.Path)
	cmd := exec.Command(os.Args[0], "-test.run=TestFakeDaemonHelper")
	cmd.Env = os.Environ()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
	})
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if _, active := control.DaemonActive(cfg, 5*time.Second); active {
			return cmd
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("daemon fake não publicou heartbeat")
	return nil
}

func TestRestartReloadsValidConfig(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, ".aiw", "config.yaml")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(restartTestConfig), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(root, "")
	if err != nil {
		t.Fatal(err)
	}
	startFakeDaemon(t, cfg)
	oldInfo, ok := control.ReadDaemonInfo(cfg)
	if !ok {
		t.Fatal("daemon antigo sem info")
	}
	if err := Run(cfg, "restart-valid", 20*time.Second); err != nil {
		t.Fatalf("restart válido falhou: %v", err)
	}
	info, active := control.DaemonActive(cfg, 5*time.Second)
	if !active || info.PID == oldInfo.PID {
		t.Fatalf("novo daemon inesperado: %+v ativo=%v", info, active)
	}
	_ = syscall.Kill(info.PID, syscall.SIGTERM)
}

func TestRestartInvalidConfigFails(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, ".aiw", "config.yaml")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(restartTestConfig), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(root, "")
	if err != nil {
		t.Fatal(err)
	}
	startFakeDaemon(t, cfg)
	oldInfo, ok := control.ReadDaemonInfo(cfg)
	if !ok {
		t.Fatal("daemon antigo sem info")
	}
	if err := os.WriteFile(path, []byte(restartTestConfig+"stages:\n  review:\n    engine: inexistente\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := Run(cfg, "restart-invalid", 20*time.Second); err == nil {
		t.Fatal("restart com config inválido deveria falhar")
	}
	current, ok := control.ReadDaemonInfo(cfg)
	if ok && current.PID != oldInfo.PID {
		t.Fatalf("novo daemon publicou heartbeat: %+v", current)
	}
	if state, ok := Latest(cfg); !ok || state.Status != "failed" {
		t.Fatalf("state = %+v ok=%v", state, ok)
	}
	if _, err := os.Stat(filepath.Join(cfg.DataDir(), "control", "restart.lock")); !os.IsNotExist(err) {
		t.Fatalf("lock deveria ter sido liberado: %v", err)
	}
}
