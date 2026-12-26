package pipeline

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/telemetry"
)

func TestResolvePRJSONFileValid(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		raw    string
		title  string
		labels []string
	}{
		{
			name:   "título e labels",
			raw:    `{"title":"feat(delivery): título do artefato","labels":[" aiw ","Bug","bug"]}`,
			title:  "feat(delivery): título do artefato",
			labels: []string{"aiw", "Bug"},
		},
		{
			name:   "labels vazias",
			raw:    `{"title":"chore: x","labels":[]}`,
			title:  "chore: x",
			labels: []string{},
		},
		{
			name:   "labels null",
			raw:    `{"title":"chore: x","labels":null}`,
			title:  "chore: x",
			labels: []string{},
		},
		{
			name:   "labels ausente",
			raw:    `{"title":"chore: x"}`,
			title:  "chore: x",
			labels: []string{},
		},
		{
			name:   "campos desconhecidos ignorados",
			raw:    `{"title":"fix: y","labels":["aiw"],"body":"ignorado","extra":{"a":1}}`,
			title:  "fix: y",
			labels: []string{"aiw"},
		},
		{
			name:   "título aparado",
			raw:    `{"title":"  fix: y  ","labels":[" aiw "]}`,
			title:  "fix: y",
			labels: []string{"aiw"},
		},
		{
			name:   "título com 256 runas",
			raw:    fmt.Sprintf(`{"title":%q}`, strings.Repeat("á", 256)),
			title:  strings.Repeat("á", 256),
			labels: []string{},
		},
		{
			name:   "label com 100 runas",
			raw:    fmt.Sprintf(`{"title":"fix: y","labels":[%q]}`, strings.Repeat("á", 100)),
			title:  "fix: y",
			labels: []string{strings.Repeat("á", 100)},
		},
		{
			name:   "50 labels únicos",
			raw:    fmt.Sprintf(`{"title":"fix: y","labels":%s}`, testPRJSONLabels(50)),
			title:  "fix: y",
			labels: testPRJSONLabelValues(50),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "pr.json")
			if err := os.WriteFile(path, []byte(tc.raw), 0o644); err != nil {
				t.Fatal(err)
			}
			artifact, failure := resolvePRJSONFile(path)
			if !artifact.Valid {
				t.Fatalf("artefato inválido: %+v", failure)
			}
			if artifact.Title != tc.title {
				t.Fatalf("Title = %q; esperado %q", artifact.Title, tc.title)
			}
			if artifact.Labels == nil {
				t.Fatal("Labels não pode ser nil")
			}
			if len(artifact.Labels) != len(tc.labels) {
				t.Fatalf("Labels = %#v; esperado %#v", artifact.Labels, tc.labels)
			}
			for i := range tc.labels {
				if artifact.Labels[i] != tc.labels[i] {
					t.Fatalf("Labels = %#v; esperado %#v", artifact.Labels, tc.labels)
				}
			}
		})
	}
}

func TestResolvePRJSONFileInvalid(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		raw    string
		write  bool
		reason string
	}{
		{name: "ausente", reason: "missing"},
		{name: "arquivo vazio", raw: "", write: true, reason: "empty_file"},
		{name: "apenas whitespace", raw: " \n\t ", write: true, reason: "empty_file"},
		{name: "JSON malformado", raw: `{`, write: true, reason: "invalid_json"},
		{name: "array no topo", raw: `[]`, write: true, reason: "invalid_json"},
		{name: "string no topo", raw: `"texto"`, write: true, reason: "invalid_json"},
		{name: "title com tipo incompatível", raw: `{"title":1}`, write: true, reason: "invalid_json"},
		{name: "labels com tipo incompatível", raw: `{"title":"fix: y","labels":"aiw"}`, write: true, reason: "invalid_json"},
		{name: "item de label com tipo incompatível", raw: `{"title":"fix: y","labels":[1]}`, write: true, reason: "invalid_json"},
		{name: "title vazio", raw: `{"title":""}`, write: true, reason: "title_invalid"},
		{name: "title com espaços", raw: `{"title":"   "}`, write: true, reason: "title_invalid"},
		{name: "title multilinha", raw: `{"title":"a\nb"}`, write: true, reason: "title_invalid"},
		{name: "title com CR", raw: `{"title":"a\rb"}`, write: true, reason: "title_invalid"},
		{name: "title com NUL", raw: `{"title":"a\u0000b"}`, write: true, reason: "title_invalid"},
		{name: "title com 257 runas", raw: fmt.Sprintf(`{"title":%q}`, strings.Repeat("á", 257)), write: true, reason: "title_invalid"},
		{name: "label vazio", raw: `{"title":"fix: y","labels":[""]}`, write: true, reason: "labels_invalid"},
		{name: "label apenas espaços", raw: `{"title":"fix: y","labels":["   "]}`, write: true, reason: "labels_invalid"},
		{name: "label multilinha", raw: `{"title":"fix: y","labels":["a\nb"]}`, write: true, reason: "labels_invalid"},
		{name: "label com CR", raw: `{"title":"fix: y","labels":["a\rb"]}`, write: true, reason: "labels_invalid"},
		{name: "label com NUL", raw: `{"title":"fix: y","labels":["a\u0000b"]}`, write: true, reason: "labels_invalid"},
		{name: "label com 101 runas", raw: fmt.Sprintf(`{"title":"fix: y","labels":[%q]}`, strings.Repeat("á", 101)), write: true, reason: "labels_invalid"},
		{name: "51 labels únicos", raw: fmt.Sprintf(`{"title":"fix: y","labels":%s}`, testPRJSONLabels(51)), write: true, reason: "labels_invalid"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "pr.json")
			if tc.write {
				if err := os.WriteFile(path, []byte(tc.raw), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			artifact, failure := resolvePRJSONFile(path)
			if artifact.Valid {
				t.Fatalf("artefato deveria ser inválido: %+v", artifact)
			}
			if failure.Reason != tc.reason {
				t.Fatalf("Reason = %q; esperado %q (detail=%q)", failure.Reason, tc.reason, failure.Detail)
			}
		})
	}

	t.Run("diretório no lugar do arquivo", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "pr.json")
		if err := os.MkdirAll(path, 0o755); err != nil {
			t.Fatal(err)
		}
		artifact, failure := resolvePRJSONFile(path)
		if artifact.Valid || failure.Reason != "read_error" {
			t.Fatalf("artefato=%+v failure=%+v; esperado read_error", artifact, failure)
		}
	})
}

