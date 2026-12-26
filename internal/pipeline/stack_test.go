package pipeline

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/runlease"
	"github.com/donwellus/aiw/internal/source"
	"github.com/donwellus/aiw/internal/state"
	"github.com/donwellus/aiw/internal/telemetry"
	"github.com/donwellus/aiw/internal/worktree"
)

type editBaseCall struct {
	PRURL string
	Base  string
}

type editBaseRecorder struct {
	mu    sync.Mutex
	calls []editBaseCall
	err   error
	after func(prURL, base string)
}

func (r *editBaseRecorder) install(p *Pipeline) {
	p.editPRBaseFn = func(_ context.Context, _ string, prURL, base string) error {
		r.mu.Lock()
		r.calls = append(r.calls, editBaseCall{PRURL: prURL, Base: base})
		err := r.err
		after := r.after
		r.mu.Unlock()
		if err != nil {
			return err
		}
		if after != nil {
			after(prURL, base)
		}
		return nil
	}
}

func (r *editBaseRecorder) snapshot() []editBaseCall {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]editBaseCall(nil), r.calls...)
}

func newStackedProject(t *testing.T, merge string) (*config.Config, source.Ref, *source.Task, string) {
	t.Helper()
	root, cfg, ref, task := setupProject(t, "    spec: auto\n    plan: auto\n")
	repo := filepath.Join(root, "demo")
	addGitHubRemoteMappedToBare(t, repo, "origin")
	cfg.Codebase.Remote = "origin"
	cfg.Codebase.Branch = "main"
	cfg.Delivery.Mode = DeliveryModePR
	cfg.Delivery.Merge = merge
	cfg.Delivery.RequireCI = boolPtr(false)
	cfg.Delivery.ExternalReview = "ignore"
	cfg.Delivery.ResolveConflicts = "off"
	return cfg, ref, task, repo
}

type stackedPair struct {
	cfg    *config.Config
	p      *Pipeline
	parent *RunState
	child  *RunState
	stub   *stubCIProvider
	edits  *editBaseRecorder
}

func deliveryStatusForMerge(merge string) string {
	switch merge {
	case MergeModeDelegated:
		return DeliveryStatusPRReview
	case MergeModeAuto:
		return "waiting_ci"
	default:
		return DeliveryStatusManualReview
	}
}

func newStackedPair(t *testing.T, merge, parentID, childID string) *stackedPair {
	t.Helper()
	cfg, ref, task, repo := newStackedProject(t, merge)
	parent, _ := seedDeliveryRun(t, cfg, task, ref, parentID, DeliveryModePR)
	child, _ := seedDeliveryRun(t, cfg, task, ref, childID, DeliveryModePR)
	parent.PRURL = "https://github.com/owner/repo/pull/100"
	parent.CodebaseRemote = "origin"
	parent.CodebaseProvider = "github"
	parent.BaseBranch = "main"
	parent.Delivery = &DeliveryState{Provider: "github", Kind: "pull_request", URL: parent.PRURL, Branch: parent.Branch, Status: deliveryStatusForMerge(merge)}
	child.PRURL = "https://github.com/owner/repo/pull/200"
	child.CodebaseRemote = "origin"
	child.CodebaseProvider = "github"
	child.BaseBranch = parent.Branch
	child.StackParent = &StackParentState{TaskID: parent.Task.ExternalID, RunID: parent.ID}
	child.Stacked = true
	child.Delivery = &DeliveryState{Provider: "github", Kind: "pull_request", URL: child.PRURL, Branch: child.Branch, Status: deliveryStatusForMerge(merge)}
	if err := SaveRun(cfg, parent); err != nil {
		t.Fatal(err)
	}
	if err := SaveRun(cfg, child); err != nil {
		t.Fatal(err)
	}
	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()
	p.Sources = netTestOpener{src: &pollWriteBackSource{}}
	stub := &stubCIProvider{StatusFn: func(_ context.Context, run *RunState) (prStatus, error) {
		if run != nil && run.ID == parent.ID {
			return prStatus{State: "OPEN", Mergeable: "MERGEABLE", ReviewDecision: "APPROVED", BaseRefName: "main"}, nil
		}
		return prStatus{State: "OPEN", Mergeable: "MERGEABLE", ReviewDecision: "APPROVED", BaseRefName: parent.Branch}, nil
	}}
	p.CheckProvider = stub
	edits := &editBaseRecorder{}
	edits.install(p)
	_ = repo
	return &stackedPair{cfg: cfg, p: p, parent: parent, child: child, stub: stub, edits: edits}
}

func TestRunStackedCreationFetchesParentAndOpensPRAgainstParent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cfg, ref, task, repo := newStackedProject(t, MergeModeManual)
	parentBranch := "aiw/parent-branch"
	runTestGit(t, repo, "checkout", "-b", parentBranch)
	writeTestFile(t, filepath.Join(repo, "parent.txt"), "pai\n")
	runTestGit(t, repo, "add", "-A")
	runTestGit(t, repo, "commit", "-m", "commit do pai")
	parentHead := strings.TrimSpace(runTestGit(t, repo, "rev-parse", "HEAD"))
	runTestGit(t, repo, "push", "-u", "origin", parentBranch)
	runTestGit(t, repo, "checkout", "main")
	// Deixa refs locais/remotas velhas de propósito: a criação empilhada precisa
	// fazer fetch obrigatório da branch do pai no remote antes de fixar a base.
	runTestGit(t, repo, "branch", "-f", parentBranch, parentHead+"~1")
	runTestGit(t, repo, "update-ref", "refs/remotes/origin/"+parentBranch, parentHead+"~1")

	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()
	seam := installPRSeam(p, "https://github.com/owner/repo/pull/300")
	res, err := p.Run(ctx, task, ref, "", Options{
		AutoApprove:      true,
		DisableWriteBack: true,
		Stack: &StackRequest{
			ParentTaskID: "A",
			ParentRunID:  "run-a",
			ParentBranch: parentBranch,
		},
	})
	if !errors.Is(err, ErrDeliveryPending) || res == nil || res.Status != "paused" {
		t.Fatalf("Run = %+v, %v; esperado paused/ErrDeliveryPending", res, err)
	}
	run, err := LoadRun(cfg, res.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if run.BaseBranch != parentBranch || run.BaseCommit != parentHead {
		t.Fatalf("base = %q/%q, esperado %q/%q", run.BaseBranch, run.BaseCommit, parentBranch, parentHead)
	}
	if run.StackParent == nil || run.StackParent.TaskID != "A" || run.StackParent.RunID != "run-a" || !run.Stacked {
		t.Fatalf("stack state = %+v stacked=%v", run.StackParent, run.Stacked)
	}
	if run.StackRetargetBase != "" || run.StackSyncPending || run.StackResumePending || run.StackMismerged {
		t.Fatalf("flags de pilha deveriam nascer zeradas: %+v", run)
	}
	head := strings.TrimSpace(runTestGit(t, run.Worktree, "rev-parse", "HEAD"))
	baseOfParent := strings.TrimSpace(runTestGit(t, run.Worktree, "rev-parse", head+"~1"))
	if baseOfParent != parentHead {
		t.Fatalf("worktree nasceu em %q, esperado head remoto do pai %q (HEAD=%q)", baseOfParent, parentHead, head)
	}
	if seam.Calls != 1 || seam.Base != parentBranch {
		t.Fatalf("createPR base = %q calls=%d, esperado %q", seam.Base, seam.Calls, parentBranch)
	}
	events := readEvents(t, cfg, run.ID)
	found := false
	for _, event := range events {
		if event["name"] != "stack.started" {
			continue
		}
		found = true
		if event["parent_task_id"] != "A" || event["parent_run_id"] != "run-a" || event["parent_branch"] != parentBranch || event["base_commit"] != parentHead || event["child_branch"] != run.Branch {
			t.Fatalf("stack.started = %+v", event)
		}
	}
	if !found {
		t.Fatalf("stack.started ausente: %+v", events)
	}
}

