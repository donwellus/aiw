package report

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/engine"
	"github.com/donwellus/aiw/internal/pause"
	"github.com/donwellus/aiw/internal/pipeline"
	"github.com/donwellus/aiw/internal/source"
	"github.com/donwellus/aiw/internal/state"
)

func testConfig(t *testing.T) *config.Config {
	t.Helper()
	return &config.Config{
		Root:     t.TempDir(),
		Defaults: config.Defaults{ClaimTTL: config.Duration(time.Hour)},
	}
}

func saveRun(t *testing.T, cfg *config.Config, id, taskID, title, status, claimKey string, cost float64, created time.Time) {
	t.Helper()
	run := &pipeline.RunState{
		ID: id,
		Task: source.Task{
			Source:     "folder",
			ExternalID: taskID,
			Title:      title,
			ClaimKey:   claimKey,
		},
		Source:    "folder",
		Status:    status,
		Stage:     "done",
		Usage:     engine.Usage{InputTokens: 10, OutputTokens: 5, CostUSD: cost},
		CreatedAt: created,
	}
	if status == "failed" {
		run.Error = "testes falharam"
	}
	if err := pipeline.SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
}

func putRecord(t *testing.T, store *state.Store, id, status, runID, key string) {
	t.Helper()
	if err := store.Put(state.TaskRecord{Source: "folder", ID: id, Status: status, RunID: runID, Key: key}); err != nil {
		t.Fatal(err)
	}
}

