package daemonstart

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/worktree"
)

func testConfig() *config.Config {
	return &config.Config{
		Root:          "/tmp/bt-dualboot",
		Path:          "/tmp/bt-dualboot/.aiw/config.yaml",
		DefaultSource: "github",
		Defaults:      config.Defaults{Workers: 2, ControlWorkers: 1},
		Engines: map[string]config.EngineConfig{
			"claude":   {Driver: "claude"},
			"opencode": {Driver: "opencode"},
		},
		Sources: map[string]config.SourceConfig{
			"github": {Driver: "github", Repo: "owner/repo"},
			"folder": {Driver: "folder", Path: "./tasks"},
		},
	}
}

func TestBuildSpecRejectsAIWWorktree(t *testing.T) {
	repo := t.TempDir()
	runGitTest(t, repo, "init", "-b", "main")
	runGitTest(t, repo, "config", "user.email", "test@example.com")
	runGitTest(t, repo, "config", "user.name", "Test")
	if err := os.WriteFile(filepath.Join(repo, "README.md"), []byte("# repo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, repo, "add", "-A")
	runGitTest(t, repo, "commit", "-m", "initial")
	wt, err := worktree.Create(context.Background(), repo, filepath.Join(repo, ".aiw"), "run-daemon", "")
	if err != nil {
		t.Fatal(err)
	}
	cfg := testConfig()
	cfg.Root = wt.Path
	cfg.Path = filepath.Join(wt.Path, ".aiw", "config.yaml")
	_, err = buildSpec(cfg, Options{})
	if err == nil || !strings.Contains(err.Error(), "worktree AIW") {
		t.Fatalf("err = %v", err)
	}
}

func runGitTest(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("git %v: %v: %s", args, err, stderr.String())
	}
}

func TestBuildSpecDefault(t *testing.T) {
	cfg := testConfig()
	spec, err := buildSpec(cfg, Options{})
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(spec.Args, " ")
	for _, want := range []string{
		"--root /tmp/bt-dualboot",
		"--config /tmp/bt-dualboot/.aiw/config.yaml",
		"daemon --workers 2 --control-workers 1 --interval 1m0s --source github",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("args sem %q: %v", want, spec.Args)
		}
	}
}

func TestBuildSpecOptions(t *testing.T) {
	cfg := testConfig()
	spec, err := buildSpec(cfg, Options{
		Workers:        3,
		ControlWorkers: 4,
		Interval:       90 * time.Second,
		Source:         "github",
		Repo:           "/tmp/bt-dualboot",
		Engine:         "opencode",
		BudgetUSD:      3.5,
		MaxTasks:       5,
		AutoApprove:    true,
		NoWriteBack:    true,
		Force:          true,
		StatusAddr:     "127.0.0.1:8788",
		WebhookAddr:    "127.0.0.1:8789",
	})
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(spec.Args, " ")
	for _, want := range []string{
		"--workers 3",
		"--control-workers 4",
		"--interval 1m30s",
		"--source github",
		"--repo /tmp/bt-dualboot",
		"--engine opencode",
		"--budget 3.5",
		"--max-tasks 5",
		"--auto",
		"--no-write-back",
		"--force",
		"--status-addr 127.0.0.1:8788",
		"--webhook-addr 127.0.0.1:8789",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("args sem %q: %v", want, spec.Args)
		}
	}
}

func TestBuildSpecRejectsWebhookForFolder(t *testing.T) {
	cfg := testConfig()
	if _, err := buildSpec(cfg, Options{Source: "folder", WebhookAddr: "127.0.0.1:8789"}); err == nil {
		t.Fatal("webhook em folder deveria falhar")
	}
}

