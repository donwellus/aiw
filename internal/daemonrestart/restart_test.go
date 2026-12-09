package daemonrestart

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/control"
	"github.com/donwellus/aiw/internal/daemonevents"
	"github.com/donwellus/aiw/internal/daemonstart"
	"github.com/donwellus/aiw/internal/draining"
	"github.com/donwellus/aiw/internal/pause"
	"github.com/donwellus/aiw/internal/process"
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

func TestFakeDaemonHelper(t *testing.T) {
	if os.Getenv("AIW_FAKE_DAEMON") != "1" {
		return
	}
	root := os.Getenv("AIW_FAKE_ROOT")
	configPath := os.Getenv("AIW_FAKE_CONFIG")
	cfg, err := config.Load(root, configPath)
	if err != nil {
		os.Exit(1)
	}
	data, err := os.ReadFile(cfg.Path)
	if err != nil {
		os.Exit(1)
	}
	sum := sha256.Sum256(data)
	binary := os.Getenv("AIW_FAKE_BINARY")
	if binary == "" {
		binary = os.Args[0]
	}
	info := control.DaemonInfo{
		PID:        os.Getpid(),
		StartedAt:  time.Now().UTC(),
		Workers:    1,
		Interval:   "1s",
		Root:       cfg.Root,
		ConfigPath: cfg.Path,
		ConfigHash: hex.EncodeToString(sum[:]),
		Binary:     binary,
		Args:       []string{"-test.run=TestFakeDaemonHelper"},
		WorkDir:    cfg.Root,
		LogPath:    filepath.Join(cfg.DataDir(), "daemon.log"),
	}
	if err := control.WriteDaemonInfo(cfg, info); err != nil {
		os.Exit(1)
	}
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGTERM)
	if os.Getenv("AIW_FAKE_IGNORE_SIGINT") == "1" {
		// Simula um daemon que ignora o sinal gracioso e só sai por SIGTERM.
		signal.Ignore(syscall.SIGINT)
	} else {
		signal.Notify(signals, syscall.SIGINT)
	}
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()
	// Daemons de teste que só devem sair por sinal (ex.: restart --force)
	// desativam a observação do arquivo de drain.
	watchDrain := os.Getenv("AIW_FAKE_IGNORE_DRAIN") != "1"
	for {
		select {
		case <-signals:
			os.Exit(0)
		case <-ticker.C:
			if watchDrain && draining.Active(cfg.DataDir()) {
				os.Exit(0)
			}
			_ = control.WriteDaemonInfo(cfg, info)
		}
	}
}

const fakeDaemonConfigYAML = `engines:
  fake:
    driver: fake
defaults:
  engine: fake
sources:
  folder:
    driver: folder
default_source: folder
`

func startFakeDaemon(t *testing.T, cfg *config.Config) *exec.Cmd {
	t.Helper()
	t.Setenv("AIW_FAKE_DAEMON", "1")
	t.Setenv("AIW_FAKE_ROOT", cfg.Root)
	t.Setenv("AIW_FAKE_CONFIG", cfg.Path)
	// Run reconstrói os argumentos do daemon a partir da config (não reutiliza
	// os args antigos), portanto o binário do daemon fake precisa ser um wrapper
	// que descarte essas flags e reexecute o helper de teste.
	helper, err := filepath.Abs(os.Args[0])
	if err != nil {
		t.Fatal(err)
	}
	wrapper := filepath.Join(cfg.Root, ".aiw", "fake-daemon.sh")
	if err := os.WriteFile(wrapper, []byte("#!/bin/sh\nexec \"$AIW_FAKE_HELPER\" -test.run=TestFakeDaemonHelper\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AIW_FAKE_BINARY", wrapper)
	t.Setenv("AIW_FAKE_HELPER", helper)
	cmd := exec.Command(os.Args[0], "-test.run=TestFakeDaemonHelper")
	cmd.Env = os.Environ()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
	})
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if _, active := control.DaemonActive(cfg, 5*time.Second); active {
			return cmd
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("daemon fake não publicou heartbeat")
	return nil
}

