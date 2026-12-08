package pipeline

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/source"
	"github.com/donwellus/aiw/internal/telemetry"
)

// installPRReviewersGH instala um gh falso que registra "pwd|args" por chamada
// e responde create/api user/pr list/pr edit. historyJSON alimenta `pr list`.
func installPRReviewersGH(t *testing.T, historyJSON string, failHistory, failEdit bool) string {
	t.Helper()
	dir := t.TempDir()
	logPath := filepath.Join(dir, "gh.log")
	historyPath := filepath.Join(dir, "history.json")
	if err := os.WriteFile(historyPath, []byte(historyJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	listCase := `"pr list") cat "$GH_HISTORY" ;;`
	if failHistory {
		listCase = `"pr list") echo 'falha na consulta de histórico' >&2; exit 1 ;;`
	}
	editCase := `"pr edit") exit 0 ;;`
	if failEdit {
		editCase = `"pr edit") echo 'login inválido' >&2; exit 1 ;;`
	}
	script := fmt.Sprintf(`#!/bin/sh
ARGS=$(printf '%%s' "$*" | tr '\n' ' ')
printf '%%s|%%s\n' "$PWD" "$ARGS" >> "$GH_LOG"
case "$1 $2" in
  "pr create") echo "https://github.com/owner/repo/pull/100" ;;
  "api user") echo "alice" ;;
  %s
  %s
  *) echo '{}' ;;
esac
`, listCase, editCase)
	if err := os.WriteFile(filepath.Join(dir, "gh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GH_LOG", logPath)
	t.Setenv("GH_HISTORY", historyPath)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return logPath
}

func readReviewersGHLog(t *testing.T, path string) []string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		t.Fatal(err)
	}
	var lines []string
	for _, line := range strings.Split(string(data), "\n") {
		if strings.TrimSpace(line) != "" {
			lines = append(lines, line)
		}
	}
	return lines
}

func ghArgs(line string) (cwd, args string) {
	before, after, ok := strings.Cut(line, "|")
	if !ok {
		return "", line
	}
	return before, after
}

func findGHCall(lines []string, fragment string) string {
	for _, line := range lines {
		if strings.Contains(line, fragment) {
			return line
		}
	}
	return ""
}

func runPRWithReviewers(t *testing.T, cfg *config.Config, p *Pipeline, ref source.Ref, task *source.Task, seamURL string) (*RunState, error) {
	t.Helper()
	res, err := p.Run(context.Background(), task, ref, "", Options{AutoApprove: true, DisableWriteBack: true})
	if res == nil {
		t.Fatalf("Run sem resultado: %v", err)
	}
	run, loadErr := LoadRun(cfg, res.RunID)
	if loadErr != nil {
		t.Fatal(loadErr)
	}
	if run.PRURL != seamURL {
		t.Fatalf("PRURL = %q; esperado %q", run.PRURL, seamURL)
	}
	return run, err
}

func TestCreatePRRequestsFixedReviewers(t *testing.T) {
	_, cfg, ref, task, _ := setupGitHubPRProject(t, "", "", "")
	cfg.Delivery.Reviewers = config.ReviewersConfig{Logins: []string{"Alice", "bob"}}
	logPath := installPRReviewersGH(t, `[]`, false, false)
	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()
	installPRSeam(p, "https://github.com/owner/repo/pull/100")

	run, err := runPRWithReviewers(t, cfg, p, ref, task, "https://github.com/owner/repo/pull/100")
	if !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("Run erro = %v; esperado ErrDeliveryPending", err)
	}
	lines := readReviewersGHLog(t, logPath)
	loginCall := findGHCall(lines, "|api user --jq .login")
	if loginCall == "" {
		t.Fatalf("gh api user não foi chamado: %v", lines)
	}
	editCall := findGHCall(lines, "|pr edit https://github.com/owner/repo/pull/100")
	if editCall == "" {
		t.Fatalf("gh pr edit não foi chamado: %v", lines)
	}
	if !strings.Contains(editCall, "--add-reviewer bob") {
		t.Fatalf("bob ausente do pedido: %q", editCall)
	}
	if strings.Contains(strings.ToLower(editCall), "--add-reviewer alice") {
		t.Fatalf("autor não deveria receber pedido: %q", editCall)
	}
	cwd, _ := ghArgs(editCall)
	if cwd != run.Worktree {
		t.Fatalf("cwd do pr edit = %q; esperado %q", cwd, run.Worktree)
	}
}

