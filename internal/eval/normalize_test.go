package eval

import (
	"testing"

	"github.com/donwellus/aiw/internal/config"
)

func TestNormalizeEvalCaseConfig(t *testing.T) {
	enabled := true
	base := &config.Config{
		Root: t.TempDir(),
		Tasks: &config.SourceConfig{
			Driver: "folder",
			Path:   "./base-tasks",
		},
		Codebase: config.CodebaseConfig{
			Path:         "base",
			TestCommands: []string{"false"},
		},
		Sources: map[string]config.SourceConfig{
			"base": {Driver: "folder", Path: "./base-tasks"},
		},
		DefaultSource: "base",
		Workspace: config.WorkspaceConfig{
			DefaultRepo:  "base-repo",
			TestCommands: []string{"false"},
		},
		Delivery: config.DeliveryConfig{
			Mode: "pr",
			PR:   &enabled,
		},
		Warnings: []string{"warning herdado"},
	}
	repo := t.TempDir()
	cfg, err := caseConfig(base, t.TempDir(), repo, 0)
	if err != nil {
		t.Fatalf("caseConfig: %v", err)
	}
	if cfg.DefaultSource != "eval" {
		t.Fatalf("default_source = %q", cfg.DefaultSource)
	}
	if len(cfg.Sources) != 1 {
		t.Fatalf("sources = %+v", cfg.Sources)
	}
	if cfg.Tasks == nil {
		t.Fatal("Tasks nil")
	}
	if cfg.Codebase.Path != repo {
		t.Fatalf("codebase.path = %q, esperado %q", cfg.Codebase.Path, repo)
	}
	if len(cfg.Codebase.TestCommands) != 0 {
		t.Fatalf("codebase.test_commands herdado: %v", cfg.Codebase.TestCommands)
	}
	if cfg.Workspace.TestCommands != nil {
		t.Fatalf("workspace.test_commands herdado: %v", cfg.Workspace.TestCommands)
	}
	if cfg.Workspace.DefaultRepo != "" {
		t.Fatalf("workspace.default_repo herdado: %q", cfg.Workspace.DefaultRepo)
	}
	if cfg.Delivery.Mode != "auto" {
		t.Fatalf("delivery.mode = %q", cfg.Delivery.Mode)
	}
	if cfg.Delivery.PR != nil {
		t.Fatalf("delivery.pr herdado: %v", *cfg.Delivery.PR)
	}
	for _, warning := range cfg.Warnings {
		if warning == "warning herdado" {
			t.Fatalf("warning herdado não foi limpo: %v", cfg.Warnings)
		}
	}
}