func TestRunStackedCreationRestrictedRefspecFetchesParent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cfg, ref, task, repo := newStackedProject(t, MergeModeManual)
	parentBranch := "aiw/parent-branch"
	runTestGit(t, repo, "checkout", "-b", parentBranch)
	writeTestFile(t, filepath.Join(repo, "parent.txt"), "pai\n")
	runTestGit(t, repo, "add", "-A")
	runTestGit(t, repo, "commit", "-m", "commit do pai")
	parentHead := strings.TrimSpace(runTestGit(t, repo, "rev-parse", "HEAD"))
	runTestGit(t, repo, "push", "-u", "origin", parentBranch)
	runTestGit(t, repo, "checkout", "main")
	runTestGit(t, repo, "config", "--replace-all", "remote.origin.fetch", "+refs/heads/main:refs/remotes/origin/main")
	runTestGit(t, repo, "branch", "-f", parentBranch, parentHead+"~1")
	runTestGit(t, repo, "update-ref", "refs/remotes/origin/"+parentBranch, parentHead+"~1")
	beforeConfig := strings.TrimSpace(runTestGit(t, repo, "config", "--get-all", "remote.origin.fetch"))

	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()
	seam := installPRSeam(p, "https://github.com/owner/repo/pull/301")
	res, err := p.Run(ctx, task, ref, "", Options{
		AutoApprove:      true,
		DisableWriteBack: true,
		Stack: &StackRequest{
			ParentTaskID: "A",
			ParentRunID:  "run-a",
			ParentBranch: parentBranch,
		},
	})
	if !errors.Is(err, ErrDeliveryPending) || res == nil || res.Status != "paused" {
		t.Fatalf("Run = %+v, %v; esperado paused/ErrDeliveryPending", res, err)
	}
	run, err := LoadRun(cfg, res.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if run.BaseBranch != parentBranch || run.BaseCommit != parentHead {
		t.Fatalf("base = %q/%q, esperado %q/%q", run.BaseBranch, run.BaseCommit, parentBranch, parentHead)
	}
	head := strings.TrimSpace(runTestGit(t, run.Worktree, "rev-parse", "HEAD"))
	baseOfParent := strings.TrimSpace(runTestGit(t, run.Worktree, "rev-parse", head+"~1"))
	if baseOfParent != parentHead {
		t.Fatalf("worktree nasceu em %q, esperado head remoto do pai %q (HEAD=%q)", baseOfParent, parentHead, head)
	}
	if seam.Calls != 1 || seam.Base != parentBranch {
		t.Fatalf("createPR base = %q calls=%d, esperado %q", seam.Base, seam.Calls, parentBranch)
	}
	if afterConfig := strings.TrimSpace(runTestGit(t, repo, "config", "--get-all", "remote.origin.fetch")); afterConfig != beforeConfig {
		t.Fatalf("remote.origin.fetch mudou: %q -> %q", beforeConfig, afterConfig)
	}
}

func TestRunStackedRequiresRemoteAndParentBranch(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cfg, ref, task, repo := newStackedProject(t, MergeModeManual)
	runTestGit(t, repo, "checkout", "-b", "aiw/parent-branch")
	writeTestFile(t, filepath.Join(repo, "parent.txt"), "pai\n")
	runTestGit(t, repo, "add", "-A")
	runTestGit(t, repo, "commit", "-m", "commit do pai")
	runTestGit(t, repo, "push", "-u", "origin", "aiw/parent-branch")
	runTestGit(t, repo, "checkout", "main")

	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()
	_, err := p.Run(ctx, task, ref, "", Options{AutoApprove: true, DisableWriteBack: true, Stack: &StackRequest{ParentTaskID: "A", ParentRunID: "run-a", ParentBranch: "inexistente"}})
	if err == nil {
		t.Fatal("branch do pai inexistente deveria falhar")
	}
	entries, _ := os.ReadDir(cfg.RunsDir())
	if len(entries) != 0 {
		t.Fatalf("run não deveria ser criada em falha de fetch: %v", entries)
	}

	cfg2, ref2, task2, repo2 := newStackedProject(t, MergeModeManual)
	runTestGit(t, repo2, "checkout", "-b", "aiw/parent-branch")
	writeTestFile(t, filepath.Join(repo2, "parent.txt"), "pai\n")
	runTestGit(t, repo2, "add", "-A")
	runTestGit(t, repo2, "commit", "-m", "commit do pai")
	runTestGit(t, repo2, "push", "-u", "origin", "aiw/parent-branch")
	runTestGit(t, repo2, "checkout", "main")
	cfg2.Codebase.Remote = ""
	p2 := New(cfg2)
	p2.Telemetry = telemetry.NewRecorder()
	_, err = p2.Run(ctx, task2, ref2, "", Options{AutoApprove: true, DisableWriteBack: true, Stack: &StackRequest{ParentTaskID: "A", ParentRunID: "run-a", ParentBranch: "aiw/parent-branch"}})
	if err == nil || !strings.Contains(err.Error(), "remote") {
		t.Fatalf("Stack sem remote deveria falhar: %v", err)
	}
}

