package pipeline

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/source"
	"github.com/donwellus/aiw/internal/sources"
	"github.com/donwellus/aiw/internal/telemetry"
	"github.com/donwellus/aiw/internal/worktree"
)

func TestSyncBaseIfNeededPostImplementation(t *testing.T) {
	t.Parallel()
	root, cfg, _, _ := setupProject(t, "    spec: auto\n    plan: auto\n")
	repo := filepath.Join(root, "demo")
	ctx := context.Background()
	wt, err := worktree.Create(ctx, repo, cfg.DataDir(), "run-post-impl", "")
	if err != nil {
		t.Fatal(err)
	}
	run := &RunState{
		ID:         "run-post-impl",
		Repo:       repo,
		Worktree:   wt.Path,
		Branch:     wt.Branch,
		BaseCommit: wt.BaseCommit,
		Status:     "paused",
		Stage:      "implement",
	}
	if err := os.MkdirAll(filepath.Join(cfg.RunsDir(), run.ID), 0o755); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(repo, "base.txt"), "main\n")
	runTestGit(t, repo, "add", "-A")
	runTestGit(t, repo, "commit", "-m", "main advance")

	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()
	trace := p.Telemetry.Start(ctx, telemetry.TraceInfo{ID: run.ID, Name: "test.post-impl"})
	if err := p.syncBaseIfNeeded(ctx, run, trace, Options{SyncBase: true}, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(wt.Path, "base.txt")); err != nil {
		t.Fatalf("base não foi mergeada no estágio pós-implementação: %v", err)
	}
	for _, event := range readCIFixEvents(t, cfg.Root, run.ID) {
		if event["name"] == "base.sync.skipped" {
			t.Fatalf("base.sync.skipped inesperado: %+v", event)
		}
	}

	if err := os.WriteFile(filepath.Join(wt.Path, "dirty.txt"), []byte("dirty\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := p.syncBaseIfNeeded(ctx, run, trace, Options{SyncBase: true}, 1); err != nil {
		t.Fatalf("worktree sujo não deveria falhar o resume: %v", err)
	}
	found := false
	for _, event := range readCIFixEvents(t, cfg.Root, run.ID) {
		if event["name"] == "base.sync.skipped" && event["reason"] == "dirty_worktree" {
			found = true
		}
	}
	if !found {
		t.Fatal("evento base.sync.skipped reason=dirty_worktree ausente")
	}
}

func setupBareRemote(t *testing.T, repo string) string {
	t.Helper()
	remote := t.TempDir()
	runTestGit(t, remote, "init", "--bare")
	runTestGit(t, repo, "remote", "add", "origin", remote)
	runTestGit(t, repo, "push", "-u", "origin", "main")
	return remote
}

