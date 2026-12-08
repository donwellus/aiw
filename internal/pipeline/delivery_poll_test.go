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
	"github.com/donwellus/aiw/internal/draining"
	"github.com/donwellus/aiw/internal/pause"
	"github.com/donwellus/aiw/internal/source"
	"github.com/donwellus/aiw/internal/telemetry"
)

// pollWriteBackSource implementa source.Source e source.StatusWriter para
// exercitar a conclusão com MarkDone sem rede.
type pollWriteBackSource struct {
	mu         sync.Mutex
	markDone   []source.Ref
	markFailed []source.Ref
	fetchTask  *source.Task
	fetchErr   error
}

func (s *pollWriteBackSource) Name() string      { return "poll-test" }
func (s *pollWriteBackSource) Caps() source.Caps { return source.Caps{WriteBack: true} }
func (s *pollWriteBackSource) List(context.Context, source.Filter) ([]source.Ref, error) {
	return nil, nil
}
func (s *pollWriteBackSource) Fetch(_ context.Context, ref source.Ref) (*source.Task, error) {
	if s.fetchErr != nil {
		return nil, s.fetchErr
	}
	if s.fetchTask != nil {
		return s.fetchTask, nil
	}
	return &source.Task{Source: "poll-test", ExternalID: ref.ID}, nil
}
func (s *pollWriteBackSource) MarkRunning(context.Context, source.Ref, string) error {
	return nil
}
func (s *pollWriteBackSource) MarkDone(_ context.Context, ref source.Ref, _ source.RunResult) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.markDone = append(s.markDone, ref)
	return nil
}
func (s *pollWriteBackSource) MarkFailed(_ context.Context, ref source.Ref, _ error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.markFailed = append(s.markFailed, ref)
	return nil
}
func (s *pollWriteBackSource) markDoneCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.markDone)
}

type deliveryPollFixture struct {
	pipeline *Pipeline
	cfg      *config.Config
	run      *RunState
	seam     *mergeSeamCapture
	stub     *stubCIProvider
	source   *pollWriteBackSource
}

func newDeliveryPollFixture(t *testing.T, runID string) *deliveryPollFixture {
	t.Helper()
	_, cfg, ref, task := setupProject(t, "    spec: auto\n    plan: auto\n")
	cfg.Delivery.Mode = DeliveryModePR
	cfg.Delivery.Merge = MergeModeDelegated
	cfg.Delivery.RequireCI = boolPtr(false)
	cfg.Delivery.ResumePolicy = "off"
	cfg.Delivery.ExternalReview = "ignore"
	cfg.Delivery.ResolveConflicts = "off"
	run, _ := seedDeliveryRun(t, cfg, task, ref, runID, DeliveryModePR)
	run.PRURL = "https://github.com/owner/repo/pull/42"
	run.CodebaseRemote = "origin"
	run.CodebaseProvider = "github"
	run.Delivery = &DeliveryState{
		Provider: "github",
		Kind:     "pull_request",
		URL:      run.PRURL,
		Branch:   run.Branch,
		Status:   DeliveryStatusPRReview,
	}
	if err := SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()
	stub := &stubCIProvider{Status: prStatus{State: "OPEN", Mergeable: "MERGEABLE", ReviewDecision: "APPROVED"}}
	p.CheckProvider = stub
	seam := installMergeSeam(p)
	src := &pollWriteBackSource{}
	p.Sources = netTestOpener{src: src}
	return &deliveryPollFixture{pipeline: p, cfg: cfg, run: run, seam: seam, stub: stub, source: src}
}

func (f *deliveryPollFixture) reload(t *testing.T) *RunState {
	t.Helper()
	run, err := LoadRun(f.cfg, f.run.ID)
	if err != nil {
		t.Fatal(err)
	}
	return run
}

func deliveryPollEvents(t *testing.T, cfg *config.Config, runID string) []map[string]any {
	t.Helper()
	var polls []map[string]any
	for _, event := range readCIFixEvents(t, cfg.Root, runID) {
		if event["name"] == "delivery.poll" {
			polls = append(polls, event)
		}
	}
	return polls
}

