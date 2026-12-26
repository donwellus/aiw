package pipeline

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/donwellus/aiw/internal/config"
)

func TestSyncBranchPersistsSyncingAndWaitingCI(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newBranchSyncFixture(t, nil)
	f.run.Delivery.Status = DeliveryStatusAwaitingReview
	if err := SaveRun(f.cfg, f.run); err != nil {
		t.Fatal(err)
	}
	f.advanceMain(t, "change.txt", "main change\n")
	if _, err := f.pipeline.SyncBranch(ctx, f.run.ID, SyncBranchOptions{Strategy: SyncBranchMerge}); err != nil {
		t.Fatal(err)
	}
	loaded := f.reload(t)
	if loaded.Delivery.Status != DeliveryStatusWaitingCI || loaded.Delivery.WorktreeInUse || loaded.Delivery.Reason == "" {
		t.Fatalf("delivery = %+v", loaded.Delivery)
	}
	statuses := deliveryStateStartedStatuses(t, f.cfg, f.run.ID)
	if !containsSubsequence(statuses, []string{DeliveryStatusSyncing, DeliveryStatusWaitingCI}) {
		t.Fatalf("sequência = %v", statuses)
	}
	for _, ev := range readEvents(t, f.cfg, f.run.ID) {
		if ev["name"] == "delivery.state.started" && ev["status"] == DeliveryStatusSyncing {
			if ev["owner"] != DeliveryOwnerAIW || ev["worktree_in_use"] != true || ev["worktree_reason"] == "" {
				t.Fatalf("evento syncing = %+v", ev)
			}
		}
	}
}

func TestSyncBranchAlreadyCurrentRestoresPreviousRestState(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newBranchSyncFixture(t, nil)
	f.run.Delivery.Status = DeliveryStatusReadyToMerge
	f.run.Delivery.Reason = "PR aprovado com CI verde; pronto para merge manual"
	if err := SaveRun(f.cfg, f.run); err != nil {
		t.Fatal(err)
	}
	res, err := f.pipeline.SyncBranch(ctx, f.run.ID, SyncBranchOptions{Strategy: SyncBranchMerge})
	if err != nil {
		t.Fatal(err)
	}
	if res.Result != "already_current" {
		t.Fatalf("result = %+v", res)
	}
	loaded := f.reload(t)
	if loaded.Delivery.Status != DeliveryStatusReadyToMerge || loaded.Delivery.WorktreeInUse || loaded.Delivery.WorktreeReason != "" {
		t.Fatalf("delivery = %+v", loaded.Delivery)
	}
	statuses := deliveryStateStartedStatuses(t, f.cfg, f.run.ID)
	if !containsSubsequence(statuses, []string{DeliveryStatusSyncing, DeliveryStatusReadyToMerge}) {
		t.Fatalf("sequência = %v", statuses)
	}
}

func syncRunStateFile(t *testing.T, path string) *RunState {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var run RunState
	if err := json.Unmarshal(data, &run); err != nil {
		t.Fatal(err)
	}
	return &run
}

