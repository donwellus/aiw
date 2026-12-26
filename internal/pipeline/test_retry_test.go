package pipeline

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/source"
	"github.com/donwellus/aiw/internal/telemetry"
	"github.com/donwellus/aiw/internal/worktree"
)

func writeRetryScript(t *testing.T, dir, name, body string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func retryCounter(dir, name string) int {
	data, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		return 0
	}
	n, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		return 0
	}
	return n
}

func retryCounterScript(dir, name string) string {
	return fmt.Sprintf(`n=0
[ -f '%[1]s/%[2]s' ] && n=$(cat '%[1]s/%[2]s')
n=$((n+1))
echo "$n" > '%[1]s/%[2]s'
`, dir, name)
}

func retryEvents(events []map[string]any) []map[string]any {
	var out []map[string]any
	for _, event := range events {
		if event["name"] == "tests.retry" {
			out = append(out, event)
		}
	}
	return out
}

// internalRetryFixture monta uma run com engines exec de review/correção. O
// diretório state guarda contadores e prompts para as asserções; cada teste
// instala o próprio comando de teste.
func internalRetryFixture(t *testing.T, runID string, maxRetries int) (*Pipeline, *config.Config, *RunState, string) {
	t.Helper()
	_, cfg, ref, task := setupProject(t, "    spec: false\n    plan: false\n")
	state := t.TempDir()

	reviewer := writeRetryScript(t, state, "reviewer.sh", `#!/bin/sh
dir='`+state+`'
mkdir -p "$dir" .aiw-run
`+retryCounterScript(state, "review-count")+`printf '%s' "$1" > "$dir/review-prompt-$n.txt"
if [ "$n" -eq 1 ]; then
  printf 'BLOCKING: [CRITICAL] corrigir parsing\n' > .aiw-run/review.md
else
  printf 'APROVADO\n' > .aiw-run/review.md
fi
`)
	corrector := writeRetryScript(t, state, "corrector.sh", `#!/bin/sh
dir='`+state+`'
mkdir -p "$dir" .aiw-run
`+retryCounterScript(state, "correct-count")+`printf '%s' "$1" > "$dir/correct-prompt-$n.txt"
printf 'FIXED: ajuste %s\n' "$n" >> .aiw-run/correction-round-1.md
printf 'correcao %s\n' "$n" >> change-correction.txt
`)
	cfg.Defaults.MaxTestRetries = maxRetries
	cfg.Engines["retry-reviewer"] = config.EngineConfig{Driver: "exec", Command: []string{reviewer}}
	cfg.Engines["retry-corrector"] = config.EngineConfig{Driver: "exec", Command: []string{corrector}}
	cfg.Stages = map[string]config.StageConfig{
		"review":  {Engine: "retry-reviewer"},
		"correct": {Engine: "retry-corrector"},
	}

	run, _ := seedDeliveryRun(t, cfg, task, ref, runID, DeliveryModeLocal)
	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()
	return p, cfg, run, state
}

