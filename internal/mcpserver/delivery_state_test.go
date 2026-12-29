package mcpserver

import (
	"strings"
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/pipeline"
	"github.com/donwellus/aiw/internal/source"
	"github.com/donwellus/aiw/internal/state"
)

func TestDeliveryStateExposedAcrossSurfaces(t *testing.T) {
	server, cfg, store := newTestServer(t)
	run := &pipeline.RunState{
		ID:           "run-delivery-active",
		Task:         source.Task{Source: "folder", ExternalID: "task-delivery-active", Title: "Ativa"},
		Source:       "folder",
		Status:       "paused",
		Stage:        "deliver",
		DeliveryMode: pipeline.DeliveryModePR,
		PRURL:        "https://github.com/o/r/pull/1",
		Delivery: &pipeline.DeliveryState{
			Provider:       "github",
			Kind:           "pull_request",
			Status:         pipeline.DeliveryStatusFixing,
			Round:          3,
			ReviewOrigin:   pipeline.ReviewOriginExternal,
			Reason:         "corretor corrigindo feedback de review",
			WorktreeInUse:  true,
			WorktreeReason: "corretor corrigindo feedback de review",
			StartedAt:      time.Now().UTC(),
		},
		CreatedAt: time.Now().UTC(),
		UpdatedAt: time.Now().UTC(),
	}
	if err := pipeline.SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	if err := store.Put(state.TaskRecord{Source: "folder", ID: "task-delivery-active", Status: "paused", RunID: run.ID, Title: "Ativa"}); err != nil {
		t.Fatal(err)
	}

	check := func(label string, entry map[string]any) {
		t.Helper()
		ds, ok := entry["delivery_state"].(map[string]any)
		if !ok {
			t.Fatalf("%s sem delivery_state: %+v", label, entry)
		}
		if ds["status"] != pipeline.DeliveryStatusFixing || ds["owner"] != pipeline.DeliveryOwnerAIW ||
			ds["worktree_in_use"] != true || ds["worktree_reason"] == "" {
			t.Fatalf("%s delivery_state = %+v", label, ds)
		}
	}

	shown := callToolResponse(t, server, "run_show", `{"run_id":"run-delivery-active"}`)
	check("run_show", shown)

	runs := callToolResponse(t, server, "runs", `{"all":true}`)
	foundRun := false
	for _, raw := range runs["runs"].([]any) {
		item := raw.(map[string]any)
		if item["run_id"] == run.ID {
			foundRun = true
			check("runs", item)
		}
	}
	if !foundRun {
		t.Fatalf("run ausente de runs: %+v", runs)
	}

	status := callToolResponse(t, server, "status", `{}`)
	foundStatus := false
	for _, raw := range status["active"].([]any) {
		item := raw.(map[string]any)
		if item["id"] == "task-delivery-active" {
			foundStatus = true
			check("status", item)
		}
	}
	if !foundStatus {
		t.Fatalf("task ausente de status.active: %+v", status["active"])
	}

	situation := callToolResponse(t, server, "situation", `{}`)
	foundSituation := false
	for _, raw := range situation["paused"].([]any) {
		item := raw.(map[string]any)
		if item["id"] == "task-delivery-active" {
			foundSituation = true
			check("situation", item)
			reason, _ := item["reason"].(string)
			if strings.Contains(strings.ToLower(reason), "pausada") || strings.Contains(strings.ToLower(reason), "aguardando humano") {
				t.Fatalf("situation reason genérico: %q", reason)
			}
			if reason == "" {
				t.Fatalf("situation sem motivo ativo: %+v", item)
			}
		}
	}
	if !foundSituation {
		t.Fatalf("task ausente de situation.paused: %+v", situation["paused"])
	}

	report := callToolResponse(t, server, "report", `{}`)
	foundReport := false
	for _, raw := range report["tasks"].([]any) {
		item := raw.(map[string]any)
		if item["id"] == "task-delivery-active" {
			foundReport = true
			check("report", item)
		}
	}
	if !foundReport {
		t.Fatalf("task ausente de report: %+v", report)
	}
}