func testPRJSONLabelValues(count int) []string {
	labels := make([]string, 0, count)
	for i := 0; i < count; i++ {
		labels = append(labels, fmt.Sprintf("label-%02d", i))
	}
	return labels
}

func testPRJSONLabels(count int) string {
	data, err := json.Marshal(testPRJSONLabelValues(count))
	if err != nil {
		panic(err)
	}
	return string(data)
}

func TestValidateDeliveryTitleRejectsAIWPrefix(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{"", "   ", "a\nb", "aiw: feat: x", "AIW: feat: x", "Aiw: feat: x"} {
		if _, err := validateDeliveryTitle(raw); err == nil {
			t.Fatalf("título %q deveria ser inválido", raw)
		}
	}
	if got, err := validateDeliveryTitle("  feat(scope): ok  "); err != nil || got != "feat(scope): ok" {
		t.Fatalf("título válido = %q, %v", got, err)
	}
}

// installPRLabelsGH instala um gh falso que registra "pwd|args" por chamada.
// Com failEdit, apenas `pr edit` falha.
func installPRLabelsGH(t *testing.T, failEdit bool) string {
	t.Helper()
	dir := t.TempDir()
	logPath := filepath.Join(dir, "gh.log")
	exitCode := 0
	if failEdit {
		exitCode = 1
	}
	script := fmt.Sprintf(`#!/bin/sh
ARGS=$(printf '%%s' "$*" | tr '\n' ' ')
printf '%%s|%%s\n' "$PWD" "$ARGS" >> "$GH_LOG"
if [ "$1 $2" = "pr edit" ]; then
  echo 'falha ao aplicar label' >&2
  exit %d
fi
exit 0
`, exitCode)
	if err := os.WriteFile(filepath.Join(dir, "gh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GH_LOG", logPath)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return logPath
}

// newPRJSONDelivery monta uma run pausada no deliver sobre um codebase GitHub
// real (bare local) e uma alteração não commitada para o deliver commitar.
func newPRJSONDelivery(t *testing.T, runID, mode string, failLabels bool) (*Pipeline, *config.Config, *RunState, *prSeamCapture, string) {
	t.Helper()
	_, cfg, ref, task, _ := setupGitHubPRProject(t, "", "", "")
	cfg.Delivery.Mode = mode
	cfg.Delivery.Merge = "manual"
	run, _ := seedDeliveryRun(t, cfg, task, ref, runID, mode)
	run.CodebaseProvider = "github"
	run.CodebaseRemote = "origin"
	run.BaseBranch = "main"
	if err := SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()
	seam := installPRSeam(p, "https://github.com/owner/repo/pull/109")
	ghLog := installPRLabelsGH(t, failLabels)
	writeTestFile(t, filepath.Join(run.Worktree, "extra-change.txt"), "extra\n")
	return p, cfg, run, seam, ghLog
}

func writePRJSONArtifact(t *testing.T, run *RunState, content string) {
	t.Helper()
	writeTestFile(t, filepath.Join(run.Worktree, ".aiw-run", "pr.json"), content)
}

func deliverWithTrace(t *testing.T, p *Pipeline, run *RunState) error {
	t.Helper()
	if p.Telemetry == nil {
		p.Telemetry = telemetry.NewRecorder()
	}
	trace := p.Telemetry.Start(context.Background(), telemetry.TraceInfo{ID: run.ID, Name: "test.deliver"})
	return p.deliver(context.Background(), run, trace, Options{}, 0)
}

func prJSONDeliveryEvents(t *testing.T, cfg *config.Config, runID string) []map[string]any {
	t.Helper()
	path := filepath.Join(cfg.RunsDir(), runID, "events.jsonl")
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var events []map[string]any
	for _, line := range strings.Split(string(data), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var entry map[string]any
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatalf("evento inválido %q: %v", line, err)
		}
		events = append(events, entry)
	}
	return events
}

func findPRJSONEvent(events []map[string]any, name string) []map[string]any {
	var found []map[string]any
	for _, event := range events {
		if event["name"] == name {
			found = append(found, event)
		}
	}
	return found
}

