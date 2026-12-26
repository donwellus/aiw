package pipeline

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/donwellus/aiw/internal/worktree"
)

func testContentTree(t *testing.T, run *RunState) string {
	t.Helper()
	wt := &worktree.Worktree{Repo: run.Repo, Path: run.Worktree, Branch: run.Branch, BaseCommit: run.BaseCommit}
	tree, err := wt.ContentTree(context.Background())
	if err != nil {
		t.Fatalf("ContentTree: %v", err)
	}
	return tree
}

func TestReviewStateRoundTripAtomicMirrorAndClearMarker(t *testing.T) {
	t.Parallel()
	p, run, _ := newReviewFixture(t, "run-review-state-roundtrip", nil, ":\n")
	ctx := context.Background()
	tree := testContentTree(t, run)
	for _, path := range []string{
		reviewStateInvalidatedWorkPath(run),
		filepath.Join(p.runDir(run), ReviewStateInvalidatedFile),
	} {
		writeTestFile(t, path, `{"reason":"refine"}`+"\n")
	}
	state := reviewState{
		Round:         0,
		Tree:          tree,
		BaseCommit:    run.BaseCommit,
		SpecSHA256:    "spec-hash",
		PlanSHA256:    "plan-hash",
		ReviewedFiles: []string{"z.txt", "a.txt", "a.txt"},
	}
	if err := p.saveReviewState(run, state); err != nil {
		t.Fatalf("saveReviewState: %v", err)
	}
	workData, err := os.ReadFile(reviewStateWorkPath(run))
	if err != nil {
		t.Fatal(err)
	}
	mirrorData, err := os.ReadFile(filepath.Join(p.runDir(run), ReviewStateFile))
	if err != nil {
		t.Fatal(err)
	}
	if string(workData) != string(mirrorData) {
		t.Fatalf("espelho divergente da cópia da worktree")
	}
	var saved reviewState
	if err := json.Unmarshal(workData, &saved); err != nil {
		t.Fatal(err)
	}
	if saved.Version != reviewStateVersion || saved.Round != 0 || saved.Tree != tree ||
		saved.BaseCommit != run.BaseCommit || strings.Join(saved.ReviewedFiles, ",") != "a.txt,z.txt" {
		t.Fatalf("estado salvo inesperado: %+v", saved)
	}
	for _, path := range []string{
		reviewStateInvalidatedWorkPath(run),
		filepath.Join(p.runDir(run), ReviewStateInvalidatedFile),
	} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("marcador de refine não removido em %s: %v", path, err)
		}
	}
	for _, pattern := range []string{".review-tmp-*", "review-checkpoints-*.json"} {
		left, err := filepath.Glob(filepath.Join(run.Worktree, ".aiw-run", pattern))
		if err != nil {
			t.Fatal(err)
		}
		if len(left) != 0 {
			t.Fatalf("temporários residuais %s: %v", pattern, left)
		}
	}
	loaded, reason := p.loadReviewState(ctx, run)
	if loaded == nil || reason != "" || loaded.Tree != tree {
		t.Fatalf("loadReviewState = %+v, %q", loaded, reason)
	}
}

