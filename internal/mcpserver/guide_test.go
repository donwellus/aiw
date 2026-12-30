package mcpserver

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/control"
	"github.com/donwellus/aiw/internal/engine"
	"github.com/donwellus/aiw/internal/pipeline"
	"github.com/donwellus/aiw/internal/source"
	"github.com/donwellus/aiw/internal/state"
)

func seedGuideRun(t *testing.T, cfg *config.Config, store *state.Store, id, status, stage string) *pipeline.RunState {
	t.Helper()
	run := &pipeline.RunState{
		ID:     id,
		Task:   source.Task{Source: "folder", ExternalID: "task-" + id, Title: "Guia " + id},
		Source: "folder",
		Status: status,
		Stage:  stage,
		Usage:  engine.Usage{CostUSD: 0.5},
		ExternalReview: &pipeline.ExternalReviewState{
			Rounds:          1,
			PendingDecision: []string{"pr-comment:A"},
			NoProgress:      map[string]int{"pr-comment:A": 1},
		},
		Conflict: &pipeline.ConflictState{Attempts: 1, Files: []string{"a.go"}, PendingDecision: true, PendingHead: "h", PendingBase: "main"},
	}
	if err := pipeline.SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	if store != nil {
		if err := store.Put(state.TaskRecord{Source: "folder", ID: "task-" + id, Title: run.Task.Title, Status: status, RunID: id}); err != nil {
			t.Fatal(err)
		}
	}
	return run
}

func writeActiveDaemon(t *testing.T, cfg *config.Config) {
	t.Helper()
	now := time.Now().UTC()
	if err := control.WriteDaemonInfo(cfg, control.DaemonInfo{
		PID: os.Getpid(), StartedAt: now, HeartbeatAt: now, Workers: 1, Interval: "1m", Root: cfg.Root,
	}); err != nil {
		t.Fatal(err)
	}
}

func TestGuideToolCatalogAndSchema(t *testing.T) {
	tool := findToolDefinition("guide")
	if tool == nil {
		t.Fatal("guide ausente no catálogo de escrita")
	}
	for _, candidate := range toolDefinitions(false) {
		if candidate["name"] == "guide" {
			t.Fatal("guide não deveria estar no catálogo read-only")
		}
	}
	if !writeTool("guide") {
		t.Fatal("guide deveria ser writeTool")
	}
	annotations, _ := tool["annotations"].(map[string]any)
	if annotations["readOnlyHint"] != false || annotations["destructiveHint"] != false || annotations["idempotentHint"] != false {
		t.Fatalf("annotations = %+v", annotations)
	}
	schema, _ := tool["inputSchema"].(map[string]any)
	props, _ := schema["properties"].(map[string]any)
	if props["run_id"] == nil || props["feedback"] == nil || props["rounds"] == nil || props["confirm"] == nil {
		t.Fatalf("properties = %+v", props)
	}
	required, _ := schema["required"].([]string)
	got := map[string]bool{}
	for _, value := range required {
		got[value] = true
	}
	if !got["run_id"] || !got["feedback"] || !got["confirm"] || got["rounds"] {
		t.Fatalf("required = %+v", required)
	}
}