func TestDeliveryPollWaitingApproval(t *testing.T) {
	f := newDeliveryPollFixture(t, "run-poll-waiting")
	f.stub.Status = prStatus{State: "OPEN", Mergeable: "MERGEABLE", ReviewDecision: "REVIEW_REQUIRED"}

	result, err := f.pipeline.PollDelivery(context.Background(), f.run.ID)
	if err != nil {
		t.Fatalf("PollDelivery: %v", err)
	}
	if result.Result != DeliveryPollWaitingApproval || result.Skipped {
		t.Fatalf("resultado = %+v", result)
	}
	if len(f.seam.mergeCalls()) != 0 {
		t.Fatalf("não deveria armar auto-merge: %+v", f.seam.mergeCalls())
	}
	loaded := f.reload(t)
	if loaded.Status != "paused" || loaded.PRMerged {
		t.Fatalf("run alterada: %+v", loaded)
	}
	event := lastEvent(t, f.cfg.Root, f.run.ID, "delivery.poll")
	if event["result"] != DeliveryPollWaitingApproval {
		t.Fatalf("evento = %+v", event)
	}
}

func TestDeliveryPollChecksPending(t *testing.T) {
	f := newDeliveryPollFixture(t, "run-poll-pending")
	f.cfg.Delivery.RequireCI = boolPtr(true)
	f.cfg.Delivery.RequiredChecks = []string{"verify"}
	f.stub.Status = prStatus{
		State: "OPEN", Mergeable: "MERGEABLE", ReviewDecision: "APPROVED",
		StatusChecks: []prCheck{{Name: "verify", Status: "IN_PROGRESS"}},
	}
	result, err := f.pipeline.PollDelivery(context.Background(), f.run.ID)
	if err != nil {
		t.Fatalf("PollDelivery: %v", err)
	}
	if result.Result != DeliveryPollChecksPending {
		t.Fatalf("resultado = %+v", result)
	}
	if len(f.seam.mergeCalls()) != 0 {
		t.Fatalf("não deveria armar auto-merge: %+v", f.seam.mergeCalls())
	}
}

func TestDeliveryPollChecksFailed(t *testing.T) {
	f := newDeliveryPollFixture(t, "run-poll-failed")
	f.cfg.Delivery.RequireCI = boolPtr(true)
	f.cfg.Delivery.RequiredChecks = []string{"verify"}
	f.stub.Status = prStatus{
		State: "OPEN", Mergeable: "MERGEABLE", ReviewDecision: "APPROVED",
		StatusChecks: []prCheck{{Name: "verify", Status: "COMPLETED", Conclusion: "FAILURE"}},
	}
	result, err := f.pipeline.PollDelivery(context.Background(), f.run.ID)
	if err != nil {
		t.Fatalf("PollDelivery: %v", err)
	}
	if result.Result != DeliveryPollChecksFailed {
		t.Fatalf("resultado = %+v", result)
	}
	event := lastEvent(t, f.cfg.Root, f.run.ID, "delivery.poll")
	if event["result"] != DeliveryPollChecksFailed || !strings.Contains(event["reason"].(string), "verify") {
		t.Fatalf("evento = %+v", event)
	}
}

func TestDeliveryPollChanged(t *testing.T) {
	f := newDeliveryPollFixture(t, "run-poll-changed")
	f.run.CIFix = &CIFixState{LastHead: "old", LastHeadSource: "observed"}
	if err := SaveRun(f.cfg, f.run); err != nil {
		t.Fatal(err)
	}
	f.stub.Status = prStatus{State: "OPEN", Mergeable: "MERGEABLE", ReviewDecision: "APPROVED", HeadRefOid: "new"}

	result, err := f.pipeline.PollDelivery(context.Background(), f.run.ID)
	if err != nil {
		t.Fatalf("PollDelivery: %v", err)
	}
	if result.Result != DeliveryPollChanged {
		t.Fatalf("resultado = %+v", result)
	}
	loaded := f.reload(t)
	if loaded.Status != "paused" {
		t.Fatalf("run = %+v", loaded)
	}
}

