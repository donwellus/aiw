package control

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/pipeline"
	"github.com/donwellus/aiw/internal/runner"
	"github.com/donwellus/aiw/internal/source"
	"github.com/donwellus/aiw/internal/state"
	"github.com/donwellus/aiw/internal/telemetry"
	"github.com/donwellus/aiw/internal/worktree"
)

type controlBaseUpdateFixture struct {
	cfg          *config.Config
	store        *state.Store
	ops          *OperationStore
	executor     *Executor
	repo         string
	origin       string
	parentBranch string
	parentHead   string
	child        *pipeline.RunState
	childHead    string
	statusFile   string
	ghLog        string
}

func baseUpdatePolicyPtr(v string) *string { return &v }

func runHead(dir string) (string, error) {
	out, err := execGit(dir, "rev-parse", "HEAD")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(out), nil
}

func runIsAncestor(repo, ancestor, descendant string) (bool, error) {
	if _, err := execGit(repo, "merge-base", "--is-ancestor", ancestor, descendant); err != nil {
		return false, err
	}
	return true, nil
}

func newControlBaseUpdateFixture(t *testing.T, stackedPolicy string) *controlBaseUpdateFixture {
	t.Helper()
	ctx := context.Background()
	base := t.TempDir()
	origin := filepath.Join(base, "origin.git")
	recoveryGit(t, base, "init", "--bare", origin)
	repo := filepath.Join(base, "repo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	recoveryGit(t, repo, "init", "-b", "main")
	recoveryGit(t, repo, "config", "user.email", "test@example.com")
	recoveryGit(t, repo, "config", "user.name", "Test")
	if err := os.WriteFile(filepath.Join(repo, "README.md"), []byte("# repo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	recoveryGit(t, repo, "add", "-A")
	recoveryGit(t, repo, "commit", "-m", "initial")
	recoveryGit(t, repo, "remote", "add", "origin", origin)
	recoveryGit(t, repo, "push", "-u", "origin", "main")
	recoveryGit(t, repo, "remote", "set-head", "origin", "main")

	parentBranch := "aiw/a"
	recoveryGit(t, repo, "checkout", "-b", parentBranch)
	if err := os.WriteFile(filepath.Join(repo, "a.txt"), []byte("A\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	recoveryGit(t, repo, "add", "-A")
	recoveryGit(t, repo, "commit", "-m", "A1")
	recoveryGit(t, repo, "push", "-u", "origin", parentBranch)
	parentHead := strings.TrimSpace(runGitOut(t, repo, "rev-parse", "HEAD"))
	recoveryGit(t, repo, "checkout", "main")

	cfg := &config.Config{
		Root:     repo,
		Defaults: config.Defaults{ClaimTTL: config.Duration(time.Hour)},
		Codebase: config.CodebaseConfig{Path: repo, Branch: "main", Remote: "origin", TestCommands: []string{"true"}},
		Sources:  map[string]config.SourceConfig{"folder": {Driver: "folder"}},
		Delivery: config.DeliveryConfig{Merge: "manual", RequireCI: boolPtrTest(false), ExternalReview: "ignore", ResolveConflicts: "off"},
	}
	if stackedPolicy != "" {
		cfg.Delivery.BaseUpdate.Stacked = baseUpdatePolicyPtr(stackedPolicy)
	}
	store, err := state.Open(cfg.StateDir())
	if err != nil {
		t.Fatal(err)
	}
	ops, err := OpenOperationStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	executor := NewExecutor(cfg, store, ops, runner.New(cfg, store, pipeline.New(cfg)), slog.New(slog.NewTextHandler(io.Discard, nil)), telemetry.NewRecorder(), nil)

	wtB, err := worktree.CreateWithBranch(ctx, repo, cfg.DataDir(), "run-child", parentHead, "aiw/b")
	if err != nil {
		t.Fatal(err)
	}
	wtB.Remote = "origin"
	if err := os.WriteFile(filepath.Join(wtB.Path, "b.txt"), []byte("B\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runTestGitControl(t, wtB.Path, "add", "-A")
	runTestGitControl(t, wtB.Path, "commit", "-m", "B1")
	if err := wtB.Push(ctx); err != nil {
		t.Fatal(err)
	}
	childHead, err := wtB.Head(ctx)
	if err != nil {
		t.Fatal(err)
	}
	child := stackedControlRun("run-child", "child-task", wtB, parentBranch, parentHead, "run-parent")
	child.PRURL = "https://github.com/owner/repo/pull/2"
	child.Delivery.URL = child.PRURL
	child.StackParent.TaskID = "parent-task"
	if err := pipeline.SaveRun(cfg, child); err != nil {
		t.Fatal(err)
	}

	f := &controlBaseUpdateFixture{
		cfg:          cfg,
		store:        store,
		ops:          ops,
		executor:     executor,
		repo:         repo,
		origin:       origin,
		parentBranch: parentBranch,
		parentHead:   parentHead,
		child:        child,
		childHead:    strings.TrimSpace(childHead),
	}
	f.installFakeGH(t, `{"state":"OPEN","mergeable":"MERGEABLE","headRefOid":"`+f.childHead+`","baseRefOid":"`+parentHead+`","reviewDecision":"APPROVED","baseRefName":"aiw/a"}`)
	return f
}

func (f *controlBaseUpdateFixture) installFakeGH(t *testing.T, statusJSON string) {
	t.Helper()
	dir := t.TempDir()
	f.statusFile = filepath.Join(dir, "status.json")
	f.ghLog = filepath.Join(dir, "gh.log")
	if err := os.WriteFile(f.statusFile, []byte(statusJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	script := fmt.Sprintf(`#!/bin/sh
echo "$*" >> %q
if [ "$1" = "pr" ] && [ "$2" = "edit" ]; then
  exit 0
fi
cat %q
exit 0
`, f.ghLog, f.statusFile)
	if err := os.WriteFile(filepath.Join(dir, "gh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func (f *controlBaseUpdateFixture) setStatus(t *testing.T, statusJSON string) {
	t.Helper()
	if err := os.WriteFile(f.statusFile, []byte(statusJSON), 0o644); err != nil {
		t.Fatal(err)
	}
}

func (f *controlBaseUpdateFixture) advanceParentBranch(t *testing.T) string {
	t.Helper()
	recoveryGit(t, f.repo, "checkout", f.parentBranch)
	if err := os.WriteFile(filepath.Join(f.repo, "a2.txt"), []byte("A2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	recoveryGit(t, f.repo, "add", "a2.txt")
	recoveryGit(t, f.repo, "commit", "-m", "A2")
	recoveryGit(t, f.repo, "push", "origin", f.parentBranch)
	head := strings.TrimSpace(runGitOut(t, f.repo, "rev-parse", "HEAD"))
	recoveryGit(t, f.repo, "checkout", "main")
	return head
}

func (f *controlBaseUpdateFixture) advanceMain(t *testing.T) string {
	t.Helper()
	if err := os.WriteFile(filepath.Join(f.repo, "main2.txt"), []byte("main2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	recoveryGit(t, f.repo, "add", "main2.txt")
	recoveryGit(t, f.repo, "commit", "-m", "main2")
	recoveryGit(t, f.repo, "push", "origin", "main")
	return strings.TrimSpace(runGitOut(t, f.repo, "rev-parse", "HEAD"))
}

func (f *controlBaseUpdateFixture) remoteBranchHead(t *testing.T, branch string) string {
	t.Helper()
	out := strings.TrimSpace(runGitOut(t, f.repo, "ls-remote", "origin", "refs/heads/"+branch))
	fields := strings.Fields(out)
	if len(fields) == 0 {
		return ""
	}
	return fields[0]
}

func (f *controlBaseUpdateFixture) loadChild(t *testing.T) *pipeline.RunState {
	t.Helper()
	run, err := pipeline.LoadRun(f.cfg, f.child.ID)
	if err != nil {
		t.Fatal(err)
	}
	return run
}

func (f *controlBaseUpdateFixture) operationsFor(action, runID string) []Operation {
	all, err := f.ops.List(0)
	if err != nil {
		return nil
	}
	var out []Operation
	for _, op := range all {
		if op.Action == action && op.RunID == runID {
			out = append(out, op)
		}
	}
	return out
}

func (f *controlBaseUpdateFixture) executeQueuedBaseUpdates(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	for _, op := range f.operationsFor(ActionBaseUpdate, f.child.ID) {
		if op.Status != StatusQueued {
			continue
		}
		claimed, err := f.ops.ClaimNext()
		if err != nil {
			t.Fatal(err)
		}
		if claimed == nil {
			t.Fatal("nenhuma operação para executar")
		}
		f.executor.execute(ctx, claimed)
	}
}

func TestEnqueueStackPropagationsBaseUpdateWaitRecordsDeferred(t *testing.T) {
	ctx := context.Background()
	f := newControlBaseUpdateFixture(t, "wait")
	newParent := f.advanceParentBranch(t)

	count, err := EnqueueStackPropagations(ctx, f.cfg, f.store, f.ops)
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if count != 0 {
		t.Fatalf("wait não deveria enfileirar: count=%d", count)
	}
	if ops := f.operationsFor(ActionBaseUpdate, f.child.ID); len(ops) != 0 {
		t.Fatalf("wait não deveria criar ActionBaseUpdate: %+v", ops)
	}
	loaded := f.loadChild(t)
	if loaded.BaseUpdate == nil || loaded.BaseUpdate.Status != pipeline.BaseUpdateStatusDeferred ||
		loaded.BaseUpdate.Reason != pipeline.BaseUpdateReasonWaitPolicy ||
		loaded.BaseUpdate.NextCondition != pipeline.BaseUpdateNextPolicyChange ||
		!loaded.BaseUpdate.Behind || loaded.BaseUpdate.Base != newParent || len(loaded.BaseUpdate.Attempted) != 0 {
		t.Fatalf("estado wait = %+v", loaded.BaseUpdate)
	}
	if loaded.BaseUpdate.BaseKind != pipeline.BaseUpdateKindStacked {
		t.Fatalf("base_kind = %q", loaded.BaseUpdate.BaseKind)
	}
	events, err := os.ReadFile(filepath.Join(f.cfg.RunsDir(), f.child.ID, "events.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(events), `"name":"base.update.deferred"`) || !strings.Contains(string(events), `"reason":"wait_policy"`) {
		t.Fatalf("evento deferred ausente: %s", events)
	}
	if loaded.StackSyncPending {
		t.Fatal("wait não podia mexer em StackSyncPending")
	}
}

func TestEnqueueStackPropagationsBaseUpdateOnAdvanceEnqueuesAndExecutorApplies(t *testing.T) {
	ctx := context.Background()
	f := newControlBaseUpdateFixture(t, "on_advance")
	newParent := f.advanceParentBranch(t)

	count, err := EnqueueStackPropagations(ctx, f.cfg, f.store, f.ops)
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if count != 1 {
		t.Fatalf("sweep count = %d", count)
	}
	ops := f.operationsFor(ActionBaseUpdate, f.child.ID)
	if len(ops) != 1 || ops[0].Status != StatusQueued {
		t.Fatalf("operações = %+v", ops)
	}
	if kind, _ := ops[0].Args["base_kind"].(string); kind != pipeline.BaseUpdateKindStacked {
		t.Fatalf("args = %+v", ops[0].Args)
	}
	if sync := f.operationsFor(ActionSyncBranch, f.child.ID); len(sync) != 0 {
		t.Fatalf("não deveria enfileirar sync_branch legado: %+v", sync)
	}

	f.executeQueuedBaseUpdates(t)
	stored, err := f.ops.Get(ops[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Status != StatusSucceeded {
		t.Fatalf("operação = status %s result %+v erro %s", stored.Status, stored.Result, stored.Error)
	}
	if stored.Result["base_kind"] != pipeline.BaseUpdateKindStacked || stored.Result["status"] != pipeline.BaseUpdateStatusApplied || stored.Result["changed"] != true || stored.Result["pushed"] != true {
		t.Fatalf("result = %+v", stored.Result)
	}
	loaded := f.loadChild(t)
	if loaded.BaseUpdate == nil || loaded.BaseUpdate.Status != pipeline.BaseUpdateStatusApplied || loaded.BaseUpdate.Behind {
		t.Fatalf("estado = %+v", loaded.BaseUpdate)
	}
	if loaded.StackSyncPending {
		t.Fatal("StackSyncPending deveria ter sido limpo no sync de pilha")
	}
	newRemote := f.remoteBranchHead(t, "aiw/b")
	if newRemote == f.childHead || newRemote != loaded.BaseUpdate.Head {
		t.Fatalf("remote aiw/b = %s, childHead=%s head estado=%s", newRemote, f.childHead, loaded.BaseUpdate.Head)
	}
	contains, err := runIsAncestor(f.repo, newParent, loaded.BaseUpdate.Head)
	if err != nil || !contains {
		t.Fatalf("branch empilhada não contém novo pai %s: contains=%v err=%v", newParent, contains, err)
	}
	events, err := os.ReadFile(filepath.Join(f.cfg.RunsDir(), f.child.ID, "events.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(events), `"name":"base.update.applied"`) {
		t.Fatalf("evento applied ausente: %s", events)
	}
}

func TestEnqueueStackPropagationsBaseUpdateWhenApprovedEnqueuesAndExecutorDefersThenApplies(t *testing.T) {
	ctx := context.Background()
	f := newControlBaseUpdateFixture(t, "when_approved")
	newParent := f.advanceParentBranch(t)
	// Sem aprovação: enfileira e executor adia sem push.
	f.setStatus(t, `{"state":"OPEN","mergeable":"MERGEABLE","headRefOid":"`+f.childHead+`","baseRefOid":"`+newParent+`","reviewDecision":"REVIEW_REQUIRED","baseRefName":"aiw/a"}`)

	count, err := EnqueueStackPropagations(ctx, f.cfg, f.store, f.ops)
	if err != nil || count != 1 {
		t.Fatalf("sweep count=%d err=%v", count, err)
	}
	ops := f.operationsFor(ActionBaseUpdate, f.child.ID)
	if len(ops) != 1 || ops[0].Status != StatusQueued {
		t.Fatalf("operações = %+v", ops)
	}
	f.executeQueuedBaseUpdates(t)
	stored, err := f.ops.Get(ops[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Status != StatusSucceeded {
		t.Fatalf("adiamento deveria ser sucesso da operação: status=%s erro=%s", stored.Status, stored.Error)
	}
	if stored.Result["status"] != pipeline.BaseUpdateStatusDeferred || stored.Result["reason"] != pipeline.BaseUpdateReasonApprovalRequired {
		t.Fatalf("result = %+v", stored.Result)
	}
	loaded := f.loadChild(t)
	if loaded.BaseUpdate == nil || loaded.BaseUpdate.Reason != pipeline.BaseUpdateReasonApprovalRequired || len(loaded.BaseUpdate.Attempted) != 0 {
		t.Fatalf("estado = %+v", loaded.BaseUpdate)
	}
	if f.remoteBranchHead(t, "aiw/b") != f.childHead {
		t.Fatal("sem aprovação não podia haver push")
	}

	// Aprovação chega: mesma combinação head+base deve atualizar.
	f.setStatus(t, `{"state":"OPEN","mergeable":"MERGEABLE","headRefOid":"`+f.childHead+`","baseRefOid":"`+newParent+`","reviewDecision":"APPROVED","baseRefName":"aiw/a"}`)
	count, err = EnqueueStackPropagations(ctx, f.cfg, f.store, f.ops)
	if err != nil || count != 1 {
		t.Fatalf("segundo sweep count=%d err=%v", count, err)
	}
	f.executeQueuedBaseUpdates(t)
	loaded = f.loadChild(t)
	if loaded.BaseUpdate == nil || loaded.BaseUpdate.Status != pipeline.BaseUpdateStatusApplied || loaded.BaseUpdate.Behind {
		t.Fatalf("estado final = %+v", loaded.BaseUpdate)
	}
	if f.remoteBranchHead(t, "aiw/b") == f.childHead {
		t.Fatal("com aprovação a branch deveria ter sido atualizada/pushada")
	}
}

func TestEnqueueStackPropagationsBaseUpdateOperationActiveDefersThenEnqueues(t *testing.T) {
	ctx := context.Background()
	f := newControlBaseUpdateFixture(t, "on_advance")
	newParent := f.advanceParentBranch(t)

	blocker, err := f.ops.Enqueue(ActionResume, f.child.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	count, err := EnqueueStackPropagations(ctx, f.cfg, f.store, f.ops)
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if count != 0 {
		t.Fatalf("com operação ativa não deveria enfileirar: count=%d", count)
	}
	if ops := f.operationsFor(ActionBaseUpdate, f.child.ID); len(ops) != 0 {
		t.Fatalf("ActionBaseUpdate não podia ser enfileirada: %+v", ops)
	}
	loaded := f.loadChild(t)
	if loaded.BaseUpdate == nil || loaded.BaseUpdate.Reason != pipeline.BaseUpdateReasonOperationActive ||
		loaded.BaseUpdate.NextCondition != pipeline.BaseUpdateNextOperationIdle || len(loaded.BaseUpdate.Attempted) != 0 {
		t.Fatalf("estado operation_active = %+v", loaded.BaseUpdate)
	}

	if err := f.ops.Finish(blocker.ID, StatusSucceeded, map[string]any{"result": "done"}, ""); err != nil {
		t.Fatal(err)
	}
	count, err = EnqueueStackPropagations(ctx, f.cfg, f.store, f.ops)
	if err != nil || count != 1 {
		t.Fatalf("após liberar operação count=%d err=%v", count, err)
	}
	ops := f.operationsFor(ActionBaseUpdate, f.child.ID)
	if len(ops) != 1 || ops[0].Status != StatusQueued {
		t.Fatalf("operações após liberar = %+v", ops)
	}
	f.executeQueuedBaseUpdates(t)
	loaded = f.loadChild(t)
	if loaded.BaseUpdate == nil || loaded.BaseUpdate.Status != pipeline.BaseUpdateStatusApplied {
		t.Fatalf("mesma combinação deveria atualizar após operation_idle: %+v", loaded.BaseUpdate)
	}
	if f.remoteBranchHead(t, "aiw/b") == f.childHead {
		t.Fatal("mesma combinação deveria ter push após operação terminar")
	}
	events, err := os.ReadFile(filepath.Join(f.cfg.RunsDir(), f.child.ID, "events.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(events), `"reason":"operation_active"`) {
		t.Fatalf("evento operation_active ausente: %s", events)
	}
	if !strings.Contains(string(events), newParent) {
		t.Fatalf("eventos sem base atual %s", newParent)
	}
}

func TestRunBaseUpdateTestsFailureBlocksPush(t *testing.T) {
	ctx := context.Background()
	f := newControlBaseUpdateFixture(t, "on_advance")
	newParent := f.advanceParentBranch(t)
	f.cfg.Codebase.TestCommands = []string{"false"}

	count, err := EnqueueStackPropagations(ctx, f.cfg, f.store, f.ops)
	if err != nil || count != 1 {
		t.Fatalf("sweep count=%d err=%v", count, err)
	}
	ops := f.operationsFor(ActionBaseUpdate, f.child.ID)
	if len(ops) != 1 {
		t.Fatalf("operações = %+v", ops)
	}
	f.executeQueuedBaseUpdates(t)
	stored, err := f.ops.Get(ops[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Status != StatusFailed {
		t.Fatalf("falha de teste deveria falhar operação: status=%s result=%+v erro=%s", stored.Status, stored.Result, stored.Error)
	}
	if stored.Result["reason"] != pipeline.BaseUpdateReasonTestsFailed || stored.Result["status"] != pipeline.BaseUpdateStatusRejected {
		t.Fatalf("result = %+v", stored.Result)
	}
	if !strings.Contains(stored.Error, "tests_failed") {
		t.Fatalf("erro = %q", stored.Error)
	}
	if f.remoteBranchHead(t, "aiw/b") != f.childHead {
		t.Fatalf("falha de teste não podia fazer push: remote=%s head=%s", f.remoteBranchHead(t, "aiw/b"), f.childHead)
	}
	loaded := f.loadChild(t)
	if loaded.BaseUpdate == nil || loaded.BaseUpdate.Status != pipeline.BaseUpdateStatusRejected ||
		loaded.BaseUpdate.Reason != pipeline.BaseUpdateReasonTestsFailed || loaded.BaseUpdate.Base != newParent {
		t.Fatalf("estado = %+v", loaded.BaseUpdate)
	}
	if len(loaded.BaseUpdate.Attempted) != 1 || loaded.BaseUpdate.Attempted[0].Base != newParent {
		t.Fatalf("attempted = %+v", loaded.BaseUpdate.Attempted)
	}
	if loaded.Status != "paused" {
		t.Fatalf("status = %q", loaded.Status)
	}
	if head, err := runHead(loaded.Worktree); err == nil && head != f.childHead {
		t.Fatalf("worktree deveria voltar ao head anterior: %s != %s", head, f.childHead)
	}
}

func TestEnqueueStackPropagationsMandatoryRetargetIgnoresStackedPolicy(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		policy   string
		testCmd  string
		wantPush bool
	}{
		{policy: "wait", testCmd: "true", wantPush: true},
		{policy: "when_approved", testCmd: "false", wantPush: false},
	} {
		t.Run(tc.policy, func(t *testing.T) {
			f := newControlBaseUpdateFixture(t, tc.policy)
			f.cfg.Codebase.TestCommands = []string{tc.testCmd}
			// Pai mergeado: retarget/sync obrigatório do ADR 060 independe de stacked.
			parent := &pipeline.RunState{
				ID:             "run-parent",
				Task:           source.Task{Source: "folder", ExternalID: "parent-task", Title: "Parent"},
				Source:         "folder",
				Repo:           f.repo,
				Branch:         f.parentBranch,
				BaseBranch:     "main",
				Status:         "paused",
				Stage:          "deliver",
				PRMerged:       true,
				CreatedAt:      time.Now().UTC(),
				Delivery:       &pipeline.DeliveryState{Provider: "github", Kind: "pull_request", URL: "https://github.com/owner/repo/pull/1", Branch: f.parentBranch, Status: pipeline.DeliveryStatusMerged},
				CodebaseRemote: "origin",
			}
			if err := pipeline.SaveRun(f.cfg, parent); err != nil {
				t.Fatal(err)
			}
			newMain := f.advanceMain(t)
			f.setStatus(t, `{"state":"OPEN","mergeable":"MERGEABLE","headRefOid":"`+f.childHead+`","baseRefOid":"`+newMain+`","reviewDecision":"REVIEW_REQUIRED","baseRefName":"aiw/a"}`)

			count, err := EnqueueStackPropagations(ctx, f.cfg, f.store, f.ops)
			if err != nil {
				t.Fatalf("sweep: %v", err)
			}
			if count != 1 {
				t.Fatalf("retarget obrigatório deveria enfileirar sync legado: count=%d", count)
			}
			loaded := f.loadChild(t)
			if loaded.StackParent != nil || loaded.BaseBranch != "main" || !loaded.StackSyncPending {
				t.Fatalf("filho não foi retargetado: %+v", loaded)
			}
			if loaded.BaseUpdate != nil && (loaded.BaseUpdate.Reason == pipeline.BaseUpdateReasonWaitPolicy || loaded.BaseUpdate.Reason == pipeline.BaseUpdateReasonApprovalRequired) {
				t.Fatalf("retarget obrigatório não podia ser adiado pela política: %+v", loaded.BaseUpdate)
			}
			if sync := f.operationsFor(ActionSyncBranch, f.child.ID); len(sync) != 1 || sync[0].Status != StatusQueued {
				t.Fatalf("ActionSyncBranch legado ausente: %+v", sync)
			}
			if updates := f.operationsFor(ActionBaseUpdate, f.child.ID); len(updates) != 0 {
				t.Fatalf("não deveria enfileirar base_update após retarget: %+v", updates)
			}
			// Executa o sync obrigatório: sucesso aplica; falha de teste bloqueia push.
			claimed, err := f.ops.ClaimNext()
			if err != nil || claimed == nil {
				t.Fatalf("claim=%+v err=%v", claimed, err)
			}
			f.executor.execute(ctx, claimed)
			stored, err := f.ops.Get(claimed.ID)
			if err != nil {
				t.Fatal(err)
			}
			loaded = f.loadChild(t)
			if tc.wantPush {
				if stored.Status != StatusSucceeded {
					t.Fatalf("sync obrigatório deveria suceder: status=%s erro=%s result=%+v", stored.Status, stored.Error, stored.Result)
				}
				if loaded.BaseCommit != newMain || loaded.StackSyncPending {
					t.Fatalf("filho não sincronizou base main: %+v", loaded)
				}
				if f.remoteBranchHead(t, "aiw/b") == f.childHead {
					t.Fatal("push do sync obrigatório ausente")
				}
			} else {
				if stored.Status != StatusFailed {
					t.Fatalf("falha de teste deveria falhar sync: status=%s result=%+v", stored.Status, stored.Result)
				}
				if f.remoteBranchHead(t, "aiw/b") != f.childHead {
					t.Fatalf("falha de teste não podia fazer push: remote=%s head=%s", f.remoteBranchHead(t, "aiw/b"), f.childHead)
				}
				if loaded.BranchSync == nil || loaded.BranchSync.Status != "failed" {
					t.Fatalf("BranchSync = %+v", loaded.BranchSync)
				}
			}
		})
	}
}
