package pipeline

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/engine"
	"github.com/donwellus/aiw/internal/telemetry"
)

func newResumePipeline(t *testing.T, root string, provider CIProvider) *Pipeline {
	t.Helper()
	no := false
	cfg := &config.Config{
		Root: root,
		Delivery: config.DeliveryConfig{
			Merge:            "auto",
			Method:           "squash",
			CIFix:            &no,
			CIFixChecks:      []string{"verify"},
			RequiredChecks:   []string{"verify"},
			CITimeout:        config.Duration(80 * time.Millisecond),
			CIPollInterval:   config.Duration(time.Millisecond),
			ExternalReview:   "ignore",
			ResolveConflicts: "auto",
			MergeConcurrency: 1,
		},
	}
	return &Pipeline{
		Cfg:           cfg,
		Log:           slog.New(slog.NewTextHandler(io.Discard, nil)),
		CheckProvider: provider,
		Limiter:       engine.NewLimiter(),
		Telemetry:     telemetry.NewRecorder(),
	}
}

func newResumeRun(root, worktree string) *RunState {
	return &RunState{
		ID:               "run-resume",
		Repo:             root,
		Worktree:         worktree,
		Branch:           "aiw/run-resume",
		BaseCommit:       "base-sha",
		BaseBranch:       "main",
		CodebaseRemote:   "origin",
		CodebaseProvider: "github",
		DeliveryMode:     DeliveryModePR,
		PRURL:            "https://github.com/o/r/pull/1",
		CIFix:            &CIFixState{},
	}
}

func TestFreshnessTable(t *testing.T) {
	t.Parallel()
	p := newResumePipeline(t, t.TempDir(), nil)
	provider := &githubCIProvider{p: p}
	cases := []struct {
		name       string
		status     prStatus
		branchBase string
		wantState  FreshnessState
		wantReason string
	}{
		{
			name:       "fresh",
			status:     prStatus{HeadRefOid: "h", BaseRefOid: "b", StatusChecks: []prCheck{{Name: "verify", Status: "COMPLETED", Conclusion: "SUCCESS", HeadSHA: "h"}}},
			branchBase: "b",
			wantState:  FreshnessFresh,
		},
		{
			name:       "old head",
			status:     prStatus{HeadRefOid: "h2", BaseRefOid: "b", StatusChecks: []prCheck{{Name: "verify", Status: "COMPLETED", Conclusion: "SUCCESS", HeadSHA: "h1"}}},
			branchBase: "b",
			wantState:  FreshnessStale,
			wantReason: "outro head",
		},
		{
			name:       "old base",
			status:     prStatus{HeadRefOid: "h", BaseRefOid: "b2", StatusChecks: []prCheck{{Name: "verify", Status: "COMPLETED", Conclusion: "SUCCESS", HeadSHA: "h"}}},
			branchBase: "b1",
			wantState:  FreshnessStale,
			wantReason: "base avançou",
		},
		{
			name:       "in progress",
			status:     prStatus{HeadRefOid: "h", BaseRefOid: "b", StatusChecks: []prCheck{{Name: "verify", Status: "IN_PROGRESS", HeadSHA: "h"}}},
			branchBase: "b",
			wantState:  FreshnessInProgress,
		},
		{
			name:       "failure",
			status:     prStatus{HeadRefOid: "h", BaseRefOid: "b", StatusChecks: []prCheck{{Name: "verify", Status: "COMPLETED", Conclusion: "FAILURE", HeadSHA: "h"}}},
			branchBase: "b",
			wantState:  FreshnessRealFailure,
		},
		{
			name:       "cancelled",
			status:     prStatus{HeadRefOid: "h", BaseRefOid: "b", StatusChecks: []prCheck{{Name: "verify", Status: "COMPLETED", Conclusion: "CANCELLED", HeadSHA: "h"}}},
			branchBase: "b",
			wantState:  FreshnessTransient,
		},
		{
			name:       "timed out",
			status:     prStatus{HeadRefOid: "h", BaseRefOid: "b", StatusChecks: []prCheck{{Name: "verify", Status: "COMPLETED", Conclusion: "TIMED_OUT", HeadSHA: "h"}}},
			branchBase: "b",
			wantState:  FreshnessTransient,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			run := newResumeRun(t.TempDir(), t.TempDir())
			run.BaseCommit = tc.branchBase
			result, err := provider.Freshness(context.Background(), run, tc.status)
			if err != nil {
				t.Fatal(err)
			}
			if result.State != tc.wantState {
				t.Fatalf("state = %q, esperado %q (reason=%q checks=%+v)", result.State, tc.wantState, result.Reason, result.Checks)
			}
			if tc.wantReason != "" && !strings.Contains(result.Reason, tc.wantReason) {
				t.Fatalf("reason = %q, esperado conter %q", result.Reason, tc.wantReason)
			}
		})
	}
}

