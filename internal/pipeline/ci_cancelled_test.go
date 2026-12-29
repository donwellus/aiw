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

	"github.com/donwellus/aiw/internal/ci"
	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/telemetry"
	"github.com/donwellus/aiw/internal/worktree"
)

func TestCheckActionableClassification(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name       string
		check      prCheck
		failed     bool
		cancelled  bool
		inProgress bool
	}{
		{name: "failure", check: prCheck{TypeName: "CheckRun", Status: "COMPLETED", Conclusion: "FAILURE"}, failed: true},
		{name: "timed_out lower", check: prCheck{Status: " completed ", Conclusion: " timed_out "}, failed: true},
		{name: "action_required", check: prCheck{Status: "COMPLETED", Conclusion: "ACTION_REQUIRED"}, failed: true},
		{name: "startup_failure", check: prCheck{Status: "COMPLETED", Conclusion: "STARTUP_FAILURE"}, failed: true},
		{name: "cancelled", check: prCheck{Status: "COMPLETED", Conclusion: "CANCELLED"}, cancelled: true},
		{name: "skipped", check: prCheck{Status: "COMPLETED", Conclusion: "SKIPPED"}},
		{name: "neutral", check: prCheck{Status: "COMPLETED", Conclusion: "NEUTRAL"}},
		{name: "success", check: prCheck{Status: "COMPLETED", Conclusion: "SUCCESS"}},
		{name: "stale", check: prCheck{Status: "COMPLETED", Conclusion: "STALE"}},
		{name: "in progress", check: prCheck{Status: "IN_PROGRESS"}, inProgress: true},
		{name: "queued", check: prCheck{Status: "QUEUED"}, inProgress: true},
		{name: "status failure", check: prCheck{TypeName: "StatusContext", State: "FAILURE"}, failed: true},
		{name: "status error", check: prCheck{TypeName: "StatusContext", State: " error "}, failed: true},
		{name: "status pending", check: prCheck{TypeName: "StatusContext", State: "PENDING"}, inProgress: true},
		{name: "status expected", check: prCheck{TypeName: "StatusContext", State: "EXPECTED"}, inProgress: true},
		{name: "status empty", check: prCheck{TypeName: "StatusContext"}, inProgress: true},
		{name: "status success", check: prCheck{TypeName: "StatusContext", State: "SUCCESS"}},
		{name: "status cancelled", check: prCheck{TypeName: "StatusContext", State: "CANCELLED"}, cancelled: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := checkFailed(tc.check); got != tc.failed {
				t.Fatalf("checkFailed = %v, esperado %v", got, tc.failed)
			}
			if got := checkCancelled(tc.check); got != tc.cancelled {
				t.Fatalf("checkCancelled = %v, esperado %v", got, tc.cancelled)
			}
			if got := checkInProgress(tc.check); got != tc.inProgress {
				t.Fatalf("checkInProgress = %v, esperado %v", got, tc.inProgress)
			}
		})
	}
}

func TestFailedCIFixChecksFiltersNonActionableKeepsOrder(t *testing.T) {
	t.Parallel()
	p := cifixPipeline("lint", "test*", "security")
	status := prStatus{StatusChecks: []prCheck{
		{Name: "test (macos-latest, go stable)", Status: "COMPLETED", Conclusion: "CANCELLED"},
		{Name: "lint", Status: "COMPLETED", Conclusion: "FAILURE"},
		{Name: "skipped", Status: "COMPLETED", Conclusion: "SKIPPED"},
		{Name: "neutral", Status: "COMPLETED", Conclusion: "NEUTRAL"},
		{Name: "test (ubuntu-latest, go stable)", Status: "IN_PROGRESS"},
		{Name: "security", Status: "COMPLETED", Conclusion: "TIMED_OUT"},
		{Name: "test (windows-latest, go stable)", Status: "COMPLETED", Conclusion: "FAILURE"},
	}}
	failed := p.failedCIFixChecks(status)
	if len(failed) != 3 {
		t.Fatalf("failed = %+v; esperado 3 falhas reais", failed)
	}
	want := []string{"lint", "security", "test (windows-latest, go stable)"}
	for i, name := range want {
		if failed[i].Name != name {
			t.Fatalf("failed[%d] = %q, esperado %q", i, failed[i].Name, name)
		}
	}
}

func TestEvaluatePRStatusAndRequiredCheckIgnoreCancelled(t *testing.T) {
	t.Parallel()
	p := &Pipeline{Cfg: &config.Config{Delivery: config.DeliveryConfig{
		RequireCI:      boolPtr(true),
		RequiredChecks: []string{"verify"},
	}}}
	for _, conclusion := range []string{"CANCELLED", "SKIPPED", "NEUTRAL", "STALE"} {
		status := prStatus{
			State:     "OPEN",
			Mergeable: "MERGEABLE",
			StatusChecks: []prCheck{
				{Name: "verify", Status: "COMPLETED", Conclusion: conclusion},
			},
		}
		if name, failed := p.requiredCheckFailed(status); failed {
			t.Fatalf("%s: requiredCheckFailed = %q, deveria ser falso", conclusion, name)
		}
		ready, pending, reason := p.evaluatePRStatus(status)
		if ready || !pending || reason != "" {
			t.Fatalf("%s: ready=%v pending=%v reason=%q; esperado pendente sem falha", conclusion, ready, pending, reason)
		}
	}
	failedStatus := prStatus{
		State:        "OPEN",
		Mergeable:    "MERGEABLE",
		StatusChecks: []prCheck{{Name: "verify", Status: "COMPLETED", Conclusion: "FAILURE"}},
	}
	if _, failed := p.requiredCheckFailed(failedStatus); !failed {
		t.Fatal("FAILURE deveria continuar sendo falha obrigatória")
	}
	if _, _, reason := p.evaluatePRStatus(failedStatus); reason != "check verify falhou" {
		t.Fatalf("reason = %q, esperado check verify falhou", reason)
	}
}