func TestStackMergeLockPreventsMergeAllModes(t *testing.T) {
	t.Parallel()
	variants := []struct {
		name  string
		apply func(*RunState)
	}{
		{"parent", func(run *RunState) { run.StackParent = &StackParentState{TaskID: "A", RunID: "run-a"} }},
		{"retarget", func(run *RunState) { run.StackRetargetBase = "main" }},
		{"sync_pending", func(run *RunState) { run.StackSyncPending = true }},
	}
	for _, merge := range []string{MergeModeAuto, MergeModeDelegated, MergeModeManual} {
		for _, variant := range variants {
			t.Run(merge+"/"+variant.name, func(t *testing.T) {
				var p *Pipeline
				var cfg *config.Config
				var run *RunState
				var seam *mergeSeamCapture
				var stub *stubCIProvider
				switch merge {
				case MergeModeManual:
					root, cfg2, ref, task := setupProject(t, "    spec: auto\n    plan: auto\n")
					_ = root
					cfg = cfg2
					cfg.Delivery.Mode = DeliveryModePR
					cfg.Delivery.Merge = MergeModeManual
					cfg.Delivery.RequireCI = boolPtr(false)
					cfg.Codebase.Branch = "main"
					run, _ = seedDeliveryRun(t, cfg, task, ref, "run-lock-manual-"+variant.name, DeliveryModePR)
					run.PRURL = "https://github.com/owner/repo/pull/77"
					run.CodebaseRemote = "origin"
					run.CodebaseProvider = "github"
					run.Delivery = &DeliveryState{Provider: "github", Kind: "pull_request", URL: run.PRURL, Branch: run.Branch, Status: DeliveryStatusManualReview}
					stub = &stubCIProvider{Status: prStatus{State: "OPEN", Mergeable: "MERGEABLE", ReviewDecision: "APPROVED"}}
					p = New(cfg)
					p.Telemetry = telemetry.NewRecorder()
					p.CheckProvider = stub
					seam = installMergeSeam(p)
				default:
					p, cfg, run, seam, stub = newMergeModeFixture(t, merge, "run-lock-"+merge+"-"+variant.name)
					stub.Status = prStatus{State: "OPEN", Mergeable: "MERGEABLE", ReviewDecision: "APPROVED"}
					if merge == MergeModeDelegated {
						run.Delivery.Status = DeliveryStatusPRReview
					}
				}
				_ = cfg
				variant.apply(run)
				if err := SaveRun(p.Cfg, run); err != nil {
					t.Fatal(err)
				}
				switch merge {
				case MergeModeAuto:
					err := p.MergePR(context.Background(), run.ID)
					if !errors.Is(err, ErrDeliveryPending) {
						t.Fatalf("MergePR auto = %v; esperado ErrDeliveryPending", err)
					}
					if err := p.awaitAndMergePR(context.Background(), run, nil, 0, false); !errors.Is(err, ErrDeliveryPending) {
						t.Fatalf("awaitAndMergePR = %v; esperado ErrDeliveryPending", err)
					}
				case MergeModeDelegated:
					if _, err := p.PollDelivery(context.Background(), run.ID); err != nil {
						t.Fatalf("PollDelivery delegated: %v", err)
					}
				case MergeModeManual:
					if _, err := p.PollDelivery(context.Background(), run.ID); err != nil {
						t.Fatalf("PollDelivery manual: %v", err)
					}
				}
				if len(seam.mergeCalls()) != 0 {
					t.Fatalf("gh pr merge/--auto chamado com pilha ativa: %+v", seam.mergeCalls())
				}
				loaded, err := LoadRun(p.Cfg, run.ID)
				if err != nil {
					t.Fatal(err)
				}
				if loaded.PRMerged || loaded.Status == "succeeded" {
					t.Fatalf("run não poderia concluir com pilha ativa: %+v", loaded)
				}
				if merge == MergeModeDelegated && loaded.Delivery != nil && loaded.Delivery.Status != DeliveryStatusPRReview {
					t.Fatalf("delegated deveria manter pr_review: %+v", loaded.Delivery)
				}
				if merge == MergeModeManual && loaded.Delivery != nil && loaded.Delivery.Status != DeliveryStatusWaitingCI {
					t.Fatalf("manual com pilha bloqueada deveria aguardar CI: %+v", loaded.Delivery)
				}
			})
		}
	}
	// Depois de limpar a pilha o fluxo volta a agir normalmente.
	p, _, run, seam, _ := newMergeModeFixture(t, MergeModeAuto, "run-lock-clear")
	if err := p.MergePR(context.Background(), run.ID); err != nil {
		t.Fatalf("MergePR sem pilha: %v", err)
	}
	if len(seam.mergeCalls()) != 1 {
		t.Fatalf("merge normal deveria ocorrer: %+v", seam.mergeCalls())
	}
}

type stackedSyncFixture struct {
	cfg           *config.Config
	p             *Pipeline
	run           *RunState
	repo          string
	origin        string
	childHead     string
	parentNewHead string
}

