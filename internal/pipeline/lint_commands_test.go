package pipeline

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/source"
	"github.com/donwellus/aiw/internal/telemetry"
)

func newLintTestConfig(t *testing.T, lintCommands, testCommands []string) (*config.Config, *Pipeline, *RunState, *telemetry.Recorder) {
	t.Helper()
	cfg := &config.Config{
		Root: t.TempDir(),
		Codebase: config.CodebaseConfig{
			LintCommands: lintCommands,
			TestCommands: testCommands,
		},
		Telemetry: config.TelemetryConfig{Provider: "noop"},
		Defaults:  config.Defaults{Timeout: config.Duration(time.Minute)},
		Workspace: config.WorkspaceConfig{MaxTestConcurrency: 1},
	}
	recorder := telemetry.NewRecorder()
	p := New(cfg)
	p.Telemetry = recorder
	worktree := t.TempDir()
	run := &RunState{ID: "run-lint-test", Worktree: worktree, Repo: worktree}
	return cfg, p, run, recorder
}

func eventNames(events []map[string]any) []string {
	names := make([]string, 0, len(events))
	for _, event := range events {
		if name, _ := event["name"].(string); name != "" {
			names = append(names, name)
		}
	}
	return names
}

func spanNames(trace *telemetry.RecordedTrace) []string {
	names := make([]string, 0, len(trace.Spans))
	for _, span := range trace.Spans {
		names = append(names, span.Name)
	}
	return names
}

func TestRunLintUsesCodebaseLintCommands(t *testing.T) {
	t.Parallel()
	cfg, p, run, recorder := newLintTestConfig(t, []string{"printf ran > lint-ran.txt"}, nil)
	trace := p.Telemetry.Start(context.Background(), telemetry.TraceInfo{ID: run.ID, Name: "test.lint"})

	ok, log, err := p.runLint(context.Background(), run, trace)
	if err != nil {
		t.Fatalf("runLint: %v", err)
	}
	if !ok {
		t.Fatalf("runLint falhou: %s", log)
	}
	data, err := os.ReadFile(filepath.Join(run.Worktree, "lint-ran.txt"))
	if err != nil || strings.TrimSpace(string(data)) != "ran" {
		t.Fatalf("comando de lint não executou: %q err=%v", data, err)
	}
	if !strings.Contains(log, "$ printf ran > lint-ran.txt") || !strings.Contains(log, "[ok]") {
		t.Fatalf("log inesperado:\n%s", log)
	}
	workLog, err := os.ReadFile(filepath.Join(run.Worktree, ".aiw-run", "lint.log"))
	if err != nil || string(workLog) != log {
		t.Fatalf("lint.log worktree = %q err=%v", workLog, err)
	}
	mirrorPath := filepath.Join(p.runDir(run), "lint.log")
	mirrorLog, err := os.ReadFile(mirrorPath)
	if err != nil || string(mirrorLog) != log {
		t.Fatalf("lint.log espelhado = %q err=%v", mirrorLog, err)
	}
	if run.Artifacts["lint.log"] != mirrorPath {
		t.Fatalf("Artifacts[lint.log] = %q, esperado %q", run.Artifacts["lint.log"], mirrorPath)
	}
	if _, err := os.Stat(filepath.Join(run.Worktree, ".aiw-run", "test.log")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("test.log não deveria existir: %v", err)
	}
	events := readEvents(t, cfg, run.ID)
	if len(events) != 1 || events[0]["name"] != "lint.result" || events[0]["ok"] != true {
		t.Fatalf("eventos = %+v", events)
	}
	traces := recorder.Traces()
	if len(traces) != 1 {
		t.Fatalf("traces = %d", len(traces))
	}
	names := spanNames(traces[0])
	if len(names) != 1 || names[0] != "stage.lint" {
		t.Fatalf("spans = %v", names)
	}
	input, _ := traces[0].Spans[0].Input.(map[string]any)
	if cmds, _ := input["commands"].([]string); len(cmds) != 1 {
		t.Fatalf("span commands = %#v", input["commands"])
	}
}

func TestRunLintEmptyIsNoop(t *testing.T) {
	t.Parallel()
	for _, commands := range [][]string{nil, {}} {
		_, p, run, recorder := newLintTestConfig(t, commands, nil)
		trace := p.Telemetry.Start(context.Background(), telemetry.TraceInfo{ID: run.ID, Name: "test.lint.empty"})
		ok, log, err := p.runLint(context.Background(), run, trace)
		if err != nil || !ok || log != "" {
			t.Fatalf("runLint vazio = %v %q %v", ok, log, err)
		}
		if _, err := os.Stat(filepath.Join(run.Worktree, ".aiw-run", "lint.log")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("lint.log não deveria existir: %v", err)
		}
		if _, err := os.Stat(filepath.Join(p.runDir(run), "events.jsonl")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("events.jsonl não deveria existir: %v", err)
		}
		if len(recorder.Traces()[0].Spans) != 0 {
			t.Fatalf("spans inesperados: %v", spanNames(recorder.Traces()[0]))
		}
	}

	cfg, p, run, recorder := newLintTestConfig(t, nil, []string{"printf test-pass"})
	trace := p.Telemetry.Start(context.Background(), telemetry.TraceInfo{ID: run.ID, Name: "test.validation.empty-lint"})
	ok, log, failure, err := p.runValidation(context.Background(), run, trace)
	if err != nil || !ok || failure != "" || !strings.Contains(log, "test-pass") {
		t.Fatalf("runValidation = %v %q %q %v", ok, log, failure, err)
	}
	events := readEvents(t, cfg, run.ID)
	if len(events) != 1 || events[0]["name"] != "tests.result" || events[0]["ok"] != true {
		t.Fatalf("eventos = %+v", events)
	}
	if _, err := os.Stat(filepath.Join(run.Worktree, ".aiw-run", "lint.log")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("lint.log não deveria existir: %v", err)
	}
	names := spanNames(recorder.Traces()[0])
	if len(names) != 1 || names[0] != "stage.test" {
		t.Fatalf("spans = %v", names)
	}
}

