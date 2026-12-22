package cli

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/control"
	"github.com/donwellus/aiw/internal/daemonstop"
	"github.com/donwellus/aiw/internal/draining"
	"github.com/donwellus/aiw/internal/pipeline"
	"github.com/donwellus/aiw/internal/source"
	"github.com/donwellus/aiw/internal/state"
)

func TestDaemonStopCommandNoDaemonReturnsNil(t *testing.T) {
	tmp := t.TempDir()
	out, _, err := runDaemonStopCommand(t, tmp, "--timeout", "100ms")
	if err != nil {
		t.Fatalf("stop sem daemon deveria retornar nil: %v", err)
	}
	if _, err := os.Stat(filepath.Join(tmp, ".aiw", "daemon.json")); !os.IsNotExist(err) {
		t.Fatalf("daemon.json deveria estar ausente: %v", err)
	}
	trimmed := strings.TrimSpace(out)
	if !strings.HasPrefix(trimmed, "daemon parado ") {
		t.Fatalf("stdout deveria conter a linha final:\n%s", out)
	}
	if strings.Contains(out, "drenando daemon") {
		t.Fatalf("stop sem daemon não deveria imprimir cabeçalho:\n%s", out)
	}
	if strings.Contains(out, "TAREFA") {
		t.Fatalf("stop sem daemon não deveria imprimir tabela:\n%s", out)
	}
	if lines := strings.Split(trimmed, "\n"); len(lines) != 1 {
		t.Fatalf("stop sem daemon deveria emitir apenas a linha final, obteve %d linhas:\n%s", len(lines), out)
	}
}

func TestDaemonStopCommandExitNonZeroOnDrainTimeout(t *testing.T) {
	if testing.Short() {
		t.Skip("teste de drain leva alguns segundos")
	}
	tmp := t.TempDir()
	proc := exec.Command("sleep", "60")
	if err := proc.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = proc.Process.Kill()
		_ = proc.Wait()
	}()

	cfg := &config.Config{Root: tmp}
	if err := control.WriteDaemonInfo(cfg, control.DaemonInfo{
		PID:       proc.Process.Pid,
		StartedAt: time.Now().UTC(),
		Workers:   1,
	}); err != nil {
		t.Fatal(err)
	}

	stopCmd := newDaemonStopCommand(&rootOptions{root: tmp})
	stopCmd.SetArgs([]string{"--timeout", "200ms"})
	stopCmd.SetOut(io.Discard)
	stopCmd.SetErr(io.Discard)
	err := stopCmd.Execute()
	if err == nil {
		t.Fatal("stop com drain excedido deveria retornar erro (exit != 0)")
	}
	if !strings.Contains(err.Error(), "200ms") {
		t.Fatalf("erro deveria citar o timeout: %v", err)
	}
	if err := proc.Process.Signal(syscall.Signal(0)); err != nil {
		t.Fatalf("processo deveria continuar vivo após timeout sem --force: %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(tmp, ".aiw", "daemon.json")); statErr != nil {
		t.Fatalf("daemon.json deveria ser preservado: %v", statErr)
	}
	if _, statErr := os.Stat(filepath.Join(tmp, ".aiw", "control", "draining.json")); !os.IsNotExist(statErr) {
		t.Fatalf("draining.json deveria ter sido removido: %v", statErr)
	}
}

