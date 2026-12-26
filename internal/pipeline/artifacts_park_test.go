package pipeline

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/donwellus/aiw/internal/config"
)

func newParkTestPipeline(t *testing.T) (*Pipeline, *config.Config) {
	t.Helper()
	cfg := &config.Config{
		Root:      t.TempDir(),
		Telemetry: config.TelemetryConfig{Provider: "noop"},
	}
	return New(cfg), cfg
}

func newParkTestRun(t *testing.T, p *Pipeline, id string) (*RunState, string) {
	t.Helper()
	worktree := t.TempDir()
	run := &RunState{ID: id, Worktree: worktree, Repo: worktree}
	runDir := p.runDir(run)
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		t.Fatal(err)
	}
	return run, runDir
}

func writeArtifact(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
}

func readFileString(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("lendo %s: %v", path, err)
	}
	return string(data)
}

func TestParkWorkArtifactsNoArtifactsIsNoop(t *testing.T) {
	t.Parallel()
	p, _ := newParkTestPipeline(t)
	run, runDir := newParkTestRun(t, p, "run-park-noop")
	restore, err := p.parkWorkArtifacts(run)
	if err != nil {
		t.Fatalf("parkWorkArtifacts: %v", err)
	}
	if err := restore(); err != nil {
		t.Fatalf("restore: %v", err)
	}
	for _, path := range []string{parkedArtifactsPath(runDir), parkedArtifactsMarkerPath(runDir)} {
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("no-op não deveria criar %s: %v", path, err)
		}
	}
}

func TestParkAndRestorePreservesContentAndPermissions(t *testing.T) {
	t.Parallel()
	p, _ := newParkTestPipeline(t)
	run, runDir := newParkTestRun(t, p, "run-park-perms")
	src := filepath.Join(run.Worktree, ArtifactsDirName)
	writeArtifact(t, filepath.Join(src, "spec.md"), "spec\n", 0o640)
	writeArtifact(t, filepath.Join(src, "nested", "data.json"), `{"x":1}`+"\n", 0o600)
	if err := os.Chmod(filepath.Join(src, "nested"), 0o750); err != nil {
		t.Fatal(err)
	}

	restore, err := p.parkWorkArtifacts(run)
	if err != nil {
		t.Fatalf("parkWorkArtifacts: %v", err)
	}
	if _, err := os.Stat(src); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("origem deveria ter sido estacionada: %v", err)
	}
	parked := parkedArtifactsPath(runDir)
	if got := readFileString(t, filepath.Join(parked, "spec.md")); got != "spec\n" {
		t.Fatalf("conteúdo estacionado = %q", got)
	}
	if data, err := os.ReadFile(parkedArtifactsMarkerPath(runDir)); err != nil {
		t.Fatalf("marcador ausente: %v", err)
	} else if !bytes.HasSuffix(data, []byte("\n")) || !json.Valid(data) {
		t.Fatalf("marcador sem newline/JSON válido: %q", data)
	}
	if err := restore(); err != nil {
		t.Fatalf("restore: %v", err)
	}
	if got := readFileString(t, filepath.Join(src, "spec.md")); got != "spec\n" {
		t.Fatalf("conteúdo restaurado = %q", got)
	}
	if got := readFileString(t, filepath.Join(src, "nested", "data.json")); got != `{"x":1}`+"\n" {
		t.Fatalf("conteúdo aninhado restaurado = %q", got)
	}
	info, err := os.Stat(filepath.Join(src, "nested", "data.json"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("permissão restaurada = %o; esperado 600", info.Mode().Perm())
	}
	dirInfo, err := os.Stat(filepath.Join(src, "nested"))
	if err != nil {
		t.Fatal(err)
	}
	if dirInfo.Mode().Perm() != 0o750 {
		t.Fatalf("permissão de diretório restaurada = %o; esperado 750", dirInfo.Mode().Perm())
	}
	for _, path := range []string{parked, parkedArtifactsMarkerPath(runDir)} {
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("resíduo após restauração em %s: %v", path, err)
		}
	}
	if err := RestoreParkedArtifacts(runDir, run.Worktree); err != nil {
		t.Fatalf("restauração idempotente: %v", err)
	}
	if got := readFileString(t, filepath.Join(src, "spec.md")); got != "spec\n" {
		t.Fatalf("conteúdo alterado em restauração repetida = %q", got)
	}
}