func TestReviewCorrectRetriesTestFailure(t *testing.T) {
	t.Parallel()
	p, cfg, run, state := internalRetryFixture(t, "run-review-retry", 1)
	// Sobrescreve o comando de teste com o cenário falha-uma-vez.
	testCommand := writeRetryScript(t, state, "test-once.sh", `#!/bin/sh
dir='`+state+`'
mkdir -p "$dir"
`+retryCounterScript(state, "test-count")+`if [ "$n" -eq 1 ]; then
  printf 'TEST_FAIL_MARKER_1\n'
  exit 1
fi
printf 'TEST_PASS_MARKER\n'
exit 0
`)
	cfg.Codebase.TestCommands = []string{testCommand}

	trace := p.Telemetry.Start(context.Background(), telemetry.TraceInfo{ID: run.ID, Name: "test.review"})
	defer trace.End(nil, nil)
	st := &StageState{Name: "review"}
	err := p.reviewLoop(context.Background(), run, trace, st, 0)
	if err != nil {
		t.Fatalf("reviewLoop: %v", err)
	}
	if got := retryCounter(state, "correct-count"); got != 2 {
		t.Fatalf("corretor chamado %d vez(es); esperado 2", got)
	}
	if got := retryCounter(state, "review-count"); got != 2 {
		t.Fatalf("reviewer chamado %d vez(es); esperado 2", got)
	}
	prompt, err := os.ReadFile(filepath.Join(state, "correct-prompt-2.txt"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"[CRITICAL] corrigir parsing", "TEST_FAIL_MARKER_1"} {
		if !strings.Contains(string(prompt), want) {
			t.Fatalf("segundo prompt do corretor sem %q:\n%s", want, prompt)
		}
	}
	artifact, err := os.ReadFile(filepath.Join(run.Worktree, ".aiw-run", "correction-round-1.md"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"FIXED: ajuste 1", "FIXED: ajuste 2"} {
		if !strings.Contains(string(artifact), want) {
			t.Fatalf("correction-round-1.md sem %q:\n%s", want, artifact)
		}
	}
	if _, err := os.Stat(filepath.Join(run.Worktree, ".aiw-run", "correction-round-2.md")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("correction-round-2.md não deveria existir: %v", err)
	}
	if st.Rounds != 1 {
		t.Fatalf("st.Rounds = %d; esperado 1", st.Rounds)
	}
	if _, err := os.Stat(filepath.Join(run.Worktree, ".aiw-run", "review-blockers.md")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("review-blockers.md não deveria existir: %v", err)
	}
	log, err := os.ReadFile(filepath.Join(run.Worktree, ".aiw-run", "test.log"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(log), "TEST_PASS_MARKER") {
		t.Fatalf("test.log final sem sucesso:\n%s", log)
	}
	events := retryEvents(readEvents(t, cfg, run.ID))
	if len(events) != 1 {
		t.Fatalf("tests.retry = %d; esperado 1: %+v", len(events), events)
	}
	if events[0]["stage"] != "correct" || events[0]["attempt"] != float64(1) {
		t.Fatalf("tests.retry inesperado: %+v", events[0])
	}
}

func TestReviewCorrectRetriesExhausted(t *testing.T) {
	t.Parallel()
	p, cfg, run, state := internalRetryFixture(t, "run-review-retry-exhausted", 2)
	testCommand := writeRetryScript(t, state, "test-always-fail.sh", `#!/bin/sh
dir='`+state+`'
mkdir -p "$dir"
`+retryCounterScript(state, "test-count")+`printf 'TEST_FAIL_MARKER_%s\n' "$n"
exit 1
`)
	cfg.Codebase.TestCommands = []string{testCommand}

	trace := p.Telemetry.Start(context.Background(), telemetry.TraceInfo{ID: run.ID, Name: "test.review"})
	defer trace.End(nil, nil)
	st := &StageState{Name: "review"}
	err := p.reviewLoop(context.Background(), run, trace, st, 0)
	if !errors.Is(err, ErrPaused) {
		t.Fatalf("err = %v; esperado ErrPaused", err)
	}
	if got := retryCounter(state, "correct-count"); got != 3 {
		t.Fatalf("corretor chamado %d vez(es); esperado 3", got)
	}
	if got := retryCounter(state, "review-count"); got != 1 {
		t.Fatalf("reviewer chamado %d vez(es); esperado 1", got)
	}
	events := retryEvents(readEvents(t, cfg, run.ID))
	if len(events) != 2 {
		t.Fatalf("tests.retry = %d; esperado 2: %+v", len(events), events)
	}
	for i, event := range events {
		if event["stage"] != "correct" || event["attempt"] != float64(i+1) {
			t.Fatalf("tests.retry[%d] inesperado: %+v", i, event)
		}
	}
	blockers, err := os.ReadFile(filepath.Join(run.Worktree, ".aiw-run", "review-blockers.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(blockers), "TEST_FAIL_MARKER_3") {
		t.Fatalf("review-blockers.md sem o último log:\n%s", blockers)
	}
	if st.Rounds != 1 {
		t.Fatalf("st.Rounds = %d; esperado 1", st.Rounds)
	}
	if _, err := os.Stat(filepath.Join(run.Worktree, ".aiw-run", "correction-round-2.md")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("correction-round-2.md não deveria existir: %v", err)
	}
}

func TestEnsureTestsRetryEventStageImplement(t *testing.T) {
	t.Parallel()
	_, cfg, ref, task := setupProject(t, "    spec: false\n    plan: false\n")
	state := t.TempDir()
	testCommand := writeRetryScript(t, state, "test-once.sh", `#!/bin/sh
dir='`+state+`'
mkdir -p "$dir"
`+retryCounterScript(state, "test-count")+`if [ "$n" -eq 1 ]; then
  printf 'TEST_FAIL_MARKER_1\n'
  exit 1
fi
printf 'TEST_PASS_MARKER\n'
exit 0
`)
	cfg.Defaults.MaxTestRetries = 1
	cfg.Codebase.TestCommands = []string{testCommand}
	run, _ := seedDeliveryRun(t, cfg, task, ref, "run-ensure-tests-retry", DeliveryModeLocal)
	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()

	trace := p.Telemetry.Start(context.Background(), telemetry.TraceInfo{ID: run.ID, Name: "test.ensure"})
	defer trace.End(nil, nil)
	ok, err := p.ensureTests(context.Background(), run, trace, &StageState{Name: "test"}, 0)
	if err != nil {
		t.Fatalf("ensureTests: %v", err)
	}
	if !ok {
		t.Fatal("ensureTests deveria retornar ok após o retry")
	}
	events := retryEvents(readEvents(t, cfg, run.ID))
	if len(events) != 1 {
		t.Fatalf("tests.retry = %d; esperado 1: %+v", len(events), events)
	}
	if events[0]["stage"] != "implement" || events[0]["attempt"] != float64(1) {
		t.Fatalf("tests.retry inesperado: %+v", events[0])
	}
}

type retryRecordingReviewer struct {
	replies []string
	marker  string
}

func (r *retryRecordingReviewer) ReadPullRequestReview(context.Context, source.PullRequest) (*source.PullRequestReview, error) {
	return &source.PullRequestReview{}, nil
}

func (r *retryRecordingReviewer) ReplyPullRequestFeedback(_ context.Context, _ source.PullRequest, _ source.PullRequestFeedback, body string) error {
	r.replies = append(r.replies, body)
	if r.marker != "" {
		if err := os.WriteFile(r.marker, []byte(body), 0o644); err != nil {
			return err
		}
	}
	return nil
}

func externalRetryFixture(t *testing.T, runID string, maxRetries int, testBody string) (*Pipeline, *config.Config, *RunState, *worktree.Worktree, *retryRecordingReviewer, string, string) {
	t.Helper()
	p, cfg, run, _, _, _ := externalReviewFixture(t, runID, "linear", externalReviewFeedbackFixture)
	state := t.TempDir()

	externalCorrector := writeRetryScript(t, state, "external-corrector.sh", `#!/bin/sh
dir='`+state+`'
mkdir -p "$dir" .aiw-run
`+retryCounterScript(state, "external-count")+`printf '%s' "$1" > "$dir/external-prompt-$n.txt"
printf 'FIXED: ajuste %s\n' "$n" >> .aiw-run/external-review-round-1.md
printf 'correcao externa %s\n' "$n" >> external-fix.txt
if [ "$n" -eq 1 ]; then
  printf 'DECISION: FIXED\nCOMMIT: fix(review): resposta original\nREPLY: resposta original\nITEM_REPLY: pr-comment:IC_external | FIXED | resposta original\n' >> .aiw-run/external-review-round-1.md
else
  printf 'DECISION: CONFLICT\nREPLY: resposta do retry\n' >> .aiw-run/external-review-round-1.md
fi
`)
	cfg.Defaults.MaxTestRetries = maxRetries
	cfg.Engines["retry-external"] = config.EngineConfig{Driver: "exec", Command: []string{externalCorrector}}
	cfg.Stages = map[string]config.StageConfig{"correct": {Engine: "retry-external"}}
	cfg.Codebase.TestCommands = []string{writeRetryScript(t, state, "test.sh", testBody)}

	// Publica o HEAD inicial da run no branch remoto para que push e probe
	// reflitam apenas a entrega posterior ao verde.
	runTestGit(t, run.Worktree, "push", "-u", "origin", run.Branch)

	marker := filepath.Join(state, "reply-marker.txt")
	t.Setenv("AIW_TEST_BRANCH", run.Branch)
	t.Setenv("AIW_REPLY_MARKER", marker)
	reviewer := &retryRecordingReviewer{marker: marker}
	wt := &worktree.Worktree{Repo: run.Repo, Path: run.Worktree, Branch: run.Branch, BaseCommit: run.BaseCommit, Remote: "origin"}
	return p, cfg, run, wt, reviewer, state, marker
}

func TestExternalCorrectRetriesTestFailureBeforeDelivery(t *testing.T) {
	p, cfg, run, wt, reviewer, state, marker := externalRetryFixture(t, "run-external-retry", 1, "")
	testCommand := writeRetryScript(t, state, "test-once.sh", `#!/bin/sh
dir='`+state+`'
mkdir -p "$dir"
`+retryCounterScript(state, "test-count")+`if [ "$n" -eq 1 ]; then
  printf 'TEST_FAIL_MARKER_1\n'
  exit 1
fi
printf 'TEST_PASS_MARKER\n'
if [ "$n" -eq 2 ]; then
  {
    printf 'head=%s\n' "$(git rev-parse HEAD)"
    printf 'remote=%s\n' "$(git ls-remote origin "refs/heads/$AIW_TEST_BRANCH" | cut -f1)"
    if [ -f "$AIW_REPLY_MARKER" ]; then printf 'reply=yes\n'; else printf 'reply=no\n'; fi
  } > "$dir/probe.txt"
fi
exit 0
`)
	cfg.Codebase.TestCommands = []string{testCommand}

	initialHead := strings.TrimSpace(runTestGit(t, run.Worktree, "rev-parse", "HEAD"))
	initialRemote, err := worktreeRemoteSHA(t, run.Repo, "origin", run.Branch)
	if err != nil {
		t.Fatal(err)
	}
	initialRemote = strings.TrimSpace(initialRemote)
	if initialRemote != initialHead {
		t.Fatalf("HEAD remoto inicial = %q, esperado %q", initialRemote, initialHead)
	}

	feedback := []source.PullRequestFeedback{{ID: "pr-comment:IC_external", Kind: "comment", Body: "Comentário geral externo."}}
	trace := p.Telemetry.Start(context.Background(), telemetry.TraceInfo{ID: run.ID, Name: "test.external"})
	defer trace.End(nil, nil)
	outcome, err := p.handleExternalReview(context.Background(), run, trace, wt, reviewer, source.PullRequest{URL: run.PRURL}, externalReviewRequest{Feedback: feedback}, 0)
	if err != nil {
		t.Fatalf("handleExternalReview: %v", err)
	}
	if !outcome.Handled || !outcome.Fixed {
		t.Fatalf("outcome = %+v", outcome)
	}
	if got := retryCounter(state, "external-count"); got != 2 {
		t.Fatalf("corretor externo chamado %d vez(es); esperado 2", got)
	}
	prompt, err := os.ReadFile(filepath.Join(state, "external-prompt-2.txt"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Comentário geral externo.", "TEST_FAIL_MARKER_1"} {
		if !strings.Contains(string(prompt), want) {
			t.Fatalf("segundo prompt externo sem %q:\n%s", want, prompt)
		}
	}
	artifact, err := os.ReadFile(filepath.Join(run.Worktree, ".aiw-run", "external-review-round-1.md"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"FIXED: ajuste 1", "FIXED: ajuste 2"} {
		if !strings.Contains(string(artifact), want) {
			t.Fatalf("external-review-round-1.md sem %q:\n%s", want, artifact)
		}
	}
	if _, err := os.Stat(filepath.Join(run.Worktree, ".aiw-run", "external-review-round-2.md")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("external-review-round-2.md não deveria existir: %v", err)
	}

	probe, err := os.ReadFile(filepath.Join(state, "probe.txt"))
	if err != nil {
		t.Fatalf("probe da execução de teste verde ausente: %v", err)
	}
	probeText := string(probe)
	if !strings.Contains(probeText, "head="+initialHead) {
		t.Fatalf("houve commit antes do verde:\n%s", probeText)
	}
	if !strings.Contains(probeText, "remote="+initialRemote) {
		t.Fatalf("remote mudou antes do verde:\n%s", probeText)
	}
	if !strings.Contains(probeText, "reply=no") {
		t.Fatalf("reviewer respondeu antes do verde:\n%s", probeText)
	}

	newHead := strings.TrimSpace(runTestGit(t, run.Worktree, "rev-parse", "HEAD"))
	if newHead == initialHead {
		t.Fatal("commit da correção externa não foi criado")
	}
	if ahead := strings.TrimSpace(runTestGit(t, run.Worktree, "rev-list", "--count", initialHead+"..HEAD")); ahead != "1" {
		t.Fatalf("commits novos = %s; esperado 1", ahead)
	}
	if msg := strings.TrimSpace(runTestGit(t, run.Worktree, "log", "-1", "--format=%s")); msg != "fix(review): resposta original" {
		t.Fatalf("mensagem do commit = %q", msg)
	}
	remoteSHA, err := worktreeRemoteSHA(t, run.Repo, "origin", run.Branch)
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(remoteSHA) != newHead {
		t.Fatalf("HEAD remoto = %q, esperado %q", strings.TrimSpace(remoteSHA), newHead)
	}
	if len(reviewer.replies) != 1 {
		t.Fatalf("reviewer recebeu %d resposta(s); esperado 1: %+v", len(reviewer.replies), reviewer.replies)
	}
	if !strings.Contains(reviewer.replies[0], "resposta original") || strings.Contains(reviewer.replies[0], "resposta do retry") {
		t.Fatalf("resposta usada não foi a original: %q", reviewer.replies[0])
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("marcador de resposta ausente: %v", err)
	}
	if run.ExternalReview == nil || run.ExternalReview.Rounds != 1 {
		t.Fatalf("ExternalReview = %+v", run.ExternalReview)
	}
	processed := map[string]bool{}
	for _, id := range run.ExternalReview.Processed {
		processed[id] = true
	}
	if !processed["pr-comment:IC_external"] {
		t.Fatalf("feedback não processado: %+v", run.ExternalReview.Processed)
	}
	if run.ExternalReview.LastDecision != "FIXED" {
		t.Fatalf("LastDecision = %q", run.ExternalReview.LastDecision)
	}
	events := readEvents(t, cfg, run.ID)
	retries := retryEvents(events)
	if len(retries) != 1 || retries[0]["stage"] != "external-correct" || retries[0]["attempt"] != float64(1) {
		t.Fatalf("tests.retry inesperado: %+v", retries)
	}
	fixedEvents := 0
	for _, event := range events {
		if event["name"] == "external_review.fixed" {
			fixedEvents++
		}
	}
	if fixedEvents != 1 {
		t.Fatalf("external_review.fixed = %d; esperado 1", fixedEvents)
	}
	if _, err := os.Stat(filepath.Join(run.Worktree, ".aiw-run", "external-review-blocked.md")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("external-review-blocked.md não deveria existir: %v", err)
	}
}

func TestExternalCorrectRetriesExhausted(t *testing.T) {
	p, cfg, run, wt, reviewer, state, _ := externalRetryFixture(t, "run-external-retry-exhausted", 2, "")
	testCommand := writeRetryScript(t, state, "test-always-fail.sh", `#!/bin/sh
dir='`+state+`'
mkdir -p "$dir"
`+retryCounterScript(state, "test-count")+`printf 'TEST_FAIL_MARKER_%s\n' "$n"
exit 1
`)
	cfg.Codebase.TestCommands = []string{testCommand}

	initialHead := strings.TrimSpace(runTestGit(t, run.Worktree, "rev-parse", "HEAD"))
	initialRemote, err := worktreeRemoteSHA(t, run.Repo, "origin", run.Branch)
	if err != nil {
		t.Fatal(err)
	}
	initialRemote = strings.TrimSpace(initialRemote)

	feedback := []source.PullRequestFeedback{{ID: "pr-comment:IC_external", Kind: "comment", Body: "Comentário geral externo."}}
	trace := p.Telemetry.Start(context.Background(), telemetry.TraceInfo{ID: run.ID, Name: "test.external"})
	defer trace.End(nil, nil)
	outcome, err := p.handleExternalReview(context.Background(), run, trace, wt, reviewer, source.PullRequest{URL: run.PRURL}, externalReviewRequest{Feedback: feedback}, 0)
	if !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("err = %v; esperado ErrDeliveryPending", err)
	}
	if !outcome.Handled || outcome.Fixed {
		t.Fatalf("outcome = %+v", outcome)
	}
	if got := retryCounter(state, "external-count"); got != 3 {
		t.Fatalf("corretor externo chamado %d vez(es); esperado 3", got)
	}
	events := readEvents(t, cfg, run.ID)
	retries := retryEvents(events)
	if len(retries) != 2 {
		t.Fatalf("tests.retry = %d; esperado 2: %+v", len(retries), retries)
	}
	for i, event := range retries {
		if event["stage"] != "external-correct" || event["attempt"] != float64(i+1) {
			t.Fatalf("tests.retry[%d] inesperado: %+v", i, event)
		}
	}
	if got := strings.TrimSpace(runTestGit(t, run.Worktree, "rev-parse", "HEAD")); got != initialHead {
		t.Fatalf("HEAD local mudou sem verde: %q, esperado %q", got, initialHead)
	}
	remoteSHA, err := worktreeRemoteSHA(t, run.Repo, "origin", run.Branch)
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(remoteSHA) != initialRemote {
		t.Fatalf("SHA remoto mudou sem verde: %q, esperado %q", strings.TrimSpace(remoteSHA), initialRemote)
	}
	if len(reviewer.replies) != 0 {
		t.Fatalf("reviewer respondeu na exaustão: %+v", reviewer.replies)
	}
	if run.ExternalReview == nil || run.ExternalReview.Rounds != 1 {
		t.Fatalf("ExternalReview = %+v", run.ExternalReview)
	}
	if len(run.ExternalReview.Processed) != 0 {
		t.Fatalf("Processed deveria continuar vazio: %+v", run.ExternalReview.Processed)
	}
	blocked, err := os.ReadFile(filepath.Join(run.Worktree, ".aiw-run", "external-review-blocked.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(blocked), "TEST_FAIL_MARKER_3") {
		t.Fatalf("external-review-blocked.md sem o último log:\n%s", blocked)
	}
	for _, event := range events {
		if event["name"] == "external_review.fixed" {
			t.Fatalf("external_review.fixed não deveria existir: %+v", event)
		}
	}
}