// routingCIProvider devolve resultados de log por requisição, permitindo
// simular falhas transitórias em alguns checks e sucesso em outros.
type routingCIProvider struct {
	mu    sync.Mutex
	calls []ci.LogRequest
	fetch func(req ci.LogRequest) (ci.LogResult, error)
}

func (r *routingCIProvider) FetchFailureLog(_ context.Context, req ci.LogRequest) (ci.LogResult, error) {
	r.mu.Lock()
	r.calls = append(r.calls, req)
	r.mu.Unlock()
	return r.fetch(req)
}

func (r *routingCIProvider) requests() []ci.LogRequest {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]ci.LogRequest(nil), r.calls...)
}

type cifixPushEnv struct {
	p     *Pipeline
	cfg   *config.Config
	run   *RunState
	stub  *stubCIProvider
	ci    *routingCIProvider
	trace telemetry.Trace
}

func newCIFixPushEnv(t *testing.T, runID string, ciFixChecks, requiredChecks []string) *cifixPushEnv {
	t.Helper()
	root, cfg, ref, task := setupProject(t, "    spec: auto\n    plan: auto\n")
	repo := filepath.Join(root, "demo")
	addGitHubRemoteMappedToBare(t, repo, "origin")
	cfg.Codebase.Remote = "origin"
	cfg.Delivery.Mode = DeliveryModePR
	cfg.Delivery.CIFix = boolPtr(true)
	cfg.Delivery.CIFixChecks = ciFixChecks
	cfg.Delivery.RequireCI = boolPtr(true)
	cfg.Delivery.RequiredChecks = requiredChecks
	cfg.Delivery.ResumePolicy = "off"
	cfg.Delivery.ExternalReview = "ignore"
	cfg.Delivery.ResolveConflicts = "off"
	cfg.Delivery.MaxCIFixRounds = 3
	cfg.Delivery.CIPollInterval = config.Duration(time.Millisecond)
	cfg.Delivery.CITimeout = config.Duration(2 * time.Second)

	script := filepath.Join(t.TempDir(), "fixer.sh")
	body := "#!/bin/sh\n" +
		"printf 'correção ci\\n' >> ci-fix-change.txt\n" +
		"printf 'DECISION: FIX_CODE\\nCOMMIT: fix(ci): corrige check\\nDETAILS: ajuste\\n'\n"
	if err := writeExecutable(script, body); err != nil {
		t.Fatal(err)
	}
	cfg.Engines["fixer"] = config.EngineConfig{Driver: "exec", Command: []string{script}}
	cfg.Stages = map[string]config.StageConfig{"correct": {Engine: "fixer"}}

	run, wt := seedDeliveryRun(t, cfg, task, ref, runID, DeliveryModePR)
	wt.Remote = "origin"
	run.CodebaseRemote = "origin"
	run.CodebaseProvider = "github"
	run.PRURL = "https://github.com/owner/repo/pull/224"
	run.Delivery = &DeliveryState{Provider: "github", Kind: "pull_request", URL: run.PRURL, Branch: run.Branch, Status: DeliveryStatusAwaitingReview}
	if err := SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}

	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()
	stub := &stubCIProvider{}
	router := &routingCIProvider{fetch: func(req ci.LogRequest) (ci.LogResult, error) {
		return ci.LogResult{
			Log:      req.CheckName + " falhou\n",
			Metadata: ci.LogMetadata{Provider: "github", Check: req.CheckName, Conclusion: "FAILURE"},
		}, nil
	}}
	p.CheckProvider = stub
	p.CI = router
	trace := p.Telemetry.Start(context.Background(), telemetry.TraceInfo{ID: run.ID, Name: "test.ci-cancelled"})
	return &cifixPushEnv{p: p, cfg: cfg, run: run, stub: stub, ci: router, trace: trace}
}

func writeExecutable(path, content string) error {
	return os.WriteFile(path, []byte(content), 0o755)
}

func worktreeForRun(run *RunState) *worktree.Worktree {
	return &worktree.Worktree{
		Repo:       run.Repo,
		Path:       run.Worktree,
		Branch:     run.Branch,
		BaseCommit: run.BaseCommit,
		Remote:     remoteEfetivo(run),
	}
}

func checkByName(name, status, conclusion string) prCheck {
	return prCheck{Name: name, Status: status, Conclusion: conclusion, DetailsURL: "https://github.com/owner/repo/actions/runs/1/job/2"}
}