func TestDeliverPRJSONValidArtifact(t *testing.T) {
	p, cfg, run, seam, ghLog := newPRJSONDelivery(t, "run-prjson-valid", DeliveryModePR, false)
	const title = "feat(delivery): título do artefato"
	writePRJSONArtifact(t, run, `{"title":"feat(delivery): título do artefato","labels":["aiw","delivery"]}`)

	err := deliverWithTrace(t, p, run)
	if !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("deliver = %v; esperado ErrDeliveryPending", err)
	}
	if seam.Calls != 1 {
		t.Fatalf("createPR chamado %d vezes", seam.Calls)
	}
	if seam.Title != title {
		t.Fatalf("título do PR = %q; esperado %q", seam.Title, title)
	}
	if seam.Head != run.Branch {
		t.Fatalf("head = %q; esperado %q", seam.Head, run.Branch)
	}
	if want := p.prBody(run, p.readWork(run, "spec.md")); seam.Body != want {
		t.Fatalf("corpo do PR divergiu:\n%s\nesperado:\n%s", seam.Body, want)
	}
	if subject := strings.TrimSpace(runTestGit(t, run.Worktree, "log", "-1", "--format=%s")); subject != title {
		t.Fatalf("assunto do commit = %q; esperado %q", subject, title)
	}

	lines := readReviewersGHLog(t, ghLog)
	if len(lines) != 1 {
		t.Fatalf("chamadas gh = %v; esperado 1 pr edit", lines)
	}
	cwd, args := ghArgs(lines[0])
	if cwd != run.Worktree {
		t.Fatalf("cwd do pr edit = %q; esperado %q", cwd, run.Worktree)
	}
	wantArgs := "pr edit " + seam.URL + " --add-label aiw --add-label delivery"
	if args != wantArgs {
		t.Fatalf("pr edit = %q; esperado %q", args, wantArgs)
	}
	if fallback := findPRJSONEvent(prJSONDeliveryEvents(t, cfg, run.ID), "delivery.pr_json_fallback"); len(fallback) != 0 {
		t.Fatalf("artefato válido não deveria emitir fallback: %+v", fallback)
	}
	if tracked := runTestGit(t, run.Worktree, "ls-files"); strings.Contains(tracked, ".aiw-run/pr.json") {
		t.Fatalf("pr.json não deveria ser commitado:\n%s", tracked)
	}
}

func TestDeliverPRJSONRetryThenBlock(t *testing.T) {
	cases := []struct {
		name   string
		raw    string
		write  bool
		reason string
	}{
		{name: "ausente", reason: "missing"},
		{name: "vazio", raw: "", write: true, reason: "empty_file"},
		{name: "JSON malformado", raw: `{`, write: true, reason: "invalid_json"},
		{name: "título multilinha", raw: `{"title":"a\nb"}`, write: true, reason: "title_invalid"},
		{name: "título com 257 runas", raw: fmt.Sprintf(`{"title":%q}`, strings.Repeat("á", 257)), write: true, reason: "title_invalid"},
		{name: "label vazio", raw: `{"title":"feat: x","labels":[""]}`, write: true, reason: "labels_invalid"},
		{name: "título aiw", raw: `{"title":"AIW: feat: x"}`, write: true, reason: "title_invalid"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			runID := "run-prjson-retry-" + strings.ReplaceAll(tc.name, " ", "-")
			p, cfg, run, seam, ghLog := newPRJSONDelivery(t, runID, DeliveryModePR, false)
			t.Setenv("AIW_FAKE_PRJSON_RETRY", "missing")
			if tc.write {
				writePRJSONArtifact(t, run, tc.raw)
			}
			headBefore := strings.TrimSpace(runTestGit(t, run.Worktree, "rev-parse", "HEAD"))

			err := deliverWithTrace(t, p, run)
			if !errors.Is(err, ErrDeliveryPending) {
				t.Fatalf("deliver = %v; esperado ErrDeliveryPending", err)
			}
			if headAfter := strings.TrimSpace(runTestGit(t, run.Worktree, "rev-parse", "HEAD")); headAfter != headBefore {
				t.Fatalf("não deveria criar commit: antes=%s depois=%s", headBefore, headAfter)
			}
			if seam.Calls != 0 {
				t.Fatalf("não deveria criar PR: %+v", seam)
			}
			if calls := readReviewersGHLog(t, ghLog); len(calls) != 0 {
				t.Fatalf("não deveria aplicar labels: %v", calls)
			}
			events := prJSONDeliveryEvents(t, cfg, run.ID)
			if got := findPRJSONEvent(events, "delivery.pr_json_retry"); len(got) != 1 {
				t.Fatalf("eventos delivery.pr_json_retry = %d; esperado 1", len(got))
			}
			blocked := findPRJSONEvent(events, "delivery.pr_json_blocked")
			if len(blocked) != 1 {
				t.Fatalf("eventos delivery.pr_json_blocked = %d; esperado 1", len(blocked))
			}
			wantPath := filepath.Join(run.Worktree, ".aiw-run", "pr.json")
			if blocked[0]["pr_json_path"] != wantPath {
				t.Fatalf("pr_json_path = %v; esperado %q", blocked[0]["pr_json_path"], wantPath)
			}
			if blocked[0]["reason"] != tc.reason {
				t.Fatalf("reason = %v; esperado %q", blocked[0]["reason"], tc.reason)
			}
			if blocked[0]["retry_attempted"] != true || blocked[0]["retry_exhausted"] != false {
				t.Fatalf("flags de retry = %+v", blocked[0])
			}
			if _, err := os.Stat(filepath.Join(run.Worktree, ".aiw-run", "delivery-pr-json-blocked.md")); err != nil {
				t.Fatalf("artefato de bloqueio ausente: %v", err)
			}
			if countStepEngineCalls(t, cfg, run.ID, "pr") != 1 {
				t.Fatalf("engine pr deveria ser chamado uma vez, foi %d", countStepEngineCalls(t, cfg, run.ID, "pr"))
			}
		})
	}
}

