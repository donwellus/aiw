package cli

import (
	"net/http"
	"net/http/httptest"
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

func TestDoctorPrintsDeliveryLine(t *testing.T) {
	config := strings.Replace(doctorCodebaseConfig, "delivery:\n", "delivery:\n  pr_meta: agent\n  branch_prefix: type\n", 1)
	if config == doctorCodebaseConfig {
		config = doctorCodebaseConfig + "delivery:\n  pr_meta: agent\n  branch_prefix: type\n"
	}
	root := writeCLIConfig(t, config)
	initGitRepo(t, root)
	out, err := executeRoot(t, "--root", root, "doctor")
	if err != nil {
		t.Fatalf("doctor: %v\n%s", err, out)
	}
	fragment := "ok   delivery: mode="
	if !strings.Contains(out, fragment) {
		t.Fatalf("doctor sem linha delivery:\n%s", out)
	}
	for _, part := range []string{"pr_meta=agent", "branch_prefix=type"} {
		if !strings.Contains(out, part) {
			t.Fatalf("doctor sem %q:\n%s", part, out)
		}
	}
}

func linearDoctorConfig(endpoint, states string) string {
	return `engines:
  fake: {driver: fake}
  claude: {driver: fake}
  opencode: {driver: fake}
defaults:
  engine: fake
telemetry:
  provider: noop
tasks:
  driver: linear
  team: ENG
  endpoint: ` + endpoint + `
  api_key_env: LINEAR_TEST_KEY
` + states + `codebase:
  path: .
delivery:
  mode: local
`
}

func TestDoctorLinearStateMapping(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":{"viewer":{"id":"user-1","name":"Tester"},"teams":{"nodes":[{"id":"team-1","key":"ENG"}]}}}`))
	}))
	defer server.Close()
	t.Setenv("LINEAR_TEST_KEY", "test-key")

	t.Run("defaults", func(t *testing.T) {
		root := writeCLIConfig(t, linearDoctorConfig(server.URL, ""))
		initGitRepo(t, root)
		out, err := executeRoot(t, "--root", root, "doctor")
		if err != nil {
			t.Fatalf("doctor: %v\n%s", err, out)
		}
		want := "ok   fonte linear (linear) estados: running=In Progress done=Done failed=Todo pending=Todo canceled=none"
		if !strings.Contains(out, want) {
			t.Fatalf("doctor sem mapeamento %q:\n%s", want, out)
		}
	})

	t.Run("custom", func(t *testing.T) {
		states := `  running_state: Doing
  done_state: Shipped
  failed_state: none
  pending_state: Backlog
  canceled_state: Canceled
`
		root := writeCLIConfig(t, linearDoctorConfig(server.URL, states))
		initGitRepo(t, root)
		out, err := executeRoot(t, "--root", root, "doctor")
		if err != nil {
			t.Fatalf("doctor: %v\n%s", err, out)
		}
		want := "ok   fonte linear (linear) estados: running=Doing done=Shipped failed=none pending=Backlog canceled=Canceled"
		if !strings.Contains(out, want) {
			t.Fatalf("doctor sem mapeamento custom %q:\n%s", want, out)
		}
	})
}

func TestDoctorFolderKeepsSourceLine(t *testing.T) {
	root := writeCLIConfig(t, doctorCodebaseConfig)
	initGitRepo(t, root)
	if err := os.MkdirAll(filepath.Join(root, "tasks"), 0o755); err != nil {
		t.Fatal(err)
	}
	out, err := executeRoot(t, "--root", root, "doctor")
	if err != nil {
		t.Fatalf("doctor: %v\n%s", err, out)
	}
	if !strings.Contains(out, "ok   fonte folder (") {
		t.Fatalf("linha da fonte folder ausente:\n%s", out)
	}
	if strings.Contains(out, "estados:") {
		t.Fatalf("folder não deveria imprimir mapeamento de estados:\n%s", out)
	}
}

func TestDoctorDeliveryPollInterval(t *testing.T) {
	root := writeCLIConfig(t, doctorCodebaseConfig)
	initGitRepo(t, root)
	out, err := executeRoot(t, "--root", root, "doctor")
	if err != nil {
		t.Fatalf("doctor: %v\n%s", err, out)
	}
	if !strings.Contains(out, "delivery.poll_interval: 5m0s") {
		t.Fatalf("doctor sem delivery.poll_interval default:\n%s", out)
	}
	if !strings.Contains(out, "delivery.poll_interval: 5m0s (manual e delegated; reconciliação também em auto)") {
		t.Fatalf("doctor sem menção a manual/delegated/auto:\n%s", out)
	}

	disabled := strings.Replace(doctorCodebaseConfig, "delivery:\n  mode: local\n", "delivery:\n  mode: local\n  poll_interval: 0\n", 1)
	root = writeCLIConfig(t, disabled)
	initGitRepo(t, root)
	out, err = executeRoot(t, "--root", root, "doctor")
	if err != nil {
		t.Fatalf("doctor desligado: %v\n%s", err, out)
	}
	if !strings.Contains(out, "delivery.poll_interval: 0 (desligado)") {
		t.Fatalf("doctor sem linha de poll desligado:\n%s", out)
	}
	if !strings.Contains(out, "delivery.poll_interval: 0 (desligado) para manual e delegated; reconciliação também em auto") {
		t.Fatalf("doctor desligado sem menção a manual/delegated/auto:\n%s", out)
	}
}
