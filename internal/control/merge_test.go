package control

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/donwellus/aiw/internal/pipeline"
)

func installControlFakeGHMerge(t *testing.T, status, autoMerge string) string {
	t.Helper()
	dir := t.TempDir()
	logPath := filepath.Join(dir, "gh.log")
	script := fmt.Sprintf(`#!/bin/sh
echo "$*" >> %q
case "$*" in
  *autoMergeRequest*) echo '{"autoMergeRequest":%s}' ;;
  pr\ view*) echo '%s' ;;
  pr\ merge*--auto*) exit 0 ;;
  pr\ merge*) exit 0 ;;
  *) echo '{}' ;;
esac
`, logPath, autoMerge, status)
	if err := os.WriteFile(filepath.Join(dir, "gh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return logPath
}

func resultDeliveryState(t *testing.T, result map[string]any) *pipeline.DeliveryStateView {
	t.Helper()
	switch ds := result["delivery_state"].(type) {
	case *pipeline.DeliveryStateView:
		if ds == nil {
			t.Fatalf("delivery_state nulo: %+v", result)
		}
		return ds
	case map[string]any:
		if ds == nil {
			t.Fatalf("delivery_state nulo: %+v", result)
		}
		return &pipeline.DeliveryStateView{
			Status:         stringValue(ds["status"]),
			Owner:          stringValue(ds["owner"]),
			WorktreeInUse:  boolValue(ds["worktree_in_use"]),
			WorktreeReason: stringValue(ds["worktree_reason"]),
			Reason:         stringValue(ds["reason"]),
		}
	default:
		t.Fatalf("delivery_state ausente/inválido: %+v", result)
		return nil
	}
}

func stringValue(v any) string {
	s, _ := v.(string)
	return s
}

func boolValue(v any) bool {
	b, _ := v.(bool)
	return b
}

func (f *controlDeliveryFixture) seedMergePRRun(t *testing.T, runID string) *pipeline.RunState {
	t.Helper()
	run := f.seedPausedRun(t, runID, pipeline.DeliveryModePR, true)
	run.PRURL = "https://github.com/owner/repo/pull/41"
	run.Delivery = &pipeline.DeliveryState{
		Provider: "github",
		Kind:     "pull_request",
		URL:      run.PRURL,
		Branch:   "aiw/run-control",
		Status:   pipeline.DeliveryStatusOpen,
	}
	if err := pipeline.SaveRun(f.cfg, run); err != nil {
		t.Fatal(err)
	}
	return run
}

func TestControlMergeDelegatedKeepsStorePaused(t *testing.T) {
	f := newControlDeliveryFixture(t, pipeline.DeliveryModePR, "delegated")
	logPath := installControlFakeGHMerge(t, `{"state":"OPEN","mergeable":"MERGEABLE","reviewDecision":"APPROVED"}`, "null")
	run := f.seedMergePRRun(t, "run-control-delegated-arm")

	result, err := f.executeAction(t, ActionMerge, run.ID, nil)
	if err != nil {
		t.Fatalf("merge: %v", err)
	}
	if merged, _ := result["merged"].(bool); merged {
		t.Fatalf("result merged = %+v", result)
	}
	if enabled, _ := result["auto_merge_enabled"].(bool); !enabled {
		t.Fatalf("result auto_merge_enabled = %+v", result)
	}
	if completed, _ := result["completed"].(bool); completed {
		t.Fatalf("result completed = %+v", result)
	}
	if status, _ := result["delivery_status"].(string); status != pipeline.DeliveryStatusAutoMergeEnabled {
		t.Fatalf("delivery_status = %q", status)
	}
	ds := resultDeliveryState(t, result)
	if ds.Status != pipeline.DeliveryStatusAutoMergeEnabled || ds.Owner != pipeline.DeliveryOwnerCI {
		t.Fatalf("delivery_state = %+v", ds)
	}
	if ds.WorktreeInUse {
		t.Fatalf("auto_merge_enabled não deveria usar worktree: %+v", ds)
	}
	record, found := f.store.FindByRunID(run.ID)
	if !found || record.Status != "paused" {
		t.Fatalf("store não deveria mudar: %+v %v", record, found)
	}
	loaded, err := pipeline.LoadRun(f.cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Status == "succeeded" || loaded.PRMerged {
		t.Fatalf("run não deveria concluir: %+v", loaded)
	}
	log, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(log), "pr merge "+run.PRURL+" --auto --squash") {
		t.Fatalf("auto-merge não executado: %s", log)
	}
}

func TestControlMergeDelegatedMergedUpdatesStore(t *testing.T) {
	f := newControlDeliveryFixture(t, pipeline.DeliveryModePR, "delegated")
	installControlFakeGHMerge(t, `{"state":"MERGED","mergeable":"MERGEABLE","reviewDecision":"APPROVED"}`, "null")
	run := f.seedMergePRRun(t, "run-control-delegated-merged")

	result, err := f.executeAction(t, ActionMerge, run.ID, nil)
	if err != nil {
		t.Fatalf("merge: %v", err)
	}
	if merged, _ := result["merged"].(bool); !merged {
		t.Fatalf("result merged = %+v", result)
	}
	if completed, _ := result["completed"].(bool); !completed {
		t.Fatalf("result completed = %+v", result)
	}
	ds := resultDeliveryState(t, result)
	if ds.Status != pipeline.DeliveryStatusMerged || ds.Owner != "" {
		t.Fatalf("delivery_state = %+v", ds)
	}
	if ds.WorktreeInUse {
		t.Fatalf("merged não deveria usar worktree: %+v", ds)
	}
	record, found := f.store.FindByRunID(run.ID)
	if !found || record.Status != "succeeded" {
		t.Fatalf("store = %+v %v", record, found)
	}
	loaded, err := pipeline.LoadRun(f.cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Status != "succeeded" || !loaded.PRMerged || loaded.Delivery.Status != pipeline.DeliveryStatusMerged {
		t.Fatalf("run = %+v %+v", loaded, loaded.Delivery)
	}
}

func TestControlMergeManualOpenFails(t *testing.T) {
	f := newControlDeliveryFixture(t, pipeline.DeliveryModePR, "manual")
	logPath := installControlFakeGHMerge(t, `{"state":"OPEN","mergeable":"MERGEABLE"}`, "null")
	run := f.seedMergePRRun(t, "run-control-manual-open")

	_, err := f.executeAction(t, ActionMerge, run.ID, nil)
	if err == nil || !strings.Contains(err.Error(), "faça merge no host") {
		t.Fatalf("merge = %v; esperado erro de reconciliação", err)
	}
	log, readErr := os.ReadFile(logPath)
	if readErr == nil && strings.Contains(string(log), "pr merge") {
		t.Fatalf("manual não deveria chamar gh pr merge: %s", log)
	}
	record, found := f.store.FindByRunID(run.ID)
	if !found || record.Status != "paused" {
		t.Fatalf("store = %+v %v", record, found)
	}
}