func TestDaemonStopThenStartAppliesWorkers(t *testing.T) {
	if testing.Short() {
		t.Skip("teste de integração com daemon real")
	}
	moduleRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	binDir := t.TempDir()
	bin := filepath.Join(binDir, "aiw")
	build := exec.Command("go", "build", "-o", bin, "github.com/donwellus/aiw/cmd/aiw")
	build.Dir = moduleRoot
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build: %v: %s", err, out)
	}

	repo := t.TempDir()
	runGitCommand(t, repo, "init", "-b", "main")
	runGitCommand(t, repo, "config", "user.email", "test@example.com")
	runGitCommand(t, repo, "config", "user.name", "Test")
	if err := os.MkdirAll(filepath.Join(repo, ".aiw"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(repo, "tasks"), 0o755); err != nil {
		t.Fatal(err)
	}
	cfgYAML := "default_source: folder\ndefaults:\n  workers: 1\n"
	if err := os.WriteFile(filepath.Join(repo, ".aiw", "config.yaml"), []byte(cfgYAML), 0o644); err != nil {
		t.Fatal(err)
	}

	stopDaemon := func() {
		_, _ = runAiw(t, bin, repo, "daemon", "stop", "--force", "--timeout", "30s")
	}
	defer stopDaemon()

	if out, err := runAiw(t, bin, repo, "daemon", "start", "--workers", "1", "--timeout", "30s"); err != nil {
		t.Fatalf("iniciar workers=1: %v: %s", err, out)
	}
	if got := readDaemonWorkers(t, repo); got != 1 {
		t.Fatalf("workers = %d, quer 1", got)
	}

	if out, err := runAiw(t, bin, repo, "daemon", "stop", "--timeout", "30s"); err != nil {
		t.Fatalf("stop: %v: %s", err, out)
	}
	if _, err := os.Stat(filepath.Join(repo, ".aiw", "daemon.json")); !os.IsNotExist(err) {
		t.Fatalf("daemon.json deveria estar ausente após stop: %v", err)
	}

	if out, err := runAiw(t, bin, repo, "daemon", "start", "--workers", "3", "--timeout", "30s"); err != nil {
		t.Fatalf("iniciar workers=3: %v: %s", err, out)
	}
	if got := readDaemonWorkers(t, repo); got != 3 {
		t.Fatalf("workers = %d, quer 3 (novos args não aplicados)", got)
	}
}

func readDaemonWorkers(t *testing.T, repo string) int {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(repo, ".aiw", "daemon.json"))
	if err != nil {
		t.Fatalf("lendo daemon.json: %v", err)
	}
	var info struct {
		Workers int `json:"workers"`
	}
	if err := json.Unmarshal(data, &info); err != nil {
		t.Fatalf("daemon.json inválido: %v", err)
	}
	return info.Workers
}