func TestGuideToolValidationHasNoSideEffects(t *testing.T) {
	server, cfg, store := newTestServer(t)
	server.allowWrite = true
	cfg.Delivery.GuidedRounds = 2
	run := seedGuideRun(t, cfg, store, "run-guide-invalid", "paused", "deliver")
	writeActiveDaemon(t, cfg)
	runPath := filepath.Join(cfg.RunsDir(), run.ID, "run.json")
	before, err := os.ReadFile(runPath)
	if err != nil {
		t.Fatal(err)
	}
	ops, err := control.OpenOperationStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	opCount := func() int {
		list, err := ops.List(0)
		if err != nil {
			t.Fatal(err)
		}
		return len(list)
	}
	invalid := []string{
		`{"run_id":"run-guide-invalid","feedback":"x"}`,
		`{"run_id":"run-guide-invalid","feedback":"x","confirm":false}`,
		`{"run_id":"run-guide-invalid","feedback":"   ","confirm":true}`,
		`{"run_id":"run-guide-invalid","feedback":"x","rounds":0,"confirm":true}`,
		`{"run_id":"run-guide-invalid","feedback":"x","rounds":-1,"confirm":true}`,
		`{"run_id":"run-guide-invalid","feedback":"x","rounds":1.5,"confirm":true}`,
		`{"run_id":"run-guide-invalid","feedback":"x","rounds":"2","confirm":true}`,
		`{"run_id":"run-guide-invalid","feedback":"x","rounds":true,"confirm":true}`,
		`{"run_id":"run-guide-invalid","feedback":"x","rounds":null,"confirm":true}`,
		`{"run_id":"run-guide-invalid","feedback":"x","rounds":[1],"confirm":true}`,
		`{"run_id":"run-missing","feedback":"x","confirm":true}`,
	}
	for _, raw := range invalid {
		response := callToolResponseRaw(t, server, "guide", raw)
		if !toolIsError(t, response) {
			t.Fatalf("entrada inválida aceita: %s => %s", raw, response.Result)
		}
		after, _ := os.ReadFile(runPath)
		if string(after) != string(before) {
			t.Fatalf("run.json alterado em %s", raw)
		}
		if opCount() != 0 {
			t.Fatalf("operação enfileirada em %s", raw)
		}
		if _, err := os.Stat(filepath.Join(cfg.RunsDir(), run.ID, "events.jsonl")); !os.IsNotExist(err) {
			t.Fatalf("evento gravado em %s: %v", raw, err)
		}
	}

	for _, tc := range []struct{ status, stage string }{
		{"running", "deliver"},
		{"succeeded", "done"},
		{"failed", "deliver"},
		{"canceled", "deliver"},
		{"needs_input", "deliver"},
		{"waiting_network", "deliver"},
		{"paused", "spec"},
	} {
		bad := seedGuideRun(t, cfg, nil, "run-guide-"+tc.status+tc.stage, tc.status, tc.stage)
		raw := `{"run_id":"` + bad.ID + `","feedback":"x","confirm":true}`
		response := callToolResponseRaw(t, server, "guide", raw)
		if !toolIsError(t, response) {
			t.Fatalf("run inelegível aceita (%s/%s): %s", tc.status, tc.stage, response.Result)
		}
		loaded, err := pipeline.LoadRun(cfg, bad.ID)
		if err != nil {
			t.Fatal(err)
		}
		if loaded.Guidance != nil {
			t.Fatalf("orientação gravada em run inelegível: %+v", loaded.Guidance)
		}
	}

	// Sem daemon ativo também não altera nem enfileira.
	_ = os.Remove(control.DaemonPath(cfg))
	response := callToolResponseRaw(t, server, "guide", `{"run_id":"run-guide-invalid","feedback":"x","confirm":true}`)
	if !toolIsError(t, response) || !strings.Contains(response.ResultErrorText(t), "daemon") {
		t.Fatalf("sem daemon deveria falhar: %s", response.Result)
	}
	after, _ := os.ReadFile(runPath)
	if string(after) != string(before) || opCount() != 0 {
		t.Fatal("sem daemon alterou estado/operações")
	}
}

func (r testResponse) ResultErrorText(t *testing.T) string {
	t.Helper()
	var payload struct {
		Content []struct {
			Text string `json:"text"`
		} `json:"content"`
	}
	if err := json.Unmarshal(r.Result, &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Content) == 0 {
		return ""
	}
	return payload.Content[0].Text
}

func TestGuideToolSuccessAndBusy(t *testing.T) {
	server, cfg, store := newTestServer(t)
	server.allowWrite = true
	cfg.Delivery.GuidedRounds = 2
	run := seedGuideRun(t, cfg, store, "run-guide-ok", "paused", "deliver")
	writeActiveDaemon(t, cfg)

	result := callToolResponse(t, server, "guide", `{"run_id":"run-guide-ok","feedback":"  priorize testes  ","confirm":true}`)
	if result["rounds"] != float64(2) || result["origin"] != "config" || result["channel"] != "mcp" {
		t.Fatalf("resultado = %+v", result)
	}
	if !strings.Contains(result["message"].(string), "rounds=2") || !strings.Contains(result["message"].(string), "origem=config") {
		t.Fatalf("mensagem = %v", result["message"])
	}
	operation, ok := result["operation"].(map[string]any)
	if !ok || operation["action"] != control.ActionResume || operation["run_id"] != run.ID {
		t.Fatalf("operation = %+v", result["operation"])
	}
	loaded, err := pipeline.LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Guidance == nil || len(loaded.Guidance.History) != 1 {
		t.Fatalf("histórico = %+v", loaded.Guidance)
	}
	entry := loaded.Guidance.History[0]
	if entry.Text != "priorize testes" || entry.Rounds != 2 || entry.Origin != "config" || entry.Channel != "mcp" || entry.Actor == "" {
		t.Fatalf("entrada = %+v", entry)
	}
	if !loaded.ExternalReview.PendingRetry || loaded.ExternalReview.NoProgress != nil || loaded.Conflict.PendingDecision {
		t.Fatalf("estado após guide = ext=%+v conflict=%+v", loaded.ExternalReview, loaded.Conflict)
	}

	// Run com operação ativa: busy não persiste nova orientação nem duplica operação.
	beforeOps, _ := control.OpenOperationStore(cfg)
	opsBefore, _ := beforeOps.List(0)
	response := callToolResponseRaw(t, server, "guide", `{"run_id":"run-guide-ok","feedback":"outra","rounds":3,"confirm":true}`)
	if !toolIsError(t, response) || !strings.Contains(response.ResultErrorText(t), "busy") {
		t.Fatalf("busy deveria falhar: %s", response.Result)
	}
	loaded, _ = pipeline.LoadRun(cfg, run.ID)
	if len(loaded.Guidance.History) != 1 || loaded.Guidance.History[0].Text != "priorize testes" {
		t.Fatalf("busy alterou histórico: %+v", loaded.Guidance)
	}
	opsAfter, _ := beforeOps.List(0)
	if len(opsAfter) != len(opsBefore) {
		t.Fatalf("operações = %d -> %d", len(opsBefore), len(opsAfter))
	}
	events, _ := os.ReadFile(filepath.Join(cfg.RunsDir(), run.ID, "events.jsonl"))
	if strings.Count(string(events), pipeline.GuidanceEventRecorded) != 1 {
		t.Fatalf("eventos de orientação = %s", events)
	}
}

