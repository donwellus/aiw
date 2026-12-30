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
	"github.com/donwellus/aiw/prompts"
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
		Status:   DeliveryStatusAwaitingReview,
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

func newManualDeliveryPollFixture(t *testing.T, runID string) *deliveryPollFixture {
	t.Helper()
	f := newDeliveryPollFixture(t, runID)
	f.cfg.Delivery.Merge = MergeModeManual
	f.run.Delivery.Status = DeliveryStatusAwaitingReview
	if err := SaveRun(f.cfg, f.run); err != nil {
		t.Fatal(err)
	}
	return f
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	if result.Result != DeliveryPollNeedsDecision || result.DeliveryStatus != DeliveryStatusNeedsDecision {
		t.Fatalf("resultado = %+v", result)
	}
	event := lastEvent(t, f.cfg.Root, f.run.ID, "delivery.poll")
	if event["result"] != DeliveryPollNeedsDecision || !strings.Contains(event["reason"].(string), "verify") {
		t.Fatalf("evento = %+v", event)
	}
}

func TestDeliveryPollChanged(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
		Status:   DeliveryStatusAwaitingReview,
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
	t.Parallel()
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

func TestNormalizeDeliveryPollMode(t *testing.T) {
	t.Parallel()
	cases := []struct {
		in   string
		want string
	}{
		{in: "", want: MergeModeManual},
		{in: "manual", want: MergeModeManual},
		{in: " MANUAL ", want: MergeModeManual},
		{in: "delegated", want: MergeModeDelegated},
		{in: " DELEGATED ", want: MergeModeDelegated},
		{in: "auto", want: ""},
		{in: "bogus", want: ""},
	}
	for _, tc := range cases {
		if got := NormalizeDeliveryPollMode(tc.in); got != tc.want {
			t.Fatalf("NormalizeDeliveryPollMode(%q) = %q, esperado %q", tc.in, got, tc.want)
		}
	}
}

func TestDeliveryPollEligibleManualDelegatedAuto(t *testing.T) {
	t.Parallel()
	base := func() *RunState {
		return &RunState{
			Status:       "paused",
			DeliveryMode: DeliveryModePR,
			PRURL:        "https://github.com/owner/repo/pull/1",
			Delivery: &DeliveryState{
				Kind:   "pull_request",
				Status: DeliveryStatusManualReview,
			},
		}
	}
	cases := []struct {
		name     string
		mode     string
		mutate   func(*RunState)
		eligible bool
	}{
		{name: "manual_review_manual", mode: MergeModeManual, eligible: true},
		{name: "awaiting_review_manual", mode: MergeModeManual, eligible: true, mutate: func(run *RunState) {
			run.Delivery.Status = DeliveryStatusAwaitingReview
		}},
		{name: "waiting_ci_manual", mode: MergeModeManual, eligible: true, mutate: func(run *RunState) {
			run.Delivery.Status = DeliveryStatusWaitingCI
		}},
		{name: "ready_to_merge_manual", mode: MergeModeManual, eligible: true, mutate: func(run *RunState) {
			run.Delivery.Status = DeliveryStatusReadyToMerge
		}},
		{name: "needs_decision_manual", mode: MergeModeManual, eligible: true, mutate: func(run *RunState) {
			run.Delivery.Status = DeliveryStatusNeedsDecision
		}},
		{name: "fixing_manual", mode: MergeModeManual, eligible: true, mutate: func(run *RunState) {
			run.Delivery.Status = DeliveryStatusFixing
		}},
		{name: "answering_manual", mode: MergeModeManual, eligible: true, mutate: func(run *RunState) {
			run.Delivery.Status = DeliveryStatusAnswering
		}},
		{name: "syncing_manual", mode: MergeModeManual, eligible: true, mutate: func(run *RunState) {
			run.Delivery.Status = DeliveryStatusSyncing
		}},
		{name: "resolving_conflict_manual", mode: MergeModeManual, eligible: true, mutate: func(run *RunState) {
			run.Delivery.Status = DeliveryStatusResolvingConflict
		}},
		{name: "remediating_manual", mode: MergeModeManual, eligible: true, mutate: func(run *RunState) {
			run.Delivery.Status = DeliveryStatusRemediating
		}},
		{name: "merging_manual", mode: MergeModeManual, eligible: true, mutate: func(run *RunState) {
			run.Delivery.Status = DeliveryStatusMerging
		}},
		{name: "merged_recovery_manual", mode: MergeModeManual, eligible: true, mutate: func(run *RunState) {
			run.PRMerged = true
			run.Delivery.Status = DeliveryStatusMerged
		}},
		{name: "merged_sem_prmerged_manual", mode: MergeModeManual, mutate: func(run *RunState) {
			run.Delivery.Status = DeliveryStatusMerged
		}},
		{name: "pr_review_manual", mode: MergeModeManual, eligible: true, mutate: func(run *RunState) {
			run.Delivery.Status = DeliveryStatusPRReview
		}},
		{name: "auto_merge_manual", mode: MergeModeManual, mutate: func(run *RunState) {
			run.Delivery.Status = DeliveryStatusAutoMergeEnabled
		}},
		{name: "local_manual_review_manual", mode: MergeModeManual, mutate: func(run *RunState) {
			run.DeliveryMode = DeliveryModeLocal
		}},
		{name: "sem_pr_manual", mode: MergeModeManual, mutate: func(run *RunState) { run.PRURL = "" }},
		{name: "sem_delivery_manual", mode: MergeModeManual, mutate: func(run *RunState) { run.Delivery = nil }},
		{name: "not_paused_manual", mode: MergeModeManual, mutate: func(run *RunState) { run.Status = "succeeded" }},
		{name: "pr_review_delegated", mode: MergeModeDelegated, eligible: true, mutate: func(run *RunState) {
			run.Delivery.Status = DeliveryStatusPRReview
		}},
		{name: "auto_merge_delegated", mode: MergeModeDelegated, eligible: true, mutate: func(run *RunState) {
			run.Delivery.Status = DeliveryStatusAutoMergeEnabled
		}},
		{name: "waiting_ci_delegated", mode: MergeModeDelegated, eligible: true, mutate: func(run *RunState) {
			run.Delivery.Status = DeliveryStatusWaitingCI
		}},
		{name: "needs_decision_delegated", mode: MergeModeDelegated, eligible: true, mutate: func(run *RunState) {
			run.Delivery.Status = DeliveryStatusNeedsDecision
		}},
		{name: "fixing_delegated", mode: MergeModeDelegated, eligible: true, mutate: func(run *RunState) {
			run.Delivery.Status = DeliveryStatusFixing
		}},
		{name: "answering_delegated", mode: MergeModeDelegated, eligible: true, mutate: func(run *RunState) {
			run.Delivery.Status = DeliveryStatusAnswering
		}},
		{name: "syncing_delegated", mode: MergeModeDelegated, eligible: true, mutate: func(run *RunState) {
			run.Delivery.Status = DeliveryStatusSyncing
		}},
		{name: "resolving_conflict_delegated", mode: MergeModeDelegated, eligible: true, mutate: func(run *RunState) {
			run.Delivery.Status = DeliveryStatusResolvingConflict
		}},
		{name: "remediating_delegated", mode: MergeModeDelegated, eligible: true, mutate: func(run *RunState) {
			run.Delivery.Status = DeliveryStatusRemediating
		}},
		{name: "merging_delegated", mode: MergeModeDelegated, eligible: true, mutate: func(run *RunState) {
			run.Delivery.Status = DeliveryStatusMerging
		}},
		{name: "merged_recovery_delegated", mode: MergeModeDelegated, eligible: true, mutate: func(run *RunState) {
			run.PRMerged = true
			run.Delivery.Status = DeliveryStatusMerged
		}},
		{name: "merged_sem_prmerged_delegated", mode: MergeModeDelegated, mutate: func(run *RunState) {
			run.Delivery.Status = DeliveryStatusMerged
		}},
		{name: "manual_review_delegated", mode: MergeModeDelegated, eligible: true},
		{name: "awaiting_review_delegated", mode: MergeModeDelegated, eligible: true, mutate: func(run *RunState) {
			run.Delivery.Status = DeliveryStatusAwaitingReview
		}},
		{name: "ready_to_merge_delegated", mode: MergeModeDelegated, mutate: func(run *RunState) {
			run.Delivery.Status = DeliveryStatusReadyToMerge
		}},
		{name: "manual_review_auto", mode: ""},
		{name: "unknown_mode_still_rejected", mode: "bogus"},
		{name: "not_paused_delegated", mode: MergeModeDelegated, mutate: func(run *RunState) { run.Status = "running" }},
		{name: "sem_pr_delegated", mode: MergeModeDelegated, mutate: func(run *RunState) { run.PRURL = "" }},
		{name: "sem_delivery_delegated", mode: MergeModeDelegated, mutate: func(run *RunState) { run.Delivery = nil }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			run := base()
			if tc.mutate != nil {
				tc.mutate(run)
			}
			eligible, reason := DeliveryPollEligible(run, tc.mode)
			if eligible != tc.eligible {
				t.Fatalf("eligible = %v (%s), esperado %v", eligible, reason, tc.eligible)
			}
		})
	}
	if eligible, _ := DeliveryPollEligible(nil, MergeModeManual); eligible {
		t.Fatal("run nil deveria ser inelegível")
	}
}

