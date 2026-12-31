package control

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/pipeline"
	"github.com/donwellus/aiw/internal/source"
)

func guideTestConfig(t *testing.T, guided int) *config.Config {
	t.Helper()
	return &config.Config{
		Root:     t.TempDir(),
		Delivery: config.DeliveryConfig{GuidedRounds: guided, MaxFixRounds: 3, ConflictMaxRounds: 2},
	}
}

func guideTestRun(t *testing.T, cfg *config.Config, id, status, stage string) *pipeline.RunState {
	t.Helper()
	run := &pipeline.RunState{
		ID:     id,
		Task:   source.Task{Source: "folder", ExternalID: "task-" + id, Title: "Tarefa"},
		Source: "folder",
		Status: status,
		Stage:  stage,
		ExternalReview: &pipeline.ExternalReviewState{
			Rounds:          2,
			NoProgress:      map[string]int{"pr-comment:A": 2},
			PendingDecision: []string{"pr-comment:A"},
			PendingRetry:    false,
			Processed:       []string{"pr-comment:DONE"},
		},
		Conflict: &pipeline.ConflictState{
			Attempts:        1,
			Files:           []string{"a.go"},
			PendingDecision: true,
			PendingHead:     "head",
			PendingBase:     "main",
		},
		CIFix: &pipeline.CIFixState{Rounds: 2, LastCheck: "verify"},
	}
	run.Usage.CostUSD = 1.5
	if err := pipeline.SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	return run
}

func TestGuideValidationHasNoSideEffects(t *testing.T) {
	cfg := guideTestConfig(t, 2)
	run := guideTestRun(t, cfg, "run-guide-bad", "paused", "deliver")
	runJSON := filepath.Join(cfg.RunsDir(), run.ID, "run.json")
	eventsPath := filepath.Join(cfg.RunsDir(), run.ID, "events.jsonl")
	before, err := os.ReadFile(runJSON)
	if err != nil {
		t.Fatal(err)
	}
	zero, neg := 0, -1
	cases := []struct {
		name     string
		runID    string
		feedback string
		rounds   *int
		channel  string
	}{
		{"texto vazio", run.ID, "   ", nil, "cli"},
		{"rounds zero", run.ID, "texto", &zero, "cli"},
		{"rounds negativo", run.ID, "texto", &neg, "mcp"},
		{"run id inválido", "../x", "texto", nil, "cli"},
		{"canal inválido", run.ID, "texto", nil, "email"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := Guide(cfg, tc.runID, tc.feedback, tc.rounds, tc.channel); err == nil {
				t.Fatal("esperava erro")
			}
			after, _ := os.ReadFile(runJSON)
			if string(after) != string(before) {
				t.Fatal("run.json alterado em entrada inválida")
			}
			if _, err := os.Stat(eventsPath); !os.IsNotExist(err) {
				t.Fatalf("events.jsonl não deveria existir: %v", err)
			}
		})
	}

	for _, tc := range []struct {
		name, status, stage string
	}{
		{"inexistente", "", ""},
		{"running", "running", "deliver"},
		{"needs_input", "needs_input", "deliver"},
		{"waiting_network", "waiting_network", "deliver"},
		{"terminal succeeded", "succeeded", "done"},
		{"terminal failed", "failed", "deliver"},
		{"terminal canceled", "canceled", "deliver"},
		{"pausada em spec", "paused", "spec"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runID := "run-ineligible"
			if tc.name != "inexistente" {
				guideTestRun(t, cfg, runID, tc.status, tc.stage)
			}
			if _, err := Guide(cfg, runID, "texto", nil, "cli"); err == nil {
				t.Fatal("esperava recusa de elegibilidade")
			}
			if tc.name != "inexistente" {
				loaded, err := pipeline.LoadRun(cfg, runID)
				if err != nil {
					t.Fatal(err)
				}
				if loaded.Guidance != nil {
					t.Fatalf("orientação gravada em run inelegível: %+v", loaded.Guidance)
				}
			}
		})
	}
}

