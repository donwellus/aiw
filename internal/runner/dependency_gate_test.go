package runner

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/pipeline"
	"github.com/donwellus/aiw/internal/source"
	"github.com/donwellus/aiw/internal/state"
)

type gateFakeSource struct {
	name       string
	tasks      map[string]*source.Task
	locations  map[string]source.DependencyLocation
	locateErrs map[string]error
	fetchErrs  map[string]error
	fetchCalls []string
}

func (f *gateFakeSource) Name() string      { return f.name }
func (f *gateFakeSource) Caps() source.Caps { return source.Caps{Dependencies: true} }
func (f *gateFakeSource) List(context.Context, source.Filter) ([]source.Ref, error) {
	refs := make([]source.Ref, 0, len(f.tasks))
	for id := range f.tasks {
		refs = append(refs, source.Ref{Source: f.name, ID: id})
	}
	return refs, nil
}
func (f *gateFakeSource) Fetch(_ context.Context, ref source.Ref) (*source.Task, error) {
	f.fetchCalls = append(f.fetchCalls, ref.ID)
	if err := f.fetchErrs[ref.ID]; err != nil {
		return nil, err
	}
	task := f.tasks[ref.ID]
	if task == nil {
		return nil, nil
	}
	copied := *task
	return &copied, nil
}
func (f *gateFakeSource) LocateDependency(_ context.Context, id string) (source.DependencyLocation, error) {
	if err := f.locateErrs[id]; err != nil {
		return source.DependencyLocation{}, err
	}
	if location, ok := f.locations[id]; ok {
		return location, nil
	}
	return source.DependencyLocation{Exists: true, Location: "open"}, nil
}

func newGateFixture(t *testing.T, mode string) (*config.Config, *state.Store, string) {
	t.Helper()
	root := t.TempDir()
	repo := filepath.Join(root, "repo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{
		Root:     root,
		Defaults: config.Defaults{ClaimTTL: config.Duration(time.Hour)},
		Codebase: config.CodebaseConfig{Path: repo},
	}
	cfg.Dependencies.StartAfter = mode
	store, err := state.Open(cfg.StateDir())
	if err != nil {
		t.Fatal(err)
	}
	return cfg, store, repo
}

func gateRun(repo string, task *source.Task) *pipeline.RunState {
	return &pipeline.RunState{
		ID:       "run-" + task.ExternalID,
		Task:     *task,
		Source:   task.Source,
		Ref:      source.Ref{Source: task.Source, ID: task.ExternalID},
		Repo:     repo,
		Status:   "paused",
		Stage:    "implement",
		Branch:   "aiw/run-" + task.ExternalID,
		Worktree: "/tmp/worktree",
	}
}

func TestEvaluateDependenciesBlocksPendingAndPreservesScope(t *testing.T) {
	cfg, store, repo := newGateFixture(t, "done")
	task := &source.Task{Source: "folder", ExternalID: "205", Title: "Filha", DependsOn: []string{"227"}}
	src := &gateFakeSource{
		name:  "folder",
		tasks: map[string]*source.Task{"205": task, "227": {Source: "folder", ExternalID: "227", Title: "Mãe"}},
	}
	opened := ""
	run := gateRun(repo, task)
	gate := evaluateDependencies(context.Background(), cfg, store, run, func(_ *config.Config, name string) (source.Source, error) {
		opened = name
		return src, nil
	})
	if opened != "folder" {
		t.Fatalf("fonte aberta = %q", opened)
	}
	if !gate.Blocked || len(gate.BlockedBy) != 1 || gate.BlockedBy[0] != "227" || gate.Reason == "" || gate.Stack != nil {
		t.Fatalf("gate = %+v", gate)
	}
	if len(gate.DependsOn) != 1 || gate.DependsOn[0] != "227" {
		t.Fatalf("depends_on = %v", gate.DependsOn)
	}
}