func TestDeliveryPollEligibleReviewWaitAcrossModeSwitch(t *testing.T) {
	t.Parallel()
	statuses := []string{
		DeliveryStatusAwaitingReview,
		DeliveryStatusPRReview,
		DeliveryStatusManualReview,
	}
	for _, status := range statuses {
		for _, mode := range []string{MergeModeManual, MergeModeDelegated} {
			t.Run(status+"/"+mode, func(t *testing.T) {
				run := &RunState{
					Status:       "paused",
					DeliveryMode: DeliveryModePR,
					PRURL:        "https://github.com/owner/repo/pull/1",
					Delivery:     &DeliveryState{Kind: "pull_request", Status: status},
				}
				if eligible, reason := DeliveryPollEligible(run, mode); !eligible {
					t.Fatalf("poll deveria aceitar %s em %s: %s", status, mode, reason)
				}
				if reconcile, _ := DeliveryReconcileEligible(run, mode); reconcile {
					t.Fatalf("reconcile deveria deixar %s em %s para o poll", status, mode)
				}
			})
		}
	}
}

func assertManualPending(t *testing.T, f *deliveryPollFixture, wantResult string) {
	t.Helper()
	loaded := f.reload(t)
	if loaded.Status != "paused" || loaded.PRMerged {
		t.Fatalf("run alterada: status=%s pr_merged=%v", loaded.Status, loaded.PRMerged)
	}
	if loaded.Delivery == nil || loaded.Delivery.Status == DeliveryStatusManualReview {
		t.Fatalf("delivery.status = %+v; fluxo PR não deve emitir manual_review", loaded.Delivery)
	}
	if loaded.Delivery.Status == "" {
		t.Fatalf("delivery.status vazio: %+v", loaded.Delivery)
	}
	if calls := f.seam.mergeCalls(); len(calls) != 0 {
		t.Fatalf("manual nunca deveria chamar gh pr merge: %+v", calls)
	}
	event := lastEvent(t, f.cfg.Root, f.run.ID, "delivery.poll")
	if event["result"] != wantResult {
		t.Fatalf("evento = %+v, esperado result=%s", event, wantResult)
	}
}

func TestDeliveryPollManualPendingResults(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		want   string
		status prStatus
		mutate func(*deliveryPollFixture)
	}{
		{name: "waiting_approval", want: DeliveryPollWaitingApproval, status: prStatus{State: "OPEN", Mergeable: "MERGEABLE", ReviewDecision: "REVIEW_REQUIRED"}},
		{name: "checks_pending", want: DeliveryPollChecksPending, mutate: func(f *deliveryPollFixture) {
			f.cfg.Delivery.RequireCI = boolPtr(true)
			f.cfg.Delivery.RequiredChecks = []string{"verify"}
		}, status: prStatus{State: "OPEN", Mergeable: "MERGEABLE", ReviewDecision: "APPROVED",
			StatusChecks: []prCheck{{Name: "verify", Status: "IN_PROGRESS"}}}},
		{name: "checks_failed", want: DeliveryPollChecksFailed, mutate: func(f *deliveryPollFixture) {
			f.cfg.Delivery.RequireCI = boolPtr(true)
			f.cfg.Delivery.RequiredChecks = []string{"verify"}
		}, status: prStatus{State: "OPEN", Mergeable: "MERGEABLE", ReviewDecision: "APPROVED",
			StatusChecks: []prCheck{{Name: "verify", Status: "COMPLETED", Conclusion: "FAILURE"}}}},
		{name: "changed", want: DeliveryPollChanged, mutate: func(f *deliveryPollFixture) {
			f.run.CIFix = &CIFixState{LastHead: "old", LastHeadSource: "observed"}
			if err := SaveRun(f.cfg, f.run); err != nil {
				t.Fatal(err)
			}
		}, status: prStatus{State: "OPEN", Mergeable: "MERGEABLE", ReviewDecision: "APPROVED", HeadRefOid: "new"}},
		{name: "closed", want: DeliveryPollClosed, status: prStatus{State: "CLOSED", Mergeable: "UNKNOWN"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newManualDeliveryPollFixture(t, "run-poll-manual-"+tc.name)
			if tc.mutate != nil {
				tc.mutate(f)
			}
			f.stub.Status = tc.status
			result, err := f.pipeline.PollDelivery(context.Background(), f.run.ID)
			if err != nil {
				t.Fatalf("PollDelivery: %v", err)
			}
			if result.Result != tc.want {
				t.Fatalf("resultado = %+v, esperado %s", result, tc.want)
			}
			if result.AutoMergeEnabled || result.Merged {
				t.Fatalf("resultado manual não deveria armar auto-merge/merge: %+v", result)
			}
			assertManualPending(t, f, tc.want)

			// A restauração de manual_review mantém a run elegível ao próximo tick.
			second, err := f.pipeline.PollDelivery(context.Background(), f.run.ID)
			if err != nil {
				t.Fatalf("segunda passagem: %v", err)
			}
			if second.Skipped {
				t.Fatalf("segunda passagem não deveria ser skipped: %+v", second)
			}
		})
	}
}

func TestDeliveryPollManualReadyToMerge(t *testing.T) {
	t.Parallel()
	f := newManualDeliveryPollFixture(t, "run-poll-manual-ready")
	f.stub.Status = prStatus{State: "OPEN", Mergeable: "MERGEABLE", ReviewDecision: "APPROVED"}

	result, err := f.pipeline.PollDelivery(context.Background(), f.run.ID)
	if err != nil {
		t.Fatalf("PollDelivery: %v", err)
	}
	if result.Result != DeliveryPollReadyToMerge || result.AutoMergeEnabled || result.Merged {
		t.Fatalf("resultado = %+v", result)
	}
	if calls := f.seam.mergeCalls(); len(calls) != 0 {
		t.Fatalf("manual nunca deveria chamar gh pr merge: %+v", calls)
	}
	loaded := f.reload(t)
	if loaded.Status != "paused" || loaded.Delivery.Status != DeliveryStatusReadyToMerge {
		t.Fatalf("run deveria seguir paused/ready_to_merge: %+v %+v", loaded, loaded.Delivery)
	}
	if loaded.Delivery.AutoMergeEnabled {
		t.Fatalf("manual não deveria gravar auto_merge_enabled: %+v", loaded.Delivery)
	}
	counts := map[string]int{}
	for _, ev := range readCIFixEvents(t, f.cfg.Root, f.run.ID) {
		name, _ := ev["name"].(string)
		counts[name]++
	}
	if counts["delivery.auto_merge_enabled"] != 0 {
		t.Fatalf("manual não deveria emitir delivery.auto_merge_enabled: %+v", counts)
	}
	assertManualPending(t, f, DeliveryPollReadyToMerge)
}

func TestDeliveryPollManualMerged(t *testing.T) {
	t.Parallel()
	f := newManualDeliveryPollFixture(t, "run-poll-manual-merged")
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
	if calls := f.seam.mergeCalls(); len(calls) != 0 {
		t.Fatalf("manual nunca deveria chamar gh pr merge: %+v", calls)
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

func TestDeliveryPollManualMergedRecovery(t *testing.T) {
	t.Parallel()
	f := newManualDeliveryPollFixture(t, "run-poll-manual-recovery")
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

func TestDeliveryPollManualRestoresManualReview(t *testing.T) {
	t.Parallel()
	f := newManualDeliveryPollFixture(t, "run-poll-manual-restore")
	f.cfg.Delivery.RequireCI = boolPtr(true)
	f.cfg.Delivery.RequiredChecks = []string{"verify"}
	f.cfg.Delivery.CIFix = boolPtr(true)
	f.cfg.Delivery.CIFixChecks = []string{"verify"}
	f.cfg.Delivery.MaxCIFixRounds = 1
	f.run.CIFix = &CIFixState{Rounds: 1, LastHead: "head"}
	if err := SaveRun(f.cfg, f.run); err != nil {
		t.Fatal(err)
	}
	f.stub.Status = prStatus{
		State: "OPEN", Mergeable: "MERGEABLE", ReviewDecision: "APPROVED", HeadRefOid: "head",
		StatusChecks: []prCheck{{Name: "verify", Status: "COMPLETED", Conclusion: "FAILURE"}},
	}

	result, err := f.pipeline.PollDelivery(context.Background(), f.run.ID)
	if err != nil {
		t.Fatalf("PollDelivery: %v", err)
	}
	if result.Result != DeliveryPollNeedsDecision {
		t.Fatalf("resultado = %+v", result)
	}
	assertManualPending(t, f, DeliveryPollNeedsDecision)
	loaded := f.reload(t)
	if loaded.Delivery.Status != DeliveryStatusNeedsDecision {
		t.Fatalf("delivery.status = %+v, esperado needs_decision", loaded.Delivery)
	}

	// needs_decision segue elegível; sem decisão humana, a passagem mantém o
	// estado e não chama engine.
	firstCalls := f.stub.ChecksCalls
	second, err := f.pipeline.PollDelivery(context.Background(), f.run.ID)
	if err != nil {
		t.Fatalf("segunda passagem: %v", err)
	}
	if second.Skipped || second.Result != DeliveryPollNeedsDecision {
		t.Fatalf("run não voltou a ser elegível: %+v calls=%d", second, f.stub.ChecksCalls)
	}
	if f.stub.ChecksCalls <= firstCalls {
		t.Fatalf("Checks chamado %d vez(es)", f.stub.ChecksCalls)
	}

	// Erro real não emite manual_review em fluxo PR; restaura awaiting_review.
	f2 := newManualDeliveryPollFixture(t, "run-poll-manual-error")
	f2.stub.StatusFn = func(context.Context, *RunState) (prStatus, error) {
		return prStatus{}, errors.New("falha temporária no host")
	}
	if _, err := f2.pipeline.PollDelivery(context.Background(), f2.run.ID); err == nil {
		t.Fatal("esperava erro real")
	}
	loaded = f2.reload(t)
	if loaded.Delivery.Status != DeliveryStatusAwaitingReview || loaded.Status != "paused" {
		t.Fatalf("erro real deveria preservar awaiting_review: %+v %+v", loaded, loaded.Delivery)
	}
	event := lastEvent(t, f2.cfg.Root, f2.run.ID, "delivery.poll")
	if event["result"] != DeliveryPollError {
		t.Fatalf("evento = %+v", event)
	}
}

func TestRestoreManualReview(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		setup func(*RunState)
		want  string
	}{
		{name: "resolving_conflict", setup: func(run *RunState) { run.Delivery.Status = "resolving_conflict" }, want: DeliveryStatusAwaitingReview},
		{name: "remediating", setup: func(run *RunState) { run.Delivery.Status = "remediating" }, want: DeliveryStatusAwaitingReview},
		{name: "manual_review", setup: func(run *RunState) { run.Delivery.Status = DeliveryStatusManualReview }, want: DeliveryStatusAwaitingReview},
		{name: "merged_prmerged", setup: func(run *RunState) {
			run.PRMerged = true
			run.Delivery.Status = DeliveryStatusMerged
		}, want: DeliveryStatusMerged},
		{name: "merged_sem_prmerged", setup: func(run *RunState) { run.Delivery.Status = DeliveryStatusMerged }, want: DeliveryStatusMerged},
		{name: "sem_delivery", setup: func(run *RunState) { run.Delivery = nil }, want: DeliveryStatusAwaitingReview},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newManualDeliveryPollFixture(t, "run-restore-"+tc.name)
			tc.setup(f.run)
			f.pipeline.restoreManualReview(f.run)
			if f.run.Delivery == nil || f.run.Delivery.Status != tc.want {
				t.Fatalf("delivery = %+v, esperado %s", f.run.Delivery, tc.want)
			}
		})
	}
	f := newManualDeliveryPollFixture(t, "run-restore-nil")
	f.pipeline.restoreManualReview(nil)
}