func TestRunLintRunsAllCommandsAndAggregatesFailure(t *testing.T) {
	t.Parallel()
	cfg, p, run, _ := newLintTestConfig(t, []string{
		"printf falha; exit 3",
		"printf ran > second.txt",
	}, nil)
	trace := p.Telemetry.Start(context.Background(), telemetry.TraceInfo{ID: run.ID, Name: "test.lint.aggregate"})

	ok, log, err := p.runLint(context.Background(), run, trace)
	if err != nil {
		t.Fatalf("runLint: %v", err)
	}
	if ok {
		t.Fatalf("runLint deveria falhar:\n%s", log)
	}
	if _, err := os.Stat(filepath.Join(run.Worktree, "second.txt")); err != nil {
		t.Fatalf("segundo comando não executou: %v", err)
	}
	for _, want := range []string{"$ printf falha; exit 3", "$ printf ran > second.txt", "falha", "[falhou: exit status 3]", "[ok]"} {
		if !strings.Contains(log, want) {
			t.Fatalf("lint.log sem %q:\n%s", want, log)
		}
	}
	events := readEvents(t, cfg, run.ID)
	if len(events) != 1 || events[0]["name"] != "lint.result" || events[0]["ok"] != false {
		t.Fatalf("eventos = %+v", events)
	}
}

func TestRunLintStacksAreTreatedEqually(t *testing.T) {
	t.Parallel()
	commands := []string{
		"printf go > go.marker",
		"printf js > js.marker",
		"printf py > py.marker",
		"printf tf > tf.marker",
	}
	_, p, run, _ := newLintTestConfig(t, commands, nil)
	trace := p.Telemetry.Start(context.Background(), telemetry.TraceInfo{ID: run.ID, Name: "test.lint.stacks"})
	ok, log, err := p.runLint(context.Background(), run, trace)
	if err != nil || !ok {
		t.Fatalf("runLint = %v %v\n%s", ok, err, log)
	}
	for _, file := range []string{"go.marker", "js.marker", "py.marker", "tf.marker"} {
		if _, err := os.Stat(filepath.Join(run.Worktree, file)); err != nil {
			t.Fatalf("%s ausente: %v", file, err)
		}
	}
	if strings.Count(log, "[ok]") != len(commands) {
		t.Fatalf("log sem um [ok] por comando:\n%s", log)
	}
	for _, command := range commands {
		if !strings.Contains(log, "$ "+command) {
			t.Fatalf("log sem comando %q:\n%s", command, log)
		}
	}
}

func TestRunValidationRunsLintBeforeTestsAndShortCircuitsOnLintFailure(t *testing.T) {
	t.Parallel()
	t.Run("lint falho impede teste", func(t *testing.T) {
		cfg, p, run, recorder := newLintTestConfig(t,
			[]string{"printf LINT_FAIL; exit 1"},
			[]string{"printf ran > test-ran.txt"},
		)
		trace := p.Telemetry.Start(context.Background(), telemetry.TraceInfo{ID: run.ID, Name: "test.validation.short"})
		ok, log, failure, err := p.runValidation(context.Background(), run, trace)
		if err != nil {
			t.Fatal(err)
		}
		if ok || failure != "lint" || !strings.Contains(log, "LINT_FAIL") {
			t.Fatalf("runValidation = %v %q %q", ok, failure, log)
		}
		if _, err := os.Stat(filepath.Join(run.Worktree, "test-ran.txt")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("teste não deveria executar após lint falho: %v", err)
		}
		if _, err := os.Stat(filepath.Join(run.Worktree, ".aiw-run", "test.log")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("test.log não deveria existir: %v", err)
		}
		events := readEvents(t, cfg, run.ID)
		if names := eventNames(events); len(names) != 1 || names[0] != "lint.result" {
			t.Fatalf("eventos = %v", names)
		}
		names := spanNames(recorder.Traces()[0])
		if len(names) != 1 || names[0] != "stage.lint" {
			t.Fatalf("spans = %v", names)
		}
	})

	t.Run("lint antes de testes", func(t *testing.T) {
		cfg, p, run, recorder := newLintTestConfig(t,
			[]string{"true"},
			[]string{"printf TEST_PASS_MARKER"},
		)
		trace := p.Telemetry.Start(context.Background(), telemetry.TraceInfo{ID: run.ID, Name: "test.validation.order"})
		ok, log, failure, err := p.runValidation(context.Background(), run, trace)
		if err != nil || !ok || failure != "" || !strings.Contains(log, "TEST_PASS_MARKER") {
			t.Fatalf("runValidation = %v %q %q %v", ok, log, failure, err)
		}
		events := readEvents(t, cfg, run.ID)
		if names := eventNames(events); len(names) != 2 || names[0] != "lint.result" || names[1] != "tests.result" {
			t.Fatalf("ordem de eventos = %v", names)
		}
		names := spanNames(recorder.Traces()[0])
		if len(names) != 2 || names[0] != "stage.lint" || names[1] != "stage.test" {
			t.Fatalf("spans = %v", names)
		}
	})
}