func TestDeliverPRJSONRetryWritesValidArtifact(t *testing.T) {
	p, cfg, run, seam, _ := newPRJSONDelivery(t, "run-prjson-retry-valid", DeliveryModePR, false)
	t.Setenv("AIW_FAKE_PRJSON_RETRY", `raw:{"title":"fix(delivery): regenerado","labels":[]}`)

	err := deliverWithTrace(t, p, run)
	if !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("deliver = %v; esperado ErrDeliveryPending", err)
	}
	if seam.Calls != 1 || seam.Title != "fix(delivery): regenerado" {
		t.Fatalf("seam = %+v", seam)
	}
	if subject := strings.TrimSpace(runTestGit(t, run.Worktree, "log", "-1", "--format=%s")); subject != "fix(delivery): regenerado" {
		t.Fatalf("assunto do commit = %q", subject)
	}
	if countStepEngineCalls(t, cfg, run.ID, "pr") != 1 {
		t.Fatalf("engine pr chamado %d vez(es)", countStepEngineCalls(t, cfg, run.ID, "pr"))
	}
	if blocked := findPRJSONEvent(prJSONDeliveryEvents(t, cfg, run.ID), "delivery.pr_json_blocked"); len(blocked) != 0 {
		t.Fatalf("retry válido não deveria bloquear: %+v", blocked)
	}
}

func TestDeliverPRJSONRetryIsOncePerRun(t *testing.T) {
	p, cfg, run, seam, _ := newPRJSONDelivery(t, "run-prjson-retry-once", DeliveryModePR, false)
	t.Setenv("AIW_FAKE_PRJSON_RETRY", "missing")

	if err := deliverWithTrace(t, p, run); !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("primeira passagem = %v", err)
	}
	if countStepEngineCalls(t, cfg, run.ID, "pr") != 1 {
		t.Fatalf("primeira passagem deveria chamar o engine pr uma vez")
	}
	if err := deliverWithTrace(t, p, run); !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("segunda passagem = %v", err)
	}
	if countStepEngineCalls(t, cfg, run.ID, "pr") != 1 {
		t.Fatalf("segunda passagem não pode repetir a regeneração (total=%d)", countStepEngineCalls(t, cfg, run.ID, "pr"))
	}
	if seam.Calls != 0 {
		t.Fatalf("não deveria criar PR: %+v", seam)
	}
	blocked := findPRJSONEvent(prJSONDeliveryEvents(t, cfg, run.ID), "delivery.pr_json_blocked")
	if len(blocked) != 2 {
		t.Fatalf("eventos de bloqueio = %d; esperado 2", len(blocked))
	}
	if blocked[1]["retry_exhausted"] != true || blocked[1]["retry_attempted"] != false {
		t.Fatalf("segunda passagem deveria marcar retry_exhausted: %+v", blocked[1])
	}
}

func TestDeliverPRJSONLabelsFailureDoesNotBlock(t *testing.T) {
	p, cfg, run, seam, _ := newPRJSONDelivery(t, "run-prjson-labels-fail", DeliveryModePR, true)
	var buf bytes.Buffer
	p.Log = slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	writePRJSONArtifact(t, run, `{"title":"fix: labels","labels":["bug","aiw"]}`)

	err := deliverWithTrace(t, p, run)
	if !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("deliver = %v; esperado ErrDeliveryPending", err)
	}
	if run.PRURL != seam.URL {
		t.Fatalf("PRURL = %q; esperado %q", run.PRURL, seam.URL)
	}
	if run.Status == "failed" {
		t.Fatalf("falha de labels não pode bloquear a run: %+v", run)
	}
	if !strings.Contains(buf.String(), "falha ao aplicar labels do PR") {
		t.Fatalf("log sem aviso de labels:\n%s", buf.String())
	}
	events := findPRJSONEvent(prJSONDeliveryEvents(t, cfg, run.ID), "delivery.pr_labels_failed")
	if len(events) != 1 {
		t.Fatalf("eventos de falha de labels = %d; esperado 1", len(events))
	}
	event := events[0]
	if event["pr_url"] != seam.URL {
		t.Fatalf("pr_url = %v; esperado %q", event["pr_url"], seam.URL)
	}
	labels, ok := event["labels"].([]any)
	if !ok || len(labels) != 2 || labels[0] != "bug" || labels[1] != "aiw" {
		t.Fatalf("labels = %#v; esperado [bug aiw]", event["labels"])
	}
	if message, _ := event["error"].(string); !strings.Contains(message, "falha ao aplicar label") {
		t.Fatalf("error = %#v", event["error"])
	}
}

func TestDeliverPRJSONExistingPRUsesArtifactForCommit(t *testing.T) {
	p, cfg, run, seam, ghLog := newPRJSONDelivery(t, "run-prjson-existing", DeliveryModePR, false)
	run.PRURL = "https://github.com/owner/repo/pull/7"
	run.Delivery = &DeliveryState{
		Provider: "github",
		Kind:     "pull_request",
		URL:      run.PRURL,
		Branch:   run.Branch,
		Status:   DeliveryStatusOpen,
	}
	if err := SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	const title = "fix(existing): commit usa o artefato"
	writePRJSONArtifact(t, run, `{"title":"fix(existing): commit usa o artefato","labels":["ignored","aiw"]}`)

	err := deliverWithTrace(t, p, run)
	if !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("deliver = %v; esperado ErrDeliveryPending", err)
	}
	if subject := strings.TrimSpace(runTestGit(t, run.Worktree, "log", "-1", "--format=%s")); subject != title {
		t.Fatalf("assunto do commit = %q; esperado %q", subject, title)
	}
	if seam.Calls != 0 {
		t.Fatalf("PR existente não deveria chamar createPR: %+v", seam)
	}
	for _, line := range readReviewersGHLog(t, ghLog) {
		_, args := ghArgs(line)
		if strings.HasPrefix(args, "pr edit ") || strings.HasPrefix(args, "pr create ") {
			t.Fatalf("PR existente não deveria reescrever o PR: %q", args)
		}
	}
	events := prJSONDeliveryEvents(t, cfg, run.ID)
	if labels := findPRJSONEvent(events, "delivery.pr_labels_failed"); len(labels) != 0 {
		t.Fatalf("PR existente não deveria aplicar labels: %+v", labels)
	}
	if blocked := findPRJSONEvent(events, "delivery.pr_json_blocked"); len(blocked) != 0 {
		t.Fatalf("artefato válido não deveria bloquear: %+v", blocked)
	}
}

