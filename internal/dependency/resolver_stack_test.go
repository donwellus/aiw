package dependency

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/pipeline"
	"github.com/donwellus/aiw/internal/source"
	"github.com/donwellus/aiw/internal/state"
)

type parentPRStub struct {
	info ParentPRInfo
	err  error
}

func setupStackResolver(t *testing.T, mode string) (*Resolver, *state.Store, *config.Config, *parentPRStub) {
	t.Helper()
	cfg := &config.Config{Root: t.TempDir()}
	cfg.Dependencies.StartAfter = mode
	store, err := state.Open(cfg.StateDir())
	if err != nil {
		t.Fatal(err)
	}
	stub := &parentPRStub{}
	r := New(cfg, store, &fakeSource{name: "folder", locations: map[string]source.DependencyLocation{}}).
		WithParentPRReader(func(context.Context, *config.Config, *pipeline.RunState) (ParentPRInfo, error) {
			return stub.info, stub.err
		})
	return r, store, cfg, stub
}

func seedParent(t *testing.T, cfg *config.Config, store *state.Store, id, runID, repo string, mutate func(*pipeline.RunState)) *pipeline.RunState {
	t.Helper()
	run := &pipeline.RunState{
		ID:               runID,
		Task:             source.Task{Source: "folder", ExternalID: id, Title: "Pai " + id},
		Source:           "folder",
		Ref:              source.Ref{Source: "folder", ID: id},
		Repo:             repo,
		Branch:           "aiw/parent-" + id,
		PRURL:            "https://github.com/owner/repo/pull/" + id,
		Status:           "paused",
		Stage:            "deliver",
		CodebaseProvider: "github",
	}
	if mutate != nil {
		mutate(run)
	}
	if err := pipeline.SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	if err := store.Put(state.TaskRecord{Source: "folder", ID: id, Status: "paused", RunID: runID}); err != nil {
		t.Fatal(err)
	}
	return run
}

func repoScope(repo string) Scope {
	return Scope{Source: "folder", Repo: repo}
}