func TestDeliveryPollManualExternalReview(t *testing.T) {
	t.Parallel()
	f := newManualDeliveryPollFixture(t, "run-poll-manual-review")
	f.cfg.Delivery.ExternalReview = "require"
	reviewer := &reviewTestSource{review: source.PullRequestReview{
		Decision: "CHANGES_REQUESTED",
		Feedback: []source.PullRequestFeedback{
			{ID: "review:manual-1", Kind: "review", Body: "ajuste o erro", Author: "reviewer"},
			{ID: "thread:manual-1", Kind: "thread-comment", Body: "comentário na linha", Author: "reviewer"},
		},
	}}
	f.pipeline.reviewerFn = func(*RunState) (source.PullRequestReviewer, error) {
		return reviewer, nil
	}
	f.stub.Status = prStatus{State: "OPEN", Mergeable: "MERGEABLE", ReviewDecision: "CHANGES_REQUESTED"}

	result, err := f.pipeline.PollDelivery(context.Background(), f.run.ID)
	if err != nil {
		t.Fatalf("PollDelivery: %v", err)
	}
	if result.Result != DeliveryPollWaitingApproval {
		t.Fatalf("resultado = %+v", result)
	}
	loaded := f.reload(t)
	if loaded.ExternalReview == nil || len(loaded.ExternalReview.Processed) != 2 {
		t.Fatalf("feedback externo não processado: %+v", loaded.ExternalReview)
	}
	if len(reviewer.replies) == 0 {
		t.Fatal("passagem manual deveria responder o review externo")
	}
	if calls := f.seam.mergeCalls(); len(calls) != 0 {
		t.Fatalf("manual nunca deveria chamar gh pr merge: %+v", calls)
	}
	if polls := deliveryPollEvents(t, f.cfg, f.run.ID); len(polls) != 1 {
		t.Fatalf("delivery.poll = %+v", polls)
	}
	assertManualPending(t, f, DeliveryPollWaitingApproval)
}

// usePrompts reconstrói o pipeline da fixture com o conjunto informado,
// preservando Telemetry, CheckProvider, Sources e seam de merge.
func (f *deliveryPollFixture) usePrompts(t *testing.T, set *prompts.Set) {
	t.Helper()
	p := NewWithPrompts(f.cfg, set)
	p.Telemetry = telemetry.NewRecorder()
	p.CheckProvider = f.stub
	p.Sources = netTestOpener{src: f.source}
	f.seam = installMergeSeam(p)
	f.pipeline = p
}

func setupExternalReviewPoll(t *testing.T, f *deliveryPollFixture) {
	t.Helper()
	reviewer := &reviewTestSource{review: source.PullRequestReview{
		Decision: "CHANGES_REQUESTED",
		Feedback: []source.PullRequestFeedback{
			{ID: "review:prompt-1", Kind: "review", Body: "ajuste o erro", Author: "reviewer"},
		},
	}}
	f.pipeline.reviewerFn = func(*RunState) (source.PullRequestReviewer, error) {
		return reviewer, nil
	}
	f.stub.Status = prStatus{State: "OPEN", Mergeable: "MERGEABLE", ReviewDecision: "CHANGES_REQUESTED"}
}

func assertPromptSelected(t *testing.T, f *deliveryPollFixture, prompt, wantSource, wantPath, wantSHA string) {
	t.Helper()
	events := readPromptEvents(t, filepath.Join(f.cfg.RunsDir(), f.run.ID, "events.jsonl"))
	for _, event := range events {
		if event["prompt"] != prompt {
			continue
		}
		if event["source"] != wantSource || event["path"] != wantPath || event["sha256"] != wantSHA {
			t.Fatalf("prompt.selected inesperado: %+v", event)
		}
		return
	}
	t.Fatalf("prompt.selected de %q ausente: %+v", prompt, events)
}

func TestDeliveryPollExternalPromptSelection(t *testing.T) {
	t.Parallel()
	t.Run("custom", func(t *testing.T) {
		f := newManualDeliveryPollFixture(t, "run-poll-external-custom")
		f.cfg.Delivery.ExternalReview = "require"
		dir := filepath.Join(f.cfg.Root, "demo", ".aiw", "prompts")
		body := "CUSTOM-EXTERNAL-CORRECT-MARKER\n\n{{ .ExternalFeedback }}\n"
		path := filepath.Join(dir, "external-correct.md")
		writeTestFile(t, path, body)

		set, _, err := prompts.Load(dir)
		if err != nil {
			t.Fatal(err)
		}
		f.usePrompts(t, set)
		setupExternalReviewPoll(t, f)

		if _, err := f.pipeline.PollDelivery(context.Background(), f.run.ID); err != nil {
			t.Fatalf("PollDelivery: %v", err)
		}
		assertPromptSelected(t, f, "external-correct", "custom", path, sha256Hex(body))
	})

	t.Run("embedded", func(t *testing.T) {
		f := newManualDeliveryPollFixture(t, "run-poll-external-embedded")
		f.cfg.Delivery.ExternalReview = "require"
		setupExternalReviewPoll(t, f)
		embedded, _ := prompts.Embedded().Selected("external-correct")

		if _, err := f.pipeline.PollDelivery(context.Background(), f.run.ID); err != nil {
			t.Fatalf("PollDelivery: %v", err)
		}
		assertPromptSelected(t, f, "external-correct", "embedded", "embedded:external-correct.md", embedded.SHA256)
	})
}