func TestDeliverSyncBasePushesAndNewCI(t *testing.T) {
	t.Parallel()
	root, cfg, _, _ := setupProject(t, "    spec: auto\n    plan: auto\n")
	repo := filepath.Join(root, "demo")
	ctx := context.Background()
	setupBareRemote(t, repo)

	wt, err := worktree.Create(ctx, repo, cfg.DataDir(), "run-deliver-base", "")
	if err != nil {
		t.Fatal(err)
	}
	initialHead := wt.BaseCommit
	writeTestFile(t, filepath.Join(repo, "base.txt"), "main\n")
	runTestGit(t, repo, "add", "-A")
	runTestGit(t, repo, "commit", "-m", "main advance")
	runTestGit(t, repo, "push", "origin", "main")

	cfg.Sources["github"] = config.SourceConfig{Driver: "github", Repo: "owner/repo", RepoPath: repo}
	run := &RunState{
		ID:               "run-deliver-base",
		Task:             source.Task{ExternalID: "1", Title: "t"},
		Source:           "github",
		Repo:             repo,
		Worktree:         wt.Path,
		Branch:           wt.Branch,
		BaseCommit:       wt.BaseCommit,
		BaseBranch:       "main",
		CodebaseRemote:   "origin",
		CodebaseProvider: "github",
		Status:           "paused",
		Stage:            "deliver",
		PRURL:            "https://github.com/owner/repo/pull/1",
		CIFix:            &CIFixState{},
	}
	if err := os.MkdirAll(filepath.Join(cfg.RunsDir(), run.ID), 0o755); err != nil {
		t.Fatal(err)
	}

	calls := 0
	stub := &stubCIProvider{}
	stub.StatusFn = func(ctx context.Context, r *RunState) (prStatus, error) {
		calls++
		head := initialHead
		if calls > 1 {
			resolved, err := wt.Head(ctx)
			if err != nil {
				return prStatus{}, err
			}
			head = strings.TrimSpace(resolved)
		}
		return prStatus{
			State:        "OPEN",
			Mergeable:    "MERGEABLE",
			HeadRefOid:   head,
			StatusChecks: []prCheck{{Name: "verify", Status: "COMPLETED", Conclusion: "SUCCESS", HeadSHA: head}},
		}, nil
	}

	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()
	p.CheckProvider = stub
	p.Cfg.Delivery.CITimeout = config.Duration(2 * time.Second)
	p.Cfg.Delivery.CIPollInterval = config.Duration(time.Millisecond)
	trace := p.Telemetry.Start(ctx, telemetry.TraceInfo{ID: run.ID, Name: "test.deliver-base"})

	if err := p.ensureBaseInBranch(ctx, run, wt, trace, Options{SyncBase: true}, 0); err != nil {
		t.Fatalf("ensureBaseInBranch: %v", err)
	}
	if _, err := os.Stat(filepath.Join(wt.Path, "base.txt")); err != nil {
		t.Fatalf("branch não contém a base: %v", err)
	}
	localHead, err := wt.Head(ctx)
	if err != nil {
		t.Fatal(err)
	}
	remoteSHA, err := worktree.RemoteBranchSHA(ctx, repo, "origin", run.Branch)
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(remoteSHA) != strings.TrimSpace(localHead) {
		t.Fatalf("push não refletiu no remoto: remote=%s local=%s", remoteSHA, localHead)
	}
	if run.CIFix.LastRefreshKind != "push" {
		t.Fatalf("LastRefreshKind = %q", run.CIFix.LastRefreshKind)
	}
	foundPushed := false
	for _, event := range readCIFixEvents(t, cfg.Root, run.ID) {
		if event["name"] == "base.sync.pushed" {
			foundPushed = true
		}
	}
	if !foundPushed {
		t.Fatal("evento base.sync.pushed ausente")
	}
}

func TestEnsureBaseInBranchNoPRSkipsRemote(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	stub := &stubCIProvider{}
	stub.StatusFn = func(context.Context, *RunState) (prStatus, error) {
		return prStatus{}, errors.New("não deveria consultar PR sem PRURL")
	}
	p := newResumePipeline(t, root, stub)
	run := newResumeRun(root, t.TempDir())
	run.PRURL = ""
	wt := &worktree.Worktree{Repo: root, Path: run.Worktree, Branch: run.Branch}
	if err := p.ensureBaseInBranch(context.Background(), run, wt, nil, Options{}, 0); err != nil {
		t.Fatalf("erro = %v", err)
	}
	if stub.ChecksCalls != 0 {
		t.Fatalf("Checks foi chamado %d vez(es) sem PR", stub.ChecksCalls)
	}
}

func TestEnsureBaseInBranchHydratesDeliveryURL(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	stub := &stubCIProvider{Status: prStatus{State: "MERGED"}}
	p := newResumePipeline(t, root, stub)
	run := newResumeRun(root, filepath.Join(root, "missing-worktree"))
	run.PRURL = ""
	run.Delivery = &DeliveryState{
		Provider:   "github",
		Kind:       "pull_request",
		URL:        "https://github.com/o/r/pull/9",
		ExternalID: "9",
		Branch:     run.Branch,
	}
	if err := os.MkdirAll(filepath.Join(p.Cfg.RunsDir(), run.ID), 0o755); err != nil {
		t.Fatal(err)
	}
	wt := &worktree.Worktree{Repo: root, Path: run.Worktree, Branch: run.Branch}
	if err := p.ensureBaseInBranch(context.Background(), run, wt, nil, Options{}, 0); err != nil {
		t.Fatalf("ensureBaseInBranch: %v", err)
	}
	if run.PRURL != run.Delivery.URL {
		t.Fatalf("PRURL = %q, esperado URL hidratada %q", run.PRURL, run.Delivery.URL)
	}
	if stub.ChecksCalls != 1 {
		t.Fatalf("Checks = %d, esperado 1 após hidratar a URL", stub.ChecksCalls)
	}
}