func TestEnsureTestsRetriesLintFailureWithImplement(t *testing.T) {
	t.Parallel()
	_, cfg, ref, task := setupProject(t, "    spec: false\n    plan: false\n")
	state := t.TempDir()
	lintCommand := writeRetryScript(t, state, "lint-once.sh", `#!/bin/sh
dir='`+state+`'
mkdir -p "$dir"
`+retryCounterScript(state, "lint-count")+`if [ "$n" -eq 1 ]; then
  printf 'LINT_FAIL_MARKER_1\n'
  exit 1
fi
printf 'LINT_PASS_MARKER\n'
exit 0
`)
	implementScript := writeRetryScript(t, state, "implement.sh", `#!/bin/sh
dir='`+state+`'
mkdir -p "$dir"
`+retryCounterScript(state, "implement-count")+`printf '%s' "$1" > "$dir/implement-prompt-$n.txt"
echo "implementacao $n"
`)
	cfg.Defaults.MaxTestRetries = 1
	cfg.Codebase.LintCommands = []string{lintCommand}
	cfg.Codebase.TestCommands = []string{"true"}
	cfg.Engines["lint-implement"] = config.EngineConfig{Driver: "exec", Command: []string{implementScript}}
	if cfg.Stages == nil {
		cfg.Stages = map[string]config.StageConfig{}
	}
	cfg.Stages["implement"] = config.StageConfig{Engine: "lint-implement"}
	run, _ := seedDeliveryRun(t, cfg, task, ref, "run-ensure-lint-retry", DeliveryModeLocal)
	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()
	trace := p.Telemetry.Start(context.Background(), telemetry.TraceInfo{ID: run.ID, Name: "test.ensure-lint"})

	ok, err := p.ensureTests(context.Background(), run, trace, &StageState{Name: "test"}, 0)
	if err != nil {
		t.Fatalf("ensureTests: %v", err)
	}
	if !ok {
		t.Fatal("ensureTests deveria retornar ok após o retry")
	}
	if got := retryCounter(state, "implement-count"); got != 1 {
		t.Fatalf("implement chamado %d vez(es); esperado 1", got)
	}
	prompt, err := os.ReadFile(filepath.Join(state, "implement-prompt-1.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(prompt), "LINT_FAIL_MARKER_1") {
		t.Fatalf("prompt do implement sem log do lint:\n%s", prompt)
	}
	events := readEvents(t, cfg, run.ID)
	lintRetries := 0
	testsRetries := 0
	lintResults := []bool{}
	for _, event := range events {
		switch event["name"] {
		case "lint.retry":
			lintRetries++
			if event["stage"] != "implement" || event["attempt"] != float64(1) {
				t.Fatalf("lint.retry inesperado: %+v", event)
			}
		case "tests.retry":
			testsRetries++
		case "lint.result":
			lintResults = append(lintResults, event["ok"].(bool))
		}
	}
	if lintRetries != 1 || testsRetries != 0 {
		t.Fatalf("lint.retry=%d tests.retry=%d", lintRetries, testsRetries)
	}
	if len(lintResults) != 2 || lintResults[0] || !lintResults[1] {
		t.Fatalf("lint.result = %v", lintResults)
	}
}

func TestReviewLoopRetriesLintFailure(t *testing.T) {
	t.Parallel()
	p, cfg, run, state := internalRetryFixture(t, "run-review-lint-retry", 1)
	lintCommand := writeRetryScript(t, state, "lint-once.sh", `#!/bin/sh
dir='`+state+`'
mkdir -p "$dir"
`+retryCounterScript(state, "lint-count")+`if [ "$n" -eq 1 ]; then
  printf 'LINT_REVIEW_FAIL_1\n'
  exit 1
fi
printf 'LINT_REVIEW_PASS\n'
exit 0
`)
	cfg.Codebase.LintCommands = []string{lintCommand}
	cfg.Codebase.TestCommands = []string{"true"}

	trace := p.Telemetry.Start(context.Background(), telemetry.TraceInfo{ID: run.ID, Name: "test.review-lint"})
	defer trace.End(nil, nil)
	st := &StageState{Name: "review"}
	if err := p.reviewLoop(context.Background(), run, trace, st, 0); err != nil {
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
	for _, want := range []string{"[CRITICAL] corrigir parsing", "LINT_REVIEW_FAIL_1"} {
		if !strings.Contains(string(prompt), want) {
			t.Fatalf("prompt do corretor sem %q:\n%s", want, prompt)
		}
	}
	events := readEvents(t, cfg, run.ID)
	var lintRetries []map[string]any
	for _, event := range events {
		if event["name"] == "lint.retry" {
			lintRetries = append(lintRetries, event)
		}
		if event["name"] == "tests.retry" {
			t.Fatalf("tests.retry não deveria existir: %+v", event)
		}
	}
	if len(lintRetries) != 1 || lintRetries[0]["stage"] != "correct" || lintRetries[0]["attempt"] != float64(1) || lintRetries[0]["round"] != float64(1) {
		t.Fatalf("lint.retry inesperado: %+v", lintRetries)
	}
	if _, err := os.Stat(filepath.Join(run.Worktree, ".aiw-run", "review-blockers.md")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("review-blockers.md não deveria existir: %v", err)
	}
}

func TestReviewLoopLintFailureExhausted(t *testing.T) {
	t.Parallel()
	p, cfg, run, state := internalRetryFixture(t, "run-review-lint-exhausted", 2)
	lintCommand := writeRetryScript(t, state, "lint-always-fail.sh", `#!/bin/sh
dir='`+state+`'
mkdir -p "$dir"
`+retryCounterScript(state, "lint-count")+`printf 'LINT_REVIEW_FAIL_%s\n' "$n"
exit 1
`)
	cfg.Codebase.LintCommands = []string{lintCommand}
	cfg.Codebase.TestCommands = []string{"true"}

	trace := p.Telemetry.Start(context.Background(), telemetry.TraceInfo{ID: run.ID, Name: "test.review-lint-exhausted"})
	defer trace.End(nil, nil)
	st := &StageState{Name: "review"}
	err := p.reviewLoop(context.Background(), run, trace, st, 0)
	if !errors.Is(err, ErrPaused) {
		t.Fatalf("err = %v; esperado ErrPaused", err)
	}
	if got := retryCounter(state, "correct-count"); got != 3 {
		t.Fatalf("corretor chamado %d vez(es); esperado 3", got)
	}
	blockers, err := os.ReadFile(filepath.Join(run.Worktree, ".aiw-run", "review-blockers.md"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"## Lint", "lint falhou após a correção da revisão", "LINT_REVIEW_FAIL_3"} {
		if !strings.Contains(string(blockers), want) {
			t.Fatalf("review-blockers.md sem %q:\n%s", want, blockers)
		}
	}
	events := readEvents(t, cfg, run.ID)
	lintRetries := 0
	for _, event := range events {
		if event["name"] == "lint.retry" {
			lintRetries++
		}
		if event["name"] == "tests.retry" {
			t.Fatalf("tests.retry não deveria existir: %+v", event)
		}
	}
	if lintRetries != 2 {
		t.Fatalf("lint.retry = %d; esperado 2", lintRetries)
	}
}

func TestReviewDecisionProportionalLintRetryWithCorrection(t *testing.T) {
	f := newReviewDecisionFixture(t, "run-rd-prop-lint-retry")
	state := t.TempDir()
	lintCommand := writeRetryScript(t, state, "decision-lint-once.sh", `#!/bin/sh
dir='`+state+`'
mkdir -p "$dir"
`+retryCounterScript(state, "lint-count")+`if [ "$n" -eq 1 ]; then
  printf 'LINT_DECISION_RETRY_FAIL_1\n'
  exit 1
fi
printf 'LINT_DECISION_RETRY_PASS\n'
exit 0
`)
	f.cfg.Defaults.MaxTestRetries = 1
	f.cfg.Codebase.LintCommands = []string{lintCommand}
	f.cfg.Codebase.TestCommands = []string{"true"}

	run := f.reload(t)
	preview, err := f.pipeline.PreviewReviewDecision(context.Background(), run.ID, f.acceptedInput())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.pipeline.ApplyReviewDecision(context.Background(), run.ID, preview.PreviewID); err != nil {
		t.Fatal(err)
	}
	headBefore := strings.TrimSpace(runTestGit(t, run.Worktree, "rev-parse", "HEAD"))
	_, _ = f.pipeline.Resume(context.Background(), run.ID, Options{AutoApprove: true, DisableWriteBack: true})

	loaded := f.reload(t)
	st := loaded.ExternalReview
	if st.DecisionResume != nil {
		t.Fatalf("decision_resume deveria concluir após lint verde: %+v", st.DecisionResume)
	}
	if len(st.Decisions) != 1 || st.Decisions[0].Status != ReviewDecisionStatusFixed || st.Decisions[0].FixedSHA == "" {
		t.Fatalf("decisão não concluiu: %+v", st.Decisions)
	}
	if got := retryCounter(state, "lint-count"); got != 2 {
		t.Fatalf("lint executado %d vez(es); esperado 2", got)
	}
	if got := f.correctCalls(t); got != 3 {
		t.Fatalf("corretor chamado %d vez(es); esperado 3 (preview + correção inicial + retry do lint)", got)
	}
	prompt, err := os.ReadFile(filepath.Join(f.workDir, "correct-prompt-3"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"LINT_DECISION_RETRY_FAIL_1", "O lint local falhou após a correção"} {
		if !strings.Contains(string(prompt), want) {
			t.Fatalf("prompt do retry via runExternalCorrectionRound sem %q:\n%s", want, prompt)
		}
	}
	events := readEvents(t, f.cfg, run.ID)
	var lintRetries []map[string]any
	lintResults := []bool{}
	for _, event := range events {
		switch event["name"] {
		case "lint.retry":
			lintRetries = append(lintRetries, event)
		case "tests.retry":
			t.Fatalf("tests.retry inesperado: %+v", event)
		case "lint.result":
			lintResults = append(lintResults, event["ok"].(bool))
		}
	}
	if len(lintRetries) != 1 || lintRetries[0]["stage"] != "deliver" || lintRetries[0]["attempt"] != float64(1) || lintRetries[0]["round"] != float64(1) {
		t.Fatalf("lint.retry inesperado: %+v", lintRetries)
	}
	if len(lintResults) != 2 || lintResults[0] || !lintResults[1] {
		t.Fatalf("lint.result = %v; esperado [false true]", lintResults)
	}
	if f.reviewCalls(t) != 1 {
		t.Fatalf("revisão proporcional deveria rodar 1 vez: %d", f.reviewCalls(t))
	}
	if headAfter := strings.TrimSpace(runTestGit(t, run.Worktree, "rev-parse", "HEAD")); headAfter == headBefore {
		t.Fatal("commit da correção deveria ter sido criado após lint verde")
	}
}

func TestReviewDecisionProportionalLintBlocksWithoutRetry(t *testing.T) {
	f := newReviewDecisionFixture(t, "run-rd-prop-lint-block")
	f.cfg.Defaults.MaxTestRetries = 0
	f.cfg.Codebase.LintCommands = []string{"printf 'LINT_DECISION_BLOCK\n'; exit 1"}
	f.cfg.Codebase.TestCommands = []string{"true"}

	run := f.reload(t)
	preview, err := f.pipeline.PreviewReviewDecision(context.Background(), run.ID, f.acceptedInput())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.pipeline.ApplyReviewDecision(context.Background(), run.ID, preview.PreviewID); err != nil {
		t.Fatal(err)
	}
	headBefore := strings.TrimSpace(runTestGit(t, run.Worktree, "rev-parse", "HEAD"))
	remoteBefore := strings.TrimSpace(extRemoteHeadForTest(t, f.cfg, run))
	if _, err := f.pipeline.Resume(context.Background(), run.ID, Options{AutoApprove: true, DisableWriteBack: true}); !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("resume deveria bloquear por lint: %v", err)
	}
	loaded := f.reload(t)
	st := loaded.ExternalReview
	if st.DecisionResume == nil || st.DecisionResume.Phase != DecisionResumePhaseProportionalBlocked ||
		st.DecisionResume.ProportionalAttempts != 1 || st.DecisionResume.LastError != "tests_failed" {
		t.Fatalf("decision_resume = %+v", st.DecisionResume)
	}
	artifact, err := os.ReadFile(st.DecisionResume.ArtifactPath)
	if err != nil || !strings.Contains(string(artifact), "Motivo: tests_failed") || !strings.Contains(string(artifact), "LINT_DECISION_BLOCK") {
		t.Fatalf("artefato proporcional inesperado: %q err=%v", artifact, err)
	}
	if _, err := os.Stat(filepath.Join(run.Worktree, ".aiw-run", "lint.log")); err != nil {
		t.Fatalf("lint.log ausente: %v", err)
	}
	if headAfter := strings.TrimSpace(runTestGit(t, run.Worktree, "rev-parse", "HEAD")); headAfter != headBefore {
		t.Fatalf("bloqueio por lint não pode criar commit: %s -> %s", headBefore, headAfter)
	}
	if remoteAfter := strings.TrimSpace(extRemoteHeadForTest(t, f.cfg, run)); remoteAfter != remoteBefore {
		t.Fatalf("bloqueio por lint não pode fazer push: %s -> %s", remoteBefore, remoteAfter)
	}
	if len(f.reviewer.calls) != 0 {
		t.Fatalf("bloqueio proporcional não pode responder ACCEPT: %+v", f.reviewer.calls)
	}
	if f.reviewCalls(t) != 0 {
		t.Fatalf("revisão proporcional não deveria rodar com lint vermelho: %d", f.reviewCalls(t))
	}

	// Retomada explícita de proportional_blocked usa allowCorrectionRetry=false:
	// mesmo com retries habilitados não chama corretor e bloqueia de novo.
	f.cfg.Defaults.MaxTestRetries = 1
	correctBefore := f.correctCalls(t)
	if _, err := f.pipeline.Resume(context.Background(), run.ID, Options{AutoApprove: true, DisableWriteBack: true}); !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("segundo resume deveria bloquear por lint: %v", err)
	}
	if f.correctCalls(t) != correctBefore {
		t.Fatalf("retomada de proportional_blocked não pode chamar corretor: %d -> %d", correctBefore, f.correctCalls(t))
	}
	loaded = f.reload(t)
	st = loaded.ExternalReview
	if st.DecisionResume == nil || st.DecisionResume.Phase != DecisionResumePhaseProportionalBlocked ||
		st.DecisionResume.ProportionalAttempts != 2 || st.DecisionResume.LastError != "tests_failed" {
		t.Fatalf("decision_resume após segunda falha = %+v", st.DecisionResume)
	}
	artifact, err = os.ReadFile(st.DecisionResume.ArtifactPath)
	if err != nil || !strings.Contains(string(artifact), "Tentativa: 2") || !strings.Contains(string(artifact), "LINT_DECISION_BLOCK") {
		t.Fatalf("artefato da segunda tentativa inesperado: %q err=%v", artifact, err)
	}
	if headAfter := strings.TrimSpace(runTestGit(t, run.Worktree, "rev-parse", "HEAD")); headAfter != headBefore {
		t.Fatalf("segundo bloqueio não pode criar commit: %s -> %s", headBefore, headAfter)
	}
	if remoteAfter := strings.TrimSpace(extRemoteHeadForTest(t, f.cfg, run)); remoteAfter != remoteBefore {
		t.Fatalf("segundo bloqueio não pode fazer push: %s -> %s", remoteBefore, remoteAfter)
	}
	events := readEvents(t, f.cfg, run.ID)
	lintFailures := 0
	retries := 0
	for _, event := range events {
		switch event["name"] {
		case "lint.result":
			if event["ok"] == false {
				lintFailures++
			}
		case "lint.retry", "tests.retry":
			retries++
		}
	}
	if lintFailures != 2 {
		t.Fatalf("lint.result false = %d; esperado 2", lintFailures)
	}
	if retries != 0 {
		t.Fatalf("eventos de retry inesperados: %d", retries)
	}
}

func configureDeliverCorrector(t *testing.T, cfg *config.Config, state, scriptBody string) string {
	t.Helper()
	script := writeRetryScript(t, state, "deliver-corrector.sh", scriptBody)
	cfg.Engines["deliver-lint-corrector"] = config.EngineConfig{Driver: "exec", Command: []string{script}}
	if cfg.Stages == nil {
		cfg.Stages = map[string]config.StageConfig{}
	}
	cfg.Stages["correct"] = config.StageConfig{Engine: "deliver-lint-corrector"}
	return script
}

func TestDeliverBlocksOnLintFailureBeforeCommitAndPR(t *testing.T) {
	p, cfg, run, seam, _ := newPRJSONDelivery(t, "run-deliver-lint-block", DeliveryModePR, false)
	writePRJSONArtifact(t, run, `{"title":"feat(test): lint gate","labels":[]}`)
	state := t.TempDir()
	configureDeliverCorrector(t, cfg, state, `#!/bin/sh
dir='`+state+`'
mkdir -p "$dir"
`+retryCounterScript(state, "correct-count")+`printf 'correcao %s\n' "$n" >> corrected.txt
echo "corrigido $n"
`)
	lintCommand := writeRetryScript(t, state, "lint-block.sh", `#!/bin/sh
printf 'LINT_BLOCK_MARKER\n'
exit 1
`)
	cfg.Defaults.MaxTestRetries = 2
	cfg.Codebase.LintCommands = []string{lintCommand}
	cfg.Codebase.TestCommands = []string{"true"}
	headBefore := strings.TrimSpace(runTestGit(t, run.Worktree, "rev-parse", "HEAD"))

	err := deliverWithTrace(t, p, run)
	if !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("deliver = %v; esperado ErrDeliveryPending", err)
	}
	if seam.Calls != 0 {
		t.Fatalf("createPR chamado %d vez(es); não deveria", seam.Calls)
	}
	if headAfter := strings.TrimSpace(runTestGit(t, run.Worktree, "rev-parse", "HEAD")); headAfter != headBefore {
		t.Fatalf("commit não deveria ocorrer: %s -> %s", headBefore, headAfter)
	}
	if got := retryCounter(state, "correct-count"); got != 2 {
		t.Fatalf("corretor chamado %d vez(es); esperado 2", got)
	}
	events := readEvents(t, cfg, run.ID)
	var retries []map[string]any
	lastLintOK := true
	for _, event := range events {
		switch event["name"] {
		case "lint.retry":
			retries = append(retries, event)
		case "lint.result":
			lastLintOK = event["ok"].(bool)
		}
	}
	if len(retries) != 2 {
		t.Fatalf("lint.retry = %d; esperado 2: %+v", len(retries), retries)
	}
	for i, event := range retries {
		if event["stage"] != "deliver" || event["attempt"] != float64(i+1) {
			t.Fatalf("lint.retry[%d] inesperado: %+v", i, event)
		}
	}
	if lastLintOK {
		t.Fatal("último lint.result deveria ser false")
	}
	blocked, err := os.ReadFile(filepath.Join(run.Worktree, ".aiw-run", "delivery-blocked.md"))
	if err != nil {
		t.Fatalf("delivery-blocked.md ausente: %v", err)
	}
	for _, want := range []string{"lint local falhou antes da entrega", "LINT_BLOCK_MARKER"} {
		if !strings.Contains(string(blocked), want) {
			t.Fatalf("delivery-blocked.md sem %q:\n%s", want, blocked)
		}
	}
	mirrorPath := filepath.Join(p.runDir(run), "delivery-blocked.md")
	if data, err := os.ReadFile(mirrorPath); err != nil || string(data) != string(blocked) {
		t.Fatalf("delivery-blocked.md espelhado = %q err=%v", data, err)
	}
	if run.Artifacts["delivery-blocked.md"] != mirrorPath {
		t.Fatalf("Artifacts[delivery-blocked.md] = %q", run.Artifacts["delivery-blocked.md"])
	}
}

func TestDeliverCorrectionMakesLintGreenAndCreatesPR(t *testing.T) {
	p, cfg, run, seam, _ := newPRJSONDelivery(t, "run-deliver-lint-fix", DeliveryModePR, false)
	writePRJSONArtifact(t, run, `{"title":"feat(test): lint gate","labels":[]}`)
	state := t.TempDir()
	configureDeliverCorrector(t, cfg, state, `#!/bin/sh
dir='`+state+`'
mkdir -p "$dir"
`+retryCounterScript(state, "correct-count")+`printf 'corrigido %s\n' "$n" >> corrected.txt
echo "corrigido $n"
`)
	lintCommand := writeRetryScript(t, state, "lint-once.sh", `#!/bin/sh
dir='`+state+`'
mkdir -p "$dir"
`+retryCounterScript(state, "lint-count")+`if [ "$n" -eq 1 ]; then
  printf 'LINT_DELIVER_FAIL_1\n'
  exit 1
fi
printf 'LINT_DELIVER_PASS\n'
exit 0
`)
	cfg.Defaults.MaxTestRetries = 1
	cfg.Codebase.LintCommands = []string{lintCommand}
	cfg.Codebase.TestCommands = []string{"true"}

	err := deliverWithTrace(t, p, run)
	if !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("deliver = %v; esperado ErrDeliveryPending após abrir PR manual", err)
	}
	if seam.Calls != 1 {
		t.Fatalf("createPR chamado %d vez(es); esperado 1", seam.Calls)
	}
	if got := retryCounter(state, "correct-count"); got != 1 {
		t.Fatalf("corretor chamado %d vez(es); esperado 1", got)
	}
	subject := strings.TrimSpace(runTestGit(t, run.Worktree, "log", "-1", "--format=%s"))
	if subject != "feat(test): lint gate" {
		t.Fatalf("assunto do commit = %q", subject)
	}
	changedFiles := runTestGit(t, run.Worktree, "show", "--name-only", "--format=", "HEAD")
	if !strings.Contains(changedFiles, "corrected.txt") {
		t.Fatalf("commit sem arquivo da correção:\n%s", changedFiles)
	}
	lintLog, err := os.ReadFile(filepath.Join(run.Worktree, ".aiw-run", "lint.log"))
	if err != nil || !strings.Contains(string(lintLog), "[ok]") {
		t.Fatalf("lint.log final = %q err=%v", lintLog, err)
	}
	events := readEvents(t, cfg, run.ID)
	lintRetries := 0
	lastLintOK := false
	for _, event := range events {
		if event["name"] == "lint.retry" {
			lintRetries++
		}
		if event["name"] == "lint.result" {
			lastLintOK = event["ok"].(bool)
		}
	}
	if lintRetries != 1 || !lastLintOK {
		t.Fatalf("lint.retry=%d lastLintOK=%v", lintRetries, lastLintOK)
	}
}

