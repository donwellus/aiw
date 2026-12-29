package pipeline

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/donwellus/aiw/internal/ci"
	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/source"
	"github.com/donwellus/aiw/internal/telemetry"
)

func readRunDirEvents(t *testing.T, dir string) []map[string]any {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, "events.jsonl"))
	if err != nil {
		t.Fatalf("lendo eventos: %v", err)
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

func findRunEvent(events []map[string]any, name string) map[string]any {
	for _, event := range events {
		if event["name"] == name {
			return event
		}
	}
	return nil
}

func findRunEventWhere(events []map[string]any, name string, match func(map[string]any) bool) map[string]any {
	for _, event := range events {
		if event["name"] == name && match(event) {
			return event
		}
	}
	return nil
}

func assertDigestRender(t *testing.T, text, logPath string, wantLines ...string) {
	t.Helper()
	for _, want := range []string{"[L", logPath} {
		if !strings.Contains(text, want) {
			t.Fatalf("extrato sem %q:\n%s", want, text)
		}
	}
	for _, line := range wantLines {
		if !strings.Contains(text, line) {
			t.Fatalf("extrato sem linha esperada %q:\n%s", line, text)
		}
	}
}

func writeAlwaysFailLogScript(t *testing.T, dir, name, logContent string) string {
	t.Helper()
	logPath := filepath.Join(dir, name+".log")
	writeTestFile(t, logPath, logContent)
	return writeRetryScript(t, dir, name+".sh", "#!/bin/sh\ncat '"+logPath+"'\nexit 1\n")
}

func writeFailOnceLogScript(t *testing.T, dir, name, logContent string) string {
	t.Helper()
	logPath := filepath.Join(dir, name+".log")
	writeTestFile(t, logPath, logContent)
	script := "#!/bin/sh\ndir='" + dir + "'\n" +
		retryCounterScript(dir, name+"-count") +
		"if [ \"$n\" -eq 1 ]; then\n" +
		"  cat '" + logPath + "'\n" +
		"  exit 1\n" +
		"fi\n" +
		"printf 'PASS_MARKER\\n'\nexit 0\n"
	return writeRetryScript(t, dir, name+".sh", script)
}

func indexFailureLog(count int) string {
	var b strings.Builder
	for i := 0; i < count; i++ {
		fmt.Fprintf(&b, "FAIL caso %02d %s\n", i, strings.Repeat("detalhe ", 400))
	}
	return b.String()
}

func goTestJSONAdapterFailureLog(count int) string {
	var b strings.Builder
	for i := 0; i < count; i++ {
		testName := fmt.Sprintf("TestFailure%03d%s", i, strings.Repeat("X", 120))
		fmt.Fprintf(&b, `{"Action":"fail","Package":"example.com/p","Test":"%s"}`+"\n", testName)
	}
	return b.String()
}

func longFailureLog(secret string) string {
	var b strings.Builder
	if secret != "" {
		b.WriteString("token " + secret + "\n")
	}
	for i := 0; i < 120; i++ {
		b.WriteString("linha neutra de saída do comando\n")
	}
	b.WriteString("--- FAIL: TestFim (0.00s)\n")
	b.WriteString("    fim_test.go:12: expected 1 got 2\n")
	b.WriteString("FAIL\n")
	return b.String()
}

func TestDigestPromptLogEmitsEventAndRedacts(t *testing.T) {
	t.Parallel()
	_, p, run, _ := newLintTestConfig(t, nil, nil)
	run.Stage = "deliver"
	if err := os.MkdirAll(p.runDir(run), 0o755); err != nil {
		t.Fatal(err)
	}
	secret := "ghp_abcdefghijklmnop"
	raw := longFailureLog(secret)
	logPath := p.workArtifact(run, "test.log")
	p.writeWork(run, "test.log", raw)

	block := p.digestLogBlock(run, "unit.local", logPath, raw, 30000)
	if strings.Contains(block, secret) {
		t.Fatal("segredo vazou para o extrato")
	}
	for _, want := range []string{"--- FAIL: TestFim", "[extrato do log: estratégia=", logPath} {
		if !strings.Contains(block, want) {
			t.Fatalf("extrato sem %q:\n%s", want, block)
		}
	}
	persisted, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(persisted), secret) {
		t.Fatal("arquivo local deveria preservar o conteúdo original")
	}
	events := readRunDirEvents(t, p.runDir(run))
	digest := findRunEvent(events, "log.digest")
	if digest == nil {
		t.Fatalf("evento log.digest ausente: %+v", events)
	}
	if digest["use"] != "unit.local" || digest["log_path"] != logPath || digest["stage"] != "deliver" {
		t.Fatalf("metadados do evento = %+v", digest)
	}
	if digest["original_bytes"] != float64(len(raw)) || digest["strategy"] != "failure_window" || digest["truncated"] != true {
		t.Fatalf("métricas do evento = %+v", digest)
	}
	if digest["shown_bytes"].(float64) > 30000 || digest["lines_total"].(float64) <= 0 || digest["lines_shown"].(float64) <= 0 {
		t.Fatalf("métricas incoerentes: %+v", digest)
	}
	rawEvents, err := os.ReadFile(filepath.Join(p.runDir(run), "events.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawEvents), secret) {
		t.Fatal("segredo vazou para events.jsonl")
	}

	short := p.digestLogBlock(run, "unit.short", logPath, "log curto\n", 30000)
	if short != "log curto\n" {
		t.Fatalf("log curto alterado: %q", short)
	}
}

func TestReviewPromptUsesDigestAndRedacts(t *testing.T) {
	t.Parallel()
	tail := "printf 'APROVADO\\n' > .aiw-run/review.md\n"
	p, run, state := newReviewFixture(t, "run-review-digest", nil, tail)
	diff := "diff --git a/README.md b/README.md\n--- a/README.md\n+++ b/README.md\n@@ -1 +1 @@\n-a\n+b\n"
	writeReviewWorkFile(t, run, "diff.patch", diff)
	secret := "ghp_abcdefghijklmnop"
	raw := longFailureLog(secret)
	p.writeWork(run, "test.log", raw)

	if _, err := callRunReview(t, p, run, raw, 0); err != nil {
		t.Fatalf("runReview: %v", err)
	}
	prompt := readReviewStateFile(t, state, "review-prompt-1.txt")
	if strings.Contains(prompt, secret) {
		t.Fatal("segredo vazou para o prompt de review")
	}
	for _, want := range []string{
		"Log de testes (extrato: estratégia failure_window",
		"linhas citadas [L<n>] referem-se ao log completo em " + p.workArtifact(run, "test.log"),
		"--- FAIL: TestFim",
		"Índice de falhas:",
		"--- FAIL: TestFim (0.00s)",
	} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("prompt sem %q:\n%s", want, prompt)
		}
	}
	if strings.Contains(prompt, "...(truncado)") {
		t.Fatal("prompt não deveria conter ...(truncado)")
	}
	events := readRunDirEvents(t, p.runDir(run))
	digest := findRunEvent(events, "log.digest")
	if digest == nil || digest["use"] != "review.test_log" || digest["strategy"] != "failure_window" {
		t.Fatalf("log.digest inesperado: %+v", digest)
	}
	selected := findRunEvent(events, "prompt.selected")
	if selected == nil || selected["prompt"] != "review" {
		t.Fatalf("prompt.selected ausente: %+v", events)
	}
	if selected["inline_test_log_bytes"] != digest["shown_bytes"] {
		t.Fatalf("inline_test_log_bytes=%v, shown_bytes=%v", selected["inline_test_log_bytes"], digest["shown_bytes"])
	}
	if selected["inline_test_log_bytes"].(float64) >= float64(len(raw)) {
		t.Fatalf("prompt.selected não refletiu a redução: %+v", selected)
	}
	rawEvents, err := os.ReadFile(filepath.Join(p.runDir(run), "events.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawEvents), secret) {
		t.Fatal("segredo vazou para events.jsonl")
	}
	persisted, err := os.ReadFile(p.workArtifact(run, "test.log"))
	if err != nil || !strings.Contains(string(persisted), secret) {
		t.Fatalf("test.log local deveria manter o original: err=%v", err)
	}
}