func TestGuideToolWarningAndReviewDecisionRequired(t *testing.T) {
	for _, tc := range []struct {
		name     string
		reason   string
		wantWarn bool
	}{
		{"decision", pipeline.PendingDecisionReasonDecision, true},
		{"limit", pipeline.PendingDecisionReasonLimit, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server, cfg, store := newTestServer(t)
			server.allowWrite = true
			cfg.Delivery.GuidedRounds = 2
			run := seedGuideRun(t, cfg, store, "run-guide-warning-"+tc.name, "paused", "deliver")
			run.ExternalReview.PendingDecisionReasons = map[string]string{"pr-comment:A": tc.reason}
			if err := pipeline.SaveRun(cfg, run); err != nil {
				t.Fatal(err)
			}
			writeActiveDaemon(t, cfg)
			result := callToolResponse(t, server, "guide", `{"run_id":"`+run.ID+`","feedback":"oriente","confirm":true}`)
			message, _ := result["message"].(string)
			if !strings.Contains(message, "rounds=2") || !strings.Contains(message, "origem=config") {
				t.Fatalf("message = %q", message)
			}
			if tc.wantWarn {
				warning, _ := result["warning"].(string)
				if !strings.Contains(warning, "aiw_review_decision") || !strings.Contains(warning, "pr-comment:A") {
					t.Fatalf("warning = %q", warning)
				}
				if !strings.Contains(message, "aiw_review_decision") {
					t.Fatalf("message sem aviso: %q", message)
				}
				required, ok := result["review_decision_required"].([]any)
				if !ok || len(required) != 1 || required[0] != "pr-comment:A" {
					t.Fatalf("review_decision_required = %+v", result["review_decision_required"])
				}
			} else {
				if _, ok := result["warning"]; ok {
					t.Fatalf("warning inesperado: %v", result["warning"])
				}
				if _, ok := result["review_decision_required"]; ok {
					t.Fatalf("review_decision_required inesperado: %v", result["review_decision_required"])
				}
			}
		})
	}
}

func TestRunShowAndSituationExposeGuidanceSummary(t *testing.T) {
	server, cfg, store := newTestServer(t)
	run := seedGuideRun(t, cfg, store, "run-guide-summary", "paused", "deliver")
	run.Usage.CostUSD = 1.75
	run.ExternalReview.Rounds = 3
	run.Conflict.Attempts = 2
	run.Guidance = &pipeline.GuidanceState{History: []pipeline.GuidanceEntry{{
		Text: "orientação atual", Rounds: 2, Origin: "informado", Actor: "alice", Channel: "mcp",
		At: time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC), BaseCostUSD: 0.25,
		ExternalReviewBase: 2, ExternalReviewReleased: 2, ConflictBase: 1, ConflictReleased: 2,
	}}}
	if err := pipeline.SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}

	show := callToolResponse(t, server, "run_show", `{"run_id":"run-guide-summary"}`)
	shownRun, _ := show["run"].(map[string]any)
	if shownRun["guidance"] == nil {
		t.Fatalf("run sem guidance: %+v", shownRun)
	}
	summary, ok := shownRun["guidance_summary"].(map[string]any)
	if !ok {
		t.Fatalf("guidance_summary ausente: %+v", shownRun)
	}
	if summary["cost_since_guidance_usd"] != 1.5 || summary["origin"] != "informado" {
		t.Fatalf("summary = %+v", summary)
	}
	external, _ := summary["external_review"].(map[string]any)
	if external["released"] != float64(2) || external["used"] != float64(1) || external["remaining"] != float64(1) {
		t.Fatalf("external = %+v", external)
	}
	if pending := external["pending_items"].([]any); len(pending) != 1 || pending[0] != "pr-comment:A" {
		t.Fatalf("pending externo = %+v", pending)
	}
	conflict, _ := summary["conflict"].(map[string]any)
	if conflict["released"] != float64(2) || conflict["used"] != float64(1) || conflict["remaining"] != float64(1) {
		t.Fatalf("conflict = %+v", conflict)
	}

	situation := callToolResponse(t, server, "situation", `{}`)
	paused, _ := situation["paused"].([]any)
	for _, raw := range paused {
		entry, _ := raw.(map[string]any)
		if entry["run_id"] != "run-guide-summary" {
			continue
		}
		if entry["guidance_summary"] == nil {
			t.Fatalf("situation sem guidance_summary: %+v", entry)
		}
		if entry["external_review_pending"] == nil {
			t.Fatalf("situation sem external_review_pending: %+v", entry)
		}
		return
	}
	t.Fatalf("run pausada ausente de situation: %+v", paused)
}
