package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDaemonForegroundRejectsInvalidEnvFileBeforeStart(t *testing.T) {
	cases := []struct {
		name    string
		content string
		write   bool
		frag    string
	}{
		{name: "ausente", frag: "não encontrado"},
		{name: "invalido", write: true, content: "BAD KEY=SEGREDO_DAEMON_198\n", frag: "chave inválida"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := writeCLIConfig(t, envFileDoctorConfig)
			if tc.write {
				if err := os.MkdirAll(filepath.Join(root, ".aiw"), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(root, ".aiw", "env"), []byte(tc.content), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			out, _, err := runCLIStreams(t, "", "--root", root, "daemon")
			if err == nil {
				t.Fatalf("daemon deveria falhar:\n%s", out)
			}
			if !strings.Contains(err.Error(), "env_file") || !strings.Contains(err.Error(), ".aiw/env") || !strings.Contains(err.Error(), tc.frag) {
				t.Fatalf("erro = %v", err)
			}
			if strings.Contains(err.Error(), "SEGREDO_DAEMON_198") {
				t.Fatalf("erro vazou valor: %v", err)
			}
		})
	}
}
