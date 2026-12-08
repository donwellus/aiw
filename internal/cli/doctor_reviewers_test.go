package cli

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const reviewersDoctorConfig = `engines:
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
  remote: origin
delivery:
  mode: local
`

func initReviewersGitHubRepo(t *testing.T, config string) string {
	t.Helper()
	root := writeCLIConfig(t, config)
	initGitRepo(t, root)
	bare := filepath.Join(t.TempDir(), "origin.git")
	cliTestGit(t, "", "init", "--bare", bare)
	cliTestGit(t, root, "config", "url."+bare+".insteadOf", "https://github.com/owner/repo.git")
	cliTestGit(t, root, "remote", "add", "origin", "https://github.com/owner/repo.git")
	cliTestGit(t, root, "push", "-u", "origin", "main")
	cliTestGit(t, root, "fetch", "origin")
	cliTestGit(t, root, "remote", "set-head", "origin", "main")
	return root
}

func TestDoctorReviewersDisabled(t *testing.T) {
	root := writeCLIConfig(t, reviewersDoctorConfig)
	initGitRepo(t, root)
	_, logPath := installDoctorGH(t, "exit 1\n")
	out, err := executeRoot(t, "--root", root, "doctor")
	if err != nil {
		t.Fatalf("doctor: %v\n%s", err, out)
	}
	if !strings.Contains(out, "ok   delivery reviewers: desativado") {
		t.Fatalf("linha de reviewers ausente:\n%s", out)
	}
	if _, statErr := os.Stat(logPath); !os.IsNotExist(statErr) {
		t.Fatalf("gh foi chamado com reviewers desativado:\n%s", out)
	}
}

func TestDoctorReviewersList(t *testing.T) {
	config := reviewersDoctorConfig + "  reviewers: [alice, bob]\n"
	root := writeCLIConfig(t, config)
	initGitRepo(t, root)
	out, err := executeRoot(t, "--root", root, "doctor")
	if err != nil {
		t.Fatalf("doctor: %v\n%s", err, out)
	}
	if !strings.Contains(out, "ok   delivery reviewers: lista=alice,bob") {
		t.Fatalf("linha de reviewers ausente:\n%s", out)
	}
}

func TestDoctorReviewersAutoExamples(t *testing.T) {
	config := reviewersDoctorConfig + "  reviewers: auto\n  reviewers_count: 2\n"
	root := initReviewersGitHubRepo(t, config)
	_, logPath := installDoctorGH(t, `case "$*" in
  "api user --jq .login") echo alice ;;
  "pr list"*) echo '[{"number":1,"files":[{"path":"README.md"}],"reviews":[{"author":{"login":"bob"}},{"author":{"login":"carol"}},{"author":{"login":"alice"}}]},{"number":2,"files":[{"path":"README.md"}],"reviews":[{"author":{"login":"bob"}}]}]' ;;
  *) echo '{}' ;;
esac
`)
	out, err := executeRoot(t, "--root", root, "doctor")
	if err != nil {
		t.Fatalf("doctor: %v\n%s", err, out)
	}
	if !strings.Contains(out, "ok   delivery reviewers: auto count=2 exemplos=bob,carol") {
		t.Fatalf("exemplos do auto ausentes:\n%s", out)
	}
	log, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(log), "api user --jq .login") {
		t.Fatalf("doctor não resolveu o autor:\n%s", log)
	}
	if !strings.Contains(string(log), "pr list --state merged --limit 100 --json number,author,files,reviews") {
		t.Fatalf("doctor não consultou o histórico completo:\n%s", log)
	}
}

func TestDoctorReviewersAutoEmpty(t *testing.T) {
	config := reviewersDoctorConfig + "  reviewers: auto\n  reviewers_count: 2\n"
	root := initReviewersGitHubRepo(t, config)
	installDoctorGH(t, `case "$*" in
  "api user --jq .login") echo alice ;;
  "pr list"*) echo '[]' ;;
  *) echo '{}' ;;
esac
`)
	out, err := executeRoot(t, "--root", root, "doctor")
	if err != nil {
		t.Fatalf("doctor: %v\n%s", err, out)
	}
	if !strings.Contains(out, "ok   delivery reviewers: auto count=2 exemplos=none") {
		t.Fatalf("linha de auto vazio ausente:\n%s", out)
	}
}

func TestDoctorReviewersAutoInconclusiveProvider(t *testing.T) {
	config := `engines:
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
  reviewers: auto
  reviewers_count: 2
`
	root := writeCLIConfig(t, config)
	initGitRepo(t, root)
	out, err := executeRoot(t, "--root", root, "doctor")
	if err != nil {
		t.Fatalf("doctor não deveria falhar: %v\n%s", err, out)
	}
	if !strings.Contains(out, "warn delivery reviewers: auto count=2; seleção inconclusiva: provider local não é GitHub") {
		t.Fatalf("aviso inconclusivo ausente:\n%s", out)
	}
	if strings.Contains(out, "fail delivery reviewers") {
		t.Fatalf("reviewers não pode falhar:\n%s", out)
	}
}

func TestDoctorReviewersAutoInconclusiveGhMissing(t *testing.T) {
	config := reviewersDoctorConfig + "  reviewers: auto\n  reviewers_count: 2\n"
	root := initReviewersGitHubRepo(t, config)

	gitPath, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	binDir := t.TempDir()
	if err := os.Symlink(gitPath, filepath.Join(binDir, "git")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir)

	out, err := executeRoot(t, "--root", root, "doctor")
	if err != nil {
		t.Fatalf("doctor não deveria falhar: %v\n%s", err, out)
	}
	if !strings.Contains(out, "warn delivery reviewers: auto count=2; seleção inconclusiva: gh ausente") {
		t.Fatalf("aviso de gh ausente ausente:\n%s", out)
	}
}

func TestDoctorReviewersAutoInconclusiveLogin(t *testing.T) {
	config := reviewersDoctorConfig + "  reviewers: auto\n  reviewers_count: 2\n"
	root := initReviewersGitHubRepo(t, config)
	installDoctorGH(t, `case "$*" in
  "api user --jq .login") echo 'sem login' >&2; exit 1 ;;
  "pr list"*) echo '[{"number":1,"files":[{"path":"README.md"}],"reviews":[{"author":{"login":"bob"}}]}]' ;;
  *) echo '{}' ;;
esac
`)
	out, err := executeRoot(t, "--root", root, "doctor")
	if err != nil {
		t.Fatalf("doctor não deveria falhar: %v\n%s", err, out)
	}
	want := "warn delivery reviewers: auto count=2 exemplos=bob; seleção inconclusiva: login do autor indisponível"
	if !strings.Contains(out, want) {
		t.Fatalf("aviso de login ausente:\n%s", out)
	}
}

func TestDoctorReviewersLineEvenWithoutCodebase(t *testing.T) {
	config := `engines:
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
  path: ./ausente
delivery:
  mode: local
  reviewers: auto
  reviewers_count: 2
`
	root := writeCLIConfig(t, config)
	out, err := executeRoot(t, "--root", root, "doctor")
	if err == nil {
		t.Fatalf("doctor deveria falhar no codebase:\n%s", out)
	}
	if !strings.Contains(out, "warn delivery reviewers: auto count=2; seleção inconclusiva: codebase não resolvido") {
		t.Fatalf("linha de reviewers ausente:\n%s", out)
	}
}