func TestCreatePRReviewersAutoSelectsFrequent(t *testing.T) {
	_, cfg, ref, task, _ := setupGitHubPRProject(t, "", "", "")
	cfg.Delivery.Reviewers = config.ReviewersConfig{Auto: true}
	cfg.Delivery.ReviewersCount = 2
	history := `[
  {"number":1,"files":[{"path":"README.md"}],"reviews":[
    {"author":{"login":"bob"}},
    {"author":{"login":"alice"}},
    {"author":{"login":"carol"}},
    {"author":{"login":"dependabot[bot]"}}
  ]},
  {"number":2,"files":[{"path":"AIW_FAKE_CHANGE.md"}],"reviews":[
    {"author":{"login":"bob"}},
    {"author":{"login":"carol"}},
    {"author":{"login":"carol"}}
  ]},
  {"number":3,"files":[{"path":"internal/x/y.go"}],"reviews":[
    {"author":{"login":"dave"}},
    {"author":{"login":"dave"}}
  ]},
  {"number":4,"files":[{"path":"README.md"}],"reviews":[
    {"author":{"login":"renovate","is_bot":true}}
  ]}
]`
	logPath := installPRReviewersGH(t, history, false, false)
	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()
	installPRSeam(p, "https://github.com/owner/repo/pull/100")

	_, err := runPRWithReviewers(t, cfg, p, ref, task, "https://github.com/owner/repo/pull/100")
	if !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("Run erro = %v; esperado ErrDeliveryPending", err)
	}
	lines := readReviewersGHLog(t, logPath)
	listCall := findGHCall(lines, "|pr list ")
	if listCall == "" {
		t.Fatalf("gh pr list não foi chamado: %v", lines)
	}
	for _, fragment := range []string{"--state merged", "--limit 100", "--json number,author,files,reviews"} {
		if !strings.Contains(listCall, fragment) {
			t.Fatalf("pr list %q não contém %q", listCall, fragment)
		}
	}
	editCall := findGHCall(lines, "|pr edit ")
	if !strings.Contains(editCall, "--add-reviewer bob --add-reviewer carol") {
		t.Fatalf("seleção auto = %q; esperado bob e carol", editCall)
	}
	for _, excluded := range []string{"alice", "dave", "dependabot", "renovate"} {
		if strings.Contains(strings.ToLower(editCall), excluded) {
			t.Fatalf("revisor excluído %q apareceu em %q", excluded, editCall)
		}
	}
}

func TestCreatePRReviewersAutoEmptyHistory(t *testing.T) {
	_, cfg, ref, task, _ := setupGitHubPRProject(t, "", "", "")
	cfg.Delivery.Reviewers = config.ReviewersConfig{Auto: true}
	cfg.Delivery.ReviewersCount = 2
	logPath := installPRReviewersGH(t, `[]`, false, false)
	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()
	installPRSeam(p, "https://github.com/owner/repo/pull/100")

	run, err := runPRWithReviewers(t, cfg, p, ref, task, "https://github.com/owner/repo/pull/100")
	if !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("Run erro = %v; esperado ErrDeliveryPending", err)
	}
	if call := findGHCall(readReviewersGHLog(t, logPath), "|pr edit "); call != "" {
		t.Fatalf("histórico vazio não deveria pedir review: %q", call)
	}
	if indexOfEvent(readEvents(t, cfg, run.ID), "delivery.reviewers_failed") >= 0 {
		t.Fatal("histórico vazio não deveria gerar evento de falha")
	}
}

