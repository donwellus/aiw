package dependency

import (
	"context"
	"strings"
	"testing"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/pipeline"
	"github.com/donwellus/aiw/internal/source"
	"github.com/donwellus/aiw/internal/state"
)

type fakeSource struct {
	name      string
	locations map[string]source.DependencyLocation
}

func (f fakeSource) Name() string      { return f.name }
func (f fakeSource) Caps() source.Caps { return source.Caps{Dependencies: true} }
func (f fakeSource) List(context.Context, source.Filter) ([]source.Ref, error) {
	return nil, nil
}
func (f fakeSource) Fetch(context.Context, source.Ref) (*source.Task, error) {
	return nil, nil
}
func (f fakeSource) LocateDependency(_ context.Context, id string) (source.DependencyLocation, error) {
	return f.locations[id], nil
}

func newTestResolver(t *testing.T) (*Resolver, *state.Store, *config.Config, *fakeSource) {
	t.Helper()
	cfg := &config.Config{Root: t.TempDir()}
	store, err := state.Open(cfg.StateDir())
	if err != nil {
		t.Fatal(err)
	}
	src := &fakeSource{name: "folder", locations: map[string]source.DependencyLocation{}}
	return New(cfg, store, src), store, cfg, src
}

func task(id string, deps ...string) *source.Task {
	return &source.Task{Source: "folder", ExternalID: id, Title: "Tarefa " + id, DependsOn: deps}
}

func TestBlockedByRunningDependency(t *testing.T) {
	resolver, _, _, _ := newTestResolver(t)
	tasks := map[string]*source.Task{
		"1": task("1", "2"),
		"2": task("2"),
	}
	result := resolver.Evaluate(context.Background(), tasks, tasks["1"])
	if !result.Blocked || len(result.BlockedBy) != 1 || result.BlockedBy[0] != "2" {
		t.Fatalf("result = %+v", result)
	}
	if !strings.Contains(result.Reason, "#2 ainda não concluída") {
		t.Fatalf("reason = %q", result.Reason)
	}
}

func TestSatisfiedByStateOrMergedPR(t *testing.T) {
	ctx := context.Background()
	resolver, store, cfg, _ := newTestResolver(t)
	if err := store.Put(state.TaskRecord{Source: "folder", ID: "2", Status: "succeeded"}); err != nil {
		t.Fatal(err)
	}
	tasks := map[string]*source.Task{"1": task("1", "2")}
	if result := resolver.Evaluate(ctx, tasks, tasks["1"]); result.Blocked {
		t.Fatalf("succeeded deveria satisfazer: %+v", result)
	}

	if err := pipeline.SaveRun(cfg, &pipeline.RunState{ID: "run-merged", Status: "succeeded", PRMerged: true}); err != nil {
		t.Fatal(err)
	}
	if err := store.Put(state.TaskRecord{Source: "folder", ID: "2", Status: "pr_open", RunID: "run-merged"}); err != nil {
		t.Fatal(err)
	}
	if result := resolver.Evaluate(ctx, tasks, tasks["1"]); result.Blocked {
		t.Fatalf("PR mergeado deveria satisfazer: %+v", result)
	}
}

func TestSatisfiedByFolderDone(t *testing.T) {
	resolver, _, _, src := newTestResolver(t)
	src.locations["2"] = source.DependencyLocation{Exists: true, Location: "done"}
	tasks := map[string]*source.Task{"1": task("1", "2")}
	if result := resolver.Evaluate(context.Background(), tasks, tasks["1"]); result.Blocked {
		t.Fatalf("done deveria satisfazer: %+v", result)
	}
}

func TestBlockedAndMissingLocations(t *testing.T) {
	resolver, _, _, src := newTestResolver(t)
	src.locations["2"] = source.DependencyLocation{Exists: true, Location: "failed"}
	tasks := map[string]*source.Task{"1": task("1", "2", "3")}
	result := resolver.Evaluate(context.Background(), tasks, tasks["1"])
	if !result.Blocked || len(result.BlockedBy) != 2 {
		t.Fatalf("result = %+v", result)
	}
	if !strings.Contains(result.Reason, "#2 ainda não concluída") || !strings.Contains(result.Reason, "#3 não encontrada") {
		t.Fatalf("reason = %q", result.Reason)
	}
}

func TestCycleAndSelfDependency(t *testing.T) {
	resolver, _, _, _ := newTestResolver(t)
	tasks := map[string]*source.Task{
		"1": task("1", "2"),
		"2": task("2", "1"),
	}
	result := resolver.Evaluate(context.Background(), tasks, tasks["1"])
	if !result.Blocked || !strings.Contains(result.Reason, "ciclo") {
		t.Fatalf("cycle result = %+v", result)
	}
	self := map[string]*source.Task{"3": task("3", "3")}
	result = resolver.Evaluate(context.Background(), self, self["3"])
	if !result.Blocked || !strings.Contains(result.Reason, "auto-dependência") {
		t.Fatalf("self result = %+v", result)
	}
}
