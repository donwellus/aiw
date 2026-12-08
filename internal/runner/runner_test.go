package runner

import (
	"context"
	"errors"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/pipeline"
	"github.com/donwellus/aiw/internal/source"
	"github.com/donwellus/aiw/internal/state"
)

func newTestRunner(t *testing.T) (*Runner, *state.Store) {
	t.Helper()
	store, err := state.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{
		Root:     t.TempDir(),
		Defaults: config.Defaults{ClaimTTL: config.Duration(time.Hour)},
	}
	return New(cfg, store, nil), store
}

func saveTestRun(t *testing.T, r *Runner, run *pipeline.RunState) {
	t.Helper()
	if err := pipeline.SaveRun(r.cfg, run); err != nil {
		t.Fatal(err)
	}
}

func testTask(id string) *source.Task {
	return &source.Task{
		Source:      "folder",
		ExternalID:  id,
		Title:       "Tarefa " + id,
		ContentHash: "hash-" + id,
	}
}

func TestCheckSucceededSameHash(t *testing.T) {
	run, store := newTestRunner(t)
	task := testTask("001")
	if err := store.Put(state.TaskRecord{Source: "folder", ID: "001", Status: "succeeded", RunID: "run-1", ContentHash: task.ContentHash}); err != nil {
		t.Fatal(err)
	}
	outcome, skip := run.Check(task, false)
	if !skip || outcome.Status != "skipped" {
		t.Fatalf("esperava skip, obtive %+v skip=%v", outcome, skip)
	}
	if _, skip := run.Check(task, true); skip {
		t.Fatal("force deveria ignorar o skip")
	}
	task.ContentHash = "novo-hash"
	if _, skip := run.Check(task, false); skip {
		t.Fatal("hash diferente deveria ser elegível")
	}
}

func TestCheckRunningActiveClaim(t *testing.T) {
	run, store := newTestRunner(t)
	task := testTask("001")
	claim, ok, err := store.Claim("folder", "001", "run-1", time.Hour)
	if err != nil || !ok {
		t.Fatalf("Claim: %v %v", ok, err)
	}
	defer func() { _ = claim.Release() }()
	if err := store.Put(state.TaskRecord{Source: "folder", ID: "001", Status: "running", RunID: "run-1"}); err != nil {
		t.Fatal(err)
	}
	outcome, skip := run.Check(task, false)
	if !skip || outcome.Status != "running" || outcome.RunID != "run-1" {
		t.Fatalf("outcome inesperado: %+v skip=%v", outcome, skip)
	}
}

func TestCheckPaused(t *testing.T) {
	run, store := newTestRunner(t)
	task := testTask("001")
	if err := store.Put(state.TaskRecord{Source: "folder", ID: "001", Status: "paused", RunID: "run-1"}); err != nil {
		t.Fatal(err)
	}
	outcome, skip := run.Check(task, false)
	if !skip || outcome.Status != "paused" || outcome.RunID != "run-1" {
		t.Fatalf("outcome inesperado: %+v skip=%v", outcome, skip)
	}
}

func TestExecuteBusyWhenClaimActive(t *testing.T) {
	run, store := newTestRunner(t)
	task := testTask("001")
	claim, ok, err := store.Claim("folder", "001", "run-outro", time.Hour)
	if err != nil || !ok {
		t.Fatalf("Claim: %v %v", ok, err)
	}
	defer func() { _ = claim.Release() }()
	outcome := run.Execute(context.Background(), Request{Task: task, Repo: "/tmp", Options: pipeline.Options{RunID: "run-x"}})
	if outcome.Status != "busy" {
		t.Fatalf("status = %q (%+v)", outcome.Status, outcome)
	}
}

