package pipeline

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/source"
	"github.com/donwellus/aiw/internal/telemetry"
)

type prSeamCapture struct {
	Dir   string
	Title string
	Body  string
	Base  string
	Head  string
	Calls int
	URL   string
	Err   error
}

func installPRSeam(p *Pipeline, url string) *prSeamCapture {
	capture := &prSeamCapture{URL: url}
	p.createPRFn = func(ctx context.Context, dir, title, body, base, head string) (string, error) {
		_ = ctx
		capture.Calls++
		capture.Dir = dir
		capture.Title = title
		capture.Body = body
		capture.Base = base
		capture.Head = head
		if capture.Err != nil {
			return "", capture.Err
		}
		return capture.URL, nil
	}
	return capture
}

// installFailingGH coloca um gh falso no PATH que registra a chamada e falha.
// O marker retornado deve permanecer ausente em fluxos que não usam gh.
func installFailingGH(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	marker := filepath.Join(dir, "gh-called")
	script := fmt.Sprintf("#!/bin/sh\ntouch %q\nexit 1\n", marker)
	if err := os.WriteFile(filepath.Join(dir, "gh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return marker
}

// installFakeGH instala um gh fake que devolve a URL para `pr create` e um JSON
// vazio para os demais subcomandos.
func installFakeGHCreate(t *testing.T, prURL string) {
	t.Helper()
	dir := t.TempDir()
	script := fmt.Sprintf(`#!/bin/sh
case "$1 $2" in
  "pr create")
    echo %q
    ;;
  *)
    echo '{}'
    ;;
esac
`, prURL)
	if err := os.WriteFile(filepath.Join(dir, "gh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// installFakeGHStatus instala um gh fake que responde `pr view` com o estado
// OPEN para a branch informada.
func installFakeGHStatus(t *testing.T, branch string) {
	t.Helper()
	dir := t.TempDir()
	script := fmt.Sprintf(`#!/bin/sh
case "$1 $2" in
  "pr view")
    echo '{"state":"OPEN","mergeable":"MERGEABLE","headRefName":%q}'
    ;;
  *)
    echo '{}'
    ;;
esac
`, branch)
	if err := os.WriteFile(filepath.Join(dir, "gh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func setupGitHubPRProject(t *testing.T, sourceName, driver, externalID string) (string, *config.Config, source.Ref, *source.Task, string) {
	t.Helper()
	root, cfg, ref, task := setupProject(t, "    spec: auto\n    plan: auto\n")
	repo := filepath.Join(root, "demo")
	addGitHubRemoteMappedToBare(t, repo, "origin")
	cfg.Codebase.Remote = "origin"
	cfg.Delivery.Mode = DeliveryModePR
	cfg.Delivery.Merge = "manual"
	if sourceName != "" {
		cfg.Sources[sourceName] = config.SourceConfig{Driver: driver}
		cfg.DefaultSource = sourceName
		task.Source = sourceName
		ref.Source = sourceName
	}
	if externalID != "" {
		task.ExternalID = externalID
		ref.ID = externalID
	}
	return root, cfg, ref, task, repo
}

func runPRProject(t *testing.T, cfg *config.Config, ref source.Ref, task *source.Task) (*RunState, *prSeamCapture) {
	t.Helper()
	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()
	seam := installPRSeam(p, "https://github.com/owner/repo/pull/100")
	res, err := p.Run(context.Background(), task, ref, "", Options{AutoApprove: true, DisableWriteBack: true})
	if !errors.Is(err, ErrDeliveryPending) || res == nil || res.Status != "paused" {
		t.Fatalf("Run = %+v, %v", res, err)
	}
	run, err := LoadRun(cfg, res.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if run.DeliveryMode != DeliveryModePR {
		t.Fatalf("DeliveryMode = %q", run.DeliveryMode)
	}
	if run.PRURL != "https://github.com/owner/repo/pull/100" {
		t.Fatalf("PRURL = %q", run.PRURL)
	}
	if run.Delivery == nil || run.Delivery.Kind != "pull_request" {
		t.Fatalf("delivery = %+v", run.Delivery)
	}
	if seam.Calls != 1 {
		t.Fatalf("seam chamado %d vezes", seam.Calls)
	}
	return run, seam
}

func TestLinearTaskWithGitHubCodebaseCreatesPR(t *testing.T) {
	t.Parallel()
	_, cfg, ref, task, _ := setupGitHubPRProject(t, "linear", "linear", "ENG-123")
	_, seam := runPRProject(t, cfg, ref, task)
	if !strings.Contains(seam.Body, "Fixes ENG-123") {
		t.Fatalf("body sem Fixes ENG-123:\n%s", seam.Body)
	}
}

func TestJiraTaskWithGitHubCodebaseCreatesPR(t *testing.T) {
	t.Parallel()
	_, cfg, ref, task, _ := setupGitHubPRProject(t, "jira", "jira", "APP-1")
	_, seam := runPRProject(t, cfg, ref, task)
	if strings.Contains(seam.Body, "Closes #") || strings.Contains(seam.Body, "Fixes ") {
		t.Fatalf("Jira não deveria inventar link de source:\n%s", seam.Body)
	}
}

func TestGitHubTaskWithGitHubCodebaseCreatesPR(t *testing.T) {
	t.Parallel()
	_, cfg, ref, task, _ := setupGitHubPRProject(t, "github", "github", "123")
	_, seam := runPRProject(t, cfg, ref, task)
	if !strings.Contains(seam.Body, "Closes #123") {
		t.Fatalf("body sem Closes #123:\n%s", seam.Body)
	}
}

func TestFolderTaskWithGitHubCodebaseCreatesPR(t *testing.T) {
	t.Parallel()
	_, cfg, ref, task, _ := setupGitHubPRProject(t, "", "", "")
	run, seam := runPRProject(t, cfg, ref, task)
	if seam.Head != run.Branch {
		t.Fatalf("head = %q, esperado %q", seam.Head, run.Branch)
	}
}

func TestCreatePRUsesSeamAfterPush(t *testing.T) {
	t.Parallel()
	_, cfg, ref, task, repo := setupGitHubPRProject(t, "", "", "")
	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()
	seam := installPRSeam(p, "https://github.com/owner/repo/pull/55")

	res, err := p.Run(context.Background(), task, ref, "", Options{AutoApprove: true, DisableWriteBack: true})
	if !errors.Is(err, ErrDeliveryPending) || res == nil {
		t.Fatalf("Run = %+v, %v", res, err)
	}
	run, err := LoadRun(cfg, res.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if seam.Calls != 1 {
		t.Fatalf("seam chamado %d vezes", seam.Calls)
	}
	if seam.Dir != run.Worktree {
		t.Fatalf("dir da seam = %q, esperado %q", seam.Dir, run.Worktree)
	}
	if seam.Title != "feat(fake): metadado de PR" {
		t.Fatalf("title = %q", seam.Title)
	}
	if !strings.Contains(seam.Body, "Tarefa de demonstração") {
		t.Fatalf("body inesperado:\n%s", seam.Body)
	}
	if seam.Base != "main" {
		t.Fatalf("base = %q", seam.Base)
	}
	if seam.Head != run.Branch {
		t.Fatalf("head = %q, esperado %q", seam.Head, run.Branch)
	}
	if run.PRURL != seam.URL {
		t.Fatalf("PRURL = %q", run.PRURL)
	}
	if run.Delivery == nil || run.Delivery.Provider != "github" {
		t.Fatalf("delivery = %+v", run.Delivery)
	}
	head := strings.TrimSpace(runTestGit(t, run.Worktree, "rev-parse", "HEAD"))
	remoteSHA, err := worktreeRemoteSHA(t, repo, "origin", run.Branch)
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(remoteSHA) != head {
		t.Fatalf("branch no bare = %q, esperado %q", remoteSHA, head)
	}
}

func TestCreatePRWithLocalInsteadOfFixture(t *testing.T) {
	_, cfg, ref, task, _ := setupGitHubPRProject(t, "", "", "")
	installFakeGHCreate(t, "https://github.com/owner/repo/pull/66")
	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()

	res, err := p.Run(context.Background(), task, ref, "", Options{AutoApprove: true, DisableWriteBack: true})
	if !errors.Is(err, ErrDeliveryPending) || res == nil {
		t.Fatalf("Run = %+v, %v", res, err)
	}
	run, err := LoadRun(cfg, res.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if run.PRURL != "https://github.com/owner/repo/pull/66" {
		t.Fatalf("PRURL = %q", run.PRURL)
	}
	if run.Delivery == nil || run.Delivery.Provider != "github" || run.Delivery.Kind != "pull_request" {
		t.Fatalf("delivery = %+v", run.Delivery)
	}
}

func TestLocalModeWithGitHubRemotePushes(t *testing.T) {
	root, cfg, ref, task := setupProject(t, "    spec: auto\n    plan: auto\n")
	repo := filepath.Join(root, "demo")
	addGitHubRemoteMappedToBare(t, repo, "origin")
	cfg.Codebase.Remote = "origin"
	cfg.Delivery.Mode = DeliveryModeLocal
	cfg.Delivery.Merge = "auto"
	ghMarker := installFailingGH(t)
	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()

	res, err := p.Run(context.Background(), task, ref, "", Options{AutoApprove: true, DisableWriteBack: true})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	run, err := LoadRun(cfg, res.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if run.DeliveryMode != DeliveryModeLocal || run.CodebaseProvider != "github" {
		t.Fatalf("mode=%q provider=%q", run.DeliveryMode, run.CodebaseProvider)
	}
	if run.Delivery == nil || run.Delivery.Provider != "github" || run.Delivery.Kind != "local" || run.Delivery.Status != "merged" {
		t.Fatalf("delivery = %+v", run.Delivery)
	}
	if run.PRURL != "" {
		t.Fatalf("modo local criou PR %q", run.PRURL)
	}
	localHead := strings.TrimSpace(runTestGit(t, repo, "rev-parse", "main"))
	remoteSHA, err := worktreeRemoteSHA(t, repo, "origin", "main")
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(remoteSHA) != localHead {
		t.Fatalf("main remoto = %q, esperado %q", remoteSHA, localHead)
	}
	if _, err := os.Stat(ghMarker); !os.IsNotExist(err) {
		t.Fatal("gh foi chamado em modo local")
	}
}