func blockerEvents(t *testing.T, root, runID string) []map[string]any {
	t.Helper()
	var found []map[string]any
	for _, event := range readCIFixEvents(t, root, runID) {
		if event["name"] == "ci.fix.blocked" {
			found = append(found, event)
		}
	}
	return found
}

func TestAwaitAndMergePRLintFailureAndCancelledTestFixesLint(t *testing.T) {
	t.Parallel()
	env := newCIFixPushEnv(t, "run-ci-lint-cancelled", []string{"lint", "test*"}, []string{"lint", "test (macos-latest, go stable)"})
	const cancelledName = "test (macos-latest, go stable)"
	env.stub.StatusFn = func(context.Context, *RunState) (prStatus, error) {
		if env.stub.ChecksCalls == 1 {
			return prStatus{
				State: "OPEN", Mergeable: "MERGEABLE",
				StatusChecks: []prCheck{
					checkByName("lint", "COMPLETED", "FAILURE"),
					checkByName(cancelledName, "COMPLETED", "CANCELLED"),
				},
			}, nil
		}
		return prStatus{
			State: "OPEN", Mergeable: "MERGEABLE",
			StatusChecks: []prCheck{
				checkByName("lint", "COMPLETED", "SUCCESS"),
				checkByName(cancelledName, "COMPLETED", "CANCELLED"),
			},
		}, nil
	}

	err := env.p.awaitAndMergePR(context.Background(), env.run, env.trace, 0, false)
	if !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("erro = %v, esperado ErrDeliveryPending", err)
	}
	requests := env.ci.requests()
	if len(requests) != 1 || requests[0].CheckName != "lint" {
		t.Fatalf("requisições de log = %+v; esperado apenas lint", requests)
	}
	if env.run.CIFix.Rounds != 1 {
		t.Fatalf("Rounds = %d, esperado 1", env.run.CIFix.Rounds)
	}
	if _, ok := env.run.CIFix.CILogs["lint"]; !ok {
		t.Fatalf("CILogs[lint] ausente: %+v", env.run.CIFix.CILogs)
	}
	if _, ok := env.run.CIFix.CILogs[cancelledName]; ok {
		t.Fatalf("não deveria capturar log do check cancelled: %+v", env.run.CIFix.CILogs)
	}
	if _, err := os.Stat(filepath.Join(env.run.Worktree, ".aiw-run", "ci-failure-lint.log")); err != nil {
		t.Fatalf("ci-failure-lint.log ausente: %v", err)
	}
	if env.stub.ChecksCalls != 2 {
		t.Fatalf("ChecksCalls = %d, esperado 2", env.stub.ChecksCalls)
	}

	events := prJSONDeliveryEvents(t, env.cfg, env.run.ID)
	pushed := findPRJSONEvent(events, "ci.fix.pushed")
	if len(pushed) != 1 || pushed[0]["check"] != "lint" {
		t.Fatalf("ci.fix.pushed = %+v; esperado lint", pushed)
	}
	blocked := blockerEvents(t, env.cfg.Root, env.run.ID)
	if len(blocked) != 1 {
		t.Fatalf("ci.fix.blocked = %+v; esperado 1", blocked)
	}
	if blocked[0]["kind"] != "cancelled" {
		t.Fatalf("kind = %v, esperado cancelled", blocked[0]["kind"])
	}
	if !strings.Contains(blocked[0]["check"].(string), cancelledName) || !strings.Contains(blocked[0]["reason"].(string), cancelledName) {
		t.Fatalf("blocker sem nome do check cancelled: %+v", blocked[0])
	}
	if !strings.Contains(blocked[0]["reason"].(string), "retome o fluxo do AIW") {
		t.Fatalf("blocker sem instrução humana: %+v", blocked[0])
	}
	for _, event := range events {
		if event["kind"] == "timeout" {
			t.Fatalf("evento de timeout inesperado: %+v", event)
		}
	}
	blockers := readFileString(t, filepath.Join(env.run.Worktree, ".aiw-run", "ci-blockers.md"))
	if !strings.Contains(blockers, cancelledName) || !strings.Contains(blockers, "retome o fluxo do AIW") {
		t.Fatalf("ci-blockers.md sem instrução/nome:\n%s", blockers)
	}
	if env.run.CIFix.BlockersPath == "" {
		t.Fatal("BlockersPath vazio")
	}
}