func TestWorkConcurrency(t *testing.T) {
	run, _ := newTestRunner(t)
	var active int32
	var maxActive int32
	run.execute = func(ctx context.Context, req Request) Outcome {
		current := atomic.AddInt32(&active, 1)
		for {
			observed := atomic.LoadInt32(&maxActive)
			if current <= observed || atomic.CompareAndSwapInt32(&maxActive, observed, current) {
				break
			}
		}
		time.Sleep(20 * time.Millisecond)
		atomic.AddInt32(&active, -1)
		return Outcome{TaskID: req.Task.ExternalID, Status: "succeeded"}
	}
	jobs := make([]Job, 0, 6)
	for i := 0; i < 6; i++ {
		task := testTask(string(rune('a' + i)))
		jobs = append(jobs, Job{Task: task, Repo: "/tmp"})
	}
	var callbacks int32
	outcomes := run.Work(context.Background(), jobs, 2, nil, func(Outcome) { atomic.AddInt32(&callbacks, 1) })
	if len(outcomes) != 6 || callbacks != 6 {
		t.Fatalf("outcomes=%d callbacks=%d", len(outcomes), callbacks)
	}
	if maxActive > 2 {
		t.Fatalf("concorrência máxima = %d, esperado <= 2", maxActive)
	}
}

func TestWorkCancel(t *testing.T) {
	run, _ := newTestRunner(t)
	ctx, cancel := context.WithCancel(context.Background())
	started := make(chan struct{}, 1)
	run.execute = func(ctx context.Context, req Request) Outcome {
		select {
		case started <- struct{}{}:
		default:
		}
		<-ctx.Done()
		return Outcome{TaskID: req.Task.ExternalID, Status: "canceled"}
	}
	jobs := []Job{{Task: testTask("a"), Repo: "/tmp"}, {Task: testTask("b"), Repo: "/tmp"}}
	done := make(chan []Outcome, 1)
	go func() { done <- run.Work(ctx, jobs, 1, nil, nil) }()
	<-started
	cancel()
	select {
	case outcomes := <-done:
		if len(outcomes) == 0 {
			t.Fatal("esperava ao menos um outcome")
		}
	case <-time.After(time.Second):
		t.Fatal("Work não retornou após cancelamento")
	}
}

func TestCheckNeedsInput(t *testing.T) {
	run, store := newTestRunner(t)
	task := testTask("001")
	if err := store.Put(state.TaskRecord{Source: "folder", ID: "001", Status: "needs_input", RunID: "run-1", ContentHash: task.ContentHash}); err != nil {
		t.Fatal(err)
	}
	outcome, skip := run.Check(task, false)
	if !skip || outcome.Status != "needs_input" || outcome.RunID != "run-1" {
		t.Fatalf("outcome inesperado: %+v skip=%v", outcome, skip)
	}
	task.ContentHash = "novo"
	if _, skip := run.Check(task, false); skip {
		t.Fatal("hash alterado deveria ser elegível")
	}
}

func TestWorkDrainFinishesInFlight(t *testing.T) {
	run, _ := newTestRunner(t)
	drain := make(chan struct{})
	var started int32
	run.execute = func(ctx context.Context, req Request) Outcome {
		atomic.AddInt32(&started, 1)
		time.Sleep(20 * time.Millisecond)
		return Outcome{TaskID: req.Task.ExternalID, Status: "succeeded"}
	}
	jobs := []Job{
		{Task: testTask("a"), Repo: "/tmp"},
		{Task: testTask("b"), Repo: "/tmp"},
		{Task: testTask("c"), Repo: "/tmp"},
	}
	outcomes := run.Work(context.Background(), jobs, 1, drain, func(Outcome) {
		select {
		case <-drain:
		default:
			close(drain)
		}
	})
	if len(outcomes) != 1 {
		t.Fatalf("outcomes = %d, esperado 1 durante drain", len(outcomes))
	}
	if got := atomic.LoadInt32(&started); got != 1 {
		t.Fatalf("jobs iniciados = %d, esperado 1", got)
	}
}

func TestPoolProcessesQuickJobWhileLongRuns(t *testing.T) {
	run, _ := newTestRunner(t)
	started := make(chan string, 2)
	releaseLong := make(chan struct{})
	run.execute = func(ctx context.Context, req Request) Outcome {
		started <- req.Task.ExternalID
		if req.Task.ExternalID == "long" {
			<-releaseLong
		}
		return Outcome{TaskID: req.Task.ExternalID, Status: "succeeded"}
	}
	pool := run.StartPool(context.Background(), 2, 0, nil, nil)
	defer func() {
		pool.Stop()
		pool.Wait()
	}()
	if !pool.Submit(Job{Task: testTask("long"), Repo: "/tmp"}, nil) {
		t.Fatal("não submeteu job long")
	}
	if !pool.Submit(Job{Task: testTask("quick"), Repo: "/tmp"}, nil) {
		t.Fatal("não submeteu job quick")
	}
	seen := map[string]bool{}
	for len(seen) < 2 {
		select {
		case id := <-started:
			seen[id] = true
		case <-time.After(time.Second):
			t.Fatalf("jobs iniciados = %v", seen)
		}
	}
	close(releaseLong)
}