func TestEvaluateDependenciesReadFailureFallbackRule(t *testing.T) {
	ctx := context.Background()
	cfg, store, repo := newGateFixture(t, "done")

	t.Run("open failure sem fallback nao bloqueia", func(t *testing.T) {
		task := &source.Task{Source: "folder", ExternalID: "1"}
		run := gateRun(repo, task)
		gate := evaluateDependencies(ctx, cfg, store, run, func(*config.Config, string) (source.Source, error) {
			return nil, errors.New("fonte indisponível")
		})
		if gate.Blocked || gate.BlockedBy != nil || gate.Reason != "" || len(gate.DependsOn) != 0 || gate.Stack != nil {
			t.Fatalf("gate = %+v", gate)
		}
	})

	t.Run("open failure com TaskRecord fallback bloqueia", func(t *testing.T) {
		task := &source.Task{Source: "folder", ExternalID: "2"}
		run := gateRun(repo, task)
		if err := store.Put(state.TaskRecord{Source: "folder", ID: "2", Status: "paused", RunID: run.ID, DependsOn: []string{"9"}}); err != nil {
			t.Fatal(err)
		}
		gate := evaluateDependencies(ctx, cfg, store, run, func(*config.Config, string) (source.Source, error) {
			return nil, errors.New("fonte indisponível")
		})
		if !gate.Blocked || len(gate.BlockedBy) != 1 || gate.BlockedBy[0] != "9" {
			t.Fatalf("gate = %+v", gate)
		}
		if !strings.Contains(gate.Reason, "falha ao ler dependências atuais") {
			t.Fatalf("reason = %q", gate.Reason)
		}
	})

	t.Run("fetch nil nil com fallback vazio nao bloqueia", func(t *testing.T) {
		task := &source.Task{Source: "folder", ExternalID: "3"}
		src := &gateFakeSource{name: "folder"}
		gate := evaluateDependencies(ctx, cfg, store, gateRun(repo, task), func(*config.Config, string) (source.Source, error) {
			return src, nil
		})
		if gate.Blocked {
			t.Fatalf("gate = %+v", gate)
		}
	})

	t.Run("fetch nil nil com fallback do run bloqueia", func(t *testing.T) {
		task := &source.Task{Source: "folder", ExternalID: "4", DependsOn: []string{"10"}}
		src := &gateFakeSource{name: "folder"}
		gate := evaluateDependencies(ctx, cfg, store, gateRun(repo, task), func(*config.Config, string) (source.Source, error) {
			return src, nil
		})
		if !gate.Blocked || len(gate.BlockedBy) != 1 || gate.BlockedBy[0] != "10" {
			t.Fatalf("gate = %+v", gate)
		}
		if !strings.Contains(gate.Reason, "falha ao ler dependências atuais") || !strings.Contains(gate.Reason, "tarefa não retornada pela fonte") {
			t.Fatalf("reason = %q", gate.Reason)
		}
	})
}