func TestDeliveryPollManualDoesNotSyncBase(t *testing.T) {
	t.Parallel()
	_, cfg, ref, task := setupProject(t, "    spec: auto\n    plan: auto\n")
	repo := filepath.Join(cfg.Root, "demo")
	addGitHubRemoteMappedToBare(t, repo, "origin")
	cfg.Delivery.Mode = DeliveryModePR
	cfg.Delivery.Merge = MergeModeManual
	cfg.Delivery.RequireCI = boolPtr(false)
	cfg.Delivery.ResumePolicy = "off"
	cfg.Delivery.ExternalReview = "ignore"
	cfg.Delivery.ResolveConflicts = "off"
	cfg.Codebase.Remote = "origin"
	run, wt := seedDeliveryRun(t, cfg, task, ref, "run-poll-manual-no-sync", DeliveryModePR)
	run.CodebaseRemote = "origin"
	run.CodebaseProvider = "github"
	run.Delivery = &DeliveryState{
		Provider: "github",
		Kind:     "pull_request",
		URL:      "https://github.com/owner/repo/pull/78",
		Branch:   run.Branch,
		Status:   DeliveryStatusManualReview,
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
	p.CheckProvider = &stubCIProvider{Status: prStatus{
		State: "OPEN", Mergeable: "MERGEABLE", ReviewDecision: "APPROVED", HeadRefOid: localHead,
	}}
	seam := installMergeSeam(p)
	p.Sources = netTestOpener{src: &pollWriteBackSource{}}

	writeTestFile(t, filepath.Join(repo, "main-advance.txt"), "advance\n")
	runTestGit(t, repo, "add", "-A")
	runTestGit(t, repo, "commit", "-m", "advance main")
	runTestGit(t, repo, "push", "origin", "main")
	runTestGit(t, repo, "fetch", "origin")

	result, err := p.PollDelivery(context.Background(), run.ID)
	if err != nil {
		t.Fatalf("PollDelivery: %v", err)
	}
	if result.Result != DeliveryPollReadyToMerge {
		t.Fatalf("resultado = %+v", result)
	}
	if calls := seam.mergeCalls(); len(calls) != 0 {
		t.Fatalf("manual nunca deveria chamar gh pr merge: %+v", calls)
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

func TestDeliveryPollManualPendingRemainsEligible(t *testing.T) {
	t.Parallel()
	f := newManualDeliveryPollFixture(t, "run-poll-manual-eligible")
	f.stub.Status = prStatus{State: "OPEN", Mergeable: "MERGEABLE", ReviewDecision: "REVIEW_REQUIRED"}

	first, err := f.pipeline.PollDelivery(context.Background(), f.run.ID)
	if err != nil {
		t.Fatalf("primeira passagem: %v", err)
	}
	if first.Result != DeliveryPollWaitingApproval {
		t.Fatalf("primeira = %+v", first)
	}
	second, err := f.pipeline.PollDelivery(context.Background(), f.run.ID)
	if err != nil {
		t.Fatalf("segunda passagem: %v", err)
	}
	if second.Skipped || second.Result != DeliveryPollWaitingApproval {
		t.Fatalf("segunda = %+v", second)
	}
	if f.stub.ChecksCalls != 2 {
		t.Fatalf("Checks chamado %d vez(es)", f.stub.ChecksCalls)
	}
}

func TestDeliveryPollManualEventFields(t *testing.T) {
	t.Parallel()
	f := newManualDeliveryPollFixture(t, "run-poll-manual-event")
	next := time.Date(2026, 12, 8, 16, 30, 0, 0, time.UTC)
	f.run.Delivery.NextPollAt = next
	if err := SaveRun(f.cfg, f.run); err != nil {
		t.Fatal(err)
	}
	f.stub.Status = prStatus{State: "OPEN", Mergeable: "MERGEABLE", ReviewDecision: "REVIEW_REQUIRED"}

	if _, err := f.pipeline.PollDelivery(context.Background(), f.run.ID); err != nil {
		t.Fatalf("PollDelivery: %v", err)
	}
	event := lastEvent(t, f.cfg.Root, f.run.ID, "delivery.poll")
	for _, field := range []string{"result", "reason", "run_id", "pr_url", "delivery_status", "next_poll_at"} {
		if _, ok := event[field]; !ok {
			t.Fatalf("evento sem %s: %+v", field, event)
		}
	}
	if event["run_id"] != f.run.ID || event["pr_url"] != f.run.PRURL {
		t.Fatalf("evento = %+v", event)
	}
	if event["delivery_status"] != DeliveryStatusAwaitingReview {
		t.Fatalf("delivery_status = %v", event["delivery_status"])
	}
	if event["next_poll_at"] != next.Format(time.RFC3339Nano) {
		t.Fatalf("next_poll_at = %v, esperado %s", event["next_poll_at"], next.Format(time.RFC3339Nano))
	}
}

func TestDeliveryPollManualSkipped(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		mutate func(*deliveryPollFixture)
	}{
		{name: "auto_merge_manual", mutate: func(f *deliveryPollFixture) { f.run.Delivery.Status = DeliveryStatusAutoMergeEnabled }},
		{name: "succeeded", mutate: func(f *deliveryPollFixture) { f.run.Status = "succeeded" }},
		{name: "delivery_open", mutate: func(f *deliveryPollFixture) { f.run.Delivery.Status = DeliveryStatusOpen }},
		{name: "merged_sem_prmerged", mutate: func(f *deliveryPollFixture) { f.run.Delivery.Status = DeliveryStatusMerged }},
		{name: "local", mutate: func(f *deliveryPollFixture) { f.run.DeliveryMode = DeliveryModeLocal }},
		{name: "merge_auto", mutate: func(f *deliveryPollFixture) { f.cfg.Delivery.Merge = "auto" }},
		{name: "merge_bogus", mutate: func(f *deliveryPollFixture) { f.cfg.Delivery.Merge = "bogus" }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newManualDeliveryPollFixture(t, "run-poll-manual-skip-"+tc.name)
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
			if f.stub.ChecksCalls != 0 {
				t.Fatalf("Checks chamado %d vez(es)", f.stub.ChecksCalls)
			}
			loaded := f.reload(t)
			if loaded.Status != f.run.Status || loaded.Delivery.Status != f.run.Delivery.Status {
				t.Fatalf("run alterada: %+v", loaded)
			}
		})
	}
}

func TestPollNeedsDecisionNewFeedbackStartsFixingNextRound(t *testing.T) {
	f := newHoldFixture(t, MergeModeManual, "run-poll-needs-new-feedback")
	run := f.reload(t)
	run.Delivery.Status = DeliveryStatusAwaitingReview
	if err := SaveRun(f.cfg, run); err != nil {
		t.Fatal(err)
	}
	f.reviewer.review.Decision = "CHANGES_REQUESTED"
	f.reviewer.review.Feedback = []source.PullRequestFeedback{reviewItem("review:R1")}
	f.verdict(t, "DECISION: CONFLICT", "DETAILS: muda a spec")
	first := f.poll(t)
	if first.Result != DeliveryPollNeedsDecision {
		t.Fatalf("primeira passagem = %+v", first)
	}
	loaded := f.reload(t)
	if loaded.Delivery.Status != DeliveryStatusNeedsDecision || loaded.Delivery.Round != 1 {
		t.Fatalf("delivery = %+v", loaded.Delivery)
	}
	// Bloqueio estrutural (sync) com feedback novo reentra o ciclo na rodada
	// N+1 sem resume, preservando os itens em pending_decision (que só saem por
	// decisão humana via review-decision).
	loaded.Delivery.DecisionBlocker = DecisionBlockerSync
	loaded.BranchSync = &BranchSyncState{Status: "failed", LastError: "testes falharam"}
	if err := SaveRun(f.cfg, loaded); err != nil {
		t.Fatal(err)
	}
	f.reviewer.review.Feedback = []source.PullRequestFeedback{reviewItem("review:R1"), reviewItem("review:R2")}
	f.verdict(t, "DECISION: NO_ACTION",
		"ITEM_REPLY: review:R1 | DEFENDED | já atendido",
		"ITEM_REPLY: review:R2 | DEFENDED | já atendido")
	second := f.poll(t)
	if second.Skipped {
		t.Fatalf("segunda passagem pulada: %+v", second)
	}
	loaded = f.reload(t)
	if loaded.Delivery.Round != 2 || loaded.Delivery.ReviewOrigin != ReviewOriginExternal {
		t.Fatalf("rodada/origem = %d/%s", loaded.Delivery.Round, loaded.Delivery.ReviewOrigin)
	}
	if loaded.Delivery.Status != DeliveryStatusAwaitingReview {
		t.Fatalf("estado final após NO_ACTION com review pedindo mudanças = %+v", loaded.Delivery)
	}
	if f.calls(t) != 2 {
		t.Fatalf("engine chamado %d vez(es), esperado 2", f.calls(t))
	}
	statuses := deliveryStateStartedStatuses(t, f.cfg, f.run.ID)
	if !containsSubsequence(statuses, []string{DeliveryStatusNeedsDecision, DeliveryStatusFixing, DeliveryStatusAnswering, DeliveryStatusWaitingCI, DeliveryStatusAwaitingReview}) {
		t.Fatalf("sequência = %v", statuses)
	}
	foundRound2 := false
	for _, ev := range readCIFixEvents(t, f.cfg.Root, f.run.ID) {
		if ev["name"] == "delivery.state.started" && ev["status"] == DeliveryStatusFixing && ev["round"] == float64(2) {
			foundRound2 = true
		}
	}
	if !foundRound2 {
		t.Fatal("fixing da rodada 2 não persistiu round=2")
	}
}

func TestPollNeedsDecisionLimitPersistsAndDoesNotRepeat(t *testing.T) {
	f := newHoldFixture(t, MergeModeManual, "run-poll-needs-limit")
	f.cfg.Delivery.MaxFixRounds = 1
	run := f.reload(t)
	run.Delivery.Status = DeliveryStatusNeedsDecision
	run.Delivery.Reason = "limite de rodadas do review externo"
	run.Delivery.Round = 1
	run.Delivery.ReviewOrigin = ReviewOriginExternal
	run.ExternalReview = &ExternalReviewState{Rounds: 1}
	if err := SaveRun(f.cfg, run); err != nil {
		t.Fatal(err)
	}
	f.reviewer.review.Decision = "CHANGES_REQUESTED"
	f.reviewer.review.Feedback = []source.PullRequestFeedback{reviewItem("review:R1")}
	f.verdict(t, "DECISION: FIXED", "COMMIT: fix: nunca", "ITEM_REPLY: review:R1 | FIXED | x")

	countRoundEvents := func() (started, limit int) {
		for _, ev := range readCIFixEvents(t, f.cfg.Root, f.run.ID) {
			switch ev["name"] {
			case "external_review.round.started":
				started++
			case "external_review.limit":
				limit++
			}
		}
		return started, limit
	}
	first := f.poll(t)
	if first.Result != DeliveryPollNeedsDecision || f.calls(t) != 1 {
		t.Fatalf("primeira passagem = %+v calls=%d (triagem no limite)", first, f.calls(t))
	}
	loaded := f.reload(t)
	if loaded.Delivery.Status != DeliveryStatusNeedsDecision || loaded.Delivery.Reason != "limite de rodadas do review externo" ||
		loaded.Delivery.Round != 1 || loaded.ExternalReview.Rounds != 1 {
		t.Fatalf("delivery = %+v external=%+v", loaded.Delivery, loaded.ExternalReview)
	}
	assertIDs(t, loaded.ExternalReview.PendingDecision, []string{"review:R1"})
	started, limits := countRoundEvents()
	replies := len(f.reviewer.calls)
	if started != 1 || limits != 1 || replies != 1 {
		t.Fatalf("eventos iniciais started=%d limit=%d replies=%d", started, limits, replies)
	}
	startedAt := loaded.Delivery.StartedAt

	// Mesmo feedback já persistido em pending_decision: nenhuma reemissão.
	second := f.poll(t)
	if second.Result != DeliveryPollNeedsDecision {
		t.Fatalf("segunda passagem = %+v", second)
	}
	started2, limits2 := countRoundEvents()
	if started2 != started || limits2 != limits || len(f.reviewer.calls) != replies || f.calls(t) != 1 {
		t.Fatalf("repetiu ruído: started=%d/%d limits=%d/%d replies=%d/%d", started, started2, limits, limits2, replies, len(f.reviewer.calls))
	}
	reloaded := f.reload(t)
	if reloaded.Delivery.Reason != "limite de rodadas do review externo" || !reloaded.Delivery.StartedAt.Equal(startedAt) {
		t.Fatalf("estado mudou sem novidade: %+v", reloaded.Delivery)
	}

	// Com pending_decision, feedback novo no PR não libera a pendência nem
	// reexecuta o corretor: a decisão humana é registrada por review-decision.
	f.reviewer.review.Feedback = append(f.reviewer.review.Feedback, reviewItem("review:R2"))
	third := f.poll(t)
	if third.Result != DeliveryPollNeedsDecision || f.calls(t) != 1 {
		t.Fatalf("terceira passagem = %+v calls=%d", third, f.calls(t))
	}
	loaded = f.reload(t)
	assertIDs(t, loaded.ExternalReview.PendingDecision, []string{"review:R1"})
	if loaded.ExternalReview.Rounds != 1 {
		t.Fatalf("Rounds = %d", loaded.ExternalReview.Rounds)
	}
	started3, limits3 := countRoundEvents()
	replies3 := len(f.reviewer.calls)
	if started3 != started || limits3 != limits || replies3 != replies {
		t.Fatalf("passagem não deveria emitir nova triagem: started=%d/%d limits=%d/%d replies=%d/%d",
			started, started3, limits, limits3, replies, replies3)
	}
	fourth := f.poll(t)
	if fourth.Result != DeliveryPollNeedsDecision {
		t.Fatalf("quarta passagem = %+v", fourth)
	}
	started4, limits4 := countRoundEvents()
	if started4 != started3 || limits4 != limits3 || len(f.reviewer.calls) != replies3 || f.calls(t) != 1 {
		t.Fatalf("feedback novo persistido causou reemissão: started=%d/%d limits=%d/%d replies=%d/%d",
			started3, started4, limits3, limits4, replies3, len(f.reviewer.calls))
	}
}
func TestPollNeedsDecisionPendingRemovedPrunesWithCompleteRead(t *testing.T) {
	f := newHoldFixture(t, MergeModeManual, "run-poll-needs-removed")
	run := f.reload(t)
	run.Delivery.Status = DeliveryStatusAwaitingReview
	if err := SaveRun(f.cfg, run); err != nil {
		t.Fatal(err)
	}
	f.reviewer.review.Feedback = []source.PullRequestFeedback{reviewItem("review:R1")}
	f.verdict(t, "DECISION: CONFLICT", "DETAILS: muda a spec")
	if first := f.poll(t); first.Result != DeliveryPollNeedsDecision {
		t.Fatalf("primeira passagem = %+v", first)
	}
	callsBefore := f.calls(t)
	// Item resolvido no PR: com leitura completa, a pendência é podada e a
	// entrega não permanece em needs_decision por pendência externa.
	f.reviewer.review.Feedback = nil
	f.reviewer.review.Threads = nil
	second := f.poll(t)
	if second.Result != DeliveryPollReadyToMerge {
		t.Fatalf("segunda passagem = %+v; esperado ready_to_merge", second)
	}
	if f.calls(t) != callsBefore {
		t.Fatalf("passagem não deveria chamar engine: %d -> %d", callsBefore, f.calls(t))
	}
	loaded := f.reload(t)
	if len(loaded.ExternalReview.PendingDecision) != 0 || len(loaded.ExternalReview.PendingDecisionReasons) != 0 {
		t.Fatalf("pending=%v reasons=%v; esperado vazio",
			loaded.ExternalReview.PendingDecision, loaded.ExternalReview.PendingDecisionReasons)
	}
	if loaded.Delivery.Status != DeliveryStatusReadyToMerge {
		t.Fatalf("delivery = %+v; esperado ready_to_merge", loaded.Delivery)
	}
	statuses := deliveryStateStartedStatuses(t, f.cfg, f.run.ID)
	if !containsSubsequence(statuses, []string{DeliveryStatusNeedsDecision, DeliveryStatusReadyToMerge}) {
		t.Fatalf("sequência = %v", statuses)
	}
}

func TestPollLegacyManualReviewPRClassifiedWithEvents(t *testing.T) {
	t.Parallel()
	f := newManualDeliveryPollFixture(t, "run-poll-legacy-classify")
	f.run.Delivery.Status = DeliveryStatusManualReview
	if err := SaveRun(f.cfg, f.run); err != nil {
		t.Fatal(err)
	}
	f.stub.Status = prStatus{State: "OPEN", Mergeable: "MERGEABLE", ReviewDecision: "REVIEW_REQUIRED"}
	result, err := f.pipeline.PollDelivery(context.Background(), f.run.ID)
	if err != nil {
		t.Fatalf("PollDelivery: %v", err)
	}
	if result.Result != DeliveryPollWaitingApproval {
		t.Fatalf("resultado = %+v", result)
	}
	loaded := f.reload(t)
	if loaded.Delivery.Status != DeliveryStatusAwaitingReview || loaded.Delivery.WorktreeInUse {
		t.Fatalf("run legada deveria ser classificada: %+v", loaded.Delivery)
	}
	found := false
	for _, ev := range readCIFixEvents(t, f.cfg.Root, f.run.ID) {
		if ev["name"] == "delivery.state.started" && ev["status"] == DeliveryStatusAwaitingReview {
			found = true
		}
	}
	if !found {
		t.Fatal("transição da run legada deveria emitir delivery.state.started")
	}
}

func TestPollEvaluatePRStatusBlockersPersistNeedsDecision(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		status prStatus
		mutate func(*deliveryPollFixture)
	}{
		{
			name:   "conflito_com_resolve_desligado",
			status: prStatus{State: "OPEN", Mergeable: "CONFLICTING", ReviewDecision: "APPROVED"},
			mutate: func(f *deliveryPollFixture) {
				f.cfg.Delivery.ResolveConflicts = "off"
			},
		},
		{
			name: "nao_mergeavel",
			status: prStatus{
				State: "OPEN", Mergeable: "DIRTY", ReviewDecision: "APPROVED",
				StatusChecks: []prCheck{{Name: "verify", Status: "COMPLETED", Conclusion: "SUCCESS"}},
			},
			mutate: func(f *deliveryPollFixture) {
				f.cfg.Delivery.RequireCI = boolPtr(true)
				f.cfg.Delivery.RequiredChecks = []string{"verify"}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newManualDeliveryPollFixture(t, "run-poll-eval-"+tc.name)
			f.cfg.Delivery.ResolveConflicts = "auto"
			tc.mutate(f)
			f.stub.Status = tc.status
			if err := SaveRun(f.cfg, f.run); err != nil {
				t.Fatal(err)
			}
			first, err := f.pipeline.PollDelivery(context.Background(), f.run.ID)
			if err != nil {
				t.Fatalf("primeira passagem: %v", err)
			}
			if first.Result != DeliveryPollChecksFailed {
				t.Fatalf("primeira passagem = %+v", first)
			}
			loaded := f.reload(t)
			if loaded.Delivery.Status != DeliveryStatusNeedsDecision ||
				strings.TrimSpace(loaded.Delivery.DecisionBlocker) == "" || loaded.Delivery.WorktreeInUse {
				t.Fatalf("delivery após primeira passagem = %+v", loaded.Delivery)
			}
			eventsBefore := len(readCIFixEvents(t, f.cfg.Root, f.run.ID))
			classesBefore := countStepEngineCalls(t, f.cfg, f.run.ID, "conflict")
			second, err := f.pipeline.PollDelivery(context.Background(), f.run.ID)
			if err != nil {
				t.Fatalf("segunda passagem: %v", err)
			}
			if second.Result != DeliveryPollNeedsDecision || second.Reason == "" {
				t.Fatalf("segunda passagem = %+v; esperado needs_decision", second)
			}
			reloaded := f.reload(t)
			if reloaded.Delivery.Status != DeliveryStatusNeedsDecision ||
				!reloaded.Delivery.StartedAt.Equal(loaded.Delivery.StartedAt) ||
				reloaded.Delivery.Reason != loaded.Delivery.Reason ||
				reloaded.Delivery.Round != loaded.Delivery.Round {
				t.Fatalf("passagem sem novidade alterou delivery: %+v -> %+v", loaded.Delivery, reloaded.Delivery)
			}
			if countStepEngineCalls(t, f.cfg, f.run.ID, "conflict") != classesBefore {
				t.Fatal("passagem sem novidade chamou engine de conflito")
			}
			for _, ev := range readCIFixEvents(t, f.cfg.Root, f.run.ID)[eventsBefore:] {
				name, _ := ev["name"].(string)
				if name == "delivery.state.started" || name == "delivery.state.ended" || name == "delivery.status" ||
					strings.HasPrefix(name, "conflict.") {
					t.Fatalf("passagem sem novidade emitiu evento %s: %+v", name, ev)
				}
			}
		})
	}
}