func TestPoolActiveTracksAndPausedBlocksPending(t *testing.T) {
	run, _ := newTestRunner(t)
	release := make(chan struct{})
	started := make(chan struct{}, 1)
	run.execute = func(ctx context.Context, req Request) Outcome {
		started <- struct{}{}
		<-release
		return Outcome{TaskID: req.Task.ExternalID, Status: "succeeded"}
	}
	pool := run.StartPool(context.Background(), 1, 0, nil, nil)
	defer func() {
		pool.Stop()
		pool.Wait()
	}()
	if !pool.Submit(Job{Task: testTask("a"), Repo: "/tmp"}, nil) {
		t.Fatal("não submeteu job a")
	}
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("job a não iniciou")
	}
	if got := pool.Active(); got != 1 {
		t.Fatalf("Active = %d, quer 1", got)
	}
	pool.SetPaused(true)
	if pool.Submit(Job{Task: testTask("b"), Repo: "/tmp"}, nil) {
		t.Fatal("Submit deveria falhar com pool pausado")
	}
	close(release)
	deadline := time.Now().Add(time.Second)
	for pool.Active() != 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if got := pool.Active(); got != 0 {
		t.Fatalf("Active = %d, quer 0", got)
	}
}

func TestMarkQueued(t *testing.T) {
	run, store := newTestRunner(t)
	task := testTask("queued")
	task.DependsOn = []string{"dep-1", "#dep-2"}
	if err := run.MarkQueued([]Candidate{{Task: task}}); err != nil {
		t.Fatal(err)
	}
	record, found := store.Get("folder", "queued")
	if !found || record.Status != "queued" || record.RunID != "" {
		t.Fatalf("record = %+v found=%v", record, found)
	}
	if len(record.DependsOn) != 2 || record.DependsOn[0] != "dep-1" || record.DependsOn[1] != "dep-2" {
		t.Fatalf("record depends_on = %v", record.DependsOn)
	}
	if _, skip := run.Check(task, false); skip {
		t.Fatal("tarefa queued deveria ser elegível")
	}
}

func TestMarkQueuedDoesNotOverwriteActiveRun(t *testing.T) {
	run, store := newTestRunner(t)
	task := testTask("running")
	task.ClaimKey = "folder:running"
	if err := store.Put(state.TaskRecord{Key: task.ClaimKey, Source: "folder", ID: task.ExternalID, Status: "running", RunID: "run-active", ContentHash: task.ContentHash}); err != nil {
		t.Fatal(err)
	}
	claim, acquired, err := store.ClaimByKey(task.ClaimKey, "folder", task.ExternalID, "run-active", time.Hour)
	if err != nil || !acquired {
		t.Fatalf("claim: %v %v", acquired, err)
	}
	defer func() { _ = claim.Release() }()
	if err := run.MarkQueued([]Candidate{{Task: task}}); err != nil {
		t.Fatal(err)
	}
	record, _ := store.FindByKey(task.ClaimKey)
	if record.Status != "running" || record.RunID != "run-active" {
		t.Fatalf("running foi sobrescrito: %+v", record)
	}
}

type fakePRSource struct {
	task *source.Task
	prs  []source.PullRequest
}

func (f fakePRSource) Name() string      { return "github" }
func (f fakePRSource) Caps() source.Caps { return source.Caps{} }
func (f fakePRSource) List(ctx context.Context, filter source.Filter) ([]source.Ref, error) {
	return []source.Ref{{Source: "github", ID: f.task.ExternalID}}, nil
}
func (f fakePRSource) Fetch(ctx context.Context, ref source.Ref) (*source.Task, error) {
	return f.task, nil
}
func (f fakePRSource) ListPullRequests(ctx context.Context) ([]source.PullRequest, error) {
	return f.prs, nil
}

func TestCheckPROpen(t *testing.T) {
	run, store := newTestRunner(t)
	task := testTask("1")
	task.Source = "github"
	if err := store.Put(state.TaskRecord{Source: "github", ID: "1", Status: "pr_open", RunID: "run-pr"}); err != nil {
		t.Fatal(err)
	}
	outcome, skip := run.Check(task, false)
	if !skip || outcome.Status != "pr_open" || outcome.RunID != "run-pr" {
		t.Fatalf("outcome inesperado: %+v skip=%v", outcome, skip)
	}
}