func TestCICaptureAndCICorrectPromptRedactsAndDigests(t *testing.T) {
	p, cfg, run, wt, check, trace := newCIFixCommitScenario(t, "run-ci-correct-digest", "NEEDS_CLARIFICATION", false)
	state := t.TempDir()
	promptPath := filepath.Join(state, "ci-correct-prompt.txt")
	script := writeRetryScript(t, state, "capture-prompt.sh", "#!/bin/sh\nprintf '%s' \"$1\" > '"+promptPath+"'\nprintf 'DECISION: NEEDS_CLARIFICATION\\nDETAILS: contexto insuficiente\\n'\n")
	cfg.Engines["fixer"] = config.EngineConfig{Driver: "exec", Command: []string{script}}

	secret := "ghp_abcdefghijklmnop"
	raw := longFailureLog(secret)
	captured, truncated, original := ci.TruncateCaptureLog(raw, 700)
	if !truncated || original != len(raw) {
		t.Fatalf("captura: truncated=%v original=%d", truncated, original)
	}
	p.CI = &fakeCIProvider{result: ci.LogResult{
		Log:           captured,
		Truncated:     truncated,
		OriginalBytes: original,
		Metadata:      ci.LogMetadata{Provider: "github", Check: "verify", Conclusion: "FAILURE"},
	}}

	ok, err := p.remediateCIFailure(context.Background(), run, trace, wt, check, 0)
	if ok || !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("remediateCIFailure = %v, %v; esperado bloqueio", ok, err)
	}
	entry := p.ciFixState(run).CILogs["verify"]
	if entry.Path == "" {
		t.Fatal("caminho do log de CI ausente")
	}
	persisted, err := os.ReadFile(p.workArtifact(run, filepath.Base(entry.Path)))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(persisted), secret) {
		t.Fatal("segredo vazou para o arquivo de CI persistido")
	}
	if !strings.Contains(string(persisted), "--- FAIL: TestFim") || !strings.Contains(string(persisted), "omitid") {
		t.Fatalf("log de CI persistido sem falha/marcador:\n%s", persisted)
	}

	rendered, err := os.ReadFile(promptPath)
	if err != nil {
		t.Fatal(err)
	}
	prompt := string(rendered)
	if strings.Contains(prompt, secret) {
		t.Fatal("segredo vazou para o prompt ci-correct")
	}
	logPath := p.workArtifact(run, "ci-failure-round-1.log")
	assertDigestRender(t, prompt, logPath, "Log do CI (extrato: estratégia failure_window", "--- FAIL: TestFim", "Índice de falhas:")

	events := readRunDirEvents(t, p.runDir(run))
	digest := findRunEventWhere(events, "log.digest", func(e map[string]any) bool { return e["use"] == "ci_correct" })
	if digest == nil || digest["original_bytes"] != float64(len(captured)) || digest["strategy"] != "failure_window" {
		t.Fatalf("log.digest do CI inesperado: %+v", digest)
	}
	selected := findRunEventWhere(events, "prompt.selected", func(e map[string]any) bool { return e["prompt"] == "ci-correct" })
	if selected == nil {
		t.Fatalf("prompt.selected de ci-correct ausente: %+v", events)
	}
	if selected["inline_ci_log_bytes"] != digest["shown_bytes"] {
		t.Fatalf("inline_ci_log_bytes=%v, shown_bytes=%v", selected["inline_ci_log_bytes"], digest["shown_bytes"])
	}
	rawEvents, err := os.ReadFile(filepath.Join(p.runDir(run), "events.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawEvents), secret) {
		t.Fatal("segredo vazou para events.jsonl")
	}
}