func TestDelegatedNeedsDecisionPathsPersistAndHold(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		blocker  string
		mutate   func(*deliveryPollFixture)
		status   prStatus
		reasonIn string
	}{
		{
			name:    "required_check_failed",
			blocker: DecisionBlockerCI,
			mutate: func(f *deliveryPollFixture) {
				f.cfg.Delivery.RequireCI = boolPtr(true)
				f.cfg.Delivery.RequiredChecks = []string{"verify"}
				f.cfg.Delivery.CIFix = boolPtr(false)
			},
			status: prStatus{
				State: "OPEN", Mergeable: "MERGEABLE", ReviewDecision: "APPROVED",
				StatusChecks: []prCheck{{Name: "verify", Status: "COMPLETED", Conclusion: "FAILURE"}},
			},
			reasonIn: "verify",
		},
		{
			name:    "evaluate_pr_status_not_mergeable",
			blocker: DecisionBlockerConflict,
			mutate: func(f *deliveryPollFixture) {
				f.cfg.Delivery.ResolveConflicts = "off"
				f.cfg.Delivery.RequireCI = boolPtr(false)
			},
			status:   prStatus{State: "OPEN", Mergeable: "DIRTY", ReviewDecision: "APPROVED"},
			reasonIn: "mergeável",
		},
		{
			name:    "evaluate_pr_status_conflict",
			blocker: DecisionBlockerConflict,
			mutate: func(f *deliveryPollFixture) {
				f.cfg.Delivery.ResolveConflicts = "off"
				f.cfg.Delivery.RequireCI = boolPtr(false)
			},
			status:   prStatus{State: "OPEN", Mergeable: "CONFLICTING", ReviewDecision: "APPROVED"},
			reasonIn: "conflito",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newDeliveryPollFixture(t, "run-delegated-needs-"+tc.name)
			tc.mutate(f)
			f.stub.Status = tc.status
			if err := SaveRun(f.cfg, f.run); err != nil {
				t.Fatal(err)
			}
			first, err := f.pipeline.PollDelivery(context.Background(), f.run.ID)
			if err != nil {
				t.Fatalf("primeira passagem: %v", err)
			}
			if first.Skipped || first.Result != DeliveryPollNeedsDecision || strings.TrimSpace(first.Reason) == "" {
				t.Fatalf("primeira passagem = %+v", first)
			}
			loaded := f.reload(t)
			view := DeriveDeliveryStateView(loaded)
			if loaded.Delivery.Status != DeliveryStatusNeedsDecision ||
				loaded.Delivery.DecisionBlocker != tc.blocker ||
				loaded.Delivery.WorktreeInUse || loaded.Delivery.WorktreeReason != "" ||
				view == nil || view.Owner != DeliveryOwnerHuman || view.Status != DeliveryStatusNeedsDecision ||
				!strings.Contains(strings.ToLower(view.Reason), strings.ToLower(tc.reasonIn)) {
				t.Fatalf("delivery após primeira passagem = %+v view=%+v", loaded.Delivery, view)
			}
			eventsBefore := len(readCIFixEvents(t, f.cfg.Root, f.run.ID))
			second, err := f.pipeline.PollDelivery(context.Background(), f.run.ID)
			if err != nil {
				t.Fatalf("segunda passagem: %v", err)
			}
			if second.Result != DeliveryPollNeedsDecision || second.Reason == "" {
				t.Fatalf("segunda passagem = %+v", second)
			}
			reloaded := f.reload(t)
			if reloaded.Delivery.Status != DeliveryStatusNeedsDecision ||
				!reloaded.Delivery.StartedAt.Equal(loaded.Delivery.StartedAt) ||
				reloaded.Delivery.Reason != loaded.Delivery.Reason ||
				reloaded.Delivery.Round != loaded.Delivery.Round ||
				reloaded.Delivery.DecisionBlocker != tc.blocker || reloaded.Delivery.WorktreeInUse {
				t.Fatalf("passagem sem novidade alterou delivery: %+v -> %+v", loaded.Delivery, reloaded.Delivery)
			}
			for _, ev := range readCIFixEvents(t, f.cfg.Root, f.run.ID)[eventsBefore:] {
				name, _ := ev["name"].(string)
				if strings.HasPrefix(name, "delivery.state.") || name == "delivery.status" {
					t.Fatalf("passagem sem novidade emitiu %s: %+v", name, ev)
				}
			}
		})
	}
}