func newStackedSyncFixture(t *testing.T, merge string, conflict bool) *stackedSyncFixture {
	t.Helper()
	ctx := context.Background()
	base := t.TempDir()
	origin := filepath.Join(base, "origin.git")
	runGitTest(t, base, "init", "--bare", origin)
	repo := filepath.Join(base, "repo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, repo, "init", "-b", "main")
	runGitTest(t, repo, "config", "user.email", "test@example.com")
	runGitTest(t, repo, "config", "user.name", "Test")
	writeBranchSyncFile(t, filepath.Join(repo, "shared.txt"), "base\n")
	commitAllTest(t, repo, "initial")
	runGitTest(t, repo, "remote", "add", "origin", origin)
	runGitTest(t, repo, "push", "-u", "origin", "main")
	runGitTest(t, repo, "remote", "set-head", "origin", "main")

	parentBranch := "aiw/parent"
	runGitTest(t, repo, "checkout", "-b", parentBranch)
	writeBranchSyncFile(t, filepath.Join(repo, "parent.txt"), "pai\n")
	commitAllTest(t, repo, "parent base")
	parentBase := strings.TrimSpace(runGitTest(t, repo, "rev-parse", "HEAD"))
	runGitTest(t, repo, "push", "-u", "origin", parentBranch)
	runGitTest(t, repo, "checkout", "main")

	cfg := &config.Config{
		Root:     repo,
		Defaults: config.Defaults{ClaimTTL: config.Duration(time.Hour)},
		Codebase: config.CodebaseConfig{
			Path:         repo,
			Branch:       "main",
			Remote:       "origin",
			TestCommands: []string{"true"},
		},
		Sources: map[string]config.SourceConfig{"folder": {Driver: "folder"}},
		Delivery: config.DeliveryConfig{
			Merge:            merge,
			RequireCI:        boolPtr(false),
			ExternalReview:   "ignore",
			ResolveConflicts: "off",
		},
	}
	runID := "run-child-" + merge
	wt, err := worktree.CreateWithBranch(ctx, repo, cfg.DataDir(), runID, parentBase, "aiw/child-"+merge)
	if err != nil {
		t.Fatal(err)
	}
	wt.Remote = "origin"
	if conflict {
		writeBranchSyncFile(t, filepath.Join(wt.Path, "shared.txt"), "child\n")
	} else {
		writeBranchSyncFile(t, filepath.Join(wt.Path, "child.txt"), "filho\n")
	}
	runGitTest(t, wt.Path, "add", "-A")
	runGitTest(t, wt.Path, "commit", "-m", "child change")
	if err := wt.Push(ctx); err != nil {
		t.Fatal(err)
	}
	childHead, err := wt.Head(ctx)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	run := &RunState{
		ID:               runID,
		Task:             source.Task{Source: "folder", ExternalID: "child", Title: "Filho", ClaimKey: "folder:child"},
		Source:           "folder",
		Ref:              source.Ref{Source: "folder", ID: "child", ClaimKey: "folder:child"},
		Repo:             repo,
		Worktree:         wt.Path,
		Branch:           wt.Branch,
		BaseCommit:       parentBase,
		BaseBranch:       parentBranch,
		CodebaseRemote:   "origin",
		CodebaseProvider: "github",
		DeliveryMode:     DeliveryModePR,
		Status:           "paused",
		Stage:            "deliver",
		PRURL:            "https://github.com/owner/repo/pull/200",
		StackParent:      &StackParentState{TaskID: "parent", RunID: "run-parent"},
		Stacked:          true,
		StackSyncPending: true,
		Delivery: &DeliveryState{
			Provider:           "github",
			Kind:               "pull_request",
			URL:                "https://github.com/owner/repo/pull/200",
			Branch:             wt.Branch,
			Status:             deliveryStatusForMerge(merge),
			AutoMergeEnabled:   merge == MergeModeDelegated,
			AutoMergeMethod:    "squash",
			AutoMergeEnabledAt: now,
		},
		Gates:     map[string]string{"spec": "approved", "plan": "approved"},
		Artifacts: map[string]string{},
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}

	runGitTest(t, repo, "checkout", parentBranch)
	if conflict {
		writeBranchSyncFile(t, filepath.Join(repo, "shared.txt"), "parent\n")
		runGitTest(t, repo, "add", "shared.txt")
	} else {
		writeBranchSyncFile(t, filepath.Join(repo, "parent2.txt"), "pai novo\n")
		runGitTest(t, repo, "add", "parent2.txt")
	}
	runGitTest(t, repo, "commit", "-m", "parent advance")
	parentNewHead := strings.TrimSpace(runGitTest(t, repo, "rev-parse", "HEAD"))
	runGitTest(t, repo, "push", "origin", parentBranch)
	runGitTest(t, repo, "checkout", "main")

	setupFakePRGH(t, prStatus{State: "OPEN", Mergeable: "MERGEABLE", BaseRefName: parentBranch})
	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()
	p.CheckProvider = &stubCIProvider{StatusFn: func(_ context.Context, run *RunState) (prStatus, error) {
		if run != nil && run.ID == runID {
			return prStatus{State: "OPEN", Mergeable: "MERGEABLE", BaseRefName: parentBranch}, nil
		}
		return prStatus{State: "OPEN", Mergeable: "MERGEABLE", BaseRefName: "main"}, nil
	}}
	return &stackedSyncFixture{cfg: cfg, p: p, run: run, repo: repo, origin: origin, childHead: strings.TrimSpace(childHead), parentNewHead: parentNewHead}
}

func TestStackedSyncBranchMergePushAndDeliveryTransition(t *testing.T) {
	for _, merge := range []string{MergeModeManual, MergeModeDelegated, MergeModeAuto} {
		t.Run(merge, func(t *testing.T) {
			ctx := context.Background()
			f := newStackedSyncFixture(t, merge, false)
			res, err := f.p.SyncBranch(ctx, f.run.ID, SyncBranchOptions{Strategy: SyncBranchMerge, StackPropagation: true})
			if err != nil {
				t.Fatalf("SyncBranch: %v", err)
			}
			if res.Result != "synced" || !res.Pushed || res.Force {
				t.Fatalf("result = %+v", res)
			}
			local, _ := LoadRun(f.cfg, f.run.ID)
			wt := &worktree.Worktree{Repo: local.Repo, Path: local.Worktree, Branch: local.Branch, BaseCommit: local.BaseCommit, Remote: "origin"}
			contains, err := wt.Contains(ctx, f.parentNewHead)
			if err != nil || !contains {
				t.Fatalf("worktree não contém commit do pai: %v %v", contains, err)
			}
			containsOld, err := wt.Contains(ctx, f.childHead)
			if err != nil || !containsOld {
				t.Fatalf("histórico do filho perdido (force-push?): %v %v", containsOld, err)
			}
			parents := strings.Fields(runGitTest(t, local.Worktree, "rev-list", "--parents", "-n", "1", res.NewHead))
			if len(parents) < 3 {
				t.Fatalf("merge commit deveria ter 2 pais: %v", parents)
			}
			remoteHead := strings.TrimSpace(runGitTest(t, f.cfg.Root, "ls-remote", "origin", "refs/heads/"+local.Branch))
			if fields := strings.Fields(remoteHead); len(fields) == 0 || fields[0] != res.NewHead {
				t.Fatalf("head remoto = %q, esperado %q", remoteHead, res.NewHead)
			}
			if local.StackSyncPending {
				t.Fatal("StackSyncPending deveria ser limpo")
			}
			if local.StackParent == nil {
				t.Fatal("StackParent deveria permanecer até merge do pai")
			}
			if local.Delivery == nil {
				t.Fatal("delivery ausente")
			}
			switch merge {
			case MergeModeManual:
				if local.Delivery.Status != DeliveryStatusAwaitingReview {
					t.Fatalf("manual delivery = %q", local.Delivery.Status)
				}
				if ok, reason := DeliveryPollEligible(local, MergeModeManual); !ok {
					t.Fatalf("manual não elegível: %s", reason)
				}
			case MergeModeDelegated:
				if local.Delivery.Status != DeliveryStatusPRReview || local.Delivery.AutoMergeEnabled || local.Delivery.AutoMergeMethod != "" || !local.Delivery.AutoMergeEnabledAt.IsZero() {
					t.Fatalf("delegated delivery = %+v", local.Delivery)
				}
				if ok, reason := DeliveryPollEligible(local, MergeModeDelegated); !ok {
					t.Fatalf("delegated não elegível: %s", reason)
				}
			case MergeModeAuto:
				if local.Delivery.Status != "waiting_ci" || local.StackResumePending {
					t.Fatalf("auto delivery = %+v resume=%v", local.Delivery, local.StackResumePending)
				}
			}
			events := readEvents(t, f.cfg, f.run.ID)
			if indexOfEvent(events, "stack.synced") < 0 {
				t.Fatalf("stack.synced ausente: %+v", events)
			}
		})
	}
	if _, err := New(&config.Config{Delivery: config.DeliveryConfig{Merge: MergeModeAuto}}).SyncBranch(context.Background(), "missing", SyncBranchOptions{Strategy: SyncBranchMerge, Force: true, StackPropagation: true}); err == nil {
		t.Fatal("stack sync com force deveria ser rejeitado")
	}
}

func TestStackedSyncBranchConflictNoPush(t *testing.T) {
	ctx := context.Background()
	f := newStackedSyncFixture(t, MergeModeManual, true)
	_, err := f.p.SyncBranch(ctx, f.run.ID, SyncBranchOptions{Strategy: SyncBranchMerge, StackPropagation: true})
	if err == nil {
		t.Fatal("conflito deveria retornar erro")
	}
	run, err := LoadRun(f.cfg, f.run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if run.Status != "needs_input" || run.Error == "" {
		t.Fatalf("run = %+v", run)
	}
	if run.BranchSync == nil || run.BranchSync.Status != "conflict" {
		t.Fatalf("BranchSync = %+v", run.BranchSync)
	}
	if run.BaseSync == nil || run.BaseSync.Status != "conflict" {
		t.Fatalf("BaseSync = %+v", run.BaseSync)
	}
	if run.StackParent == nil || !run.StackSyncPending {
		t.Fatalf("vínculo de pilha deveria permanecer: %+v", run)
	}
	head := strings.TrimSpace(runTestGit(t, run.Worktree, "rev-parse", "HEAD"))
	if head != f.childHead {
		t.Fatalf("HEAD local = %q, esperado reset para %q", head, f.childHead)
	}
	remote := strings.Fields(runGitTest(t, f.cfg.Root, "ls-remote", "origin", "refs/heads/"+run.Branch))
	if len(remote) == 0 || remote[0] != f.childHead {
		t.Fatalf("head remoto mudou em conflito: %v (esperado %q)", remote, f.childHead)
	}
	events := readEvents(t, f.cfg, f.run.ID)
	if indexOfEvent(events, "branch.sync.conflict") < 0 || indexOfEvent(events, "base.conflict") < 0 {
		t.Fatalf("eventos de conflito ausentes: %+v", events)
	}
}

func TestCompleteStackPropagationDeliveryTransitions(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		merge        string
		status       string
		wantStatus   string
		wantResume   bool
		wantEligible bool
	}{
		{MergeModeManual, "waiting_ci", DeliveryStatusAwaitingReview, false, true},
		{MergeModeDelegated, "pr_review", DeliveryStatusPRReview, false, true},
		{MergeModeAuto, "waiting_ci", "waiting_ci", true, false},
	} {
		t.Run(tc.merge, func(t *testing.T) {
			cfg := &config.Config{Root: t.TempDir(), Codebase: config.CodebaseConfig{Branch: "main"}, Delivery: config.DeliveryConfig{Merge: tc.merge}}
			run := &RunState{
				ID:               "run-complete-" + tc.merge,
				Task:             source.Task{Source: "folder", ExternalID: "child-" + tc.merge},
				Source:           "folder",
				Repo:             cfg.Root,
				Worktree:         "",
				Branch:           "aiw/child",
				BaseBranch:       "main",
				DeliveryMode:     DeliveryModePR,
				PRURL:            "https://github.com/owner/repo/pull/9",
				Status:           "paused",
				Stage:            "deliver",
				Stacked:          true,
				StackSyncPending: true,
				Delivery:         &DeliveryState{Provider: "github", Kind: "pull_request", URL: "https://github.com/owner/repo/pull/9", Branch: "aiw/child", Status: tc.status},
			}
			if tc.merge == MergeModeDelegated {
				run.Delivery.AutoMergeEnabled = true
				run.Delivery.AutoMergeMethod = "squash"
				run.Delivery.AutoMergeEnabledAt = time.Now().UTC()
			}
			if err := SaveRun(cfg, run); err != nil {
				t.Fatal(err)
			}
			p := New(cfg)
			p.Telemetry = telemetry.NewRecorder()
			if err := p.CompleteStackPropagation(context.Background(), run.ID); err != nil {
				t.Fatalf("CompleteStackPropagation: %v", err)
			}
			loaded, err := LoadRun(cfg, run.ID)
			if err != nil {
				t.Fatal(err)
			}
			if loaded.StackSyncPending || loaded.StackResumePending != tc.wantResume {
				t.Fatalf("flags = pending:%v resume:%v", loaded.StackSyncPending, loaded.StackResumePending)
			}
			if loaded.Delivery == nil || loaded.Delivery.Status != tc.wantStatus {
				t.Fatalf("delivery = %+v", loaded.Delivery)
			}
			if tc.merge == MergeModeDelegated && (loaded.Delivery.AutoMergeEnabled || loaded.Delivery.AutoMergeMethod != "" || !loaded.Delivery.AutoMergeEnabledAt.IsZero()) {
				t.Fatalf("delegated deveria limpar auto-merge: %+v", loaded.Delivery)
			}
			if tc.wantEligible {
				if ok, reason := DeliveryPollEligible(loaded, tc.merge); !ok {
					t.Fatalf("não elegível: %s", reason)
				}
			}
			if tc.merge == MergeModeDelegated {
				cfg.Delivery.RequireCI = boolPtr(false)
				stub := &stubCIProvider{Status: prStatus{State: "OPEN", Mergeable: "MERGEABLE", ReviewDecision: "APPROVED"}}
				p.CheckProvider = stub
				seam := installMergeSeam(p)
				if _, err := p.PollDelivery(context.Background(), run.ID); err != nil {
					t.Fatalf("PollDelivery pós-sync: %v", err)
				}
				calls := seam.mergeCalls()
				if len(calls) != 1 || !strings.Contains(strings.Join(calls[0], " "), "--auto") {
					t.Fatalf("delegated deveria armar auto-merge uma vez: %+v", calls)
				}
			}
			events := readEvents(t, cfg, run.ID)
			found := false
			for _, event := range events {
				if event["name"] == "stack.synced" && event["already_current"] == true {
					found = true
				}
			}
			if !found {
				t.Fatalf("stack.synced already_current ausente: %+v", events)
			}
		})
	}
	// auto com StackParent ainda ativo não marca resume pendente.
	cfg := &config.Config{Root: t.TempDir(), Codebase: config.CodebaseConfig{Branch: "main"}, Delivery: config.DeliveryConfig{Merge: MergeModeAuto}}
	run := &RunState{ID: "run-auto-parent", Status: "paused", Stage: "deliver", DeliveryMode: DeliveryModePR, PRURL: "https://x/1", StackParent: &StackParentState{TaskID: "A", RunID: "run-a"}, Delivery: &DeliveryState{Status: "waiting_ci"}}
	p := New(cfg)
	p.updateDeliveryAfterStackSync(run)
	if run.StackResumePending {
		t.Fatal("com StackParent ativo não deveria marcar StackResumePending")
	}
}

func TestParentMergedRetargetsChildAcrossPaths(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, merge := range []string{MergeModeManual, MergeModeDelegated} {
		t.Run("PollDelivery/"+merge, func(t *testing.T) {
			f := newStackedPair(t, merge, "run-poll-parent-"+merge, "run-poll-child-"+merge)
			f.stub.StatusFn = func(_ context.Context, run *RunState) (prStatus, error) {
				if run.ID == f.parent.ID {
					return prStatus{State: "MERGED", Mergeable: "MERGEABLE", BaseRefName: "main"}, nil
				}
				return prStatus{State: "OPEN", Mergeable: "MERGEABLE", BaseRefName: f.parent.Branch}, nil
			}
			if _, err := f.p.PollDelivery(ctx, f.parent.ID); err != nil {
				t.Fatalf("PollDelivery: %v", err)
			}
			f.assertRetargeted(t, false)
		})
	}
	for _, merge := range []string{MergeModeManual, MergeModeDelegated, MergeModeAuto} {
		t.Run("MergePR/"+merge, func(t *testing.T) {
			f := newStackedPair(t, merge, "run-merge-parent-"+merge, "run-merge-child-"+merge)
			f.stub.StatusFn = func(_ context.Context, run *RunState) (prStatus, error) {
				if run.ID == f.parent.ID {
					return prStatus{State: "MERGED", Mergeable: "MERGEABLE", BaseRefName: "main"}, nil
				}
				return prStatus{State: "OPEN", Mergeable: "MERGEABLE", BaseRefName: f.parent.Branch}, nil
			}
			if err := f.p.MergePR(ctx, f.parent.ID); err != nil {
				t.Fatalf("MergePR: %v", err)
			}
			f.assertRetargeted(t, false)
		})
	}
	t.Run("awaitAndMergePR/auto", func(t *testing.T) {
		f := newStackedPair(t, MergeModeAuto, "run-await-parent", "run-await-child")
		f.stub.StatusFn = func(_ context.Context, run *RunState) (prStatus, error) {
			if run.ID == f.parent.ID {
				return prStatus{State: "MERGED", Mergeable: "MERGEABLE", BaseRefName: "main"}, nil
			}
			return prStatus{State: "OPEN", Mergeable: "MERGEABLE", BaseRefName: f.parent.Branch}, nil
		}
		if err := f.p.awaitAndMergePR(ctx, f.parent, nil, 0, false); err != nil {
			t.Fatalf("awaitAndMergePR: %v", err)
		}
		f.assertRetargeted(t, false)
	})
}

func (f *stackedPair) assertRetargeted(t *testing.T, skipped bool) {
	t.Helper()
	child, err := LoadRun(f.cfg, f.child.ID)
	if err != nil {
		t.Fatal(err)
	}
	if child.BaseBranch != "main" || child.StackParent != nil || child.StackRetargetBase != "" || !child.StackSyncPending || !child.Stacked {
		t.Fatalf("child não retargetado: %+v", child)
	}
	calls := f.edits.snapshot()
	if skipped {
		if len(calls) != 0 {
			t.Fatalf("gh pr edit não deveria ser chamado: %+v", calls)
		}
	} else if len(calls) != 1 || calls[0].Base != "main" || calls[0].PRURL != f.child.PRURL {
		t.Fatalf("chamadas gh pr edit = %+v", calls)
	}
	events := readEvents(t, f.cfg, f.child.ID)
	found := false
	for _, event := range events {
		if event["name"] != "stack.retargeted" {
			continue
		}
		found = true
		if event["new_base"] != "main" || event["old_base"] != f.parent.Branch || event["skipped"] != skipped {
			t.Fatalf("stack.retargeted = %+v", event)
		}
	}
	if !found {
		t.Fatalf("stack.retargeted ausente: %+v", events)
	}
}

func TestRetargetIdempotentWithoutPRAndRetryOnFailure(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	t.Run("host ja retargetou pula edit", func(t *testing.T) {
		f := newStackedPair(t, MergeModeManual, "run-p1", "run-c1")
		f.stub.StatusFn = func(_ context.Context, run *RunState) (prStatus, error) {
			if run.ID == f.parent.ID {
				return prStatus{State: "MERGED", BaseRefName: "main"}, nil
			}
			return prStatus{State: "OPEN", BaseRefName: "main"}, nil
		}
		if _, err := f.p.recordPRMerged(ctx, f.parent, prStatus{State: "MERGED", BaseRefName: "main"}); err != nil {
			t.Fatal(err)
		}
		f.assertRetargeted(t, true)
	})
	t.Run("filho sem PR troca base sem edit", func(t *testing.T) {
		f := newStackedPair(t, MergeModeManual, "run-p2", "run-c2")
		f.child.PRURL = ""
		f.child.Delivery = nil
		if err := SaveRun(f.cfg, f.child); err != nil {
			t.Fatal(err)
		}
		if _, err := f.p.recordPRMerged(ctx, f.parent, prStatus{State: "MERGED", BaseRefName: "main"}); err != nil {
			t.Fatal(err)
		}
		child, _ := LoadRun(f.cfg, f.child.ID)
		if child.BaseBranch != "main" || child.StackParent != nil || !child.StackSyncPending {
			t.Fatalf("child = %+v", child)
		}
		if calls := f.edits.snapshot(); len(calls) != 0 {
			t.Fatalf("edit chamado sem PR: %+v", calls)
		}
	})
	t.Run("falha no edit persiste pendencia e retry conclui", func(t *testing.T) {
		f := newStackedPair(t, MergeModeManual, "run-p3", "run-c3")
		f.edits.err = errors.New("host indisponível")
		if _, err := f.p.recordPRMerged(ctx, f.parent, prStatus{State: "MERGED", BaseRefName: "main"}); err != nil {
			t.Fatal(err)
		}
		child, _ := LoadRun(f.cfg, f.child.ID)
		if child.StackParent == nil || child.StackRetargetBase != "main" || child.BaseBranch == "main" || !child.Stacked {
			t.Fatalf("falha deveria manter vínculo/retarget: %+v", child)
		}
		if len(f.edits.snapshot()) != 1 {
			t.Fatalf("edit deveria ter sido chamado uma vez: %+v", f.edits.snapshot())
		}
		f.edits.mu.Lock()
		f.edits.err = nil
		f.edits.calls = nil
		f.edits.mu.Unlock()
		f.p.RetryPendingStackRetargets(ctx)
		f.assertRetargeted(t, false)
		if len(f.edits.snapshot()) != 1 {
			t.Fatalf("retry deveria chamar edit uma vez após limpar contador: %+v", f.edits.snapshot())
		}
	})
}

func TestRecordPRClosedNotifiesChildrenAcrossPaths(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, merge := range []string{MergeModeManual, MergeModeDelegated} {
		t.Run("PollDelivery/"+merge, func(t *testing.T) {
			f := newStackedPair(t, merge, "run-close-poll-p-"+merge, "run-close-poll-c-"+merge)
			f.stub.StatusFn = func(_ context.Context, run *RunState) (prStatus, error) {
				if run.ID == f.parent.ID {
					return prStatus{State: "CLOSED", Mergeable: "UNKNOWN"}, nil
				}
				return prStatus{State: "OPEN", BaseRefName: f.parent.Branch}, nil
			}
			if _, err := f.p.PollDelivery(ctx, f.parent.ID); err != nil {
				t.Fatalf("PollDelivery: %v", err)
			}
			f.assertChildClosed(t)
			// idempotente
			if _, err := f.p.PollDelivery(ctx, f.parent.ID); err != nil {
				t.Fatalf("segundo PollDelivery: %v", err)
			}
			count := 0
			for _, event := range readEvents(t, f.cfg, f.child.ID) {
				if event["name"] == "stack.parent_closed" {
					count++
				}
			}
			if count != 1 {
				t.Fatalf("stack.parent_closed duplicado: %d", count)
			}
		})
	}
	for _, merge := range []string{MergeModeManual, MergeModeDelegated, MergeModeAuto} {
		t.Run("MergePR/"+merge, func(t *testing.T) {
			f := newStackedPair(t, merge, "run-close-merge-p-"+merge, "run-close-merge-c-"+merge)
			f.stub.StatusFn = func(_ context.Context, run *RunState) (prStatus, error) {
				if run.ID == f.parent.ID {
					return prStatus{State: "CLOSED", Mergeable: "UNKNOWN"}, nil
				}
				return prStatus{State: "OPEN", BaseRefName: f.parent.Branch}, nil
			}
			err := f.p.MergePR(ctx, f.parent.ID)
			if merge != MergeModeAuto && !errors.Is(err, ErrDeliveryPending) {
				t.Fatalf("MergePR CLOSED = %v; esperado pendência", err)
			}
			if merge == MergeModeAuto && !errors.Is(err, ErrDeliveryPending) {
				t.Fatalf("MergePR auto CLOSED = %v; esperado pendência", err)
			}
			f.assertChildClosed(t)
		})
	}
	t.Run("awaitAndMergePR/auto", func(t *testing.T) {
		f := newStackedPair(t, MergeModeAuto, "run-close-await-p", "run-close-await-c")
		f.stub.StatusFn = func(_ context.Context, run *RunState) (prStatus, error) {
			if run.ID == f.parent.ID {
				return prStatus{State: "CLOSED", Mergeable: "UNKNOWN"}, nil
			}
			return prStatus{State: "OPEN", BaseRefName: f.parent.Branch}, nil
		}
		if err := f.p.awaitAndMergePR(ctx, f.parent, nil, 0, false); !errors.Is(err, ErrDeliveryPending) {
			t.Fatalf("awaitAndMergePR CLOSED = %v; esperado pendência", err)
		}
		f.assertChildClosed(t)
	})
}

func (f *stackedPair) assertChildClosed(t *testing.T) {
	t.Helper()
	child, err := LoadRun(f.cfg, f.child.ID)
	if err != nil {
		t.Fatal(err)
	}
	if child.Status != "needs_input" || !strings.Contains(child.Error, "fechado sem merge") || !strings.Contains(child.Error, f.parent.Task.ExternalID) {
		t.Fatalf("child = %+v", child)
	}
	if child.StackParent == nil || child.StackParent.RunID != f.parent.ID || child.BaseBranch != f.parent.Branch {
		t.Fatalf("vínculo/base alterados: %+v", child)
	}
	if calls := f.edits.snapshot(); len(calls) != 0 {
		t.Fatalf("não deveria chamar gh pr edit: %+v", calls)
	}
	events := readEvents(t, f.cfg, f.child.ID)
	found := false
	for _, event := range events {
		if event["name"] == "stack.parent_closed" {
			found = true
			if event["parent_run_id"] != f.parent.ID || event["state"] != "CLOSED" {
				t.Fatalf("stack.parent_closed = %+v", event)
			}
		}
	}
	if !found {
		t.Fatalf("stack.parent_closed ausente: %+v", events)
	}
}

func TestStackedChildMismergeNeedsInputWithoutMarkDone(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	setup := func(t *testing.T, merge string) (*Pipeline, *config.Config, *RunState, *pollWriteBackSource, *editBaseRecorder) {
		t.Helper()
		_, cfg, ref, task := setupProject(t, "    spec: auto\n    plan: auto\n")
		cfg.Delivery.Mode = DeliveryModePR
		cfg.Delivery.Merge = merge
		cfg.Delivery.RequireCI = boolPtr(false)
		cfg.Codebase.Branch = "main"
		run, _ := seedDeliveryRun(t, cfg, task, ref, "run-mismerge-"+merge, DeliveryModePR)
		run.PRURL = "https://github.com/owner/repo/pull/55"
		run.CodebaseRemote = "origin"
		run.CodebaseProvider = "github"
		run.Stacked = true
		run.BaseBranch = "aiw/parent"
		run.Delivery = &DeliveryState{Provider: "github", Kind: "pull_request", URL: run.PRURL, Branch: run.Branch, Status: deliveryStatusForMerge(merge)}
		if err := SaveRun(cfg, run); err != nil {
			t.Fatal(err)
		}
		child := &RunState{
			ID:          "run-mismerge-child-" + merge,
			Task:        source.Task{Source: "folder", ExternalID: "grandchild-" + merge},
			Source:      "folder",
			Repo:        run.Repo,
			Status:      "paused",
			Stage:       "deliver",
			BaseBranch:  run.Branch,
			StackParent: &StackParentState{TaskID: run.Task.ExternalID, RunID: run.ID},
			Stacked:     true,
		}
		if err := SaveRun(cfg, child); err != nil {
			t.Fatal(err)
		}
		p := New(cfg)
		p.Telemetry = telemetry.NewRecorder()
		src := &pollWriteBackSource{}
		p.Sources = netTestOpener{src: src}
		stub := &stubCIProvider{Status: prStatus{State: "MERGED", Mergeable: "MERGEABLE", BaseRefName: "aiw/parent"}}
		p.CheckProvider = stub
		edits := &editBaseRecorder{}
		edits.install(p)
		return p, cfg, run, src, edits
	}
	t.Run("MergePR/manual", func(t *testing.T) {
		p, cfg, run, src, edits := setup(t, MergeModeManual)
		err := p.MergePR(ctx, run.ID)
		if !errors.Is(err, ErrNeedsInput) {
			t.Fatalf("MergePR = %v; esperado ErrNeedsInput", err)
		}
		assertMismerged(t, cfg, run.ID, src, edits)
	})
	t.Run("PollDelivery/delegated", func(t *testing.T) {
		p, cfg, run, src, edits := setup(t, MergeModeDelegated)
		_, err := p.PollDelivery(ctx, run.ID)
		if !errors.Is(err, ErrNeedsInput) {
			t.Fatalf("PollDelivery = %v; esperado ErrNeedsInput", err)
		}
		assertMismerged(t, cfg, run.ID, src, edits)
	})
	t.Run("awaitAndMergePR/auto", func(t *testing.T) {
		p, cfg, run, src, edits := setup(t, MergeModeAuto)
		err := p.awaitAndMergePR(ctx, run, nil, 0, false)
		if !errors.Is(err, ErrNeedsInput) {
			t.Fatalf("awaitAndMergePR = %v; esperado ErrNeedsInput", err)
		}
		assertMismerged(t, cfg, run.ID, src, edits)
	})
	t.Run("base correta conclui normal", func(t *testing.T) {
		p, cfg, run, src, _ := setup(t, MergeModeManual)
		p.CheckProvider = &stubCIProvider{Status: prStatus{State: "MERGED", Mergeable: "MERGEABLE", BaseRefName: "main"}}
		if err := p.MergePR(ctx, run.ID); err != nil {
			t.Fatalf("MergePR normal: %v", err)
		}
		loaded, err := LoadRun(cfg, run.ID)
		if err != nil {
			t.Fatal(err)
		}
		if loaded.Status != "succeeded" || !loaded.PRMerged || src.markDoneCount() != 1 {
			t.Fatalf("run=%+v markDone=%d", loaded, src.markDoneCount())
		}
	})
}

func assertMismerged(t *testing.T, cfg *config.Config, runID string, src *pollWriteBackSource, edits *editBaseRecorder) {
	t.Helper()
	run, err := LoadRun(cfg, runID)
	if err != nil {
		t.Fatal(err)
	}
	if run.Status != "needs_input" || !run.StackMismerged || run.PRMerged {
		t.Fatalf("run = %+v", run)
	}
	if !strings.Contains(run.Error, "aiw/parent") || !strings.Contains(run.Error, "main") {
		t.Fatalf("erro sem bases observada/esperada: %q", run.Error)
	}
	if src.markDoneCount() != 0 {
		t.Fatalf("MarkDone chamado em mismerge: %d", src.markDoneCount())
	}
	if len(edits.snapshot()) != 0 {
		t.Fatalf("mismerge não deveria propagar retarget: %+v", edits.snapshot())
	}
	child, err := LoadRun(cfg, "run-mismerge-child-"+strings.TrimPrefix(runID, "run-mismerge-"))
	if err == nil && child.StackParent != nil {
		if child.BaseBranch != run.Branch {
			t.Fatalf("filho retargetado indevidamente: %+v", child)
		}
	}
}

func TestStackRetargetAndCloseSerializeWithRunLease(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	t.Run("retarget respeita lease e retry no sweep", func(t *testing.T) {
		f := newStackedPair(t, MergeModeManual, "run-lock-p1", "run-lock-c1")
		f.parent.PRMerged = true
		f.parent.Delivery.Status = DeliveryStatusMerged
		if err := SaveRun(f.cfg, f.parent); err != nil {
			t.Fatal(err)
		}
		guard, ok, err := runlease.Acquire(f.cfg, f.child.ID, "", "", "")
		if err != nil || !ok {
			t.Fatalf("lease: %v %v", ok, err)
		}
		f.p.reconcileStackAfterParentMerged(ctx, f.parent, prStatus{State: "MERGED", BaseRefName: "main"})
		child, _ := LoadRun(f.cfg, f.child.ID)
		if child.BaseBranch == "main" || child.StackRetargetBase != "" || len(f.edits.snapshot()) != 0 {
			t.Fatalf("retarget deveria ser adiado sob lease: %+v calls=%+v", child, f.edits.snapshot())
		}
		guard.Release()
		f.p.RetryPendingStackRetargets(ctx)
		f.assertRetargeted(t, false)
	})
	t.Run("fechamento respeita lease e retenta", func(t *testing.T) {
		f := newStackedPair(t, MergeModeManual, "run-lock-p2", "run-lock-c2")
		guard, ok, err := runlease.Acquire(f.cfg, f.child.ID, "", "", "")
		if err != nil || !ok {
			t.Fatalf("lease: %v %v", ok, err)
		}
		f.p.recordPRClosed(ctx, f.parent, prStatus{State: "CLOSED"})
		child, _ := LoadRun(f.cfg, f.child.ID)
		if child.Status == "needs_input" {
			t.Fatalf("fechamento deveria ser adiado sob lease: %+v", child)
		}
		guard.Release()
		f.p.recordPRClosed(ctx, f.parent, prStatus{State: "CLOSED"})
		f.assertChildClosed(t)
	})
	t.Run("fechamento respeita claim do runner", func(t *testing.T) {
		f := newStackedPair(t, MergeModeManual, "run-lock-p3", "run-lock-c3")
		key, srcName, id := runMutationIdentity(f.child)
		guard, ok, err := runlease.Acquire(f.cfg, f.child.ID, key, srcName, id)
		if err != nil || !ok {
			t.Fatalf("lease: %v %v", ok, err)
		}
		guard.Release()
		// claim sem lease de controle: outro processo/worker em execução
		store, err := stateOpenForTest(f.cfg)
		if err != nil {
			t.Fatal(err)
		}
		claim, acquired, err := store.ClaimByKey(key, srcName, id, f.child.ID, time.Hour)
		if err != nil || !acquired {
			t.Fatalf("claim: %v %v", acquired, err)
		}
		defer func() { _ = claim.Release() }()
		f.p.recordPRClosed(ctx, f.parent, prStatus{State: "CLOSED"})
		child, _ := LoadRun(f.cfg, f.child.ID)
		if child.Status == "needs_input" {
			t.Fatalf("fechamento deveria ser adiado sob claim: %+v", child)
		}
	})
}

func stateOpenForTest(cfg *config.Config) (*state.Store, error) {
	return state.Open(cfg.StateDir())
}

func TestRetargetReloadsRunBeforeSaving(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newStackedPair(t, MergeModeManual, "run-reload-p", "run-reload-c")
	fixTime := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	f.edits.after = func(_, _ string) {
		current, err := LoadRun(f.cfg, f.child.ID)
		if err != nil {
			t.Fatal(err)
		}
		current.Delivery.NextPollAt = fixTime
		current.Error = "campo atualizado durante o edit"
		if err := SaveRun(f.cfg, current); err != nil {
			t.Fatal(err)
		}
	}
	f.p.reconcileStackAfterParentMerged(ctx, f.parent, prStatus{State: "MERGED", BaseRefName: "main"})
	child, err := LoadRun(f.cfg, f.child.ID)
	if err != nil {
		t.Fatal(err)
	}
	if child.StackParent != nil || child.BaseBranch != "main" || !child.StackSyncPending {
		t.Fatalf("retarget não concluiu: %+v", child)
	}
	if !child.Delivery.NextPollAt.Equal(fixTime) || child.Error != "campo atualizado durante o edit" {
		t.Fatalf("reload antes do save perdeu alteração concorrente: %+v delivery=%+v", child, child.Delivery)
	}
}

func TestReconcileStackTaskRecordsTargetAndChild(t *testing.T) {
	t.Parallel()
	cfg, _, _, _ := newStackedProject(t, MergeModeManual)
	store, err := state.Open(cfg.StateDir())
	if err != nil {
		t.Fatal(err)
	}
	parent := &RunState{ID: "run-rec-p", Task: source.Task{Source: "folder", ExternalID: "rec-p"}, Status: "needs_input", Error: "pai mismerge"}
	child := &RunState{ID: "run-rec-c", Task: source.Task{Source: "folder", ExternalID: "rec-c"}, Status: "needs_input", Error: "pai fechado", StackParent: &StackParentState{TaskID: "rec-p", RunID: parent.ID}}
	if err := SaveRun(cfg, parent); err != nil {
		t.Fatal(err)
	}
	if err := SaveRun(cfg, child); err != nil {
		t.Fatal(err)
	}
	for _, rec := range []state.TaskRecord{
		{Source: "folder", ID: "rec-p", Status: "paused", RunID: parent.ID},
		{Source: "folder", ID: "rec-c", Status: "paused", RunID: child.ID},
	} {
		if err := store.Put(rec); err != nil {
			t.Fatal(err)
		}
	}
	if err := ReconcileStackTaskRecords(cfg, store, parent.ID); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]string{"rec-p": "pai mismerge", "rec-c": "pai fechado"} {
		rec, found := store.FindByID(id)
		if !found || rec.Status != "needs_input" || rec.BlockedReason != want {
			t.Fatalf("registro %s = %+v (found=%v)", id, rec, found)
		}
	}
}