func TestEnsureBaseInBranchRejectsExternalIDWithoutURL(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	stub := &stubCIProvider{}
	p := newResumePipeline(t, root, stub)
	run := newResumeRun(root, filepath.Join(root, "missing-worktree"))
	run.PRURL = ""
	run.Delivery = &DeliveryState{Provider: "github", Kind: "pull_request", ExternalID: "9", Branch: run.Branch}
	if err := os.MkdirAll(filepath.Join(p.Cfg.RunsDir(), run.ID), 0o755); err != nil {
		t.Fatal(err)
	}
	wt := &worktree.Worktree{Repo: root, Path: run.Worktree, Branch: run.Branch}
	err := p.ensureBaseInBranch(context.Background(), run, wt, nil, Options{}, 0)
	if err == nil || !strings.Contains(err.Error(), "PR registrado sem URL; reconcilie/adote o PR") {
		t.Fatalf("err = %v, esperado erro explícito de URL ausente", err)
	}
	if stub.ChecksCalls != 0 {
		t.Fatalf("provider consultado sem URL: %d", stub.ChecksCalls)
	}
	if run.PRURL != "" {
		t.Fatalf("PRURL = %q, esperado vazio", run.PRURL)
	}
}

func TestDeliverPRHydratesDeliveryURLWithoutPRURL(t *testing.T) {
	t.Parallel()
	_, cfg, ref, task, _ := setupGitHubPRProject(t, "", "", "")
	cfg.Delivery.Merge = "delegated"
	run, wt := seedDeliveryRun(t, cfg, task, ref, "run-delivery-url", DeliveryModePR)
	run.PRURL = ""
	run.Delivery = &DeliveryState{
		Provider:   "github",
		Kind:       "pull_request",
		URL:        "https://github.com/owner/repo/pull/88",
		ExternalID: "88",
		Branch:     run.Branch,
		Status:     "open",
	}
	if err := SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	stub := &stubCIProvider{Status: prStatus{State: "OPEN"}}
	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()
	p.CheckProvider = stub
	seam := installPRSeam(p, "https://github.com/owner/repo/pull/999")

	err := p.deliverPR(context.Background(), run, nil, Options{}, 0, wt, nil)
	if !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("deliverPR = %v, esperado ErrDeliveryPending", err)
	}
	if run.PRURL != run.Delivery.URL {
		t.Fatalf("PRURL = %q, esperado URL hidratada %q", run.PRURL, run.Delivery.URL)
	}
	if stub.ChecksCalls != 1 {
		t.Fatalf("Checks = %d, esperado 1 após hidratar a URL", stub.ChecksCalls)
	}
	if seam.Calls != 0 {
		t.Fatalf("PR existente não pode ser recriado (calls=%d)", seam.Calls)
	}
}