func TestEvaluateDependenciesEdgeCases(t *testing.T) {
	ctx := context.Background()
	cfg, store, repo := newGateFixture(t, "done")

	t.Run("done via locate nao bloqueia", func(t *testing.T) {
		task := &source.Task{Source: "folder", ExternalID: "1", DependsOn: []string{"2"}}
		src := &gateFakeSource{
			name:      "folder",
			tasks:     map[string]*source.Task{"1": task, "2": {Source: "folder", ExternalID: "2", DependsOn: []string{"1"}}},
			locations: map[string]source.DependencyLocation{"2": {Exists: true, Location: "done"}},
		}
		gate := evaluateDependencies(ctx, cfg, store, gateRun(repo, task), func(*config.Config, string) (source.Source, error) {
			return src, nil
		})
		if gate.Blocked {
			t.Fatalf("gate = %+v", gate)
		}
	})

	t.Run("auto dependencia bloqueia", func(t *testing.T) {
		task := &source.Task{Source: "folder", ExternalID: "1", DependsOn: []string{"1"}}
		src := &gateFakeSource{name: "folder", tasks: map[string]*source.Task{"1": task}}
		gate := evaluateDependencies(ctx, cfg, store, gateRun(repo, task), func(*config.Config, string) (source.Source, error) {
			return src, nil
		})
		if !gate.Blocked || !strings.Contains(gate.Reason, "auto-dependência") {
			t.Fatalf("gate = %+v", gate)
		}
	})

	t.Run("ciclo de dois nos bloqueia", func(t *testing.T) {
		task := &source.Task{Source: "folder", ExternalID: "1", DependsOn: []string{"2"}}
		src := &gateFakeSource{
			name: "folder",
			tasks: map[string]*source.Task{
				"1": task,
				"2": {Source: "folder", ExternalID: "2", DependsOn: []string{"1"}},
			},
		}
		gate := evaluateDependencies(ctx, cfg, store, gateRun(repo, task), func(*config.Config, string) (source.Source, error) {
			return src, nil
		})
		if !gate.Blocked || !strings.Contains(gate.Reason, "ciclo") {
			t.Fatalf("gate = %+v", gate)
		}
	})

	t.Run("dependencia ausente bloqueia", func(t *testing.T) {
		task := &source.Task{Source: "folder", ExternalID: "1", DependsOn: []string{"X"}}
		src := &gateFakeSource{
			name:      "folder",
			tasks:     map[string]*source.Task{"1": task},
			locations: map[string]source.DependencyLocation{"X": {Exists: false}},
		}
		gate := evaluateDependencies(ctx, cfg, store, gateRun(repo, task), func(*config.Config, string) (source.Source, error) {
			return src, nil
		})
		if !gate.Blocked || !strings.Contains(gate.Reason, "não encontrada") {
			t.Fatalf("gate = %+v", gate)
		}
	})

	t.Run("falha de locate bloqueia", func(t *testing.T) {
		task := &source.Task{Source: "folder", ExternalID: "1", DependsOn: []string{"X"}}
		src := &gateFakeSource{
			name:       "folder",
			tasks:      map[string]*source.Task{"1": task},
			locateErrs: map[string]error{"X": errors.New("gh fora")},
		}
		gate := evaluateDependencies(ctx, cfg, store, gateRun(repo, task), func(*config.Config, string) (source.Source, error) {
			return src, nil
		})
		if !gate.Blocked || !strings.Contains(gate.Reason, "falha ao verificar #X") {
			t.Fatalf("gate = %+v", gate)
		}
	})
}

func TestEvaluateDependenciesStackModes(t *testing.T) {
	installCollectFakeGH(t, `{"state":"OPEN","mergeable":"MERGEABLE","headRefName":"aiw/head-a","reviewDecision":"APPROVED"}`)
	for _, mode := range []string{"pr_open", "pr_approved"} {
		t.Run(mode, func(t *testing.T) {
			cfg, store, repo := newGateFixture(t, mode)
			parent := &source.Task{Source: "folder", ExternalID: "A", Title: "Pai", ClaimKey: "folder:A"}
			if err := pipeline.SaveRun(cfg, &pipeline.RunState{
				ID:               "run-a",
				Task:             *parent,
				Source:           "folder",
				Ref:              source.Ref{Source: "folder", ID: "A", ClaimKey: "folder:A"},
				Repo:             repo,
				Branch:           "aiw/a",
				PRURL:            "https://github.com/owner/repo/pull/A",
				Status:           "paused",
				Stage:            "deliver",
				CodebaseProvider: "github",
			}); err != nil {
				t.Fatal(err)
			}
			if err := store.Put(state.TaskRecord{Key: "folder:A", Source: "folder", ID: "A", Status: "paused", RunID: "run-a"}); err != nil {
				t.Fatal(err)
			}
			child := &source.Task{Source: "folder", ExternalID: "B", DependsOn: []string{"A"}}
			src := &gateFakeSource{
				name:  "folder",
				tasks: map[string]*source.Task{"A": parent, "B": child},
			}
			gate := evaluateDependencies(context.Background(), cfg, store, gateRun(repo, child), func(*config.Config, string) (source.Source, error) {
				return src, nil
			})
			if gate.Blocked || gate.Stack == nil || gate.Stack.ParentTaskID != "A" || gate.Stack.ParentBranch != "aiw/head-a" {
				t.Fatalf("gate = %+v", gate)
			}
			if len(gate.DependsOn) != 1 || gate.DependsOn[0] != "A" {
				t.Fatalf("depends_on = %v", gate.DependsOn)
			}
		})
	}
}

