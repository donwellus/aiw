package control

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/pipeline"
	"github.com/donwellus/aiw/internal/source"
	"github.com/donwellus/aiw/internal/state"
)

func newOrphanRecoveryFixture(t *testing.T, status string) (*config.Config, *state.Store, *OperationStore, *pipeline.RunState, string) {
	t.Helper()
	root := t.TempDir()
	cfg := &config.Config{
		Root: root,
		Defaults: config.Defaults{
			ClaimTTL: config.Duration(time.Hour),
		},
		Delivery: config.DeliveryConfig{Merge: "manual"},
	}
	worktreeDir := filepath.Join(root, "wt")
	if err := os.MkdirAll(worktreeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	dirtyPath := filepath.Join(worktreeDir, "uncommitted.txt")
	if err := os.WriteFile(dirtyPath, []byte("trabalho em andamento\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	run := &pipeline.RunState{
		ID:               "run-orphan",
		Task:             source.Task{Source: "folder", ExternalID: "task-orphan"},
		Source:           "folder",
		Ref:              source.Ref{Source: "folder", ID: "task-orphan"},
		Repo:             root,
		Worktree:         worktreeDir,
		Branch:           "aiw/run-orphan",
		Status:           "paused",
		Stage:            "deliver",
		DeliveryMode:     pipeline.DeliveryModePR,
		PRURL:            "https://github.com/owner/repo/pull/1",
		CodebaseRemote:   "origin",
		CodebaseProvider: "github",
		Delivery: &pipeline.DeliveryState{
			Provider:       "github",
			Kind:           "pull_request",
			URL:            "https://github.com/owner/repo/pull/1",
			Branch:         "aiw/run-orphan",
			Status:         status,
			Round:          1,
			ReviewOrigin:   pipeline.ReviewOriginExternal,
			Reason:         "trabalho ativo",
			WorktreeInUse:  true,
			WorktreeReason: "trabalho ativo",
		},
		ExternalReview: &pipeline.ExternalReviewState{
			Rounds:          1,
			PendingDecision: []string{"review:R1"},
			Processed:       []string{"review:old"},
		},
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := pipeline.SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	store, err := state.Open(cfg.StateDir())
	if err != nil {
		t.Fatal(err)
	}
	ops, err := OpenOperationStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return cfg, store, ops, run, dirtyPath
}

func TestRecoverOrphanActiveDeliveryStatePreservesWorktree(t *testing.T) {
	cfg, store, ops, run, dirtyPath := newOrphanRecoveryFixture(t, pipeline.DeliveryStatusFixing)
	count, err := RecoverOrphanActiveDeliveryStates(context.Background(), cfg, store, ops, time.Now().UTC())
	if err != nil {
		t.Fatalf("recover: %v", err)
	}
	if count != 1 {
		t.Fatalf("count = %d, esperado 1", count)
	}
	loaded, err := pipeline.LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Status != "paused" {
		t.Fatalf("run.Status = %s, esperado paused", loaded.Status)
	}
	if loaded.Delivery.Status != pipeline.DeliveryStatusAwaitingReview || loaded.Delivery.WorktreeInUse || loaded.Delivery.WorktreeReason != "" {
		t.Fatalf("delivery = %+v", loaded.Delivery)
	}
	if !strings.Contains(loaded.Delivery.Reason, "recuperada após interrupção do estado fixing") {
		t.Fatalf("reason = %q", loaded.Delivery.Reason)
	}
	if loaded.ExternalReview == nil || !sameStrings(loaded.ExternalReview.PendingDecision, []string{"review:R1"}) ||
		!sameStrings(loaded.ExternalReview.Processed, []string{"review:old"}) || loaded.ExternalReview.Rounds != 1 {
		t.Fatalf("external review alterado: %+v", loaded.ExternalReview)
	}
	data, err := os.ReadFile(dirtyPath)
	if err != nil || string(data) != "trabalho em andamento\n" {
		t.Fatalf("worktree sujo alterado: %q err=%v", string(data), err)
	}
	events := readEventsRaw(t, filepath.Join(cfg.RunsDir(), run.ID, "events.jsonl"))
	var recovery, ended, started bool
	for _, ev := range events {
		switch ev["name"] {
		case "delivery.recovery.interrupted":
			recovery = true
		case "delivery.state.ended":
			if ev["status"] == pipeline.DeliveryStatusFixing {
				ended = true
			}
		case "delivery.state.started":
			if ev["status"] == pipeline.DeliveryStatusAwaitingReview {
				started = true
			}
		}
	}
	if !recovery || !ended || !started {
		t.Fatalf("eventos ausentes: recovery=%v ended=%v started=%v events=%+v", recovery, ended, started, events)
	}
}

func TestRecoverOrphanDelegatedRestoresAwaitingReview(t *testing.T) {
	cfg, store, ops, run, _ := newOrphanRecoveryFixture(t, pipeline.DeliveryStatusAnswering)
	cfg.Delivery.Merge = "delegated"
	if _, err := RecoverOrphanActiveDeliveryStates(context.Background(), cfg, store, ops, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	loaded, err := pipeline.LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Delivery.Status != pipeline.DeliveryStatusAwaitingReview || loaded.Delivery.WorktreeInUse || loaded.Delivery.WorktreeReason != "" {
		t.Fatalf("delivery = %+v", loaded.Delivery)
	}
	events := readEventsRaw(t, filepath.Join(cfg.RunsDir(), run.ID, "events.jsonl"))
	found := false
	for _, ev := range events {
		if ev["name"] == "delivery.recovery.interrupted" {
			if ev["status"] != pipeline.DeliveryStatusAwaitingReview {
				t.Fatalf("evento recovery = %+v", ev)
			}
			found = true
		}
	}
	if !found {
		t.Fatalf("delivery.recovery.interrupted ausente: %+v", events)
	}
}

func TestRecoverOrphanSkipsLiveOperation(t *testing.T) {
	cfg, store, ops, run, _ := newOrphanRecoveryFixture(t, pipeline.DeliveryStatusFixing)
	if _, err := ops.Enqueue(ActionResume, run.ID, nil); err != nil {
		t.Fatal(err)
	}
	claimed, err := ops.ClaimNext()
	if err != nil || claimed == nil {
		t.Fatalf("claim: %+v %v", claimed, err)
	}
	count, err := RecoverOrphanActiveDeliveryStates(context.Background(), cfg, store, ops, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("count = %d; operação viva não deveria ser recuperada", count)
	}
	loaded, err := pipeline.LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Delivery.Status != pipeline.DeliveryStatusFixing || !loaded.Delivery.WorktreeInUse {
		t.Fatalf("estado ativo com operação viva foi alterado: %+v", loaded.Delivery)
	}
	if err := ops.Finish(claimed.ID, StatusSucceeded, nil, ""); err != nil {
		t.Fatal(err)
	}
}

func TestRecoverOrphanFailsDeadRunningOperationAndLease(t *testing.T) {
	cfg, store, ops, run, _ := newOrphanRecoveryFixture(t, pipeline.DeliveryStatusFixing)
	if _, err := ops.Enqueue(ActionResume, run.ID, nil); err != nil {
		t.Fatal(err)
	}
	claimed, err := ops.ClaimNext()
	if err != nil || claimed == nil {
		t.Fatalf("claim: %+v %v", claimed, err)
	}
	leasePath, err := ops.leases.path(run.ID)
	if err != nil {
		t.Fatal(err)
	}
	dead := leaseMetadata{RunID: run.ID, PID: 999999, StartedAt: time.Now().UTC()}
	data, _ := json.Marshal(dead)
	if err := os.WriteFile(leasePath, data, 0o644); err != nil {
		t.Fatal(err)
	}
	count, err := RecoverOrphanActiveDeliveryStates(context.Background(), cfg, store, ops, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("count = %d, esperado 1", count)
	}
	op, err := ops.Get(claimed.ID)
	if err != nil {
		t.Fatal(err)
	}
	if op.Status != StatusFailed || !strings.Contains(op.Error, "interrompida") {
		t.Fatalf("operação órfã = %+v", op)
	}
	loaded, err := pipeline.LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Delivery.Status != pipeline.DeliveryStatusAwaitingReview {
		t.Fatalf("delivery = %+v", loaded.Delivery)
	}
}

func sameStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func readEventsRaw(t *testing.T, path string) []map[string]any {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var events []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var ev map[string]any
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			t.Fatal(err)
		}
		events = append(events, ev)
	}
	return events
}
