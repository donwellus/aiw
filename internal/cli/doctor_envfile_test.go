package cli

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const envFileDoctorConfig = doctorCodebaseConfig + "env_file: .aiw/env\n"

func writeDoctorEnv(t *testing.T, root, content string, mode os.FileMode) string {
	t.Helper()
	path := filepath.Join(root, ".aiw", "env")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
	return path
}

func ignoreEnvInGit(t *testing.T, root string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(root, ".gitignore"), []byte(".aiw/env\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestDoctorEnvFileNoConfigDoesNotChangeOutput(t *testing.T) {
	root := writeCLIConfig(t, doctorCodebaseConfig)
	initGitRepo(t, root)
	out, err := executeRoot(t, "--root", root, "doctor")
	if err != nil {
		t.Fatalf("doctor: %v\n%s", err, out)
	}
	if strings.Contains(out, "env_file") {
		t.Fatalf("doctor sem env_file não deveria imprimir linha: \n%s", out)
	}
}

func TestDoctorEnvFileOK(t *testing.T) {
	root := writeCLIConfig(t, envFileDoctorConfig)
	const secret = "SEGREDO_DOCTOR_198"
	writeDoctorEnv(t, root, "VAR_B="+secret+"\nVAR_A=1\n", 0o600)
	ignoreEnvInGit(t, root)
	initGitRepo(t, root)

	out, err := executeRoot(t, "--root", root, "doctor")
	if err != nil {
		t.Fatalf("doctor: %v\n%s", err, out)
	}
	if !strings.Contains(out, "ok   env_file: .aiw/env (2 variável(is): VAR_A, VAR_B)") {
		t.Fatalf("doctor sem ok env_file esperado:\n%s", out)
	}
	if strings.Contains(out, secret) {
		t.Fatalf("doctor vazou valor:\n%s", out)
	}
}

func TestDoctorEnvFileOutsideGit(t *testing.T) {
	t.Run("existente valido 0600", func(t *testing.T) {
		root := writeCLIConfig(t, envFileDoctorConfig)
		writeDoctorEnv(t, root, "VAR=valor\n", 0o600)
		out, _ := executeRoot(t, "--root", root, "doctor")
		if !strings.Contains(out, "ok   env_file: .aiw/env") {
			t.Fatalf("doctor fora do git deveria dar ok no env_file:\n%s", out)
		}
		if strings.Contains(out, "fail env_file") {
			t.Fatalf("doctor fora do git não deveria exigir tracked/ignored:\n%s", out)
		}
	})
	t.Run("permissao ainda falha fora do git", func(t *testing.T) {
		root := writeCLIConfig(t, envFileDoctorConfig)
		writeDoctorEnv(t, root, "VAR=valor\n", 0o644)
		out, _ := executeRoot(t, "--root", root, "doctor")
		if !strings.Contains(out, "fail env_file:") || !strings.Contains(out, "0600") {
			t.Fatalf("doctor deveria falhar permissão fora do git:\n%s", out)
		}
	})
}

func TestDoctorEnvFileFailures(t *testing.T) {
	const secret = "SEGREDO_DOCTOR_FAIL_198"
	cases := []struct {
		name  string
		setup func(t *testing.T, root string)
		want  []string
	}{
		{
			name:  "ausente",
			setup: func(t *testing.T, root string) { ignoreEnvInGit(t, root) },
			want:  []string{"fail env_file:", "não encontrado"},
		},
		{
			name: "invalido",
			setup: func(t *testing.T, root string) {
				writeDoctorEnv(t, root, "OK=1\nLINHA_SEM_IGUAL "+secret+"\n", 0o600)
				ignoreEnvInGit(t, root)
			},
			want: []string{"fail env_file:", "esperado CHAVE=valor"},
		},
		{
			name: "chave invalida",
			setup: func(t *testing.T, root string) {
				writeDoctorEnv(t, root, "BAD KEY="+secret+"\n", 0o600)
				ignoreEnvInGit(t, root)
			},
			want: []string{"fail env_file:", "chave inválida"},
		},
		{
			name:  "rastreado",
			setup: func(t *testing.T, root string) {},
			want:  []string{"fail env_file:", "rastreado"},
		},
		{
			name: "nao ignorado",
			setup: func(t *testing.T, root string) {
				writeDoctorEnv(t, root, "VAR="+secret+"\n", 0o600)
			},
			want: []string{"fail env_file:", "não é ignorado"},
		},
		{
			name: "permissao 0644",
			setup: func(t *testing.T, root string) {
				writeDoctorEnv(t, root, "VAR="+secret+"\n", 0o644)
				ignoreEnvInGit(t, root)
			},
			want: []string{"fail env_file:", "permissão", "0600"},
		},
		{
			name: "permissao 0640",
			setup: func(t *testing.T, root string) {
				writeDoctorEnv(t, root, "VAR="+secret+"\n", 0o640)
				ignoreEnvInGit(t, root)
			},
			want: []string{"fail env_file:", "permissão", "0600"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := writeCLIConfig(t, envFileDoctorConfig)
			if tc.name == "rastreado" {
				writeDoctorEnv(t, root, "VAR="+secret+"\n", 0o600)
				ignoreEnvInGit(t, root)
				initGitRepo(t, root)
				runGitCmd(t, root, "add", "-f", ".aiw/env")
				runGitCmd(t, root, "commit", "-m", "track env")
			} else {
				initGitRepo(t, root)
				tc.setup(t, root)
			}
			out, err := executeRoot(t, "--root", root, "doctor")
			if err == nil {
				t.Fatalf("doctor deveria falhar:\n%s", out)
			}
			for _, fragment := range tc.want {
				if !strings.Contains(out, fragment) {
					t.Fatalf("doctor não imprimiu %q:\n%s", fragment, out)
				}
			}
			if strings.Contains(out, secret) {
				t.Fatalf("doctor vazou valor secreto:\n%s", out)
			}
		})
	}
}

func runGitCmd(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
}