func TestPRNotApprovedBlockingStatesAreNeedsDecision(t *testing.T) {
	t.Parallel()
	modes := []string{MergeModeManual, MergeModeDelegated}
	scenarios := []struct {
		name    string
		blocker string
		mutate  func(*deliveryPollFixture)
		status  prStatus
	}{
		{
			name:    "required_check_failed",
			blocker: DecisionBlockerCI,
			mutate: func(f *deliveryPollFixture) {
				f.cfg.Delivery.RequireCI = boolPtr(true)
				f.cfg.Delivery.RequiredChecks = []string{"verify"}
				f.cfg.Delivery.CIFix = boolPtr(false)
			},
			status: prStatus{
				State: "OPEN", Mergeable: "MERGEABLE", ReviewDecision: "REVIEW_REQUIRED",
				StatusChecks: []prCheck{{Name: "verify", Status: "COMPLETED", Conclusion: "FAILURE"}},
			},
		},
		{
			name:    "conflict_without_resolve",
			blocker: DecisionBlockerConflict,
			mutate: func(f *deliveryPollFixture) {
				f.cfg.Delivery.ResolveConflicts = "off"
				f.cfg.Delivery.RequireCI = boolPtr(false)
			},
			status: prStatus{State: "OPEN", Mergeable: "CONFLICTING", ReviewDecision: "REVIEW_REQUIRED"},
		},
		{
			name:    "dirty_without_resolve",
			blocker: DecisionBlockerConflict,
			mutate: func(f *deliveryPollFixture) {
				f.cfg.Delivery.ResolveConflicts = "off"
				f.cfg.Delivery.RequireCI = boolPtr(false)
			},
			status: prStatus{State: "OPEN", Mergeable: "DIRTY", ReviewDecision: "REVIEW_REQUIRED"},
		},
	}
	for _, mode := range modes {
		for _, sc := range scenarios {
			t.Run(mode+"/"+sc.name, func(t *testing.T) {
				var f *deliveryPollFixture
				if mode == MergeModeManual {
					f = newManualDeliveryPollFixture(t, "run-unapproved-"+mode+"-"+sc.name)
				} else {
					f = newDeliveryPollFixture(t, "run-unapproved-"+mode+"-"+sc.name)
				}
				sc.mutate(f)
				f.stub.Status = sc.status
				if err := SaveRun(f.cfg, f.run); err != nil {
					t.Fatal(err)
				}
				first, err := f.pipeline.PollDelivery(context.Background(), f.run.ID)
				if err != nil {
					t.Fatalf("primeira passagem: %v", err)
				}
				if first.Skipped || first.Result == DeliveryPollWaitingApproval || first.Result == DeliveryPollReadyToMerge {
					t.Fatalf("primeira passagem = %+v", first)
				}
				loaded := f.reload(t)
				view := DeriveDeliveryStateView(loaded)
				if loaded.Delivery.Status != DeliveryStatusNeedsDecision ||
					loaded.Delivery.DecisionBlocker != sc.blocker ||
					loaded.Delivery.WorktreeInUse ||
					view == nil || view.Status != DeliveryStatusNeedsDecision ||
					view.Owner != DeliveryOwnerHuman || strings.TrimSpace(view.Reason) == "" {
					t.Fatalf("delivery após primeira passagem = %+v view=%+v", loaded.Delivery, view)
				}
				second, err := f.pipeline.PollDelivery(context.Background(), f.run.ID)
				if err != nil {
					t.Fatalf("segunda passagem: %v", err)
				}
				if second.Result != DeliveryPollNeedsDecision || strings.TrimSpace(second.Reason) == "" {
					t.Fatalf("segunda passagem = %+v", second)
				}
				reloaded := f.reload(t)
				if reloaded.Delivery.Status != DeliveryStatusNeedsDecision ||
					reloaded.Delivery.DecisionBlocker != sc.blocker ||
					!reloaded.Delivery.StartedAt.Equal(loaded.Delivery.StartedAt) ||
					reloaded.Delivery.Reason != loaded.Delivery.Reason {
					t.Fatalf("hold alterou delivery: %+v -> %+v", loaded.Delivery, reloaded.Delivery)
				}
			})
		}
	}
}