func TestAwaitAndMergePRMultipleRealFailuresTransientFirstDoesNotStop(t *testing.T) {
	t.Parallel()
	env := newCIFixPushEnv(t, "run-ci-multi-real", []string{"lint", "security"}, []string{"lint", "security"})
	lintCalls := 0
	env.ci.fetch = func(req ci.LogRequest) (ci.LogResult, error) {
		if req.CheckName == "lint" {
			lintCalls++
			if lintCalls == 1 {
				return ci.LogResult{Status: "in_progress", Transient: true}, ci.ErrTransient
			}
		}
		return ci.LogResult{
			Log:      req.CheckName + " falhou\n",
			Metadata: ci.LogMetadata{Provider: "github", Check: req.CheckName, Conclusion: "FAILURE"},
		}, nil
	}
	env.stub.StatusFn = func(context.Context, *RunState) (prStatus, error) {
		switch env.stub.ChecksCalls {
		case 1:
			return prStatus{State: "OPEN", Mergeable: "MERGEABLE", StatusChecks: []prCheck{
				checkByName("lint", "COMPLETED", "FAILURE"),
				checkByName("security", "COMPLETED", "FAILURE"),
			}}, nil
		case 2:
			return prStatus{State: "OPEN", Mergeable: "MERGEABLE", StatusChecks: []prCheck{
				checkByName("lint", "COMPLETED", "FAILURE"),
				checkByName("security", "COMPLETED", "CANCELLED"),
			}}, nil
		default:
			return prStatus{State: "OPEN", Mergeable: "MERGEABLE", StatusChecks: []prCheck{
				checkByName("lint", "COMPLETED", "SUCCESS"),
				checkByName("security", "COMPLETED", "CANCELLED"),
			}}, nil
		}
	}

	err := env.p.awaitAndMergePR(context.Background(), env.run, env.trace, 0, false)
	if !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("erro = %v, esperado ErrDeliveryPending", err)
	}
	requests := env.ci.requests()
	if len(requests) != 3 {
		t.Fatalf("requisições = %+v; esperado 3 (lint transitório, security, lint)", requests)
	}
	wantChecks := []string{"lint", "security", "lint"}
	for i, want := range wantChecks {
		if requests[i].CheckName != want {
			t.Fatalf("requisição[%d] = %q, esperado %q", i, requests[i].CheckName, want)
		}
	}
	pushed := findPRJSONEvent(prJSONDeliveryEvents(t, env.cfg, env.run.ID), "ci.fix.pushed")
	if len(pushed) != 2 {
		t.Fatalf("ci.fix.pushed = %+v; esperado 2", pushed)
	}
	if pushed[0]["check"] != "security" || pushed[1]["check"] != "lint" {
		t.Fatalf("ordem dos pushes = %+v; esperado security, lint", pushed)
	}
	if env.run.CIFix.Rounds != 2 {
		t.Fatalf("Rounds = %d, esperado 2", env.run.CIFix.Rounds)
	}
	blocked := blockerEvents(t, env.cfg.Root, env.run.ID)
	if len(blocked) != 1 || blocked[0]["kind"] != "cancelled" {
		t.Fatalf("ci.fix.blocked = %+v; esperado 1 cancelled", blocked)
	}
}

func TestRemediateCIFailuresSkipsTransientToNextCandidate(t *testing.T) {
	t.Parallel()
	env := newCIFixPushEnv(t, "run-ci-remediate-helper", []string{"lint", "security"}, []string{"lint", "security"})
	transientLint := 0
	env.ci.fetch = func(req ci.LogRequest) (ci.LogResult, error) {
		if req.CheckName == "lint" {
			transientLint++
			if transientLint == 1 {
				return ci.LogResult{Transient: true}, ci.ErrTransient
			}
		}
		return ci.LogResult{Log: "falhou\n", Metadata: ci.LogMetadata{Check: req.CheckName}}, nil
	}
	wt := worktreeForRun(env.run)
	lint := checkByName("lint", "COMPLETED", "FAILURE")
	security := checkByName("security", "COMPLETED", "FAILURE")

	fixed, transient, err := env.p.remediateCIFailures(context.Background(), env.run, env.trace, wt, []prCheck{lint, security}, 0)
	if err != nil || !fixed || transient != nil {
		t.Fatalf("fixed=%v transient=%+v err=%v; esperado fixed", fixed, transient, err)
	}

	env2 := newCIFixPushEnv(t, "run-ci-remediate-all-transient", []string{"lint", "security"}, []string{"lint", "security"})
	env2.ci.fetch = func(req ci.LogRequest) (ci.LogResult, error) {
		return ci.LogResult{Transient: true}, ci.ErrTransient
	}
	wt2 := worktreeForRun(env2.run)
	fixed, transient, err = env2.p.remediateCIFailures(context.Background(), env2.run, env2.trace, wt2, []prCheck{lint, security}, 0)
	if err != nil || fixed || transient == nil || transient.Name != "lint" {
		t.Fatalf("fixed=%v transient=%+v err=%v; esperado transient lint", fixed, transient, err)
	}

	env3 := newCIFixPushEnv(t, "run-ci-remediate-permanent", []string{"lint", "security"}, []string{"lint", "security"})
	env3.ci.fetch = func(req ci.LogRequest) (ci.LogResult, error) {
		if req.CheckName == "lint" {
			return ci.LogResult{Transient: true}, ci.ErrTransient
		}
		return ci.LogResult{}, ci.ErrPermanent
	}
	wt3 := worktreeForRun(env3.run)
	fixed, _, err = env3.p.remediateCIFailures(context.Background(), env3.run, env3.trace, wt3, []prCheck{lint, security}, 0)
	if err == nil || fixed || !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("fixed=%v err=%v; esperado blocker ErrDeliveryPending", fixed, err)
	}
}

