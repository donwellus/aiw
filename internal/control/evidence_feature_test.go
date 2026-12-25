package control

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/pipeline"
	"github.com/donwellus/aiw/internal/source"
)

func evidenceTestGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func evidenceTestFixture(t *testing.T, runID string) (*config.Config, *pipeline.RunState, string) {
	t.Helper()
	cfg := testConfig(t)
	worktree := filepath.Join(cfg.Root, "worktree")
	if err := os.MkdirAll(worktree, 0o755); err != nil {
		t.Fatal(err)
	}
	evidenceTestGit(t, worktree, "init", "-q")
	evidenceTestGit(t, worktree, "config", "user.email", "test@example.com")
	evidenceTestGit(t, worktree, "config", "user.name", "Test")
	if err := os.WriteFile(filepath.Join(worktree, "base.txt"), []byte("base\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	evidenceTestGit(t, worktree, "add", "base.txt")
	evidenceTestGit(t, worktree, "commit", "-q", "-m", "base")
	head := evidenceTestGit(t, worktree, "rev-parse", "HEAD")
	if err := os.WriteFile(filepath.Join(worktree, "change.txt"), []byte("novo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run := &pipeline.RunState{
		ID:         runID,
		Task:       source.Task{Source: "folder", ExternalID: "task"},
		Source:     "folder",
		Repo:       cfg.Root,
		Worktree:   worktree,
		BaseCommit: head,
		Status:     "paused",
		Stage:      "review",
		ReviewPending: &pipeline.ReviewPendingState{
			Blockers: []pipeline.ReviewPendingBlocker{
				{ID: "b1", Text: "BLOCKING: change.txt: falta dado", Status: pipeline.ReviewBlockerStatusPending},
				{ID: "b2", Text: "BLOCKING: change.txt: outro", Status: pipeline.ReviewBlockerStatusPending},
			},
		},
		CreatedAt: time.Now().UTC(),
	}
	if err := pipeline.SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	return cfg, run, worktree
}

func TestRecordEvidencePersistsAndMarksBlockers(t *testing.T) {
	cfg, run, worktree := evidenceTestFixture(t, "run-evidence")
	res, err := RecordEvidence(cfg, EvidenceInput{
		RunID: run.ID, Blockers: []string{"b1"}, Text: "dado humano", Author: "ana",
	})
	if err != nil {
		t.Fatalf("RecordEvidence: %v", err)
	}
	if res.Evidence.ID != "ev-1" || res.Evidence.Author != "ana" || res.Evidence.Bytes != len("dado humano") {
		t.Fatalf("resultado = %+v", res)
	}
	diff, err := pipeline.ReviewDiffHashForRun(run)
	if err != nil {
		t.Fatal(err)
	}
	if res.Evidence.DiffHash != diff {
		t.Fatalf("diff hash = %q; esperado %q", res.Evidence.DiffHash, diff)
	}
	loaded, err := pipeline.LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Status != "paused" {
		t.Fatalf("status alterado = %q", loaded.Status)
	}
	if loaded.ReviewPending.Blockers[0].Status != pipeline.ReviewBlockerStatusEvidenceRecorded ||
		loaded.ReviewPending.Blockers[1].Status != pipeline.ReviewBlockerStatusPending {
		t.Fatalf("bloqueios = %+v", loaded.ReviewPending.Blockers)
	}
	if len(loaded.ReviewPending.Evidence) != 1 {
		t.Fatalf("evidências = %+v", loaded.ReviewPending.Evidence)
	}
	events, err := os.ReadFile(filepath.Join(cfg.RunsDir(), run.ID, "events.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(events), "review.evidence.recorded") {
		t.Fatalf("evento ausente:\n%s", events)
	}

	// validações não mutam run.json
	runPath := filepath.Join(cfg.RunsDir(), run.ID, "run.json")
	before, err := os.ReadFile(runPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := RecordEvidence(cfg, EvidenceInput{RunID: run.ID, Blockers: []string{"b9"}, Text: "x", Author: "ana"}); err == nil {
		t.Fatal("bloqueio inexistente deveria falhar")
	}
	if _, err := RecordEvidence(cfg, EvidenceInput{RunID: run.ID, Blockers: []string{"b2"}, Text: strings.Repeat("x", pipeline.EvidenceMaxBytes+1), Author: "ana"}); err == nil {
		t.Fatal("conteúdo acima do limite deveria falhar")
	}
	after, err := os.ReadFile(runPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Fatal("erro não deveria mutar run.json")
	}

	filePath := filepath.Join(worktree, "evidence.txt")
	if err := os.WriteFile(filePath, []byte("evidência de arquivo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err = RecordEvidence(cfg, EvidenceInput{RunID: run.ID, Blockers: []string{"2"}, FilePath: filePath, Author: "bia"})
	if err != nil {
		t.Fatalf("RecordEvidence arquivo: %v", err)
	}
	if res.Evidence.ID != "ev-2" || res.Evidence.SourcePath == "" || len(res.Evidence.BlockerIDs) != 1 || res.Evidence.BlockerIDs[0] != "b2" {
		t.Fatalf("evidência de arquivo = %+v", res.Evidence)
	}
}

func TestRecordEvidenceMetadataMultipleBlockersAndSequentialIDs(t *testing.T) {
	cfg, run, _ := evidenceTestFixture(t, "run-evidence-meta")
	wantHash, err := pipeline.ReviewDiffHashForRun(run)
	if err != nil {
		t.Fatal(err)
	}
	before := time.Now().UTC().Add(-time.Second)
	res, err := RecordEvidence(cfg, EvidenceInput{
		RunID: run.ID, Blockers: []string{"b1", "2"}, Text: "dado multi", Author: "ana",
	})
	after := time.Now().UTC().Add(time.Second)
	if err != nil {
		t.Fatalf("RecordEvidence multi: %v", err)
	}
	if res.Evidence.ID != "ev-1" || res.Evidence.Author != "ana" ||
		!slices.Equal(res.Evidence.BlockerIDs, []string{"b1", "b2"}) ||
		res.Evidence.Content != "dado multi" || res.Evidence.Bytes != len("dado multi") ||
		res.Evidence.DiffHash != wantHash || res.Evidence.SourcePath != "" || res.Evidence.Applied {
		t.Fatalf("evidência multi = %+v", res.Evidence)
	}
	if !res.Evidence.RecordedAt.Equal(res.Evidence.RecordedAt.UTC()) ||
		!strings.HasSuffix(res.Evidence.RecordedAt.Format(time.RFC3339Nano), "Z") ||
		res.Evidence.RecordedAt.Before(before) || res.Evidence.RecordedAt.After(after) {
		t.Fatalf("RecordedAt deveria ser UTC atual: %v", res.Evidence.RecordedAt)
	}
	loaded, err := pipeline.LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Status != "paused" || loaded.Stage != "review" {
		t.Fatalf("status/estágio alterados: %s/%s", loaded.Status, loaded.Stage)
	}
	if len(loaded.ReviewPending.Blockers) != 2 ||
		loaded.ReviewPending.Blockers[0].Status != pipeline.ReviewBlockerStatusEvidenceRecorded ||
		loaded.ReviewPending.Blockers[1].Status != pipeline.ReviewBlockerStatusEvidenceRecorded {
		t.Fatalf("bloqueios após multi = %+v", loaded.ReviewPending.Blockers)
	}
	if len(loaded.ReviewPending.Evidence) != 1 ||
		!loaded.ReviewPending.Evidence[0].RecordedAt.Equal(res.Evidence.RecordedAt.UTC()) {
		t.Fatalf("evidência persistida = %+v", loaded.ReviewPending.Evidence)
	}
	events, err := os.ReadFile(filepath.Join(cfg.RunsDir(), run.ID, "events.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, line := range strings.Split(strings.TrimSpace(string(events)), "\n") {
		var event map[string]any
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			t.Fatal(err)
		}
		if event["name"] != "review.evidence.recorded" {
			continue
		}
		found = true
		if event["run_id"] != run.ID || event["evidence_id"] != "ev-1" || event["author"] != "ana" ||
			event["diff_hash"] != wantHash || event["source"] != "text" || event["bytes"] != float64(len("dado multi")) {
			t.Fatalf("evento inesperado: %+v", event)
		}
		blockerIDs, _ := event["blocker_ids"].([]any)
		if len(blockerIDs) != 2 || blockerIDs[0] != "b1" || blockerIDs[1] != "b2" {
			t.Fatalf("evento blocker_ids = %v", event["blocker_ids"])
		}
	}
	if !found {
		t.Fatalf("evento review.evidence.recorded ausente:\n%s", events)
	}

	// Novo registro no mesmo bloqueio gera ID sequencial e preserva demais.
	cfg2, run2, _ := evidenceTestFixture(t, "run-evidence-file-seq")
	fileDir := t.TempDir()
	filePath := filepath.Join(fileDir, "evidencia.txt")
	if err := os.WriteFile(filePath, []byte("conteúdo de arquivo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	wantHash2, err := pipeline.ReviewDiffHashForRun(run2)
	if err != nil {
		t.Fatal(err)
	}
	res2, err := RecordEvidence(cfg2, EvidenceInput{
		RunID: run2.ID, Blockers: []string{"BLOCKING: CHANGE.TXT:  FALTA DADO"}, FilePath: filePath, Author: "bia",
	})
	if err != nil {
		t.Fatalf("RecordEvidence arquivo/normalizado: %v", err)
	}
	absPath, _ := filepath.Abs(filePath)
	if res2.Evidence.ID != "ev-1" || !slices.Equal(res2.Evidence.BlockerIDs, []string{"b1"}) ||
		res2.Evidence.SourcePath != absPath || res2.Evidence.Content != "conteúdo de arquivo\n" ||
		res2.Evidence.Bytes != len("conteúdo de arquivo\n") || res2.Evidence.DiffHash != wantHash2 || res2.Evidence.Author != "bia" {
		t.Fatalf("evidência de arquivo = %+v (abs=%q)", res2.Evidence, absPath)
	}
	load2, err := pipeline.LoadRun(cfg2, run2.ID)
	if err != nil {
		t.Fatal(err)
	}
	if load2.ReviewPending.Blockers[0].Status != pipeline.ReviewBlockerStatusEvidenceRecorded ||
		load2.ReviewPending.Blockers[1].Status != pipeline.ReviewBlockerStatusPending {
		t.Fatalf("apenas b1 deveria mudar: %+v", load2.ReviewPending.Blockers)
	}
	res3, err := RecordEvidence(cfg2, EvidenceInput{RunID: run2.ID, Blockers: []string{"2"}, Text: "segunda", Author: "caio"})
	if err != nil {
		t.Fatalf("segunda evidência: %v", err)
	}
	if res3.Evidence.ID != "ev-2" || !slices.Equal(res3.Evidence.BlockerIDs, []string{"b2"}) || res3.Evidence.SourcePath != "" {
		t.Fatalf("ev-2 = %+v", res3.Evidence)
	}
	res4, err := RecordEvidence(cfg2, EvidenceInput{RunID: run2.ID, Blockers: []string{"b1"}, Text: "terceira", Author: "ana"})
	if err != nil {
		t.Fatalf("evidência adicional em evidence_recorded: %v", err)
	}
	if res4.Evidence.ID != "ev-3" {
		t.Fatalf("ev-3 = %+v", res4.Evidence)
	}
	load3, err := pipeline.LoadRun(cfg2, run2.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(load3.ReviewPending.Evidence) != 3 {
		t.Fatalf("evidências persistidas = %+v", load3.ReviewPending.Evidence)
	}
	for _, record := range load3.ReviewPending.Evidence {
		if !record.RecordedAt.Equal(record.RecordedAt.UTC()) {
			t.Fatalf("evidência persistida sem UTC: %v", record.RecordedAt)
		}
	}
}

func TestRecordEvidenceErrorsDoNotMutateRunJSON(t *testing.T) {
	validInput := func(t *testing.T, cfg *config.Config, run *pipeline.RunState, wt string) EvidenceInput {
		return EvidenceInput{RunID: run.ID, Blockers: []string{"b1"}, Text: "dado", Author: "ana"}
	}
	cases := []struct {
		name    string
		setup   func(t *testing.T, cfg *config.Config, run *pipeline.RunState, wt string)
		input   func(t *testing.T, cfg *config.Config, run *pipeline.RunState, wt string) EvidenceInput
		wantErr string
	}{
		{
			name: "run_id inválido",
			input: func(t *testing.T, cfg *config.Config, run *pipeline.RunState, wt string) EvidenceInput {
				return EvidenceInput{RunID: "../escape", Blockers: []string{"b1"}, Text: "dado", Author: "ana"}
			},
			wantErr: "run_id inválido",
		},
		{
			name: "run encerrada",
			setup: func(t *testing.T, cfg *config.Config, run *pipeline.RunState, wt string) {
				run.Status = "succeeded"
			},
			input:   validInput,
			wantErr: "encerrada",
		},
		{
			name: "run não pausada",
			setup: func(t *testing.T, cfg *config.Config, run *pipeline.RunState, wt string) {
				run.Status = "running"
			},
			input:   validInput,
			wantErr: "pausada",
		},
		{
			name: "run sem pendência humana",
			setup: func(t *testing.T, cfg *config.Config, run *pipeline.RunState, wt string) {
				run.ReviewPending = nil
			},
			input:   validInput,
			wantErr: "pendência humana",
		},
		{
			name: "bloqueio inexistente",
			input: func(t *testing.T, cfg *config.Config, run *pipeline.RunState, wt string) EvidenceInput {
				return EvidenceInput{RunID: run.ID, Blockers: []string{"b9"}, Text: "dado", Author: "ana"}
			},
			wantErr: "não encontrado",
		},
		{
			name: "bloqueio ambíguo",
			setup: func(t *testing.T, cfg *config.Config, run *pipeline.RunState, wt string) {
				run.ReviewPending.Blockers = []pipeline.ReviewPendingBlocker{
					{ID: "b1", Text: "BLOCKING: mesmo problema", Status: pipeline.ReviewBlockerStatusPending},
					{ID: "b2", Text: "BLOCKING: MESMO  PROBLEMA", Status: pipeline.ReviewBlockerStatusPending},
				}
			},
			input: func(t *testing.T, cfg *config.Config, run *pipeline.RunState, wt string) EvidenceInput {
				return EvidenceInput{RunID: run.ID, Blockers: []string{"mesmo problema"}, Text: "dado", Author: "ana"}
			},
			wantErr: "ambíguo",
		},
		{
			name: "text e file simultâneos",
			input: func(t *testing.T, cfg *config.Config, run *pipeline.RunState, wt string) EvidenceInput {
				path := filepath.Join(t.TempDir(), "ev.txt")
				if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
					t.Fatal(err)
				}
				return EvidenceInput{RunID: run.ID, Blockers: []string{"b1"}, Text: "dado", FilePath: path, Author: "ana"}
			},
			wantErr: "não ambos",
		},
		{
			name: "nenhuma fonte",
			input: func(t *testing.T, cfg *config.Config, run *pipeline.RunState, wt string) EvidenceInput {
				return EvidenceInput{RunID: run.ID, Blockers: []string{"b1"}, Author: "ana"}
			},
			wantErr: "exatamente uma fonte",
		},
		{
			name: "texto whitespace",
			input: func(t *testing.T, cfg *config.Config, run *pipeline.RunState, wt string) EvidenceInput {
				return EvidenceInput{RunID: run.ID, Blockers: []string{"b1"}, Text: "   \n\t", Author: "ana"}
			},
			wantErr: "vazio",
		},
		{
			name: "arquivo inexistente",
			input: func(t *testing.T, cfg *config.Config, run *pipeline.RunState, wt string) EvidenceInput {
				return EvidenceInput{RunID: run.ID, Blockers: []string{"b1"}, FilePath: filepath.Join(t.TempDir(), "ausente.txt"), Author: "ana"}
			},
			wantErr: "inacessível",
		},
		{
			name: "arquivo não regular",
			input: func(t *testing.T, cfg *config.Config, run *pipeline.RunState, wt string) EvidenceInput {
				return EvidenceInput{RunID: run.ID, Blockers: []string{"b1"}, FilePath: t.TempDir(), Author: "ana"}
			},
			wantErr: "não é regular",
		},
		{
			name: "arquivo ilegível",
			input: func(t *testing.T, cfg *config.Config, run *pipeline.RunState, wt string) EvidenceInput {
				path := filepath.Join(t.TempDir(), "sem-leitura.txt")
				if err := os.WriteFile(path, []byte("segredo"), 0o000); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = os.Chmod(path, 0o644) })
				return EvidenceInput{RunID: run.ID, Blockers: []string{"b1"}, FilePath: path, Author: "ana"}
			},
			wantErr: "falha ao ler arquivo",
		},
		{
			name: "acima do limite duro",
			input: func(t *testing.T, cfg *config.Config, run *pipeline.RunState, wt string) EvidenceInput {
				return EvidenceInput{RunID: run.ID, Blockers: []string{"b1"}, Text: strings.Repeat("x", pipeline.EvidenceMaxBytes+1), Author: "ana"}
			},
			wantErr: "excede o limite",
		},
		{
			name: "worktree inacessível para diff",
			setup: func(t *testing.T, cfg *config.Config, run *pipeline.RunState, wt string) {
				run.Worktree = filepath.Join(cfg.Root, "worktree-ausente")
			},
			input:   validInput,
			wantErr: "hash do diff",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg, run, wt := evidenceTestFixture(t, "run-evidence-err-"+strings.ReplaceAll(strings.ReplaceAll(tc.name, " ", "-"), "ç", "c"))
			if tc.setup != nil {
				tc.setup(t, cfg, run, wt)
				if err := pipeline.SaveRun(cfg, run); err != nil {
					t.Fatal(err)
				}
			}
			runPath := filepath.Join(cfg.RunsDir(), run.ID, "run.json")
			before, err := os.ReadFile(runPath)
			if err != nil {
				t.Fatal(err)
			}
			input := tc.input(t, cfg, run, wt)
			if _, err := RecordEvidence(cfg, input); err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("erro = %v; esperado conter %q", err, tc.wantErr)
			}
			after, err := os.ReadFile(runPath)
			if err != nil {
				t.Fatal(err)
			}
			if string(before) != string(after) {
				t.Fatalf("erro mutou run.json:\nantes=%s\ndepois=%s", before, after)
			}
		})
	}
}