func TestRunnerResumeBlockedDoesNotTouchRun(t *testing.T) {
	ctx := context.Background()
	cfg, store, repo := newGateFixture(t, "done")
	task := &source.Task{Source: "folder", ExternalID: "205", Title: "Filha", DependsOn: []string{"227"}}
	src := &gateFakeSource{
		name:  "folder",
		tasks: map[string]*source.Task{"205": task, "227": {Source: "folder", ExternalID: "227", Title: "Mãe"}},
	}
	run := gateRun(repo, task)
	run.StackParent = &pipeline.StackParentState{TaskID: "A", RunID: "run-a"}
	run.Delivery = &pipeline.DeliveryState{Status: "manual_review"}
	if err := pipeline.SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	runDir := filepath.Join(cfg.RunsDir(), run.ID)
	pauseMarker := filepath.Join(runDir, pipeline.PauseMarker)
	if err := os.WriteFile(pauseMarker, []byte("paused\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(filepath.Join(runDir, "run.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Put(state.TaskRecord{
		Source: "folder", ID: "205", Title: "Filha", Status: "paused", RunID: run.ID, DependsOn: []string{"227"},
	}); err != nil {
		t.Fatal(err)
	}
	r := &Runner{
		cfg:   cfg,
		store: store,
		openSource: func(*config.Config, string) (source.Source, error) {
			return src, nil
		},
	}
	outcome, err := r.Resume(ctx, run.ID, pipeline.Options{})
	if err != nil {
		t.Fatalf("Resume: %v", err)
	}
	if outcome.Status != "blocked" || outcome.RunID != run.ID || outcome.Err != nil {
		t.Fatalf("outcome = %+v", outcome)
	}
	if len(outcome.BlockedBy) != 1 || outcome.BlockedBy[0] != "227" || outcome.Reason == "" {
		t.Fatalf("outcome = %+v", outcome)
	}
	after, err := os.ReadFile(filepath.Join(runDir, "run.json"))
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Fatalf("run.json alterado:\nantes:\n%s\ndepois:\n%s", before, after)
	}
	if _, err := os.Stat(pauseMarker); err != nil {
		t.Fatalf("PauseMarker removido: %v", err)
	}
	if _, active := store.FindClaimByRunID(run.ID); active {
		t.Fatal("claim adquirido para run bloqueada")
	}
	record, found := store.Get("folder", "205")
	if !found || record.Status != "paused" || record.RunID != run.ID {
		t.Fatalf("record = %+v found=%v", record, found)
	}
	if len(record.BlockedBy) != 1 || record.BlockedBy[0] != "227" || record.BlockedReason != outcome.Reason {
		t.Fatalf("record = %+v", record)
	}
	events := readEventLines(t, cfg, run.ID)
	if len(events) != 1 || events[0]["name"] != "resume.blocked" {
		t.Fatalf("events = %+v", events)
	}
	if events[0]["run_id"] != run.ID || events[0]["stage"] != "implement" || events[0]["reason"] != outcome.Reason {
		t.Fatalf("evento = %+v", events[0])
	}
	// Rechamada idempotente não duplica evento.
	if _, err := r.Resume(ctx, run.ID, pipeline.Options{}); err != nil {
		t.Fatal(err)
	}
	if events := readEventLines(t, cfg, run.ID); len(events) != 1 {
		t.Fatalf("eventos duplicados: %+v", events)
	}
}

func TestResumeBlockedEventIdempotencySequence(t *testing.T) {
	cfg, store, repo := newGateFixture(t, "done")
	task := &source.Task{Source: "folder", ExternalID: "1", Title: "Tarefa"}
	run := gateRun(repo, task)
	if err := pipeline.SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	record := func(blockers ...string) Outcome {
		gate := DependencyGate{Blocked: true, BlockedBy: blockers, DependsOn: blockers, Reason: "pendente"}
		return RecordBlockedResume(cfg, store, run, gate)
	}
	record("A")
	record("A")
	record("A", "B")
	record("A")
	if events := readEventLines(t, cfg, run.ID); len(events) != 3 {
		t.Fatalf("esperava A, B, A: %+v", events)
	}
	readBlockers := func(event map[string]any) string {
		raw, _ := event["blocked_by"].([]any)
		parts := make([]string, 0, len(raw))
		for _, value := range raw {
			parts = append(parts, value.(string))
		}
		return strings.Join(parts, ",")
	}
	events := readEventLines(t, cfg, run.ID)
	if readBlockers(events[0]) != "A" || readBlockers(events[1]) != "A,B" || readBlockers(events[2]) != "A" {
		t.Fatalf("eventos = %+v", events)
	}
	pipeline.AppendRunEvent(cfg, run.ID, "run.resume", nil)
	record("A")
	events = readEventLines(t, cfg, run.ID)
	if len(events) != 5 || events[4]["name"] != "resume.blocked" {
		t.Fatalf("após run.resume: %+v", events)
	}
}

func readEventLines(t *testing.T, cfg *config.Config, runID string) []map[string]any {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(cfg.RunsDir(), runID, "events.jsonl"))
	if err != nil {
		return nil
	}
	result := make([]map[string]any, 0)
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var event map[string]any
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			t.Fatal(err)
		}
		result = append(result, event)
	}
	return result
}