func TestDeliverPRJSONExistingPRWithoutChangesDoesNotRequireArtifact(t *testing.T) {
	p, cfg, run, seam, _ := newPRJSONDelivery(t, "run-prjson-existing-nochange", DeliveryModePR, false)
	run.PRURL = "https://github.com/owner/repo/pull/8"
	run.Delivery = &DeliveryState{
		Provider: "github",
		Kind:     "pull_request",
		URL:      run.PRURL,
		Branch:   run.Branch,
		Status:   DeliveryStatusOpen,
	}
	if err := SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	// Remove a alteração pendente criada pelo fixture.
	runTestGit(t, run.Worktree, "checkout", "--", ".")
	if err := os.Remove(filepath.Join(run.Worktree, "extra-change.txt")); err != nil {
		t.Fatal(err)
	}

	err := deliverWithTrace(t, p, run)
	if !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("deliver = %v; esperado ErrDeliveryPending", err)
	}
	if seam.Calls != 0 {
		t.Fatalf("PR existente não deveria chamar createPR: %+v", seam)
	}
	if calls := countStepEngineCalls(t, cfg, run.ID, "pr"); calls != 0 {
		t.Fatalf("PR existente sem commit não deveria chamar o engine pr: %d", calls)
	}
	if blocked := findPRJSONEvent(prJSONDeliveryEvents(t, cfg, run.ID), "delivery.pr_json_blocked"); len(blocked) != 0 {
		t.Fatalf("sem commit não deveria exigir metadado: %+v", blocked)
	}
}

func TestDeliverPRJSONLocalModeUsesArtifactForCommit(t *testing.T) {
	p, cfg, run, seam, ghLog := newPRJSONDelivery(t, "run-prjson-local", DeliveryModeLocal, false)
	const title = "fix(local): assunto vindo do pr.json"
	writePRJSONArtifact(t, run, `{"title":"fix(local): assunto vindo do pr.json","labels":["ignored","aiw"]}`)

	err := deliverWithTrace(t, p, run)
	if !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("deliver = %v; esperado ErrDeliveryPending", err)
	}
	if subject := strings.TrimSpace(runTestGit(t, run.Worktree, "log", "-1", "--format=%s")); subject != title {
		t.Fatalf("assunto do commit = %q; esperado %q", subject, title)
	}
	if seam.Calls != 0 {
		t.Fatalf("modo local não deveria criar PR: %+v", seam)
	}
	if calls := readReviewersGHLog(t, ghLog); len(calls) != 0 {
		t.Fatalf("modo local não deveria chamar gh: %v", calls)
	}
	if blocked := findPRJSONEvent(prJSONDeliveryEvents(t, cfg, run.ID), "delivery.pr_json_blocked"); len(blocked) != 0 {
		t.Fatalf("artefato válido não deveria bloquear: %+v", blocked)
	}
}

func TestDeliverPRJSONLocalModeIgnoresValidPRMD(t *testing.T) {
	p, _, run, seam, _ := newPRJSONDelivery(t, "run-prjson-local-prmd", DeliveryModeLocal, false)
	t.Setenv("AIW_FAKE_PRJSON_RETRY", "missing")
	p.Cfg.Delivery.PRMeta = "agent"
	writeTestFile(t, filepath.Join(run.Worktree, ".aiw-run", "pr.md"), "title: feat(meta): não deve valer em local\n\nCorpo.\n")
	headBefore := strings.TrimSpace(runTestGit(t, run.Worktree, "rev-parse", "HEAD"))

	err := deliverWithTrace(t, p, run)
	if !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("deliver = %v; esperado ErrDeliveryPending", err)
	}
	if headAfter := strings.TrimSpace(runTestGit(t, run.Worktree, "rev-parse", "HEAD")); headAfter != headBefore {
		t.Fatalf("local sem pr.json não pode commitar (antes=%s depois=%s)", headBefore, headAfter)
	}
	if seam.Calls != 0 {
		t.Fatalf("modo local não deveria criar PR: %+v", seam)
	}
}

func TestDeliverPRJSONNoneModeUsesArtifactForCommit(t *testing.T) {
	p, cfg, run, seam, ghLog := newPRJSONDelivery(t, "run-prjson-none", DeliveryModeNone, false)
	const title = "chore(none): assunto vindo do pr.json"
	writePRJSONArtifact(t, run, `{"title":"chore(none): assunto vindo do pr.json","labels":["ignored","aiw"]}`)

	if err := deliverWithTrace(t, p, run); err != nil {
		t.Fatalf("deliver = %v", err)
	}
	if subject := strings.TrimSpace(runTestGit(t, run.Worktree, "log", "-1", "--format=%s")); subject != title {
		t.Fatalf("assunto do commit = %q; esperado %q", subject, title)
	}
	if seam.Calls != 0 {
		t.Fatalf("modo none não deveria criar PR: %+v", seam)
	}
	if calls := readReviewersGHLog(t, ghLog); len(calls) != 0 {
		t.Fatalf("modo none não deveria chamar gh: %v", calls)
	}
	if blocked := findPRJSONEvent(prJSONDeliveryEvents(t, cfg, run.ID), "delivery.pr_json_blocked"); len(blocked) != 0 {
		t.Fatalf("artefato válido não deveria bloquear: %+v", blocked)
	}
}

