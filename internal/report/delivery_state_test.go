package report

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/donwellus/aiw/internal/pipeline"
	"github.com/donwellus/aiw/internal/source"
	"github.com/donwellus/aiw/internal/state"
)

func TestReportExposesDeliveryStateAndActiveWorktreeAlert(t *testing.T) {
	cfg := testConfig(t)
	store, err := state.Open(cfg.StateDir())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	run := &pipeline.RunState{
		ID:           "run-report-fixing",
		Task:         source.Task{Source: "folder", ExternalID: "task-report-fixing", Title: "Fixing"},
		Source:       "folder",
		Status:       "paused",
		Stage:        "deliver",
		DeliveryMode: pipeline.DeliveryModePR,
		Delivery: &pipeline.DeliveryState{
			Kind:           "pull_request",
			Status:         pipeline.DeliveryStatusFixing,
			Round:          2,
			ReviewOrigin:   pipeline.ReviewOriginExternal,
			Reason:         "corretor corrigindo feedback de review",
			WorktreeInUse:  true,
			WorktreeReason: "corretor corrigindo feedback de review",
			StartedAt:      now,
		},
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := pipeline.SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	if err := store.Put(state.TaskRecord{Source: "folder", ID: "task-report-fixing", Status: "paused", RunID: run.ID, Key: "folder:task-report-fixing"}); err != nil {
		t.Fatal(err)
	}
	built, err := Build(cfg, store, Options{})
	if err != nil {
		t.Fatal(err)
	}
	var task *Task
	for i := range built.Tasks {
		if built.Tasks[i].ID == "task-report-fixing" {
			task = &built.Tasks[i]
		}
	}
	if task == nil {
		t.Fatalf("task ausente: %+v", built.Tasks)
	}
	if task.DeliveryState == nil || task.DeliveryState.Status != pipeline.DeliveryStatusFixing ||
		task.DeliveryState.Owner != pipeline.DeliveryOwnerAIW || !task.DeliveryState.WorktreeInUse ||
		task.DeliveryState.Round != 2 || task.DeliveryState.ReviewOrigin != pipeline.ReviewOriginExternal {
		t.Fatalf("delivery_state = %+v", task.DeliveryState)
	}
	for _, alert := range built.Alerts {
		if alert.TaskID != "task-report-fixing" {
			continue
		}
		if alert.Kind == "paused" || strings.Contains(strings.ToLower(alert.Message), "pausada") ||
			strings.Contains(strings.ToLower(alert.Message), "aguardando humano") {
			t.Fatalf("alerta de estado ativo = %+v", alert)
		}
		if alert.Kind != "delivery_active" || !strings.Contains(alert.Message, "worktree") {
			t.Fatalf("alerta ativo = %+v", alert)
		}
	}
}

func TestReportDeliveryStateMatrix(t *testing.T) {
	cfg := testConfig(t)
	store, err := state.Open(cfg.StateDir())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	cases := []struct {
		name         string
		status       string
		mode         string
		wantStatus   string
		wantOwner    string
		wantWorktree bool
		reason       string
		pending      []string
		local        bool
	}{
		{name: "awaiting_review", status: pipeline.DeliveryStatusAwaitingReview, wantStatus: pipeline.DeliveryStatusAwaitingReview, wantOwner: pipeline.DeliveryOwnerReviewer, reason: "aguardando revisão do PR"},
		{name: "fixing", status: pipeline.DeliveryStatusFixing, wantStatus: pipeline.DeliveryStatusFixing, wantOwner: pipeline.DeliveryOwnerAIW, wantWorktree: true, reason: "corretor corrigindo feedback de review"},
		{name: "answering", status: pipeline.DeliveryStatusAnswering, wantStatus: pipeline.DeliveryStatusAnswering, wantOwner: pipeline.DeliveryOwnerAIW, wantWorktree: true, reason: "commit, push e respostas do review"},
		{name: "syncing", status: pipeline.DeliveryStatusSyncing, wantStatus: pipeline.DeliveryStatusSyncing, wantOwner: pipeline.DeliveryOwnerAIW, wantWorktree: true, reason: "sincronizando base e testando"},
		{name: "resolving_conflict", status: pipeline.DeliveryStatusResolvingConflict, wantStatus: pipeline.DeliveryStatusResolvingConflict, wantOwner: pipeline.DeliveryOwnerAIW, wantWorktree: true, reason: "resolvendo conflito com a base"},
		{name: "remediating", status: pipeline.DeliveryStatusRemediating, wantStatus: pipeline.DeliveryStatusRemediating, wantOwner: pipeline.DeliveryOwnerAIW, wantWorktree: true, reason: "corrigindo check verify"},
		{name: "merging", status: pipeline.DeliveryStatusMerging, wantStatus: pipeline.DeliveryStatusMerging, wantOwner: pipeline.DeliveryOwnerAIW, wantWorktree: true, reason: "concluindo merge do PR"},
		{name: "waiting_ci", status: pipeline.DeliveryStatusWaitingCI, wantStatus: pipeline.DeliveryStatusWaitingCI, wantOwner: pipeline.DeliveryOwnerCI, reason: "aguardando checks do PR"},
		{name: "auto_merge_enabled", status: pipeline.DeliveryStatusAutoMergeEnabled, wantStatus: pipeline.DeliveryStatusAutoMergeEnabled, wantOwner: pipeline.DeliveryOwnerCI, reason: "auto-merge armado; aguardando host/CI"},
		{name: "needs_decision", status: pipeline.DeliveryStatusNeedsDecision, wantStatus: pipeline.DeliveryStatusNeedsDecision, wantOwner: pipeline.DeliveryOwnerHuman, reason: "review externo retornou CONFLICT"},
		{name: "ready_to_merge", status: pipeline.DeliveryStatusReadyToMerge, wantStatus: pipeline.DeliveryStatusReadyToMerge, wantOwner: pipeline.DeliveryOwnerHuman, reason: "PR aprovado com CI verde; pronto para merge manual"},
		{name: "legacy_manual_review_pr", status: pipeline.DeliveryStatusManualReview, wantStatus: pipeline.DeliveryStatusAwaitingReview, wantOwner: pipeline.DeliveryOwnerReviewer, reason: "aguardando revisão do PR"},
		{name: "legacy_manual_review_pr_pending", status: pipeline.DeliveryStatusManualReview, wantStatus: pipeline.DeliveryStatusNeedsDecision, wantOwner: pipeline.DeliveryOwnerHuman, reason: "feedback externo aguardando decisão humana", pending: []string{"review:R1"}},
		{name: "legacy_pr_review_pr", status: pipeline.DeliveryStatusPRReview, wantStatus: pipeline.DeliveryStatusAwaitingReview, wantOwner: pipeline.DeliveryOwnerReviewer, reason: "aguardando revisão do PR"},
		{name: "legacy_pr_review_pr_pending", status: pipeline.DeliveryStatusPRReview, wantStatus: pipeline.DeliveryStatusNeedsDecision, wantOwner: pipeline.DeliveryOwnerHuman, reason: "feedback externo aguardando decisão humana", pending: []string{"review:R1"}},
		{name: "local_manual_review", status: pipeline.DeliveryStatusManualReview, mode: pipeline.DeliveryModeLocal, wantStatus: pipeline.DeliveryStatusManualReview, wantOwner: pipeline.DeliveryOwnerHuman, reason: "aguardando revisão local", local: true},
	}
	for _, tc := range cases {
		mode := tc.mode
		if mode == "" && !tc.local {
			mode = pipeline.DeliveryModePR
		}
		runID := "run-report-" + tc.name
		taskID := "task-report-" + tc.name
		run := &pipeline.RunState{
			ID:           runID,
			Task:         source.Task{Source: "folder", ExternalID: taskID, Title: tc.name},
			Source:       "folder",
			Status:       "paused",
			Stage:        "deliver",
			DeliveryMode: mode,
			PRURL:        "https://github.com/o/r/pull/1",
			Delivery: &pipeline.DeliveryState{
				Provider:       "github",
				Kind:           "pull_request",
				Status:         tc.status,
				Round:          2,
				ReviewOrigin:   pipeline.ReviewOriginExternal,
				Reason:         tc.reason,
				StartedAt:      now,
				WorktreeInUse:  tc.wantWorktree,
				WorktreeReason: "",
			},
			CreatedAt: now,
			UpdatedAt: now,
		}
		if tc.local {
			run.Delivery.Kind = "local"
			run.PRURL = ""
		}
		if tc.wantWorktree {
			run.Delivery.WorktreeReason = tc.reason
		}
		if len(tc.pending) > 0 {
			run.ExternalReview = &pipeline.ExternalReviewState{Rounds: 1, PendingDecision: tc.pending}
		}
		if err := pipeline.SaveRun(cfg, run); err != nil {
			t.Fatal(err)
		}
		if err := store.Put(state.TaskRecord{
			Source: "folder", ID: taskID, Status: "paused", RunID: runID,
			Key: "folder:" + cfg.Root + ":" + taskID, Title: tc.name,
		}); err != nil {
			t.Fatal(err)
		}
	}

	built, err := Build(cfg, store, Options{})
	if err != nil {
		t.Fatal(err)
	}
	tasks := map[string]Task{}
	for _, task := range built.Tasks {
		tasks[task.ID] = task
	}
	alertsByTask := map[string][]Alert{}
	for _, alert := range built.Alerts {
		alertsByTask[alert.TaskID] = append(alertsByTask[alert.TaskID], alert)
	}
	for _, tc := range cases {
		runID := "run-report-" + tc.name
		taskID := "task-report-" + tc.name
		_ = runID
		task, ok := tasks[taskID]
		if !ok {
			t.Fatalf("%s: task ausente do report", tc.name)
		}
		ds := task.DeliveryState
		if ds == nil {
			t.Fatalf("%s: delivery_state ausente", tc.name)
		}
		if task.Delivery != tc.wantStatus {
			t.Fatalf("%s: delivery plano = %q, esperado %q", tc.name, task.Delivery, tc.wantStatus)
		}
		if ds.Status != tc.wantStatus || ds.Owner != tc.wantOwner {
			t.Fatalf("%s: status/owner = %+v; esperado %s/%s", tc.name, ds, tc.wantStatus, tc.wantOwner)
		}
		if ds.WorktreeInUse != tc.wantWorktree {
			t.Fatalf("%s: worktree_in_use = %v, esperado %v", tc.name, ds.WorktreeInUse, tc.wantWorktree)
		}
		if !ds.StartedAt.Equal(now) || ds.Round != 2 || ds.ReviewOrigin != pipeline.ReviewOriginExternal {
			t.Fatalf("%s: metadados = %+v", tc.name, ds)
		}
		if tc.reason != "" && ds.Reason == "" {
			t.Fatalf("%s: reason vazio: %+v", tc.name, ds)
		}
		if tc.wantOwner == pipeline.DeliveryOwnerHuman && tc.wantStatus == pipeline.DeliveryStatusNeedsDecision && ds.Reason == "" {
			t.Fatalf("%s: needs_decision sem motivo: %+v", tc.name, ds)
		}
		if tc.wantStatus == pipeline.DeliveryStatusReadyToMerge && !strings.Contains(strings.ToLower(ds.Reason), "merge") {
			t.Fatalf("%s: ready_to_merge sem motivo de pronto: %+v", tc.name, ds)
		}
		if tc.wantWorktree {
			if ds.WorktreeReason == "" || ds.Reason == "" {
				t.Fatalf("%s: motivo ativo vazio: %+v", tc.name, ds)
			}
			lower := strings.ToLower(ds.Reason + " " + ds.WorktreeReason)
			if strings.Contains(lower, "pausada") || strings.Contains(lower, "aguardando humano") {
				t.Fatalf("%s: motivo genérico: %+v", tc.name, ds)
			}
			foundActive := false
			for _, alert := range alertsByTask[taskID] {
				if alert.Kind == "paused" || strings.Contains(strings.ToLower(alert.Message), "pausada") ||
					strings.Contains(strings.ToLower(alert.Message), "aguardando humano") {
					t.Fatalf("%s: alerta genérico para ativo: %+v", tc.name, alert)
				}
				if alert.Kind == "delivery_active" {
					foundActive = true
				}
			}
			if !foundActive {
				t.Fatalf("%s: alerta delivery_active ausente: %+v", tc.name, alertsByTask[taskID])
			}
		} else {
			if ds.WorktreeReason != "" {
				t.Fatalf("%s: worktree_reason deveria ser limpo: %+v", tc.name, ds)
			}
		}
	}

	// Serialização JSON/YAML de delivery_state em estado não ativo: sem
	// worktree_in_use/worktree_reason e com motivo preservado.
	data, err := json.Marshal(built)
	if err != nil {
		t.Fatal(err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatal(err)
	}
	var rawTasks []any
	for _, item := range decoded["tasks"].([]any) {
		task := item.(map[string]any)
		if task["id"] == "task-report-awaiting_review" {
			rawTasks = append(rawTasks, task)
		}
	}
	if len(rawTasks) != 1 {
		t.Fatalf("task awaiting_review ausente no JSON: %s", data)
	}
	rawState := rawTasks[0].(map[string]any)["delivery_state"].(map[string]any)
	if _, exists := rawState["worktree_in_use"]; exists {
		t.Fatalf("JSON de estado não ativo não deveria ter worktree_in_use: %+v", rawState)
	}
	if _, exists := rawState["worktree_reason"]; exists {
		t.Fatalf("JSON de estado não ativo não deveria ter worktree_reason: %+v", rawState)
	}
	if rawState["reason"] == "" || rawState["owner"] != pipeline.DeliveryOwnerReviewer {
		t.Fatalf("JSON delivery_state = %+v", rawState)
	}
	yamlData, err := yaml.Marshal(built)
	if err != nil {
		t.Fatal(err)
	}
	var yamlDecoded map[string]any
	if err := yaml.Unmarshal(yamlData, &yamlDecoded); err != nil {
		t.Fatal(err)
	}
	foundYAML := false
	for _, item := range yamlDecoded["tasks"].([]any) {
		task := item.(map[string]any)
		if task["id"] != "task-report-awaiting_review" {
			continue
		}
		foundYAML = true
		stateMap := task["delivery_state"].(map[string]any)
		if _, exists := stateMap["worktree_in_use"]; exists {
			t.Fatalf("YAML de estado não ativo não deveria ter worktree_in_use: %+v", stateMap)
		}
		if _, exists := stateMap["worktree_reason"]; exists {
			t.Fatalf("YAML de estado não ativo não deveria ter worktree_reason: %+v", stateMap)
		}
		if stateMap["reason"] == "" {
			t.Fatalf("YAML delivery_state sem motivo: %+v", stateMap)
		}
	}
	if !foundYAML {
		t.Fatal("task awaiting_review ausente no YAML")
	}
}
