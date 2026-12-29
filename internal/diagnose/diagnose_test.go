package diagnose

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/engine"
	"github.com/donwellus/aiw/internal/pipeline"
	"github.com/donwellus/aiw/internal/source"
)

func testConfig(root string) *config.Config {
	return &config.Config{Root: root}
}

func testRun(id, worktree string) *pipeline.RunState {
	now := time.Now().UTC()
	return &pipeline.RunState{
		ID:       id,
		Task:     source.Task{ExternalID: "123", Title: "Tarefa de teste", Source: "github"},
		Source:   "github",
		Repo:     "owner/repo",
		Worktree: worktree,
		Status:   "failed",
		Stage:    "test",
		Stages: []pipeline.StageState{
			{Name: "intake", Status: "done", Engine: "fake", Model: "m1", StartedAt: now.Add(-3 * time.Second), EndedAt: now.Add(-2 * time.Second)},
			{Name: "requirements", Status: "done", Engine: "fake", Model: "m1"},
			{Name: "architect", Status: "pending"},
			{Name: "implement", Status: "done", Engine: "fake"},
			{Name: "test", Status: "failed", Engine: "fake", Model: "m2", CostUSD: 0.5, Error: "teste falhou com token ghp_secret123456"},
			{Name: "review", Status: "pending"},
			{Name: "deliver", Status: "pending"},
		},
		Gates:     map[string]string{"spec": "approved", "plan": "approved"},
		Artifacts: map[string]string{},
		Error:     "falha principal",
		CreatedAt: now,
		UpdatedAt: now,
	}
}

func writeEventsFile(t *testing.T, cfg *config.Config, runID string, lines []string) {
	t.Helper()
	dir := filepath.Join(cfg.RunsDir(), runID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "events.jsonl"), []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func writeWorkArtifact(t *testing.T, worktree, name, content string) string {
	t.Helper()
	dir := filepath.Join(worktree, ".aiw-run")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func eventLine(t *testing.T, name string, fields map[string]any) string {
	t.Helper()
	entry := map[string]any{"time": "2026-12-24T10:00:00Z", "name": name}
	for k, v := range fields {
		entry[k] = v
	}
	data, err := json.Marshal(entry)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func findEngineDetail(t *testing.T, details []EngineDetails, engine string) EngineDetails {
	t.Helper()
	for _, detail := range details {
		if detail.Engine == engine {
			return detail
		}
	}
	t.Fatalf("engine %q ausente em %+v", engine, details)
	return EngineDetails{}
}

func TestBuildFailedRunTextAndJSON(t *testing.T) {
	root := t.TempDir()
	worktree := t.TempDir()
	cfg := testConfig(root)
	run := testRun("run-failed", worktree)
	run.Error = "falha principal com segredo ghp_abcdef123456"
	if err := pipeline.SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	writeEventsFile(t, cfg, run.ID, []string{
		eventLine(t, "engine.call", map[string]any{"stage": "intake", "step": "intake", "engine": "fake", "input_tokens": 10, "output_tokens": 5}),
		eventLine(t, "stage.failed", map[string]any{"stage": "test", "reason": "exit 1"}),
	})
	writeWorkArtifact(t, worktree, "test.log", "linha 1\nlinha 2\nERRO: token sk-secret999\n")
	writeWorkArtifact(t, worktree, "test.output.md", "saída do teste\n")

	report, err := Build(cfg, run.ID, Options{Tail: 0})
	if err != nil {
		t.Fatal(err)
	}
	if report.Summary.Status != "failed" || report.Summary.NextStep.Action != "resume" {
		t.Fatalf("resumo inesperado: %+v", report.Summary)
	}
	if strings.Contains(report.Summary.Error, "ghp_abcdef123456") || !strings.Contains(report.Summary.Error, "<redacted>") {
		t.Fatalf("erro principal não redigido: %q", report.Summary.Error)
	}
	if len(report.Stages) != 7 || report.Stages[0].DurationMS != 1000 || report.Stages[0].InputTokens != 10 || report.Stages[0].OutputTokens != 5 {
		t.Fatalf("stages inesperados: %+v", report.Stages)
	}
	if report.Tail != DefaultTail || len(report.Events) != 1 {
		t.Fatalf("events/tail inesperados: tail=%d events=%d", report.Tail, len(report.Events))
	}
	if len(report.Artifacts) != 2 {
		t.Fatalf("artefatos inesperados: %+v", report.Artifacts)
	}
	for _, artifact := range report.Artifacts {
		for _, line := range append(append([]string{}, artifact.Preview...), artifact.Blocking...) {
			if strings.Contains(line, "sk-secret999") {
				t.Fatalf("segredo vazou em preview: %q", line)
			}
		}
	}

	var text strings.Builder
	if err := RenderText(&text, report); err != nil {
		t.Fatal(err)
	}
	for _, section := range []string{"== Resumo ==", "== Stages ==", "== Eventos relevantes ==", "== Artefatos-chave ==", "== CI ==", "== Avisos =="} {
		if !strings.Contains(text.String(), section) {
			t.Fatalf("texto sem seção %q:\n%s", section, text.String())
		}
	}
	if !strings.Contains(text.String(), "next") && !strings.Contains(text.String(), "resume") {
		t.Fatalf("texto sem próximo passo resume:\n%s", text.String())
	}

	var jsonBuf strings.Builder
	if err := RenderJSON(&jsonBuf, report); err != nil {
		t.Fatal(err)
	}
	var decoded map[string]any
	if err := json.Unmarshal([]byte(jsonBuf.String()), &decoded); err != nil {
		t.Fatalf("json inválido: %v", err)
	}
	if _, ok := decoded["engine_details"]; ok {
		t.Fatal("engine_details deveria estar omitido sem a flag")
	}
	if _, ok := decoded["raw"]; ok {
		t.Fatal("raw deveria estar omitido sem a flag")
	}
	for _, key := range []string{"summary", "stages", "events", "tail", "artifacts", "ci", "warnings"} {
		if _, ok := decoded[key]; !ok {
			t.Fatalf("json sem campo %q", key)
		}
	}
}

func TestNextStepRules(t *testing.T) {
	base := func(status string) *pipeline.RunState {
		return &pipeline.RunState{
			ID:     "run-1",
			Status: status,
			Stage:  "deliver",
			Gates:  map[string]string{"spec": "approved", "plan": "approved"},
		}
	}
	ciFail := base("paused")
	ciFail.CIFix = &pipeline.CIFixState{CILogs: map[string]pipeline.CILogState{
		"verify": {Check: "verify", Conclusion: "FAILURE"},
	}}
	ciReason := base("paused")
	ciReason.CIFix = &pipeline.CIFixState{LastError: "ci falhou"}
	ciEvent := base("paused")
	ciDecisionEvent := base("paused")
	gateSpec := base("paused")
	gateSpec.Gates["spec"] = "escalated"
	gateEvent := base("paused")
	delivery := base("paused")
	delivery.Delivery = &pipeline.DeliveryState{Provider: "github", Kind: "pull_request", Status: "manual_review"}
	deliveryAwaiting := base("paused")
	deliveryAwaiting.DeliveryMode = pipeline.DeliveryModePR
	deliveryAwaiting.PRURL = "https://github.com/o/r/pull/1"
	deliveryAwaiting.Delivery = &pipeline.DeliveryState{Provider: "github", Kind: "pull_request", Status: pipeline.DeliveryStatusAwaitingReview}
	deliveryPRLegacy := base("paused")
	deliveryPRLegacy.DeliveryMode = pipeline.DeliveryModePR
	deliveryPRLegacy.PRURL = "https://github.com/o/r/pull/1"
	deliveryPRLegacy.Delivery = &pipeline.DeliveryState{Provider: "github", Kind: "pull_request", Status: pipeline.DeliveryStatusPRReview}
	deliveryLocal := base("paused")
	deliveryLocal.DeliveryMode = pipeline.DeliveryModeLocal
	deliveryLocal.Delivery = &pipeline.DeliveryState{Kind: "local", Status: pipeline.DeliveryStatusManualReview}
	deliveryNeedsDecision := base("paused")
	deliveryNeedsDecision.DeliveryMode = pipeline.DeliveryModePR
	deliveryNeedsDecision.PRURL = "https://github.com/o/r/pull/1"
	deliveryNeedsDecision.Delivery = &pipeline.DeliveryState{Provider: "github", Kind: "pull_request", Status: pipeline.DeliveryStatusNeedsDecision}
	deliveryLegacyPending := base("paused")
	deliveryLegacyPending.DeliveryMode = pipeline.DeliveryModePR
	deliveryLegacyPending.PRURL = "https://github.com/o/r/pull/1"
	deliveryLegacyPending.Delivery = &pipeline.DeliveryState{Provider: "github", Kind: "pull_request", Status: pipeline.DeliveryStatusPRReview}
	deliveryLegacyPending.ExternalReview = &pipeline.ExternalReviewState{Rounds: 1, PendingDecision: []string{"c1"}}
	deliveryPRMerged := base("paused")
	deliveryPRMerged.DeliveryMode = pipeline.DeliveryModePR
	deliveryPRMerged.PRURL = "https://github.com/o/r/pull/1"
	deliveryPRMerged.PRMerged = true
	deliveryPRMerged.Delivery = &pipeline.DeliveryState{Provider: "github", Kind: "pull_request", Status: pipeline.DeliveryStatusAwaitingReview}
	deliveryMergedAt := base("paused")
	deliveryMergedAt.DeliveryMode = pipeline.DeliveryModePR
	deliveryMergedAt.PRURL = "https://github.com/o/r/pull/1"
	deliveryMergedAt.MergedAt = time.Now().UTC()
	deliveryMergedAt.Delivery = &pipeline.DeliveryState{Provider: "github", Kind: "pull_request", Status: pipeline.DeliveryStatusAwaitingReview}
	succeededCI := base("succeeded")
	succeededCI.CIFix = &pipeline.CIFixState{LastError: "old"}

	cases := []struct {
		name   string
		run    *pipeline.RunState
		events []Event
		want   string
	}{
		{"needs_input", base("needs_input"), nil, "resume"},
		{"ci log failure", ciFail, nil, "ci_decision"},
		{"ci last error", ciReason, nil, "ci_decision"},
		{"ci blocked event", ciEvent, []Event{{"name": "ci.fix.blocked", "check": "verify"}}, "ci_decision"},
		{"ci decision clarification", ciDecisionEvent, []Event{{"name": "ci.fix.decision", "decision": "NEEDS_CLARIFICATION"}}, "ci_decision"},
		{"ci decision fix code", ciDecisionEvent, []Event{{"name": "ci.fix.decision", "decision": "FIX_CODE"}}, ""},
		{"gate spec", gateSpec, nil, "refine"},
		{"gate plan event", gateEvent, []Event{{"name": "gate.escalated", "gate": "plan"}}, "refine"},
		{"delivery manual review", delivery, nil, "merge"},
		{"delivery awaiting review", deliveryAwaiting, nil, "merge"},
		{"delivery legacy pr review", deliveryPRLegacy, nil, "merge"},
		{"delivery local manual review", deliveryLocal, nil, "merge"},
		{"delivery needs decision", deliveryNeedsDecision, nil, ""},
		{"delivery legacy pending decision", deliveryLegacyPending, nil, ""},
		{"delivery pr merged", deliveryPRMerged, nil, ""},
		{"delivery merged at", deliveryMergedAt, nil, ""},
		{"failed", base("failed"), nil, "resume"},
		{"paused neutral", base("paused"), nil, ""},
		{"succeeded suppresses ci", succeededCI, nil, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := nextStep(tc.run, tc.events).Action; got != tc.want {
				t.Fatalf("action = %q; esperado %q", got, tc.want)
			}
		})
	}
}

func TestBuildSummaryNormalizesLegacyDeliveryStatus(t *testing.T) {
	t.Parallel()
	base := func(status string) *pipeline.RunState {
		return &pipeline.RunState{
			ID:           "run-summary-" + status,
			Status:       "paused",
			Stage:        "deliver",
			DeliveryMode: pipeline.DeliveryModePR,
			PRURL:        "https://github.com/o/r/pull/1",
			Delivery:     &pipeline.DeliveryState{Provider: "github", Kind: "pull_request", Status: status},
		}
	}
	cases := []struct {
		name    string
		run     *pipeline.RunState
		want    string
		nextAct string
	}{
		{name: "legacy pr_review", run: base(pipeline.DeliveryStatusPRReview), want: pipeline.DeliveryStatusAwaitingReview, nextAct: "merge"},
		{name: "legacy manual_review", run: base(pipeline.DeliveryStatusManualReview), want: pipeline.DeliveryStatusAwaitingReview, nextAct: "merge"},
	}
	pending := base(pipeline.DeliveryStatusManualReview)
	pending.ExternalReview = &pipeline.ExternalReviewState{Rounds: 1, PendingDecision: []string{"c1"}}
	cases = append(cases, struct {
		name    string
		run     *pipeline.RunState
		want    string
		nextAct string
	}{name: "legacy pending", run: pending, want: pipeline.DeliveryStatusNeedsDecision, nextAct: ""})
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			summary := buildSummary(tc.run, nil, Options{})
			if summary.Delivery == nil || summary.Delivery.Status != tc.want {
				t.Fatalf("summary.delivery = %+v, esperado %s", summary.Delivery, tc.want)
			}
			if summary.NextStep.Action != tc.nextAct {
				t.Fatalf("next_step.action = %q, esperado %q", summary.NextStep.Action, tc.nextAct)
			}
		})
	}
}