func TestDecideReviewModeReasonsAndOrdering(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	newState := func(t *testing.T, p *Pipeline, run *RunState, tree string, round int) {
		t.Helper()
		specHash, planHash := p.specPlanHashes(run)
		if err := p.saveReviewState(run, reviewState{
			Round:      round,
			Tree:       tree,
			BaseCommit: run.BaseCommit,
			SpecSHA256: specHash,
			PlanSHA256: planHash,
		}); err != nil {
			t.Fatal(err)
		}
	}
	t.Run("rodada zero completa", func(t *testing.T) {
		p, run, _ := newReviewFixture(t, "run-mode-zero", nil, ":\n")
		decision := p.decideReviewMode(ctx, run, 0, testContentTree(t, run))
		if decision.Mode != ReviewModeComplete || strings.Join(decision.Reasons, ",") != reviewReasonNoState {
			t.Fatalf("decisão rodada 0 = %+v", decision)
		}
	})
	t.Run("estado valido usa diferenca", func(t *testing.T) {
		p, run, _ := newReviewFixture(t, "run-mode-valid", nil, ":\n")
		tree := testContentTree(t, run)
		newState(t, p, run, tree, 0)
		decision := p.decideReviewMode(ctx, run, 1, tree)
		if decision.Mode != ReviewModeDifference || len(decision.Reasons) != 1 || decision.Reasons[0] != reviewReasonValidState || decision.State == nil {
			t.Fatalf("decisão válida = %+v", decision)
		}
	})
	t.Run("ausente", func(t *testing.T) {
		p, run, _ := newReviewFixture(t, "run-mode-absent", nil, ":\n")
		decision := p.decideReviewMode(ctx, run, 1, testContentTree(t, run))
		if decision.Mode != ReviewModeComplete || strings.Join(decision.Reasons, ",") != reviewReasonNoState {
			t.Fatalf("decisão ausente = %+v", decision)
		}
	})
	t.Run("corrompido", func(t *testing.T) {
		p, run, _ := newReviewFixture(t, "run-mode-corrupt", nil, ":\n")
		writeReviewWorkFile(t, run, ReviewStateFile, `{"version":1`)
		decision := p.decideReviewMode(ctx, run, 1, testContentTree(t, run))
		if decision.Mode != ReviewModeComplete || strings.Join(decision.Reasons, ",") != reviewReasonInvalidState {
			t.Fatalf("decisão corrompida = %+v", decision)
		}
	})
	t.Run("versao desconhecida e arvore inexistente", func(t *testing.T) {
		for idx, payload := range []string{
			`{"version":99,"round":0,"tree":"x","base_commit":"b","spec_sha256":"s","plan_sha256":"p"}`,
			`{"version":1,"round":0,"tree":"0000000000000000000000000000000000000000","base_commit":"b","spec_sha256":"s","plan_sha256":"p"}`,
			`{"version":1,"round":0,"tree":"","base_commit":"b","spec_sha256":"s","plan_sha256":"p"}`,
		} {
			p, run, _ := newReviewFixture(t, "run-mode-invalid-"+string(rune('a'+idx)), nil, ":\n")
			writeReviewWorkFile(t, run, ReviewStateFile, payload)
			decision := p.decideReviewMode(ctx, run, 1, testContentTree(t, run))
			if decision.Mode != ReviewModeComplete || strings.Join(decision.Reasons, ",") != reviewReasonInvalidState {
				t.Fatalf("payload %s: decisão = %+v", payload, decision)
			}
		}
	})
	t.Run("base spec plano e refine acumulados", func(t *testing.T) {
		p, run, _ := newReviewFixture(t, "run-mode-multiple", nil, ":\n")
		tree := testContentTree(t, run)
		newState(t, p, run, tree, 0)
		run.BaseCommit = "outra-base"
		writeReviewWorkFile(t, run, "spec.md", "spec nova\n")
		writeReviewWorkFile(t, run, "plan.md", "plano novo\n")
		writeReviewWorkFile(t, run, ReviewStateInvalidatedFile, `{"reason":"refine"}`+"\n")
		decision := p.decideReviewMode(ctx, run, 1, tree)
		want := strings.Join([]string{
			reviewReasonRefine,
			reviewReasonBaseChanged,
			reviewReasonSpecChanged,
			reviewReasonPlanChanged,
		}, ",")
		if decision.Mode != ReviewModeComplete || strings.Join(decision.Reasons, ",") != want {
			t.Fatalf("decisão múltipla = %+v; motivos esperados %s", decision, want)
		}
	})
	t.Run("estado de rodada errada", func(t *testing.T) {
		p, run, _ := newReviewFixture(t, "run-mode-wrong-round", nil, ":\n")
		tree := testContentTree(t, run)
		newState(t, p, run, tree, 0)
		decision := p.decideReviewMode(ctx, run, 2, tree)
		if decision.Mode != ReviewModeComplete || strings.Join(decision.Reasons, ",") != reviewReasonInvalidState {
			t.Fatalf("decisão rodada errada = %+v", decision)
		}
	})
}

func TestSpecPlanHashesDetectChangesAndAbsence(t *testing.T) {
	t.Parallel()
	p, run, _ := newReviewFixture(t, "run-spec-plan-hashes", nil, ":\n")
	spec1, plan1 := p.specPlanHashes(run)
	spec2, plan2 := p.specPlanHashes(run)
	if spec1 != spec2 || plan1 != plan2 || spec1 == "" || plan1 == "" {
		t.Fatalf("hashes de ausência não determinísticos: %q %q / %q %q", spec1, plan1, spec2, plan2)
	}
	writeReviewWorkFile(t, run, "spec.md", "spec\n")
	spec3, plan3 := p.specPlanHashes(run)
	if spec3 == spec1 || plan3 != plan1 {
		t.Fatalf("mudança de spec não detectada: spec %q->%q plan %q->%q", spec1, spec3, plan1, plan3)
	}
	writeReviewWorkFile(t, run, "plan.md", "plano\n")
	spec4, plan4 := p.specPlanHashes(run)
	if spec4 != spec3 || plan4 == plan1 {
		t.Fatalf("mudança de plano não detectada: spec %q->%q plan %q->%q", spec3, spec4, plan1, plan4)
	}
	writeReviewWorkFile(t, run, "plan.md", "plano 2\n")
	_, plan5 := p.specPlanHashes(run)
	if plan5 == plan4 {
		t.Fatal("mudança de conteúdo do plano não alterou o hash")
	}
}