func TestParkAndRestoreFallbackCrossFilesystem(t *testing.T) {
	oldRename := artifactsRename
	artifactsRename = func(oldPath, newPath string) error {
		return &os.LinkError{Op: "rename", Old: oldPath, New: newPath, Err: syscall.EXDEV}
	}
	t.Cleanup(func() { artifactsRename = oldRename })

	p, _ := newParkTestPipeline(t)
	run, runDir := newParkTestRun(t, p, "run-park-exdev")
	src := filepath.Join(run.Worktree, ArtifactsDirName)
	writeArtifact(t, filepath.Join(src, "spec.md"), "conteúdo preservado\n", 0o640)

	restore, err := p.parkWorkArtifacts(run)
	if err != nil {
		t.Fatalf("parkWorkArtifacts com EXDEV: %v", err)
	}
	if _, err := os.Stat(src); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("origem deveria ter sido removida após cópia verificada: %v", err)
	}
	if got := readFileString(t, filepath.Join(parkedArtifactsPath(runDir), "spec.md")); got != "conteúdo preservado\n" {
		t.Fatalf("cópia estacionada = %q", got)
	}
	if err := restore(); err != nil {
		t.Fatalf("restore com EXDEV: %v", err)
	}
	if got := readFileString(t, filepath.Join(src, "spec.md")); got != "conteúdo preservado\n" {
		t.Fatalf("restauração com EXDEV = %q", got)
	}
	if _, err := os.Stat(parkedArtifactsMarkerPath(runDir)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("marcador residual: %v", err)
	}
}