func TestStatusContextFreshnessNoRun(t *testing.T) {
	t.Parallel()
	p := newResumePipeline(t, t.TempDir(), nil)
	provider := &githubCIProvider{p: p}
	cases := []struct {
		name      string
		check     prCheck
		wantState FreshnessState
	}{
		{"success without commit", prCheck{TypeName: "StatusContext", Name: "verify", State: "SUCCESS"}, FreshnessFresh},
		{"failure without commit", prCheck{TypeName: "StatusContext", Name: "verify", State: "FAILURE"}, FreshnessRealFailure},
		{"error without commit", prCheck{TypeName: "StatusContext", Name: "verify", State: "ERROR"}, FreshnessTransient},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			status := prStatus{HeadRefOid: "h", BaseRefOid: "b", StatusChecks: []prCheck{tc.check}}
			run := newResumeRun(t.TempDir(), t.TempDir())
			run.BaseCommit = "b"
			result, err := provider.Freshness(context.Background(), run, status)
			if err != nil {
				t.Fatal(err)
			}
			if result.State != tc.wantState {
				t.Fatalf("state = %q, esperado %q", result.State, tc.wantState)
			}
		})
	}
}

func TestResumePolicyMatrix(t *testing.T) {
	t.Parallel()
	states := []FreshnessState{FreshnessFresh, FreshnessInProgress, FreshnessStale, FreshnessTransient, FreshnessRealFailure}
	policies := []string{"off", "wait", "rerun", "refresh"}
	for _, state := range states {
		for _, policy := range policies {
			t.Run(string(state)+"/"+policy, func(t *testing.T) {
				stub := &stubCIProvider{}
				status := prStatus{
					State:        "OPEN",
					HeadRefOid:   "h",
					BaseRefOid:   "b",
					StatusChecks: []prCheck{{Name: "verify", TypeName: "CheckRun", Status: "COMPLETED", Conclusion: "FAILURE", DetailsURL: "https://github.com/o/r/actions/runs/9/job/1", HeadSHA: "h"}},
				}
				checks := []CheckFreshness{{Name: "verify", State: state, HeadSHA: "h"}}
				stub.FreshnessFn = func(context.Context, *RunState, prStatus) (FreshnessResult, error) {
					return FreshnessResult{State: state, CurrentHead: "h", CurrentBase: "b", BranchBase: "b", Checks: checks}, nil
				}
				p := newResumePipeline(t, t.TempDir(), stub)
				p.Cfg.Delivery.ResumePolicy = policy
				run := newResumeRun(t.TempDir(), t.TempDir())
				run.BaseCommit = "b"
				_, err := p.applyResumePolicy(context.Background(), run, status, nil)
				if err != nil {
					t.Fatalf("erro inesperado: %v", err)
				}

				wantRefresh := state == FreshnessStale && policy == "refresh"
				wantRerun := state == FreshnessTransient && policy == "rerun"
				if (stub.RefreshCalls == 1) != wantRefresh {
					t.Fatalf("RefreshCalls = %d, esperado refresh=%v", stub.RefreshCalls, wantRefresh)
				}
				if (stub.RerunCalls == 1) != wantRerun {
					t.Fatalf("RerunCalls = %d, esperado rerun=%v", stub.RerunCalls, wantRerun)
				}
			})
		}
	}
}