func TestMarkPROpenClearsRunIDForDivergentTask(t *testing.T) {
	r, store := newTestRunner(t)
	saveTestRun(t, r, &pipeline.RunState{
		ID:     "run-20",
		Source: "github",
		Task:   source.Task{Source: "github", ExternalID: "2"},
		Branch: "aiw/run-20",
	})
	task := testTask("1")
	task.Source = "github"
	task.ClaimKey = "github:1"
	pr := source.PullRequest{ExternalID: "20", URL: "https://github.com/o/r/pull/20", Branch: "aiw/run-20", TaskID: "1"}
	if err := r.markPROpen(task, pr); err != nil {
		t.Fatal(err)
	}
	record, found := store.Get("github", "1")
	if !found || record.Status != "pr_open" {
		t.Fatalf("record = %+v found=%v", record, found)
	}
	if record.RunID != "" {
		t.Fatalf("RunID = %q, esperado vazio para task divergente", record.RunID)
	}
}

func TestCollectSkipsOpenPullRequest(t *testing.T) {
	run, store := newTestRunner(t)
	task := testTask("1")
	task.Source = "github"
	task.ClaimKey = "github:1"
	saveTestRun(t, run, &pipeline.RunState{
		ID:     "run-10",
		Source: "github",
		Task:   source.Task{Source: "github", ExternalID: "1"},
		Branch: "aiw/run-10",
	})
	src := fakePRSource{
		task: task,
		prs:  []source.PullRequest{{ExternalID: "10", URL: "https://github.com/o/r/pull/10", Branch: "aiw/run-10", TaskID: "1"}},
	}
	candidates, skips, err := run.Collect(context.Background(), src, source.Filter{}, "/tmp", false, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(candidates) != 0 || len(skips) != 1 || skips[0].Status != "pr_open" {
		t.Fatalf("candidates=%+v skips=%+v", candidates, skips)
	}
	record, found := store.Get("github", "1")
	if !found || record.Status != "pr_open" || record.RunID != "run-10" {
		t.Fatalf("record = %+v found=%v", record, found)
	}
}

func TestCollectAssociatesRunOnlyForPersistedBranch(t *testing.T) {
	t.Run("branch humana sem run", func(t *testing.T) {
		runner, store := newTestRunner(t)
		task := testTask("1")
		task.Source = "github"
		task.ClaimKey = "github:1"
		src := fakePRSource{
			task: task,
			prs:  []source.PullRequest{{ExternalID: "11", URL: "https://github.com/o/r/pull/11", Branch: "feature/foo", TaskID: "1"}},
		}
		if _, _, err := runner.Collect(context.Background(), src, source.Filter{}, "/tmp", false, 0); err != nil {
			t.Fatal(err)
		}
		record, found := store.Get("github", "1")
		if !found || record.Status != "pr_open" || record.RunID != "" {
			t.Fatalf("record = %+v found=%v", record, found)
		}
	})

	t.Run("run com branch divergente", func(t *testing.T) {
		runner, store := newTestRunner(t)
		task := testTask("2")
		task.Source = "github"
		task.ClaimKey = "github:2"
		saveTestRun(t, runner, &pipeline.RunState{
			ID:     "foo",
			Source: "github",
			Task:   source.Task{Source: "github", ExternalID: "2"},
			Branch: "aiw/foo",
		})
		src := fakePRSource{
			task: task,
			prs:  []source.PullRequest{{ExternalID: "12", URL: "https://github.com/o/r/pull/12", Branch: "feature/foo", TaskID: "2"}},
		}
		if _, _, err := runner.Collect(context.Background(), src, source.Filter{}, "/tmp", false, 0); err != nil {
			t.Fatal(err)
		}
		record, found := store.Get("github", "2")
		if !found || record.RunID != "" {
			t.Fatalf("record = %+v found=%v", record, found)
		}
	})

	t.Run("branch tipada com run correspondente", func(t *testing.T) {
		runner, store := newTestRunner(t)
		task := testTask("3")
		task.Source = "github"
		task.ClaimKey = "github:3"
		saveTestRun(t, runner, &pipeline.RunState{
			ID:     "foo",
			Source: "github",
			Task:   source.Task{Source: "github", ExternalID: "3"},
			Branch: "fix/foo",
		})
		src := fakePRSource{
			task: task,
			prs:  []source.PullRequest{{ExternalID: "13", URL: "https://github.com/o/r/pull/13", Branch: "fix/foo"}},
		}
		if _, _, err := runner.Collect(context.Background(), src, source.Filter{}, "/tmp", false, 0); err != nil {
			t.Fatal(err)
		}
		record, found := store.Get("github", "3")
		if !found || record.Status != "pr_open" || record.RunID != "foo" {
			t.Fatalf("record = %+v found=%v", record, found)
		}
	})
}

type fakeDependencySource struct {
	tasks []*source.Task
}

func (f fakeDependencySource) Name() string      { return "folder" }
func (f fakeDependencySource) Caps() source.Caps { return source.Caps{Dependencies: true} }
func (f fakeDependencySource) List(context.Context, source.Filter) ([]source.Ref, error) {
	refs := make([]source.Ref, 0, len(f.tasks))
	for _, task := range f.tasks {
		refs = append(refs, source.Ref{Source: "folder", ID: task.ExternalID})
	}
	return refs, nil
}
func (f fakeDependencySource) Fetch(_ context.Context, ref source.Ref) (*source.Task, error) {
	for _, task := range f.tasks {
		if task.ExternalID == ref.ID {
			return task, nil
		}
	}
	return nil, nil
}

func TestCollectBlocksAndUnblocksDependencies(t *testing.T) {
	run, store := newTestRunner(t)
	first := testTask("1")
	first.DependsOn = []string{"2"}
	second := testTask("2")
	src := fakeDependencySource{tasks: []*source.Task{first, second}}

	candidates, skips, err := run.Collect(context.Background(), src, source.Filter{}, "/tmp", false, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(candidates) != 1 || candidates[0].Task.ExternalID != "2" {
		t.Fatalf("candidates = %+v", candidates)
	}
	if len(skips) != 1 || skips[0].Status != "blocked" || len(skips[0].BlockedBy) != 1 || skips[0].BlockedBy[0] != "2" {
		t.Fatalf("skips = %+v", skips)
	}
	record, found := store.Get("folder", "1")
	if !found || record.Status != "blocked" || record.BlockedReason == "" || record.Title != first.Title {
		t.Fatalf("record = %+v found=%v", record, found)
	}
	if len(record.DependsOn) != 1 || record.DependsOn[0] != "2" {
		t.Fatalf("record depends_on = %v", record.DependsOn)
	}
	time.Sleep(2 * time.Millisecond)
	if _, _, err := run.Collect(context.Background(), src, source.Filter{}, "/tmp", false, 0); err != nil {
		t.Fatal(err)
	}
	again, found := store.Get("folder", "1")
	if !found || !again.UpdatedAt.Equal(record.UpdatedAt) {
		t.Fatalf("bloqueio idêntico atualizou timestamp: antes=%s depois=%s", record.UpdatedAt, again.UpdatedAt)
	}

	if err := store.Put(state.TaskRecord{Source: "folder", ID: "2", Status: "succeeded", ContentHash: second.ContentHash}); err != nil {
		t.Fatal(err)
	}
	candidates, skips, err = run.Collect(context.Background(), src, source.Filter{}, "/tmp", false, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(candidates) != 1 || candidates[0].Task.ExternalID != "1" {
		t.Fatalf("candidates após unblock = %+v", candidates)
	}
	if len(skips) != 1 || skips[0].TaskID != "2" || skips[0].Status != "skipped" {
		t.Fatalf("skips após unblock = %+v", skips)
	}
	record, _ = store.Get("folder", "1")
	if record.Status != "todo" || len(record.BlockedBy) != 0 {
		t.Fatalf("bloqueio não foi limpo: %+v", record)
	}
}

func TestCollectForceDoesNotBypassDependencies(t *testing.T) {
	run, _ := newTestRunner(t)
	first := testTask("1")
	first.DependsOn = []string{"2"}
	second := testTask("2")
	src := fakeDependencySource{tasks: []*source.Task{first, second}}
	candidates, skips, err := run.Collect(context.Background(), src, source.Filter{}, "/tmp", true, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(candidates) != 1 || candidates[0].Task.ExternalID != "2" {
		t.Fatalf("candidates = %+v", candidates)
	}
	if len(skips) != 1 || skips[0].Status != "blocked" {
		t.Fatalf("force ignorou dependência: %+v", skips)
	}
}

type fakeAuthorizerSource struct {
	tasks    []*source.Task
	enabled  bool
	decision source.CollectionDecision
	err      error
	calls    int
}

func (f *fakeAuthorizerSource) Name() string      { return "folder" }
func (f *fakeAuthorizerSource) Caps() source.Caps { return source.Caps{} }
func (f *fakeAuthorizerSource) List(context.Context, source.Filter) ([]source.Ref, error) {
	refs := make([]source.Ref, 0, len(f.tasks))
	for _, task := range f.tasks {
		refs = append(refs, source.Ref{Source: "folder", ID: task.ExternalID})
	}
	return refs, nil
}
func (f *fakeAuthorizerSource) Fetch(_ context.Context, ref source.Ref) (*source.Task, error) {
	for _, task := range f.tasks {
		if task.ExternalID == ref.ID {
			return task, nil
		}
	}
	return nil, nil
}
func (f *fakeAuthorizerSource) CollectionPolicyEnabled() bool { return f.enabled }
func (f *fakeAuthorizerSource) Authorize(_ context.Context, task *source.Task) (source.CollectionDecision, error) {
	f.calls++
	return f.decision, f.err
}

func authorizerTask(id string) *source.Task {
	task := testTask(id)
	task.Author = "externo"
	return task
}

func TestCollectNeedsApproval(t *testing.T) {
	run, store := newTestRunner(t)
	task := authorizerTask("1")
	src := &fakeAuthorizerSource{tasks: []*source.Task{task}, enabled: true, decision: source.CollectionDecision{Level: "others", Decision: "manual", Permission: "none", Reason: "exige aprovação"}}
	candidates, skips, err := run.Collect(context.Background(), src, source.Filter{}, "/tmp", false, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(candidates) != 0 || len(skips) != 1 || skips[0].Status != "needs_approval" || skips[0].Reason != "exige aprovação" {
		t.Fatalf("candidates=%+v skips=%+v", candidates, skips)
	}
	record, found := store.Get("folder", "1")
	if !found || record.Status != "needs_approval" || record.Author != "externo" || record.ApprovalReason != "exige aprovação" || record.RunID != "" {
		t.Fatalf("record = %+v found=%v", record, found)
	}
}

func TestCollectDeniedOverwritesNeedsApproval(t *testing.T) {
	run, store := newTestRunner(t)
	task := authorizerTask("1")
	src := &fakeAuthorizerSource{tasks: []*source.Task{task}, enabled: true, decision: source.CollectionDecision{Level: "others", Decision: "manual", Reason: "manual"}}
	if _, _, err := run.Collect(context.Background(), src, source.Filter{}, "/tmp", false, 0); err != nil {
		t.Fatal(err)
	}
	src.decision = source.CollectionDecision{Level: "others", Decision: "deny", Reason: "negado"}
	candidates, skips, err := run.Collect(context.Background(), src, source.Filter{}, "/tmp", false, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(candidates) != 0 || len(skips) != 1 || skips[0].Status != "denied" {
		t.Fatalf("candidates=%+v skips=%+v", candidates, skips)
	}
	record, found := store.Get("folder", "1")
	if !found || record.Status != "denied" || record.ApprovalReason != "negado" {
		t.Fatalf("record = %+v found=%v", record, found)
	}
}

func TestCollectAutoDecisionCreatesCandidate(t *testing.T) {
	run, _ := newTestRunner(t)
	src := &fakeAuthorizerSource{tasks: []*source.Task{authorizerTask("1")}, enabled: true, decision: source.CollectionDecision{Level: "others", Decision: "auto", Reason: "liberado"}}
	candidates, skips, err := run.Collect(context.Background(), src, source.Filter{}, "/tmp", false, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(candidates) != 1 || len(skips) != 0 {
		t.Fatalf("candidates=%+v skips=%+v", candidates, skips)
	}
}

func TestCollectPolicyDisabledDoesNotCallAuthorizer(t *testing.T) {
	run, _ := newTestRunner(t)
	src := &fakeAuthorizerSource{tasks: []*source.Task{authorizerTask("1")}, enabled: false, decision: source.CollectionDecision{Decision: "manual"}}
	candidates, _, err := run.Collect(context.Background(), src, source.Filter{}, "/tmp", false, 0)
	if err != nil {
		t.Fatal(err)
	}
	if src.calls != 0 || len(candidates) != 1 {
		t.Fatalf("calls=%d candidates=%+v", src.calls, candidates)
	}
}

func TestCollectPolicyRespectsCheck(t *testing.T) {
	run, store := newTestRunner(t)
	task := authorizerTask("1")
	if err := store.Put(state.TaskRecord{Source: "folder", ID: "1", Status: "succeeded", RunID: "run-1", ContentHash: task.ContentHash}); err != nil {
		t.Fatal(err)
	}
	src := &fakeAuthorizerSource{tasks: []*source.Task{task}, enabled: true, decision: source.CollectionDecision{Decision: "manual", Reason: "manual"}}
	candidates, skips, err := run.Collect(context.Background(), src, source.Filter{}, "/tmp", false, 0)
	if err != nil {
		t.Fatal(err)
	}
	if src.calls != 0 || len(candidates) != 0 || len(skips) != 1 || skips[0].Status != "skipped" {
		t.Fatalf("calls=%d candidates=%+v skips=%+v", src.calls, candidates, skips)
	}
	record, _ := store.Get("folder", "1")
	if record.Status != "succeeded" {
		t.Fatalf("política regrediu estado terminal: %+v", record)
	}
}

func TestCollectForceStillAppliesPolicy(t *testing.T) {
	run, _ := newTestRunner(t)
	src := &fakeAuthorizerSource{tasks: []*source.Task{authorizerTask("1")}, enabled: true, decision: source.CollectionDecision{Decision: "manual", Reason: "manual"}}
	candidates, skips, err := run.Collect(context.Background(), src, source.Filter{}, "/tmp", true, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(candidates) != 0 || len(skips) != 1 || skips[0].Status != "needs_approval" {
		t.Fatalf("force ignorou a política: candidates=%+v skips=%+v", candidates, skips)
	}
}

func TestCollectEmptyDecisionFailsClosed(t *testing.T) {
	run, store := newTestRunner(t)
	src := &fakeAuthorizerSource{tasks: []*source.Task{authorizerTask("1")}, enabled: true, err: context.DeadlineExceeded}
	candidates, skips, err := run.Collect(context.Background(), src, source.Filter{}, "/tmp", false, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(candidates) != 0 || len(skips) != 1 || skips[0].Status != "needs_approval" {
		t.Fatalf("candidates=%+v skips=%+v", candidates, skips)
	}
	record, _ := store.Get("folder", "1")
	if record.Status != "needs_approval" || record.ApprovalReason == "" {
		t.Fatalf("record = %+v", record)
	}
}

func TestCheckWaitingNetwork(t *testing.T) {
	run, store := newTestRunner(t)
	task := testTask("001")
	if err := store.Put(state.TaskRecord{Source: "folder", ID: "001", Status: "waiting_network", RunID: "run-1", ContentHash: task.ContentHash}); err != nil {
		t.Fatal(err)
	}
	outcome, skip := run.Check(task, false)
	if !skip {
		t.Fatal("waiting_network deveria impedir nova coleta")
	}
	if outcome.Status != "waiting_network" || outcome.RunID != "run-1" {
		t.Fatalf("outcome = %+v", outcome)
	}
	if outcome.Reason == "" {
		t.Fatal("esperava motivo")
	}
}

func TestCollectUsesCodebasePath(t *testing.T) {
	run, _ := newTestRunner(t)
	root := t.TempDir()
	run.cfg.Root = root
	run.cfg.Codebase.Path = "./codebase"
	run.cfg.Workspace.RepoMap = map[string]string{"app": "./mapped"}
	task := testTask("1")
	task.RepoHint = "./hint"
	task.Labels = []string{"repo:app"}
	src := fakeDependencySource{tasks: []*source.Task{task}}

	candidates, skips, err := run.Collect(context.Background(), src, source.Filter{}, "", false, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(skips) != 0 || len(candidates) != 1 {
		t.Fatalf("candidates=%+v skips=%+v", candidates, skips)
	}
	if want := filepath.Join(root, "codebase"); candidates[0].Repo != want {
		t.Fatalf("Repo = %q, esperado %q", candidates[0].Repo, want)
	}

	candidates, _, err = run.Collect(context.Background(), src, source.Filter{}, "override", false, 0)
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(root, "override"); candidates[0].Repo != want {
		t.Fatalf("Repo com override = %q, esperado %q", candidates[0].Repo, want)
	}
}

type writebackSource struct {
	canceled  int
	pending   int
	failed    int
	failedErr error
}

func (f *writebackSource) Name() string      { return "fake" }
func (f *writebackSource) Caps() source.Caps { return source.Caps{} }
func (f *writebackSource) List(context.Context, source.Filter) ([]source.Ref, error) {
	return nil, nil
}
func (f *writebackSource) Fetch(context.Context, source.Ref) (*source.Task, error) {
	return nil, nil
}
func (f *writebackSource) MarkRunning(context.Context, source.Ref, string) error { return nil }
func (f *writebackSource) MarkDone(context.Context, source.Ref, source.RunResult) error {
	return nil
}
func (f *writebackSource) MarkFailed(_ context.Context, _ source.Ref, runErr error) error {
	f.failed++
	f.failedErr = runErr
	return nil
}
func (f *writebackSource) MarkPending(context.Context, source.Ref) error {
	f.pending++
	return nil
}
func (f *writebackSource) MarkCanceled(context.Context, source.Ref) error {
	f.canceled++
	return nil
}

type pendingOnlySource struct {
	pending int
}

func (f *pendingOnlySource) Name() string      { return "fake" }
func (f *pendingOnlySource) Caps() source.Caps { return source.Caps{} }
func (f *pendingOnlySource) List(context.Context, source.Filter) ([]source.Ref, error) {
	return nil, nil
}
func (f *pendingOnlySource) Fetch(context.Context, source.Ref) (*source.Task, error) {
	return nil, nil
}
func (f *pendingOnlySource) MarkPending(context.Context, source.Ref) error {
	f.pending++
	return nil
}

func newWriteBackRunner(t *testing.T) *Runner {
	t.Helper()
	cfg := &config.Config{Root: t.TempDir()}
	return New(cfg, nil, pipeline.New(cfg))
}

func TestApplyWriteBackCanceledUsesCanceledWriter(t *testing.T) {
	run := newWriteBackRunner(t)
	src := &writebackSource{}
	run.applyWriteBack(context.Background(), src, source.Ref{ID: "1"}, "1", "canceled", false, nil)
	if src.canceled != 1 || src.pending != 0 {
		t.Fatalf("canceled=%d pending=%d", src.canceled, src.pending)
	}
}

func TestApplyWriteBackNeedsInputUsesPending(t *testing.T) {
	run := newWriteBackRunner(t)
	src := &writebackSource{}
	run.applyWriteBack(context.Background(), src, source.Ref{ID: "1"}, "1", "needs_input", false, nil)
	if src.pending != 1 || src.canceled != 0 {
		t.Fatalf("canceled=%d pending=%d", src.canceled, src.pending)
	}
}

func TestApplyWriteBackCanceledFallsBackToPending(t *testing.T) {
	run := newWriteBackRunner(t)
	src := &pendingOnlySource{}
	run.applyWriteBack(context.Background(), src, source.Ref{ID: "1"}, "1", "canceled", false, nil)
	if src.pending != 1 {
		t.Fatalf("pending=%d", src.pending)
	}
}

func TestApplyWriteBackFailedSkipsWhenResultExists(t *testing.T) {
	run := newWriteBackRunner(t)
	src := &writebackSource{}
	run.applyWriteBack(context.Background(), src, source.Ref{ID: "1"}, "1", "failed", true, context.DeadlineExceeded)
	if src.failed != 0 {
		t.Fatalf("failed=%d, esperado 0", src.failed)
	}
}

func TestApplyWriteBackFailedMarksSource(t *testing.T) {
	run := newWriteBackRunner(t)
	src := &writebackSource{}
	wantErr := context.DeadlineExceeded
	run.applyWriteBack(context.Background(), src, source.Ref{ID: "1"}, "1", "failed", false, wantErr)
	if src.failed != 1 || !errors.Is(src.failedErr, wantErr) {
		t.Fatalf("failed=%d err=%v", src.failed, src.failedErr)
	}
}