func TestEnsureTestsRetryDigestAndPromptSelected(t *testing.T) {
	_, cfg, ref, task := setupProject(t, "    spec: false\n    plan: false\n")
	state := t.TempDir()
	rawLog := longFailureLog("")
	testScript := writeFailOnceLogScript(t, state, "test-once", rawLog)
	implementScript := writeRetryScript(t, state, "implement.sh", "#!/bin/sh\ndir='"+state+"'\nmkdir -p \"$dir\"\n"+
		retryCounterScript(state, "implement-count")+
		"printf '%s' \"$1\" > \"$dir/implement-prompt-$n.txt\"\necho \"implementacao $n\"\n")
	cfg.Defaults.MaxTestRetries = 1
	cfg.Codebase.TestCommands = []string{testScript}
	cfg.Engines["digest-implement"] = config.EngineConfig{Driver: "exec", Command: []string{implementScript}}
	cfg.Stages = map[string]config.StageConfig{"implement": {Engine: "digest-implement"}}
	run, _ := seedDeliveryRun(t, cfg, task, ref, "run-ensure-digest", DeliveryModeLocal)
	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()
	trace := p.Telemetry.Start(context.Background(), telemetry.TraceInfo{ID: run.ID, Name: "test.ensure-digest"})

	ok, err := p.ensureTests(context.Background(), run, trace, &StageState{Name: "test"}, 0)
	if err != nil || !ok {
		t.Fatalf("ensureTests = %v, %v", ok, err)
	}
	promptData, err := os.ReadFile(filepath.Join(state, "implement-prompt-1.txt"))
	if err != nil {
		t.Fatal(err)
	}
	prompt := string(promptData)
	logPath := p.workArtifact(run, "test.log")
	if !strings.Contains(prompt, "Feedback anterior") {
		t.Fatalf("prompt implement sem bloco de feedback:\n%s", prompt)
	}
	assertDigestRender(t, prompt, logPath, "estratégia=failure_window", "--- FAIL: TestFim (0.00s)", "fim_test.go:12")

	expectedLog := "$ " + testScript + "\n" + rawLog + "\n[falhou: exit status 1]\n"
	events := readRunDirEvents(t, p.runDir(run))
	digest := findRunEventWhere(events, "log.digest", func(e map[string]any) bool { return e["use"] == "implement.tests_retry" })
	if digest == nil {
		t.Fatalf("log.digest de implement.tests_retry ausente: %+v", events)
	}
	if digest["original_bytes"] != float64(len(expectedLog)) || digest["strategy"] != "failure_window" || digest["truncated"] != true {
		t.Fatalf("log.digest inesperado: %+v", digest)
	}
	selected := findRunEventWhere(events, "prompt.selected", func(e map[string]any) bool { return e["prompt"] == "implement" })
	if selected == nil {
		t.Fatalf("prompt.selected de implement ausente: %+v", events)
	}
	inlineFeedback, _ := selected["inline_feedback_bytes"].(float64)
	if inlineFeedback <= 0 || inlineFeedback >= float64(len(expectedLog)) {
		t.Fatalf("prompt.selected não refletiu redução: inline_feedback_bytes=%v raw=%d", inlineFeedback, len(expectedLog))
	}
	if inlineFeedback < digest["shown_bytes"].(float64) {
		t.Fatalf("inline_feedback_bytes=%v menor que shown_bytes=%v", inlineFeedback, digest["shown_bytes"])
	}
}