func TestEvaluateDependenciesHeldField(t *testing.T) {
	ctx := context.Background()
	cfg, store, repo := newGateFixture(t, "done")

	t.Run("sem hold e sem dependencia", func(t *testing.T) {
		task := &source.Task{Source: "folder", ExternalID: "1"}
		src := &gateFakeSource{name: "folder", tasks: map[string]*source.Task{"1": task}}
		gate := evaluateDependencies(ctx, cfg, store, gateRun(repo, task), func(*config.Config, string) (source.Source, error) {
			return src, nil
		})
		if gate.Blocked || gate.Held {
			t.Fatalf("gate = %+v", gate)
		}
	})

	t.Run("com hold e sem dependencia", func(t *testing.T) {
		task := &source.Task{Source: "folder", ExternalID: "1", Labels: []string{source.HoldLabel}}
		src := &gateFakeSource{name: "folder", tasks: map[string]*source.Task{"1": task}}
		gate := evaluateDependencies(ctx, cfg, store, gateRun(repo, task), func(*config.Config, string) (source.Source, error) {
			return src, nil
		})
		if gate.Blocked || !gate.Held {
			t.Fatalf("gate = %+v", gate)
		}
	})

	t.Run("com hold e dependencia pendente", func(t *testing.T) {
		task := &source.Task{Source: "folder", ExternalID: "1", DependsOn: []string{"2"}, Labels: []string{source.HoldLabel}}
		src := &gateFakeSource{name: "folder", tasks: map[string]*source.Task{"1": task}}
		gate := evaluateDependencies(ctx, cfg, store, gateRun(repo, task), func(*config.Config, string) (source.Source, error) {
			return src, nil
		})
		if !gate.Blocked || !gate.Held {
			t.Fatalf("gate = %+v", gate)
		}
	})
}