func TestDeliverSkipsLintOnExistingPRWithoutChanges(t *testing.T) {
	p, cfg, run, seam, _ := newPRJSONDelivery(t, "run-deliver-lint-skip", DeliveryModePR, false)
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
	runTestGit(t, run.Worktree, "checkout", "--", ".")
	if err := os.Remove(filepath.Join(run.Worktree, "extra-change.txt")); err != nil {
		t.Fatal(err)
	}
	state := t.TempDir()
	lintCommand := writeRetryScript(t, state, "lint-counter.sh", `#!/bin/sh
dir='`+state+`'
mkdir -p "$dir"
`+retryCounterScript(state, "lint-count")+`printf 'LINT_SHOULD_NOT_RUN\n'
exit 0
`)
	cfg.Codebase.LintCommands = []string{lintCommand}
	cfg.Codebase.TestCommands = []string{"true"}

	err := deliverWithTrace(t, p, run)
	if !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("deliver = %v; esperado ErrDeliveryPending", err)
	}
	if seam.Calls != 0 {
		t.Fatalf("createPR chamado %d vez(es)", seam.Calls)
	}
	if got := retryCounter(state, "lint-count"); got != 0 {
		t.Fatalf("lint executado %d vez(es); esperado 0", got)
	}
	if _, err := os.Stat(filepath.Join(run.Worktree, ".aiw-run", "lint.log")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("lint.log não deveria existir: %v", err)
	}
}

