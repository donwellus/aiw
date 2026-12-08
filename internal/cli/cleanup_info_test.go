package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/clean"
	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/state"
)

const cleanupJSON = `{
  "updated_at": "2026-12-08T12:00:00Z",
  "trigger": "on_success",
  "run_id": "run-1",
  "dry_run": false,
  "summary": {"runs": 1, "worktrees_removed": 1, "branches_deleted": 1},
  "actions": []
}
`

func writeCleanupRecord(t *testing.T, root string) {
	t.Helper()
	path := filepath.Join(root, ".aiw", "control", "cleanup.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(cleanupJSON), 0o644); err != nil {
		t.Fatal(err)
	}
}

func cleanupDoctorConfig() string {
	return strings.Replace(doctorCodebaseConfig,
		"delivery:\n  mode: local\n",
		"delivery:\n  mode: local\ncleanup:\n  enabled: true\n  on_success: false\n  interval: 5m\n  keep_branches: true\n  force: true\n", 1)
}

func TestDoctorCleanupShowsConfigAndLast(t *testing.T) {
	root := writeCLIConfig(t, cleanupDoctorConfig())
	initGitRepo(t, root)
	writeCleanupRecord(t, root)

	out, err := executeRoot(t, "--root", root, "doctor")
	if err != nil {
		t.Fatalf("doctor: %v\n%s", err, out)
	}
	for _, fragment := range []string{
		"cleanup: enabled=true on_success=false interval=5m keep_branches=true force=true",
		"cleanup último: 2026-12-08T12:00:00Z trigger=on_success dry_run=false worktrees=1 branches=1 skipped=0 erros=0",
		"warn cleanup.force=true",
	} {
		if !strings.Contains(out, fragment) {
			t.Fatalf("doctor sem %q:\n%s", fragment, out)
		}
	}
	if strings.Contains(out, "sem efeito enquanto enabled=false") {
		t.Fatalf("aviso de force não deveria dizer que está sem efeito com enabled=true:\n%s", out)
	}
}

func TestDoctorCleanupForceWarningDisabled(t *testing.T) {
	config := strings.Replace(cleanupDoctorConfig(), "cleanup:\n  enabled: true\n", "cleanup:\n  enabled: false\n", 1)
	root := writeCLIConfig(t, config)
	initGitRepo(t, root)
	out, err := executeRoot(t, "--root", root, "doctor")
	if err != nil {
		t.Fatalf("doctor: %v\n%s", err, out)
	}
	if !strings.Contains(out, "warn cleanup.force=true: a automação pode remover worktrees sujos (sem efeito enquanto enabled=false)") {
		t.Fatalf("doctor deveria indicar force sem efeito com enabled=false:\n%s", out)
	}
}

func TestDoctorCleanupNoResult(t *testing.T) {
	root := writeCLIConfig(t, cleanupDoctorConfig())
	initGitRepo(t, root)
	out, err := executeRoot(t, "--root", root, "doctor")
	if err != nil {
		t.Fatalf("doctor: %v\n%s", err, out)
	}
	if !strings.Contains(out, "cleanup último: nenhum") {
		t.Fatalf("doctor sem 'nenhum':\n%s", out)
	}

	path := filepath.Join(root, ".aiw", "control", "cleanup.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("{invalido"), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err = executeRoot(t, "--root", root, "doctor")
	if err != nil {
		t.Fatalf("doctor com JSON inválido não deveria falhar: %v\n%s", err, out)
	}
	if !strings.Contains(out, "cleanup último: nenhum") {
		t.Fatalf("doctor com JSON inválido deveria mostrar nenhum:\n%s", out)
	}
}

func TestStatusCleanupWithoutActiveTasks(t *testing.T) {
	root := writeCLIConfig(t, doctorCodebaseConfig)
	initGitRepo(t, root)
	out, err := executeRoot(t, "--root", root, "status")
	if err != nil {
		t.Fatalf("status: %v\n%s", err, out)
	}
	for _, fragment := range []string{
		"nenhuma tarefa em andamento",
		"cleanup: enabled=false on_success=true interval=10m keep_branches=false force=false",
		"cleanup último: nenhum",
	} {
		if !strings.Contains(out, fragment) {
			t.Fatalf("status sem %q:\n%s", fragment, out)
		}
	}
}

func TestStatusCleanupWithActiveTasks(t *testing.T) {
	root := writeCLIConfig(t, doctorCodebaseConfig)
	initGitRepo(t, root)
	cfg, err := config.Load(root, "")
	if err != nil {
		t.Fatal(err)
	}
	store, err := state.Open(cfg.StateDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Put(state.TaskRecord{
		Source:    "folder",
		ID:        "task-1",
		Title:     "Tarefa ativa",
		Status:    "running",
		RunID:     "run-1",
		UpdatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	out, err := executeRoot(t, "--root", root, "status")
	if err != nil {
		t.Fatalf("status: %v\n%s", err, out)
	}
	if !strings.Contains(out, "cleanup: enabled=false") || !strings.Contains(out, "cleanup último: nenhum") {
		t.Fatalf("status com tarefas sem cleanup:\n%s", out)
	}
}

func TestCleanCommandFlagsAndRecord(t *testing.T) {
	root := writeCLIConfig(t, doctorCodebaseConfig)
	initGitRepo(t, root)
	out, err := executeRoot(t, "--root", root, "clean",
		"--dry-run", "--force", "--keep-branches", "--skip-superseded",
		"--status", "succeeded", "--json")
	if err != nil {
		t.Fatalf("clean: %v\n%s", err, out)
	}
	var result clean.Result
	if err := json.Unmarshal([]byte(out), &result); err != nil {
		t.Fatalf("JSON inválido: %v\n%s", err, out)
	}
	if !result.DryRun {
		t.Fatalf("dry_run ausente: %+v", result)
	}
	cfg, err := config.Load(root, "")
	if err != nil {
		t.Fatal(err)
	}
	record, ok := clean.ReadRecord(cfg)
	if !ok {
		t.Fatal("clean manual deveria gravar cleanup.json")
	}
	if record.Trigger != "manual" || !record.DryRun {
		t.Fatalf("record manual inesperado: %+v", record)
	}
	if _, err := os.Stat(filepath.Join(root, ".aiw", "worktrees")); err == nil {
		if entries, _ := os.ReadDir(filepath.Join(root, ".aiw", "worktrees")); len(entries) != 0 {
			t.Fatalf("dry-run alterou worktrees: %v", entries)
		}
	}
}

func TestCleanupConfigSummaryInterval(t *testing.T) {
	if got := formatCleanupInterval(0); got != "0" {
		t.Fatalf("0 = %q", got)
	}
	if got := formatCleanupInterval(10 * time.Minute); got != "10m" {
		t.Fatalf("10m = %q", got)
	}
	if got := formatCleanupInterval(90 * time.Second); got != "1m30s" {
		t.Fatalf("90s = %q", got)
	}
}