func TestCreatePRReviewersFailureDoesNotBlock(t *testing.T) {
	_, cfg, ref, task, _ := setupGitHubPRProject(t, "", "", "")
	cfg.Delivery.Reviewers = config.ReviewersConfig{Logins: []string{"bob"}}
	installPRReviewersGH(t, `[]`, false, true)
	var buf bytes.Buffer
	p := New(cfg)
	p = p.WithLogger(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	p.Telemetry = telemetry.NewRecorder()
	installPRSeam(p, "https://github.com/owner/repo/pull/100")

	run, err := runPRWithReviewers(t, cfg, p, ref, task, "https://github.com/owner/repo/pull/100")
	if !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("Run erro = %v; esperado ErrDeliveryPending", err)
	}
	if run.Status == "failed" || run.Status == "waiting_network" {
		t.Fatalf("status da run = %q; falha de reviewer não pode bloquear", run.Status)
	}
	if run.PRURL == "" {
		t.Fatal("PRURL deveria permanecer preenchido")
	}
	if !strings.Contains(buf.String(), "falha ao pedir revisores") {
		t.Fatalf("log sem aviso de revisores:\n%s", buf.String())
	}
	events := readEvents(t, cfg, run.ID)
	index := indexOfEvent(events, "delivery.reviewers_failed")
	if index < 0 {
		t.Fatal("evento delivery.reviewers_failed ausente")
	}
	event := events[index]
	if event["pr_url"] != run.PRURL {
		t.Fatalf("pr_url = %v; esperado %q", event["pr_url"], run.PRURL)
	}
	if event["source"] != "list" {
		t.Fatalf("source = %v; esperado list", event["source"])
	}
	reviewers, ok := event["reviewers"].([]any)
	if !ok || len(reviewers) != 1 || reviewers[0] != "bob" {
		t.Fatalf("reviewers = %#v; esperado [bob]", event["reviewers"])
	}
	if message, _ := event["error"].(string); !strings.Contains(message, "login inválido") {
		t.Fatalf("error = %#v", event["error"])
	}
}

func TestCreatePRReviewersHistoryFailure(t *testing.T) {
	_, cfg, ref, task, _ := setupGitHubPRProject(t, "", "", "")
	cfg.Delivery.Reviewers = config.ReviewersConfig{Auto: true}
	cfg.Delivery.ReviewersCount = 2
	installPRReviewersGH(t, `[]`, true, false)
	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()
	installPRSeam(p, "https://github.com/owner/repo/pull/100")

	run, err := runPRWithReviewers(t, cfg, p, ref, task, "https://github.com/owner/repo/pull/100")
	if !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("Run erro = %v; esperado ErrDeliveryPending", err)
	}
	if run.Status == "failed" || run.Status == "waiting_network" {
		t.Fatalf("status da run = %q", run.Status)
	}
	events := readEvents(t, cfg, run.ID)
	index := indexOfEvent(events, "delivery.reviewers_failed")
	if index < 0 {
		t.Fatal("evento delivery.reviewers_failed ausente")
	}
	event := events[index]
	if event["source"] != "auto" {
		t.Fatalf("source = %v; esperado auto", event["source"])
	}
	reviewers, ok := event["reviewers"].([]any)
	if !ok || len(reviewers) != 0 {
		t.Fatalf("reviewers = %#v; esperado lista vazia", event["reviewers"])
	}
}

func TestCreatePRWithoutReviewersKeepsGHCreate(t *testing.T) {
	_, cfg, ref, task, _ := setupGitHubPRProject(t, "", "", "")
	logPath := installPRReviewersGH(t, `[]`, false, false)
	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()

	run, err := runPRWithReviewers(t, cfg, p, ref, task, "https://github.com/owner/repo/pull/100")
	if !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("Run erro = %v; esperado ErrDeliveryPending", err)
	}
	lines := readReviewersGHLog(t, logPath)
	if len(lines) != 1 {
		t.Fatalf("default vazio deveria chamar gh só no create: %v", lines)
	}
	_, args := ghArgs(lines[0])
	if !strings.HasPrefix(args, "pr create ") {
		t.Fatalf("chamada = %q; esperado pr create", args)
	}
	for _, fragment := range []string{"--title aiw: Tarefa de demonstração", "--base main", "--head " + run.Branch} {
		if !strings.Contains(args, fragment) {
			t.Fatalf("pr create %q não contém %q", args, fragment)
		}
	}
	for _, forbidden := range []string{"--reviewer", "api user", "pr edit", "pr list"} {
		if strings.Contains(args, forbidden) {
			t.Fatalf("default vazio chamou %q: %q", forbidden, args)
		}
	}
}