func TestDeliverWithEmptyLintCommandsPreservesCurrentBehavior(t *testing.T) {
	p, cfg, run, seam, _ := newPRJSONDelivery(t, "run-deliver-lint-empty", DeliveryModePR, false)
	writePRJSONArtifact(t, run, `{"title":"feat(test): sem lint","labels":[]}`)
	state := t.TempDir()
	testCommand := writeRetryScript(t, state, "test-counter.sh", `#!/bin/sh
dir='`+state+`'
mkdir -p "$dir"
`+retryCounterScript(state, "test-count")+`printf 'TEST_SHOULD_NOT_RUN\n'
exit 0
`)
	cfg.Codebase.LintCommands = nil
	cfg.Codebase.TestCommands = []string{testCommand}

	err := deliverWithTrace(t, p, run)
	if !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("deliver = %v; esperado ErrDeliveryPending", err)
	}
	if seam.Calls != 1 {
		t.Fatalf("createPR chamado %d vez(es); esperado 1", seam.Calls)
	}
	if got := retryCounter(state, "test-count"); got != 0 {
		t.Fatalf("test_commands executado %d vez(es) no deliver sem lint; esperado 0", got)
	}
	events := readEvents(t, cfg, run.ID)
	for _, event := range events {
		if event["name"] == "tests.result" || event["name"] == "lint.result" {
			t.Fatalf("evento inesperado no deliver sem lint: %+v", event)
		}
	}
	if _, err := os.Stat(filepath.Join(run.Worktree, ".aiw-run", "test.log")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("test.log não deveria ser criado: %v", err)
	}
}

