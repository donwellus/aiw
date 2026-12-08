package mcpserver

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/state"
)

const mcpConfigBase = `engines:
  fake:
    driver: fake
defaults:
  engine: fake
sources:
  folder:
    driver: folder
default_source: folder
`

func newConfigTestServer(t *testing.T, allowWrite bool, content string) (*Server, *config.Config) {
	t.Helper()
	root := t.TempDir()
	path := filepath.Join(root, ".aiw", "config.yaml")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(root, "")
	if err != nil {
		t.Fatal(err)
	}
	store, err := state.Open(cfg.StateDir())
	if err != nil {
		t.Fatal(err)
	}
	return New(cfg, store, "test", allowWrite, strings.NewReader(""), &bytes.Buffer{}), cfg
}

func toolNames(t *testing.T, responses []testResponse) map[string]bool {
	t.Helper()
	var listed struct {
		Tools []struct {
			Name string `json:"name"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(responses[0].Result, &listed); err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, tool := range listed.Tools {
		names[tool.Name] = true
	}
	return names
}

func TestConfigToolsList(t *testing.T) {
	server, _ := newConfigTestServer(t, false, mcpConfigBase)
	responses := serve(t, server, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`+"\n")
	names := toolNames(t, responses)
	if !names["config_get"] || !names["config_preview"] {
		t.Fatalf("ferramentas read-only ausentes: %+v", names)
	}
	if names["config_apply"] {
		t.Fatal("config_apply não deveria aparecer sem allowWrite")
	}

	server, _ = newConfigTestServer(t, true, mcpConfigBase)
	responses = serve(t, server, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`+"\n")
	names = toolNames(t, responses)
	if !names["config_apply"] {
		t.Fatalf("config_apply ausente com allowWrite: %+v", names)
	}
}

func TestConfigApplyRequiresAllowWrite(t *testing.T) {
	server, _ := newConfigTestServer(t, false, mcpConfigBase)
	responses := serve(t, server, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"config_apply","arguments":{"preview_id":"cp-0123456789abcdef","confirm":true,"reason":"x"}}}`+"\n")
	if responses[0].Error == nil || !strings.Contains(responses[0].Error.Message, "escrita desabilitada") {
		t.Fatalf("resposta = %+v", responses[0])
	}
}

func TestConfigApplyRequiresConfirmReasonPreview(t *testing.T) {
	server, cfg := newConfigTestServer(t, true, mcpConfigBase)
	inputs := []string{
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"config_apply","arguments":{"confirm":true,"reason":"x"}}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"config_apply","arguments":{"preview_id":"cp-0123456789abcdef","reason":"x"}}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"config_apply","arguments":{"preview_id":"cp-0123456789abcdef","confirm":true}}}`,
	}
	responses := serve(t, server, strings.Join(inputs, "\n")+"\n")
	if len(responses) != 3 {
		t.Fatalf("respostas = %d", len(responses))
	}
	for _, response := range responses {
		if response.Error != nil {
			t.Fatalf("erro rpc inesperado: %+v", response.Error)
		}
		var result callResult
		if err := json.Unmarshal(response.Result, &result); err != nil {
			t.Fatal(err)
		}
		if !result.IsError {
			t.Fatalf("esperava isError: %s", response.Result)
		}
	}
	before, err := os.ReadFile(cfg.Path)
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != mcpConfigBase {
		t.Fatal("config alterado por apply inválido")
	}
}

func TestConfigGetRedacted(t *testing.T) {
	content := `engines:
  fake:
    driver: fake
    mcp:
      linear:
        url: https://example.test/mcp
        headers:
          Authorization: Bearer mcp-secret
defaults:
  engine: fake
telemetry:
  provider: langfuse
  public_key: pk-mcp
  secret_key: sk-mcp
sources:
  folder:
    driver: folder
default_source: folder
`
	server, _ := newConfigTestServer(t, false, content)
	responses := serve(t, server, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"config_get","arguments":{}}}`+"\n")
	if responses[0].Error != nil {
		t.Fatalf("erro: %+v", responses[0].Error)
	}
	text := string(responses[0].Result)
	for _, secret := range []string{"mcp-secret", "pk-mcp", "sk-mcp"} {
		if strings.Contains(text, secret) {
			t.Fatalf("segredo %q vazou: %s", secret, text)
		}
	}
}