func TestDeliverPRJSONComplementsAgentPRMetadata(t *testing.T) {
	p, cfg, run, seam, ghLog := newPRJSONDelivery(t, "run-prjson-meta-agent", DeliveryModePR, false)
	p.Cfg.Delivery.PRMeta = "agent"
	writeTestFile(t, filepath.Join(run.Worktree, ".aiw-run", "pr.md"), "title: feat(meta): título do pr.md\n\nCorpo do pr.md.\n")
	writePRJSONArtifact(t, run, `{"title":"fix(json): título do pr.json","labels":["aiw"]}`)

	err := deliverWithTrace(t, p, run)
	if !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("deliver = %v; esperado ErrDeliveryPending", err)
	}
	if seam.Title != "feat(meta): título do pr.md" {
		t.Fatalf("título do PR = %q; esperado o título do pr.md", seam.Title)
	}
	if !strings.Contains(seam.Body, "Corpo do pr.md.") {
		t.Fatalf("corpo do PR não veio do pr.md: %q", seam.Body)
	}
	if subject := strings.TrimSpace(runTestGit(t, run.Worktree, "log", "-1", "--format=%s")); subject != "feat(meta): título do pr.md" {
		t.Fatalf("assunto do commit = %q; esperado o título do pr.md", subject)
	}
	lines := readReviewersGHLog(t, ghLog)
	if len(lines) != 1 {
		t.Fatalf("chamadas gh = %v; esperado 1 pr edit", lines)
	}
	_, args := ghArgs(lines[0])
	if want := "pr edit " + seam.URL + " --add-label aiw"; args != want {
		t.Fatalf("pr edit = %q; esperado %q", args, want)
	}
	events := prJSONDeliveryEvents(t, cfg, run.ID)
	if fallback := findPRJSONEvent(events, "delivery.pr_json_fallback"); len(fallback) != 0 {
		t.Fatalf("artefato válido não deveria emitir fallback: %+v", fallback)
	}
}

func TestDeliverPRJSONAgentPRMetaWithoutJSONIsAccepted(t *testing.T) {
	p, cfg, run, seam, ghLog := newPRJSONDelivery(t, "run-prjson-agent-nojson", DeliveryModePR, false)
	p.Cfg.Delivery.PRMeta = "agent"
	const title = "feat(agent): título do pr.md"
	writeTestFile(t, filepath.Join(run.Worktree, ".aiw-run", "pr.md"),
		"title: "+title+"\n\nCorpo vindo do pr.md.\n")

	err := deliverWithTrace(t, p, run)
	if !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("deliver = %v; esperado ErrDeliveryPending", err)
	}
	if seam.Calls != 1 {
		t.Fatalf("createPR chamado %d vezes; esperado 1", seam.Calls)
	}
	if seam.Title != title {
		t.Fatalf("título do PR = %q; esperado %q", seam.Title, title)
	}
	if !strings.Contains(seam.Body, "Corpo vindo do pr.md.") {
		t.Fatalf("corpo do PR não veio do pr.md: %q", seam.Body)
	}
	if subject := strings.TrimSpace(runTestGit(t, run.Worktree, "log", "-1", "--format=%s")); subject != title {
		t.Fatalf("assunto do commit = %q; esperado %q", subject, title)
	}
	if calls := readReviewersGHLog(t, ghLog); len(calls) != 0 {
		t.Fatalf("pr.json ausente deve ser aceito sem labels: %v", calls)
	}
	events := prJSONDeliveryEvents(t, cfg, run.ID)
	if got := findPRJSONEvent(events, "delivery.pr_json_retry"); len(got) != 0 {
		t.Fatalf("pr.json ausente com pr.md válido não deve regenerar: %+v", got)
	}
	if got := findPRJSONEvent(events, "delivery.pr_json_blocked"); len(got) != 0 {
		t.Fatalf("pr.md válido com pr.json ausente não deve bloquear: %+v", got)
	}
	if calls := countStepEngineCalls(t, cfg, run.ID, "pr"); calls != 0 {
		t.Fatalf("pr.md pré-existente não deveria chamar o engine pr: %d", calls)
	}
}