func TestDeliverPRRejectsDeliveryExternalIDWithoutURL(t *testing.T) {
	t.Parallel()
	_, cfg, ref, task, _ := setupGitHubPRProject(t, "", "", "")
	run, wt := seedDeliveryRun(t, cfg, task, ref, "run-delivery-external-id", DeliveryModePR)
	run.PRURL = ""
	run.Delivery = &DeliveryState{
		Provider:   "github",
		Kind:       "pull_request",
		ExternalID: "89",
		Branch:     run.Branch,
		Status:     "open",
	}
	if err := SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	stub := &stubCIProvider{}
	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()
	p.CheckProvider = stub
	seam := installPRSeam(p, "https://github.com/owner/repo/pull/999")

	err := p.deliverPR(context.Background(), run, nil, Options{}, 0, wt, nil)
	if err == nil || err.Error() != "PR registrado sem URL; reconcilie/adote o PR" {
		t.Fatalf("err = %v, esperado mensagem explícita de URL ausente", err)
	}
	if stub.ChecksCalls != 0 {
		t.Fatalf("provider consultado sem URL: %d", stub.ChecksCalls)
	}
	if seam.Calls != 0 {
		t.Fatalf("PR não pode ser criado sem URL reconciliada (calls=%d)", seam.Calls)
	}
}

