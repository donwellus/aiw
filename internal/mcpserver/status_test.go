package mcpserver

import (
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/pipeline"
	"github.com/donwellus/aiw/internal/source"
	"github.com/donwellus/aiw/internal/state"
)

func activeTaskByID(t *testing.T, result map[string]any, id string) map[string]any {
	t.Helper()
	active, ok := result["active"].([]any)
	if !ok {
		t.Fatalf("active = %+v", result["active"])
	}
	for _, item := range active {
		entry, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if entry["id"] == id {
			return entry
		}
	}
	return nil
}

func TestStatusActiveIncludesFailedAndBlocked(t *testing.T) {
	server, cfg, store := newTestServer(t)
	if err := pipeline.SaveRun(cfg, &pipeline.RunState{
		ID:     "run-failed",
		Status: "failed",
		Stage:  "implement",
		Error:  "falha simulada",
		Task:   source.Task{Source: "folder", ExternalID: "task-failed", Title: "Falhou"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.Put(state.TaskRecord{Source: "folder", ID: "task-failed", Status: "failed", RunID: "run-failed", Title: "Falhou"}); err != nil {
		t.Fatal(err)
	}
	if err := store.Put(state.TaskRecord{Source: "folder", ID: "task-blocked", Status: "blocked", DependsOn: []string{"task-failed"}, Title: "Bloqueada"}); err != nil {
		t.Fatal(err)
	}

	result := callToolResponse(t, server, "status", "{}")

	failed := activeTaskByID(t, result, "task-failed")
	if failed == nil {
		t.Fatalf("failed ausente de status.active: %+v", result["active"])
	}
	for key, want := range map[string]string{
		"status": "failed",
		"stage":  "implement",
		"error":  "falha simulada",
		"run_id": "run-failed",
	} {
		if got, _ := failed[key].(string); got != want {
			t.Fatalf("failed[%s] = %q, esperado %q (item=%+v)", key, got, want, failed)
		}
	}

	blocked := activeTaskByID(t, result, "task-blocked")
	if blocked == nil {
		t.Fatalf("blocked ausente de status.active: %+v", result["active"])
	}
	if got, _ := blocked["status"].(string); got != "blocked" {
		t.Fatalf("blocked.status = %q, esperado %q", got, "blocked")
	}
}

func TestStatusActiveFailedDisappearsAfterTerminal(t *testing.T) {
	cases := []struct {
		name   string
		status string
	}{
		{name: "succeeded", status: "succeeded"},
		{name: "canceled", status: "canceled"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server, _, store := newTestServer(t)
			if err := store.Put(state.TaskRecord{Source: "folder", ID: "task-failed-2", Status: "failed", Title: "Falhou"}); err != nil {
				t.Fatal(err)
			}
			result := callToolResponse(t, server, "status", "{}")
			if activeTaskByID(t, result, "task-failed-2") == nil {
				t.Fatalf("failed ausente de status.active: %+v", result["active"])
			}

			if err := store.Put(state.TaskRecord{Source: "folder", ID: "task-failed-2", Status: tc.status, Title: "Falhou"}); err != nil {
				t.Fatal(err)
			}
			result = callToolResponse(t, server, "status", "{}")
			if activeTaskByID(t, result, "task-failed-2") != nil {
				t.Fatalf("%s ainda aparece em status.active: %+v", tc.status, result["active"])
			}
		})
	}
}

func TestStatusDeliveryNextPollAt(t *testing.T) {
	for _, deliveryStatus := range []string{pipeline.DeliveryStatusPRReview, pipeline.DeliveryStatusManualReview} {
		t.Run(deliveryStatus, func(t *testing.T) {
			server, cfg, store := newTestServer(t)
			next := time.Date(2026, 12, 8, 16, 30, 0, 0, time.UTC)
			taskID := "task-poll-" + deliveryStatus
			run := &pipeline.RunState{
				ID:           "run-poll-" + deliveryStatus,
				Task:         source.Task{Source: "folder", ExternalID: taskID, Title: "Poll"},
				Source:       "folder",
				Status:       "paused",
				Stage:        "deliver",
				DeliveryMode: pipeline.DeliveryModePR,
				PRURL:        "https://github.com/owner/repo/pull/1",
				Delivery:     &pipeline.DeliveryState{Status: deliveryStatus, NextPollAt: next},
			}
			if err := pipeline.SaveRun(cfg, run); err != nil {
				t.Fatal(err)
			}
			if err := store.Put(state.TaskRecord{Source: "folder", ID: taskID, Status: "paused", RunID: run.ID}); err != nil {
				t.Fatal(err)
			}

			status := callToolResponse(t, server, "status", "{}")
			item := activeTaskByID(t, status, taskID)
			if item == nil {
				t.Fatalf("%s ausente de status.active: %+v", taskID, status["active"])
			}
			if got, _ := item["delivery_next_poll_at"].(string); got != "2026-12-08T16:30:00Z" {
				t.Fatalf("status delivery_next_poll_at = %q", got)
			}
			if got, _ := item["delivery"].(string); got != pipeline.DeliveryStatusAwaitingReview {
				t.Fatalf("status delivery = %q, esperado awaiting_review", got)
			}
			if ds, _ := item["delivery_state"].(map[string]any); ds == nil || ds["status"] != pipeline.DeliveryStatusAwaitingReview {
				t.Fatalf("status delivery_state = %+v", item["delivery_state"])
			}

			situation := callToolResponse(t, server, "situation", "{}")
			paused := situation["paused"].([]any)
			for _, raw := range paused {
				entry := raw.(map[string]any)
				if entry["id"] != taskID {
					continue
				}
				if got, _ := entry["delivery_next_poll_at"].(string); got != "2026-12-08T16:30:00Z" {
					t.Fatalf("situation delivery_next_poll_at = %q", got)
				}
				if got, _ := entry["delivery"].(string); got != pipeline.DeliveryStatusAwaitingReview {
					t.Fatalf("situation delivery = %q, esperado awaiting_review", got)
				}
				if ds, _ := entry["delivery_state"].(map[string]any); ds == nil || ds["status"] != pipeline.DeliveryStatusAwaitingReview {
					t.Fatalf("situation delivery_state = %+v", entry["delivery_state"])
				}
				return
			}
			t.Fatalf("%s ausente de situation.paused: %+v", taskID, paused)
		})
	}
}