func TestSyncBranchLintFailsBeforePush(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newBranchSyncFixture(t, nil)
	if err := f.wt.Push(ctx); err != nil {
		t.Fatal(err)
	}
	oldHead, err := f.wt.Head(ctx)
	if err != nil {
		t.Fatal(err)
	}
	f.cfg.Codebase.LintCommands = []string{"printf 'LINT_SYNC_FAIL\n'; exit 1"}
	f.cfg.Codebase.TestCommands = []string{"true"}
	f.advanceMain(t, "change.txt", "main change\n")
	remoteBefore := f.remoteHead(t)

	res, err := f.pipeline.SyncBranch(ctx, f.run.ID, SyncBranchOptions{Strategy: SyncBranchMerge})
	if err == nil {
		t.Fatal("lint falhando deveria retornar erro")
	}
	if res.Result != "failed" || !strings.Contains(err.Error(), "lint local falhou após sincronizar a branch") {
		t.Fatalf("result=%+v err=%v", res, err)
	}
	if head, err := f.wt.Head(ctx); err != nil || head != oldHead {
		t.Fatalf("HEAD = %s err=%v, esperado %s", head, err, oldHead)
	}
	if f.remoteHead(t) != remoteBefore {
		t.Fatalf("push deveria ter sido bloqueado")
	}
	if after := f.reload(t); after.BranchSync == nil || after.BranchSync.Status != "failed" {
		t.Fatalf("BranchSync = %+v", after.BranchSync)
	}
	data, err := os.ReadFile(filepath.Join(f.run.Worktree, ".aiw-run", "lint.log"))
	if err != nil || !strings.Contains(string(data), "LINT_SYNC_FAIL") {
		t.Fatalf("lint.log = %q err=%v", data, err)
	}
}