func TestBuildReport(t *testing.T) {
	cfg := testConfig(t)
	store, err := state.Open(cfg.StateDir())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	alphaKey := "folder:" + cfg.Root + ":alpha"
	saveRun(t, cfg, "run-1", "alpha", "Alpha antiga", "succeeded", alphaKey, 1.0, now.Add(-2*time.Hour))
	saveRun(t, cfg, "run-2", "alpha", "Alpha atual", "succeeded", alphaKey, 0.5, now.Add(-time.Hour))
	saveRun(t, cfg, "run-3", "beta", "Beta", "failed", "folder:"+cfg.Root+":beta", 0.25, now.Add(-30*time.Minute))
	saveRun(t, cfg, "run-4", "gamma", "Gamma", "needs_input", "folder:"+cfg.Root+":gamma", 0, now.Add(-20*time.Minute))
	putRecord(t, store, "alpha", "succeeded", "run-2", alphaKey)
	putRecord(t, store, "beta", "failed", "run-3", "folder:"+cfg.Root+":beta")
	putRecord(t, store, "gamma", "needs_input", "run-4", "folder:"+cfg.Root+":gamma")
	putRecord(t, store, "delta", "todo", "", "")
	if err := pause.Set(cfg.DataDir(), "teste"); err != nil {
		t.Fatal(err)
	}
	if _, acquired, err := store.ClaimByKey(alphaKey, "folder", "alpha", "run-2", time.Hour); err != nil || !acquired {
		t.Fatalf("claim ativo: acquired=%v err=%v", acquired, err)
	}
	stale := state.ClaimInfo{
		Key:       "folder:" + cfg.Root + ":delta",
		Source:    "folder",
		ID:        "delta",
		RunID:     "run-antiga",
		PID:       123,
		CreatedAt: now.Add(-3 * time.Hour),
	}
	data, err := json.Marshal(stale)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfg.StateDir(), "claims", "stale.lock"), data, 0o644); err != nil {
		t.Fatal(err)
	}

	built, err := Build(cfg, store, Options{
		Source: "folder",
		SourceTasks: []SourceTask{
			{Task: &source.Task{Source: "folder", ExternalID: "epsilon", Title: "Epsilon"}, Location: "inbox"},
			{Task: &source.Task{Source: "folder", ExternalID: "zeta", Title: "Zeta"}, Location: "done"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !built.Paused {
		t.Fatal("pausa global não detectada")
	}
	if built.Source != "folder" {
		t.Fatalf("source = %q", built.Source)
	}
	if built.Summary.Tasks != 6 {
		t.Fatalf("tarefas = %d, esperado 6", built.Summary.Tasks)
	}
	if built.Summary.Runs != 4 {
		t.Fatalf("runs = %d, esperado 4", built.Summary.Runs)
	}
	if built.Summary.CostUSD != 1.75 {
		t.Fatalf("custo acumulado = %v, esperado 1.75", built.Summary.CostUSD)
	}
	if built.Summary.TaskCostUSD != 0.75 {
		t.Fatalf("custo da última run por tarefa = %v, esperado 0.75", built.Summary.TaskCostUSD)
	}
	wantStatus := map[string]int{"succeeded": 2, "failed": 1, "needs_input": 1, "todo": 2}
	for status, count := range wantStatus {
		if built.Summary.ByStatus[status] != count {
			t.Fatalf("status %s = %d, esperado %d (mapa %v)", status, built.Summary.ByStatus[status], count, built.Summary.ByStatus)
		}
	}
	if built.Summary.ActiveClaims != 2 || built.Summary.StaleClaims != 1 {
		t.Fatalf("claims = %d ativos / %d vencidos", built.Summary.ActiveClaims, built.Summary.StaleClaims)
	}
	if len(built.Alerts) < 4 {
		t.Fatalf("alertas = %d, esperado >= 4: %+v", len(built.Alerts), built.Alerts)
	}
	alpha := findTask(t, built.Tasks, "alpha")
	if alpha.RunID != "run-2" || alpha.CostUSD != 0.5 || alpha.Title != "Alpha atual" {
		t.Fatalf("alpha inesperada: %+v", alpha)
	}
	zeta := findTask(t, built.Tasks, "zeta")
	if zeta.Status != "succeeded" || zeta.Location != "done" {
		t.Fatalf("zeta inesperada: %+v", zeta)
	}
	epsilon := findTask(t, built.Tasks, "epsilon")
	if epsilon.Status != "todo" || epsilon.Location != "inbox" {
		t.Fatalf("epsilon inesperada: %+v", epsilon)
	}
}

func TestBuildMissingRunAlert(t *testing.T) {
	cfg := testConfig(t)
	store, err := state.Open(cfg.StateDir())
	if err != nil {
		t.Fatal(err)
	}
	putRecord(t, store, "orphan", "succeeded", "run-sumiu", "")
	built, err := Build(cfg, store, Options{})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, alert := range built.Alerts {
		if alert.Kind == "missing_run" && alert.TaskID == "orphan" {
			found = true
		}
	}
	if !found {
		t.Fatalf("alerta missing_run ausente: %+v", built.Alerts)
	}
}

func findTask(t *testing.T, tasks []Task, id string) Task {
	t.Helper()
	for _, task := range tasks {
		if task.ID == id {
			return task
		}
	}
	t.Fatalf("tarefa %s não encontrada", id)
	return Task{}
}

func TestBuildDeduplicatesFolderAliases(t *testing.T) {
	cfg := testConfig(t)
	cfg.DefaultSource = "folder"
	cfg.Sources = map[string]config.SourceConfig{
		"folder": {Driver: "folder", Path: "./tasks"},
		"alias":  {Driver: "folder", Path: "./tasks"},
	}
	store, err := state.Open(cfg.StateDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Put(state.TaskRecord{Source: "alias", ID: "dup", Status: "needs_input"}); err != nil {
		t.Fatal(err)
	}
	if err := store.Put(state.TaskRecord{Source: "folder", ID: "dup", Status: "succeeded"}); err != nil {
		t.Fatal(err)
	}
	built, err := Build(cfg, store, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if len(built.Tasks) != 1 {
		t.Fatalf("tarefas = %d, esperado 1: %+v", len(built.Tasks), built.Tasks)
	}
	if built.Tasks[0].Status != "succeeded" {
		t.Fatalf("status = %s, esperado succeeded", built.Tasks[0].Status)
	}
}

func TestReportNeedsApproval(t *testing.T) {
	cfg := testConfig(t)
	store, err := state.Open(cfg.StateDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Put(state.TaskRecord{
		Source:         "github",
		ID:             "42",
		Title:          "Externa",
		Status:         "needs_approval",
		Author:         "externo",
		ApprovalReason: "nível others exige aprovação manual",
	}); err != nil {
		t.Fatal(err)
	}
	built, err := Build(cfg, store, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if len(built.Tasks) != 1 {
		t.Fatalf("tasks = %+v", built.Tasks)
	}
	task := built.Tasks[0]
	if task.Status != "needs_approval" || task.Author != "externo" || task.ApprovalReason == "" || task.RunID != "" {
		t.Fatalf("task = %+v", task)
	}
	if built.Summary.ByStatus["needs_approval"] != 1 {
		t.Fatalf("by_status = %+v", built.Summary.ByStatus)
	}
	found := false
	for _, alert := range built.Alerts {
		if alert.Kind == "needs_approval" && alert.Level == "warn" {
			found = true
			if !strings.Contains(alert.Message, "externo") {
				t.Fatalf("alerta sem autor: %+v", alert)
			}
		}
	}
	if !found {
		t.Fatalf("alerta needs_approval ausente: %+v", built.Alerts)
	}
}

func TestBuildWaitingNetwork(t *testing.T) {
	cfg := testConfig(t)
	store, err := state.Open(cfg.StateDir())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	key := "folder:" + cfg.Root + ":net"
	run := &pipeline.RunState{
		ID:        "run-net",
		Task:      source.Task{Source: "folder", ExternalID: "net", Title: "Rede", ClaimKey: key},
		Source:    "folder",
		Status:    "waiting_network",
		Stage:     "intake",
		Error:     "error connecting to api.github.com",
		Network:   &pipeline.NetworkState{Operation: "gh", Attempts: 2, LastError: "error connecting to api.github.com"},
		CreatedAt: now,
	}
	if err := pipeline.SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	putRecord(t, store, "net", "waiting_network", run.ID, key)

	built, err := Build(cfg, store, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if built.Summary.ByStatus["waiting_network"] != 1 {
		t.Fatalf("ByStatus = %+v", built.Summary.ByStatus)
	}
	found := false
	for _, alert := range built.Alerts {
		if alert.Kind == "waiting_network" && alert.Level == "warn" {
			found = true
			if !strings.Contains(alert.Message, "gh") {
				t.Fatalf("mensagem do alerta = %q", alert.Message)
			}
		}
	}
	if !found {
		t.Fatalf("esperava alerta waiting_network: %+v", built.Alerts)
	}
	task := findTask(t, built.Tasks, "net")
	if task.Network == nil || task.Network.Operation != "gh" {
		t.Fatalf("task.Network = %+v", task.Network)
	}
}

func TestReportDeliveryNextPollAt(t *testing.T) {
	for _, deliveryStatus := range []string{pipeline.DeliveryStatusPRReview, pipeline.DeliveryStatusManualReview} {
		t.Run(deliveryStatus, func(t *testing.T) {
			cfg := testConfig(t)
			store, err := state.Open(cfg.StateDir())
			if err != nil {
				t.Fatal(err)
			}
			next := time.Date(2026, 12, 8, 16, 30, 0, 0, time.UTC)
			taskID := "poll-" + deliveryStatus
			run := &pipeline.RunState{
				ID:           "run-poll-" + deliveryStatus,
				Task:         source.Task{Source: "folder", ExternalID: taskID, Title: "Poll", ClaimKey: "folder:" + taskID},
				Source:       "folder",
				Status:       "paused",
				Stage:        "deliver",
				DeliveryMode: pipeline.DeliveryModePR,
				PRURL:        "https://github.com/owner/repo/pull/1",
				Delivery:     &pipeline.DeliveryState{Status: deliveryStatus, NextPollAt: next},
				CreatedAt:    time.Now().UTC(),
			}
			if err := pipeline.SaveRun(cfg, run); err != nil {
				t.Fatal(err)
			}
			if err := store.Put(state.TaskRecord{Source: "folder", ID: taskID, Status: "paused", RunID: run.ID, Key: "folder:" + taskID}); err != nil {
				t.Fatal(err)
			}
			built, err := Build(cfg, store, Options{})
			if err != nil {
				t.Fatal(err)
			}
			var found *Task
			for i := range built.Tasks {
				if built.Tasks[i].RunID == run.ID {
					found = &built.Tasks[i]
				}
			}
			if found == nil {
				t.Fatalf("run ausente do relatório: %+v", built.Tasks)
			}
			if !found.DeliveryNextPollAt.Equal(next) {
				t.Fatalf("delivery_next_poll_at = %v, esperado %v", found.DeliveryNextPollAt, next)
			}
			if found.Delivery != pipeline.DeliveryStatusAwaitingReview {
				t.Fatalf("delivery = %q, esperado awaiting_review", found.Delivery)
			}
		})
	}
}

func TestReportReconciledMergedRun(t *testing.T) {
	cfg := testConfig(t)
	store, err := state.Open(cfg.StateDir())
	if err != nil {
		t.Fatal(err)
	}
	run := &pipeline.RunState{
		ID:           "run-reconciled",
		Task:         source.Task{Source: "folder", ExternalID: "reconciled", Title: "Reconciliada", ClaimKey: "folder:reconciled"},
		Source:       "folder",
		Status:       "succeeded",
		Stage:        "done",
		DeliveryMode: pipeline.DeliveryModePR,
		PRURL:        "https://github.com/owner/repo/pull/9",
		PRMerged:     true,
		Delivery: &pipeline.DeliveryState{
			Status: pipeline.DeliveryStatusMerged,
		},
		CreatedAt: time.Now().UTC(),
	}
	if err := pipeline.SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	if err := store.Put(state.TaskRecord{Source: "folder", ID: "reconciled", Status: "succeeded", RunID: run.ID, Key: "folder:reconciled"}); err != nil {
		t.Fatal(err)
	}
	built, err := Build(cfg, store, Options{})
	if err != nil {
		t.Fatal(err)
	}
	task := findTask(t, built.Tasks, "reconciled")
	if task.Status != "succeeded" {
		t.Fatalf("status = %q, esperado succeeded", task.Status)
	}
	if task.Delivery != pipeline.DeliveryStatusMerged {
		t.Fatalf("delivery = %q, esperado merged", task.Delivery)
	}
	if !task.DeliveryNextPollAt.IsZero() {
		t.Fatalf("delivery_next_poll_at = %v, esperado zero", task.DeliveryNextPollAt)
	}
	if task.RunID != run.ID || task.PRURL != run.PRURL {
		t.Fatalf("task = %+v", task)
	}
}

func TestBuildExposesBaseCommitAndBranch(t *testing.T) {
	cfg := testConfig(t)
	store, err := state.Open(cfg.StateDir())
	if err != nil {
		t.Fatal(err)
	}
	run := &pipeline.RunState{
		ID:         "run-base",
		Task:       source.Task{Source: "folder", ExternalID: "base", Title: "Base", ClaimKey: "folder:base"},
		Source:     "folder",
		Status:     "paused",
		Stage:      "spec",
		BaseCommit: "0123456789abcdef0123456789abcdef01234567",
		BaseBranch: "main",
		CreatedAt:  time.Now().UTC(),
	}
	if err := pipeline.SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	if err := store.Put(state.TaskRecord{Source: "folder", ID: "base", Status: "paused", RunID: run.ID, Key: "folder:base"}); err != nil {
		t.Fatal(err)
	}

	built, err := Build(cfg, store, Options{})
	if err != nil {
		t.Fatal(err)
	}
	task := findTask(t, built.Tasks, "base")
	if task.BaseCommit != run.BaseCommit {
		t.Fatalf("BaseCommit = %q, esperado %q", task.BaseCommit, run.BaseCommit)
	}
	if task.BaseBranch != run.BaseBranch {
		t.Fatalf("BaseBranch = %q, esperado %q", task.BaseBranch, run.BaseBranch)
	}
	data, err := json.Marshal(task)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"base_commit":"` + run.BaseCommit + `"`, `"base_branch":"main"`} {
		if !strings.Contains(string(data), want) {
			t.Fatalf("JSON sem %s: %s", want, data)
		}
	}
}
