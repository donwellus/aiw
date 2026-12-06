package daemonrestart

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/control"
	"github.com/donwellus/aiw/internal/daemonstart"
)

func restartTestConfig(t *testing.T) *config.Config {
	t.Helper()
	root := t.TempDir()
	return &config.Config{
		Root:          root,
		Path:          filepath.Join(root, ".aiw", "config.yaml"),
		DefaultSource: "folder",
		Defaults: config.Defaults{
			Workers:        3,
			ControlWorkers: 1,
			Interval:       config.Duration(30 * time.Second),
			BudgetUSD:      5,
		},
		Engines: map[string]config.EngineConfig{
			"claude":   {Driver: "claude"},
			"opencode": {Driver: "opencode"},
		},
		Sources: map[string]config.SourceConfig{
			"folder": {Driver: "folder", Path: "./tasks"},
			"github": {Driver: "github", Repo: "owner/repo"},
		},
	}
}

func testDaemonInfo(args ...string) control.DaemonInfo {
	return control.DaemonInfo{
		PID:     123,
		Binary:  "/usr/local/bin/aiw",
		Args:    args,
		WorkDir: "/tmp/project",
		LogPath: "/tmp/aiw.log",
	}
}

func argValue(args []string, name string) (string, bool) {
	for i := 0; i < len(args); i++ {
		if args[i] == name && i+1 < len(args) {
			return args[i+1], true
		}
		if strings.HasPrefix(args[i], name+"=") {
			return strings.TrimPrefix(args[i], name+"="), true
		}
	}
	return "", false
}

func TestResolveBase(t *testing.T) {
	spec, err := resolveBase(control.DaemonInfo{
		PID:     123,
		Binary:  "/usr/local/bin/aiw",
		Args:    []string{"daemon", "--workers", "3"},
		WorkDir: "/tmp/project",
		LogPath: "/tmp/aiw.log",
	})
	if err != nil {
		t.Fatal(err)
	}
	if spec.Binary != "/usr/local/bin/aiw" || len(spec.Args) != 3 || spec.WorkDir != "/tmp/project" || spec.LogPath != "/tmp/aiw.log" {
		t.Fatalf("spec = %+v", spec)
	}
}