func TestAwaitAndMergePRCancelledOnlyPausesHuman(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	worktree := t.TempDir()
	provider := &fakeCIProvider{}
	p := newPausablePipeline(t, root, provider)
	yes := true
	p.Cfg.Delivery.CIFix = &yes
	p.Cfg.Delivery.CIFixChecks = []string{"verify"}
	p.Cfg.Delivery.RequiredChecks = []string{"verify"}
	stub := &stubCIProvider{Status: prStatus{
		State: "OPEN", Mergeable: "MERGEABLE",
		StatusChecks: []prCheck{{Name: "verify", Status: "COMPLETED", Conclusion: "CANCELLED"}},
	}}
	p.CheckProvider = stub
	run := &RunState{
		ID:       "run-ci-cancelled-only",
		Repo:     root,
		Worktree: worktree,
		PRURL:    "https://github.com/o/r/pull/1",
		CIFix:    &CIFixState{},
	}

	err := p.awaitAndMergePR(context.Background(), run, nil, 0, false)
	if !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("erro = %v, esperado ErrDeliveryPending", err)
	}
	if len(provider.requests()) != 0 {
		t.Fatalf("nenhum log deveria ser capturado: %+v", provider.requests())
	}
	if run.CIFix.Rounds != 0 {
		t.Fatalf("Rounds = %d, esperado 0", run.CIFix.Rounds)
	}
	if stub.ChecksCalls != 1 {
		t.Fatalf("ChecksCalls = %d, esperado 1", stub.ChecksCalls)
	}
	blocked := blockerEvents(t, root, run.ID)
	if len(blocked) != 1 || blocked[0]["kind"] != "cancelled" {
		t.Fatalf("ci.fix.blocked = %+v; esperado 1 cancelled", blocked)
	}
	for _, path := range []string{
		filepath.Join(worktree, ".aiw-run", "ci-blockers.md"),
		filepath.Join(p.runDir(run), "ci-blockers.md"),
	} {
		content := readFileString(t, path)
		if !strings.Contains(content, "verify") || !strings.Contains(content, "retome o fluxo do AIW") {
			t.Fatalf("%s sem nome/instrução:\n%s", path, content)
		}
	}
	if run.CIFix.BlockersPath == "" {
		t.Fatal("BlockersPath vazio")
	}
}

func TestAwaitAndMergePRMultipleCancelledListsAll(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	worktree := t.TempDir()
	p := newPausablePipeline(t, root, &fakeCIProvider{})
	p.Cfg.Delivery.RequiredChecks = []string{"alpha", "beta"}
	stub := &stubCIProvider{Status: prStatus{
		State: "OPEN", Mergeable: "MERGEABLE",
		StatusChecks: []prCheck{
			{Name: "alpha", Status: "COMPLETED", Conclusion: "CANCELLED"},
			{Name: "beta", Status: "COMPLETED", Conclusion: "CANCELLED"},
		},
	}}
	p.CheckProvider = stub
	run := &RunState{ID: "run-ci-multi-cancelled", Repo: root, Worktree: worktree, PRURL: "https://github.com/o/r/pull/1", CIFix: &CIFixState{}}

	if err := p.awaitAndMergePR(context.Background(), run, nil, 0, false); !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("erro = %v, esperado ErrDeliveryPending", err)
	}
	blocked := blockerEvents(t, root, run.ID)
	if len(blocked) != 1 || blocked[0]["kind"] != "cancelled" {
		t.Fatalf("ci.fix.blocked = %+v", blocked)
	}
	checkField, _ := blocked[0]["check"].(string)
	reasonField, _ := blocked[0]["reason"].(string)
	for _, name := range []string{"alpha", "beta"} {
		if !strings.Contains(checkField, name) || !strings.Contains(reasonField, name) {
			t.Fatalf("blocker sem %q: check=%q reason=%q", name, checkField, reasonField)
		}
	}
}

func TestAwaitAndMergePRCancelledWaitsForPendingRequired(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	worktree := t.TempDir()
	p := newPausablePipeline(t, root, &fakeCIProvider{})
	p.Cfg.Delivery.RequiredChecks = []string{"cancelled-check", "pending-check"}
	stub := &stubCIProvider{}
	stub.StatusFn = func(context.Context, *RunState) (prStatus, error) {
		pendingStatus := "IN_PROGRESS"
		if stub.ChecksCalls >= 2 {
			pendingStatus = "COMPLETED"
		}
		return prStatus{
			State: "OPEN", Mergeable: "MERGEABLE",
			StatusChecks: []prCheck{
				{Name: "cancelled-check", Status: "COMPLETED", Conclusion: "CANCELLED"},
				{Name: "pending-check", Status: pendingStatus, Conclusion: func() string {
					if stub.ChecksCalls >= 2 {
						return "SUCCESS"
					}
					return ""
				}()},
			},
		}, nil
	}
	p.CheckProvider = stub
	run := &RunState{ID: "run-ci-cancelled-pending", Repo: root, Worktree: worktree, PRURL: "https://github.com/o/r/pull/1", CIFix: &CIFixState{}}

	if err := p.awaitAndMergePR(context.Background(), run, nil, 0, false); !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("erro = %v, esperado ErrDeliveryPending", err)
	}
	if stub.ChecksCalls < 2 {
		t.Fatalf("ChecksCalls = %d, esperado >=2 (aguardar pendente)", stub.ChecksCalls)
	}
	blocked := blockerEvents(t, root, run.ID)
	if len(blocked) != 1 || blocked[0]["kind"] != "cancelled" {
		t.Fatalf("ci.fix.blocked = %+v; esperado cancelled após concluir pendente", blocked)
	}
}