func TestResolverPRModeMatrix(t *testing.T) {
	ctx := context.Background()
	repo := "/work/repo"

	t.Run("done mantem comportamento e nao empilha", func(t *testing.T) {
		r, store, cfg, stub := setupStackResolver(t, "done")
		seedParent(t, cfg, store, "A", "run-a", repo, nil)
		stub.info = ParentPRInfo{State: "OPEN", HeadRefName: "aiw/a"}
		tasks := map[string]*source.Task{"A": task("A"), "B": task("B", "A")}
		res := r.EvaluateScoped(ctx, tasks, tasks["B"], repoScope(repo))
		if !res.Blocked || res.Stack != nil || !strings.Contains(res.Reason, "#A ainda não concluída") {
			t.Fatalf("result = %+v", res)
		}
	})

	t.Run("pr_open libera com uma pendente e usa HeadRefName", func(t *testing.T) {
		r, store, cfg, stub := setupStackResolver(t, "pr_open")
		seedParent(t, cfg, store, "A", "run-a", repo, nil)
		stub.info = ParentPRInfo{State: " OPEN ", HeadRefName: "aiw/head-a"}
		tasks := map[string]*source.Task{"A": task("A"), "B": task("B", "A")}
		res := r.EvaluateScoped(ctx, tasks, tasks["B"], repoScope(repo))
		if res.Blocked || res.Stack == nil {
			t.Fatalf("result = %+v", res)
		}
		if res.Stack.ParentTaskID != "A" || res.Stack.ParentRunID != "run-a" || res.Stack.ParentBranch != "aiw/head-a" {
			t.Fatalf("stack = %+v", res.Stack)
		}
	})

	t.Run("pr_open usa fallback run.Branch quando HeadRefName vazio", func(t *testing.T) {
		r, store, cfg, stub := setupStackResolver(t, "pr_open")
		seedParent(t, cfg, store, "A", "run-a", repo, nil)
		stub.info = ParentPRInfo{State: "OPEN"}
		tasks := map[string]*source.Task{"A": task("A"), "B": task("B", "A")}
		res := r.EvaluateScoped(ctx, tasks, tasks["B"], repoScope(repo))
		if res.Blocked || res.Stack == nil || res.Stack.ParentBranch != "aiw/parent-A" {
			t.Fatalf("result = %+v", res)
		}
	})

	t.Run("pr_approved exige APPROVED case-insensitive", func(t *testing.T) {
		r, store, cfg, stub := setupStackResolver(t, "pr_approved")
		seedParent(t, cfg, store, "A", "run-a", repo, nil)
		tasks := map[string]*source.Task{"A": task("A"), "B": task("B", "A")}
		for _, decision := range []string{"REVIEW_REQUIRED", "CHANGES_REQUESTED", ""} {
			stub.info = ParentPRInfo{State: "OPEN", HeadRefName: "aiw/a", ReviewDecision: decision}
			res := r.EvaluateScoped(ctx, tasks, tasks["B"], repoScope(repo))
			if !res.Blocked || res.Stack != nil {
				t.Fatalf("decision %q: result = %+v", decision, res)
			}
			if !strings.Contains(res.Reason, "aguardando aprovação do PR de #A") {
				t.Fatalf("decision %q: reason = %q", decision, res.Reason)
			}
			if decision != "" && !strings.Contains(res.Reason, decision) {
				t.Fatalf("decision %q não citada: %q", decision, res.Reason)
			}
		}
		stub.info = ParentPRInfo{State: "open", HeadRefName: "aiw/a", ReviewDecision: " approved "}
		res := r.EvaluateScoped(ctx, tasks, tasks["B"], repoScope(repo))
		if res.Blocked || res.Stack == nil || res.Stack.ParentBranch != "aiw/a" {
			t.Fatalf("APPROVED: result = %+v", res)
		}
	})

	t.Run("duas pendencias bloqueiam mesmo com uma com PR aberto", func(t *testing.T) {
		r, store, cfg, stub := setupStackResolver(t, "pr_open")
		seedParent(t, cfg, store, "A", "run-a", repo, nil)
		stub.info = ParentPRInfo{State: "OPEN", HeadRefName: "aiw/a"}
		tasks := map[string]*source.Task{"A": task("A"), "B": task("B"), "C": task("C", "A", "B")}
		res := r.EvaluateScoped(ctx, tasks, tasks["C"], repoScope(repo))
		if !res.Blocked || res.Stack != nil || len(res.BlockedBy) != 2 {
			t.Fatalf("result = %+v", res)
		}
		if !strings.Contains(res.Reason, "#A") || !strings.Contains(res.Reason, "#B") || !strings.Contains(res.Reason, "2 dependências") {
			t.Fatalf("reason = %q", res.Reason)
		}
	})

	t.Run("ciclo ou dependencia inexistente bloqueia sem stack", func(t *testing.T) {
		r, _, _, stub := setupStackResolver(t, "pr_approved")
		stub.info = ParentPRInfo{State: "OPEN", ReviewDecision: "APPROVED", HeadRefName: "h"}
		cyclic := map[string]*source.Task{
			"1": task("1", "2"),
			"2": task("2", "1"),
		}
		if res := r.EvaluateScoped(ctx, cyclic, cyclic["1"], repoScope(repo)); !res.Blocked || res.Stack != nil || !strings.Contains(res.Reason, "ciclo") {
			t.Fatalf("cycle result = %+v", res)
		}
		missing := map[string]*source.Task{"1": task("1", "X")}
		if res := r.EvaluateScoped(ctx, missing, missing["1"], repoScope(repo)); !res.Blocked || res.Stack != nil || !strings.Contains(res.Reason, "não encontrada") {
			t.Fatalf("missing result = %+v", res)
		}
	})

	t.Run("cross source e cross codebase bloqueiam com motivo explicito", func(t *testing.T) {
		r, store, cfg, stub := setupStackResolver(t, "pr_open")
		seedParent(t, cfg, store, "A", "run-a", repo, nil)
		seedParent(t, cfg, store, "D", "run-d", "/other/repo", nil)
		stub.info = ParentPRInfo{State: "OPEN", HeadRefName: "aiw/a"}

		otherSource := map[string]*source.Task{"B": task("B", "A")}
		otherSource["A"] = &source.Task{Source: "linear", ExternalID: "A"}
		res := r.EvaluateScoped(ctx, otherSource, otherSource["B"], repoScope(repo))
		if !res.Blocked || res.Stack != nil || !strings.Contains(res.Reason, "codebase/source diferente") {
			t.Fatalf("cross-source result = %+v", res)
		}
		crossRepo := map[string]*source.Task{"D": task("D"), "B": task("B", "D")}
		res = r.EvaluateScoped(ctx, crossRepo, crossRepo["B"], repoScope(repo))
		if !res.Blocked || res.Stack != nil || !strings.Contains(res.Reason, "codebase/source diferente") {
			t.Fatalf("cross-repo result = %+v", res)
		}
	})

	t.Run("falhas do PR pai sao fail-closed", func(t *testing.T) {
		r, store, cfg, stub := setupStackResolver(t, "pr_open")
		tasks := map[string]*source.Task{"A": task("A"), "B": task("B", "A")}

		// sem PR
		seedParent(t, cfg, store, "A", "run-a", repo, func(run *pipeline.RunState) { run.PRURL = "" })
		if res := r.EvaluateScoped(ctx, tasks, tasks["B"], repoScope(repo)); !res.Blocked || res.Stack != nil || !strings.Contains(res.Reason, "ainda não tem PR aberto") {
			t.Fatalf("sem PR = %+v", res)
		}
		// PRMerged true
		if err := pipeline.SaveRun(cfg, &pipeline.RunState{
			ID: "run-a", Task: source.Task{Source: "folder", ExternalID: "A"}, Source: "folder",
			Repo: repo, PRURL: "https://github.com/owner/repo/pull/A", PRMerged: true, Status: "succeeded",
		}); err != nil {
			t.Fatal(err)
		}
		// PRMerged true satisfaz pela regra de estado; para testar CLOSED/erro usamos outro pai.
		seedParent(t, cfg, store, "C", "run-c", repo, nil)
		tasksC := map[string]*source.Task{"C": task("C"), "B2": task("B2", "C")}
		stub.info = ParentPRInfo{State: "CLOSED"}
		if res := r.EvaluateScoped(ctx, tasksC, tasksC["B2"], repoScope(repo)); !res.Blocked || res.Stack != nil || !strings.Contains(res.Reason, "PR de #C está CLOSED") {
			t.Fatalf("CLOSED = %+v", res)
		}
		stub.err = errors.New("gh indisponível")
		if res := r.EvaluateScoped(ctx, tasksC, tasksC["B2"], repoScope(repo)); !res.Blocked || res.Stack != nil || !strings.Contains(res.Reason, "falha ao verificar PR de #C") {
			t.Fatalf("erro leitura = %+v", res)
		}
		stub.err = nil
		stub.info = ParentPRInfo{State: "OPEN", HeadRefName: ""}
		// zera run.Branch para exercitar head vazio
		seedParent(t, cfg, store, "E", "run-e", repo, func(run *pipeline.RunState) { run.Branch = "" })
		tasksE := map[string]*source.Task{"E": task("E"), "B3": task("B3", "E")}
		if res := r.EvaluateScoped(ctx, tasksE, tasksE["B3"], repoScope(repo)); !res.Blocked || res.Stack != nil || !strings.Contains(res.Reason, "sem branch head") {
			t.Fatalf("head vazio = %+v", res)
		}
	})

	t.Run("perda de aprovacao nao altera run ja empilhada", func(t *testing.T) {
		r, store, cfg, stub := setupStackResolver(t, "pr_approved")
		seedParent(t, cfg, store, "A", "run-a", repo, nil)
		stub.info = ParentPRInfo{State: "OPEN", HeadRefName: "aiw/a", ReviewDecision: "APPROVED"}
		child := &pipeline.RunState{
			ID:               "run-b",
			Task:             source.Task{Source: "folder", ExternalID: "B", Title: "Filho"},
			Source:           "folder",
			Repo:             repo,
			Branch:           "aiw/b",
			BaseBranch:       "aiw/a",
			Status:           "paused",
			StackParent:      &pipeline.StackParentState{TaskID: "A", RunID: "run-a"},
			Stacked:          true,
			StackSyncPending: true,
		}
		if err := pipeline.SaveRun(cfg, child); err != nil {
			t.Fatal(err)
		}
		// Reavaliação do pai sem aprovação não toca no estado persistido do filho.
		stub.info = ParentPRInfo{State: "OPEN", HeadRefName: "aiw/a", ReviewDecision: "CHANGES_REQUESTED"}
		tasks := map[string]*source.Task{"A": task("A"), "B": task("B", "A")}
		_ = r.EvaluateScoped(ctx, tasks, tasks["B"], repoScope(repo))
		loaded, err := pipeline.LoadRun(cfg, "run-b")
		if err != nil {
			t.Fatal(err)
		}
		if loaded.StackParent == nil || loaded.StackParent.RunID != "run-a" || loaded.BaseBranch != "aiw/a" || !loaded.StackSyncPending || !loaded.Stacked {
			t.Fatalf("filho alterado: %+v", loaded)
		}
	})
}