func TestSyncBranchConflictAutoResolveStates(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newBranchSyncFixture(t, func(repo string) {
		writeBranchSyncFile(t, filepath.Join(repo, "conflict.txt"), "base\n")
	})
	f.run.Delivery.Status = DeliveryStatusAwaitingReview
	f.run.Delivery.Reason = "aguardando revisão do PR"
	if err := SaveRun(f.cfg, f.run); err != nil {
		t.Fatal(err)
	}
	runJSON := filepath.Join(f.cfg.RunsDir(), f.run.ID, "run.json")
	marker := filepath.Join(t.TempDir(), "during-resolve.json")
	script := filepath.Join(t.TempDir(), "resolver.sh")
	body := "#!/bin/sh\ncp \"" + runJSON + "\" \"" + marker + "\"\nprintf 'resolved\\n' > \"$PWD/conflict.txt\"\nprintf 'DECISION: RESOLVED\\n'\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	if f.cfg.Engines == nil {
		f.cfg.Engines = map[string]config.EngineConfig{}
	}
	f.cfg.Engines["resolver"] = config.EngineConfig{Driver: "exec", Command: []string{script}}
	if f.cfg.Stages == nil {
		f.cfg.Stages = map[string]config.StageConfig{}
	}
	f.cfg.Stages["correct"] = config.StageConfig{Engine: "resolver"}
	f.causeConflict(t, "feature\n", "main\n")

	res, err := f.pipeline.SyncBranch(ctx, f.run.ID, SyncBranchOptions{Strategy: SyncBranchMerge})
	if err != nil {
		t.Fatalf("SyncBranch: %v", err)
	}
	if res.Result != "synced" {
		t.Fatalf("result = %+v", res)
	}
	during := syncRunStateFile(t, marker)
	if during.Delivery == nil || during.Delivery.Status != DeliveryStatusResolvingConflict ||
		!during.Delivery.WorktreeInUse || strings.TrimSpace(during.Delivery.WorktreeReason) == "" ||
		during.Delivery.StartedAt.IsZero() {
		t.Fatalf("estado persistido na resolução = %+v", during.Delivery)
	}
	if view := DeriveDeliveryStateView(during); view == nil || view.Owner != DeliveryOwnerAIW || !view.WorktreeInUse {
		t.Fatalf("view na resolução = %+v", view)
	}
	loaded := f.reload(t)
	if loaded.Delivery.Status != DeliveryStatusWaitingCI || loaded.Delivery.WorktreeInUse ||
		loaded.Delivery.WorktreeReason != "" || loaded.Delivery.Reason == "" {
		t.Fatalf("delivery final = %+v", loaded.Delivery)
	}
	statuses := deliveryStateStartedStatuses(t, f.cfg, f.run.ID)
	if !containsSubsequence(statuses, []string{DeliveryStatusSyncing, DeliveryStatusResolvingConflict, DeliveryStatusSyncing, DeliveryStatusWaitingCI}) {
		t.Fatalf("sequência = %v", statuses)
	}
	for _, ev := range readEvents(t, f.cfg, f.run.ID) {
		if ev["name"] != "delivery.state.started" {
			continue
		}
		if ev["status"] == DeliveryStatusSyncing || ev["status"] == DeliveryStatusResolvingConflict {
			if ev["owner"] != DeliveryOwnerAIW || ev["worktree_in_use"] != true || ev["worktree_reason"] == "" {
				t.Fatalf("evento %v = %+v", ev["status"], ev)
			}
		}
	}
}

func TestSyncBranchProtectedAndRebaseConflictsNeedDecision(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	t.Run("arquivo protegido", func(t *testing.T) {
		f := newBranchSyncFixture(t, func(repo string) {
			writeBranchSyncFile(t, filepath.Join(repo, "spec.md"), "spec base\n")
		})
		f.run.Delivery.Status = DeliveryStatusAwaitingReview
		if err := SaveRun(f.cfg, f.run); err != nil {
			t.Fatal(err)
		}
		writeBranchSyncFile(t, filepath.Join(f.wt.Path, "spec.md"), "spec feature\n")
		commitAllTest(t, f.wt.Path, "feature spec")
		f.advanceMain(t, "spec.md", "spec main\n")
		res, err := f.pipeline.SyncBranch(ctx, f.run.ID, SyncBranchOptions{Strategy: SyncBranchMerge})
		if err == nil {
			t.Fatal("conflito protegido deveria falhar")
		}
		if res.Result != "conflict" {
			t.Fatalf("result = %+v", res)
		}
		loaded := f.reload(t)
		view := DeriveDeliveryStateView(loaded)
		if loaded.Delivery.Status != DeliveryStatusNeedsDecision || view == nil ||
			view.Owner != DeliveryOwnerHuman || view.WorktreeInUse || view.WorktreeReason != "" ||
			strings.TrimSpace(view.Reason) == "" || !strings.Contains(strings.ToLower(view.Reason), "protegido") {
			t.Fatalf("delivery = %+v view=%+v", loaded.Delivery, view)
		}
		if loaded.BranchSync == nil || loaded.BranchSync.Status != "conflict" {
			t.Fatalf("BranchSync = %+v", loaded.BranchSync)
		}
		statuses := deliveryStateStartedStatuses(t, f.cfg, f.run.ID)
		if !containsSubsequence(statuses, []string{DeliveryStatusSyncing, DeliveryStatusNeedsDecision}) {
			t.Fatalf("sequência = %v", statuses)
		}
	})
	t.Run("rebase", func(t *testing.T) {
		f := newBranchSyncFixture(t, func(repo string) {
			writeBranchSyncFile(t, filepath.Join(repo, "conflict.txt"), "base\n")
		})
		f.run.Delivery.Status = DeliveryStatusAwaitingReview
		if err := SaveRun(f.cfg, f.run); err != nil {
			t.Fatal(err)
		}
		f.causeConflict(t, "feature\n", "main\n")
		_, err := f.pipeline.SyncBranch(ctx, f.run.ID, SyncBranchOptions{Strategy: SyncBranchRebase, Force: true})
		if err == nil {
			t.Fatal("conflito de rebase deveria falhar")
		}
		loaded := f.reload(t)
		view := DeriveDeliveryStateView(loaded)
		if loaded.Delivery.Status != DeliveryStatusNeedsDecision || view == nil ||
			view.Owner != DeliveryOwnerHuman || view.WorktreeInUse || view.WorktreeReason != "" ||
			strings.TrimSpace(view.Reason) == "" || !strings.Contains(strings.ToLower(view.Reason), "rebase") {
			t.Fatalf("delivery = %+v view=%+v", loaded.Delivery, view)
		}
		statuses := deliveryStateStartedStatuses(t, f.cfg, f.run.ID)
		if !containsSubsequence(statuses, []string{DeliveryStatusSyncing, DeliveryStatusNeedsDecision}) {
			t.Fatalf("sequência = %v", statuses)
		}
	})
}