func TestResumeWorktreeMissingPRMerged(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	stub := &stubCIProvider{}
	stub.Status = prStatus{State: "MERGED"}
	p := newResumePipeline(t, root, stub)
	p.Cfg.Sources = map[string]config.SourceConfig{
		"folder": {Driver: "folder", Path: "tasks", DoneDir: "tasks/done"},
	}
	p.Sources = sources.NewRegistry(p.Cfg)
	writeTestFile(t, filepath.Join(root, "tasks", "7.md"), "---\nid: \"7\"\ntitle: tarefa\n---\ncorpo\n")

	run := newResumeRun(root, filepath.Join(root, "missing-worktree"))
	run.ID = "run-missing-merged"
	run.Status = "paused"
	run.Stage = "deliver"
	run.Source = "folder"
	run.Ref = source.Ref{Source: "folder", ID: "7"}
	run.Task.ExternalID = "7"
	if err := os.MkdirAll(filepath.Join(p.Cfg.RunsDir(), run.ID), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := saveRun(run, filepath.Join(p.Cfg.RunsDir(), run.ID)); err != nil {
		t.Fatal(err)
	}
	res, err := p.Resume(context.Background(), run.ID, Options{})
	if err != nil {
		t.Fatalf("Resume: %v", err)
	}
	if res == nil || res.Status != "succeeded" {
		t.Fatalf("resultado = %+v", res)
	}
	loaded, err := LoadRun(p.Cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !loaded.PRMerged || loaded.Status != "succeeded" {
		t.Fatalf("run = %+v", loaded)
	}
	event := lastEvent(t, root, run.ID, "run.succeeded")
	if event["reason"] != "worktree_missing_pr_merged" {
		t.Fatalf("reason = %v", event["reason"])
	}
	if _, err := os.Stat(filepath.Join(root, "tasks", "done", "7.md")); err != nil {
		t.Fatalf("write-back não moveu a tarefa para done: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "tasks", "7.md")); !os.IsNotExist(err) {
		t.Fatalf("tarefa ainda está no inbox: %v", err)
	}
	lastEvent(t, root, run.ID, "writeback.done")
}

func TestResumeWorktreeMissingPROpenFails(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	stub := &stubCIProvider{}
	stub.Status = prStatus{State: "OPEN"}
	p := newResumePipeline(t, root, stub)
	run := newResumeRun(root, filepath.Join(root, "missing-worktree"))
	run.ID = "run-missing-open"
	run.Status = "paused"
	run.Stage = "deliver"
	if err := os.MkdirAll(filepath.Join(p.Cfg.RunsDir(), run.ID), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := saveRun(run, filepath.Join(p.Cfg.RunsDir(), run.ID)); err != nil {
		t.Fatal(err)
	}
	_, err := p.Resume(context.Background(), run.ID, Options{DisableWriteBack: true})
	if err == nil || !strings.Contains(err.Error(), "não está MERGED") {
		t.Fatalf("erro = %v, esperado erro claro de worktree ausente/PR não merged", err)
	}
}

func TestResumeUpdateBranchRefreshConvergesWithoutLoop(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	head := "head-old"
	refreshCalls := 0
	stub := &stubCIProvider{}
	stub.FreshnessFn = func(_ context.Context, r *RunState, status prStatus) (FreshnessResult, error) {
		return classifyFreshness(status.StatusChecks, status.HeadRefOid, status.BaseRefOid, r.BaseCommit), nil
	}
	stub.RefreshFn = func(context.Context, *RunState, prStatus, string) (ProviderAction, error) {
		refreshCalls++
		head = "head-new"
		return ProviderAction{Kind: "refresh", Provider: "stub", Reason: "update-branch"}, nil
	}
	p := newResumePipeline(t, root, stub)
	p.Cfg.Delivery.ResumePolicy = "refresh"
	run := newResumeRun(root, filepath.Join(root, "missing-worktree"))
	run.BaseCommit = "base-old"
	run.CIFix = &CIFixState{}

	staleStatus := prStatus{
		State:        "OPEN",
		HeadRefOid:   "head-old",
		BaseRefOid:   "base-new",
		StatusChecks: []prCheck{{Name: "verify", Status: "COMPLETED", Conclusion: "SUCCESS", HeadSHA: "head-old"}},
	}
	recheck, err := p.applyResumePolicy(context.Background(), run, staleStatus, nil)
	if err != nil {
		t.Fatalf("primeira avaliação: %v", err)
	}
	if !recheck {
		t.Fatal("primeira avaliação deveria sinalizar recheck após update-branch")
	}
	if refreshCalls != 1 {
		t.Fatalf("RefreshCalls = %d, esperado 1", refreshCalls)
	}
	if run.BaseCommit != "base-new" {
		t.Fatalf("BaseCommit = %q, esperado base-new após update-branch", run.BaseCommit)
	}

	freshStatus := prStatus{
		State:        "OPEN",
		HeadRefOid:   head,
		BaseRefOid:   "base-new",
		StatusChecks: []prCheck{{Name: "verify", Status: "COMPLETED", Conclusion: "SUCCESS", HeadSHA: head}},
	}
	recheck, err = p.applyResumePolicy(context.Background(), run, freshStatus, nil)
	if err != nil {
		t.Fatalf("segunda avaliação: %v", err)
	}
	if recheck {
		t.Fatal("segunda avaliação não deveria disparar novo refresh")
	}
	if refreshCalls != 1 {
		t.Fatalf("refresh repetido após base incorporada: %d chamadas", refreshCalls)
	}
}

func TestDeliverUpdateBranchWaitsForNewHead(t *testing.T) {
	setupNoopGH(t)
	root := t.TempDir()
	head := "head-old"
	refreshCalls := 0
	stub := &stubCIProvider{}
	stub.StatusFn = func(context.Context, *RunState) (prStatus, error) {
		return prStatus{
			State:        "OPEN",
			Mergeable:    "MERGEABLE",
			HeadRefOid:   head,
			BaseRefOid:   "base-new",
			StatusChecks: []prCheck{{Name: "verify", Status: "COMPLETED", Conclusion: "SUCCESS", HeadSHA: head}},
		}, nil
	}
	stub.RefreshFn = func(context.Context, *RunState, prStatus, string) (ProviderAction, error) {
		refreshCalls++
		head = "head-new"
		return ProviderAction{Kind: "refresh", Provider: "stub", Reason: "update-branch"}, nil
	}
	p := newResumePipeline(t, root, stub)
	p.Cfg.Sources = map[string]config.SourceConfig{"github": {Driver: "github"}}
	p.Cfg.Delivery.ResumePolicy = "refresh"
	run := newResumeRun(root, filepath.Join(root, "missing-worktree"))
	run.Source = "github"
	run.BaseCommit = "base-old"
	run.CIFix = &CIFixState{}
	run.Status = "paused"
	run.Stage = "deliver"
	if err := os.MkdirAll(filepath.Join(p.Cfg.RunsDir(), run.ID), 0o755); err != nil {
		t.Fatal(err)
	}

	wt := &worktree.Worktree{Repo: root, Path: run.Worktree, Branch: run.Branch, BaseCommit: run.BaseCommit}
	if err := p.ensureBaseInBranch(context.Background(), run, wt, nil, Options{}, 0); err != nil {
		t.Fatalf("ensureBaseInBranch: %v", err)
	}
	if refreshCalls != 1 {
		t.Fatalf("RefreshCalls = %d, esperado 1", refreshCalls)
	}
	if run.BaseCommit != "base-new" {
		t.Fatalf("BaseCommit = %q, esperado base-new", run.BaseCommit)
	}
	if run.CIFix.LastHead != "head-new" || run.CIFix.LastHeadSource != "external" {
		t.Fatalf("head reconciliado = %q/%q", run.CIFix.LastHead, run.CIFix.LastHeadSource)
	}
	if wt.BaseCommit != "base-new" {
		t.Fatalf("wt.BaseCommit = %q, esperado base-new", wt.BaseCommit)
	}
	lastEvent(t, root, run.ID, "ci.head.external")

	if err := p.awaitAndMergePR(context.Background(), run, nil, 0, true); err != nil {
		t.Fatalf("awaitAndMergePR: %v", err)
	}
	if !run.PRMerged {
		t.Fatal("PR deveria ter sido mergeado após update-branch")
	}
	if refreshCalls != 1 {
		t.Fatalf("update-branch repetido: %d chamadas", refreshCalls)
	}
}

func TestApplyResumePolicyMergedSkipsRefresh(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	refreshCalls := 0
	stub := &stubCIProvider{}
	stub.RefreshFn = func(context.Context, *RunState, prStatus, string) (ProviderAction, error) {
		refreshCalls++
		return ProviderAction{}, ErrRefreshUnavailable
	}
	p := newResumePipeline(t, root, stub)
	p.Cfg.Delivery.ResumePolicy = "refresh"
	run := newResumeRun(root, filepath.Join(root, "worktree"))
	run.BaseCommit = "base-old"
	status := prStatus{
		State:        "MERGED",
		HeadRefOid:   "head",
		BaseRefOid:   "base-new",
		StatusChecks: []prCheck{{Name: "verify", Status: "COMPLETED", Conclusion: "SUCCESS", HeadSHA: "head"}},
	}

	recheck, err := p.applyResumePolicy(context.Background(), run, status, nil)
	if err != nil {
		t.Fatalf("applyResumePolicy PR MERGED retornou erro: %v", err)
	}
	if recheck {
		t.Fatal("applyResumePolicy não deveria sinalizar recheck para PR MERGED")
	}
	if refreshCalls != 0 || stub.RefreshCalls != 0 {
		t.Fatalf("refresh disparado para PR MERGED: fn=%d stub=%d", refreshCalls, stub.RefreshCalls)
	}
	if run.BaseCommit != "base-old" {
		t.Fatalf("BaseCommit alterado para %q em PR MERGED", run.BaseCommit)
	}
}

func TestEnsureBaseInBranchMergedSkipsRefresh(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	stub := &stubCIProvider{}
	stub.Status = prStatus{
		State:        "MERGED",
		HeadRefOid:   "head",
		BaseRefOid:   "base-new",
		StatusChecks: []prCheck{{Name: "verify", Status: "COMPLETED", Conclusion: "SUCCESS", HeadSHA: "head"}},
	}
	stub.RefreshFn = func(context.Context, *RunState, prStatus, string) (ProviderAction, error) {
		return ProviderAction{}, ErrRefreshUnavailable
	}
	p := newResumePipeline(t, root, stub)
	p.Cfg.Sources = map[string]config.SourceConfig{"github": {Driver: "github"}}
	run := newResumeRun(root, t.TempDir())
	run.Source = "github"
	run.BaseCommit = "base-old"
	if err := os.MkdirAll(filepath.Join(p.Cfg.RunsDir(), run.ID), 0o755); err != nil {
		t.Fatal(err)
	}
	wt := &worktree.Worktree{Repo: root, Path: run.Worktree, Branch: run.Branch, BaseCommit: run.BaseCommit}

	if err := p.ensureBaseInBranch(context.Background(), run, wt, nil, Options{}, 0); err != nil {
		t.Fatalf("ensureBaseInBranch PR MERGED: %v", err)
	}
	if stub.RefreshCalls != 0 {
		t.Fatalf("refresh disparado para PR MERGED: %d", stub.RefreshCalls)
	}
	if run.BaseCommit != "base-old" {
		t.Fatalf("BaseCommit alterado para %q em PR MERGED", run.BaseCommit)
	}
}

func TestResumePRMergedExternallySucceeds(t *testing.T) {
	setupNoopGH(t)
	root := t.TempDir()
	repo := filepath.Join(root, "demo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	runTestGit(t, repo, "init", "-b", "main")
	runTestGit(t, repo, "config", "user.email", "test@example.com")
	runTestGit(t, repo, "config", "user.name", "Test")
	writeTestFile(t, filepath.Join(repo, "README.md"), "# demo\n")
	runTestGit(t, repo, "add", "-A")
	runTestGit(t, repo, "commit", "-m", "initial")

	refreshCalls := 0
	stub := &stubCIProvider{}
	stub.RefreshFn = func(context.Context, *RunState, prStatus, string) (ProviderAction, error) {
		refreshCalls++
		return ProviderAction{}, ErrRefreshUnavailable
	}
	p := newResumePipeline(t, root, stub)
	p.Cfg.Sources = map[string]config.SourceConfig{
		"github": {Driver: "github", Repo: "owner/repo", RepoPath: repo},
	}

	ctx := context.Background()
	runID := "run-merged-external"
	wt, err := worktree.Create(ctx, repo, p.Cfg.DataDir(), runID, "")
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(wt.Path, "change.txt"), "change\n")
	runTestGit(t, wt.Path, "add", "-A")
	runTestGit(t, wt.Path, "commit", "-m", "implement")
	head := strings.TrimSpace(runTestGit(t, wt.Path, "rev-parse", "HEAD"))

	stub.Status = prStatus{
		State:        "MERGED",
		Mergeable:    "MERGEABLE",
		HeadRefOid:   head,
		BaseRefOid:   "base-new",
		StatusChecks: []prCheck{{Name: "verify", Status: "COMPLETED", Conclusion: "SUCCESS", HeadSHA: head}},
	}

	run := &RunState{
		ID:               runID,
		Task:             source.Task{ExternalID: "1", Title: "t"},
		Source:           "github",
		Ref:              source.Ref{Source: "github", ID: "1"},
		Repo:             repo,
		Worktree:         wt.Path,
		Branch:           wt.Branch,
		BaseCommit:       wt.BaseCommit,
		BaseBranch:       "main",
		CodebaseRemote:   "origin",
		CodebaseProvider: "github",
		DeliveryMode:     DeliveryModePR,
		Status:           "paused",
		Stage:            "deliver",
		PRURL:            "https://github.com/owner/repo/pull/1",
		CIFix:            &CIFixState{},
	}
	for _, name := range stageOrder {
		status := "done"
		if name == "deliver" {
			status = "pending"
		}
		run.Stages = append(run.Stages, StageState{Name: name, Status: status})
	}
	dir := filepath.Join(p.Cfg.RunsDir(), runID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := saveRun(run, dir); err != nil {
		t.Fatal(err)
	}

	res, err := p.Resume(ctx, runID, Options{DisableWriteBack: true})
	if err != nil {
		t.Fatalf("Resume: %v (refreshCalls=%d)", err, refreshCalls)
	}
	if res == nil || res.Status != "succeeded" {
		t.Fatalf("resultado = %+v", res)
	}
	loaded, err := LoadRun(p.Cfg, runID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Status != "succeeded" || !loaded.PRMerged {
		t.Fatalf("run persistida = %+v", loaded)
	}
	if refreshCalls != 0 {
		t.Fatalf("refresh inesperado para PR MERGED: %d", refreshCalls)
	}
	for _, event := range readCIFixEvents(t, root, runID) {
		switch event["name"] {
		case "ci.refresh.failed", "run.paused":
			t.Fatalf("evento inesperado: %+v", event)
		}
	}
	lastEvent(t, root, runID, "run.succeeded")
}