func TestPRReviewPassCancelledOnlyReturnsChecksFailed(t *testing.T) {
	t.Parallel()
	f := newDeliveryPollFixture(t, "run-pr-cancelled-only")
	f.cfg.Delivery.RequireCI = boolPtr(true)
	f.cfg.Delivery.RequiredChecks = []string{"verify"}
	provider := &routingCIProvider{fetch: func(ci.LogRequest) (ci.LogResult, error) {
		t.Fatal("não deveria capturar log de check cancelled")
		return ci.LogResult{}, nil
	}}
	f.pipeline.CI = provider
	f.stub.Status = prStatus{
		State: "OPEN", Mergeable: "MERGEABLE", ReviewDecision: "APPROVED",
		StatusChecks: []prCheck{{Name: "verify", Status: "COMPLETED", Conclusion: "CANCELLED"}},
	}
	trace := f.pipeline.Telemetry.Start(context.Background(), telemetry.TraceInfo{ID: f.run.ID, Name: "test.pr-cancelled"})
	out, err := f.pipeline.prReviewPass(context.Background(), f.run, trace, 0, false, passPeriodic)
	if !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("erro = %v, esperado ErrDeliveryPending", err)
	}
	if out.Result != DeliveryPollChecksFailed {
		t.Fatalf("Result = %q, esperado %q", out.Result, DeliveryPollChecksFailed)
	}
	if !strings.Contains(out.Reason, "verify") || !strings.Contains(out.Reason, "retome o fluxo do AIW") {
		t.Fatalf("Reason = %q", out.Reason)
	}
	if len(provider.requests()) != 0 {
		t.Fatalf("provider chamado: %+v", provider.requests())
	}
	if f.run.CIFix != nil && f.run.CIFix.Rounds != 0 {
		t.Fatalf("Rounds = %d, esperado 0", f.run.CIFix.Rounds)
	}
	blocked := blockerEvents(t, f.cfg.Root, f.run.ID)
	if len(blocked) != 1 || blocked[0]["kind"] != "cancelled" {
		t.Fatalf("ci.fix.blocked = %+v", blocked)
	}
}

func TestPollDeliveryManualCancelledOnlyReturnsChecksFailed(t *testing.T) {
	t.Parallel()
	f := newManualDeliveryPollFixture(t, "run-poll-cancelled-only")
	f.cfg.Delivery.RequireCI = boolPtr(true)
	f.cfg.Delivery.RequiredChecks = []string{"verify"}
	provider := &routingCIProvider{fetch: func(ci.LogRequest) (ci.LogResult, error) {
		t.Fatal("não deveria capturar log de check cancelled")
		return ci.LogResult{}, nil
	}}
	f.pipeline.CI = provider
	f.stub.Status = prStatus{
		State: "OPEN", Mergeable: "MERGEABLE", ReviewDecision: "APPROVED",
		StatusChecks: []prCheck{{Name: "verify", Status: "COMPLETED", Conclusion: "CANCELLED"}},
	}
	result, err := f.pipeline.PollDelivery(context.Background(), f.run.ID)
	if err != nil {
		t.Fatalf("PollDelivery: %v", err)
	}
	if result.Result != DeliveryPollChecksFailed || !strings.Contains(result.Reason, "verify") {
		t.Fatalf("resultado = %+v", result)
	}
	if len(f.seam.mergeCalls()) != 0 {
		t.Fatalf("não deveria armar merge: %+v", f.seam.mergeCalls())
	}
	loaded := f.reload(t)
	if loaded.Delivery == nil || loaded.Delivery.Status != DeliveryStatusNeedsDecision {
		t.Fatalf("delivery status = %+v; esperado needs_decision", loaded.Delivery)
	}
	poll := lastEvent(t, f.cfg.Root, f.run.ID, "delivery.poll")
	if poll["result"] != DeliveryPollChecksFailed || !strings.Contains(poll["reason"].(string), "verify") {
		t.Fatalf("delivery.poll = %+v", poll)
	}
}

func TestPRReviewPassMultipleCancelledListsAll(t *testing.T) {
	t.Parallel()
	f := newDeliveryPollFixture(t, "run-pr-multi-cancelled")
	f.cfg.Delivery.RequireCI = boolPtr(true)
	f.cfg.Delivery.RequiredChecks = []string{"alpha", "beta"}
	f.pipeline.CI = &routingCIProvider{fetch: func(ci.LogRequest) (ci.LogResult, error) {
		t.Fatal("não deveria capturar log")
		return ci.LogResult{}, nil
	}}
	f.stub.Status = prStatus{
		State: "OPEN", Mergeable: "MERGEABLE", ReviewDecision: "APPROVED",
		StatusChecks: []prCheck{
			{Name: "alpha", Status: "COMPLETED", Conclusion: "CANCELLED"},
			{Name: "beta", Status: "COMPLETED", Conclusion: "CANCELLED"},
		},
	}
	trace := f.pipeline.Telemetry.Start(context.Background(), telemetry.TraceInfo{ID: f.run.ID, Name: "test.pr-multi-cancelled"})
	out, err := f.pipeline.prReviewPass(context.Background(), f.run, trace, 0, false, passPeriodic)
	if !errors.Is(err, ErrDeliveryPending) || out.Result != DeliveryPollChecksFailed {
		t.Fatalf("out=%+v err=%v", out, err)
	}
	for _, name := range []string{"alpha", "beta"} {
		if !strings.Contains(out.Reason, name) {
			t.Fatalf("Reason = %q; falta %q", out.Reason, name)
		}
	}
	blocked := blockerEvents(t, f.cfg.Root, f.run.ID)
	if len(blocked) != 1 || blocked[0]["kind"] != "cancelled" {
		t.Fatalf("ci.fix.blocked = %+v", blocked)
	}
	if !strings.Contains(blocked[0]["check"].(string), "alpha") || !strings.Contains(blocked[0]["check"].(string), "beta") {
		t.Fatalf("check = %v", blocked[0]["check"])
	}
}