func TestEventsStageFilterTailAndSanitization(t *testing.T) {
	root := t.TempDir()
	worktree := t.TempDir()
	cfg := testConfig(root)
	run := testRun("run-events", worktree)
	run.Stage = "implement"
	if err := pipeline.SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	lines := []string{
		"",
		`{"name":"stage.failed","stage":"implement","time":"2026-12-24T10:00:00Z","nested":{"x":"segredo ghp_abcdef123456"}}`,
	}
	for i := 0; i < 60; i++ {
		lines = append(lines, eventLine(t, "stage.failed", map[string]any{"stage": "implement", "reason": "falha"}))
	}
	lines = append(lines,
		`{"name":"validation.rejected","gate":"spec","time":"2026-12-24T10:00:00Z"}`,
		`{"name":"gate.escalated","gate":"plan","time":"2026-12-24T10:00:00Z"}`,
		`{"name":"ci.fix.blocked","stage":"fetch","time":"2026-12-24T10:00:00Z"}`,
		`{"name":"run.paused","time":"2026-12-24T10:00:00Z"}`,
		`{linha inválida`,
	)
	writeEventsFile(t, cfg, run.ID, lines)

	var warnings []string
	all := readEvents(cfg, run, &warnings)
	if len(warnings) == 0 || !strings.Contains(warnings[0], "linha") {
		t.Fatalf("aviso de linha inválida ausente: %v", warnings)
	}
	filtered := buildRelevantEvents(all, run, Options{Stage: "requirements", Tail: 50})
	if len(filtered) != 1 {
		t.Fatalf("filtro requirements deveria manter 1 evento, obtive %d", len(filtered))
	}
	filtered = buildRelevantEvents(all, run, Options{Stage: "architect", Tail: 50})
	if len(filtered) != 1 || eventName(filtered[0]) != "gate.escalated" {
		t.Fatalf("filtro architect inesperado: %+v", filtered)
	}
	filtered = buildRelevantEvents(all, run, Options{Stage: "deliver", Tail: 50})
	if len(filtered) != 1 || eventName(filtered[0]) != "ci.fix.blocked" {
		t.Fatalf("filtro deliver inesperado: %+v", filtered)
	}
	filtered = buildRelevantEvents(all, run, Options{Tail: 50})
	if len(filtered) != 50 {
		t.Fatalf("tail 50 deveria retornar 50, obtive %d", len(filtered))
	}
	filtered = buildRelevantEvents(all, run, Options{Tail: DefaultTail})
	if len(filtered) != DefaultTail {
		t.Fatalf("tail default deveria retornar %d, obtive %d", DefaultTail, len(filtered))
	}
	// Sanitização recursiva não vaza segredo.
	filtered = buildRelevantEvents(all, run, Options{Tail: 100})
	foundSanitized := false
	for _, event := range filtered {
		data, _ := json.Marshal(event)
		if strings.Contains(string(data), "ghp_abcdef123456") {
			t.Fatalf("segredo vazou em evento: %s", data)
		}
		if strings.Contains(string(data), "redacted") {
			foundSanitized = true
		}
	}
	if !foundSanitized {
		t.Fatal("evento aninhado deveria conter <redacted>")
	}
}