func TestCorrectPromptIndexDigest(t *testing.T) {
	p, cfg, run, state := internalRetryFixture(t, "run-correct-digest-index", 1)
	rawLog := indexFailureLog(20)
	testScript := writeFailOnceLogScript(t, state, "test-index-once", rawLog)
	cfg.Codebase.TestCommands = []string{testScript}
	trace := p.Telemetry.Start(context.Background(), telemetry.TraceInfo{ID: run.ID, Name: "test.correct-index"})
	defer trace.End(nil, nil)
	st := &StageState{Name: "review"}
	if err := p.reviewLoop(context.Background(), run, trace, st, 0); err != nil {
		t.Fatalf("reviewLoop: %v", err)
	}
	promptData, err := os.ReadFile(filepath.Join(state, "correct-prompt-2.txt"))
	if err != nil {
		t.Fatal(err)
	}
	prompt := string(promptData)
	logPath := p.workArtifact(run, "test.log")
	assertDigestRender(t, prompt, logPath, "estratégia=index", "Índice de falhas:")
	for i := 0; i < 20; i++ {
		want := fmt.Sprintf("FAIL caso %02d", i)
		if !strings.Contains(prompt, want) {
			t.Fatalf("prompt correct sem linha de falha %q:\n%s", want, prompt)
		}
	}
	events := readRunDirEvents(t, p.runDir(run))
	digest := findRunEventWhere(events, "log.digest", func(e map[string]any) bool { return e["use"] == "validation.tests" })
	if digest == nil || digest["strategy"] != "index" || digest["truncated"] != true {
		t.Fatalf("log.digest index inesperado: %+v", digest)
	}
	selected := findRunEventWhere(events, "prompt.selected", func(e map[string]any) bool { return e["prompt"] == "correct" })
	if selected == nil {
		t.Fatalf("prompt.selected de correct ausente: %+v", events)
	}
	if inline, _ := selected["inline_feedback_bytes"].(float64); inline <= 0 || inline >= digest["original_bytes"].(float64) {
		t.Fatalf("inline_feedback_bytes=%v original_bytes=%v", selected["inline_feedback_bytes"], digest["original_bytes"])
	}
}