func TestPRReviewPassCancelledWithPendingRequiredReturnsPending(t *testing.T) {
	t.Parallel()
	f := newDeliveryPollFixture(t, "run-pr-cancelled-pending")
	f.cfg.Delivery.RequireCI = boolPtr(true)
	f.cfg.Delivery.RequiredChecks = []string{"cancelled-check", "pending-check"}
	f.pipeline.CI = &routingCIProvider{fetch: func(ci.LogRequest) (ci.LogResult, error) {
		t.Fatal("não deveria capturar log")
		return ci.LogResult{}, nil
	}}
	f.stub.Status = prStatus{
		State: "OPEN", Mergeable: "MERGEABLE", ReviewDecision: "APPROVED",
		StatusChecks: []prCheck{
			{Name: "cancelled-check", Status: "COMPLETED", Conclusion: "CANCELLED"},
			{Name: "pending-check", Status: "IN_PROGRESS"},
		},
	}
	trace := f.pipeline.Telemetry.Start(context.Background(), telemetry.TraceInfo{ID: f.run.ID, Name: "test.pr-cancelled-pending"})
	out, err := f.pipeline.prReviewPass(context.Background(), f.run, trace, 0, false, passPeriodic)
	if err != nil {
		t.Fatalf("prReviewPass: %v", err)
	}
	if out.Result != DeliveryPollChecksPending {
		t.Fatalf("Result = %q, esperado %q", out.Result, DeliveryPollChecksPending)
	}
	if blocked := blockerEvents(t, f.cfg.Root, f.run.ID); len(blocked) != 0 {
		t.Fatalf("não deveria bloquear com pendente: %+v", blocked)
	}

	f.stub.Status.StatusChecks[1] = prCheck{Name: "pending-check", Status: "COMPLETED", Conclusion: "SUCCESS"}
	out, err = f.pipeline.prReviewPass(context.Background(), f.run, trace, 0, false, passPeriodic)
	if !errors.Is(err, ErrDeliveryPending) || out.Result != DeliveryPollChecksFailed {
		t.Fatalf("out=%+v err=%v; esperado blocker cancelled", out, err)
	}
	if blocked := blockerEvents(t, f.cfg.Root, f.run.ID); len(blocked) != 1 || blocked[0]["kind"] != "cancelled" {
		t.Fatalf("ci.fix.blocked = %+v", blocked)
	}
}

func TestPRReviewPassIteratesCandidatesOnTransient(t *testing.T) {
	t.Parallel()
	env := newCIFixPushEnv(t, "run-pr-iterates-transient", []string{"lint", "security"}, []string{"lint", "security"})
	env.ci.fetch = func(req ci.LogRequest) (ci.LogResult, error) {
		if req.CheckName == "lint" {
			return ci.LogResult{Transient: true}, ci.ErrTransient
		}
		return ci.LogResult{Log: "security falhou\n", Metadata: ci.LogMetadata{Check: "security"}}, nil
	}
	env.stub.Status = prStatus{
		State: "OPEN", Mergeable: "MERGEABLE", ReviewDecision: "APPROVED",
		StatusChecks: []prCheck{
			checkByName("lint", "COMPLETED", "FAILURE"),
			checkByName("security", "COMPLETED", "FAILURE"),
		},
	}
	out, err := env.p.prReviewPass(context.Background(), env.run, env.trace, 0, false, passPeriodic)
	if err != nil {
		t.Fatalf("prReviewPass: %v", err)
	}
	if out.Result != DeliveryPollChanged || !out.Changed {
		t.Fatalf("out = %+v; esperado changed", out)
	}
	requests := env.ci.requests()
	if len(requests) != 2 || requests[0].CheckName != "lint" || requests[1].CheckName != "security" {
		t.Fatalf("requisições = %+v", requests)
	}
	pushed := findPRJSONEvent(prJSONDeliveryEvents(t, env.cfg, env.run.ID), "ci.fix.pushed")
	if len(pushed) != 1 || pushed[0]["check"] != "security" {
		t.Fatalf("ci.fix.pushed = %+v", pushed)
	}
	if env.run.CIFix.Rounds != 1 {
		t.Fatalf("Rounds = %d, esperado 1", env.run.CIFix.Rounds)
	}

	// Todos transitórios: retorna pendência sem blocker nem timeout.
	env2 := newCIFixPushEnv(t, "run-pr-all-transient", []string{"lint", "security"}, []string{"lint", "security"})
	env2.ci.fetch = func(ci.LogRequest) (ci.LogResult, error) {
		return ci.LogResult{Transient: true}, ci.ErrTransient
	}
	env2.stub.Status = prStatus{
		State: "OPEN", Mergeable: "MERGEABLE", ReviewDecision: "APPROVED",
		StatusChecks: []prCheck{
			checkByName("lint", "COMPLETED", "FAILURE"),
			checkByName("security", "COMPLETED", "FAILURE"),
		},
	}
	out, err = env2.p.prReviewPass(context.Background(), env2.run, env2.trace, 0, false, passPeriodic)
	if err != nil {
		t.Fatalf("prReviewPass all transient: %v", err)
	}
	if out.Result != DeliveryPollChecksPending {
		t.Fatalf("out = %+v; esperado checks_pending", out)
	}
	if len(blockerEvents(t, env2.cfg.Root, env2.run.ID)) != 0 {
		t.Fatal("não deveria emitir blocker com transitório")
	}
	if env2.run.CIFix.Rounds != 0 {
		t.Fatalf("Rounds = %d, esperado 0", env2.run.CIFix.Rounds)
	}
}