func TestPollNeedsDecisionHoldsSyncAndConflict(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		reason string
		setup  func(*deliveryPollFixture)
		status prStatus
	}{
		{
			name:   "sync_testes_falhando",
			reason: "testes falharam após sincronizar a base",
			setup: func(f *deliveryPollFixture) {
				f.run.Delivery.Status = DeliveryStatusNeedsDecision
				f.run.Delivery.Reason = "testes falharam após sincronizar a base"
				f.run.Delivery.DecisionBlocker = DecisionBlockerSync
				f.run.BranchSync = &BranchSyncState{Status: "failed", LastError: "testes falharam"}
			},
			status: prStatus{State: "OPEN", Mergeable: "MERGEABLE", ReviewDecision: "APPROVED"},
		},
		{
			name:   "conflito_protegido_reason_com_decisao",
			reason: "conflito de merge: conflito em arquivo de requisitos/spec/plano; decisão humana necessária: spec.md",
			setup: func(f *deliveryPollFixture) {
				f.run.Delivery.Status = DeliveryStatusNeedsDecision
				f.run.Delivery.Reason = "conflito de merge: conflito em arquivo de requisitos/spec/plano; decisão humana necessária: spec.md"
				f.run.Delivery.DecisionBlocker = DecisionBlockerConflict
				f.run.Conflict = &ConflictState{Status: "paused", LastError: "conflito em arquivo protegido"}
			},
			status: prStatus{State: "OPEN", Mergeable: "CONFLICTING", ReviewDecision: "APPROVED"},
		},
		{
			name:   "pr_nao_mergeavel",
			reason: "PR não está mergeável: DIRTY",
			setup: func(f *deliveryPollFixture) {
				f.run.Delivery.Status = DeliveryStatusNeedsDecision
				f.run.Delivery.Reason = "PR não está mergeável: DIRTY"
				f.run.Delivery.DecisionBlocker = DecisionBlockerConflict
				f.run.Conflict = &ConflictState{Status: "paused", LastError: "PR não está mergeável: DIRTY"}
			},
			status: prStatus{State: "OPEN", Mergeable: "DIRTY", ReviewDecision: "APPROVED"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newManualDeliveryPollFixture(t, "run-poll-hold-"+tc.name)
			f.cfg.Delivery.ResolveConflicts = "auto"
			f.stub.Status = tc.status
			tc.setup(f)
			if err := SaveRun(f.cfg, f.run); err != nil {
				t.Fatal(err)
			}
			before := f.reload(t)
			countTransitions := func() int {
				n := 0
				for _, ev := range readCIFixEvents(t, f.cfg.Root, f.run.ID) {
					name, _ := ev["name"].(string)
					if strings.HasPrefix(name, "delivery.state.") || name == "delivery.status" ||
						strings.HasPrefix(name, "conflict.") || strings.HasPrefix(name, "branch.sync.") {
						n++
					}
				}
				return n
			}
			eventsBefore := countTransitions()
			result, err := f.pipeline.PollDelivery(context.Background(), f.run.ID)
			if err != nil {
				t.Fatalf("PollDelivery: %v", err)
			}
			if result.Result != DeliveryPollNeedsDecision || result.Reason != tc.reason {
				t.Fatalf("resultado = %+v", result)
			}
			if countTransitions() != eventsBefore {
				t.Fatal("hold em needs_decision emitiu transição/evento novo")
			}
			loaded := f.reload(t)
			if loaded.Delivery.Status != DeliveryStatusNeedsDecision || loaded.Delivery.Reason != before.Delivery.Reason ||
				!loaded.Delivery.StartedAt.Equal(before.Delivery.StartedAt) ||
				loaded.Delivery.Round != before.Delivery.Round || loaded.Delivery.WorktreeInUse {
				t.Fatalf("hold alterou delivery: antes=%+v depois=%+v", before.Delivery, loaded.Delivery)
			}
		})
	}
}

func TestPollNeedsDecisionReclassificationPersistsSameState(t *testing.T) {
	t.Parallel()
	t.Run("ci_para_conflito", func(t *testing.T) {
		f := newManualDeliveryPollFixture(t, "run-reclass-ci-conflict")
		f.cfg.Delivery.RequireCI = boolPtr(false)
		f.cfg.Delivery.ResolveConflicts = "off"
		run := f.reload(t)
		started := time.Now().Add(-time.Hour).UTC()
		run.Delivery.Status = DeliveryStatusNeedsDecision
		run.Delivery.DecisionBlocker = DecisionBlockerCI
		run.Delivery.Reason = "motivo antigo de CI"
		run.Delivery.StartedAt = started
		run.CIFix = &CIFixState{LastError: "check antigo falhou"}
		if err := SaveRun(f.cfg, run); err != nil {
			t.Fatal(err)
		}
		f.stub.Status = prStatus{State: "OPEN", Mergeable: "CONFLICTING", ReviewDecision: "APPROVED"}
		eventsBefore := len(readCIFixEvents(t, f.cfg.Root, f.run.ID))
		result, err := f.pipeline.PollDelivery(context.Background(), f.run.ID)
		if err != nil {
			t.Fatalf("PollDelivery: %v", err)
		}
		if result.Result != DeliveryPollNeedsDecision {
			t.Fatalf("resultado = %+v, esperado needs_decision", result)
		}
		loaded := f.reload(t)
		if loaded.Delivery.Status != DeliveryStatusNeedsDecision ||
			loaded.Delivery.DecisionBlocker != DecisionBlockerConflict ||
			loaded.Delivery.Reason == "motivo antigo de CI" ||
			!loaded.Delivery.StartedAt.Equal(started) {
			t.Fatalf("reclassificação não persistiu: %+v", loaded.Delivery)
		}
		if loaded.Conflict == nil || loaded.Conflict.Status != "paused" || strings.TrimSpace(loaded.Conflict.LastError) == "" {
			t.Fatalf("Conflict não persistiu: %+v", loaded.Conflict)
		}
		for _, ev := range readCIFixEvents(t, f.cfg.Root, f.run.ID)[eventsBefore:] {
			name, _ := ev["name"].(string)
			if strings.HasPrefix(name, "delivery.state.") || name == "delivery.status" {
				t.Fatalf("reclassificação reemitiu evento %s: %+v", name, ev)
			}
		}
	})

	t.Run("conflito_para_ci", func(t *testing.T) {
		f := newManualDeliveryPollFixture(t, "run-reclass-conflict-ci")
		f.cfg.Delivery.RequireCI = boolPtr(true)
		f.cfg.Delivery.RequiredChecks = []string{"verify"}
		f.cfg.Delivery.CIFix = boolPtr(false)
		f.cfg.Delivery.ResolveConflicts = "off"
		run := f.reload(t)
		started := time.Now().Add(-time.Hour).UTC()
		run.Delivery.Status = DeliveryStatusNeedsDecision
		run.Delivery.DecisionBlocker = DecisionBlockerConflict
		run.Delivery.Reason = "motivo antigo de conflito"
		run.Delivery.StartedAt = started
		run.Conflict = &ConflictState{Status: "paused", LastError: "conflito antigo"}
		if err := SaveRun(f.cfg, run); err != nil {
			t.Fatal(err)
		}
		f.stub.Status = prStatus{
			State: "OPEN", Mergeable: "MERGEABLE", ReviewDecision: "APPROVED",
			StatusChecks: []prCheck{{Name: "verify", Status: "COMPLETED", Conclusion: "FAILURE"}},
		}
		eventsBefore := len(readCIFixEvents(t, f.cfg.Root, f.run.ID))
		result, err := f.pipeline.PollDelivery(context.Background(), f.run.ID)
		if err != nil {
			t.Fatalf("PollDelivery: %v", err)
		}
		if result.Result != DeliveryPollNeedsDecision {
			t.Fatalf("resultado = %+v, esperado needs_decision", result)
		}
		loaded := f.reload(t)
		if loaded.Delivery.Status != DeliveryStatusNeedsDecision ||
			loaded.Delivery.DecisionBlocker != DecisionBlockerCI ||
			loaded.Delivery.Reason == "motivo antigo de conflito" ||
			!loaded.Delivery.StartedAt.Equal(started) {
			t.Fatalf("reclassificação não persistiu: %+v", loaded.Delivery)
		}
		if loaded.CIFix == nil || strings.TrimSpace(loaded.CIFix.LastError) == "" {
			t.Fatalf("CIFix.LastError não persistiu: %+v", loaded.CIFix)
		}
		for _, ev := range readCIFixEvents(t, f.cfg.Root, f.run.ID)[eventsBefore:] {
			name, _ := ev["name"].(string)
			if strings.HasPrefix(name, "delivery.state.") || name == "delivery.status" {
				t.Fatalf("reclassificação reemitiu evento %s: %+v", name, ev)
			}
		}
	})
}