func TestSyncBranchRebaseLintFailsBeforePush(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newBranchSyncFixture(t, nil)
	writeBranchSyncFile(t, filepath.Join(f.wt.Path, "feature.txt"), "feature\n")
	commitAllTest(t, f.wt.Path, "feature")
	if err := f.wt.Push(ctx); err != nil {
		t.Fatal(err)
	}
	oldHead, err := f.wt.Head(ctx)
	if err != nil {
		t.Fatal(err)
	}
	f.cfg.Codebase.LintCommands = []string{"printf 'LINT_REBASE_FAIL\n'; exit 1"}
	f.cfg.Codebase.TestCommands = []string{"true"}
	f.advanceMain(t, "main.txt", "main change\n")
	remoteBefore := f.remoteHead(t)

	res, err := f.pipeline.SyncBranch(ctx, f.run.ID, SyncBranchOptions{Strategy: SyncBranchRebase, Force: true})
	if err == nil {
		t.Fatal("lint falhando no rebase deveria retornar erro")
	}
	if res.Result != "failed" || res.Stage != "tests" || res.FailureKind != BranchSyncFailureTest || !strings.Contains(err.Error(), "lint local falhou após sincronizar a branch") {
		t.Fatalf("result=%+v err=%v", res, err)
	}
	if head, err := f.wt.Head(ctx); err != nil || head != oldHead {
		t.Fatalf("HEAD = %s err=%v, esperado %s", head, err, oldHead)
	}
	if f.remoteHead(t) != remoteBefore {
		t.Fatalf("push deveria ter sido bloqueado: %s -> %s", remoteBefore, f.remoteHead(t))
	}
	after := f.reload(t)
	if after.BranchSync == nil || after.BranchSync.Status != "failed" || after.BranchSync.Stage != "tests" || after.BranchSync.FailureKind != BranchSyncFailureTest {
		t.Fatalf("BranchSync = %+v", after.BranchSync)
	}
	data, err := os.ReadFile(filepath.Join(f.run.Worktree, ".aiw-run", "lint.log"))
	if err != nil || !strings.Contains(string(data), "LINT_REBASE_FAIL") {
		t.Fatalf("lint.log = %q err=%v", data, err)
	}
	mirror, err := os.ReadFile(filepath.Join(f.cfg.RunsDir(), f.run.ID, "lint.log"))
	if err != nil || string(mirror) != string(data) {
		t.Fatalf("lint.log espelhado = %q err=%v", mirror, err)
	}
	if after.Artifacts["lint.log"] != filepath.Join(f.cfg.RunsDir(), f.run.ID, "lint.log") {
		t.Fatalf("Artifacts[lint.log] = %q", after.Artifacts["lint.log"])
	}
	events := readEvents(t, f.cfg, f.run.ID)
	failedEvent := false
	for _, event := range events {
		if event["name"] == "lint.result" && event["ok"] == false {
			failedEvent = true
		}
		if event["name"] == "branch.sync.failed" && event["stage"] != "tests" {
			t.Fatalf("branch.sync.failed stage = %v; esperado tests", event["stage"])
		}
	}
	if !failedEvent {
		t.Fatalf("evento lint.result false ausente: %+v", events)
	}
}

func TestResolveMergeConflictLintFailsBeforePush(t *testing.T) {
	t.Parallel()
	f := newBranchSyncFixture(t, func(repo string) {
		writeBranchSyncFile(t, filepath.Join(repo, "conflict.txt"), "base\n")
	})
	installConflictResolver(t, f, "conflict.txt", "resolved\n")
	f.causeConflict(t, "feature\n", "main\n")
	f.cfg.Codebase.LintCommands = []string{"printf 'LINT_CONFLICT_FAIL\n'; exit 1"}
	f.cfg.Codebase.TestCommands = []string{"true"}
	remoteBefore := f.remoteHead(t)

	handled, err := f.resolveDeliveryConflict(t)
	if !handled || !errors.Is(err, ErrDeliveryPending) || !strings.Contains(err.Error(), "lint local falhou após resolver conflito de merge") {
		t.Fatalf("handled=%v err=%v", handled, err)
	}
	if f.remoteHead(t) != remoteBefore {
		t.Fatalf("push não deveria ocorrer: %s -> %s", remoteBefore, f.remoteHead(t))
	}
	artifact, err := os.ReadFile(filepath.Join(f.wt.Path, ".aiw-run", "conflict-blocked.md"))
	if err != nil {
		t.Fatalf("conflict-blocked.md: %v", err)
	}
	for _, want := range []string{"O lint local falhou após a resolução", "LINT_CONFLICT_FAIL"} {
		if !strings.Contains(string(artifact), want) {
			t.Fatalf("conflict-blocked.md sem %q:\n%s", want, artifact)
		}
	}
}

func TestPrepareLocalDeliveryLintFails(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newBranchSyncFixture(t, nil)
	f.cfg.Codebase.LintCommands = []string{"printf 'LINT_LOCAL_FAIL\n'; exit 1"}
	f.cfg.Codebase.TestCommands = []string{"true"}
	f.pipeline.Telemetry = telemetry.NewRecorder()
	trace := f.pipeline.Telemetry.Start(ctx, telemetry.TraceInfo{ID: f.run.ID, Name: "test.local-lint"})

	_, err := f.pipeline.prepareLocalDelivery(ctx, f.run, trace, "main", 0)
	if !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("err = %v; esperado ErrDeliveryPending", err)
	}
	for _, want := range []string{"lint local falhou após integrar main", "LINT_LOCAL_FAIL"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("erro sem %q: %v", want, err)
		}
	}
	loaded := f.reload(t)
	if loaded.Delivery == nil || loaded.Delivery.Status != "tests_failed" {
		t.Fatalf("Delivery = %+v", loaded.Delivery)
	}
}