func TestDeliverPRJSONAgentPRMetaInvalidJSONRetryThenBlock(t *testing.T) {
	p, cfg, run, seam, ghLog := newPRJSONDelivery(t, "run-prjson-agent-invalid", DeliveryModePR, false)
	p.Cfg.Delivery.PRMeta = "agent"
	t.Setenv("AIW_FAKE_PRJSON_RETRY", "missing")
	const title = "feat(agent): título mantido do pr.md"
	writeTestFile(t, filepath.Join(run.Worktree, ".aiw-run", "pr.md"),
		"title: "+title+"\n\nCorpo do pr.md.\n")
	writePRJSONArtifact(t, run, `{`)
	headBefore := strings.TrimSpace(runTestGit(t, run.Worktree, "rev-parse", "HEAD"))

	err := deliverWithTrace(t, p, run)
	if !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("deliver = %v; esperado ErrDeliveryPending", err)
	}
	if headAfter := strings.TrimSpace(runTestGit(t, run.Worktree, "rev-parse", "HEAD")); headAfter != headBefore {
		t.Fatalf("pr.json inválido não pode commitar: antes=%s depois=%s", headBefore, headAfter)
	}
	if seam.Calls != 0 {
		t.Fatalf("pr.json inválido não pode criar PR: %+v", seam)
	}
	if calls := readReviewersGHLog(t, ghLog); len(calls) != 0 {
		t.Fatalf("bloqueio não pode aplicar labels: %v", calls)
	}
	events := prJSONDeliveryEvents(t, cfg, run.ID)
	if got := findPRJSONEvent(events, "delivery.pr_json_retry"); len(got) != 1 {
		t.Fatalf("eventos delivery.pr_json_retry = %d; esperado 1", len(got))
	}
	blocked := findPRJSONEvent(events, "delivery.pr_json_blocked")
	if len(blocked) != 1 {
		t.Fatalf("eventos delivery.pr_json_blocked = %d; esperado 1", len(blocked))
	}
	if blocked[0]["reason"] != "invalid_json" {
		t.Fatalf("reason = %v; esperado invalid_json", blocked[0]["reason"])
	}
	if blocked[0]["retry_attempted"] != true || blocked[0]["retry_exhausted"] != false {
		t.Fatalf("flags de retry = %+v", blocked[0])
	}
	if _, err := os.Stat(filepath.Join(run.Worktree, ".aiw-run", "delivery-pr-json-blocked.md")); err != nil {
		t.Fatalf("artefato de bloqueio ausente: %v", err)
	}
	if calls := countStepEngineCalls(t, cfg, run.ID, "pr"); calls != 1 {
		t.Fatalf("engine pr deveria regenerar uma única vez, foi %d", calls)
	}
}

func TestDeliverPRJSONAgentPRMetaInvalidJSONRetryWritesLabels(t *testing.T) {
	p, cfg, run, seam, ghLog := newPRJSONDelivery(t, "run-prjson-agent-retry-labels", DeliveryModePR, false)
	p.Cfg.Delivery.PRMeta = "agent"
	t.Setenv("AIW_FAKE_PRJSON_RETRY", `raw:{"title":"fix(json): regenerado","labels":["aiw","delivery"]}`)
	const title = "feat(agent): título do pr.md"
	writeTestFile(t, filepath.Join(run.Worktree, ".aiw-run", "pr.md"),
		"title: "+title+"\n\nCorpo do pr.md.\n")
	writePRJSONArtifact(t, run, `{`)

	err := deliverWithTrace(t, p, run)
	if !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("deliver = %v; esperado ErrDeliveryPending", err)
	}
	if seam.Calls != 1 {
		t.Fatalf("createPR chamado %d vezes; esperado 1", seam.Calls)
	}
	if seam.Title != title {
		t.Fatalf("título do PR = %q; esperado %q", seam.Title, title)
	}
	if !strings.Contains(seam.Body, "Corpo do pr.md.") {
		t.Fatalf("corpo do PR não veio do pr.md: %q", seam.Body)
	}
	if subject := strings.TrimSpace(runTestGit(t, run.Worktree, "log", "-1", "--format=%s")); subject != title {
		t.Fatalf("assunto do commit = %q; esperado %q", subject, title)
	}
	lines := readReviewersGHLog(t, ghLog)
	if len(lines) != 1 {
		t.Fatalf("chamadas gh = %v; esperado 1 pr edit", lines)
	}
	_, args := ghArgs(lines[0])
	if want := "pr edit " + seam.URL + " --add-label aiw --add-label delivery"; args != want {
		t.Fatalf("pr edit = %q; esperado %q", args, want)
	}
	events := prJSONDeliveryEvents(t, cfg, run.ID)
	if got := findPRJSONEvent(events, "delivery.pr_json_retry"); len(got) != 1 {
		t.Fatalf("eventos delivery.pr_json_retry = %d; esperado 1", len(got))
	}
	if got := findPRJSONEvent(events, "delivery.pr_json_blocked"); len(got) != 0 {
		t.Fatalf("retry válido não deveria bloquear: %+v", got)
	}
	if calls := countStepEngineCalls(t, cfg, run.ID, "pr"); calls != 1 {
		t.Fatalf("engine pr deveria regenerar uma única vez, foi %d", calls)
	}
}