func TestSyncBranchPersistsSyncingBeforeFetchMergeTestsPush(t *testing.T) {
	ctx := context.Background()
	f := newBranchSyncFixture(t, nil)
	f.run.Delivery.Status = DeliveryStatusAwaitingReview
	if err := SaveRun(f.cfg, f.run); err != nil {
		t.Fatal(err)
	}
	f.advanceMain(t, "change.txt", "main change\n")
	runJSON := filepath.Join(f.cfg.RunsDir(), f.run.ID, "run.json")
	markers := t.TempDir()
	testsMarker := filepath.Join(markers, "tests.json")
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	wrapperDir := t.TempDir()
	wrapper := "#!/bin/sh\n" +
		"case \"$1\" in fetch|merge|rebase|push) cp \"$AIW_RUN_JSON\" \"$AIW_GIT_MARKERS/git-$1.json\" 2>/dev/null || true ;; esac\n" +
		"exec \"" + realGit + "\" \"$@\"\n"
	if err := os.WriteFile(filepath.Join(wrapperDir, "git"), []byte(wrapper), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AIW_RUN_JSON", runJSON)
	t.Setenv("AIW_GIT_MARKERS", markers)
	t.Setenv("AIW_TEST_MARKER", testsMarker)
	t.Setenv("PATH", wrapperDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	f.cfg.Codebase.TestCommands = []string{"cp \"$AIW_RUN_JSON\" \"$AIW_TEST_MARKER\""}

	if _, err := f.pipeline.SyncBranch(ctx, f.run.ID, SyncBranchOptions{Strategy: SyncBranchMerge}); err != nil {
		t.Fatalf("SyncBranch: %v", err)
	}
	for _, name := range []string{"git-fetch.json", "git-merge.json", "git-push.json", "tests.json"} {
		path := filepath.Join(markers, name)
		state := syncRunStateFile(t, path)
		if state.Delivery == nil || state.Delivery.Status != DeliveryStatusSyncing ||
			!state.Delivery.WorktreeInUse || strings.TrimSpace(state.Delivery.WorktreeReason) == "" ||
			state.Delivery.StartedAt.IsZero() {
			t.Fatalf("%s estado persistido = %+v", name, state.Delivery)
		}
	}
	loaded := f.reload(t)
	if loaded.Delivery.Status != DeliveryStatusWaitingCI || loaded.Delivery.WorktreeInUse {
		t.Fatalf("delivery final = %+v", loaded.Delivery)
	}
}

func TestSyncBranchReadyToMergeRevalidatesApproval(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newBranchSyncFixture(t, nil)
	f.cfg.Delivery.Merge = MergeModeManual
	f.cfg.Delivery.RequireCI = boolPtr(true)
	f.cfg.Delivery.RequiredChecks = []string{"verify"}
	f.run.DeliveryMode = DeliveryModePR
	f.run.Delivery.Status = DeliveryStatusReadyToMerge
	f.run.Delivery.Round = 2
	f.run.Delivery.ReviewOrigin = ReviewOriginExternal
	f.run.Delivery.Reason = "PR aprovado com CI verde; pronto para merge manual"
	if err := SaveRun(f.cfg, f.run); err != nil {
		t.Fatal(err)
	}
	f.advanceMain(t, "change.txt", "main change\n")
	if _, err := f.pipeline.SyncBranch(ctx, f.run.ID, SyncBranchOptions{Strategy: SyncBranchMerge}); err != nil {
		t.Fatalf("SyncBranch: %v", err)
	}
	loaded := f.reload(t)
	if loaded.Delivery.Status != DeliveryStatusWaitingCI || loaded.Delivery.Round != 2 ||
		loaded.Delivery.WorktreeInUse || loaded.Delivery.Reason == "" {
		t.Fatalf("sync deveria ir para waiting_ci preservando round: %+v", loaded.Delivery)
	}
	loaded.PRURL = "https://github.com/o/r/pull/1"
	loaded.Delivery.URL = loaded.PRURL
	if err := SaveRun(f.cfg, loaded); err != nil {
		t.Fatal(err)
	}
	head := strings.TrimSpace(runTestGit(t, f.run.Worktree, "rev-parse", "HEAD"))
	f.pipeline.CheckProvider = &stubCIProvider{Status: prStatus{
		State: "OPEN", Mergeable: "MERGEABLE", ReviewDecision: "CHANGES_REQUESTED", HeadRefOid: head,
		StatusChecks: []prCheck{{Name: "verify", Status: "COMPLETED", Conclusion: "SUCCESS"}},
	}}
	result, err := f.pipeline.PollDelivery(ctx, f.run.ID)
	if err != nil {
		t.Fatalf("PollDelivery: %v", err)
	}
	if result.Result != DeliveryPollWaitingApproval {
		t.Fatalf("resultado = %+v", result)
	}
	loaded = f.reload(t)
	if loaded.Delivery.Status != DeliveryStatusAwaitingReview || loaded.Delivery.Status == DeliveryStatusReadyToMerge {
		t.Fatalf("aprovação invalidada não pode voltar a ready_to_merge: %+v", loaded.Delivery)
	}
	if loaded.Delivery.Round != 2 {
		t.Fatalf("round = %d, esperado 2", loaded.Delivery.Round)
	}
	// Com aprovação ainda válida e CI verde, volta a ready_to_merge.
	f.pipeline.CheckProvider = &stubCIProvider{Status: prStatus{
		State: "OPEN", Mergeable: "MERGEABLE", ReviewDecision: "APPROVED", HeadRefOid: head,
		StatusChecks: []prCheck{{Name: "verify", Status: "COMPLETED", Conclusion: "SUCCESS"}},
	}}
	second, err := f.pipeline.PollDelivery(ctx, f.run.ID)
	if err != nil {
		t.Fatalf("segunda PollDelivery: %v", err)
	}
	if second.Result != DeliveryPollReadyToMerge {
		t.Fatalf("segunda passagem = %+v", second)
	}
	loaded = f.reload(t)
	if loaded.Delivery.Status != DeliveryStatusReadyToMerge || loaded.Delivery.Round != 2 || loaded.Delivery.WorktreeInUse {
		t.Fatalf("ready_to_merge = %+v", loaded.Delivery)
	}
}

func TestSyncBranchTestsFailingGoesToNeedsDecision(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newBranchSyncFixture(t, nil)
	f.run.Delivery.Status = DeliveryStatusAwaitingReview
	if err := SaveRun(f.cfg, f.run); err != nil {
		t.Fatal(err)
	}
	f.cfg.Codebase.TestCommands = []string{"false"}
	f.advanceMain(t, "change.txt", "main change\n")
	if _, err := f.pipeline.SyncBranch(ctx, f.run.ID, SyncBranchOptions{Strategy: SyncBranchMerge}); err == nil {
		t.Fatal("esperava erro de testes")
	}
	loaded := f.reload(t)
	if loaded.Delivery.Status != DeliveryStatusNeedsDecision || loaded.Delivery.WorktreeInUse || loaded.Delivery.Reason == "" {
		t.Fatalf("delivery = %+v", loaded.Delivery)
	}
	statuses := deliveryStateStartedStatuses(t, f.cfg, f.run.ID)
	if !containsSubsequence(statuses, []string{DeliveryStatusSyncing, DeliveryStatusNeedsDecision}) {
		t.Fatalf("sequência = %v", statuses)
	}
}