func TestRestartReloadsValidConfig(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, ".aiw", "config.yaml")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(fakeDaemonConfigYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(root, "")
	if err != nil {
		t.Fatal(err)
	}
	startFakeDaemon(t, cfg)
	oldInfo, ok := control.ReadDaemonInfo(cfg)
	if !ok {
		t.Fatal("daemon antigo sem info")
	}
	if err := Run(cfg, "restart-valid", 20*time.Second, daemonstart.Options{}); err != nil {
		t.Fatalf("restart válido falhou: %v", err)
	}
	info, active := control.DaemonActive(cfg, 5*time.Second)
	if !active || info.PID == oldInfo.PID {
		t.Fatalf("novo daemon inesperado: %+v ativo=%v", info, active)
	}
	_ = syscall.Kill(info.PID, syscall.SIGTERM)
}

func TestRestartInvalidConfigFails(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, ".aiw", "config.yaml")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(fakeDaemonConfigYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(root, "")
	if err != nil {
		t.Fatal(err)
	}
	startFakeDaemon(t, cfg)
	oldInfo, ok := control.ReadDaemonInfo(cfg)
	if !ok {
		t.Fatal("daemon antigo sem info")
	}
	if err := os.WriteFile(path, []byte(fakeDaemonConfigYAML+"stages:\n  review:\n    engine: inexistente\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := Run(cfg, "restart-invalid", 20*time.Second, daemonstart.Options{}); err == nil {
		t.Fatal("restart com config inválido deveria falhar")
	}
	current, ok := control.ReadDaemonInfo(cfg)
	if ok && current.PID != oldInfo.PID {
		t.Fatalf("novo daemon publicou heartbeat: %+v", current)
	}
	if state, ok := Latest(cfg); !ok || state.Status != "failed" {
		t.Fatalf("state = %+v ok=%v", state, ok)
	}
	if _, err := os.Stat(filepath.Join(cfg.DataDir(), "control", "restart.lock")); !os.IsNotExist(err) {
		t.Fatalf("lock deveria ter sido liberado: %v", err)
	}
}

func TestRestartGracefulNoResidual(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, ".aiw", "config.yaml")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(fakeDaemonConfigYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(root, "")
	if err != nil {
		t.Fatal(err)
	}
	startFakeDaemon(t, cfg)
	oldInfo, ok := control.ReadDaemonInfo(cfg)
	if !ok {
		t.Fatal("daemon antigo sem info")
	}
	if err := pause.Set(cfg.DataDir(), "manual"); err != nil {
		t.Fatal(err)
	}
	if err := RunWithOptions(cfg, RunOptions{RequestID: "graceful", Timeout: 20 * time.Second}); err != nil {
		t.Fatalf("restart gracioso falhou: %v", err)
	}
	info, active := control.DaemonActive(cfg, 5*time.Second)
	if !active || info.PID == oldInfo.PID {
		t.Fatalf("novo daemon inesperado: %+v ativo=%v", info, active)
	}
	if draining.Active(cfg.DataDir()) {
		t.Fatal("draining.json residual após restart")
	}
	if !pause.Active(cfg.DataDir()) {
		t.Fatal("PAUSE pré-existente deveria ser preservado")
	}
	_ = syscall.Kill(info.PID, syscall.SIGTERM)
}

func TestRestartForce(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, ".aiw", "config.yaml")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(fakeDaemonConfigYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(root, "")
	if err != nil {
		t.Fatal(err)
	}
	// O daemon antigo ignora SIGINT e não observa o arquivo de drain: só sai
	// por SIGTERM/SIGKILL. Restart --force deve encerrá-lo sem aguardar drain
	// (o caminho gracioso estouraria o timeout).
	t.Setenv("AIW_FAKE_IGNORE_SIGINT", "1")
	t.Setenv("AIW_FAKE_IGNORE_DRAIN", "1")
	startFakeDaemon(t, cfg)
	oldInfo, ok := control.ReadDaemonInfo(cfg)
	if !ok {
		t.Fatal("daemon antigo sem info")
	}
	started := time.Now()
	if err := RunWithOptions(cfg, RunOptions{RequestID: "force", Force: true, Timeout: 20 * time.Second}); err != nil {
		t.Fatalf("restart --force falhou: %v", err)
	}
	elapsed := time.Since(started)
	if elapsed > 15*time.Second {
		t.Fatalf("restart --force aguardou drenagem: %s", elapsed)
	}
	info, active := control.DaemonActive(cfg, 5*time.Second)
	if !active || info.PID == oldInfo.PID {
		t.Fatalf("novo daemon inesperado: %+v ativo=%v", info, active)
	}
	if draining.Active(cfg.DataDir()) {
		t.Fatal("draining.json residual após restart --force")
	}
	_ = syscall.Kill(info.PID, syscall.SIGTERM)
}

func TestRestartTimeoutKeepsOldDaemon(t *testing.T) {
	cfg := restartTestConfig(t)
	proc := exec.Command("sleep", "60")
	if err := proc.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = proc.Process.Kill()
		_, _ = proc.Process.Wait()
	}()
	info := control.DaemonInfo{
		PID:       proc.Process.Pid,
		StartedAt: time.Now().UTC(),
		Workers:   1,
		Binary:    "/usr/local/bin/aiw",
		Args:      []string{"daemon", "--workers", "1"},
		WorkDir:   cfg.Root,
	}
	if err := control.WriteDaemonInfo(cfg, info); err != nil {
		t.Fatal(err)
	}
	err := RunWithOptions(cfg, RunOptions{RequestID: "timeout", Timeout: 200 * time.Millisecond})
	if err == nil || !strings.Contains(err.Error(), "200ms") {
		t.Fatalf("erro = %v", err)
	}
	if !process.Alive(proc.Process.Pid) {
		t.Fatal("daemon antigo deveria continuar vivo")
	}
	if draining.Active(cfg.DataDir()) {
		t.Fatal("draining deveria ser removido no timeout")
	}
	if state, ok := Latest(cfg); !ok || state.Status != "failed" {
		t.Fatalf("state = %+v ok=%v", state, ok)
	}
	if _, statErr := os.Stat(control.DaemonPath(cfg)); statErr != nil {
		t.Fatalf("daemon.json deveria ser preservado: %v", statErr)
	}
}