func TestDeliverPRJSONExistingPRWithoutArtifactBlocksBeforeCommit(t *testing.T) {
	cases := []struct {
		name   string
		raw    string
		write  bool
		reason string
	}{
		{name: "ausente", reason: "missing"},
		{name: "invalido", raw: `{`, write: true, reason: "invalid_json"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			runID := "run-prjson-existing-block-" + tc.name
			p, cfg, run, seam, ghLog := newPRJSONDelivery(t, runID, DeliveryModePR, false)
			run.PRURL = "https://github.com/owner/repo/pull/9"
			run.Delivery = &DeliveryState{
				Provider: "github",
				Kind:     "pull_request",
				URL:      run.PRURL,
				Branch:   run.Branch,
				Status:   DeliveryStatusOpen,
			}
			if err := SaveRun(cfg, run); err != nil {
				t.Fatal(err)
			}
			t.Setenv("AIW_FAKE_PRJSON_RETRY", "missing")
			if tc.write {
				writePRJSONArtifact(t, run, tc.raw)
			}
			headBefore := strings.TrimSpace(runTestGit(t, run.Worktree, "rev-parse", "HEAD"))

			err := deliverWithTrace(t, p, run)
			if !errors.Is(err, ErrDeliveryPending) {
				t.Fatalf("deliver = %v; esperado ErrDeliveryPending", err)
			}
			if headAfter := strings.TrimSpace(runTestGit(t, run.Worktree, "rev-parse", "HEAD")); headAfter != headBefore {
				t.Fatalf("PR existente sem pr.json não pode commitar: antes=%s depois=%s", headBefore, headAfter)
			}
			if seam.Calls != 0 {
				t.Fatalf("PR existente não deveria chamar createPR: %+v", seam)
			}
			for _, line := range readReviewersGHLog(t, ghLog) {
				_, args := ghArgs(line)
				if strings.HasPrefix(args, "pr create ") || strings.HasPrefix(args, "pr edit ") {
					t.Fatalf("bloqueio não deveria criar/editar PR: %q", args)
				}
			}
			events := prJSONDeliveryEvents(t, cfg, run.ID)
			if got := findPRJSONEvent(events, "delivery.pr_json_retry"); len(got) != 1 {
				t.Fatalf("eventos delivery.pr_json_retry = %d; esperado 1", len(got))
			}
			blocked := findPRJSONEvent(events, "delivery.pr_json_blocked")
			if len(blocked) != 1 {
				t.Fatalf("eventos delivery.pr_json_blocked = %d; esperado 1", len(blocked))
			}
			if blocked[0]["reason"] != tc.reason {
				t.Fatalf("reason = %v; esperado %q", blocked[0]["reason"], tc.reason)
			}
			if blocked[0]["needs_commit"] != true || blocked[0]["needs_pr"] != false {
				t.Fatalf("flags da entrega = %+v", blocked[0])
			}
			if _, err := os.Stat(filepath.Join(run.Worktree, ".aiw-run", "delivery-pr-json-blocked.md")); err != nil {
				t.Fatalf("artefato de bloqueio ausente: %v", err)
			}
			if calls := countStepEngineCalls(t, cfg, run.ID, "pr"); calls != 1 {
				t.Fatalf("engine pr deveria regenerar uma única vez, foi %d", calls)
			}
		})
	}
}

func TestDeliverPRJSONNoneModeIgnoresValidPRMD(t *testing.T) {
	p, cfg, run, seam, ghLog := newPRJSONDelivery(t, "run-prjson-none-prmd", DeliveryModeNone, false)
	t.Setenv("AIW_FAKE_PRJSON_RETRY", "missing")
	p.Cfg.Delivery.PRMeta = "agent"
	writeTestFile(t, filepath.Join(run.Worktree, ".aiw-run", "pr.md"),
		"title: feat(meta): não deve valer em none\n\nCorpo.\n")
	headBefore := strings.TrimSpace(runTestGit(t, run.Worktree, "rev-parse", "HEAD"))

	err := deliverWithTrace(t, p, run)
	if !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("deliver = %v; esperado ErrDeliveryPending", err)
	}
	if headAfter := strings.TrimSpace(runTestGit(t, run.Worktree, "rev-parse", "HEAD")); headAfter != headBefore {
		t.Fatalf("none sem pr.json não pode commitar (antes=%s depois=%s)", headBefore, headAfter)
	}
	if seam.Calls != 0 {
		t.Fatalf("modo none não deveria criar PR: %+v", seam)
	}
	if run.PRURL != "" {
		t.Fatalf("modo none não deveria registrar PR: %q", run.PRURL)
	}
	if calls := readReviewersGHLog(t, ghLog); len(calls) != 0 {
		t.Fatalf("modo none não deveria chamar gh: %v", calls)
	}
	events := prJSONDeliveryEvents(t, cfg, run.ID)
	if got := findPRJSONEvent(events, "delivery.pr_json_retry"); len(got) != 1 {
		t.Fatalf("eventos delivery.pr_json_retry = %d; esperado 1", len(got))
	}
	blocked := findPRJSONEvent(events, "delivery.pr_json_blocked")
	if len(blocked) != 1 {
		t.Fatalf("eventos delivery.pr_json_blocked = %d; esperado 1", len(blocked))
	}
	if blocked[0]["reason"] != "missing" {
		t.Fatalf("reason = %v; esperado missing", blocked[0]["reason"])
	}
	if _, err := os.Stat(filepath.Join(run.Worktree, ".aiw-run", "delivery-pr-json-blocked.md")); err != nil {
		t.Fatalf("artefato de bloqueio ausente: %v", err)
	}
}

func TestDeliverPRJSONEmptyLabelsDoNotCallGH(t *testing.T) {
	cases := []struct {
		name string
		raw  string
	}{
		{name: "array vazio", raw: `{"title":"feat: sem labels","labels":[]}`},
		{name: "null", raw: `{"title":"feat: sem labels","labels":null}`},
		{name: "ausente", raw: `{"title":"feat: sem labels"}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			runID := "run-prjson-empty-labels-" + strings.ReplaceAll(tc.name, " ", "-")
			p, _, run, seam, ghLog := newPRJSONDelivery(t, runID, DeliveryModePR, false)
			writePRJSONArtifact(t, run, tc.raw)

			err := deliverWithTrace(t, p, run)
			if !errors.Is(err, ErrDeliveryPending) {
				t.Fatalf("deliver = %v; esperado ErrDeliveryPending", err)
			}
			if seam.Title != "feat: sem labels" {
				t.Fatalf("título do PR = %q", seam.Title)
			}
			if subject := strings.TrimSpace(runTestGit(t, run.Worktree, "log", "-1", "--format=%s")); subject != "feat: sem labels" {
				t.Fatalf("assunto do commit = %q", subject)
			}
			if calls := readReviewersGHLog(t, ghLog); len(calls) != 0 {
				t.Fatalf("lista vazia deveria ser no-op: %v", calls)
			}
		})
	}
}