func TestExternalCorrectPromptCollapseDigest(t *testing.T) {
	p, cfg, run, wt, reviewer, state, _ := externalRetryFixture(t, "run-external-digest-collapse", 1, "")
	testScript := writeRetryScript(t, state, "repeat-line.sh", "#!/bin/sh\ndir='"+state+"'\nmkdir -p \"$dir\"\n"+
		retryCounterScript(state, "repeat-count")+
		"if [ \"$n\" -eq 1 ]; then\n"+
		"  printf 'repeat line\\nrepeat line\\nrepeat line\\nrepeat line\\n'\n"+
		"  exit 1\n"+
		"fi\n"+
		"printf 'pass\\n'\nexit 0\n")
	cfg.Codebase.TestCommands = []string{testScript}
	feedback := []source.PullRequestFeedback{{ID: "pr-comment:IC_external", Kind: "comment", Body: "Comentário externo."}}
	trace := p.Telemetry.Start(context.Background(), telemetry.TraceInfo{ID: run.ID, Name: "test.external-collapse"})
	defer trace.End(nil, nil)
	outcome, err := p.handleExternalReview(context.Background(), run, trace, wt, reviewer, source.PullRequest{URL: run.PRURL}, externalReviewRequest{Feedback: feedback}, 0)
	if err != nil || !outcome.Handled || !outcome.Fixed {
		t.Fatalf("handleExternalReview = %+v, %v", outcome, err)
	}
	promptData, err := os.ReadFile(filepath.Join(state, "external-prompt-2.txt"))
	if err != nil {
		t.Fatal(err)
	}
	prompt := string(promptData)
	logPath := p.workArtifact(run, "test.log")
	assertDigestRender(t, prompt, logPath, "estratégia=full", "(4 linhas repetidas) repeat line")
	events := readRunDirEvents(t, p.runDir(run))
	digest := findRunEventWhere(events, "log.digest", func(e map[string]any) bool {
		return e["use"] == "validation.tests" && e["strategy"] == "full" && e["truncated"] == true
	})
	if digest == nil {
		t.Fatalf("log.digest de colapso ausente: %+v", events)
	}
}

