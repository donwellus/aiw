package mcpserver

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/control"
	"github.com/donwellus/aiw/internal/worktree"
)

func toolFailureText(t *testing.T, response testResponse) string {
	t.Helper()
	if response.Error != nil {
		t.Fatalf("erro de protocolo inesperado: %+v", response.Error)
	}
	var result struct {
		IsError bool `json:"isError"`
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	}
	if err := json.Unmarshal(response.Result, &result); err != nil {
		t.Fatal(err)
	}
	if !result.IsError {
		t.Fatalf("esperado isError: %s", response.Result)
	}
	if len(result.Content) == 0 {
		return ""
	}
	return result.Content[0].Text
}

func recoveryGitMCP(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
}

func TestSyncBranchWriteToolListed(t *testing.T) {
	server, _, _ := newTestServer(t)
	server.allowWrite = true
	response := serve(t, server, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`+"\n")[0]
	var listed struct {
		Tools []struct {
			Name string `json:"name"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(response.Result, &listed); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, tool := range listed.Tools {
		if tool.Name == "sync_branch" {
			found = true
		}
	}
	if !found {
		t.Fatal("tool sync_branch ausente com allowWrite")
	}
	if !writeTool("sync_branch") {
		t.Fatal("sync_branch deveria ser tool de escrita")
	}
}

func TestSyncBranchToolContract(t *testing.T) {
	server, cfg, _ := newTestServer(t)
	server.allowWrite = true
	if err := control.WriteDaemonInfo(cfg, control.DaemonInfo{PID: os.Getpid(), Workers: 1, Interval: "1m", StartedAt: time.Now().UTC(), HeartbeatAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	response := serve(t, server, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"sync_branch","arguments":{"run_id":"run-1","confirm":true}}}`+"\n")[0]
	structured := toolStructured(t, response)
	if _, exists := structured["operation_id"]; exists {
		t.Fatalf("não deve existir operation_id no topo: %+v", structured)
	}
	operation, ok := structured["operation"].(map[string]any)
	if !ok {
		t.Fatalf("operation ausente: %+v", structured)
	}
	id, _ := operation["id"].(string)
	if !strings.HasPrefix(id, "op-") {
		t.Fatalf("operation.id = %q", id)
	}
	if operation["action"] != "sync_branch" || operation["run_id"] != "run-1" {
		t.Fatalf("operation = %+v", operation)
	}
	if structured["daemon"] == nil {
		t.Fatalf("daemon ausente: %+v", structured)
	}
}

func TestSyncBranchRequiresConfirmAndValidParameters(t *testing.T) {
	server, cfg, _ := newTestServer(t)
	server.allowWrite = true
	if err := control.WriteDaemonInfo(cfg, control.DaemonInfo{PID: os.Getpid(), HeartbeatAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	responses := serve(t, server, strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"sync_branch","arguments":{"run_id":"run-1"}}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"sync_branch","arguments":{"run_id":"run-1","confirm":false}}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"sync_branch","arguments":{"run_id":"run-1","confirm":true,"strategy":"squash"}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"sync_branch","arguments":{"run_id":"run-1","confirm":true,"strategy":"rebase"}}}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"sync_branch","arguments":{"run_id":"run-1","confirm":true,"strategy":"merge","force":true}}}`,
	}, "\n")+"\n")
	if text := toolFailureText(t, responses[0]); !strings.Contains(text, "confirm") {
		t.Fatalf("erro confirm ausente: %q", text)
	}
	if text := toolFailureText(t, responses[1]); !strings.Contains(text, "confirm") {
		t.Fatalf("erro confirm=false ausente: %q", text)
	}
	for _, response := range responses[2:] {
		if response.Error == nil || response.Error.Code != -32602 {
			t.Fatalf("esperado invalid params: %+v", response)
		}
	}
	ops, err := control.OpenOperationStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if operations, err := ops.List(0); err != nil || len(operations) != 0 {
		t.Fatalf("não deveria enfileirar: %+v err=%v", operations, err)
	}
}

func TestSyncBranchRequiresDaemon(t *testing.T) {
	server, cfg, _ := newTestServer(t)
	server.allowWrite = true
	response := serve(t, server, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"sync_branch","arguments":{"run_id":"run-1","confirm":true}}}`+"\n")[0]
	if text := toolFailureText(t, response); !strings.Contains(text, "daemon") {
		t.Fatalf("erro de daemon inesperado: %q", text)
	}
	ops, err := control.OpenOperationStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if operations, err := ops.List(0); err != nil || len(operations) != 0 {
		t.Fatalf("não deveria enfileirar sem daemon: %+v err=%v", operations, err)
	}
}

func TestSyncBranchRejectsCanonicalWorktreeRoot(t *testing.T) {
	ctx := context.Background()
	server, cfg, _ := newTestServer(t)
	server.allowWrite = true
	repo := t.TempDir()
	recoveryGitMCP(t, repo, "init", "-b", "main")
	recoveryGitMCP(t, repo, "config", "user.email", "test@example.com")
	recoveryGitMCP(t, repo, "config", "user.name", "Test")
	if err := os.WriteFile(filepath.Join(repo, "README.md"), []byte("# repo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	recoveryGitMCP(t, repo, "add", "-A")
	recoveryGitMCP(t, repo, "commit", "-m", "initial")
	cfg.Root = repo
	wt, err := worktree.Create(ctx, repo, cfg.DataDir(), "run-wt", "")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Root = wt.Path
	if err := control.WriteDaemonInfo(cfg, control.DaemonInfo{PID: os.Getpid(), HeartbeatAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	response := serve(t, server, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"sync_branch","arguments":{"run_id":"run-1","confirm":true}}}`+"\n")[0]
	if text := toolFailureText(t, response); !strings.Contains(text, "repositório principal") {
		t.Fatalf("erro de root canônico inesperado: %q", text)
	}
	ops, err := control.OpenOperationStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if operations, err := ops.List(0); err != nil || len(operations) != 0 {
		t.Fatalf("não deveria enfileirar com root de worktree: %+v err=%v", operations, err)
	}
}

func TestSyncBranchBusyWithActiveOperation(t *testing.T) {
	server, cfg, _ := newTestServer(t)
	server.allowWrite = true
	if err := control.WriteDaemonInfo(cfg, control.DaemonInfo{PID: os.Getpid(), HeartbeatAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	ops, err := control.OpenOperationStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ops.Enqueue(control.ActionSyncBranch, "run-1", map[string]any{"strategy": "merge"}); err != nil {
		t.Fatal(err)
	}
	response := serve(t, server, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"sync_branch","arguments":{"run_id":"run-1","confirm":true}}}`+"\n")[0]
	if text := toolFailureText(t, response); !strings.Contains(text, "busy") {
		t.Fatalf("erro busy inesperado: %q", text)
	}
}