func runAiw(t *testing.T, bin, repo string, args ...string) (string, error) {
	t.Helper()
	full := append([]string{"--root", repo}, args...)
	cmd := exec.Command(bin, full...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func runGitCommand(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
}

func seedDaemonStop(t *testing.T, root string) (*config.Config, *state.Store) {
	t.Helper()
	cfg := &config.Config{Root: root}
	store, err := state.Open(cfg.StateDir())
	if err != nil {
		t.Fatal(err)
	}
	return cfg, store
}

func seedDaemonStopTask(t *testing.T, store *state.Store, record state.TaskRecord) {
	t.Helper()
	if record.Source == "" {
		record.Source = "folder"
	}
	if err := store.Put(record); err != nil {
		t.Fatal(err)
	}
}

func seedDaemonStopRun(t *testing.T, cfg *config.Config, run *pipeline.RunState) {
	t.Helper()
	if run.Source == "" {
		run.Source = "folder"
	}
	if run.Repo == "" {
		run.Repo = cfg.Root
	}
	if err := pipeline.SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
}

func startDaemonStopProcess(t *testing.T, cfg *config.Config, name string, args ...string) *exec.Cmd {
	t.Helper()
	cmd := exec.Command(name, args...)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	if err := control.WriteDaemonInfo(cfg, control.DaemonInfo{
		PID:       cmd.Process.Pid,
		StartedAt: time.Now().UTC(),
		Workers:   1,
	}); err != nil {
		t.Fatal(err)
	}
	return cmd
}

func startDaemonStopFake(t *testing.T, cfg *config.Config, script string, extra ...string) *exec.Cmd {
	t.Helper()
	args := append([]string{"-c", script, "sh", draining.Path(cfg.DataDir())}, extra...)
	return startDaemonStopProcess(t, cfg, "sh", args...)
}

func runDaemonStopCommand(t *testing.T, root string, args ...string) (string, string, error) {
	t.Helper()
	cmd := newDaemonStopCommand(&rootOptions{root: root})
	cmd.SetArgs(args)
	cmd.SilenceUsage = true
	cmd.SilenceErrors = true
	var out, errOut bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&errOut)
	err := cmd.Execute()
	return out.String(), errOut.String(), err
}

func TestDaemonStopCommandPrintsActiveRuns(t *testing.T) {
	t.Run("uma run", func(t *testing.T) {
		root := t.TempDir()
		cfg, store := seedDaemonStop(t, root)
		startDaemonStopFake(t, cfg, `while [ ! -f "$1" ]; do sleep 0.05; done`)
		seedDaemonStopTask(t, store, state.TaskRecord{ID: "task-a", Title: "Tarefa A", Status: "running", RunID: "run-a"})
		seedDaemonStopRun(t, cfg, &pipeline.RunState{
			ID: "run-a", Task: source.Task{ExternalID: "task-a", Title: "Tarefa A"},
			Status: "running", Stage: "implement",
			Stages:    []pipeline.StageState{{Name: "implement", StartedAt: time.Now().Add(-time.Minute)}},
			Delivery:  &pipeline.DeliveryState{Status: "pr_open"},
			CreatedAt: time.Now(),
		})

		out, _, err := runDaemonStopCommand(t, root, "--timeout", "5s")
		if err != nil {
			t.Fatalf("stop: %v\n%s", err, out)
		}
		for _, want := range []string{
			"drenando daemon pid=", "timeout=", "TAREFA", "RUN", "ESTÁGIO", "STATUS", "ELAPSED", "DELIVERY",
			"task-a", "run-a", "implement", "running", "pr_open",
			"aguardando a chamada de engine ou os testes em andamento; 1 run(s)",
			"daemon parado",
		} {
			if !strings.Contains(out, want) {
				t.Fatalf("saída sem %q:\n%s", want, out)
			}
		}
		if strings.Index(out, "TAREFA") > strings.Index(out, "daemon parado") {
			t.Fatalf("tabela deveria vir antes da linha final:\n%s", out)
		}
	})

	t.Run("duas runs", func(t *testing.T) {
		root := t.TempDir()
		cfg, store := seedDaemonStop(t, root)
		startDaemonStopFake(t, cfg, `while [ ! -f "$1" ]; do sleep 0.05; done`)
		seedDaemonStopTask(t, store, state.TaskRecord{ID: "task-a", Title: "Tarefa A", Status: "running", RunID: "run-a"})
		seedDaemonStopTask(t, store, state.TaskRecord{ID: "task-b", Title: "Tarefa B", Status: "running", RunID: "run-b"})
		seedDaemonStopRun(t, cfg, &pipeline.RunState{
			ID: "run-a", Status: "running", Stage: "implement",
			Stages:    []pipeline.StageState{{Name: "implement", StartedAt: time.Now().Add(-time.Minute)}},
			CreatedAt: time.Now(),
		})
		seedDaemonStopRun(t, cfg, &pipeline.RunState{
			ID: "run-b", Status: "running", Stage: "review",
			Stages:    []pipeline.StageState{{Name: "review", StartedAt: time.Now().Add(-30 * time.Second)}},
			CreatedAt: time.Now(),
		})

		out, _, err := runDaemonStopCommand(t, root, "--timeout", "5s")
		if err != nil {
			t.Fatalf("stop: %v\n%s", err, out)
		}
		for _, want := range []string{"task-a", "run-a", "task-b", "run-b", "implement", "review", "2 run(s)"} {
			if !strings.Contains(out, want) {
				t.Fatalf("saída sem %q:\n%s", want, out)
			}
		}
	})
}

func TestDaemonStopCommandNoActiveRuns(t *testing.T) {
	root := t.TempDir()
	cfg, store := seedDaemonStop(t, root)
	startDaemonStopFake(t, cfg, `while [ ! -f "$1" ]; do sleep 0.05; done`)
	seedDaemonStopTask(t, store, state.TaskRecord{ID: "task-done", Status: "succeeded", RunID: "run-done"})
	seedDaemonStopTask(t, store, state.TaskRecord{ID: "task-queued", Title: "Na fila", Status: "queued"})

	out, _, err := runDaemonStopCommand(t, root, "--timeout", "5s")
	if err != nil {
		t.Fatalf("stop: %v\n%s", err, out)
	}
	if !strings.Contains(out, "nenhuma run ativa") {
		t.Fatalf("saída sem 'nenhuma run ativa':\n%s", out)
	}
	if strings.Contains(out, "TAREFA") {
		t.Fatalf("não deveria haver tabela de runs:\n%s", out)
	}
}

func TestDaemonStopCommandElapsedFormat(t *testing.T) {
	root := t.TempDir()
	cfg, store := seedDaemonStop(t, root)
	startDaemonStopFake(t, cfg, `while [ ! -f "$1" ]; do sleep 0.05; done`)
	seedDaemonStopTask(t, store, state.TaskRecord{ID: "task-elapsed", Status: "running", RunID: "run-elapsed"})
	seedDaemonStopTask(t, store, state.TaskRecord{ID: "task-unknown", Status: "running", RunID: "run-unknown"})
	seedDaemonStopRun(t, cfg, &pipeline.RunState{
		ID: "run-elapsed", Status: "running", Stage: "implement",
		Stages:    []pipeline.StageState{{Name: "implement", StartedAt: time.Now().Add(-2 * time.Minute)}},
		CreatedAt: time.Now().Add(-2 * time.Minute),
	})
	seedDaemonStopRun(t, cfg, &pipeline.RunState{
		ID: "run-unknown", Status: "running", Stage: "implement",
		Stages: []pipeline.StageState{{Name: "implement"}},
	})

	out, _, err := runDaemonStopCommand(t, root, "--timeout", "5s")
	if err != nil {
		t.Fatalf("stop: %v\n%s", err, out)
	}
	elapsedPattern := regexp.MustCompile(`^(0[0-2]):([0-5][0-9])$`)
	var elapsed, unknown string
	for _, line := range strings.Split(out, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 6 {
			continue
		}
		switch fields[0] {
		case "task-elapsed":
			elapsed = fields[4]
		case "task-unknown":
			unknown = fields[4]
		}
	}
	if !elapsedPattern.MatchString(elapsed) {
		t.Fatalf("elapsed = %q, quer mm:ss:\n%s", elapsed, out)
	}
	if unknown != "-" {
		t.Fatalf("elapsed sem início conhecido = %q, quer '-':\n%s", unknown, out)
	}
}

func TestDaemonStopCommandTransitionLine(t *testing.T) {
	oldObserve := daemonStopObserveInterval
	daemonStopObserveInterval = 20 * time.Millisecond
	t.Cleanup(func() { daemonStopObserveInterval = oldObserve })

	root := t.TempDir()
	cfg, store := seedDaemonStop(t, root)
	marker := filepath.Join(t.TempDir(), "done")
	startDaemonStopFake(t, cfg, `while [ ! -f "$1" ]; do sleep 0.02; done; while [ ! -f "$2" ]; do sleep 0.02; done`, marker)
	seedDaemonStopTask(t, store, state.TaskRecord{ID: "task-a", Status: "running", RunID: "run-a"})
	seedDaemonStopRun(t, cfg, &pipeline.RunState{
		ID: "run-a", Status: "running", Stage: "intake",
		Stages:    []pipeline.StageState{{Name: "intake", StartedAt: time.Now()}},
		CreatedAt: time.Now(),
	})

	transitionErr := make(chan error, 1)
	go func() {
		deadline := time.Now().Add(3 * time.Second)
		for !draining.Active(cfg.DataDir()) {
			if time.Now().After(deadline) {
				transitionErr <- os.ErrDeadlineExceeded
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		run, err := pipeline.LoadRun(cfg, "run-a")
		if err != nil {
			transitionErr <- err
			return
		}
		run.Stage = "requirements"
		run.Stages = append(run.Stages, pipeline.StageState{Name: "requirements", StartedAt: time.Now()})
		if err := pipeline.SaveRun(cfg, run); err != nil {
			transitionErr <- err
			return
		}
		time.Sleep(200 * time.Millisecond)
		transitionErr <- os.WriteFile(marker, []byte("ok"), 0o644)
	}()

	out, _, err := runDaemonStopCommand(t, root, "--timeout", "5s")
	if err != nil {
		t.Fatalf("stop: %v\n%s", err, out)
	}
	if err := <-transitionErr; err != nil {
		t.Fatalf("transição: %v", err)
	}
	if !strings.Contains(out, "run run-a: intake -> requirements") {
		t.Fatalf("linha de transição ausente:\n%s", out)
	}
	if strings.Index(out, "run run-a: intake -> requirements") > strings.Index(out, "daemon parado") {
		t.Fatalf("transição deveria vir antes da linha final:\n%s", out)
	}
}

func TestDaemonStopCommandJSON(t *testing.T) {
	root := t.TempDir()
	cfg, store := seedDaemonStop(t, root)
	startDaemonStopFake(t, cfg, `while [ ! -f "$1" ]; do sleep 0.05; done`)
	seedDaemonStopTask(t, store, state.TaskRecord{ID: "task-a", Title: "Tarefa A", Status: "running", RunID: "run-a"})
	seedDaemonStopTask(t, store, state.TaskRecord{ID: "task-queued", Title: "Na fila", Status: "queued"})
	seedDaemonStopRun(t, cfg, &pipeline.RunState{
		ID: "run-a", Task: source.Task{ExternalID: "task-a", Title: "Tarefa A"},
		Status: "running", Stage: "implement",
		Stages:    []pipeline.StageState{{Name: "implement", StartedAt: time.Now().Add(-time.Minute)}},
		Delivery:  &pipeline.DeliveryState{Status: "pr_open"},
		CreatedAt: time.Now().Add(-time.Minute),
	})

	out, _, err := runDaemonStopCommand(t, root, "--json", "--timeout", "5s")
	if err != nil {
		t.Fatalf("stop: %v\n%s", err, out)
	}
	decoder := json.NewDecoder(strings.NewReader(out))
	var result daemonstop.Result
	if err := decoder.Decode(&result); err != nil {
		t.Fatalf("JSON inválido: %v\n%s", err, out)
	}
	if err := decoder.Decode(&daemonstop.Result{}); err != io.EOF {
		t.Fatalf("stdout deveria conter um único objeto JSON: %v", err)
	}
	if result.PID == 0 || !result.Drained {
		t.Fatalf("result = %+v", result)
	}
	if len(result.ActiveRuns) != 1 {
		t.Fatalf("active_runs = %+v", result.ActiveRuns)
	}
	active := result.ActiveRuns[0]
	if active.RunID != "run-a" || active.TaskID != "task-a" || active.Title != "Tarefa A" ||
		active.Stage != "implement" || active.Delivery != "pr_open" || active.StageStartedAt == nil || active.Elapsed <= 0 {
		t.Fatalf("active run = %+v", active)
	}
	if len(result.QueuedTasks) != 1 || result.QueuedTasks[0].TaskID != "task-queued" {
		t.Fatalf("queued_tasks = %+v", result.QueuedTasks)
	}
	if result.Transitions == nil {
		t.Fatal("transitions não pode ser nil")
	}
	if strings.Contains(out, "drenando daemon") || strings.Contains(out, "TAREFA") {
		t.Fatalf("stdout com texto humano:\n%s", out)
	}
}

func TestDaemonStopCommandJSONTimeout(t *testing.T) {
	root := t.TempDir()
	cfg, store := seedDaemonStop(t, root)
	startDaemonStopProcess(t, cfg, "sleep", "60")
	seedDaemonStopTask(t, store, state.TaskRecord{ID: "task-a", Status: "running", RunID: "run-a"})
	seedDaemonStopRun(t, cfg, &pipeline.RunState{
		ID: "run-a", Status: "running", Stage: "implement",
		Stages:    []pipeline.StageState{{Name: "implement", StartedAt: time.Now()}},
		CreatedAt: time.Now(),
	})

	out, _, err := runDaemonStopCommand(t, root, "--json", "--timeout", "200ms")
	if err == nil {
		t.Fatal("timeout deveria retornar erro")
	}
	var result daemonstop.Result
	if decodeErr := json.Unmarshal([]byte(out), &result); decodeErr != nil {
		t.Fatalf("JSON inválido após timeout: %v\n%s", decodeErr, out)
	}
	if !result.TimedOut {
		t.Fatalf("timed_out = false: %+v", result)
	}
	if len(result.ActiveRuns) != 1 {
		t.Fatalf("active_runs = %+v", result.ActiveRuns)
	}
	if result.ActiveRuns == nil || result.QueuedTasks == nil || result.Transitions == nil {
		t.Fatalf("arrays não podem ser nil: %+v", result)
	}
}

func TestDaemonStopCommandQuiet(t *testing.T) {
	root := t.TempDir()
	cfg, store := seedDaemonStop(t, root)
	startDaemonStopFake(t, cfg, `while [ ! -f "$1" ]; do sleep 0.05; done`)
	seedDaemonStopTask(t, store, state.TaskRecord{ID: "task-a", Status: "running", RunID: "run-a"})
	seedDaemonStopRun(t, cfg, &pipeline.RunState{
		ID: "run-a", Status: "running", Stage: "implement",
		Stages:    []pipeline.StageState{{Name: "implement", StartedAt: time.Now()}},
		CreatedAt: time.Now(),
	})

	out, _, err := runDaemonStopCommand(t, root, "--quiet", "--timeout", "5s")
	if err != nil {
		t.Fatalf("stop: %v\n%s", err, out)
	}
	trimmed := strings.TrimSpace(out)
	if strings.Contains(trimmed, "\n") {
		t.Fatalf("--quiet deveria emitir uma linha:\n%s", out)
	}
	if !strings.Contains(trimmed, "daemon parado") {
		t.Fatalf("linha final ausente:\n%s", out)
	}
	if strings.Contains(out, "TAREFA") || strings.Contains(out, "drenando daemon") {
		t.Fatalf("--quiet não deveria ter tabela/cabeçalho:\n%s", out)
	}
}

func TestDaemonStopCommandJSONQuietConflict(t *testing.T) {
	root := t.TempDir()
	_, _, err := runDaemonStopCommand(t, root, "--json", "--quiet")
	if err == nil {
		t.Fatal("--json e --quiet deveriam ser mutuamente exclusivos")
	}
}

func TestDaemonStopCommandNoTTYNoAnimation(t *testing.T) {
	root := t.TempDir()
	cfg, store := seedDaemonStop(t, root)
	startDaemonStopFake(t, cfg, `while [ ! -f "$1" ]; do sleep 0.05; done`)
	seedDaemonStopTask(t, store, state.TaskRecord{ID: "task-a", Status: "running", RunID: "run-a"})
	seedDaemonStopRun(t, cfg, &pipeline.RunState{
		ID: "run-a", Status: "running", Stage: "implement",
		Stages:    []pipeline.StageState{{Name: "implement", StartedAt: time.Now()}},
		CreatedAt: time.Now(),
	})

	out, _, err := runDaemonStopCommand(t, root, "--timeout", "5s")
	if err != nil {
		t.Fatalf("stop: %v\n%s", err, out)
	}
	if strings.Contains(out, "\r") || strings.Contains(out, "\x1b[") {
		t.Fatalf("sem TTY não pode haver CR/ANSI: %q", out)
	}
	if strings.Contains(out, "decorrido=") {
		t.Fatalf("sem TTY não deveria haver heartbeat:\n%s", out)
	}
	if strings.Count(out, "TAREFA") != 1 {
		t.Fatalf("tabela deveria ser única:\n%s", out)
	}
}

func TestDaemonStopCommandHeartbeatTTY(t *testing.T) {
	oldIsTerminal := daemonStopOutputIsTerminal
	oldObserve := daemonStopObserveInterval
	oldHeartbeat := daemonStopHeartbeatInterval
	daemonStopOutputIsTerminal = func(io.Writer) bool { return true }
	daemonStopObserveInterval = 20 * time.Millisecond
	daemonStopHeartbeatInterval = 20 * time.Millisecond
	t.Cleanup(func() {
		daemonStopOutputIsTerminal = oldIsTerminal
		daemonStopObserveInterval = oldObserve
		daemonStopHeartbeatInterval = oldHeartbeat
	})

	root := t.TempDir()
	cfg, store := seedDaemonStop(t, root)
	startDaemonStopFake(t, cfg, `while [ ! -f "$1" ]; do sleep 0.02; done; sleep 0.3`)
	seedDaemonStopTask(t, store, state.TaskRecord{ID: "task-a", Status: "running", RunID: "run-a"})
	seedDaemonStopRun(t, cfg, &pipeline.RunState{
		ID: "run-a", Status: "running", Stage: "implement",
		Stages:    []pipeline.StageState{{Name: "implement", StartedAt: time.Now()}},
		CreatedAt: time.Now(),
	})

	out, _, err := runDaemonStopCommand(t, root, "--timeout", "5s")
	if err != nil {
		t.Fatalf("stop: %v\n%s", err, out)
	}
	if !strings.Contains(out, "decorrido=") {
		t.Fatalf("heartbeat TTY ausente:\n%s", out)
	}
	if strings.Contains(out, "\r") || strings.Contains(out, "\x1b[") {
		t.Fatalf("heartbeat não pode ter CR/ANSI: %q", out)
	}
}

func TestDaemonStopCommandForceShowsSnapshot(t *testing.T) {
	root := t.TempDir()
	cfg, store := seedDaemonStop(t, root)
	startDaemonStopProcess(t, cfg, "sleep", "60")
	seedDaemonStopTask(t, store, state.TaskRecord{ID: "task-a", Status: "running", RunID: "run-a"})
	seedDaemonStopRun(t, cfg, &pipeline.RunState{
		ID: "run-a", Status: "running", Stage: "implement",
		Stages:    []pipeline.StageState{{Name: "implement", StartedAt: time.Now()}},
		CreatedAt: time.Now(),
	})

	out, _, err := runDaemonStopCommand(t, root, "--force")
	if err != nil {
		t.Fatalf("stop --force: %v\n%s", err, out)
	}
	if !strings.Contains(out, "parando daemon pid=") {
		t.Fatalf("cabeçalho de force ausente:\n%s", out)
	}
	if !strings.Contains(out, "TAREFA") || !strings.Contains(out, "task-a") {
		t.Fatalf("snapshot ausente:\n%s", out)
	}
	if strings.Contains(out, "aguardando a chamada") {
		t.Fatalf("force não deveria aguardar a chamada em andamento:\n%s", out)
	}
	if !strings.Contains(out, "forced=true") {
		t.Fatalf("linha final sem forced=true:\n%s", out)
	}
}
