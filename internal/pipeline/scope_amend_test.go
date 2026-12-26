package pipeline

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/source"
)

func TestScopeAmendmentsSerializationAndLegacyCompatibility(t *testing.T) {
	t.Parallel()
	run := &RunState{
		ID:        "run-serialize",
		Task:      source.Task{Source: "folder", ExternalID: "task"},
		Status:    "paused",
		Stage:     "review",
		CreatedAt: time.Now().UTC(),
	}
	data, err := json.Marshal(run)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "scope_amendments") {
		t.Fatalf("run sem emendas não deveria serializar scope_amendments: %s", data)
	}
	created := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	run.ScopeAmendments = []ScopeAmendment{{
		Paths:     []string{"internal/worktree/snapshot_test.go"},
		Feedback:  "normalizar umask",
		Round:     1,
		Origin:    ScopeAmendmentOriginHuman,
		CreatedAt: created,
	}}
	data, err = json.Marshal(run)
	if err != nil {
		t.Fatal(err)
	}
	for _, fragment := range []string{`"scope_amendments"`, `"paths"`, `"feedback"`, `"round"`, `"origin"`, `"created_at"`} {
		if !strings.Contains(string(data), fragment) {
			t.Fatalf("serialização sem %s: %s", fragment, data)
		}
	}
	var decoded RunState
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatal(err)
	}
	if len(decoded.ScopeAmendments) != 1 || decoded.ScopeAmendments[0].Paths[0] != "internal/worktree/snapshot_test.go" || decoded.ScopeAmendments[0].Origin != ScopeAmendmentOriginHuman {
		t.Fatalf("round-trip = %+v", decoded.ScopeAmendments)
	}
	var legacy RunState
	if err := json.Unmarshal([]byte(`{"id":"run-legacy","status":"paused","stage":"review","stages":[]}`), &legacy); err != nil {
		t.Fatal(err)
	}
	if len(legacy.ScopeAmendments) != 0 {
		t.Fatalf("run legada com emendas: %+v", legacy.ScopeAmendments)
	}
}

func TestReviewPromptRendersScopeAmendments(t *testing.T) {
	t.Parallel()
	p, run, _ := newReviewFixture(t, "run-review-amend-prompt", nil, ":\n")
	promptWithout, err := p.renderPrompt(run, "review", p.promptData(run))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(promptWithout, "Emendas de escopo autorizadas") {
		t.Fatalf("prompt sem emendas contém bloco de emendas:\n%s", promptWithout)
	}
	run.ScopeAmendments = []ScopeAmendment{{
		Paths:     []string{"internal/worktree/snapshot_test.go", "internal/source/*.go"},
		Feedback:  "normalização de umask exigida pelos testes",
		Round:     2,
		Origin:    ScopeAmendmentOriginHuman,
		CreatedAt: time.Now().UTC(),
	}}
	data := p.promptData(run)
	if len(data.ScopeAmendments) != 1 {
		t.Fatalf("promptData.ScopeAmendments = %+v", data.ScopeAmendments)
	}
	prompt, err := p.renderPrompt(run, "review", data)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"Emendas de escopo autorizadas por humano",
		"Rodada 2: internal/worktree/snapshot_test.go, internal/source/*.go — justificativa: normalização de umask exigida pelos testes",
		"deixam de gerar BLOCKING apenas por estarem fora de spec.md/plan.md",
		"continuam sujeitos a corretude, cobertura de testes, segurança",
		"Qualquer arquivo fora de spec.md/plan.md somado às emendas continua gerando BLOCKING",
		"não alteram spec.md/plan.md",
	} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("prompt de review sem %q:\n%s", want, prompt)
		}
	}
	// reviewBaseData (partes/diferença) herda as emendas.
	baseData := p.reviewBaseData(run, "", 0, 0, 0, reviewModeDecision{Mode: ReviewModeComplete}, "")
	basePrompt, err := p.renderPrompt(run, "review", baseData)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(basePrompt, "Rodada 2: internal/worktree/snapshot_test.go") {
		t.Fatalf("reviewBaseData perdeu emendas:\n%s", basePrompt)
	}
}

