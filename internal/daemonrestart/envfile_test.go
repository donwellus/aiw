package daemonrestart

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/control"
	"github.com/donwellus/aiw/internal/daemonstart"
)

func TestBuildRestartPlanRejectsInvalidEnvFile(t *testing.T) {
	cfg := restartTestConfig(t)
	cfg.EnvFile = ".aiw/env"
	_, err := BuildRestartPlan(cfg, testDaemonInfo("daemon", "--workers", "1"), daemonstart.Options{})
	if err == nil || !strings.Contains(err.Error(), "env_file") || !strings.Contains(err.Error(), ".aiw/env") {
		t.Fatalf("erro = %v", err)
	}
}

func TestRestartInvalidEnvFilePreservesOldDaemon(t *testing.T) {
	cases := []struct {
		name    string
		write   bool
		content string
		frag    string
	}{
		{name: "ausente", frag: "não encontrado"},
		{name: "invalido", write: true, content: "BAD KEY=SEGREDO_RESTART_198\n", frag: "chave inválida"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			path := filepath.Join(root, ".aiw", "config.yaml")
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(fakeDaemonConfigYAML), 0o644); err != nil {
				t.Fatal(err)
			}
			cfg, err := config.Load(root, "")
			if err != nil {
				t.Fatal(err)
			}
			cmd := startFakeDaemon(t, cfg)
			oldInfo, ok := control.ReadDaemonInfo(cfg)
			if !ok {
				t.Fatal("daemon antigo sem info")
			}
			cfg.EnvFile = ".aiw/env"
			if tc.write {
				if err := os.WriteFile(filepath.Join(root, ".aiw", "env"), []byte(tc.content), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			err = Run(cfg, "restart-env-"+tc.name, time.Second, daemonstart.Options{})
			if err == nil {
				t.Fatal("restart deveria falhar")
			}
			if !strings.Contains(err.Error(), "env_file") || !strings.Contains(err.Error(), ".aiw/env") || !strings.Contains(err.Error(), tc.frag) {
				t.Fatalf("erro = %v", err)
			}
			if strings.Contains(err.Error(), "SEGREDO_RESTART_198") {
				t.Fatalf("erro vazou valor: %v", err)
			}
			state, hasState := Latest(cfg)
			if !hasState || state.Status != "failed" {
				t.Fatalf("state = %+v ok=%v", state, hasState)
			}
			if err := syscall.Kill(oldInfo.PID, 0); err != nil {
				t.Fatalf("daemon antigo não deveria ser sinalizado: %v", err)
			}
			if current, active := control.DaemonActive(cfg, 5*time.Second); !active || current.PID != oldInfo.PID {
				t.Fatalf("daemon antigo deveria permanecer ativo: %+v ativo=%v", current, active)
			}
			if _, err := os.Stat(filepath.Join(cfg.DataDir(), "draining.json")); os.IsNotExist(err) == false {
				t.Fatalf("drain não deveria ser criado: %v", err)
			}
			_ = cmd
		})
	}
}