func TestStackedMandatoryRetargetAndCloseIgnoreBaseUpdatePolicy(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, policy := range []string{config.BaseUpdatePolicyWait, config.BaseUpdatePolicyWhenApproved} {
		t.Run("mergeado/"+policy, func(t *testing.T) {
			f := newStackedPair(t, MergeModeManual, "run-bu-p-"+policy, "run-bu-c-"+policy)
			f.cfg.Delivery.BaseUpdate.Stacked = baseUpdatePolicyPtr(policy)
			if _, err := f.p.recordPRMerged(ctx, f.parent, prStatus{State: "MERGED", BaseRefName: "main"}); err != nil {
				t.Fatal(err)
			}
			f.assertRetargeted(t, false)
			child, err := LoadRun(f.cfg, f.child.ID)
			if err != nil {
				t.Fatal(err)
			}
			if child.BaseUpdate != nil && (child.BaseUpdate.Reason == BaseUpdateReasonWaitPolicy || child.BaseUpdate.Reason == BaseUpdateReasonApprovalRequired) {
				t.Fatalf("retarget obrigatório não podia ser adiado pela política: %+v", child.BaseUpdate)
			}
		})
		t.Run("fechado/"+policy, func(t *testing.T) {
			f := newStackedPair(t, MergeModeManual, "run-bu-close-p-"+policy, "run-bu-close-c-"+policy)
			f.cfg.Delivery.BaseUpdate.Stacked = baseUpdatePolicyPtr(policy)
			f.p.recordPRClosed(ctx, f.parent, prStatus{State: "CLOSED"})
			f.assertChildClosed(t)
			child, err := LoadRun(f.cfg, f.child.ID)
			if err != nil {
				t.Fatal(err)
			}
			if child.BaseUpdate != nil && (child.BaseUpdate.Reason == BaseUpdateReasonWaitPolicy || child.BaseUpdate.Reason == BaseUpdateReasonApprovalRequired) {
				t.Fatalf("fechamento não podia ser adiado pela política: %+v", child.BaseUpdate)
			}
		})
	}
}
