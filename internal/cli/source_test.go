package cli

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/donwellus/aiw/internal/config"
)

const folderCLIConfig = `engines:
  fake: {driver: fake}
defaults:
  engine: fake
telemetry:
  provider: noop
tasks:
  driver: folder
  path: ./tasks
codebase:
  path: .
`

const sampleTaskMarkdown = `---
id: 001
title: Tarefa do snapshot
repo: .
labels: [aiw]
---
Faça algo simples.
`

func newFolderProject(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	for _, dir := range []string{"tasks", "tasks/done", "tasks/failed"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	path := filepath.Join(root, ".aiw", "config.yaml")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(folderCLIConfig), 0o644); err != nil {
		t.Fatal(err)
	}
	return root
}

func TestSourceFlagStrict(t *testing.T) {
	root := newFolderProject(t)
	const wantErr = `fonte "nope" não existe; o tasks deste root é "folder"`

	invalid := [][]string{
		{"list", "--source", "nope"},
		{"run", "--source", "nope", "--task", "001"},
		{"work", "--source", "nope"},
		{"sync", "--source", "nope"},
		{"daemon", "--source", "nope", "--once"},
	}
	for _, args := range invalid {
		t.Run(strings.Join(args, "_"), func(t *testing.T) {
			if _, err := executeRoot(t, append([]string{"--root", root}, args...)...); err == nil {
				t.Fatalf("%v deveria falhar", args)
			} else if !strings.Contains(err.Error(), wantErr) {
				t.Fatalf("erro = %v; esperado %q", err, wantErr)
			}
		})
	}
	if _, err := os.Stat(filepath.Join(root, ".aiw", "state")); !os.IsNotExist(err) {
		t.Fatalf("daemon inválido não deveria criar state: %v", err)
	}

	valid := [][]string{
		{"list", "--source", "folder", "--json"},
		{"work", "--source", "folder", "--dry-run"},
		{"sync", "--source", "folder"},
	}
	for _, args := range valid {
		t.Run("ok_"+strings.Join(args, "_"), func(t *testing.T) {
			if _, err := executeRoot(t, append([]string{"--root", root}, args...)...); err != nil {
				t.Fatalf("%v deveria funcionar: %v", args, err)
			}
		})
	}
}

func TestDaemonStartRejectsInvalidSource(t *testing.T) {
	root := newFolderProject(t)
	_, err := executeRoot(t, "--root", root, "daemon", "start", "--source", "nope")
	if err == nil {
		t.Fatal("daemon start deveria rejeitar --source inválido")
	}
	if !strings.Contains(err.Error(), `fonte "nope" não existe; o tasks deste root é "folder"`) {
		t.Fatalf("erro = %v", err)
	}
	for _, path := range []string{
		filepath.Join(root, ".aiw", "state"),
		filepath.Join(root, ".aiw", "daemon.log"),
	} {
		if _, statErr := os.Stat(path); !os.IsNotExist(statErr) {
			t.Fatalf("%s não deveria existir antes da validação: %v", path, statErr)
		}
	}
}

func TestDaemonRestartRejectsInvalidSource(t *testing.T) {
	root := newFolderProject(t)
	_, err := executeRoot(t, "--root", root, "daemon", "restart", "--source", "nope")
	if err == nil {
		t.Fatal("daemon restart deveria rejeitar --source inválido")
	}
	if !strings.Contains(err.Error(), `fonte "nope" não existe; o tasks deste root é "folder"`) {
		t.Fatalf("erro = %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(root, ".aiw", "restarts")); !os.IsNotExist(statErr) {
		t.Fatalf("restarts não deveria existir: %v", statErr)
	}
}

func TestResolveTaskSourcePrefix(t *testing.T) {
	root := newFolderProject(t)
	taskPath := filepath.Join(root, "tasks", "001.md")
	if err := os.WriteFile(taskPath, []byte(sampleTaskMarkdown), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(root, "")
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	ctx := context.Background()

	for _, arg := range []string{"001", "folder:001", taskPath} {
		t.Run(arg, func(t *testing.T) {
			_, _, task, err := resolveTask(ctx, cfg, "", arg)
			if err != nil {
				t.Fatalf("resolveTask(%q): %v", arg, err)
			}
			if task.ExternalID != "001" {
				t.Fatalf("task = %+v", task)
			}
		})
	}

	_, _, _, err = resolveTask(ctx, cfg, "", "nope:001")
	if err == nil {
		t.Fatal("prefixo inválido deveria falhar")
	}
	if !strings.Contains(err.Error(), `fonte "nope" não existe; o tasks deste root é "folder"`) {
		t.Fatalf("erro = %v", err)
	}
}
