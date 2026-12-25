package cli

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/pipeline"
	"github.com/donwellus/aiw/internal/source"
)

func setupCLIEvidenceFixture(t *testing.T, runID string) (string, *config.Config, *pipeline.RunState) {
	t.Helper()
	root := t.TempDir()
	runRootGit(t, root, "init", "-b", "main")
	runRootGit(t, root, "config", "user.email", "test@example.com")
	runRootGit(t, root, "config", "user.name", "Test")
	if err := os.WriteFile(filepath.Join(root, "README.md"), []byte("# repo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runRootGit(t, root, "add", "-A")
	runRootGit(t, root, "commit", "-q", "-m", "initial")
	head := strings.TrimSpace(runRootGitOut(t, root, "rev-parse", "HEAD"))
	if err := os.MkdirAll(filepath.Join(root, ".aiw"), 0o755); err != nil {
		t.Fatal(err)
	}
	cfgYAML := `engines:
  fake:
    driver: fake
defaults:
  engine: fake
tasks:
  driver: folder
  path: ./tasks
codebase:
  path: .
delivery:
  mode: local
`
	if err := os.WriteFile(filepath.Join(root, ".aiw", "config.yaml"), []byte(cfgYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "change.txt"), []byte("novo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(root, "")
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	run := &pipeline.RunState{
		ID:         runID,
		Task:       source.Task{Source: "folder", ExternalID: "task-1", Title: "Tarefa"},
		Source:     "folder",
		Repo:       root,
		Worktree:   root,
		Branch:     "main",
		BaseCommit: head,
		Status:     "paused",
		Stage:      "review",
		ReviewPending: &pipeline.ReviewPendingState{
			Blockers: []pipeline.ReviewPendingBlocker{
				{ID: "b1", Text: "BLOCKING: change.txt: falta permissao", Status: pipeline.ReviewBlockerStatusPending, Missing: "rode o setup", SuggestedCommand: "make setup"},
				{ID: "b2", Text: "BLOCKING: change.txt: segundo dado", Status: pipeline.ReviewBlockerStatusPending},
				{ID: "b3", Text: "BLOCKING: change.txt: terceiro", Status: pipeline.ReviewBlockerStatusPending},
			},
		},
		CreatedAt: time.Now().UTC(),
	}
	if err := pipeline.SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	return root, cfg, run
}

func runRootGitOut(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return string(out)
}

func TestEvidenceCLITextFileBlockersAndDefaultAuthor(t *testing.T) {
	root, cfg, run := setupCLIEvidenceFixture(t, "run-cli-evidence")
	wantHash, err := pipeline.ReviewDiffHashForRun(run)
	if err != nil {
		t.Fatal(err)
	}

	out, err := runCLI(t, "", "--root", root, "evidence", run.ID, "--blocker", "b1", "--text", "dado um", "--author", "ana")
	if err != nil {
		t.Fatalf("aiw evidence --text: %v\n%s", err, out)
	}
	for _, want := range []string{
		"run run-cli-evidence: evidência ev-1 registrada",
		"bloqueios: b1",
		"autor: ana",
		"hash do diff: " + wantHash,
		"origem: text",
		"continue com: aiw resume run-cli-evidence",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("saída sem %q:\n%s", want, out)
		}
	}
	loaded, err := pipeline.LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Status != "paused" || loaded.Stage != "review" {
		t.Fatalf("comando alterou status/estágio: %s/%s", loaded.Status, loaded.Stage)
	}
	if len(loaded.ReviewPending.Evidence) != 1 {
		t.Fatalf("evidências = %+v", loaded.ReviewPending.Evidence)
	}
	record := loaded.ReviewPending.Evidence[0]
	if record.ID != "ev-1" || record.Author != "ana" || record.Content != "dado um" ||
		record.Bytes != len("dado um") || record.DiffHash != wantHash || record.SourcePath != "" ||
		record.RecordedAt.Location() != time.UTC {
		t.Fatalf("evidência persistida = %+v", record)
	}
	if loaded.ReviewPending.Blockers[0].Status != pipeline.ReviewBlockerStatusEvidenceRecorded ||
		loaded.ReviewPending.Blockers[1].Status != pipeline.ReviewBlockerStatusPending ||
		loaded.ReviewPending.Blockers[2].Status != pipeline.ReviewBlockerStatusPending {
		t.Fatalf("bloqueios = %+v", loaded.ReviewPending.Blockers)
	}

	// --file com --blocker por índice 1-based e autor default do SO.
	fileDir := t.TempDir()
	filePath := filepath.Join(fileDir, "evidencia.txt")
	if err := os.WriteFile(filePath, []byte("conteudo via arquivo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err = runCLI(t, "", "--root", root, "evidence", run.ID, "--blocker", "2", "--file", filePath)
	if err != nil {
		t.Fatalf("aiw evidence --file: %v\n%s", err, out)
	}
	if !strings.Contains(out, "origem: file: "+filePath) || !strings.Contains(out, "continue com: aiw resume "+run.ID) {
		t.Fatalf("saída --file inesperada:\n%s", out)
	}
	if strings.Contains(out, "autor: \n") {
		t.Fatalf("autor default vazio:\n%s", out)
	}
	loaded, err = pipeline.LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded.ReviewPending.Evidence) != 2 {
		t.Fatalf("evidências após --file = %+v", loaded.ReviewPending.Evidence)
	}
	fileRec := loaded.ReviewPending.Evidence[1]
	absPath, _ := filepath.Abs(filePath)
	if fileRec.ID != "ev-2" || len(fileRec.BlockerIDs) != 1 || fileRec.BlockerIDs[0] != "b2" ||
		fileRec.Content != "conteudo via arquivo\n" || fileRec.SourcePath != absPath ||
		strings.TrimSpace(fileRec.Author) == "" {
		t.Fatalf("evidência de arquivo = %+v", fileRec)
	}
	if loaded.ReviewPending.Blockers[1].Status != pipeline.ReviewBlockerStatusEvidenceRecorded {
		t.Fatalf("b2 deveria estar evidence_recorded: %+v", loaded.ReviewPending.Blockers[1])
	}

	// --blocker repetido por ID estável e texto normalizado.
	out, err = runCLI(t, "", "--root", root, "evidence", run.ID, "--blocker", "b1", "--blocker", "BLOCKING: CHANGE.TXT:  TERCEIRO", "--text", "multi", "--author", "caio")
	if err != nil {
		t.Fatalf("aiw evidence repetido: %v\n%s", err, out)
	}
	loaded, err = pipeline.LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded.ReviewPending.Evidence) != 3 {
		t.Fatalf("evidências finais = %+v", loaded.ReviewPending.Evidence)
	}
	multi := loaded.ReviewPending.Evidence[2]
	if multi.ID != "ev-3" || len(multi.BlockerIDs) != 2 || multi.BlockerIDs[0] != "b1" || multi.BlockerIDs[1] != "b3" ||
		multi.Author != "caio" || multi.Content != "multi" {
		t.Fatalf("evidência repetida = %+v", multi)
	}
	if loaded.ReviewPending.Blockers[2].Status != pipeline.ReviewBlockerStatusEvidenceRecorded {
		t.Fatalf("b3 deveria estar evidence_recorded: %+v", loaded.ReviewPending.Blockers[2])
	}
	if loaded.Status != "paused" || loaded.Stage != "review" {
		t.Fatalf("registro não pode alterar status/estágio: %s/%s", loaded.Status, loaded.Stage)
	}
	events, err := os.ReadFile(filepath.Join(cfg.RunsDir(), run.ID, "events.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"review.evidence.resumed", "run.resumed", "review.evidence.recorded"} {
		if forbidden == "review.evidence.recorded" {
			if !strings.Contains(string(events), forbidden) {
				t.Fatalf("evento %q ausente:\n%s", forbidden, events)
			}
			continue
		}
		if strings.Contains(string(events), forbidden) {
			t.Fatalf("registro não deveria emitir %q:\n%s", forbidden, events)
		}
	}
}

func TestEvidenceCLIFlagErrorsDoNotMutateRunJSON(t *testing.T) {
	root, cfg, run := setupCLIEvidenceFixture(t, "run-cli-evidence-errors")
	filePath := filepath.Join(t.TempDir(), "ev.txt")
	if err := os.WriteFile(filePath, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	runPath := filepath.Join(cfg.RunsDir(), run.ID, "run.json")
	cases := []struct {
		name    string
		args    []string
		wantErr string
	}{
		{
			name:    "sem fonte",
			args:    []string{"--blocker", "b1", "--author", "ana"},
			wantErr: "exatamente uma fonte",
		},
		{
			name:    "duas fontes",
			args:    []string{"--blocker", "b1", "--text", "dado", "--file", filePath, "--author", "ana"},
			wantErr: "exatamente uma fonte",
		},
		{
			name:    "text vazio",
			args:    []string{"--blocker", "b1", "--text", "   ", "--author", "ana"},
			wantErr: "--text não pode ser vazio",
		},
		{
			name:    "file vazio",
			args:    []string{"--blocker", "b1", "--file", "   ", "--author", "ana"},
			wantErr: "--file não pode ser vazio",
		},
		{
			name:    "sem blocker",
			args:    []string{"--text", "dado", "--author", "ana"},
			wantErr: "--blocker",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			before, err := os.ReadFile(runPath)
			if err != nil {
				t.Fatal(err)
			}
			args := append([]string{"--root", root, "evidence", run.ID}, tc.args...)
			_, err = runCLI(t, "", args...)
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("erro = %v; esperado conter %q", err, tc.wantErr)
			}
			after, err := os.ReadFile(runPath)
			if err != nil {
				t.Fatal(err)
			}
			if string(before) != string(after) {
				t.Fatalf("erro de flag mutou run.json:\nantes=%s\ndepois=%s", before, after)
			}
		})
	}
}