func TestResumeRerunOncePerSHA(t *testing.T) {
	logPath, _ := setupFakeCIFixGH(t)
	root := t.TempDir()
	worktree := t.TempDir()
	p := newResumePipeline(t, root, nil)
	run := newResumeRun(root, worktree)
	run.CIFix.LastHead = "sha-1"

	check := prCheck{Name: "verify", DetailsURL: "https://github.com/o/r/actions/runs/123/job/456"}
	provider := &githubCIProvider{p: p}
	if _, err := provider.Rerun(context.Background(), run, check, "sha-1"); err != nil {
		t.Fatal(err)
	}
	action, err := provider.Rerun(context.Background(), run, check, "sha-1")
	if err != nil {
		t.Fatal(err)
	}
	if action.Kind != "skip" || action.Reason != "already_rerun" {
		t.Fatalf("segunda ação = %+v", action)
	}
	calls := readGHCalls(t, logPath)
	if count := strings.Count(calls, "run rerun 123 --failed"); count != 1 {
		t.Fatalf("run rerun executado %d vez(es):\n%s", count, calls)
	}
	var rerun, skipped bool
	for _, event := range readCIFixEvents(t, root, run.ID) {
		switch event["name"] {
		case "ci.rerun":
			rerun = true
			if event["sha"] != "sha-1" || event["provider"] != "github" || event["provider_run_id"] != "123" {
				t.Fatalf("evento ci.rerun = %+v", event)
			}
			if _, ok := event["gh_run_id"]; ok {
				t.Fatalf("evento novo não deve usar gh_*: %+v", event)
			}
		case "ci.rerun.skipped":
			skipped = true
		}
	}
	if !rerun || !skipped {
		t.Fatalf("eventos rerun=%v skipped=%v", rerun, skipped)
	}
}

func TestResumeRefreshOncePerSHA(t *testing.T) {
	logPath, _ := setupFakeCIFixGH(t)
	root := t.TempDir()
	p := newResumePipeline(t, root, nil)
	run := newResumeRun(root, t.TempDir())
	status := prStatus{State: "OPEN", HeadRefOid: "sha-1", BaseRefOid: "b", StatusChecks: []prCheck{{Name: "verify", Status: "COMPLETED", Conclusion: "SUCCESS", HeadSHA: "sha-1"}}}
	provider := &githubCIProvider{p: p}
	if _, err := provider.Refresh(context.Background(), run, status, "sha-1"); err != nil {
		t.Fatal(err)
	}
	action, err := provider.Refresh(context.Background(), run, status, "sha-1")
	if err != nil {
		t.Fatal(err)
	}
	if action.Kind != "skip" || action.Reason != "already_refreshed" {
		t.Fatalf("segunda ação = %+v", action)
	}
	calls := readGHCalls(t, logPath)
	if count := strings.Count(calls, "pr update-branch"); count != 1 {
		t.Fatalf("update-branch executado %d vez(es):\n%s", count, calls)
	}
	var refreshed, skipped bool
	for _, event := range readCIFixEvents(t, root, run.ID) {
		switch event["name"] {
		case "ci.refresh":
			refreshed = true
		case "ci.refresh.skipped":
			skipped = true
		}
	}
	if !refreshed || !skipped {
		t.Fatalf("eventos refresh=%v skipped=%v", refreshed, skipped)
	}

	stub := &stubCIProvider{}
	stub.FreshnessFn = func(context.Context, *RunState, prStatus) (FreshnessResult, error) {
		return FreshnessResult{State: FreshnessStale, CurrentHead: "sha-1", CurrentBase: "b", BranchBase: "b"}, nil
	}
	p.CheckProvider = stub
	p.Cfg.Delivery.ResumePolicy = "refresh"
	run.CIFix.LastRefreshSHA = "sha-1"
	if _, err := p.applyResumePolicy(context.Background(), run, status, nil); !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("esperava ErrDeliveryPending (exhausted), obtive %v", err)
	}
	found := false
	for _, event := range readCIFixEvents(t, root, run.ID) {
		if event["name"] == "ci.refresh.exhausted" {
			found = true
		}
	}
	if !found {
		t.Fatal("evento ci.refresh.exhausted ausente")
	}
}