func setRestartDrainTimeout(cfg *config.Config, value time.Duration) {
	duration := config.Duration(value)
	cfg.Defaults.DrainTimeout = &duration
}

func TestResolveTimeouts(t *testing.T) {
	cases := []struct {
		name          string
		explicit      time.Duration
		configured    time.Duration
		configSet     bool
		wantDrain     time.Duration
		wantOrigin    string
		wantHeartbeat time.Duration
	}{
		{
			name:          "sem flag e sem config",
			wantDrain:     DefaultTimeout,
			wantOrigin:    draining.OriginDefault,
			wantHeartbeat: DefaultTimeout,
		},
		{
			name:          "config afeta só o drain",
			configured:    10 * time.Minute,
			configSet:     true,
			wantDrain:     10 * time.Minute,
			wantOrigin:    draining.OriginConfig,
			wantHeartbeat: DefaultTimeout,
		},
		{
			name:          "flag governa drain e heartbeat",
			explicit:      2 * time.Minute,
			configured:    10 * time.Minute,
			configSet:     true,
			wantDrain:     2 * time.Minute,
			wantOrigin:    draining.OriginFlag,
			wantHeartbeat: 2 * time.Minute,
		},
		{
			name:          "flag zero cai em config/default",
			configured:    10 * time.Minute,
			configSet:     true,
			wantDrain:     10 * time.Minute,
			wantOrigin:    draining.OriginConfig,
			wantHeartbeat: DefaultTimeout,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := restartTestConfig(t)
			if tc.configSet {
				setRestartDrainTimeout(cfg, tc.configured)
			}
			drain, origin, heartbeat := resolveTimeouts(cfg, tc.explicit)
			if drain != tc.wantDrain || origin != tc.wantOrigin || heartbeat != tc.wantHeartbeat {
				t.Fatalf("drain=(%s,%s) heartbeat=%s, quer (%s,%s) %s",
					drain, origin, heartbeat, tc.wantDrain, tc.wantOrigin, tc.wantHeartbeat)
			}
		})
	}
}