func TestRestoreParkedArtifactsCrashRecovery(t *testing.T) {
	t.Parallel()
	t.Run("marcador sem estacionado preserva origem", func(t *testing.T) {
		p, _ := newParkTestPipeline(t)
		run, runDir := newParkTestRun(t, p, "run-crash-planned")
		src := filepath.Join(run.Worktree, ArtifactsDirName)
		writeArtifact(t, filepath.Join(src, "spec.md"), "origem\n", 0o644)
		if err := writeArtifactsParkMarker(runDir, artifactsParkMarker{
			Worktree:  run.Worktree,
			ParkedDir: parkedArtifactsPath(runDir),
			State:     parkStatePlanned,
		}); err != nil {
			t.Fatal(err)
		}
		if err := RestoreParkedArtifacts(runDir, run.Worktree); err != nil {
			t.Fatal(err)
		}
		if got := readFileString(t, filepath.Join(src, "spec.md")); got != "origem\n" {
			t.Fatalf("origem alterada = %q", got)
		}
		if _, err := os.Stat(parkedArtifactsMarkerPath(runDir)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("marcador residual: %v", err)
		}
	})

	t.Run("estacionado sem origem restaura", func(t *testing.T) {
		p, _ := newParkTestPipeline(t)
		run, runDir := newParkTestRun(t, p, "run-crash-parked-only")
		writeArtifact(t, filepath.Join(parkedArtifactsPath(runDir), "spec.md"), "estacionado\n", 0o644)
		if err := RestoreParkedArtifacts(runDir, run.Worktree); err != nil {
			t.Fatal(err)
		}
		if got := readFileString(t, filepath.Join(run.Worktree, ArtifactsDirName, "spec.md")); got != "estacionado\n" {
			t.Fatalf("conteúdo restaurado = %q", got)
		}
		if _, err := os.Stat(parkedArtifactsPath(runDir)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("estacionado residual: %v", err)
		}
	})

	t.Run("ambos presentes mescla sem perda", func(t *testing.T) {
		p, _ := newParkTestPipeline(t)
		run, runDir := newParkTestRun(t, p, "run-crash-both")
		src := filepath.Join(run.Worktree, ArtifactsDirName)
		parked := parkedArtifactsPath(runDir)
		writeArtifact(t, filepath.Join(src, "same.md"), "igual\n", 0o644)
		writeArtifact(t, filepath.Join(src, "only-work.txt"), "worktree\n", 0o644)
		writeArtifact(t, filepath.Join(src, "conflict.md"), "versão-worktree\n", 0o644)
		writeArtifact(t, filepath.Join(src, "conflict.md.recovered"), "recovered antigo\n", 0o644)
		writeArtifact(t, filepath.Join(parked, "same.md"), "igual\n", 0o640)
		writeArtifact(t, filepath.Join(parked, "only-parked.txt"), "estacionado\n", 0o600)
		writeArtifact(t, filepath.Join(parked, "conflict.md"), "versão-estacionada\n", 0o640)
		if err := writeArtifactsParkMarker(runDir, artifactsParkMarker{
			Worktree:  run.Worktree,
			ParkedDir: parked,
			State:     parkStateRestoring,
		}); err != nil {
			t.Fatal(err)
		}
		if err := RestoreParkedArtifacts(runDir, run.Worktree); err != nil {
			t.Fatal(err)
		}
		if got := readFileString(t, filepath.Join(src, "same.md")); got != "igual\n" {
			t.Fatalf("same.md = %q", got)
		}
		if got := readFileString(t, filepath.Join(src, "only-work.txt")); got != "worktree\n" {
			t.Fatalf("only-work.txt = %q", got)
		}
		if got := readFileString(t, filepath.Join(src, "only-parked.txt")); got != "estacionado\n" {
			t.Fatalf("only-parked.txt = %q", got)
		}
		if got := readFileString(t, filepath.Join(src, "conflict.md")); got != "versão-worktree\n" {
			t.Fatalf("conflict.md deveria manter versão da worktree: %q", got)
		}
		if got := readFileString(t, filepath.Join(src, "conflict.md.recovered-2")); got != "versão-estacionada\n" {
			t.Fatalf("versão estacionada não preservada no sibling livre: %q", got)
		}
		if got := readFileString(t, filepath.Join(src, "conflict.md.recovered")); got != "recovered antigo\n" {
			t.Fatalf("recovered existente sobrescrito: %q", got)
		}
		if _, err := os.Stat(parked); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("estacionado residual: %v", err)
		}
		if _, err := os.Stat(parkedArtifactsMarkerPath(runDir)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("marcador residual: %v", err)
		}
	})

	t.Run("somente marcador limpa", func(t *testing.T) {
		p, _ := newParkTestPipeline(t)
		run, runDir := newParkTestRun(t, p, "run-crash-marker-only")
		if err := writeArtifactsParkMarker(runDir, artifactsParkMarker{
			Worktree:  run.Worktree,
			ParkedDir: parkedArtifactsPath(runDir),
			State:     parkStatePlanned,
		}); err != nil {
			t.Fatal(err)
		}
		if err := RestoreParkedArtifacts(runDir, run.Worktree); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(parkedArtifactsMarkerPath(runDir)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("marcador residual: %v", err)
		}
	})

	t.Run("worktree ausente mantém recuperação", func(t *testing.T) {
		p, _ := newParkTestPipeline(t)
		run, runDir := newParkTestRun(t, p, "run-crash-no-worktree")
		parked := parkedArtifactsPath(runDir)
		writeArtifact(t, filepath.Join(parked, "spec.md"), "guardado\n", 0o644)
		if err := writeArtifactsParkMarker(runDir, artifactsParkMarker{
			Worktree:  run.Worktree,
			ParkedDir: parked,
			State:     parkStateParked,
		}); err != nil {
			t.Fatal(err)
		}
		if err := os.RemoveAll(run.Worktree); err != nil {
			t.Fatal(err)
		}
		if err := RestoreParkedArtifacts(runDir, run.Worktree); err == nil {
			t.Fatal("restauração deveria falhar com worktree ausente")
		}
		if got := readFileString(t, filepath.Join(parked, "spec.md")); got != "guardado\n" {
			t.Fatalf("artefato estacionado perdido = %q", got)
		}
		if _, err := os.Stat(parkedArtifactsMarkerPath(runDir)); err != nil {
			t.Fatalf("marcador deveria permanecer: %v", err)
		}
	})
}