func TestCIAuditProviderFields(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	p := newResumePipeline(t, root, nil)
	run := newResumeRun(root, t.TempDir())
	run.CIFix.CILogs = map[string]CILogState{
		"verify": {Check: "verify", Provider: "github", ProviderRunID: "123", ProviderJobID: "456"},
	}
	if err := p.pauseCIFixKind(run, "verify", "blocked", "motivo", ""); !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("erro = %v", err)
	}
	blocked := lastEvent(t, root, run.ID, "ci.fix.blocked")
	for _, key := range []string{"provider", "provider_run_id", "provider_job_id", "gh_run_id", "gh_job_id"} {
		if blocked[key] == nil || blocked[key] == "" {
			t.Fatalf("evento ci.fix.blocked sem %q: %+v", key, blocked)
		}
	}

	root2 := t.TempDir()
	p2 := newResumePipeline(t, root2, nil)
	run2 := newResumeRun(root2, t.TempDir())
	run2.CIFix.CILogs = map[string]CILogState{
		"verify": {Check: "verify", Provider: "github", ProviderRunID: "123"},
	}
	if err := p2.pauseCIFixKind(run2, "verify", "blocked", "motivo", ""); !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("erro = %v", err)
	}
	blocked2 := lastEvent(t, root2, run2.ID, "ci.fix.blocked")
	if _, ok := blocked2["provider_job_id"]; ok {
		t.Fatalf("provider_job_id não deveria existir sem job: %+v", blocked2)
	}
	if _, ok := blocked2["gh_job_id"]; ok {
		t.Fatalf("gh_job_id não deveria existir sem job: %+v", blocked2)
	}
}

func setupNoopGH(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\nexit 0\n"
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
}

func lastEvent(t *testing.T, root, runID, name string) map[string]any {
	t.Helper()
	var found map[string]any
	for _, event := range readCIFixEvents(t, root, runID) {
		if event["name"] == name {
			found = event
		}
	}
	if found == nil {
		t.Fatalf("evento %s ausente", name)
	}
	return found
}

func TestLastHeadObservedInitialization(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	p := newResumePipeline(t, root, nil)
	run := newResumeRun(root, t.TempDir())
	run.CIFix = &CIFixState{}
	status := prStatus{State: "OPEN", HeadRefOid: "head-a"}
	external, err := p.reconcileHead(context.Background(), run, status, map[string]bool{})
	if err != nil {
		t.Fatal(err)
	}
	if external {
		t.Fatal("primeira leitura não deveria ser externa")
	}
	if run.CIFix.LastHead != "head-a" || run.CIFix.LastHeadSource != "observed" {
		t.Fatalf("state = %+v", run.CIFix)
	}
	events := readCIFixEvents(t, root, run.ID)
	var observed, externalEvent bool
	for _, event := range events {
		switch event["name"] {
		case "ci.head.observed":
			observed = true
		case "ci.head.external":
			externalEvent = true
		}
	}
	if !observed || externalEvent {
		t.Fatalf("observed=%v external=%v", observed, externalEvent)
	}
}

func TestLastHeadExternalReconcile(t *testing.T) {
	setupNoopGH(t)
	root := t.TempDir()
	worktree := t.TempDir()
	calls := 0
	stub := &stubCIProvider{}
	stub.StatusFn = func(context.Context, *RunState) (prStatus, error) {
		calls++
		head := "head-a"
		if calls > 1 {
			head = "head-b"
		}
		return prStatus{State: "OPEN", Mergeable: "MERGEABLE", HeadRefOid: head}, nil
	}
	p := newResumePipeline(t, root, stub)
	no := false
	p.Cfg.Delivery.RequireCI = &no
	run := newResumeRun(root, worktree)
	run.CIFix = &CIFixState{}

	if err := p.awaitAndMergePR(context.Background(), run, nil, 0, false); err != nil {
		t.Fatalf("awaitAndMergePR: %v", err)
	}
	if !run.PRMerged {
		t.Fatal("PR deveria ter sido mergeado")
	}
	external := lastEvent(t, root, run.ID, "ci.head.external")
	if external["old_head"] != "head-a" || external["new_head"] != "head-b" {
		t.Fatalf("evento external = %+v", external)
	}
	if run.CIFix.LastHeadSource != "external" {
		t.Fatalf("LastHeadSource = %q", run.CIFix.LastHeadSource)
	}
}

func TestCIProviderInterfaceFreshness(t *testing.T) {
	t.Parallel()
	var _ CIProvider = (*githubCIProvider)(nil)
	var _ CIProvider = (*stubCIProvider)(nil)
	p := newResumePipeline(t, t.TempDir(), &stubCIProvider{})
	if _, ok := p.checkProvider().(*stubCIProvider); !ok {
		t.Fatal("checkProvider deveria retornar o provider injetado")
	}
}