func TestResolveOptionsPrecedence(t *testing.T) {
	base := func() *config.Config {
		cfg := testConfig()
		cfg.Defaults.Workers = 3
		cfg.Defaults.Interval = config.Duration(30 * time.Second)
		cfg.Defaults.BudgetUSD = 5
		return cfg
	}

	t.Run("workers from config and override", func(t *testing.T) {
		cfg := base()
		resolved, err := ResolveOptions(cfg, Options{})
		if err != nil {
			t.Fatal(err)
		}
		if resolved.Workers != 3 {
			t.Fatalf("workers = %d", resolved.Workers)
		}
		resolved, err = ResolveOptions(cfg, Options{Workers: 5})
		if err != nil {
			t.Fatal(err)
		}
		if resolved.Workers != 5 {
			t.Fatalf("workers = %d", resolved.Workers)
		}
		if _, err := ResolveOptions(cfg, Options{Workers: -1}); err == nil {
			t.Fatal("workers negativo deveria falhar")
		}
	})

	t.Run("interval from config and override", func(t *testing.T) {
		cfg := base()
		resolved, err := ResolveOptions(cfg, Options{})
		if err != nil {
			t.Fatal(err)
		}
		if resolved.Interval != 30*time.Second {
			t.Fatalf("interval = %v", resolved.Interval)
		}
		resolved, err = ResolveOptions(cfg, Options{Interval: 10 * time.Second})
		if err != nil {
			t.Fatal(err)
		}
		if resolved.Interval != 10*time.Second {
			t.Fatalf("interval = %v", resolved.Interval)
		}
		cfg.Defaults.Interval = 0
		resolved, err = ResolveOptions(cfg, Options{})
		if err != nil {
			t.Fatal(err)
		}
		if resolved.Interval != time.Minute {
			t.Fatalf("interval default = %v", resolved.Interval)
		}
	})

	t.Run("source", func(t *testing.T) {
		cfg := base()
		resolved, err := ResolveOptions(cfg, Options{})
		if err != nil {
			t.Fatal(err)
		}
		if resolved.Source != "github" {
			t.Fatalf("source = %q", resolved.Source)
		}
		resolved, err = ResolveOptions(cfg, Options{Source: "folder"})
		if err != nil {
			t.Fatal(err)
		}
		if resolved.Source != "folder" {
			t.Fatalf("source = %q", resolved.Source)
		}
		if _, err := ResolveOptions(cfg, Options{Source: "inexistente"}); err == nil {
			t.Fatal("source inexistente deveria falhar")
		}
	})

	t.Run("budget", func(t *testing.T) {
		cfg := base()
		resolved, err := ResolveOptions(cfg, Options{})
		if err != nil {
			t.Fatal(err)
		}
		if resolved.BudgetUSD != 5 {
			t.Fatalf("budget = %v", resolved.BudgetUSD)
		}
		resolved, err = ResolveOptions(cfg, Options{BudgetUSD: 2.5})
		if err != nil {
			t.Fatal(err)
		}
		if resolved.BudgetUSD != 2.5 {
			t.Fatalf("budget = %v", resolved.BudgetUSD)
		}
		if _, err := ResolveOptions(cfg, Options{BudgetUSD: -1}); err == nil {
			t.Fatal("budget negativo deveria falhar")
		}
	})

	t.Run("max tasks and force", func(t *testing.T) {
		cfg := base()
		resolved, err := ResolveOptions(cfg, Options{MaxTasks: 0})
		if err != nil {
			t.Fatal(err)
		}
		if resolved.MaxTasks != 0 || resolved.Force {
			t.Fatalf("resolved = %+v", resolved)
		}
		resolved, err = ResolveOptions(cfg, Options{MaxTasks: 7, Force: true})
		if err != nil {
			t.Fatal(err)
		}
		if resolved.MaxTasks != 7 || !resolved.Force {
			t.Fatalf("resolved = %+v", resolved)
		}
		if _, err := ResolveOptions(cfg, Options{MaxTasks: -1}); err == nil {
			t.Fatal("max-tasks negativo deveria falhar")
		}
	})

	t.Run("engine only with override", func(t *testing.T) {
		cfg := base()
		cfg.Defaults.Engine = "opencode"
		resolved, err := ResolveOptions(cfg, Options{})
		if err != nil {
			t.Fatal(err)
		}
		if resolved.Engine != "" {
			t.Fatalf("engine = %q, esperado vazio", resolved.Engine)
		}
		resolved, err = ResolveOptions(cfg, Options{Engine: "claude"})
		if err != nil {
			t.Fatal(err)
		}
		if resolved.Engine != "claude" {
			t.Fatalf("engine = %q", resolved.Engine)
		}
		if _, err := ResolveOptions(cfg, Options{Engine: "inexistente"}); err == nil {
			t.Fatal("engine inexistente deveria falhar")
		}
	})
}