func TestPollNeedsDecisionTerminalStateBypassesHold(t *testing.T) {
	t.Parallel()
	t.Run("merged", func(t *testing.T) {
		f := newManualDeliveryPollFixture(t, "run-hold-merged")
		run := f.reload(t)
		run.Delivery.Status = DeliveryStatusNeedsDecision
		run.Delivery.DecisionBlocker = DecisionBlockerSync
		run.Delivery.Reason = "testes falharam após sincronizar a base"
		run.BranchSync = &BranchSyncState{Status: "failed", LastError: "testes falharam"}
		if err := SaveRun(f.cfg, run); err != nil {
			t.Fatal(err)
		}
		f.stub.Status = prStatus{State: "MERGED", Mergeable: "UNKNOWN"}
		result, err := f.pipeline.PollDelivery(context.Background(), f.run.ID)
		if err != nil {
			t.Fatalf("PollDelivery: %v", err)
		}
		if result.Result != DeliveryPollMerged || !result.Merged {
			t.Fatalf("resultado = %+v, esperado merged", result)
		}
		loaded := f.reload(t)
		if loaded.Status != "succeeded" || !loaded.PRMerged || loaded.Delivery.Status != DeliveryStatusMerged {
			t.Fatalf("run não concluída: %+v %+v", loaded, loaded.Delivery)
		}
	})

	t.Run("closed", func(t *testing.T) {
		f := newManualDeliveryPollFixture(t, "run-hold-closed")
		run := f.reload(t)
		run.Delivery.Status = DeliveryStatusNeedsDecision
		run.Delivery.DecisionBlocker = DecisionBlockerSync
		run.Delivery.Reason = "testes falharam após sincronizar a base"
		run.BranchSync = &BranchSyncState{Status: "failed", LastError: "testes falharam"}
		if err := SaveRun(f.cfg, run); err != nil {
			t.Fatal(err)
		}
		f.stub.Status = prStatus{State: "CLOSED", Mergeable: "UNKNOWN"}
		result, err := f.pipeline.PollDelivery(context.Background(), f.run.ID)
		if err != nil {
			t.Fatalf("PollDelivery: %v", err)
		}
		if result.Result != DeliveryPollClosed {
			t.Fatalf("resultado = %+v, esperado closed", result)
		}
	})
}

func TestDelegatedNeedsDecisionResolvedReturnsToAwaitingReview(t *testing.T) {
	t.Parallel()
	f := newDeliveryPollFixture(t, "run-delegated-needs-resolved")
	f.cfg.Delivery.RequireCI = boolPtr(true)
	f.cfg.Delivery.RequiredChecks = []string{"verify"}
	f.cfg.Delivery.CIFix = boolPtr(false)
	run := f.reload(t)
	started := time.Now().Add(-time.Hour).UTC()
	run.Delivery.Status = DeliveryStatusNeedsDecision
	run.Delivery.DecisionBlocker = DecisionBlockerCI
	run.Delivery.Reason = "motivo antigo de CI"
	run.Delivery.StartedAt = started
	run.CIFix = &CIFixState{LastError: "check antigo falhou"}
	if err := SaveRun(f.cfg, run); err != nil {
		t.Fatal(err)
	}
	f.stub.Status = prStatus{
		State: "OPEN", Mergeable: "MERGEABLE", ReviewDecision: "REVIEW_REQUIRED",
		StatusChecks: []prCheck{{Name: "verify", Status: "COMPLETED", Conclusion: "SUCCESS"}},
	}
	eventsBefore := len(readCIFixEvents(t, f.cfg.Root, f.run.ID))
	result, err := f.pipeline.PollDelivery(context.Background(), f.run.ID)
	if err != nil {
		t.Fatalf("PollDelivery: %v", err)
	}
	loaded := f.reload(t)
	if loaded.Delivery.Status != DeliveryStatusAwaitingReview {
		t.Fatalf("delivery.status = %+v, esperado awaiting_review (result=%+v)", loaded.Delivery, result)
	}
	view := DeriveDeliveryStateView(loaded)
	if view == nil || view.Owner != DeliveryOwnerReviewer || view.WorktreeInUse || strings.TrimSpace(view.Reason) == "" {
		t.Fatalf("view = %+v", view)
	}
	foundTransition := false
	for _, ev := range readCIFixEvents(t, f.cfg.Root, f.run.ID)[eventsBefore:] {
		name, _ := ev["name"].(string)
		if name == "delivery.state.started" && ev["status"] == DeliveryStatusAwaitingReview {
			foundTransition = true
		}
	}
	if !foundTransition {
		t.Fatal("transição para awaiting_review não emitida")
	}
}

func TestPollLegacyManualReviewPendingDecisionPersistsOnBothPasses(t *testing.T) {
	f := newHoldFixture(t, MergeModeManual, "run-legacy-manual-needs")
	run := f.reload(t)
	run.Delivery.Status = DeliveryStatusManualReview
	run.Delivery.Reason = ""
	run.Delivery.DecisionBlocker = ""
	run.Delivery.Round = 0
	run.Delivery.ReviewOrigin = ""
	run.Delivery.StartedAt = time.Time{}
	run.ExternalReview = &ExternalReviewState{PendingDecision: []string{"review:R1"}}
	if err := SaveRun(f.cfg, run); err != nil {
		t.Fatal(err)
	}
	f.reviewer.review.Decision = "CHANGES_REQUESTED"
	f.reviewer.review.Feedback = []source.PullRequestFeedback{reviewItem("review:R1")}

	eventsBefore := len(readCIFixEvents(t, f.cfg.Root, f.run.ID))
	first := f.poll(t)
	if first.Result != DeliveryPollNeedsDecision {
		t.Fatalf("primeira passagem = %+v, esperado needs_decision", first)
	}
	loaded := f.reload(t)
	if loaded.Delivery.Status != DeliveryStatusNeedsDecision ||
		loaded.Delivery.DecisionBlocker != DecisionBlockerExternal ||
		strings.TrimSpace(loaded.Delivery.Reason) == "" {
		t.Fatalf("alias não foi persistido: %+v", loaded.Delivery)
	}
	foundStarted := false
	for _, ev := range readCIFixEvents(t, f.cfg.Root, f.run.ID)[eventsBefore:] {
		name, _ := ev["name"].(string)
		if name == "delivery.state.started" && ev["status"] == DeliveryStatusNeedsDecision {
			foundStarted = true
		}
	}
	if !foundStarted {
		t.Fatal("primeira passagem deveria emitir transição para needs_decision")
	}

	eventsAfterFirst := len(readCIFixEvents(t, f.cfg.Root, f.run.ID))
	second := f.poll(t)
	if second.Result != DeliveryPollNeedsDecision {
		t.Fatalf("segunda passagem = %+v, esperado needs_decision", second)
	}
	reloaded := f.reload(t)
	if reloaded.Delivery.Status != DeliveryStatusNeedsDecision ||
		reloaded.Delivery.DecisionBlocker != DecisionBlockerExternal ||
		reloaded.Delivery.Reason != loaded.Delivery.Reason ||
		!reloaded.Delivery.StartedAt.Equal(loaded.Delivery.StartedAt) {
		t.Fatalf("segunda passagem alterou delivery: antes=%+v depois=%+v", loaded.Delivery, reloaded.Delivery)
	}
	for _, ev := range readCIFixEvents(t, f.cfg.Root, f.run.ID)[eventsAfterFirst:] {
		name, _ := ev["name"].(string)
		if strings.HasPrefix(name, "delivery.state.") || name == "delivery.status" {
			t.Fatalf("segunda passagem reemitiu evento %s: %+v", name, ev)
		}
	}
}

func TestRestoreManualReviewDelegated(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name           string
		setup          func(*RunState)
		wantRaw        string
		wantTransition bool
	}{
		{name: "resolving_conflict", setup: func(run *RunState) { run.Delivery.Status = DeliveryStatusResolvingConflict }, wantRaw: DeliveryStatusAwaitingReview, wantTransition: true},
		{name: "remediating", setup: func(run *RunState) { run.Delivery.Status = DeliveryStatusRemediating }, wantRaw: DeliveryStatusAwaitingReview, wantTransition: true},
		{name: "manual_review", setup: func(run *RunState) { run.Delivery.Status = DeliveryStatusManualReview }, wantRaw: DeliveryStatusManualReview},
		{name: "pr_review", setup: func(run *RunState) { run.Delivery.Status = DeliveryStatusPRReview }, wantRaw: DeliveryStatusPRReview},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newDeliveryPollFixture(t, "run-restore-delegated-"+tc.name)
			f.run.Delivery.Reason = "motivo preservado"
			f.run.Delivery.Round = 2
			f.run.Delivery.ReviewOrigin = ReviewOriginExternal
			f.run.Delivery.WorktreeInUse = true
			f.run.Delivery.WorktreeReason = "trabalhando"
			tc.setup(f.run)
			eventsBefore := len(readCIFixEvents(t, f.cfg.Root, f.run.ID))
			f.pipeline.restoreManualReview(f.run)
			if f.run.Delivery.Status != tc.wantRaw {
				t.Fatalf("delivery = %+v, esperado %s", f.run.Delivery, tc.wantRaw)
			}
			if NormalizeDeliveryStatus(f.run) != DeliveryStatusAwaitingReview {
				t.Fatalf("estado normalizado = %q, esperado awaiting_review", NormalizeDeliveryStatus(f.run))
			}
			if f.run.Delivery.Reason != "motivo preservado" ||
				f.run.Delivery.Round != 2 ||
				f.run.Delivery.ReviewOrigin != ReviewOriginExternal ||
				f.run.Delivery.WorktreeInUse || f.run.Delivery.WorktreeReason != "" {
				t.Fatalf("metadados não preservados: %+v", f.run.Delivery)
			}
			found := false
			for _, ev := range readCIFixEvents(t, f.cfg.Root, f.run.ID)[eventsBefore:] {
				name, _ := ev["name"].(string)
				if name == "delivery.state.started" {
					found = true
				}
			}
			if found != tc.wantTransition {
				t.Fatalf("transição emitida = %v, esperado %v", found, tc.wantTransition)
			}
			if tc.wantTransition {
				events := readCIFixEvents(t, f.cfg.Root, f.run.ID)[eventsBefore:]
				startedAwaiting := false
				for _, ev := range events {
					if ev["name"] == "delivery.state.started" && ev["status"] == DeliveryStatusAwaitingReview {
						startedAwaiting = true
					}
				}
				if !startedAwaiting {
					t.Fatal("transição para awaiting_review não emitida")
				}
			}
		})
	}
}