func TestReviewStateMarkerScopeAmendReason(t *testing.T) {
	t.Parallel()
	p, run, _ := newReviewFixture(t, "run-review-scope-marker", nil, ":\n")
	writeReviewWorkFile(t, run, ReviewStateInvalidatedFile, `{"reason":"scope_amend"}`+"\n")
	decision := p.decideReviewMode(context.Background(), run, 1, testContentTree(t, run))
	if decision.Mode != ReviewModeComplete {
		t.Fatalf("modo = %q, esperado completa", decision.Mode)
	}
	found := false
	for _, reason := range decision.Reasons {
		if reason == reviewReasonScopeAmend {
			found = true
		}
	}
	if !found {
		t.Fatalf("motivos = %v, esperado conter %q", decision.Reasons, reviewReasonScopeAmend)
	}
}

type scope205Fixture struct {
	p          *Pipeline
	run        *RunState
	state      string
	promptPath string
}

func newScope205Fixture(t *testing.T, runID, scriptTail string) *scope205Fixture {
	t.Helper()
	p, run, state := newReviewFixture(t, runID, nil, scriptTail)
	p.Cfg.Defaults.MaxReviewRounds = 0
	if out, err := execGitIn(run.Worktree, "reset", "--hard", run.BaseCommit); err != nil {
		t.Fatalf("reset: %v: %s", err, out)
	}
	writeTestFile(t, filepath.Join(run.Worktree, "internal", "source", "attachments.go"), "package source\n\nfunc attach() {}\n")
	writeTestFile(t, filepath.Join(run.Worktree, "internal", "source", "attachments_test.go"), "package source\n\nfunc TestAttach(t *testing.T) {}\n")
	writeTestFile(t, filepath.Join(run.Worktree, "internal", "worktree", "snapshot_test.go"), "package worktree\n\nfunc normalize() {}\n")
	writeReviewWorkFile(t, run, "spec.md", "# Spec\n\nAlterar `internal/source/attachments.go` e `internal/source/attachments_test.go`.\n")
	writeReviewWorkFile(t, run, "plan.md", "# Plano\n\nImplementar em internal/source/attachments.go e internal/source/attachments_test.go.\n")
	writeReviewWorkFile(t, run, "test.log", "ok\n")
	run.Status = "paused"
	run.Stage = "review"
	run.Error = ""
	run.Gates = map[string]string{"spec": "approved", "plan": "approved"}
	for i := range run.Stages {
		switch run.Stages[i].Name {
		case "review":
			run.Stages[i].Status = "gated"
		default:
			run.Stages[i].Status = "done"
		}
	}
	run.Stages[reviewStageIndex(run)].Rounds = 1
	run.ReviewProgress = &ReviewProgressState{
		Round:    1,
		Step:     ReviewStepReview,
		Blockers: []string{"BLOCKING: internal/worktree/snapshot_test.go:1: arquivo fora de escopo"},
	}
	if err := SaveRun(p.Cfg, run); err != nil {
		t.Fatal(err)
	}
	return &scope205Fixture{p: p, run: run, state: state, promptPath: filepath.Join(state, "review-prompt-1.txt")}
}

func reviewStageIndex(run *RunState) int {
	for i := range run.Stages {
		if run.Stages[i].Name == "review" {
			return i
		}
	}
	return -1
}