func TestCollectPreservesPausedBlockedByWithGuard(t *testing.T) {
	run, store := newTestRunner(t)
	first := testTask("1")
	first.DependsOn = []string{"2"}
	second := testTask("2")
	src := fakeDependencySource{tasks: []*source.Task{first, second}}
	if err := store.Put(state.TaskRecord{
		Source: "folder", ID: "1", Title: first.Title, Status: "paused", RunID: "run-1",
		DependsOn: []string{"2"}, BlockedBy: []string{"2"}, BlockedReason: "pendente",
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.Put(state.TaskRecord{Source: "folder", ID: "2", Status: "succeeded", ContentHash: second.ContentHash}); err != nil {
		t.Fatal(err)
	}
	run.SetPausedDependencyGuard(func(state.TaskRecord) bool { return true })

	if _, _, err := run.Collect(context.Background(), src, source.Filter{}, "/tmp", false, 0); err != nil {
		t.Fatal(err)
	}
	record, _ := store.Get("folder", "1")
	if record.Status != "paused" || len(record.DependsOn) != 1 || record.DependsOn[0] != "2" {
		t.Fatalf("record = %+v", record)
	}
	if len(record.BlockedBy) != 1 || record.BlockedBy[0] != "2" || record.BlockedReason != "pendente" {
		t.Fatalf("bloqueio não preservado no sync: %+v", record)
	}

	if _, _, err := run.Collect(context.Background(), src, source.Filter{}, "/tmp", true, 0); err != nil {
		t.Fatal(err)
	}
	record, _ = store.Get("folder", "1")
	if record.Status != "paused" || len(record.BlockedBy) != 1 || record.BlockedBy[0] != "2" || record.BlockedReason != "pendente" {
		t.Fatalf("bloqueio não preservado no force/clearBlocked: %+v", record)
	}

	run.SetPausedDependencyGuard(nil)
	if _, _, err := run.Collect(context.Background(), src, source.Filter{}, "/tmp", false, 0); err != nil {
		t.Fatal(err)
	}
	record, _ = store.Get("folder", "1")
	if len(record.BlockedBy) != 0 || record.BlockedReason != "" {
		t.Fatalf("sem guard deveria limpar bloqueio: %+v", record)
	}
}

func TestResumeUnblockedEventIdempotency(t *testing.T) {
	cfg, _, repo := newGateFixture(t, "done")
	task := &source.Task{Source: "folder", ExternalID: "1", Title: "Tarefa"}
	run := gateRun(repo, task)
	run.Stage = "deliver"
	if err := pipeline.SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	AppendResumeUnblockedEventOnce(cfg, run, []string{"B", "A", "A"}, []string{"B", "A", "A"}, "op-1")
	AppendResumeUnblockedEventOnce(cfg, run, []string{"A", "B"}, []string{"A", "B"}, "op-2")
	AppendResumeUnblockedEventOnce(cfg, run, []string{"A"}, []string{"A"}, "op-3")
	AppendResumeUnblockedEventOnce(cfg, run, []string{"A"}, []string{"A"}, "op-4")
	AppendResumeUnblockedEventOnce(cfg, run, []string{"B", "A"}, []string{"B", "A"}, "op-5")
	events := readEventLines(t, cfg, run.ID)
	if len(events) != 3 {
		t.Fatalf("esperava A+B, A, A+B: %+v", events)
	}
	for _, event := range events {
		if event["name"] != ResumeUnblockedEvent || event["run_id"] != run.ID || event["stage"] != "deliver" {
			t.Fatalf("evento = %+v", event)
		}
	}
	blockedBy, _ := events[0]["blocked_by"].([]any)
	dependsOn, _ := events[0]["depends_on"].([]any)
	if len(blockedBy) != 2 || blockedBy[0] != "A" || blockedBy[1] != "B" || len(dependsOn) != 2 || dependsOn[0] != "A" || dependsOn[1] != "B" {
		t.Fatalf("payload = %+v", events[0])
	}
	if events[0]["operation_id"] != "op-1" {
		t.Fatalf("operation_id = %v", events[0]["operation_id"])
	}
	if blockersOf(t, events[1]) != "A" || blockersOf(t, events[2]) != "A,B" {
		t.Fatalf("sequência inesperada: %+v", events)
	}
	pipeline.AppendRunEvent(cfg, run.ID, "run.resume", nil)
	AppendResumeUnblockedEventOnce(cfg, run, []string{"A"}, []string{"A"}, "op-6")
	events = readEventLines(t, cfg, run.ID)
	if len(events) != 5 || events[4]["name"] != ResumeUnblockedEvent || events[4]["operation_id"] != "op-6" {
		t.Fatalf("após run.resume: %+v", events)
	}
}

func blockersOf(t *testing.T, event map[string]any) string {
	t.Helper()
	raw, _ := event["blocked_by"].([]any)
	parts := make([]string, 0, len(raw))
	for _, value := range raw {
		parts = append(parts, value.(string))
	}
	return strings.Join(parts, ",")
}

func TestCollectUpdatesPausedDependencyState(t *testing.T) {
	run, store := newTestRunner(t)
	first := testTask("1")
	first.DependsOn = []string{"2"}
	second := testTask("2")
	src := fakeDependencySource{tasks: []*source.Task{first, second}}
	if err := store.Put(state.TaskRecord{Source: "folder", ID: "1", Title: first.Title, Status: "paused", RunID: "run-1"}); err != nil {
		t.Fatal(err)
	}
	candidates, skips, err := run.Collect(context.Background(), src, source.Filter{}, "/tmp", false, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(candidates) != 1 || candidates[0].Task.ExternalID != "2" {
		t.Fatalf("candidates = %+v", candidates)
	}
	if len(skips) != 1 || skips[0].TaskID != "1" || skips[0].Status != "paused" || len(skips[0].BlockedBy) != 1 || skips[0].BlockedBy[0] != "2" {
		t.Fatalf("skips = %+v", skips)
	}
	record, _ := store.Get("folder", "1")
	if record.Status != "paused" || record.RunID != "run-1" || len(record.DependsOn) != 1 || len(record.BlockedBy) != 1 || record.BlockedReason == "" {
		t.Fatalf("record = %+v", record)
	}
	timeNow := record.UpdatedAt
	if _, _, err := run.Collect(context.Background(), src, source.Filter{}, "/tmp", false, 0); err != nil {
		t.Fatal(err)
	}
	again, _ := store.Get("folder", "1")
	if !again.UpdatedAt.Equal(timeNow) {
		t.Fatalf("coleta idêntica alterou UpdatedAt")
	}
	if err := store.Put(state.TaskRecord{Source: "folder", ID: "2", Status: "succeeded", ContentHash: second.ContentHash}); err != nil {
		t.Fatal(err)
	}
	_, skips, err = run.Collect(context.Background(), src, source.Filter{}, "/tmp", false, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, skip := range skips {
		if skip.TaskID == "1" && (skip.Status != "paused" || len(skip.BlockedBy) != 0) {
			t.Fatalf("skip após liberar = %+v", skip)
		}
	}
	record, _ = store.Get("folder", "1")
	if record.Status != "paused" || record.RunID != "run-1" || len(record.BlockedBy) != 0 || record.BlockedReason != "" {
		t.Fatalf("record liberado = %+v", record)
	}
}

func TestCollectForceKeepsPausedRecordWhenBlocked(t *testing.T) {
	run, store := newTestRunner(t)
	first := testTask("1")
	first.DependsOn = []string{"2"}
	second := testTask("2")
	src := fakeDependencySource{tasks: []*source.Task{first, second}}
	if err := store.Put(state.TaskRecord{Source: "folder", ID: "1", Status: "paused", RunID: "run-1"}); err != nil {
		t.Fatal(err)
	}
	candidates, skips, err := run.Collect(context.Background(), src, source.Filter{}, "/tmp", true, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(candidates) != 1 || candidates[0].Task.ExternalID != "2" {
		t.Fatalf("candidates = %+v", candidates)
	}
	if len(skips) != 1 || skips[0].Status != "blocked" {
		t.Fatalf("skips = %+v", skips)
	}
	record, _ := store.Get("folder", "1")
	if record.Status != "paused" || record.RunID != "run-1" || len(record.BlockedBy) != 1 {
		t.Fatalf("record = %+v", record)
	}
}