func TestDeliveryPollClosed(t *testing.T) {
	f := newDeliveryPollFixture(t, "run-poll-closed")
	f.stub.Status = prStatus{State: "CLOSED", Mergeable: "UNKNOWN"}

	result, err := f.pipeline.PollDelivery(context.Background(), f.run.ID)
	if err != nil {
		t.Fatalf("PollDelivery: %v", err)
	}
	if result.Result != DeliveryPollClosed {
		t.Fatalf("resultado = %+v", result)
	}
	loaded := f.reload(t)
	if loaded.Status != "paused" {
		t.Fatalf("PR CLOSED não deveria concluir a run: %+v", loaded)
	}
	event := lastEvent(t, f.cfg.Root, f.run.ID, "delivery.poll")
	if !strings.Contains(event["reason"].(string), "CLOSED") {
		t.Fatalf("reason = %v", event["reason"])
	}
}

func TestDeliveryPollArmsAutoMerge(t *testing.T) {
	f := newDeliveryPollFixture(t, "run-poll-arms")
	result, err := f.pipeline.PollDelivery(context.Background(), f.run.ID)
	if err != nil {
		t.Fatalf("PollDelivery: %v", err)
	}
	if result.Result != DeliveryPollAutoMerge || !result.AutoMergeEnabled {
		t.Fatalf("resultado = %+v", result)
	}
	calls := f.seam.mergeCalls()
	if len(calls) != 1 {
		t.Fatalf("chamadas de merge = %+v", calls)
	}
	joined := strings.Join(calls[0], " ")
	if !strings.Contains(joined, "--auto") || !strings.Contains(joined, "--squash") {
		t.Fatalf("comando inesperado: %q", joined)
	}
	loaded := f.reload(t)
	if loaded.Delivery == nil || loaded.Delivery.Status != DeliveryStatusAutoMergeEnabled || !loaded.Delivery.AutoMergeEnabled {
		t.Fatalf("delivery = %+v", loaded.Delivery)
	}
	event := lastEvent(t, f.cfg.Root, f.run.ID, "delivery.poll")
	if event["result"] != DeliveryPollAutoMerge {
		t.Fatalf("evento = %+v", event)
	}
	counts := map[string]int{}
	for _, ev := range readCIFixEvents(t, f.cfg.Root, f.run.ID) {
		name, _ := ev["name"].(string)
		counts[name]++
	}
	if counts["delivery.auto_merge_enabled"] != 1 || counts["delivery.poll"] != 1 {
		t.Fatalf("eventos duplicados: %+v", counts)
	}
}

func TestDeliveryPollDoesNotRepeatAutoMerge(t *testing.T) {
	f := newDeliveryPollFixture(t, "run-poll-armed")
	f.stub.Status.AutoMergeRequest = &prAutoMergeRequest{MergeMethod: "squash", EnabledAt: time.Now().UTC().Format(time.RFC3339)}

	result, err := f.pipeline.PollDelivery(context.Background(), f.run.ID)
	if err != nil {
		t.Fatalf("PollDelivery: %v", err)
	}
	if result.Result != DeliveryPollAutoMerge {
		t.Fatalf("resultado = %+v", result)
	}
	if len(f.seam.mergeCalls()) != 0 {
		t.Fatalf("não deveria repetir o comando: %+v", f.seam.mergeCalls())
	}
	if !strings.Contains(result.Reason, "já armado") {
		t.Fatalf("reason = %q", result.Reason)
	}
}