func TestArtifactsPreviewBlockingAndTruncation(t *testing.T) {
	root := t.TempDir()
	worktree := t.TempDir()
	cfg := testConfig(root)
	run := testRun("run-artifacts", worktree)
	if err := pipeline.SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	var review strings.Builder
	for i := 0; i < 15; i++ {
		review.WriteString("linha comum\n")
	}
	review.WriteString("BLOCKING: revisar requisito A\n")
	review.WriteString("BLOCKING: revisar requisito A\n")
	review.WriteString("BLOCKING: revisar requisito B\n")
	review.WriteString("detalhe com segredo password=supersecreta\n")
	writeWorkArtifact(t, worktree, "spec-review.md", review.String())
	writeWorkArtifact(t, worktree, "review.output.md", strings.Repeat("x", 600)+"\n")
	writeWorkArtifact(t, worktree, "other.output.md", strings.Repeat("a", MaxArtifactReadBytes+100)+"\n")
	writeWorkArtifact(t, worktree, "plan-review.md", "BLOCKING: plan\n")
	writeWorkArtifact(t, worktree, "test.log", "primeira\n"+strings.Repeat("meio\n", 30)+"ultima\n")

	var warnings []string
	artifacts := buildArtifacts(cfg, run, Options{}, &warnings)
	byName := map[string]Artifact{}
	for _, artifact := range artifacts {
		byName[artifact.Name] = artifact
	}
	specReview, ok := byName["spec-review.md"]
	if !ok {
		t.Fatalf("spec-review.md ausente: %+v", artifacts)
	}
	if len(specReview.Preview) != MaxPreviewLines || len(specReview.Blocking) != 2 {
		t.Fatalf("preview/blocking inesperados: preview=%d blocking=%d", len(specReview.Preview), len(specReview.Blocking))
	}
	if !strings.Contains(specReview.Blocking[0], "requisito A") || !strings.Contains(specReview.Blocking[1], "requisito B") {
		t.Fatalf("blocking inesperado: %v", specReview.Blocking)
	}
	for _, line := range specReview.Preview {
		if strings.Contains(line, "supersecreta") || !strings.Contains(line, "<redacted>") && strings.Contains(line, "senha") {
			t.Fatalf("preview não redigida: %q", line)
		}
	}
	reviewOut := byName["review.output.md"]
	if !reviewOut.Truncated || len(reviewOut.Preview[0]) > MaxPreviewLineBytes {
		t.Fatalf("linha longa deveria truncar: %+v", reviewOut)
	}
	other, ok := byName["other.output.md"]
	if !ok || !other.Truncated || other.OriginalBytes <= int64(MaxArtifactReadBytes) {
		t.Fatalf("arquivo grande deveria ter truncated/original_bytes: %+v", other)
	}
	testLog := byName["test.log"]
	if len(testLog.Preview) != MaxPreviewLines*2 || testLog.Preview[0] != "primeira" || testLog.Preview[len(testLog.Preview)-1] != "ultima" {
		t.Fatalf("preview test.log inesperada: %#v", testLog.Preview)
	}

	stageArtifacts := buildArtifacts(cfg, run, Options{Stage: "requirements"}, &warnings)
	names := map[string]bool{}
	for _, artifact := range stageArtifacts {
		names[artifact.Name] = true
	}
	if !names["spec-review.md"] || names["plan-review.md"] || names["test.log"] {
		t.Fatalf("filtro de artefatos por estágio inesperado: %v", names)
	}
}

