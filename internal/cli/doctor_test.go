package cli

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/donwellus/aiw/internal/install"
)

func initGitRepo(t *testing.T, dir string) {
	t.Helper()
	run := func(args ...string) {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	run("init", "-b", "main")
	run("config", "user.email", "test@example.com")
	run("config", "user.name", "Test")
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("# repo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", "-A")
	run("commit", "-m", "initial")
}

func TestCoordinatorWarning(t *testing.T) {
	tests := []struct {
		name      string
		status    install.Status
		want      []string
		wantEmpty bool
	}{
		{
			name:   "ausente",
			status: install.Status{},
			want:   []string{"ausente", "aiw install opencode"},
		},
		{
			name:   "sem versão",
			status: install.Status{Installed: true, Current: false},
			want:   []string{"sem versão", "aiw install opencode --force"},
		},
		{
			name:   "desatualizado",
			status: install.Status{Installed: true, Version: "9", ExpectedVersion: "10", Current: false},
			want:   []string{"v9", "v10", "aiw install opencode --force"},
		},
		{
			name:      "atualizado",
			status:    install.Status{Installed: true, Version: "10", ExpectedVersion: "10", Current: true},
			wantEmpty: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			message := coordinatorWarning(tt.status)
			if tt.wantEmpty {
				if message != "" {
					t.Fatalf("message = %q, esperado vazio", message)
				}
				return
			}
			for _, fragment := range tt.want {
				if !strings.Contains(message, fragment) {
					t.Fatalf("mensagem %q não contém %q", message, fragment)
				}
			}
		})
	}
}

// doctorCodebaseConfig fixa claude/opencode como fake: `doctor` valida todos
// os engines configurados, inclusive os defaults adicionados por Normalize;
// sem isso o teste depende de binários externos ausentes no CI.
const doctorCodebaseConfig = `engines:
  fake: {driver: fake}
  claude: {driver: fake}
  opencode: {driver: fake}
defaults:
  engine: fake
telemetry:
  provider: noop
tasks:
  driver: folder
  path: ./tasks
codebase:
  path: .
delivery:
  mode: local
`

func TestDoctorCodebaseOK(t *testing.T) {
	root := writeCLIConfig(t, doctorCodebaseConfig)
	initGitRepo(t, root)
	out, err := executeRoot(t, "--root", root, "doctor")
	if err != nil {
		t.Fatalf("doctor: %v\n%s", err, out)
	}
	for _, fragment := range []string{"ok   codebase: path=", "remote=none", "branch=main", "provider=local"} {
		if !strings.Contains(out, fragment) {
			t.Fatalf("doctor não imprimiu %q:\n%s", fragment, out)
		}
	}
}

func TestDoctorCodebaseWarnsMissingRemote(t *testing.T) {
	config := strings.Replace(doctorCodebaseConfig, "codebase:\n  path: .\n", "codebase:\n  path: .\n  remote: origin\n", 1)
	root := writeCLIConfig(t, config)
	initGitRepo(t, root)
	out, err := executeRoot(t, "--root", root, "doctor")
	if err != nil {
		t.Fatalf("doctor não deveria falhar por warning: %v\n%s", err, out)
	}
	if !strings.Contains(out, `warn codebase: codebase.remote "origin" não existe no repositório; usando entrega local`) {
		t.Fatalf("doctor não avisou remote inexistente:\n%s", out)
	}
	if !strings.Contains(out, "ok   codebase: path=") || !strings.Contains(out, "remote=none") {
		t.Fatalf("doctor deveria resolver local após warning:\n%s", out)
	}
}

func TestDoctorCodebaseFailsNonGit(t *testing.T) {
	root := writeCLIConfig(t, doctorCodebaseConfig)
	out, err := executeRoot(t, "--root", root, "doctor")
	if err == nil {
		t.Fatalf("doctor deveria falhar em root não-git:\n%s", out)
	}
	if !strings.Contains(out, "fail codebase:") {
		t.Fatalf("doctor não imprimiu fail codebase:\n%s", out)
	}
}