func TestDeliveryPollRearmsAutoMerge(t *testing.T) {
	f := newDeliveryPollFixture(t, "run-poll-rearms")
	f.run.Delivery.AutoMergeEnabled = true
	f.run.Delivery.AutoMergeMethod = "squash"
	if err := SaveRun(f.cfg, f.run); err != nil {
		t.Fatal(err)
	}
	result, err := f.pipeline.PollDelivery(context.Background(), f.run.ID)
	if err != nil {
		t.Fatalf("PollDelivery: %v", err)
	}
	if result.Result != DeliveryPollAutoMerge || len(f.seam.mergeCalls()) != 1 {
		t.Fatalf("resultado = %+v chamadas=%+v", result, f.seam.mergeCalls())
	}
}

func TestDeliveryPollMerged(t *testing.T) {
	f := newDeliveryPollFixture(t, "run-poll-merged")
	f.stub.Status = prStatus{State: "MERGED", Mergeable: "UNKNOWN"}
	f.run.Delivery.NextPollAt = time.Now().Add(5 * time.Minute).UTC()
	if err := SaveRun(f.cfg, f.run); err != nil {
		t.Fatal(err)
	}

	result, err := f.pipeline.PollDelivery(context.Background(), f.run.ID)
	if err != nil {
		t.Fatalf("PollDelivery: %v", err)
	}
	if result.Result != DeliveryPollMerged || !result.Merged || !result.NextPollAt.IsZero() {
		t.Fatalf("resultado = %+v", result)
	}
	loaded := f.reload(t)
	if loaded.Status != "succeeded" || !loaded.PRMerged || loaded.Delivery.Status != DeliveryStatusMerged {
		t.Fatalf("run não concluída: %+v %+v", loaded, loaded.Delivery)
	}
	if !loaded.Delivery.NextPollAt.IsZero() {
		t.Fatalf("next_poll_at deveria ser zero: %v", loaded.Delivery.NextPollAt)
	}
	if f.source.markDoneCount() != 1 {
		t.Fatalf("MarkDone chamado %d vez(es)", f.source.markDoneCount())
	}
	event := lastEvent(t, f.cfg.Root, f.run.ID, "delivery.poll")
	if event["result"] != DeliveryPollMerged {
		t.Fatalf("evento = %+v", event)
	}
	success := lastEvent(t, f.cfg.Root, f.run.ID, "run.succeeded")
	if success["reason"] != "delivery_poll" {
		t.Fatalf("reason = %v", success["reason"])
	}
}

func TestDeliveryPollMergedRecovery(t *testing.T) {
	f := newDeliveryPollFixture(t, "run-poll-recovery")
	f.run.PRMerged = true
	f.run.Delivery.Status = DeliveryStatusMerged
	f.run.Delivery.MergedAt = time.Now().UTC()
	if err := SaveRun(f.cfg, f.run); err != nil {
		t.Fatal(err)
	}
	f.stub.StatusFn = func(context.Context, *RunState) (prStatus, error) {
		return prStatus{}, errors.New("a recuperação não deveria consultar o PR")
	}

	result, err := f.pipeline.PollDelivery(context.Background(), f.run.ID)
	if err != nil {
		t.Fatalf("PollDelivery: %v", err)
	}
	if result.Result != DeliveryPollMerged || !result.Merged {
		t.Fatalf("resultado = %+v", result)
	}
	if f.stub.ChecksCalls != 0 {
		t.Fatalf("Checks chamado %d vez(es)", f.stub.ChecksCalls)
	}
	if f.source.markDoneCount() != 1 {
		t.Fatalf("MarkDone chamado %d vez(es)", f.source.markDoneCount())
	}
	loaded := f.reload(t)
	if loaded.Status != "succeeded" {
		t.Fatalf("run = %+v", loaded)
	}
	success := lastEvent(t, f.cfg.Root, f.run.ID, "run.succeeded")
	if success["reason"] != "delivery_poll_recovery" {
		t.Fatalf("reason = %v", success["reason"])
	}
}