func TestResumeRestoresParkedArtifactsBeforeContinuing(t *testing.T) {
	t.Parallel()
	p, _ := newParkTestPipeline(t)
	run, runDir := newParkTestRun(t, p, "run-resume-restore")
	run.Status = "needs_input"
	if err := saveRun(run, runDir); err != nil {
		t.Fatal(err)
	}
	writeArtifact(t, filepath.Join(parkedArtifactsPath(runDir), ReviewCheckpointsFile),
		`{"version":2,"entries":[{"round":0,"files":["a.txt"],"hash":"h","content":"ok"}]}`+"\n", 0o644)
	if err := writeArtifactsParkMarker(runDir, artifactsParkMarker{
		Worktree:  run.Worktree,
		ParkedDir: parkedArtifactsPath(runDir),
		State:     parkStateParked,
	}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if _, err := p.Resume(context.Background(), run.ID, Options{}); err == nil {
			t.Fatal("Resume deveria recusar run needs_input sem AllowNeedsInput")
		}
		restored := filepath.Join(run.Worktree, ArtifactsDirName, ReviewCheckpointsFile)
		if data := readFileString(t, restored); !strings.Contains(data, `"content":"ok"`) {
			t.Fatalf("checkpoint restaurado = %q", data)
		}
		if _, err := os.Stat(parkedArtifactsPath(runDir)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("estacionado residual na tentativa %d: %v", i, err)
		}
		if _, err := os.Stat(parkedArtifactsMarkerPath(runDir)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("marcador residual na tentativa %d: %v", i, err)
		}
	}
}

func TestPipelineJSONFilesEndWithNewline(t *testing.T) {
	t.Parallel()
	p, _ := newParkTestPipeline(t)
	run, runDir := newParkTestRun(t, p, "run-json-newline")
	run.Status = "paused"

	assertFile := func(name, path string) {
		t.Helper()
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("lendo %s: %v", name, err)
		}
		if !bytes.HasSuffix(data, []byte("\n")) || bytes.HasSuffix(data, []byte("\n\n")) {
			t.Fatalf("%s não termina com exatamente um newline: %q", name, data)
		}
		if !json.Valid(data) {
			t.Fatalf("%s não é JSON válido: %q", name, data)
		}
	}

	if err := writeJSON(filepath.Join(runDir, "task.json"), map[string]any{"id": "t1"}); err != nil {
		t.Fatal(err)
	}
	assertFile("task.json", filepath.Join(runDir, "task.json"))
	if err := saveRun(run, runDir); err != nil {
		t.Fatal(err)
	}
	assertFile("run.json", filepath.Join(runDir, "run.json"))
	store := reviewCheckpointStore{}
	putReviewCheckpoint(&store, 0, []string{"a.txt"}, "h", "conteúdo")
	if err := p.saveReviewCheckpoints(run, store); err != nil {
		t.Fatal(err)
	}
	assertFile("review-checkpoints.json", reviewCheckpointsPath(run))
	if err := p.saveReviewState(run, reviewState{Version: 1, Round: 1, Tree: "t"}); err != nil {
		t.Fatal(err)
	}
	assertFile("review-state.json", reviewStateWorkPath(run))
}

func TestLoadReviewCheckpointsConsidersParkedAndMirror(t *testing.T) {
	t.Parallel()
	p, _ := newParkTestPipeline(t)
	run, runDir := newParkTestRun(t, p, "run-checkpoint-candidates")
	store := reviewCheckpointStore{Version: reviewCheckpointVersion}
	putReviewCheckpoint(&store, 1, []string{"a.txt"}, "hash-a", "conteúdo")
	data, err := json.MarshalIndent(store, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	data = append(data, '\n')
	legacyPath := reviewCheckpointsPath(run)
	writeArtifact(t, legacyPath, string(data), 0o644)
	if loaded := p.loadReviewCheckpoints(run); len(loaded.Entries) != 1 || loaded.Entries[0].Hash != "hash-a" {
		t.Fatalf("checkpoint legado na worktree não lido: %+v", loaded)
	}
	if err := os.Remove(legacyPath); err != nil {
		t.Fatal(err)
	}
	parkedPath := parkedArtifactPath(runDir, ReviewCheckpointsFile)
	writeArtifact(t, parkedPath, string(data), 0o644)
	if loaded := p.loadReviewCheckpoints(run); len(loaded.Entries) != 1 || loaded.Entries[0].Hash != "hash-a" {
		t.Fatalf("checkpoint estacionado não lido: %+v", loaded)
	}
	if err := os.Remove(parkedPath); err != nil {
		t.Fatal(err)
	}
	mirrorPath := filepath.Join(runDir, ReviewCheckpointsFile)
	writeArtifact(t, mirrorPath, string(data), 0o644)
	if loaded := p.loadReviewCheckpoints(run); len(loaded.Entries) != 1 || loaded.Entries[0].Hash != "hash-a" {
		t.Fatalf("checkpoint espelhado não lido: %+v", loaded)
	}
}