func TestScopeAmend205ReviewResumesAndAcceptsAuthorizedFile(t *testing.T) {
	t.Parallel()
	script := `target=$(printf '%s\n' "$1" | sed -n 's/^.*Grave a revisão em: //p' | head -n 1)
if printf '%s\n' "$1" | grep -q 'Rodada 1: internal/worktree/snapshot_test.go'; then
  printf 'APROVADO\n' > "$target"
else
  printf 'BLOCKING: internal/worktree/snapshot_test.go:1: arquivo fora de escopo\n' > "$target"
fi
`
	f := newScope205Fixture(t, "run-scope-205", script)
	// Simula o apply da emenda (control.ApplyScopeAmend) no pacote pipeline.
	f.run.ScopeAmendments = append(f.run.ScopeAmendments, ScopeAmendment{
		Paths:     []string{"internal/worktree/snapshot_test.go"},
		Feedback:  "normalização de umask exigida pelos testes",
		Round:     1,
		Origin:    ScopeAmendmentOriginHuman,
		CreatedAt: time.Now().UTC(),
	})
	f.run.ReviewProgress = nil
	f.run.Stages[reviewStageIndex(f.run)].Status = "pending"
	f.run.Stages[reviewStageIndex(f.run)].Rounds = 0
	f.run.Stages[reviewStageIndex(f.run)].Error = ""
	f.run.Status = "paused"
	f.run.Stage = "review"
	if err := SaveRun(f.p.Cfg, f.run); err != nil {
		t.Fatal(err)
	}
	before := map[string][]byte{}
	for _, name := range []string{"spec.md", "plan.md", "implement.md", "test.log"} {
		path := filepath.Join(f.run.Worktree, ".aiw-run", name)
		data, err := os.ReadFile(path)
		if err == nil {
			before[name] = data
		}
	}

	res, err := f.p.Resume(context.Background(), f.run.ID, Options{})
	if err != nil {
		t.Fatalf("Resume: %v", err)
	}
	if res.Status != "succeeded" {
		t.Fatalf("status = %q", res.Status)
	}
	loaded, err := LoadRun(f.p.Cfg, f.run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Status != "succeeded" {
		t.Fatalf("run.status = %q", loaded.Status)
	}
	reviewStage := loaded.Stages[reviewStageIndex(loaded)]
	if reviewStage.Status != "done" {
		t.Fatalf("review status = %q", reviewStage.Status)
	}
	for _, stage := range loaded.Stages {
		if stage.Name != "review" && stage.Name != "deliver" && stage.Status != "done" {
			t.Fatalf("estágio %s alterado: %+v", stage.Name, stage)
		}
	}
	prompt, err := os.ReadFile(f.promptPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"Emendas de escopo autorizadas por humano",
		"Rodada 1: internal/worktree/snapshot_test.go",
		"normalização de umask exigida pelos testes",
	} {
		if !strings.Contains(string(prompt), want) {
			t.Fatalf("prompt do review sem %q:\n%s", want, prompt)
		}
	}
	for name, data := range before {
		after, err := os.ReadFile(filepath.Join(f.run.Worktree, ".aiw-run", name))
		if err != nil || string(after) != string(data) {
			t.Fatalf("artefato %s alterado/removido: err=%v", name, err)
		}
	}
	for _, rel := range []string{"internal/source/attachments.go", "internal/source/attachments_test.go", "internal/worktree/snapshot_test.go"} {
		if _, err := os.Stat(filepath.Join(f.run.Worktree, filepath.FromSlash(rel))); err != nil {
			t.Fatalf("arquivo do diff removido %s: %v", rel, err)
		}
	}
}

func TestScopeAmend205WithoutOrWrongAuthorizationStillBlocks(t *testing.T) {
	t.Parallel()
	script := `target=$(printf '%s\n' "$1" | sed -n 's/^.*Grave a revisão em: //p' | head -n 1)
if printf '%s\n' "$1" | grep -q 'Rodada 1: internal/worktree/snapshot_test.go'; then
  printf 'APROVADO\n' > "$target"
else
  printf 'BLOCKING: internal/worktree/snapshot_test.go:1: arquivo fora de escopo\n' > "$target"
fi
`
	for _, tc := range []struct {
		name       string
		amendments []ScopeAmendment
	}{
		{name: "sem emenda"},
		{name: "emenda de outro arquivo", amendments: []ScopeAmendment{{
			Paths:     []string{"internal/source/attachments.go"},
			Feedback:  "autoriza só outro arquivo",
			Round:     1,
			Origin:    ScopeAmendmentOriginHuman,
			CreatedAt: time.Now().UTC(),
		}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newScope205Fixture(t, "run-scope-205-neg-"+strings.ReplaceAll(tc.name, " ", "-"), script)
			f.run.ScopeAmendments = tc.amendments
			f.run.ReviewProgress = nil
			f.run.Stages[reviewStageIndex(f.run)].Status = "pending"
			f.run.Status = "paused"
			f.run.Stage = "review"
			if err := SaveRun(f.p.Cfg, f.run); err != nil {
				t.Fatal(err)
			}
			res, err := f.p.Resume(context.Background(), f.run.ID, Options{})
			if !errors.Is(err, ErrPaused) {
				t.Fatalf("esperava ErrPaused, obtive res=%+v err=%v", res, err)
			}
			loaded, loadErr := LoadRun(f.p.Cfg, f.run.ID)
			if loadErr != nil {
				t.Fatal(loadErr)
			}
			if loaded.Status != "paused" || loaded.Stage != "review" {
				t.Fatalf("run = %s/%s", loaded.Status, loaded.Stage)
			}
			blockersPath := filepath.Join(loaded.Worktree, ".aiw-run", "review-blockers.md")
			data, readErr := os.ReadFile(blockersPath)
			if readErr != nil {
				t.Fatal(readErr)
			}
			if !strings.Contains(string(data), "BLOCKING: internal/worktree/snapshot_test.go") {
				t.Fatalf("blocker de escopo não permaneceu: %s", data)
			}
		})
	}
}

func execGitIn(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	return string(out), err
}