func TestCIEntriesAndLogs(t *testing.T) {
	root := t.TempDir()
	worktree := t.TempDir()
	cfg := testConfig(root)
	run := testRun("run-ci", worktree)
	run.CIFix = &pipeline.CIFixState{
		LastCheck: "verify",
		LastRunID: "run-1",
		Provider:  "github",
		CILogs: map[string]pipeline.CILogState{
			"lint": {Check: "lint", Provider: "github", Conclusion: "SUCCESS", URL: "https://example/lint"},
			"verify": {
				Check: "verify", Provider: "github", ProviderRunID: "1", ProviderJobID: "2",
				Conclusion: "FAILURE", URL: "https://example/verify", LastError: "token ghp_secret123456",
			},
		},
	}
	if err := pipeline.SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	runDir := filepath.Join(cfg.RunsDir(), run.ID)
	if err := os.WriteFile(filepath.Join(runDir, "ci-failure-verify.log"), []byte("log de falha\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	writeWorkArtifact(t, worktree, "ci-blockers.md", "Check: verify\nProvider: github\nRun: 1\nJob: 2\nCheck URL: https://example/verify\nConclusão: FAILURE\nArquivo do log: /caminho/inexistente.log\n")
	writeEventsFile(t, cfg, run.ID, []string{
		eventLine(t, "ci.fix.blocked", map[string]any{"check": "docs", "reason": "aguardando", "log_path": "/nao-existe/docs.log"}),
	})
	report, err := Build(cfg, run.ID, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if len(report.CI) != 3 {
		t.Fatalf("esperava 3 checks, obtive %+v", report.CI)
	}
	byCheck := map[string]CIEntry{}
	for _, entry := range report.CI {
		byCheck[entry.Check] = entry
	}
	verify := byCheck["verify"]
	if verify.LogPath != filepath.Join(runDir, "ci-failure-verify.log") || !verify.LogAvailable || verify.Conclusion != "FAILURE" {
		t.Fatalf("verify inesperado: %+v", verify)
	}
	if strings.Contains(verify.LastError, "ghp_secret123456") || !strings.Contains(verify.LastError, "<redacted>") {
		t.Fatalf("last_error não redigido: %q", verify.LastError)
	}
	docs := byCheck["docs"]
	if docs.LastError != "aguardando" || docs.LogAvailable || docs.LogPath != "/nao-existe/docs.log" {
		t.Fatalf("docs inesperado: %+v", docs)
	}
	if report.Summary.NextStep.Action != "ci_decision" {
		t.Fatalf("next_step = %q; esperado ci_decision", report.Summary.NextStep.Action)
	}

	// Run sem dados de CI.
	emptyRoot := t.TempDir()
	emptyWorktree := t.TempDir()
	emptyCfg := testConfig(emptyRoot)
	emptyRun := testRun("run-no-ci", emptyWorktree)
	if err := pipeline.SaveRun(emptyCfg, emptyRun); err != nil {
		t.Fatal(err)
	}
	emptyReport, err := Build(emptyCfg, emptyRun.ID, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if len(emptyReport.CI) != 0 || emptyReport.CI == nil {
		t.Fatalf("ci sem dados deveria ser [] não nil: %#v", emptyReport.CI)
	}
}

func TestUsageErrors(t *testing.T) {
	root := t.TempDir()
	cfg := testConfig(root)
	if _, err := Build(cfg, "nao-existe", Options{}); err == nil || !strings.Contains(err.Error(), "nao-existe") {
		t.Fatalf("erro de run inexistente = %v", err)
	}
	run := testRun("run-usage", t.TempDir())
	if err := pipeline.SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	if _, err := Build(cfg, run.ID, Options{Tail: -1}); err == nil || !strings.Contains(err.Error(), "--tail") {
		t.Fatalf("erro de tail negativo = %v", err)
	}
	if _, err := Build(cfg, run.ID, Options{Stage: "desconhecido"}); err == nil || !strings.Contains(err.Error(), "intake") {
		t.Fatalf("erro de estágio inválido = %v", err)
	}
	report, err := Build(cfg, run.ID, Options{Stage: "review"})
	if err != nil {
		t.Fatal(err)
	}
	if report.Summary.StageFilter != "review" || len(report.Stages) != 1 || len(report.Artifacts) != 0 {
		t.Fatalf("filtro review inesperado: %+v", report)
	}
}

type fileSnapshot struct {
	Hash    string
	Size    int64
	ModTime int64
	Mode    fs.FileMode
}

func snapshotTree(t *testing.T, root string) map[string]fileSnapshot {
	t.Helper()
	snap := map[string]fileSnapshot{}
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		if entry.IsDir() {
			snap[rel+"/"] = fileSnapshot{Mode: info.Mode()}
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(data)
		snap[rel] = fileSnapshot{
			Hash:    hex.EncodeToString(sum[:]),
			Size:    info.Size(),
			ModTime: info.ModTime().UnixNano(),
			Mode:    info.Mode(),
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return snap
}

func assertSnapshotEqual(t *testing.T, before, after map[string]fileSnapshot) {
	t.Helper()
	if len(before) != len(after) {
		t.Fatalf("árvore mudou: antes=%d depois=%d", len(before), len(after))
	}
	for path, want := range before {
		got, ok := after[path]
		if !ok {
			t.Fatalf("arquivo removido: %s", path)
		}
		if got != want {
			t.Fatalf("arquivo alterado: %s antes=%+v depois=%+v", path, want, got)
		}
	}
}

func TestOpenCodeEngineDetailsReadOnly(t *testing.T) {
	root := t.TempDir()
	worktree := t.TempDir()
	cfg := testConfig(root)
	cfg.Engines = map[string]config.EngineConfig{"opencode": {Driver: "opencode"}}
	run := testRun("run-opencode", worktree)
	if err := pipeline.SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	writeEventsFile(t, cfg, run.ID, []string{
		eventLine(t, "engine.error", map[string]any{
			"stage": "implement", "step": "implement", "engine": "opencode",
			"session_id": "ses_123", "exit_code": 1, "artifact_paths": []any{"/tmp/engine-errors.jsonl"},
		}),
	})
	dbDir := t.TempDir()
	dbPath := filepath.Join(dbDir, "opencode.db")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	schema := `
CREATE TABLE session (id TEXT PRIMARY KEY, time_created INTEGER, directory TEXT);
CREATE TABLE message (id TEXT PRIMARY KEY, session_id TEXT, time_created INTEGER, data TEXT);
INSERT INTO session VALUES ('ses_123', 100, '/tmp/worktree');
`
	if _, err := db.Exec(schema); err != nil {
		t.Fatal(err)
	}
	longText := strings.Repeat("erro longo ", 600)
	for i, data := range []string{
		`{"role":"assistant","text":"falha com segredo ghp_opencode123456 e token sk-secret999"}`,
		`{"role":"assistant","text":"` + longText + `"}`,
	} {
		if _, err := db.Exec(`INSERT INTO message VALUES (?, ?, ?, ?)`, "msg-"+string(rune('a'+i)), "ses_123", 100+i, data); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AIW_DIAGNOSE_OPENCODE_DB", dbPath)

	before := snapshotTree(t, dbDir)
	rootBefore := snapshotTree(t, root)
	report, err := Build(cfg, run.ID, Options{EngineDetails: true})
	if err != nil {
		t.Fatal(err)
	}
	if report.EngineDetails == nil {
		t.Fatal("engine_details ausente")
	}
	detail := findEngineDetail(t, *report.EngineDetails, "opencode")
	if detail.Engine != "opencode" || detail.Driver != "opencode" || !detail.Available || detail.Source != dbPath {
		t.Fatalf("detalhe opencode inesperado: %+v", detail)
	}
	if len(detail.Items) == 0 {
		t.Fatal("esperava itens do opencode.db")
	}
	for _, item := range detail.Items {
		if item.SessionID != "ses_123" || item.Source != "opencode_db" || item.Stage != "implement" {
			t.Fatalf("item inesperado: %+v", item)
		}
		if strings.Contains(item.Excerpt, "ghp_opencode123456") || strings.Contains(item.Excerpt, "sk-secret999") {
			t.Fatalf("segredo vazou no excerpt: %q", item.Excerpt)
		}
		if len(item.Excerpt) > MaxEngineDetailTextBytes {
			t.Fatalf("excerpt excede limite: %d", len(item.Excerpt))
		}
		if item.ArtifactPaths == nil {
			t.Fatal("artifact_paths não pode ser nil")
		}
	}
	assertSnapshotEqual(t, before, snapshotTree(t, dbDir))
	assertSnapshotEqual(t, rootBefore, snapshotTree(t, root))
}

func TestOpenCodeEngineDetailsDegraded(t *testing.T) {
	root := t.TempDir()
	worktree := t.TempDir()
	cfg := testConfig(root)
	cfg.Engines = map[string]config.EngineConfig{"opencode": {Driver: "opencode"}}
	run := testRun("run-opencode-degraded", worktree)
	run.Stages[0].Engine = "opencode"
	if err := pipeline.SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	writeEventsFile(t, cfg, run.ID, []string{
		eventLine(t, "engine.call", map[string]any{"stage": "intake", "step": "intake", "engine": "opencode"}),
	})

	missing := filepath.Join(t.TempDir(), "nao-existe.db")
	t.Setenv("AIW_DIAGNOSE_OPENCODE_DB", missing)
	report, err := Build(cfg, run.ID, Options{EngineDetails: true})
	if err != nil {
		t.Fatal(err)
	}
	detail := findEngineDetail(t, *report.EngineDetails, "opencode")
	if detail.Available || len(detail.Warnings) == 0 || !strings.Contains(strings.Join(detail.Warnings, " "), missing) {
		t.Fatalf("degradado ausente inesperado: %+v", detail)
	}

	corruptDir := t.TempDir()
	corrupt := filepath.Join(corruptDir, "opencode.db")
	if err := os.WriteFile(corrupt, []byte("não é sqlite"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AIW_DIAGNOSE_OPENCODE_DB", corrupt)
	before := snapshotTree(t, corruptDir)
	report, err = Build(cfg, run.ID, Options{EngineDetails: true})
	if err != nil {
		t.Fatal(err)
	}
	detail = findEngineDetail(t, *report.EngineDetails, "opencode")
	if detail.Available || len(detail.Warnings) == 0 {
		t.Fatalf("degradado corrompido inesperado: %+v", detail)
	}
	assertSnapshotEqual(t, before, snapshotTree(t, corruptDir))

	// Schema desconhecido.
	schemaDir := t.TempDir()
	schemaPath := filepath.Join(schemaDir, "opencode.db")
	db, err := sql.Open("sqlite", schemaPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE foo (id TEXT)`); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	t.Setenv("AIW_DIAGNOSE_OPENCODE_DB", schemaPath)
	report, err = Build(cfg, run.ID, Options{EngineDetails: true})
	if err != nil {
		t.Fatal(err)
	}
	detail = findEngineDetail(t, *report.EngineDetails, "opencode")
	if detail.Available || len(detail.Warnings) == 0 {
		t.Fatalf("schema desconhecido inesperado: %+v", detail)
	}

	// Sem --engine-details não abre o DB nem expõe campo.
	t.Setenv("AIW_DIAGNOSE_OPENCODE_DB", corrupt)
	report, err = Build(cfg, run.ID, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if report.EngineDetails != nil {
		t.Fatalf("engine_details deveria ser omitido sem flag: %+v", report.EngineDetails)
	}
}

func TestClaudeEngineDetails(t *testing.T) {
	root := t.TempDir()
	worktree := t.TempDir()
	cfg := testConfig(root)
	cfg.Engines = map[string]config.EngineConfig{"claude": {Driver: "claude"}}
	run := testRun("run-claude", worktree)
	if err := pipeline.SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	sessionID := "sess-claude-1"
	writeEventsFile(t, cfg, run.ID, []string{
		eventLine(t, "engine.call", map[string]any{"stage": "implement", "step": "implement", "engine": "claude", "session_id": sessionID}),
	})
	projects := t.TempDir()
	slug := strings.ReplaceAll(filepath.ToSlash(worktree), "/", "-")
	projectDir := filepath.Join(projects, slug)
	if err := os.MkdirAll(projectDir, 0o755); err != nil {
		t.Fatal(err)
	}
	longText := strings.Repeat("texto longo ", 600)
	lines := []string{
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"resposta normal"}]}}`,
		`{"type":"assistant","is_error":true,"error":"falha com ghp_claude123456","result":"` + longText + `"}`,
		`{linha inválida`,
	}
	if err := os.WriteFile(filepath.Join(projectDir, sessionID+".jsonl"), []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AIW_DIAGNOSE_CLAUDE_PROJECTS_DIR", projects)
	home := t.TempDir()
	t.Setenv("HOME", home)

	before := snapshotTree(t, projects)
	homeBefore := snapshotTree(t, home)
	report, err := Build(cfg, run.ID, Options{EngineDetails: true})
	if err != nil {
		t.Fatal(err)
	}
	detail := (*report.EngineDetails)[0]
	if detail.Engine != "claude" || !detail.Available || detail.Source != projects {
		t.Fatalf("detalhe claude inesperado: %+v", detail)
	}
	foundSession := false
	for _, item := range detail.Items {
		if item.Source == "claude_session" {
			foundSession = true
			if strings.Contains(item.Excerpt, "ghp_claude123456") {
				t.Fatalf("segredo vazou: %q", item.Excerpt)
			}
			if len(item.Excerpt) > MaxEngineDetailTextBytes {
				t.Fatalf("excerpt excede limite: %d", len(item.Excerpt))
			}
		}
	}
	if !foundSession {
		t.Fatalf("esperava item claude_session: %+v", detail.Items)
	}
	assertSnapshotEqual(t, before, snapshotTree(t, projects))
	assertSnapshotEqual(t, homeBefore, snapshotTree(t, home))
	if _, err := os.Stat(filepath.Join(home, ".claude")); !os.IsNotExist(err) {
		t.Fatalf("~/.claude não deveria ser criado: %v", err)
	}
}

func TestClaudeResultRawWithoutSession(t *testing.T) {
	root := t.TempDir()
	worktree := t.TempDir()
	cfg := testConfig(root)
	cfg.Engines = map[string]config.EngineConfig{"claude": {Driver: "claude"}}
	run := testRun("run-claude-raw", worktree)
	if err := pipeline.SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	writeEventsFile(t, cfg, run.ID, []string{
		eventLine(t, "engine.call", map[string]any{"stage": "implement", "step": "implement", "engine": "claude", "session_id": "sess-missing"}),
	})
	runDir := filepath.Join(cfg.RunsDir(), run.ID)
	rawJSON := `{"type":"result","subtype":"error_during_execution","is_error":true,"result":"falha com sk-ant-secret999","session_id":"sess-missing","total_cost_usd":0.1}`
	record := map[string]any{
		"time": "2026-12-24T10:00:00Z", "name": "engine.error",
		"stage": "implement", "step": "implement", "engine": "claude", "session_id": "sess-missing",
		"exit_code": 1, "stderr": "erro", "artifact_paths": []string{filepath.Join(runDir, "engine-errors.jsonl")},
		"raw": rawJSON, "raw_truncated": false, "raw_original_bytes": len(rawJSON),
	}
	data, _ := json.Marshal(record)
	if err := os.WriteFile(filepath.Join(runDir, "engine-errors.jsonl"), append(data, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	projects := t.TempDir()
	t.Setenv("AIW_DIAGNOSE_CLAUDE_PROJECTS_DIR", projects)
	home := t.TempDir()
	t.Setenv("HOME", home)
	before := snapshotTree(t, projects)
	homeBefore := snapshotTree(t, home)

	report, err := Build(cfg, run.ID, Options{EngineDetails: true})
	if err != nil {
		t.Fatal(err)
	}
	detail := (*report.EngineDetails)[0]
	if !detail.Available {
		t.Fatalf("result_raw deveria manter available=true: %+v", detail)
	}
	if len(detail.Warnings) == 0 || !strings.Contains(strings.Join(detail.Warnings, " "), "sess-missing") {
		t.Fatalf("esperava warning de sessão ausente: %+v", detail.Warnings)
	}
	found := false
	for _, item := range detail.Items {
		if item.Source == "result_raw" {
			found = true
			if strings.Contains(item.Excerpt, "sk-ant-secret999") {
				t.Fatalf("segredo vazou: %q", item.Excerpt)
			}
			if item.Kind != "error" {
				t.Fatalf("kind = %q; esperado error", item.Kind)
			}
		}
	}
	if !found {
		t.Fatalf("esperava item result_raw: %+v", detail.Items)
	}
	assertSnapshotEqual(t, before, snapshotTree(t, projects))
	assertSnapshotEqual(t, homeBefore, snapshotTree(t, home))
	if _, err := os.Stat(filepath.Join(home, ".claude")); !os.IsNotExist(err) {
		t.Fatalf("~/.claude não deveria ser criado: %v", err)
	}
}

func TestArtifactEngineDetailsDoNotExecute(t *testing.T) {
	root := t.TempDir()
	worktree := t.TempDir()
	cfg := testConfig(root)
	cfg.Engines = map[string]config.EngineConfig{"custom": {Driver: "exec"}}
	run := testRun("run-custom", worktree)
	run.Stages[4].Engine = "custom"
	if err := pipeline.SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	writeEventsFile(t, cfg, run.ID, []string{
		eventLine(t, "engine.error", map[string]any{
			"stage": "test", "step": "test", "engine": "custom",
			"stderr": "erro custom ghp_custom123456", "exit_code": 2,
			"artifact_paths": []any{"/tmp/a"},
		}),
	})
	writeWorkArtifact(t, worktree, "test.output.md", "saída custom\n")
	report, err := Build(cfg, run.ID, Options{EngineDetails: true})
	if err != nil {
		t.Fatal(err)
	}
	detail := (*report.EngineDetails)[0]
	if !detail.Available || detail.Source != "artifacts" {
		t.Fatalf("detalhe artifacts inesperado: %+v", detail)
	}
	found := false
	for _, item := range detail.Items {
		if item.Source != "artifacts" {
			t.Fatalf("source = %q; esperado artifacts", item.Source)
		}
		if strings.Contains(item.Excerpt, "ghp_custom123456") {
			t.Fatalf("segredo vazou: %q", item.Excerpt)
		}
		if item.Kind == "error" {
			found = true
		}
	}
	if !found {
		t.Fatalf("esperava item de erro: %+v", detail.Items)
	}

	// Sem dados de engine: available=false e warning.
	root2 := t.TempDir()
	worktree2 := t.TempDir()
	cfg2 := testConfig(root2)
	cfg2.Engines = map[string]config.EngineConfig{"custom": {Driver: "exec"}}
	run2 := testRun("run-custom-empty", worktree2)
	run2.Stages[4].Engine = "custom"
	if err := pipeline.SaveRun(cfg2, run2); err != nil {
		t.Fatal(err)
	}
	report2, err := Build(cfg2, run2.ID, Options{EngineDetails: true})
	if err != nil {
		t.Fatal(err)
	}
	detail2 := (*report2.EngineDetails)[0]
	if detail2.Available || len(detail2.Warnings) == 0 {
		t.Fatalf("sem dados deveria ser unavailable: %+v", detail2)
	}
}

func TestRawAndSecretRedaction(t *testing.T) {
	root := t.TempDir()
	worktree := t.TempDir()
	cfg := testConfig(root)
	run := testRun("run-raw", worktree)
	if err := pipeline.SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	writeEventsFile(t, cfg, run.ID, []string{
		eventLine(t, "engine.error", map[string]any{
			"stage": "test", "step": "test", "engine": "fake",
			"command": "fake --prompt <prompt>", "stderr": "erro", "exit_code": 1,
		}),
	})
	runDir := filepath.Join(cfg.RunsDir(), run.ID)
	secretRaw := strings.Repeat("conteúdo ", 5000) + " ghp_rawsecret123456 Authorization: Bearer abc.def"
	records := []map[string]any{
		{
			"time": "2026-12-24T10:00:00Z", "name": "engine.error",
			"stage": "implement", "step": "implement", "engine": "fake",
			"command": "fake --prompt <prompt>", "exit_code": 1,
			"stderr": "erro com sk-stderrsecret123",
			"raw":    secretRaw, "raw_truncated": false, "raw_original_bytes": len(secretRaw),
			"artifact_paths": []string{filepath.Join(runDir, "engine-errors.jsonl")},
		},
	}
	var lines []string
	for _, record := range records {
		data, _ := json.Marshal(record)
		lines = append(lines, string(data))
	}
	lines = append(lines, "{linha inválida")
	if err := os.WriteFile(filepath.Join(runDir, "engine-errors.jsonl"), []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	reportNoRaw, err := Build(cfg, run.ID, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if reportNoRaw.Raw != nil {
		t.Fatalf("raw deveria estar omitido sem flag: %+v", reportNoRaw.Raw)
	}
	report, err := Build(cfg, run.ID, Options{Raw: true, Stage: "implement"})
	if err != nil {
		t.Fatal(err)
	}
	if report.Raw == nil || len(*report.Raw) != 1 {
		t.Fatalf("raw inesperado: %+v", report.Raw)
	}
	record := (*report.Raw)[0]
	if len(record.Raw) > MaxRawOutputBytes || !record.RawTruncated || record.RawOriginalBytes <= MaxRawOutputBytes {
		t.Fatalf("raw não truncado corretamente: len=%d truncated=%v original=%d", len(record.Raw), record.RawTruncated, record.RawOriginalBytes)
	}
	combined := record.Raw + record.Stderr + record.Command
	for _, secret := range []string{"ghp_rawsecret123456", "sk-stderrsecret123", "abc.def"} {
		if strings.Contains(combined, secret) {
			t.Fatalf("segredo %q vazou no raw: %q", secret, combined)
		}
	}
	if !strings.Contains(combined, "<redacted>") {
		t.Fatalf("esperava marcador de redaction: %q", combined)
	}
	if len(report.Warnings) == 0 {
		t.Fatal("esperava aviso de linha inválida em engine-errors.jsonl")
	}

	var text strings.Builder
	if err := RenderText(&text, report); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text.String(), "== Raw ==") || strings.Contains(text.String(), "ghp_rawsecret123456") {
		t.Fatalf("seção raw inesperada:\n%s", text.String())
	}

	// Sem dados brutos: raw: [] e saída sem erro.
	emptyRoot := t.TempDir()
	emptyWorktree := t.TempDir()
	emptyCfg := testConfig(emptyRoot)
	emptyRun := testRun("run-raw-empty", emptyWorktree)
	if err := pipeline.SaveRun(emptyCfg, emptyRun); err != nil {
		t.Fatal(err)
	}
	emptyReport, err := Build(emptyCfg, emptyRun.ID, Options{Raw: true})
	if err != nil {
		t.Fatal(err)
	}
	if emptyReport.Raw == nil || len(*emptyReport.Raw) != 0 {
		t.Fatalf("raw vazio deveria ser []: %+v", emptyReport.Raw)
	}
}

func TestEngineAgnosticOutput(t *testing.T) {
	engines := []string{"opencode", "claude", "fake", "exec"}
	normalizedTexts := map[string]string{}
	for _, engine := range engines {
		t.Run(engine, func(t *testing.T) {
			root := t.TempDir()
			worktree := t.TempDir()
			cfg := testConfig(root)
			cfg.Engines = map[string]config.EngineConfig{engine: {Driver: engine}}
			run := testRun("run-agnostic-"+engine, worktree)
			run.Error = "falha genérica"
			for i := range run.Stages {
				run.Stages[i].Engine = engine
				run.Stages[i].Model = "provider/model-x"
			}
			run.Stages[4].Error = "exit 1"
			if err := pipeline.SaveRun(cfg, run); err != nil {
				t.Fatal(err)
			}
			writeEventsFile(t, cfg, run.ID, []string{
				eventLine(t, "engine.call", map[string]any{
					"stage": "test", "step": "test", "engine": engine,
					"model": "provider/model-x", "input_tokens": 120, "output_tokens": 30,
				}),
				eventLine(t, "engine.call", map[string]any{
					"stage": "test", "step": "test-validator", "engine": engine,
					"model": "provider/model-x", "input_tokens": 5, "output_tokens": 2,
				}),
				eventLine(t, "stage.failed", map[string]any{"stage": "test", "reason": "exit 1"}),
				eventLine(t, "engine.error", map[string]any{
					"stage": "test", "step": "test", "engine": engine,
					"model": "provider/model-x", "exit_code": 1, "stderr": "falha genérica",
					"command": engine + " --prompt <prompt>",
				}),
			})
			writeWorkArtifact(t, worktree, "test.log", "linha 1\nfalha\n")
			writeWorkArtifact(t, worktree, "test.output.md", "saída genérica\n")

			report, err := Build(cfg, run.ID, Options{})
			if err != nil {
				t.Fatal(err)
			}
			if len(report.Stages) != 7 {
				t.Fatalf("stages = %d; esperado 7", len(report.Stages))
			}
			stage := report.Stages[4]
			if stage.Name != "test" || stage.Status != "failed" ||
				stage.Engine != engine || stage.Model != "provider/model-x" ||
				stage.InputTokens != 125 || stage.OutputTokens != 32 ||
				stage.CostUSD != 0.5 || stage.Error != "exit 1" {
				t.Fatalf("campos genéricos do estágio inesperados (%s): %+v", engine, stage)
			}

			var text strings.Builder
			if err := RenderText(&text, report); err != nil {
				t.Fatal(err)
			}
			for _, section := range []string{"== Resumo ==", "== Stages ==", "== Eventos relevantes ==", "== Artefatos-chave ==", "== CI ==", "== Avisos =="} {
				if !strings.Contains(text.String(), section) {
					t.Fatalf("(%s) texto sem seção %q:\n%s", engine, section, text.String())
				}
			}
			if !strings.Contains(text.String(), "- test: status=failed") {
				t.Fatalf("(%s) linha genérica do estágio ausente:\n%s", engine, text.String())
			}

			var jsonBuf strings.Builder
			if err := RenderJSON(&jsonBuf, report); err != nil {
				t.Fatal(err)
			}
			var decoded struct {
				Stages    []map[string]any `json:"stages"`
				Events    []map[string]any `json:"events"`
				Artifacts []map[string]any `json:"artifacts"`
				CI        []any            `json:"ci"`
				Warnings  []any            `json:"warnings"`
			}
			if err := json.Unmarshal([]byte(jsonBuf.String()), &decoded); err != nil {
				t.Fatalf("json inválido: %v\n%s", err, jsonBuf.String())
			}
			if len(decoded.Stages) != 7 || len(decoded.Events) != 2 || len(decoded.Artifacts) != 2 || decoded.CI == nil || decoded.Warnings == nil {
				t.Fatalf("(%s) estrutura JSON genérica inesperada: stages=%d events=%d artifacts=%d ci=%v warnings=%v",
					engine, len(decoded.Stages), len(decoded.Events), len(decoded.Artifacts), decoded.CI, decoded.Warnings)
			}
			var stageJSON map[string]any
			for _, candidate := range decoded.Stages {
				if candidate["name"] == "test" {
					stageJSON = candidate
					break
				}
			}
			if stageJSON == nil {
				t.Fatalf("(%s) estágio test ausente no JSON", engine)
			}
			if stageJSON["engine"] != engine || stageJSON["model"] != "provider/model-x" ||
				stageJSON["input_tokens"] != float64(125) || stageJSON["output_tokens"] != float64(32) ||
				stageJSON["cost_usd"] != 0.5 || stageJSON["error"] != "exit 1" {
				t.Fatalf("(%s) campos genéricos JSON do estágio inesperados: %+v", engine, stageJSON)
			}
			for _, forbidden := range []string{"opencode.db", "claude_session", "result_raw", "AIW_DIAGNOSE", "engine_details"} {
				if strings.Contains(text.String(), forbidden) || strings.Contains(jsonBuf.String(), forbidden) {
					t.Fatalf("(%s) saída padrão vazou detalhe específico de engine %q", engine, forbidden)
				}
			}

			normalized := text.String()
			normalized = strings.ReplaceAll(normalized, worktree, "<worktree>")
			normalized = strings.ReplaceAll(normalized, root, "<root>")
			normalized = strings.ReplaceAll(normalized, run.ID, "<run>")
			normalized = strings.ReplaceAll(normalized, "engine="+engine, "engine=<engine>")
			normalized = strings.ReplaceAll(normalized, "command="+engine, "command=<engine>")
			normalizedTexts[engine] = normalized
		})
	}
	reference := normalizedTexts["opencode"]
	for _, engine := range engines[1:] {
		if normalizedTexts[engine] != reference {
			t.Fatalf("saída texto divergente para engine %s:\n--- opencode ---\n%s\n--- %s ---\n%s",
				engine, reference, engine, normalizedTexts[engine])
		}
	}
}

func createOpenCodeFixtureDB(t *testing.T, path, sessionID, directory string, messages []string) {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`
CREATE TABLE session (id TEXT PRIMARY KEY, time_created INTEGER, directory TEXT);
CREATE TABLE message (id TEXT PRIMARY KEY, session_id TEXT, time_created INTEGER, data TEXT);
`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO session VALUES (?, ?, ?)`, sessionID, 100, directory); err != nil {
		t.Fatal(err)
	}
	for i, data := range messages {
		if _, err := db.Exec(`INSERT INTO message VALUES (?, ?, ?, ?)`, fmt.Sprintf("msg-%d", i), sessionID, 100+i, data); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestOpenCodeEngineDetailsNoCorrelatedSession(t *testing.T) {
	root := t.TempDir()
	worktree := t.TempDir()
	cfg := testConfig(root)
	cfg.Engines = map[string]config.EngineConfig{"opencode": {Driver: "opencode"}}
	run := testRun("run-opencode-nosession", worktree)
	run.Stages[0].Engine = "opencode"
	if err := pipeline.SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	writeWorkArtifact(t, worktree, "intake.output.md", "saída opencode sem sessão\n")

	t.Run("fallback por diretório do worktree", func(t *testing.T) {
		writeEventsFile(t, cfg, run.ID, []string{
			eventLine(t, "engine.call", map[string]any{"stage": "intake", "step": "intake", "engine": "opencode"}),
		})
		dbDir := t.TempDir()
		dbPath := filepath.Join(dbDir, "opencode.db")
		createOpenCodeFixtureDB(t, dbPath, "ses_by_dir", run.Worktree, []string{
			`{"role":"assistant","text":"mensagem encontrada pelo diretório"}`,
		})
		t.Setenv("AIW_DIAGNOSE_OPENCODE_DB", dbPath)
		before := snapshotTree(t, dbDir)
		report, err := Build(cfg, run.ID, Options{EngineDetails: true})
		if err != nil {
			t.Fatal(err)
		}
		detail := findEngineDetail(t, *report.EngineDetails, "opencode")
		if !detail.Available || detail.Source != dbPath {
			t.Fatalf("fallback por diretório deveria usar o DB: %+v", detail)
		}
		found := false
		for _, item := range detail.Items {
			if item.Source == "opencode_db" && item.SessionID == "ses_by_dir" {
				found = true
			}
		}
		if !found {
			t.Fatalf("item da sessão por diretório ausente: %+v", detail.Items)
		}
		assertSnapshotEqual(t, before, snapshotTree(t, dbDir))
	})

	t.Run("DB válido sem session_id correlacionável", func(t *testing.T) {
		writeEventsFile(t, cfg, run.ID, []string{
			eventLine(t, "engine.call", map[string]any{"stage": "intake", "step": "intake", "engine": "opencode"}),
		})
		dbDir := t.TempDir()
		dbPath := filepath.Join(dbDir, "opencode.db")
		createOpenCodeFixtureDB(t, dbPath, "ses_outro", "/outro/worktree", []string{
			`{"role":"assistant","text":"mensagem de outro projeto"}`,
		})
		t.Setenv("AIW_DIAGNOSE_OPENCODE_DB", dbPath)
		before := snapshotTree(t, dbDir)
		report, err := Build(cfg, run.ID, Options{EngineDetails: true})
		if err != nil {
			t.Fatalf("degradação não pode retornar erro: %v", err)
		}
		detail := findEngineDetail(t, *report.EngineDetails, "opencode")
		if detail.Available {
			t.Fatalf("disponibilidade deveria ser false: %+v", detail)
		}
		warnings := strings.Join(detail.Warnings, " ")
		if !strings.Contains(warnings, "sem sessão OpenCode identificada") {
			t.Fatalf("warning de sessão ausente esperado: %v", detail.Warnings)
		}
		if len(detail.Items) == 0 || detail.Source != "artifacts" {
			t.Fatalf("fallback de artefatos esperado: source=%q items=%+v", detail.Source, detail.Items)
		}
		for _, item := range detail.Items {
			if item.Source != "artifacts" {
				t.Fatalf("item deveria vir de artifacts: %+v", item)
			}
		}
		assertSnapshotEqual(t, before, snapshotTree(t, dbDir))
		entries, err := os.ReadDir(dbDir)
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range entries {
			if strings.HasSuffix(entry.Name(), "-wal") || strings.HasSuffix(entry.Name(), "-shm") {
				t.Fatalf("arquivo WAL/SHM criado: %s", entry.Name())
			}
		}
	})

	t.Run("session_id presente mas ausente no DB", func(t *testing.T) {
		writeEventsFile(t, cfg, run.ID, []string{
			eventLine(t, "engine.call", map[string]any{
				"stage": "intake", "step": "intake", "engine": "opencode", "session_id": "ses_inexistente",
			}),
		})
		dbDir := t.TempDir()
		dbPath := filepath.Join(dbDir, "opencode.db")
		createOpenCodeFixtureDB(t, dbPath, "ses_outro", "/outro/worktree", []string{
			`{"role":"assistant","text":"mensagem de outro projeto"}`,
		})
		t.Setenv("AIW_DIAGNOSE_OPENCODE_DB", dbPath)
		before := snapshotTree(t, dbDir)
		report, err := Build(cfg, run.ID, Options{EngineDetails: true})
		if err != nil {
			t.Fatalf("degradação não pode retornar erro: %v", err)
		}
		detail := findEngineDetail(t, *report.EngineDetails, "opencode")
		if detail.Available || len(detail.Warnings) == 0 {
			t.Fatalf("sessão inexistente deveria degradar com warning: %+v", detail)
		}
		if len(detail.Items) == 0 || detail.Source != "artifacts" {
			t.Fatalf("fallback de artefatos esperado: source=%q items=%+v", detail.Source, detail.Items)
		}
		assertSnapshotEqual(t, before, snapshotTree(t, dbDir))
	})
}

func TestClaudeEngineDetailsUnavailableNoResultRaw(t *testing.T) {
	cases := []struct {
		id        string
		sessionID string
		wantWarn  string
	}{
		{id: "run-claude-no-session", sessionID: "", wantWarn: "sem sessão Claude identificada"},
		{id: "run-claude-missing-session", sessionID: "sess-missing-raw", wantWarn: "sess-missing-raw"},
	}
	for _, tc := range cases {
		t.Run(tc.id, func(t *testing.T) {
			root := t.TempDir()
			worktree := t.TempDir()
			home := t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("AIW_DIAGNOSE_CLAUDE_PROJECTS_DIR", "")
			t.Setenv("CLAUDE_CONFIG_DIR", "")
			cfg := testConfig(root)
			cfg.Engines = map[string]config.EngineConfig{"claude": {Driver: "claude"}}
			run := testRun(tc.id, worktree)
			run.Stages[4].Engine = "claude"
			if err := pipeline.SaveRun(cfg, run); err != nil {
				t.Fatal(err)
			}
			fields := map[string]any{"stage": "test", "step": "test", "engine": "claude"}
			if tc.sessionID != "" {
				fields["session_id"] = tc.sessionID
			}
			writeEventsFile(t, cfg, run.ID, []string{eventLine(t, "engine.call", fields)})

			homeBefore := snapshotTree(t, home)
			rootBefore := snapshotTree(t, root)
			report, err := Build(cfg, run.ID, Options{EngineDetails: true})
			if err != nil {
				t.Fatalf("saída 0 esperada, obtive erro: %v", err)
			}
			detail := findEngineDetail(t, *report.EngineDetails, "claude")
			if detail.Available {
				t.Fatalf("available deveria ser false: %+v", detail)
			}
			if len(detail.Warnings) == 0 {
				t.Fatalf("warning esperado: %+v", detail)
			}
			warnings := strings.Join(detail.Warnings, " ")
			if !strings.Contains(warnings, tc.wantWarn) {
				t.Fatalf("warning sem %q: %v", tc.wantWarn, detail.Warnings)
			}
			searched := filepath.Join(home, ".claude", "projects")
			if !strings.Contains(warnings, searched) {
				t.Fatalf("warning sem caminho procurado %q: %v", searched, detail.Warnings)
			}
			if report.Warnings == nil {
				t.Fatal("warnings do report não pode ser nil")
			}

			var text strings.Builder
			if err := RenderText(&text, report); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(text.String(), "== Engine details ==") || !strings.Contains(text.String(), "[claude] indisponível") {
				t.Fatalf("texto deveria indicar engine indisponível:\n%s", text.String())
			}
			var jsonBuf strings.Builder
			if err := RenderJSON(&jsonBuf, report); err != nil {
				t.Fatal(err)
			}
			var decoded map[string]any
			if err := json.Unmarshal([]byte(jsonBuf.String()), &decoded); err != nil {
				t.Fatalf("json inválido: %v\n%s", err, jsonBuf.String())
			}
			if _, ok := decoded["engine_details"]; !ok {
				t.Fatal("engine_details deveria estar presente com --engine-details")
			}

			assertSnapshotEqual(t, homeBefore, snapshotTree(t, home))
			assertSnapshotEqual(t, rootBefore, snapshotTree(t, root))
			if _, err := os.Stat(filepath.Join(home, ".claude")); !os.IsNotExist(err) {
				t.Fatalf("~/.claude não deveria ser criado: %v", err)
			}
		})
	}
}

func TestClaudeSessionIDPathTraversalRejected(t *testing.T) {
	projects := t.TempDir()
	worktree := t.TempDir()
	outside := t.TempDir()
	const secret = "SEGREDO_FORA_DA_BASE_9f3c"
	secretPath := filepath.Join(outside, "evil.jsonl")
	secretLine := `{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"` + secret + `"}]}}`
	if err := os.WriteFile(secretPath, []byte(secretLine+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	slug := claudeSlugCandidates(worktree)[0]
	if err := os.MkdirAll(filepath.Join(projects, slug), 0o755); err != nil {
		t.Fatal(err)
	}
	rel, err := filepath.Rel(filepath.Join(projects, slug), secretPath)
	if err != nil {
		t.Fatal(err)
	}
	malicious := []struct {
		name string
		id   string
	}{
		{name: "relative traversal", id: strings.TrimSuffix(rel, ".jsonl")},
		{name: "nested separator", id: "sub/evil"},
		{name: "absolute path", id: strings.TrimSuffix(secretPath, ".jsonl")},
		{name: "dotdot", id: ".."},
	}
	for _, tc := range malicious {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			home := t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("CLAUDE_CONFIG_DIR", "")
			t.Setenv("AIW_DIAGNOSE_CLAUDE_PROJECTS_DIR", projects)
			cfg := testConfig(root)
			cfg.Engines = map[string]config.EngineConfig{"claude": {Driver: "claude"}}
			run := testRun("run-claude-traversal", worktree)
			run.Stages[4].Engine = "claude"
			if err := pipeline.SaveRun(cfg, run); err != nil {
				t.Fatal(err)
			}
			writeEventsFile(t, cfg, run.ID, []string{
				eventLine(t, "engine.call", map[string]any{
					"stage": "test", "step": "test", "engine": "claude", "session_id": tc.id,
				}),
			})

			projectsBefore := snapshotTree(t, projects)
			outsideBefore := snapshotTree(t, outside)
			homeBefore := snapshotTree(t, home)
			report, err := Build(cfg, run.ID, Options{EngineDetails: true})
			if err != nil {
				t.Fatal(err)
			}
			detail := findEngineDetail(t, *report.EngineDetails, "claude")
			if detail.Available {
				t.Fatalf("available deveria ser false: %+v", detail)
			}
			if len(detail.Warnings) == 0 || !strings.Contains(strings.Join(detail.Warnings, " "), "inválida") {
				t.Fatalf("warning de session_id inválido esperado: %v", detail.Warnings)
			}
			for _, item := range detail.Items {
				if strings.Contains(item.Summary, secret) || strings.Contains(item.Excerpt, secret) {
					t.Fatalf("leu conteúdo fora da base: %+v", item)
				}
			}
			var text strings.Builder
			if err := RenderText(&text, report); err != nil {
				t.Fatal(err)
			}
			var jsonBuf strings.Builder
			if err := RenderJSON(&jsonBuf, report); err != nil {
				t.Fatal(err)
			}
			if strings.Contains(text.String(), secret) || strings.Contains(jsonBuf.String(), secret) {
				t.Fatalf("conteúdo externo vazou:\ntexto:\n%s\njson:\n%s", text.String(), jsonBuf.String())
			}
			assertSnapshotEqual(t, projectsBefore, snapshotTree(t, projects))
			assertSnapshotEqual(t, outsideBefore, snapshotTree(t, outside))
			assertSnapshotEqual(t, homeBefore, snapshotTree(t, home))
		})
	}
}

func TestDiagnoseAggregatesPromptMetricsAndCache(t *testing.T) {
	root := t.TempDir()
	worktree := t.TempDir()
	cfg := testConfig(root)
	run := testRun("run-metrics", worktree)
	run.Usage = engine.Usage{
		InputTokens:              100,
		OutputTokens:             20,
		CostUSD:                  0.1,
		CacheCreationInputTokens: 30,
		CacheReadInputTokens:     70,
		ReasoningTokens:          9,
	}
	if err := pipeline.SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	writeEventsFile(t, cfg, run.ID, []string{
		eventLine(t, "engine.call", map[string]any{
			"stage": "test", "step": "test", "engine": "opencode", "model": "provider/model",
			"input_tokens": 100, "output_tokens": 20, "cost_usd": 0.1,
			"cache_creation_input_tokens": 30, "cache_read_input_tokens": 70, "reasoning_tokens": 9,
			"prompt_bytes": 1000, "prompt_tokens_estimate": 250,
		}),
		eventLine(t, "prompt.selected", map[string]any{
			"prompt": "review", "source": "embedded", "path": "embedded:review.md", "sha256": "abc",
			"prompt_bytes": 1200, "prompt_tokens_estimate": 300,
			"inline_diff_bytes": 400, "inline_test_log_bytes": 300, "inline_ci_log_bytes": 200, "inline_feedback_bytes": 100,
		}),
	})

	report, err := Build(cfg, run.ID, Options{})
	if err != nil {
		t.Fatal(err)
	}
	usage := report.Summary.Usage
	if usage.CacheCreationInputTokens != 30 || usage.CacheReadInputTokens != 70 || usage.ReasoningTokens != 9 {
		t.Fatalf("usage cache inesperado: %+v", usage)
	}
	if usage.PromptBytes != 1000 || usage.PromptTokensEstimate != 250 {
		t.Fatalf("prompt metrics inesperadas: %+v", usage)
	}
	if usage.InlineDiffBytes != 400 || usage.InlineTestLogBytes != 300 || usage.InlineCILogBytes != 200 || usage.InlineFeedbackBytes != 100 {
		t.Fatalf("inline metrics inesperadas: %+v", usage)
	}
	var testStage *StageDiagnostic
	for i := range report.Stages {
		if report.Stages[i].Name == "test" {
			testStage = &report.Stages[i]
			break
		}
	}
	if testStage == nil {
		t.Fatalf("estágio test ausente: %+v", report.Stages)
	}
	if testStage.CacheCreationInputTokens != 30 || testStage.CacheReadInputTokens != 70 || testStage.ReasoningTokens != 9 || testStage.PromptBytes != 1000 || testStage.PromptTokensEstimate != 250 {
		t.Fatalf("stage metrics inesperadas: %+v", *testStage)
	}

	var text strings.Builder
	if err := RenderText(&text, report); err != nil {
		t.Fatal(err)
	}
	out := text.String()
	for _, want := range []string{
		"uso: US$ 0.1000 (100 in / 20 out tokens; cache read 70 / write 30; reasoning 9)",
		"prompt: 1000 bytes (~250 tokens estimados); inline: diff=400 test_log=300 ci_log=200 feedback=100",
		"tokens=100/20 cache=70/30 reasoning=9 prompt_bytes=1000",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("texto sem %q:\n%s", want, out)
		}
	}
}