func TestDeliveryStateAcrossAllStatesAndSurfaces(t *testing.T) {
	server, cfg, store := newTestServer(t)
	now := time.Now().UTC()
	cases := []struct {
		name         string
		status       string
		deliveryMode string
		prURL        string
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
		{name: "waiting_ci", status: pipeline.DeliveryStatusWaitingCI, wantStatus: pipeline.DeliveryStatusWaitingCI, wantOwner: pipeline.DeliveryOwnerCI, reason: "aguardando checks do PR"},
		{name: "remediating", status: pipeline.DeliveryStatusRemediating, wantStatus: pipeline.DeliveryStatusRemediating, wantOwner: pipeline.DeliveryOwnerAIW, wantWorktree: true, reason: "corrigindo check verify"},
		{name: "syncing", status: pipeline.DeliveryStatusSyncing, wantStatus: pipeline.DeliveryStatusSyncing, wantOwner: pipeline.DeliveryOwnerAIW, wantWorktree: true, reason: "sincronizando base e testando"},
		{name: "resolving_conflict", status: pipeline.DeliveryStatusResolvingConflict, wantStatus: pipeline.DeliveryStatusResolvingConflict, wantOwner: pipeline.DeliveryOwnerAIW, wantWorktree: true, reason: "resolvendo conflito com a base"},
		{name: "merging", status: pipeline.DeliveryStatusMerging, wantStatus: pipeline.DeliveryStatusMerging, wantOwner: pipeline.DeliveryOwnerAIW, wantWorktree: true, reason: "concluindo merge do PR"},
		{name: "needs_decision", status: pipeline.DeliveryStatusNeedsDecision, wantStatus: pipeline.DeliveryStatusNeedsDecision, wantOwner: pipeline.DeliveryOwnerHuman, reason: "review externo retornou CONFLICT"},
		{name: "ready_to_merge", status: pipeline.DeliveryStatusReadyToMerge, wantStatus: pipeline.DeliveryStatusReadyToMerge, wantOwner: pipeline.DeliveryOwnerHuman, reason: "PR aprovado com CI verde; pronto para merge manual"},
		{name: "auto_merge_enabled", status: pipeline.DeliveryStatusAutoMergeEnabled, deliveryMode: pipeline.DeliveryModePR, prURL: "https://github.com/o/r/pull/1", wantStatus: pipeline.DeliveryStatusAutoMergeEnabled, wantOwner: pipeline.DeliveryOwnerCI, reason: "auto-merge armado; aguardando host/CI"},
		{name: "legacy_manual_review_pr", status: pipeline.DeliveryStatusManualReview, wantStatus: pipeline.DeliveryStatusAwaitingReview, wantOwner: pipeline.DeliveryOwnerReviewer, reason: "aguardando revisão do PR"},
		{name: "legacy_manual_review_pr_pending", status: pipeline.DeliveryStatusManualReview, wantStatus: pipeline.DeliveryStatusNeedsDecision, wantOwner: pipeline.DeliveryOwnerHuman, reason: "feedback externo aguardando decisão humana", pending: []string{"review:R1"}},
		{name: "legacy_pr_review_pr", status: pipeline.DeliveryStatusPRReview, wantStatus: pipeline.DeliveryStatusAwaitingReview, wantOwner: pipeline.DeliveryOwnerReviewer, reason: "aguardando revisão do PR"},
		{name: "legacy_pr_review_pr_pending", status: pipeline.DeliveryStatusPRReview, wantStatus: pipeline.DeliveryStatusNeedsDecision, wantOwner: pipeline.DeliveryOwnerHuman, reason: "feedback externo aguardando decisão humana", pending: []string{"review:R1"}},
		{name: "local_manual_review", status: pipeline.DeliveryStatusManualReview, deliveryMode: pipeline.DeliveryModeLocal, wantStatus: pipeline.DeliveryStatusManualReview, wantOwner: pipeline.DeliveryOwnerHuman, reason: "aguardando revisão local", local: true},
	}
	for _, tc := range cases {
		mode := tc.deliveryMode
		prURL := tc.prURL
		if mode == "" && !tc.local {
			mode = pipeline.DeliveryModePR
		}
		if prURL == "" && !tc.local {
			prURL = "https://github.com/o/r/pull/1"
		}
		run := &pipeline.RunState{
			ID:           "run-state-" + tc.name,
			Task:         source.Task{Source: "folder", ExternalID: "task-state-" + tc.name, Title: "Estado " + tc.name},
			Source:       "folder",
			Status:       "paused",
			Stage:        "deliver",
			DeliveryMode: mode,
			PRURL:        prURL,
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
			Source: "folder", ID: run.Task.ExternalID, Status: "paused", RunID: run.ID,
			Title: run.Task.Title, Key: "folder:" + cfg.Root + ":" + run.Task.ExternalID,
		}); err != nil {
			t.Fatal(err)
		}
	}

	checkEntry := func(label string, tc struct {
		name         string
		status       string
		deliveryMode string
		prURL        string
		wantStatus   string
		wantOwner    string
		wantWorktree bool
		reason       string
		pending      []string
		local        bool
	}, entry map[string]any) {
		t.Helper()
		ds, ok := entry["delivery_state"].(map[string]any)
		if !ok {
			t.Fatalf("%s/%s sem delivery_state: %+v", tc.name, label, entry)
		}
		if ds["status"] != tc.wantStatus || ds["owner"] != tc.wantOwner {
			t.Fatalf("%s/%s status/owner = %+v; esperado %s/%s", tc.name, label, ds, tc.wantStatus, tc.wantOwner)
		}
		if label == "run_show" {
			runObj, ok := entry["run"].(map[string]any)
			if !ok {
				t.Fatalf("%s/%s sem run: %+v", tc.name, label, entry)
			}
			deliveryObj, ok := runObj["delivery"].(map[string]any)
			if !ok {
				t.Fatalf("%s/%s sem run.delivery: %+v", tc.name, label, runObj)
			}
			if deliveryObj["status"] != tc.wantStatus {
				t.Fatalf("%s/%s run.delivery.status = %v; esperado %s", tc.name, label, deliveryObj["status"], tc.wantStatus)
			}
		} else if flat, ok := entry["delivery"].(string); ok {
			if flat != tc.wantStatus {
				t.Fatalf("%s/%s delivery = %q; esperado %q", tc.name, label, flat, tc.wantStatus)
			}
		}
		worktree, _ := ds["worktree_in_use"].(bool)
		if worktree != tc.wantWorktree {
			t.Fatalf("%s/%s worktree_in_use = %v, esperado %v (%+v)", tc.name, label, worktree, tc.wantWorktree, ds)
		}
		reason, _ := ds["reason"].(string)
		worktreeReason, _ := ds["worktree_reason"].(string)
		if tc.wantWorktree && (strings.TrimSpace(reason) == "" || strings.TrimSpace(worktreeReason) == "") {
			t.Fatalf("%s/%s motivo vazio: %+v", tc.name, label, ds)
		}
		if tc.wantOwner == pipeline.DeliveryOwnerHuman && tc.wantStatus == pipeline.DeliveryStatusNeedsDecision && strings.TrimSpace(reason) == "" {
			t.Fatalf("%s/%s needs_decision sem motivo: %+v", tc.name, label, ds)
		}
		if tc.wantStatus == pipeline.DeliveryStatusReadyToMerge && !strings.Contains(strings.ToLower(reason), "merge") {
			t.Fatalf("%s/%s ready_to_merge sem motivo de pronto: %+v", tc.name, label, ds)
		}
		lower := strings.ToLower(reason + " " + worktreeReason)
		if tc.wantWorktree && (strings.Contains(lower, "pausada") || strings.Contains(lower, "aguardando humano")) {
			t.Fatalf("%s/%s motivo genérico para estado ativo: %+v", tc.name, label, ds)
		}
		if label == "situation" {
			if r, _ := entry["reason"].(string); strings.TrimSpace(r) == "" ||
				(tc.wantWorktree && (strings.Contains(strings.ToLower(r), "pausada") || strings.Contains(strings.ToLower(r), "aguardando humano"))) {
				t.Fatalf("%s/situation reason inválido: %q (%+v)", tc.name, r, entry)
			}
		}
	}

	for _, tc := range cases {
		runID := "run-state-" + tc.name
		taskID := "task-state-" + tc.name
		shown := callToolResponse(t, server, "run_show", `{"run_id":"`+runID+`"}`)
		checkEntry("run_show", tc, shown)

		runs := callToolResponse(t, server, "runs", `{"all":true}`)
		foundRuns := false
		for _, raw := range runs["runs"].([]any) {
			item := raw.(map[string]any)
			if item["run_id"] == runID {
				foundRuns = true
				checkEntry("runs", tc, item)
			}
		}
		if !foundRuns {
			t.Fatalf("%s ausente de runs", tc.name)
		}

		status := callToolResponse(t, server, "status", `{}`)
		foundStatus := false
		for _, raw := range status["active"].([]any) {
			item := raw.(map[string]any)
			if item["id"] == taskID {
				foundStatus = true
				checkEntry("status", tc, item)
			}
		}
		if !foundStatus {
			t.Fatalf("%s ausente de status.active", tc.name)
		}

		situation := callToolResponse(t, server, "situation", `{}`)
		foundSituation := false
		for _, raw := range situation["paused"].([]any) {
			item := raw.(map[string]any)
			if item["id"] == taskID {
				foundSituation = true
				checkEntry("situation", tc, item)
			}
		}
		if !foundSituation {
			t.Fatalf("%s ausente de situation.paused", tc.name)
		}

		report := callToolResponse(t, server, "report", `{}`)
		foundReport := false
		for _, raw := range report["tasks"].([]any) {
			item := raw.(map[string]any)
			if item["id"] == taskID {
				foundReport = true
				checkEntry("report", tc, item)
			}
		}
		if !foundReport {
			t.Fatalf("%s ausente de report", tc.name)
		}
	}
}
