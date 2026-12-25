package cli

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/draining"
	"github.com/donwellus/aiw/internal/process"
)

const cancelCLIConfig = `engines:
  fake:
    driver: fake
defaults:
  engine: fake
sources:
  folder:
    driver: folder
default_source: folder
`

func TestDaemonRestartCancelFlagConflicts(t *testing.T) {
	cases := []struct {
		name string
		args []string
		flag string
	}{
		{"force", []string{"--cancel", "--force"}, "--force"},
		{"force false explícito", []string{"--cancel", "--force=false"}, "--force"},
		{"timeout", []string{"--cancel", "--timeout", "1m"}, "--timeout"},
		{"timeout zero explícito", []string{"--cancel", "--timeout", "0s"}, "--timeout"},
		{"workers", []string{"--cancel", "--workers", "2"}, "--workers"},
		{"interval", []string{"--cancel", "--interval", "10s"}, "--interval"},
		{"source", []string{"--cancel", "--source", "folder"}, "--source"},
		{"engine", []string{"--cancel", "--engine", "fake"}, "--engine"},
		{"budget", []string{"--cancel", "--budget", "1"}, "--budget"},
		{"max-tasks", []string{"--cancel", "--max-tasks", "1"}, "--max-tasks"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			cmd := newDaemonRestartCommand(&rootOptions{root: root})
			cmd.SetArgs(tc.args)
			cmd.SetOut(io.Discard)
			cmd.SetErr(io.Discard)
			err := cmd.Execute()
			if err == nil {
				t.Fatalf("combinação deveria falhar: %v", tc.args)
			}
			if !strings.Contains(err.Error(), "--cancel não pode ser combinado com "+tc.flag) {
				t.Fatalf("erro = %v; esperado conflito com %s", err, tc.flag)
			}
			if _, statErr := os.Stat(filepath.Join(root, ".aiw")); !os.IsNotExist(statErr) {
				t.Fatalf("conflito não deveria criar .aiw: %v", statErr)
			}
		})
	}
}

func TestDaemonRestartCancelCommand(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".aiw"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".aiw", "config.yaml"), []byte(cancelCLIConfig), 0o644); err != nil {
		t.Fatal(err)
	}
	proc := exec.Command("sleep", "60")
	if err := proc.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = proc.Process.Kill()
		_, _ = proc.Process.Wait()
	}()

	id := "cancel-cli"
	now := time.Now().UTC()
	state := map[string]any{
		"id":         id,
		"status":     "running",
		"old_pid":    proc.Process.Pid,
		"started_at": now.Format(time.RFC3339Nano),
	}
	stateData, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	restartsDir := filepath.Join(root, ".aiw", "control", "restarts")
	if err := os.MkdirAll(restartsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(restartsDir, id+".json"), append(stateData, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(restartsDir, "latest.json"), append(stateData, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	drainState := map[string]any{
		"request_id":    id,
		"pid":           proc.Process.Pid,
		"requester_pid": os.Getpid(),
		"requested_at":  now.Format(time.RFC3339Nano),
		"deadline_at":   now.Add(15 * time.Minute).Format(time.RFC3339Nano),
		"reason":        "restart",
	}
	drainData, err := json.MarshalIndent(drainState, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(draining.Path(filepath.Join(root, ".aiw"))), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(draining.Path(filepath.Join(root, ".aiw")), append(drainData, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	runDir := filepath.Join(root, ".aiw", "runs", "run-cancel")
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		t.Fatal(err)
	}
	runJSON := `{"id":"run-cancel","source":"folder","status":"paused","stage":"implement","drain_pause_request_id":"` + id + `"}`
	if err := os.WriteFile(filepath.Join(runDir, "run.json"), []byte(runJSON), 0o644); err != nil {
		t.Fatal(err)
	}

	var out, errOut bytes.Buffer
	cmd := newDaemonRestartCommand(&rootOptions{root: root})
	cmd.SetArgs([]string{"--cancel", "--request", id})
	cmd.SetOut(&out)
	cmd.SetErr(&errOut)
	if err := cmd.Execute(); err != nil {
		t.Fatalf("--cancel: %v\nstderr: %s", err, errOut.String())
	}
	output := out.String()
	for _, want := range []string{
		"restart " + id + " cancelado",
		"pid=" + strconv.Itoa(proc.Process.Pid),
		"mantido vivo",
		"drain removido",
		"1 run(s) retomada(s)",
	} {
		if !strings.Contains(output, want) {
			t.Fatalf("stdout sem %q:\n%s", want, output)
		}
	}
	if !process.Alive(proc.Process.Pid) {
		t.Fatal("daemon antigo deveria continuar vivo")
	}
	if draining.Active(filepath.Join(root, ".aiw")) {
		t.Fatal("draining.json deveria ter sido removido")
	}
	for _, path := range []string{filepath.Join(restartsDir, id+".json"), filepath.Join(restartsDir, "latest.json")} {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var got struct {
			Status     string `json:"status"`
			FinishedAt string `json:"finished_at"`
		}
		if err := json.Unmarshal(data, &got); err != nil {
			t.Fatal(err)
		}
		if got.Status != "canceled" || got.FinishedAt == "" {
			t.Fatalf("%s = %+v", path, got)
		}
	}
	if _, err := os.Stat(draining.LockPath(filepath.Join(root, ".aiw"))); !os.IsNotExist(err) {
		t.Fatalf("cancelamento não deveria adquirir/criar drain.lock: %v", err)
	}
}

func TestDaemonRestartCancelWithoutRestartFails(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".aiw"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".aiw", "config.yaml"), []byte(cancelCLIConfig), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := newDaemonRestartCommand(&rootOptions{root: root})
	cmd.SetArgs([]string{"--cancel"})
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	err := cmd.Execute()
	if err == nil || !strings.Contains(err.Error(), "nenhum restart em andamento") {
		t.Fatalf("err = %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(root, ".aiw", "control", "draining.json")); !os.IsNotExist(statErr) {
		t.Fatalf("recusa não deveria criar draining.json: %v", statErr)
	}
}