func TestInitialDeliveryIgnoresResumePolicy(t *testing.T) {
	setupNoopGH(t)
	root := t.TempDir()
	no := false
	stub := &stubCIProvider{}
	stub.StatusFn = func(context.Context, *RunState) (prStatus, error) {
		return prStatus{State: "OPEN", Mergeable: "MERGEABLE", HeadRefOid: "h"}, nil
	}
	stub.FreshnessFn = func(context.Context, *RunState, prStatus) (FreshnessResult, error) {
		return FreshnessResult{State: FreshnessStale, CurrentHead: "h"}, nil
	}
	p := newResumePipeline(t, root, stub)
	p.Cfg.Delivery.RequireCI = &no
	p.Cfg.Delivery.ResumePolicy = "refresh"
	run := newResumeRun(root, t.TempDir())

	if err := p.awaitAndMergePR(context.Background(), run, nil, 0, false); err != nil {
		t.Fatalf("awaitAndMergePR: %v", err)
	}
	if stub.FreshnessCalls != 0 || stub.RefreshCalls != 0 {
		t.Fatalf("entrega inicial aplicou política: freshness=%d refresh=%d", stub.FreshnessCalls, stub.RefreshCalls)
	}
}

func TestResumeDeliveryAppliesResumePolicy(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	stub := &stubCIProvider{}
	stub.StatusFn = func(context.Context, *RunState) (prStatus, error) {
		return prStatus{State: "OPEN", Mergeable: "MERGEABLE", HeadRefOid: "h"}, nil
	}
	p := newResumePipeline(t, root, stub)
	run := newResumeRun(root, t.TempDir())
	stub.FreshnessFn = func(context.Context, *RunState, prStatus) (FreshnessResult, error) {
		return FreshnessResult{State: FreshnessStale, Reason: "base avançou", CurrentHead: "h", CurrentBase: "b2", BranchBase: "b1"}, nil
	}
	stub.RefreshFn = func(_ context.Context, r *RunState, _ prStatus, sha string) (ProviderAction, error) {
		r.CIFix.LastRefreshSHA = sha
		p.emitCIAudit(r, "ci.refresh", map[string]any{"sha": sha, "kind": "push", "provider": "github"})
		return ProviderAction{Kind: "refresh", Provider: "github", SHA: sha}, nil
	}
	p.Cfg.Delivery.ResumePolicy = "refresh"
	if err := os.MkdirAll(filepath.Join(p.Cfg.RunsDir(), run.ID), 0o755); err != nil {
		t.Fatal(err)
	}

	_, err := p.applyResumePolicy(context.Background(), run, prStatus{State: "OPEN", HeadRefOid: "h"}, nil)
	if err != nil {
		t.Fatalf("primeira avaliação: %v", err)
	}
	_, err = p.applyResumePolicy(context.Background(), run, prStatus{State: "OPEN", HeadRefOid: "h"}, nil)
	if !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("segunda avaliação deveria pausar, obtive %v", err)
	}
	if stub.RefreshCalls != 1 {
		t.Fatalf("RefreshCalls = %d, esperado 1", stub.RefreshCalls)
	}
	if lastEvent(t, root, run.ID, "ci.freshness") == nil {
		t.Fatal("evento ci.freshness ausente")
	}
}

func TestRefreshUnavailablePauses(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	stub := &stubCIProvider{}
	stub.FreshnessFn = func(context.Context, *RunState, prStatus) (FreshnessResult, error) {
		return FreshnessResult{State: FreshnessStale, CurrentHead: "h", CurrentBase: "b2", BranchBase: "b1"}, nil
	}
	stub.RefreshFn = func(context.Context, *RunState, prStatus, string) (ProviderAction, error) {
		return ProviderAction{}, ErrRefreshUnavailable
	}
	p := newResumePipeline(t, root, stub)
	p.Cfg.Delivery.ResumePolicy = "refresh"
	run := newResumeRun(root, t.TempDir())
	_, err := p.applyResumePolicy(context.Background(), run, prStatus{State: "OPEN", HeadRefOid: "h"}, nil)
	if !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("esperava ErrDeliveryPending, obtive %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(run.Worktree, ".aiw-run", "ci-blockers.md")); statErr != nil {
		t.Fatalf("ci-blockers.md ausente: %v", statErr)
	}
}
