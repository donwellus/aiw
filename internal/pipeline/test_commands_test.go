package pipeline

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/telemetry"
)

func TestRunTestsUsesCodebaseTestCommands(t *testing.T) {
	t.Parallel()
	cfg := &config.Config{
		Root:      t.TempDir(),
		Codebase:  config.CodebaseConfig{TestCommands: []string{"printf ran > test-ran.txt"}},
		Telemetry: config.TelemetryConfig{Provider: "noop"},
		Defaults:  config.Defaults{Timeout: config.Duration(time.Minute)},
	}
	p := New(cfg)
	trace := p.Telemetry.Start(context.Background(), telemetry.TraceInfo{ID: "run-tests"})
	worktree := t.TempDir()
	run := &RunState{ID: "run-tests", Worktree: worktree, Repo: worktree}

	ok, log, err := p.runTests(context.Background(), run, trace)
	if err != nil {
		t.Fatalf("runTests: %v", err)
	}
	if !ok {
		t.Fatalf("runTests falhou: %s", log)
	}
	data, err := os.ReadFile(filepath.Join(worktree, "test-ran.txt"))
	if err != nil {
		t.Fatalf("comando de codebase.test_commands não executou: %v", err)
	}
	if strings.TrimSpace(string(data)) != "ran" {
		t.Fatalf("conteúdo = %q", data)
	}
	if !strings.Contains(log, "$ printf ran > test-ran.txt") {
		t.Fatalf("log não registra o comando:\n%s", log)
	}
	if !strings.Contains(log, "[ok]") {
		t.Fatalf("log sem confirmação:\n%s", log)
	}

	p.Cfg.Codebase.TestCommands = nil
	ok, log, err = p.runTests(context.Background(), run, trace)
	if err != nil {
		t.Fatalf("runTests sem comando: %v", err)
	}
	if !ok {
		t.Fatalf("runTests sem comando deveria ser ok:\n%s", log)
	}
	if !strings.Contains(log, "codebase.test_commands") {
		t.Fatalf("mensagem deveria citar codebase.test_commands:\n%s", log)
	}
}

func TestPromptDataUsesCodebaseTestCommands(t *testing.T) {
	t.Parallel()
	commands := []string{"go test ./...", "go vet ./..."}
	cfg := &config.Config{
		Root:     t.TempDir(),
		Codebase: config.CodebaseConfig{TestCommands: commands},
		Workspace: config.WorkspaceConfig{
			TestCommands: []string{"comando legado"},
		},
	}
	p := New(cfg)
	run := &RunState{ID: "run-prompt", Repo: "repo", Worktree: "worktree"}
	data := p.promptData(run)
	if !reflect.DeepEqual(data.TestCommands, commands) {
		t.Fatalf("promptData.TestCommands = %v, esperado %v", data.TestCommands, commands)
	}
}