func TestBuildArgsEngineOnlyWithOverride(t *testing.T) {
	cfg := testConfig()
	args, err := BuildArgs(cfg, Options{Workers: 2, Interval: time.Minute, Source: "github"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(strings.Join(args, " "), "--engine") {
		t.Fatalf("args sem override não deveria conter --engine: %v", args)
	}
	args, err = BuildArgs(cfg, Options{Workers: 2, Interval: time.Minute, Source: "github", Engine: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(args, " ")
	if strings.Count(joined, "--engine") != 1 || !strings.Contains(joined, "--engine claude") {
		t.Fatalf("args = %v", args)
	}
}

func TestBuildSpecControlWorkersValidates(t *testing.T) {
	cfg := testConfig()
	cfg.Defaults.ControlWorkers = 0
	if _, err := buildSpec(cfg, Options{}); err == nil || !strings.Contains(err.Error(), "--control-workers precisa ser >= 1") {
		t.Fatalf("err = %v", err)
	}
	cfg.Defaults.ControlWorkers = 2
	spec, err := buildSpec(cfg, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(spec.Args, " "), "--control-workers 2") {
		t.Fatalf("args sem control-workers: %v", spec.Args)
	}
}

func TestBuildSpecDoesNotEmitDrainTimeout(t *testing.T) {
	cfg := testConfig()
	spec, err := buildSpec(cfg, Options{})
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(spec.Args, " ")
	if strings.Contains(joined, "--drain-timeout") {
		t.Fatalf("BuildArgs não deveria emitir --drain-timeout: %v", spec.Args)
	}
	if !strings.Contains(joined, "--config") {
		t.Fatalf("args deveriam preservar --config: %v", spec.Args)
	}
}

func TestStartRejectsInvalidCustomPrompt(t *testing.T) {
	root := t.TempDir()
	cfg := &config.Config{
		Root:          root,
		DefaultSource: "folder",
		Defaults: config.Defaults{
			Workers:        1,
			ControlWorkers: 1,
			Interval:       config.Duration(time.Minute),
		},
		Sources: map[string]config.SourceConfig{
			"folder": {Driver: "folder", Path: "./tasks"},
		},
	}
	promptsDir := filepath.Join(root, ".aiw", "prompts")
	if err := os.MkdirAll(promptsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	promptPath := filepath.Join(promptsDir, "implement.md")
	if err := os.WriteFile(promptPath, []byte("{{ .NaoExiste }}\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	_, err := Start(context.Background(), cfg, Options{Source: "folder"})
	if err == nil {
		t.Fatal("start com prompt inválido deveria falhar")
	}
	if !strings.Contains(err.Error(), promptPath) || !strings.Contains(err.Error(), "NaoExiste") {
		t.Fatalf("erro sem caminho/motivo: %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(cfg.DataDir(), "daemon.log")); !os.IsNotExist(statErr) {
		t.Fatalf("log não deveria ser criado: %v", statErr)
	}
	if _, statErr := os.Stat(filepath.Join(cfg.DataDir(), "control", "daemon.json")); !os.IsNotExist(statErr) {
		t.Fatalf("daemon.json não deveria ser criado: %v", statErr)
	}
}
