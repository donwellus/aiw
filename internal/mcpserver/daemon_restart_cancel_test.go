package mcpserver

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/daemonrestart"
	"github.com/donwellus/aiw/internal/draining"
	"github.com/donwellus/aiw/internal/process"
)

func TestDaemonRestartCancelSchema(t *testing.T) {
	tool := findToolDefinition("daemon_restart")
	if tool == nil {
		t.Fatal("daemon_restart ausente")
	}
	schema, _ := tool["inputSchema"].(map[string]any)
	properties, _ := schema["properties"].(map[string]any)
	if _, ok := properties["cancel"]; !ok {
		t.Fatalf("cancel ausente no schema: %v", properties)
	}
	description, _ := tool["description"].(string)
	for _, want := range []string{"cancel=true", "confirm=true", "config apply", "force"} {
		if !strings.Contains(description, want) {
			t.Fatalf("descrição sem %q: %s", want, description)
		}
	}
}

func TestDaemonRestartCancelValidation(t *testing.T) {
	server, cfg, _ := newTestServer(t)
	server.allowWrite = true
	cases := []struct {
		name string
		args string
		want string
	}{
		{"sem confirm", `{"cancel":true}`, "confirm=true"},
		{"force", `{"confirm":true,"cancel":true,"force":true}`, "--force"},
		{"force false explícito", `{"confirm":true,"cancel":true,"force":false}`, "--force"},
		{"timeout", `{"confirm":true,"cancel":true,"timeout_seconds":60}`, "--timeout"},
		{"workers", `{"confirm":true,"cancel":true,"workers":2}`, "--workers"},
		{"interval", `{"confirm":true,"cancel":true,"interval_seconds":30}`, "--interval"},
		{"source", `{"confirm":true,"cancel":true,"source":"folder"}`, "--source"},
		{"engine", `{"confirm":true,"cancel":true,"engine":"fake"}`, "--engine"},
		{"budget", `{"confirm":true,"cancel":true,"budget_usd":1.5}`, "--budget"},
		{"max tasks", `{"confirm":true,"cancel":true,"max_tasks":1}`, "--max-tasks"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			call := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"daemon_restart","arguments":` + tc.args + `}}` + "\n"
			response := serve(t, server, call)[0]
			if response.Error != nil {
				t.Fatalf("erro de protocolo inesperado: %+v", response.Error)
			}
			var result struct {
				IsError bool `json:"isError"`
				Content []struct {
					Text string `json:"text"`
				} `json:"content"`
			}
			if err := json.Unmarshal(response.Result, &result); err != nil {
				t.Fatal(err)
			}
			if !result.IsError {
				t.Fatal("chamada deveria retornar erro de ferramenta")
			}
			if len(result.Content) == 0 || !strings.Contains(result.Content[0].Text, tc.want) {
				t.Fatalf("mensagem = %+v; esperado %q", result.Content, tc.want)
			}
			if _, err := os.Stat(draining.Path(cfg.DataDir())); !os.IsNotExist(err) {
				t.Fatalf("validação não deveria criar draining.json: %v", err)
			}
		})
	}
}

func TestDaemonRestartCancelDelegates(t *testing.T) {
	server, cfg, _ := newTestServer(t)
	server.allowWrite = true
	proc := exec.Command("sleep", "60")
	if err := proc.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = proc.Process.Kill()
		_, _ = proc.Process.Wait()
	}()
	id := "cancel-mcp"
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
	restartsDir := filepath.Join(cfg.DataDir(), "control", "restarts")
	if err := os.MkdirAll(restartsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{id + ".json", "latest.json"} {
		if err := os.WriteFile(filepath.Join(restartsDir, name), append(stateData, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	drainState := draining.State{
		RequestID:    id,
		PID:          proc.Process.Pid,
		RequesterPID: os.Getpid(),
		RequestedAt:  now,
		DeadlineAt:   now.Add(15 * time.Minute),
		Reason:       "restart",
	}
	if err := draining.Write(cfg.DataDir(), drainState); err != nil {
		t.Fatal(err)
	}

	call := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"daemon_restart","arguments":{"confirm":true,"cancel":true}}}` + "\n"
	response := serve(t, server, call)[0]
	if response.Error != nil {
		t.Fatalf("erro de protocolo inesperado: %+v", response.Error)
	}
	var result struct {
		IsError           bool           `json:"isError"`
		StructuredContent map[string]any `json:"structuredContent"`
	}
	if err := json.Unmarshal(response.Result, &result); err != nil {
		t.Fatal(err)
	}
	if result.IsError {
		t.Fatalf("cancelamento falhou: %+v", result)
	}
	if result.StructuredContent["status"] != "canceled" || result.StructuredContent["request_id"] != id {
		t.Fatalf("structuredContent = %+v", result.StructuredContent)
	}
	if got, _ := result.StructuredContent["old_pid"].(float64); int(got) != proc.Process.Pid {
		t.Fatalf("old_pid = %v", result.StructuredContent["old_pid"])
	}
	if _, ok := result.StructuredContent["resumed_runs"]; !ok {
		t.Fatalf("resumed_runs ausente: %+v", result.StructuredContent)
	}
	if !process.Alive(proc.Process.Pid) {
		t.Fatal("daemon antigo deveria continuar vivo")
	}
	if draining.Active(cfg.DataDir()) {
		t.Fatal("draining.json deveria ter sido removido")
	}
	finalState, ok := daemonrestart.LoadState(cfg, id)
	if !ok || finalState.Status != daemonrestart.StatusCanceled || finalState.FinishedAt.IsZero() {
		t.Fatalf("estado = %+v ok=%v", finalState, ok)
	}
}