func TestDeliveryPollSkipped(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*deliveryPollFixture)
	}{
		{name: "succeeded", mutate: func(f *deliveryPollFixture) { f.run.Status = "succeeded" }},
		{name: "delivery_open", mutate: func(f *deliveryPollFixture) { f.run.Delivery.Status = DeliveryStatusOpen }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newDeliveryPollFixture(t, "run-poll-skip-"+tc.name)
			tc.mutate(f)
			if err := SaveRun(f.cfg, f.run); err != nil {
				t.Fatal(err)
			}
			result, err := f.pipeline.PollDelivery(context.Background(), f.run.ID)
			if err != nil {
				t.Fatalf("PollDelivery: %v", err)
			}
			if !result.Skipped || result.Result != DeliveryPollSkipped {
				t.Fatalf("resultado = %+v", result)
			}
			if polls := deliveryPollEvents(t, f.cfg, f.run.ID); len(polls) != 0 {
				t.Fatalf("skipped não deveria emitir delivery.poll: %+v", polls)
			}
			loaded := f.reload(t)
			if loaded.Status != f.run.Status || loaded.Delivery.Status != f.run.Delivery.Status {
				t.Fatalf("run alterada: %+v", loaded)
			}
			if f.stub.ChecksCalls != 0 {
				t.Fatalf("Checks chamado %d vez(es)", f.stub.ChecksCalls)
			}
		})
	}
}