func TestBuildRestartPlanUsesConfigOverOldArgs(t *testing.T) {
	cfg := restartTestConfig(t)
	info := testDaemonInfo("--root", "/old", "--config", "/old/cfg", "daemon", "--workers", "1", "--interval", "5s", "--engine", "claude", "--source", "github")

	plan, err := BuildRestartPlan(cfg, info, daemonstart.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if plan.Workers != 3 {
		t.Fatalf("workers = %d", plan.Workers)
	}
	if value, _ := argValue(plan.NewArgs, "--workers"); value != "3" {
		t.Fatalf("new_args workers = %q: %v", value, plan.NewArgs)
	}
	if value, _ := argValue(plan.NewArgs, "--interval"); value != "30s" {
		t.Fatalf("new_args interval = %q: %v", value, plan.NewArgs)
	}
	if value, _ := argValue(plan.NewArgs, "--source"); value != "folder" {
		t.Fatalf("new_args source = %q: %v", value, plan.NewArgs)
	}
	if strings.Contains(strings.Join(plan.NewArgs, " "), "--engine") {
		t.Fatalf("new_args não deveria conter --engine: %v", plan.NewArgs)
	}
	if value, _ := argValue(plan.OldArgs, "--workers"); value != "1" {
		t.Fatalf("old_args deveria preservar workers 1: %v", plan.OldArgs)
	}
	for _, want := range []string{"--root " + cfg.Root, "--config " + cfg.Path, "daemon"} {
		if !strings.Contains(strings.Join(plan.NewArgs, " "), want) {
			t.Fatalf("new_args sem %q: %v", want, plan.NewArgs)
		}
	}
	for _, flag := range []string{"--root", "--config"} {
		if strings.Count(strings.Join(plan.NewArgs, " "), flag) != 1 {
			t.Fatalf("%s duplicado: %v", flag, plan.NewArgs)
		}
	}
	if strings.Count(strings.Join(plan.NewArgs, " "), " daemon ") != 1 {
		t.Fatalf("subcomando daemon duplicado: %v", plan.NewArgs)
	}
}

func TestBuildRestartPlanOverridesBeatConfig(t *testing.T) {
	cfg := restartTestConfig(t)
	info := testDaemonInfo("daemon", "--workers", "1")

	plan, err := BuildRestartPlan(cfg, info, daemonstart.Options{
		Workers:   5,
		Interval:  10 * time.Second,
		Source:    "github",
		BudgetUSD: 2.5,
		MaxTasks:  4,
		Force:     true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if plan.Workers != 5 {
		t.Fatalf("workers = %d", plan.Workers)
	}
	for flag, want := range map[string]string{
		"--workers":   "5",
		"--interval":  "10s",
		"--source":    "github",
		"--budget":    "2.5",
		"--max-tasks": "4",
	} {
		if value, ok := argValue(plan.NewArgs, flag); !ok || value != want {
			t.Fatalf("%s = %q ok=%v: %v", flag, value, ok, plan.NewArgs)
		}
	}
	if !strings.Contains(strings.Join(plan.NewArgs, " "), "--force") {
		t.Fatalf("new_args sem --force: %v", plan.NewArgs)
	}
}

func TestBuildRestartPlanEngineOnlyWithOverride(t *testing.T) {
	cfg := restartTestConfig(t)
	info := testDaemonInfo("daemon", "--workers", "1")

	plan, err := BuildRestartPlan(cfg, info, daemonstart.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(strings.Join(plan.NewArgs, " "), "--engine") {
		t.Fatalf("new_args não deveria conter --engine: %v", plan.NewArgs)
	}
	plan, err = BuildRestartPlan(cfg, info, daemonstart.Options{Engine: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(plan.NewArgs, " ")
	if strings.Count(joined, "--engine") != 1 || !strings.Contains(joined, "--engine claude") {
		t.Fatalf("new_args = %v", plan.NewArgs)
	}
}

func TestBuildRestartPlanPreservesUnmanagedFlags(t *testing.T) {
	cfg := restartTestConfig(t)
	info := testDaemonInfo(
		"--root", "/old", "--config", "/old/cfg", "daemon",
		"--workers", "1", "--interval", "5s",
		"--repo", "/repo", "--auto", "--no-write-back",
		"--status-addr", "127.0.0.1:8787", "--webhook-addr", "127.0.0.1:8788",
		"--drain-timeout", "1m", "--pause-poll", "5s",
	)

	plan, err := BuildRestartPlan(cfg, info, daemonstart.Options{Source: "github"})
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(plan.NewArgs, " ")
	for _, want := range []string{
		"--repo /repo", "--auto", "--no-write-back",
		"--status-addr 127.0.0.1:8787", "--webhook-addr 127.0.0.1:8788",
		"--drain-timeout 1m", "--pause-poll 5s",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("new_args sem %q: %v", want, plan.NewArgs)
		}
	}
	if strings.Contains(joined, "/old") {
		t.Fatalf("new_args não deveria preservar root/config antigos: %v", plan.NewArgs)
	}
	if strings.Count(joined, "--root") != 1 || strings.Count(joined, " daemon ") != 1 {
		t.Fatalf("prefixo não reconstruído uma única vez: %v", plan.NewArgs)
	}
}

func TestBuildRestartPlanInvalidOverride(t *testing.T) {
	cfg := restartTestConfig(t)
	info := testDaemonInfo("daemon", "--workers", "1")
	cases := map[string]daemonstart.Options{
		"workers":   {Workers: -1},
		"interval":  {Interval: -time.Second},
		"budget":    {BudgetUSD: -1},
		"max-tasks": {MaxTasks: -1},
		"source":    {Source: "inexistente"},
		"engine":    {Engine: "inexistente"},
	}
	for name, overrides := range cases {
		if _, err := BuildRestartPlan(cfg, info, overrides); err == nil {
			t.Fatalf("%s inválido deveria falhar", name)
		}
	}
}

func TestRunInvalidOverrideDoesNotSignal(t *testing.T) {
	cfg := restartTestConfig(t)
	helper := exec.Command("sleep", "30")
	if err := helper.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = helper.Process.Kill()
		_, _ = helper.Process.Wait()
	}()
	info := control.DaemonInfo{
		PID:       helper.Process.Pid,
		StartedAt: time.Now().UTC(),
		Workers:   1,
		Binary:    "/usr/local/bin/aiw",
		Args:      []string{"daemon", "--workers", "1"},
		WorkDir:   cfg.Root,
	}
	if err := control.WriteDaemonInfo(cfg, info); err != nil {
		t.Fatal(err)
	}

	err := Run(cfg, "invalid-override", time.Second, daemonstart.Options{Workers: -1})
	if err == nil {
		t.Fatal("override inválido deveria falhar")
	}
	state, ok := Latest(cfg)
	if !ok || state.Status != "failed" {
		t.Fatalf("state = %+v ok=%v", state, ok)
	}
	if _, err := os.Stat(filepath.Join(cfg.DataDir(), "control", "restart.lock")); !os.IsNotExist(err) {
		t.Fatalf("lock deveria ter sido liberado: %v", err)
	}
	if err := syscall.Kill(helper.Process.Pid, 0); err != nil {
		t.Fatalf("processo auxiliar não deveria receber sinal: %v", err)
	}
}

func TestRunFailsWithoutDaemonAndReleasesLock(t *testing.T) {
	cfg := &config.Config{Root: t.TempDir()}
	err := Run(cfg, "restart-test", time.Second, daemonstart.Options{})
	if err == nil {
		t.Fatal("restart sem daemon deveria falhar")
	}
	state, ok := Latest(cfg)
	if !ok || state.Status != "failed" {
		t.Fatalf("state = %+v ok=%v", state, ok)
	}
	if _, err := os.Stat(filepath.Join(cfg.DataDir(), "control", "restart.lock")); !os.IsNotExist(err) {
		t.Fatalf("lock deveria ter sido liberado: %v", err)
	}
}

func TestLatestStateAuditFields(t *testing.T) {
	cfg := restartTestConfig(t)
	plan, err := BuildRestartPlan(cfg, testDaemonInfo("daemon", "--workers", "1"), daemonstart.Options{})
	if err != nil {
		t.Fatal(err)
	}
	state := State{
		ID:        "audit",
		Status:    "succeeded",
		OldArgs:   plan.OldArgs,
		NewArgs:   plan.NewArgs,
		Workers:   plan.Workers,
		StartedAt: time.Now().UTC(),
	}
	if err := writeState(cfg, state); err != nil {
		t.Fatal(err)
	}
	got, ok := Latest(cfg)
	if !ok || len(got.OldArgs) == 0 || len(got.NewArgs) == 0 || got.Workers != 3 {
		t.Fatalf("latest = %+v ok=%v", got, ok)
	}
	if err := appendAuditLog(cfg, state.ID, plan); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(LogPath(cfg, state.ID))
	if err != nil {
		t.Fatal(err)
	}
	log := string(data)
	for _, want := range []string{"old_args=", "new_args=", "workers=3"} {
		if !strings.Contains(log, want) {
			t.Fatalf("log sem %q: %s", want, log)
		}
	}
}