func TestGuideResolutionMatrixAndHistory(t *testing.T) {
	cfg := guideTestConfig(t, 2)
	run := guideTestRun(t, cfg, "run-guide", "paused", "deliver")
	old := guideActor
	guideActor = func() string { return "alice" }
	defer func() { guideActor = old }()
	fixedNow := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	oldNow := guideNow
	guideNow = func() time.Time { return fixedNow }
	defer func() { guideNow = oldNow }()

	one := 1
	first, err := Guide(cfg, run.ID, "  priorize a compatibilidade  ", &one, "cli")
	if err != nil {
		t.Fatal(err)
	}
	if first.Rounds != 1 || first.Origin != "informado" {
		t.Fatalf("primeiro resultado = %+v", first)
	}
	loaded, err := pipeline.LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Guidance == nil || len(loaded.Guidance.History) != 1 {
		t.Fatalf("histórico = %+v", loaded.Guidance)
	}
	entry := loaded.Guidance.History[0]
	if entry.Text != "priorize a compatibilidade" || entry.Rounds != 1 || entry.Origin != "informado" || entry.Actor != "alice" || entry.Channel != "cli" || !entry.At.Equal(fixedNow) {
		t.Fatalf("entrada = %+v", entry)
	}
	if entry.ExternalReviewBase != 2 || entry.ConflictBase != 1 || entry.ExternalReviewReleased != 1 || entry.ConflictReleased != 1 || entry.BaseCostUSD != 1.5 {
		t.Fatalf("bases/saldos = %+v", entry)
	}
	if loaded.ExternalReview.NoProgress != nil || !loaded.ExternalReview.PendingRetry {
		t.Fatalf("reset review externo = %+v", loaded.ExternalReview)
	}
	if loaded.ExternalReview.PendingDecision == nil || len(loaded.ExternalReview.Processed) != 1 {
		t.Fatalf("pending/processed não preservados: %+v", loaded.ExternalReview)
	}
	if loaded.Conflict.PendingDecision || loaded.Conflict.PendingHead != "" || loaded.Conflict.PendingBase != "" {
		t.Fatalf("reset conflito = %+v", loaded.Conflict)
	}
	if loaded.CIFix == nil || loaded.CIFix.Rounds != 2 {
		t.Fatalf("CIFix alterado: %+v", loaded.CIFix)
	}
	if _, err := os.Stat(filepath.Join(cfg.RunsDir(), run.ID, "feedback", "delivery.md")); !os.IsNotExist(err) {
		t.Fatalf("feedback/delivery.md não deveria existir: %v", err)
	}

	// rounds explícito igual ao config continua com origem informado; nova
	// orientação substitui bases/saldos e preserva o histórico.
	two := 2
	if _, err := Guide(cfg, run.ID, "segunda orientação", &two, "mcp"); err != nil {
		t.Fatal(err)
	}
	loaded, _ = pipeline.LoadRun(cfg, run.ID)
	if len(loaded.Guidance.History) != 2 {
		t.Fatalf("histórico deveria ser append-only: %+v", loaded.Guidance.History)
	}
	last := loaded.Guidance.History[1]
	if last.Text != "segunda orientação" || last.Rounds != 2 || last.Origin != "informado" || last.Channel != "mcp" {
		t.Fatalf("segunda entrada = %+v", last)
	}
	// Config ausente/zero -> 1 com origem config.
	cfg.Delivery.GuidedRounds = 0
	third, err := Guide(cfg, run.ID, "sem rounds", nil, "cli")
	if err != nil {
		t.Fatal(err)
	}
	if third.Rounds != 1 || third.Origin != "config" {
		t.Fatalf("terceiro resultado = %+v", third)
	}

	eventsData, err := os.ReadFile(filepath.Join(cfg.RunsDir(), run.ID, "events.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(eventsData)), "\n")
	if len(lines) != 3 {
		t.Fatalf("eventos = %d, esperado 3: %s", len(lines), eventsData)
	}
	var event map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &event); err != nil {
		t.Fatal(err)
	}
	if event["name"] != pipeline.GuidanceEventRecorded || event["text"] != "priorize a compatibilidade" || event["rounds"] != float64(1) || event["origin"] != "informado" || event["actor"] != "alice" || event["channel"] != "cli" {
		t.Fatalf("evento = %+v", event)
	}
	for _, key := range []string{"at", "base_cost_usd", "external_review_base", "external_review_released", "conflict_base", "conflict_released"} {
		if _, ok := event[key]; !ok {
			t.Fatalf("evento sem %s: %+v", key, event)
		}
	}
}

func TestGuideLegacyNoActionBrakeNormalizesLimitReasonBeforeReset(t *testing.T) {
	cfg := guideTestConfig(t, 2)
	run := &pipeline.RunState{
		ID:     "run-guide-legacy-brake",
		Task:   source.Task{Source: "folder", ExternalID: "task-legacy", Title: "Legacy"},
		Source: "folder",
		Status: "paused",
		Stage:  "deliver",
		ExternalReview: &pipeline.ExternalReviewState{
			Rounds:          2,
			LastDecision:    "NO_ACTION",
			NoProgress:      map[string]int{"pr-comment:A": 3},
			PendingDecision: []string{"pr-comment:A"},
		},
	}
	if err := pipeline.SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	// Histórico verificável sem conflito: a inferência legada do freio NO_ACTION
	// só vira limit quando events.jsonl existe e foi lido com sucesso.
	eventsPath := filepath.Join(cfg.RunsDir(), run.ID, "events.jsonl")
	if err := os.WriteFile(eventsPath, []byte(`{"name":"guidance.recorded"}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	result, err := Guide(cfg, run.ID, "oriente o freio", nil, "cli")
	if err != nil {
		t.Fatal(err)
	}
	if result.Warning != "" || len(result.ReviewDecisionRequired) != 0 {
		t.Fatalf("resultado = %+v; esperado sem aviso", result)
	}
	loaded, err := pipeline.LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got := loaded.ExternalReview.PendingDecisionReasons["pr-comment:A"]; got != pipeline.PendingDecisionReasonLimit {
		t.Fatalf("motivo persistido = %q; esperado limit", got)
	}
	if loaded.ExternalReview.NoProgress != nil || !loaded.ExternalReview.PendingRetry {
		t.Fatalf("reset review externo = %+v", loaded.ExternalReview)
	}
	if len(loaded.ExternalReview.PendingDecision) != 1 || loaded.ExternalReview.PendingDecision[0] != "pr-comment:A" {
		t.Fatalf("PendingDecision = %+v; esperado preservado", loaded.ExternalReview.PendingDecision)
	}
}

func TestGuideWarnsOnlyForDecisionPendingItems(t *testing.T) {
	t.Run("mistura decision e limit", func(t *testing.T) {
		cfg := guideTestConfig(t, 2)
		run := &pipeline.RunState{
			ID:     "run-guide-mixed-warning",
			Task:   source.Task{Source: "folder", ExternalID: "task-mixed", Title: "Mixed"},
			Source: "folder",
			Status: "paused",
			Stage:  "deliver",
			ExternalReview: &pipeline.ExternalReviewState{
				Rounds:                 1,
				LastDecision:           "NO_ACTION",
				NoProgress:             map[string]int{"pr-comment:B": 3},
				PendingDecision:        []string{"pr-comment:A", "pr-comment:B"},
				PendingDecisionReasons: map[string]string{"pr-comment:A": pipeline.PendingDecisionReasonDecision},
			},
		}
		if err := pipeline.SaveRun(cfg, run); err != nil {
			t.Fatal(err)
		}
		eventsPath := filepath.Join(cfg.RunsDir(), run.ID, "events.jsonl")
		if err := os.WriteFile(eventsPath, []byte(`{"name":"guidance.recorded"}`+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		result, err := Guide(cfg, run.ID, "oriente", nil, "cli")
		if err != nil {
			t.Fatal(err)
		}
		if len(result.ReviewDecisionRequired) != 1 || result.ReviewDecisionRequired[0] != "pr-comment:A" {
			t.Fatalf("ReviewDecisionRequired = %+v", result.ReviewDecisionRequired)
		}
		if !strings.Contains(result.Warning, "aiw_review_decision") || !strings.Contains(result.Warning, "pr-comment:A") ||
			strings.Contains(result.Warning, "pr-comment:B") {
			t.Fatalf("Warning = %q; deveria citar só pr-comment:A", result.Warning)
		}
		loaded, err := pipeline.LoadRun(cfg, run.ID)
		if err != nil {
			t.Fatal(err)
		}
		reasons := loaded.ExternalReview.PendingDecisionReasons
		if reasons["pr-comment:A"] != pipeline.PendingDecisionReasonDecision ||
			reasons["pr-comment:B"] != pipeline.PendingDecisionReasonLimit {
			t.Fatalf("reasons persistidos = %+v", reasons)
		}
	})

	t.Run("só decision", func(t *testing.T) {
		cfg := guideTestConfig(t, 2)
		run := guideTestRun(t, cfg, "run-guide-only-decision", "paused", "deliver")
		run.ExternalReview.PendingDecisionReasons = map[string]string{"pr-comment:A": pipeline.PendingDecisionReasonDecision}
		if err := pipeline.SaveRun(cfg, run); err != nil {
			t.Fatal(err)
		}
		result, err := Guide(cfg, run.ID, "oriente", nil, "cli")
		if err != nil {
			t.Fatal(err)
		}
		if len(result.ReviewDecisionRequired) != 1 || result.ReviewDecisionRequired[0] != "pr-comment:A" ||
			!strings.Contains(result.Warning, "aiw_review_decision") || !strings.Contains(result.Warning, "pr-comment:A") {
			t.Fatalf("resultado = %+v", result)
		}
	})

	t.Run("só limit", func(t *testing.T) {
		cfg := guideTestConfig(t, 2)
		run := guideTestRun(t, cfg, "run-guide-only-limit", "paused", "deliver")
		run.ExternalReview.PendingDecisionReasons = map[string]string{"pr-comment:A": pipeline.PendingDecisionReasonLimit}
		if err := pipeline.SaveRun(cfg, run); err != nil {
			t.Fatal(err)
		}
		result, err := Guide(cfg, run.ID, "oriente", nil, "cli")
		if err != nil {
			t.Fatal(err)
		}
		if result.Warning != "" || len(result.ReviewDecisionRequired) != 0 {
			t.Fatalf("resultado = %+v; esperado sem aviso", result)
		}
	})
}

func TestGuideFreezesCumulativeConflictBase(t *testing.T) {
	cfg := guideTestConfig(t, 2)
	run := guideTestRun(t, cfg, "run-guide-cumulative", "paused", "deliver")
	run.Conflict = &pipeline.ConflictState{Attempts: 1, LifetimeAttempts: 3}
	if err := pipeline.SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	one := 1
	if _, err := Guide(cfg, run.ID, "base cumulativa", &one, "cli"); err != nil {
		t.Fatal(err)
	}
	loaded, err := pipeline.LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got := loaded.Guidance.History[0].ConflictBase; got != 3 {
		t.Fatalf("ConflictBase = %d, esperado 3", got)
	}
	events := readGuideEvents(t, cfg, run.ID)
	if len(events) != 1 || events[0]["conflict_base"] != float64(3) {
		t.Fatalf("eventos = %+v", events)
	}

	// Run legada só com attempts continua congelando o valor legado.
	legacy := guideTestRun(t, cfg, "run-guide-legacy", "paused", "deliver")
	legacy.Conflict = &pipeline.ConflictState{Attempts: 2}
	if err := pipeline.SaveRun(cfg, legacy); err != nil {
		t.Fatal(err)
	}
	if _, err := Guide(cfg, legacy.ID, "legado", &one, "cli"); err != nil {
		t.Fatal(err)
	}
	loadedLegacy, err := pipeline.LoadRun(cfg, legacy.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got := loadedLegacy.Guidance.History[0].ConflictBase; got != 2 {
		t.Fatalf("ConflictBase legado = %d, esperado 2", got)
	}
}

func readGuideEvents(t *testing.T, cfg *config.Config, runID string) []map[string]any {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(cfg.RunsDir(), runID, "events.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	var events []map[string]any
	for _, line := range strings.Split(string(data), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var event map[string]any
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			t.Fatal(err)
		}
		events = append(events, event)
	}
	return events
}

func TestGuideIsolationBetweenRuns(t *testing.T) {
	cfg := guideTestConfig(t, 2)
	a := guideTestRun(t, cfg, "run-a", "paused", "deliver")
	b := guideTestRun(t, cfg, "run-b", "paused", "deliver")
	beforeB, err := os.ReadFile(filepath.Join(cfg.RunsDir(), b.ID, "run.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Guide(cfg, a.ID, "só na A", nil, "cli"); err != nil {
		t.Fatal(err)
	}
	afterB, err := os.ReadFile(filepath.Join(cfg.RunsDir(), b.ID, "run.json"))
	if err != nil {
		t.Fatal(err)
	}
	if string(beforeB) != string(afterB) {
		t.Fatal("orientar A alterou B")
	}
	loadedB, _ := pipeline.LoadRun(cfg, b.ID)
	if loadedB.Guidance != nil {
		t.Fatalf("B recebeu orientação: %+v", loadedB.Guidance)
	}
	cfg.Delivery.GuidedRounds = 9
	loadedA, _ := pipeline.LoadRun(cfg, a.ID)
	if loadedA.Guidance.History[0].Rounds != 2 {
		t.Fatalf("config posterior alterou saldo congelado: %+v", loadedA.Guidance.History[0])
	}
}