func TestDeliveryPollPauseMarker(t *testing.T) {
	f := newDeliveryPollFixture(t, "run-poll-pause")
	if err := os.WriteFile(filepath.Join(f.cfg.RunsDir(), f.run.ID, PauseMarker), []byte("pause\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	result, err := f.pipeline.PollDelivery(context.Background(), f.run.ID)
	if err != nil {
		t.Fatalf("PollDelivery: %v", err)
	}
	if !result.Skipped {
		t.Fatalf("resultado = %+v", result)
	}
	if polls := deliveryPollEvents(t, f.cfg, f.run.ID); len(polls) != 0 {
		t.Fatalf("PAUSE não deveria emitir delivery.poll: %+v", polls)
	}
	if f.stub.ChecksCalls != 0 {
		t.Fatalf("Checks chamado %d vez(es)", f.stub.ChecksCalls)
	}
}

func TestDeliveryPollGlobalPauseDrainAndHold(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*testing.T, *deliveryPollFixture)
	}{
		{name: "global_pause", mutate: func(t *testing.T, f *deliveryPollFixture) {
			if err := pause.Set(f.cfg.DataDir(), "teste"); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "drain", mutate: func(t *testing.T, f *deliveryPollFixture) {
			if err := draining.Write(f.cfg.DataDir(), draining.State{RequestedAt: time.Now().UTC(), Reason: "teste"}); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "hold", mutate: func(t *testing.T, f *deliveryPollFixture) {
			f.run.Task.Labels = append(f.run.Task.Labels, source.HoldLabel)
			if err := SaveRun(f.cfg, f.run); err != nil {
				t.Fatal(err)
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newDeliveryPollFixture(t, "run-poll-"+tc.name)
			tc.mutate(t, f)
			result, err := f.pipeline.PollDelivery(context.Background(), f.run.ID)
			if err != nil {
				t.Fatalf("PollDelivery: %v", err)
			}
			if !result.Skipped {
				t.Fatalf("resultado = %+v", result)
			}
			if f.stub.ChecksCalls != 0 {
				t.Fatalf("Checks chamado %d vez(es)", f.stub.ChecksCalls)
			}
			if polls := deliveryPollEvents(t, f.cfg, f.run.ID); len(polls) != 0 {
				t.Fatalf("não deveria emitir delivery.poll: %+v", polls)
			}
		})
	}
}

func TestDeliveryPollDoesNotSyncBase(t *testing.T) {
	_, cfg, ref, task := setupProject(t, "    spec: auto\n    plan: auto\n")
	repo := filepath.Join(cfg.Root, "demo")
	addGitHubRemoteMappedToBare(t, repo, "origin")
	cfg.Delivery.Mode = DeliveryModePR
	cfg.Delivery.Merge = MergeModeDelegated
	cfg.Delivery.RequireCI = boolPtr(true)
	cfg.Delivery.RequiredChecks = []string{"verify"}
	cfg.Delivery.ResumePolicy = "off"
	cfg.Delivery.ExternalReview = "ignore"
	cfg.Delivery.ResolveConflicts = "off"
	cfg.Codebase.Remote = "origin"
	run, wt := seedDeliveryRun(t, cfg, task, ref, "run-poll-no-sync", DeliveryModePR)
	run.CodebaseRemote = "origin"
	run.CodebaseProvider = "github"
	run.Delivery = &DeliveryState{
		Provider: "github",
		Kind:     "pull_request",
		URL:      "https://github.com/owner/repo/pull/77",
		Branch:   run.Branch,
		Status:   DeliveryStatusPRReview,
	}
	run.PRURL = run.Delivery.URL
	runTestGit(t, wt.Path, "push", "-u", "origin", run.Branch)
	runTestGit(t, repo, "fetch", "origin")
	if err := SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	localHead := strings.TrimSpace(runTestGit(t, wt.Path, "rev-parse", "HEAD"))

	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()
	stub := &stubCIProvider{Status: prStatus{
		State: "OPEN", Mergeable: "MERGEABLE", ReviewDecision: "APPROVED", HeadRefOid: localHead,
		StatusChecks: []prCheck{{Name: "verify", Status: "COMPLETED", Conclusion: "SUCCESS"}},
	}}
	p.CheckProvider = stub
	seam := installMergeSeam(p)
	p.Sources = netTestOpener{src: &pollWriteBackSource{}}

	// Avança a main no remoto: a passagem não pode fazer o sync preventivo de
	// base nem push por causa disso.
	writeTestFile(t, filepath.Join(repo, "main-advance.txt"), "advance\n")
	runTestGit(t, repo, "add", "-A")
	runTestGit(t, repo, "commit", "-m", "advance main")
	runTestGit(t, repo, "push", "origin", "main")
	runTestGit(t, repo, "fetch", "origin")

	result, err := p.PollDelivery(context.Background(), run.ID)
	if err != nil {
		t.Fatalf("PollDelivery: %v", err)
	}
	if result.Result != DeliveryPollAutoMerge {
		t.Fatalf("resultado = %+v", result)
	}
	if calls := seam.mergeCalls(); len(calls) != 1 || !strings.Contains(strings.Join(calls[0], " "), "--auto") {
		t.Fatalf("auto-merge não armado: %+v", calls)
	}
	afterHead := strings.TrimSpace(runTestGit(t, wt.Path, "rev-parse", "HEAD"))
	if afterHead != localHead {
		t.Fatalf("HEAD do worktree mudou: %s -> %s", localHead, afterHead)
	}
	remoteHead := strings.TrimSpace(runTestGit(t, repo, "rev-parse", "refs/remotes/origin/"+run.Branch))
	if remoteHead != localHead {
		t.Fatalf("branch remota mudou: %s -> %s", localHead, remoteHead)
	}
	for _, event := range readCIFixEvents(t, cfg.Root, run.ID) {
		name, _ := event["name"].(string)
		if strings.HasPrefix(name, "base.sync") {
			t.Fatalf("evento de sync preventivo emitido: %s", name)
		}
	}
}

func TestDeliveryPollEventFields(t *testing.T) {
	f := newDeliveryPollFixture(t, "run-poll-event")
	f.stub.Status = prStatus{State: "OPEN", Mergeable: "MERGEABLE", ReviewDecision: "REVIEW_REQUIRED"}
	if _, err := f.pipeline.PollDelivery(context.Background(), f.run.ID); err != nil {
		t.Fatalf("PollDelivery: %v", err)
	}
	event := lastEvent(t, f.cfg.Root, f.run.ID, "delivery.poll")
	for _, field := range []string{"result", "reason", "run_id", "pr_url", "delivery_status"} {
		if _, ok := event[field]; !ok {
			t.Fatalf("evento sem %s: %+v", field, event)
		}
	}
	if event["run_id"] != f.run.ID || event["pr_url"] != f.run.PRURL {
		t.Fatalf("evento = %+v", event)
	}
}