func TestReviewBlockersArtifactDigestsLongLog(t *testing.T) {
	p, cfg, run, state := internalRetryFixture(t, "run-review-blockers-digest", 1)
	rawLog := longFailureLog("")
	cfg.Codebase.TestCommands = []string{writeAlwaysFailLogScript(t, state, "review-test-fail", rawLog)}
	trace := p.Telemetry.Start(context.Background(), telemetry.TraceInfo{ID: run.ID, Name: "test.review-blockers-digest"})
	defer trace.End(nil, nil)
	st := &StageState{Name: "review"}
	err := p.reviewLoop(context.Background(), run, trace, st, 0)
	if !errors.Is(err, ErrPaused) {
		t.Fatalf("reviewLoop err = %v; esperado ErrPaused", err)
	}
	data, err := os.ReadFile(filepath.Join(run.Worktree, ".aiw-run", "review-blockers.md"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	if !strings.Contains(text, "testes falharam após a correção da revisão") {
		t.Fatalf("review-blockers.md sem motivo:\n%s", text)
	}
	assertDigestRender(t, text, p.workArtifact(run, "test.log"), "estratégia=failure_window", "--- FAIL: TestFim (0.00s)", "fim_test.go:12", "linhas omitidas")
	events := readRunDirEvents(t, p.runDir(run))
	if digest := findRunEventWhere(events, "log.digest", func(e map[string]any) bool { return e["use"] == "review.blockers_log" }); digest == nil {
		t.Fatalf("log.digest review.blockers_log ausente: %+v", events)
	}
}

func TestDeliveryBlockedArtifactDigestsIndexLog(t *testing.T) {
	state := t.TempDir()
	_, p, run, _ := newLintTestConfig(t, nil, []string{writeAlwaysFailLogScript(t, state, "delivery-test-fail", indexFailureLog(20))})
	run.Stage = "deliver"
	if err := os.MkdirAll(p.runDir(run), 0o755); err != nil {
		t.Fatal(err)
	}
	trace := p.Telemetry.Start(context.Background(), telemetry.TraceInfo{ID: run.ID, Name: "test.delivery-blocked-digest"})
	defer trace.End(nil, nil)
	err := p.validateBeforeDelivery(context.Background(), run, trace, 0)
	if !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("validateBeforeDelivery = %v; esperado ErrDeliveryPending", err)
	}
	data, err := os.ReadFile(filepath.Join(run.Worktree, ".aiw-run", "delivery-blocked.md"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	if !strings.Contains(text, "testes falharam antes da entrega") {
		t.Fatalf("delivery-blocked.md sem motivo:\n%s", text)
	}
	assertDigestRender(t, text, p.workArtifact(run, "test.log"), "estratégia=index", "Índice de falhas:")
	for i := 0; i < 20; i++ {
		want := fmt.Sprintf("FAIL caso %02d", i)
		if !strings.Contains(text, want) {
			t.Fatalf("delivery-blocked.md sem linha de falha %q:\n%s", want, text)
		}
	}
	events := readRunDirEvents(t, p.runDir(run))
	if digest := findRunEventWhere(events, "log.digest", func(e map[string]any) bool { return e["use"] == "delivery.blocked_log" }); digest == nil || digest["strategy"] != "index" {
		t.Fatalf("log.digest delivery.blocked_log inesperado: %+v", digest)
	}
}

func TestConflictBlockedArtifactDigestsCollapseLog(t *testing.T) {
	t.Parallel()
	f := newBranchSyncFixture(t, func(repo string) {
		writeBranchSyncFile(t, filepath.Join(repo, "conflict.txt"), "base\n")
	})
	installConflictResolver(t, f, "conflict.txt", "resolved\n")
	f.causeConflict(t, "feature\n", "main\n")
	state := t.TempDir()
	script := writeRetryScript(t, state, "lint-collapse.sh", "#!/bin/sh\nprintf 'repeat line\\nrepeat line\\nrepeat line\\nrepeat line\\n'\nexit 1\n")
	f.cfg.Codebase.LintCommands = []string{script}
	f.cfg.Codebase.TestCommands = []string{"true"}

	handled, err := f.resolveDeliveryConflict(t)
	if !handled || !errors.Is(err, ErrDeliveryPending) || !strings.Contains(err.Error(), "lint local falhou após resolver conflito de merge") {
		t.Fatalf("handled=%v err=%v", handled, err)
	}
	artifact, err := os.ReadFile(filepath.Join(f.wt.Path, ".aiw-run", "conflict-blocked.md"))
	if err != nil {
		t.Fatalf("conflict-blocked.md: %v", err)
	}
	text := string(artifact)
	if !strings.Contains(text, "O lint local falhou após a resolução") {
		t.Fatalf("conflict-blocked.md sem motivo:\n%s", text)
	}
	assertDigestRender(t, text, filepath.Join(f.wt.Path, ".aiw-run", "lint.log"), "estratégia=full", "(4 linhas repetidas) repeat line")
	events := readRunDirEvents(t, f.pipeline.runDir(f.run))
	if digest := findRunEventWhere(events, "log.digest", func(e map[string]any) bool { return e["use"] == "conflict.validation" }); digest == nil || digest["strategy"] != "full" || digest["truncated"] != true {
		t.Fatalf("log.digest conflict.validation inesperado: %+v", digest)
	}
}

func TestExternalReviewBlockedArtifactDigestsLongLog(t *testing.T) {
	p, cfg, run, wt, reviewer, state, _ := externalRetryFixture(t, "run-external-blocked-digest", 0, "")
	rawLog := longFailureLog("")
	cfg.Codebase.TestCommands = []string{writeAlwaysFailLogScript(t, state, "external-test-fail", rawLog)}
	feedback := []source.PullRequestFeedback{{ID: "pr-comment:IC_external", Kind: "comment", Body: "Comentário externo."}}
	trace := p.Telemetry.Start(context.Background(), telemetry.TraceInfo{ID: run.ID, Name: "test.external-blocked-digest"})
	defer trace.End(nil, nil)
	outcome, err := p.handleExternalReview(context.Background(), run, trace, wt, reviewer, source.PullRequest{URL: run.PRURL}, externalReviewRequest{Feedback: feedback}, 0)
	if !errors.Is(err, ErrDeliveryPending) || !outcome.Handled || outcome.Fixed {
		t.Fatalf("outcome=%+v err=%v; esperado ErrDeliveryPending", outcome, err)
	}
	data, err := os.ReadFile(filepath.Join(run.Worktree, ".aiw-run", "external-review-blocked.md"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	if !strings.Contains(text, "Os testes falharam após a correção") {
		t.Fatalf("external-review-blocked.md sem motivo:\n%s", text)
	}
	assertDigestRender(t, text, p.workArtifact(run, "test.log"), "estratégia=failure_window", "--- FAIL: TestFim (0.00s)", "fim_test.go:12", "linhas omitidas")
	events := readRunDirEvents(t, p.runDir(run))
	if digest := findRunEventWhere(events, "log.digest", func(e map[string]any) bool { return e["use"] == "external_review.validation" }); digest == nil {
		t.Fatalf("log.digest external_review.validation ausente: %+v", events)
	}
}

func TestCIBlockersArtifactDigestsAdapterIndexLog(t *testing.T) {
	_, p, run, _ := newLintTestConfig(t, nil, nil)
	run.Stage = "deliver"
	if err := os.MkdirAll(p.runDir(run), 0o755); err != nil {
		t.Fatal(err)
	}
	rawLog := goTestJSONAdapterFailureLog(250)
	err := p.pauseCIFix(run, "verify", "falha permanente no check verify", rawLog)
	if !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("pauseCIFix = %v; esperado ErrDeliveryPending", err)
	}
	data, err := os.ReadFile(filepath.Join(run.Worktree, ".aiw-run", "ci-blockers.md"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	if !strings.Contains(text, "## Log do CI") {
		t.Fatalf("ci-blockers.md sem bloco de log do CI:\n%s", text)
	}
	logPath := p.workArtifact(run, "ci-failure-verify.log")
	assertDigestRender(t, text, logPath, "estratégia=index", "--- FAIL: TestFailure000", "--- FAIL: TestFailure249", "entradas omitidas")
	events := readRunDirEvents(t, p.runDir(run))
	digest := findRunEventWhere(events, "log.digest", func(e map[string]any) bool { return e["use"] == "ci_fix.blockers_log" })
	if digest == nil || digest["strategy"] != "index" || digest["truncated"] != true || digest["original_bytes"] != float64(len(rawLog)) {
		t.Fatalf("log.digest ci_fix.blockers_log inesperado: %+v", digest)
	}
}
