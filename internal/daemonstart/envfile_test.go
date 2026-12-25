package daemonstart

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestStartRejectsInvalidEnvFileBeforeSideEffects(t *testing.T) {
	cases := []struct {
		name    string
		content string
		write   bool
		frag    string
	}{
		{name: "ausente", frag: "não encontrado"},
		{name: "invalido", content: "BAD KEY=SEGREDO_START_198\n", write: true, frag: "chave inválida"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			cfg := testConfig()
			cfg.Root = root
			cfg.Path = filepath.Join(root, ".aiw", "config.yaml")
			cfg.EnvFile = ".aiw/env"
			if tc.write {
				if err := os.MkdirAll(filepath.Join(root, ".aiw"), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(root, ".aiw", "env"), []byte(tc.content), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			res, err := Start(context.Background(), cfg, Options{})
			if err == nil {
				t.Fatal("Start deveria falhar")
			}
			if res != nil {
				t.Fatalf("res = %+v", res)
			}
			if !strings.Contains(err.Error(), "env_file") || !strings.Contains(err.Error(), ".aiw/env") || !strings.Contains(err.Error(), tc.frag) {
				t.Fatalf("erro = %v", err)
			}
			if strings.Contains(err.Error(), "SEGREDO_START_198") {
				t.Fatalf("erro vazou valor: %v", err)
			}
			if _, statErr := os.Stat(filepath.Join(cfg.DataDir(), "daemon.log")); !errors.Is(statErr, os.ErrNotExist) {
				t.Fatalf("log não deveria ser criado: %v", statErr)
			}
		})
	}
}