func TestCIFixLintFailsBeforeCommitAndPush(t *testing.T) {
	p, cfg, run, wt, check, trace := newCIFixCommitScenario(t, "run-ci-lint-fail", "FIX_CODE", false)
	cfg.Codebase.LintCommands = []string{"printf 'LINT_CI_FAIL\n'; exit 1"}
	cfg.Codebase.TestCommands = []string{"true"}
	headBefore := strings.TrimSpace(runTestGit(t, wt.Path, "rev-parse", "HEAD"))
	remoteBefore := strings.TrimSpace(extRemoteHeadForTest(t, cfg, run))

	ok, err := p.remediateCIFailure(context.Background(), run, trace, wt, check, 0)
	if ok || err == nil {
		t.Fatalf("remediateCIFailure = %v, %v; esperado bloqueio", ok, err)
	}
	if headAfter := strings.TrimSpace(runTestGit(t, wt.Path, "rev-parse", "HEAD")); headAfter != headBefore {
		t.Fatalf("commit não deveria ocorrer: %s -> %s", headBefore, headAfter)
	}
	if remoteAfter := strings.TrimSpace(extRemoteHeadForTest(t, cfg, run)); remoteAfter != remoteBefore {
		t.Fatalf("push não deveria ocorrer: %s -> %s", remoteBefore, remoteAfter)
	}
	blockers, err := os.ReadFile(filepath.Join(wt.Path, ".aiw-run", "ci-blockers.md"))
	if err != nil {
		t.Fatalf("ci-blockers.md: %v", err)
	}
	for _, want := range []string{"lint local falhou após a correção", "LINT_CI_FAIL"} {
		if !strings.Contains(string(blockers), want) {
			t.Fatalf("ci-blockers.md sem %q:\n%s", want, blockers)
		}
	}
	if countEvents(t, cfg, run.ID, "ci.fix.blocked") != 1 {
		t.Fatal("evento ci.fix.blocked ausente")
	}
}

func TestExternalReviewLintFailsBeforePush(t *testing.T) {
	p, cfg, run, wt, reviewer, _, _ := externalRetryFixture(t, "run-external-lint-fail", 1, "#!/bin/sh\nexit 0\n")
	cfg.Codebase.LintCommands = []string{"printf 'LINT_EXTREVIEW_FAIL\n'; exit 1"}
	cfg.Codebase.TestCommands = []string{"true"}
	remoteBefore := strings.TrimSpace(extRemoteHeadForTest(t, cfg, run))
	feedback := []source.PullRequestFeedback{{ID: "pr-comment:IC_external", Kind: "comment", Body: "Comentário externo."}}
	trace := p.Telemetry.Start(context.Background(), telemetry.TraceInfo{ID: run.ID, Name: "test.external-lint"})
	defer trace.End(nil, nil)
	outcome, err := p.handleExternalReview(context.Background(), run, trace, wt, reviewer, source.PullRequest{URL: run.PRURL}, externalReviewRequest{Feedback: feedback}, 0)
	if !errors.Is(err, ErrDeliveryPending) || !outcome.Handled || outcome.Fixed {
		t.Fatalf("outcome=%+v err=%v", outcome, err)
	}
	if !strings.Contains(err.Error(), "lint falhou após correção de review externo") {
		t.Fatalf("erro = %v", err)
	}
	if remoteAfter := strings.TrimSpace(extRemoteHeadForTest(t, cfg, run)); remoteAfter != remoteBefore {
		t.Fatalf("push não deveria ocorrer: %s -> %s", remoteBefore, remoteAfter)
	}
	blocked, err := os.ReadFile(filepath.Join(run.Worktree, ".aiw-run", "external-review-blocked.md"))
	if err != nil {
		t.Fatalf("external-review-blocked.md: %v", err)
	}
	if !strings.Contains(string(blocked), "LINT_EXTREVIEW_FAIL") || !strings.Contains(string(blocked), "lint local falhou") {
		t.Fatalf("external-review-blocked.md inesperado:\n%s", blocked)
	}
}

func TestExternalSyncLintFailsBeforePush(t *testing.T) {
	f := newExternalSyncFixture(t, "run-ext-lint-fail", "manual")
	f.cfg.Codebase.LintCommands = []string{"printf 'LINT_EXT_SYNC_FAIL\n'; exit 1"}
	f.cfg.Codebase.TestCommands = []string{"true"}
	writeTestFile(t, filepath.Join(f.extDir, "remote-note.txt"), "base\n")
	runTestGit(t, f.extDir, "add", "-A")
	runTestGit(t, f.extDir, "commit", "-m", "ext base")
	runTestGit(t, f.extDir, "push", "origin", f.run.Branch)
	remote := strings.TrimSpace(runTestGit(t, f.extDir, "rev-parse", "HEAD"))
	f.localCommit("local.txt", "local\n")
	trace := f.p.Telemetry.Start(context.Background(), telemetry.TraceInfo{ID: f.run.ID, Name: "test.ext-lint"})
	outcome, err := f.p.absorbExternalHead(context.Background(), f.run, trace, externalSyncResume, nil)
	if err == nil || !errors.Is(err, ErrDeliveryPending) || !strings.Contains(err.Error(), "tests_failed") {
		t.Fatalf("absorb err = %v outcome=%+v", err, outcome)
	}
	loaded := f.reload()
	if loaded.ExternalSync == nil || loaded.ExternalSync.Status != externalSyncStatusFailed || loaded.ExternalSync.ReasonCode != externalSyncReasonTestsFailed || !loaded.ExternalSync.TestsInvalidated {
		t.Fatalf("external_sync = %+v", loaded.ExternalSync)
	}
	if !strings.Contains(loaded.ExternalSync.Reason, "lint") {
		t.Fatalf("reason = %q; esperado mencionar lint", loaded.ExternalSync.Reason)
	}
	log, err := os.ReadFile(filepath.Join(f.wt.Path, ".aiw-run", "lint.log"))
	if err != nil || !strings.Contains(string(log), "LINT_EXT_SYNC_FAIL") {
		t.Fatalf("lint.log = %q err=%v", log, err)
	}
	if strings.TrimSpace(extRemoteHeadForTest(t, f.cfg, f.run)) != remote {
		t.Fatalf("push não deveria ocorrer após lint falhar")
	}
	events := readEvents(t, f.cfg, f.run.ID)
	lintFailed := false
	for _, event := range events {
		if event["name"] == "lint.result" && event["ok"] == false {
			lintFailed = true
		}
	}
	if !lintFailed {
		t.Fatalf("evento lint.result false ausente: %+v", events)
	}
}

func extRemoteHeadForTest(t *testing.T, cfg *config.Config, run *RunState) string {
	t.Helper()
	out := runTestGit(t, run.Worktree, "ls-remote", "origin", "refs/heads/"+run.Branch)
	fields := strings.Fields(out)
	if len(fields) == 0 {
		return ""
	}
	return fields[0]
}