func TestBuildRestartPlanDoesNotEmitDrainTimeout(t *testing.T) {
	cfg := restartTestConfig(t)
	info := testDaemonInfo("daemon", "--workers", "1")

	plan, err := BuildRestartPlan(cfg, info, daemonstart.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(strings.Join(plan.NewArgs, " "), "--drain-timeout") {
		t.Fatalf("new_args não deveria conter --drain-timeout: %v", plan.NewArgs)
	}
}

func TestRestartUsesConfigDrain(t *testing.T) {
	cfg := restartTestConfig(t)
	setRestartDrainTimeout(cfg, 300*time.Millisecond)
	proc := exec.Command("sleep", "60")
	if err := proc.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = proc.Process.Kill()
		_, _ = proc.Process.Wait()
	}()
	info := control.DaemonInfo{
		PID:       proc.Process.Pid,
		StartedAt: time.Now().UTC(),
		Workers:   1,
		Binary:    "/usr/local/bin/aiw",
		Args:      []string{"daemon", "--workers", "1"},
		WorkDir:   cfg.Root,
	}
	if err := control.WriteDaemonInfo(cfg, info); err != nil {
		t.Fatal(err)
	}

	done := make(chan error, 1)
	go func() {
		done <- RunWithOptions(cfg, RunOptions{RequestID: "config-drain"})
	}()

	var drainState draining.State
	var drainOK bool
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if drainState, drainOK = draining.Read(cfg.DataDir()); drainOK {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !drainOK {
		t.Fatal("draining.json não foi criado")
	}
	if drainState.Timeout != "300ms" || drainState.TimeoutOrigin != draining.OriginConfig {
		t.Fatalf("timeout = %q origin = %q", drainState.Timeout, drainState.TimeoutOrigin)
	}

	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "300ms") {
			t.Fatalf("erro = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("RunWithOptions não retornou")
	}
	if !process.Alive(proc.Process.Pid) {
		t.Fatal("daemon antigo deveria continuar vivo")
	}
	if draining.Active(cfg.DataDir()) {
		t.Fatal("draining deveria ser removido no timeout")
	}
	if state, ok := Latest(cfg); !ok || state.Status != "failed" {
		t.Fatalf("state = %+v ok=%v", state, ok)
	}
	events, err := os.ReadFile(daemonevents.Path(cfg))
	if err != nil {
		t.Fatalf("lendo eventos: %v", err)
	}
	if !strings.Contains(string(events), `"timeout_origin":"config"`) {
		t.Fatalf("evento sem origem config: %s", events)
	}
}

func TestRestartValidatesPromptsBeforeDrain(t *testing.T) {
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
	promptsDir := filepath.Join(cfg.Root, ".aiw", "prompts")
	if err := os.MkdirAll(promptsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	promptPath := filepath.Join(promptsDir, "implement.md")
	if err := os.WriteFile(promptPath, []byte("{{ .NaoExiste }}\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	err := RunWithOptions(cfg, RunOptions{RequestID: "invalid-prompt", Timeout: time.Second})
	if err == nil {
		t.Fatal("restart com prompt inválido deveria falhar")
	}
	if !strings.Contains(err.Error(), promptPath) || !strings.Contains(err.Error(), "NaoExiste") {
		t.Fatalf("erro sem caminho/motivo: %v", err)
	}
	if !process.Alive(helper.Process.Pid) {
		t.Fatal("daemon antigo deveria continuar vivo")
	}
	if draining.Active(cfg.DataDir()) {
		t.Fatal("drain não deveria ser criado")
	}
	if state, ok := Latest(cfg); !ok || state.Status != "failed" {
		t.Fatalf("state = %+v ok=%v", state, ok)
	}
}