func TestPRReviewPassRealFailureTakesPrecedenceOverCancelled(t *testing.T) {
	t.Parallel()
	env := newCIFixPushEnv(t, "run-pr-real-precedence", []string{"lint"}, []string{"lint", "security"})
	env.stub.Status = prStatus{
		State: "OPEN", Mergeable: "MERGEABLE", ReviewDecision: "APPROVED",
		StatusChecks: []prCheck{
			checkByName("lint", "COMPLETED", "FAILURE"),
			checkByName("security", "COMPLETED", "CANCELLED"),
		},
	}
	out, err := env.p.prReviewPass(context.Background(), env.run, env.trace, 0, false, passPeriodic)
	if err != nil {
		t.Fatalf("prReviewPass: %v", err)
	}
	if out.Result != DeliveryPollChanged {
		t.Fatalf("out = %+v; esperado remediar lint", out)
	}
	pushed := findPRJSONEvent(prJSONDeliveryEvents(t, env.cfg, env.run.ID), "ci.fix.pushed")
	if len(pushed) != 1 || pushed[0]["check"] != "lint" {
		t.Fatalf("ci.fix.pushed = %+v", pushed)
	}
	if blocked := blockerEvents(t, env.cfg.Root, env.run.ID); len(blocked) != 0 {
		t.Fatalf("não deveria acionar blocker cancelled com falha real: %+v", blocked)
	}

	env2 := newCIFixPushEnv(t, "run-pr-real-precedence-nofix", []string{"lint"}, []string{"lint", "security"})
	env2.cfg.Delivery.CIFix = boolPtr(false)
	env2.p.Cfg.Delivery.CIFix = boolPtr(false)
	env2.stub.Status = prStatus{
		State: "OPEN", Mergeable: "MERGEABLE", ReviewDecision: "APPROVED",
		StatusChecks: []prCheck{
			checkByName("lint", "COMPLETED", "FAILURE"),
			checkByName("security", "COMPLETED", "CANCELLED"),
		},
	}
	out, err = env2.p.prReviewPass(context.Background(), env2.run, env2.trace, 0, false, passPeriodic)
	if err != nil {
		t.Fatalf("prReviewPass nofix: %v", err)
	}
	if out.Result != DeliveryPollChecksFailed || !strings.Contains(out.Reason, "lint") {
		t.Fatalf("out = %+v; esperado checks_failed por lint", out)
	}
	if blocked := blockerEvents(t, env2.cfg.Root, env2.run.ID); len(blocked) != 0 {
		t.Fatalf("não deveria acionar blocker cancelled: %+v", blocked)
	}
}

func TestCancelledOutsideRequiredIsIgnored(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	p := newPausablePipeline(t, root, &fakeCIProvider{})
	p.Cfg.Delivery.RequiredChecks = []string{"verify"}
	run := &RunState{ID: "run-cancelled-outside", Worktree: t.TempDir(), CIFix: &CIFixState{}}
	status := prStatus{StatusChecks: []prCheck{
		{Name: "verify", Status: "COMPLETED", Conclusion: "SUCCESS"},
		{Name: "optional", Status: "COMPLETED", Conclusion: "CANCELLED"},
	}}
	if err := p.pauseCancelledCIFix(run, status); err != nil {
		t.Fatalf("cancelled fora do conjunto obrigatório não deveria bloquear: %v", err)
	}
	no := false
	p.Cfg.Delivery.RequireCI = &no
	status.StatusChecks = []prCheck{{Name: "verify", Status: "COMPLETED", Conclusion: "CANCELLED"}}
	if err := p.pauseCancelledCIFix(run, status); err != nil {
		t.Fatalf("require_ci desabilitado não deveria bloquear: %v", err)
	}
	if blocked := blockerEvents(t, root, run.ID); len(blocked) != 0 {
		t.Fatalf("não deveria emitir blocker: %+v", blocked)
	}
}