func TestConfigPreviewAndApplyTasksStates(t *testing.T) {
	content := `engines:
  fake:
    driver: fake
defaults:
  engine: fake
tasks:
  driver: folder
  path: ./tasks
`
	server, cfg := newConfigTestServer(t, true, content)
	previewResp := serve(t, server, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"config_preview","arguments":{"set":{"tasks.canceled_state":"Canceled","tasks.failed_state":"none"}}}}`+"\n")
	if previewResp[0].Error != nil {
		t.Fatalf("preview erro: %+v", previewResp[0].Error)
	}
	var previewResult struct {
		StructuredContent struct {
			PreviewID string `json:"preview_id"`
		} `json:"structuredContent"`
	}
	if err := json.Unmarshal(previewResp[0].Result, &previewResult); err != nil {
		t.Fatal(err)
	}
	previewID := previewResult.StructuredContent.PreviewID
	if !strings.HasPrefix(previewID, "cp-") {
		t.Fatalf("preview_id = %q (%s)", previewID, previewResp[0].Result)
	}
	applyArgs, _ := json.Marshal(map[string]any{"preview_id": previewID, "confirm": true, "reason": "coordinator"})
	applyResp := serve(t, server, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"config_apply","arguments":`+string(applyArgs)+`}}`+"\n")
	if applyResp[0].Error != nil {
		t.Fatalf("apply erro: %+v", applyResp[0].Error)
	}
	loaded, err := config.Load(cfg.Root, "")
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Tasks == nil || loaded.Tasks.CanceledState != "Canceled" || loaded.Tasks.FailedState != "none" {
		t.Fatalf("tasks = %+v", loaded.Tasks)
	}
}

func TestConfigGetIncludesWarnings(t *testing.T) {
	content := `engines:
  fake:
    driver: fake
defaults:
  engine: fake
tasks:
  driver: folder
  failed_sate: In Progress
codebase:
  path: .
`
	server, _ := newConfigTestServer(t, false, content)
	response := serve(t, server, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"config_get","arguments":{}}}`+"\n")[0]
	if response.Error != nil {
		t.Fatalf("erro: %+v", response.Error)
	}
	want := "chave desconhecida em tasks.failed_sate; sugestão: tasks.failed_state"
	result := toolStructured(t, response)
	warnings, ok := result["warnings"].([]any)
	if !ok || len(warnings) != 1 || warnings[0] != want {
		t.Fatalf("structuredContent.warnings = %#v", result["warnings"])
	}
	if !strings.Contains(string(response.Result), want) {
		t.Fatalf("texto JSON sem o aviso: %s", response.Result)
	}
}

func TestConfigPreviewIncludesWarnings(t *testing.T) {
	content := `engines:
  fake:
    driver: fake
defaults:
  engine: fake
tasks:
  driver: folder
  failed_sate: In Progress
codebase:
  path: .
`
	server, _ := newConfigTestServer(t, true, content)
	response := serve(t, server, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"config_preview","arguments":{"set":{"defaults.workers":3}}}}`+"\n")[0]
	if response.Error != nil {
		t.Fatalf("erro: %+v", response.Error)
	}
	want := "chave desconhecida em tasks.failed_sate; sugestão: tasks.failed_state"
	result := toolStructured(t, response)
	warnings, ok := result["warnings"].([]any)
	if !ok {
		t.Fatalf("structuredContent.warnings ausente: %#v", result)
	}
	found := false
	for _, warning := range warnings {
		if warning == want {
			found = true
		}
	}
	if !found {
		t.Fatalf("structuredContent.warnings = %#v", warnings)
	}
}

func TestConfigPreviewAndApply(t *testing.T) {
	server, cfg := newConfigTestServer(t, true, mcpConfigBase)
	previewResp := serve(t, server, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"config_preview","arguments":{"set":{"delivery.pr":true}}}}`+"\n")
	if previewResp[0].Error != nil {
		t.Fatalf("preview erro: %+v", previewResp[0].Error)
	}
	var previewResult struct {
		StructuredContent struct {
			PreviewID string `json:"preview_id"`
		} `json:"structuredContent"`
	}
	if err := json.Unmarshal(previewResp[0].Result, &previewResult); err != nil {
		t.Fatal(err)
	}
	previewID := previewResult.StructuredContent.PreviewID
	if !strings.HasPrefix(previewID, "cp-") {
		t.Fatalf("preview_id = %q (%s)", previewID, previewResp[0].Result)
	}
	applyArgs, _ := json.Marshal(map[string]any{"preview_id": previewID, "confirm": true, "reason": "coordinator"})
	applyResp := serve(t, server, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"config_apply","arguments":`+string(applyArgs)+`}}`+"\n")
	if applyResp[0].Error != nil {
		t.Fatalf("apply erro: %+v", applyResp[0].Error)
	}
	var applyResult struct {
		IsError           bool `json:"isError"`
		StructuredContent struct {
			Applied bool `json:"applied"`
		} `json:"structuredContent"`
	}
	if err := json.Unmarshal(applyResp[0].Result, &applyResult); err != nil {
		t.Fatal(err)
	}
	if applyResult.IsError || !applyResult.StructuredContent.Applied {
		t.Fatalf("apply = %s", applyResp[0].Result)
	}
	changes := filepath.Join(cfg.DataDir(), "control", "config", "changes")
	entries, err := os.ReadDir(changes)
	if err != nil || len(entries) == 0 {
		t.Fatalf("auditoria ausente: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(changes, entries[0].Name()))
	if err != nil {
		t.Fatal(err)
	}
	var audit struct {
		Origin  string `json:"origin"`
		Applied bool   `json:"applied"`
	}
	if err := json.Unmarshal(data, &audit); err != nil {
		t.Fatal(err)
	}
	if audit.Origin != "coordinator" || !audit.Applied {
		t.Fatalf("audit = %+v", audit)
	}
}
