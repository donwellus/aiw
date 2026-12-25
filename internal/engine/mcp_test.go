package engine

import (
	"bufio"
	"bytes"
	"encoding/json"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/donwellus/aiw/internal/config"
)

func TestMCPConfigFiles(t *testing.T) {
	dir := t.TempDir()
	ec := config.EngineConfig{
		Driver: "claude",
		MCP: map[string]config.MCPServerConfig{
			"linear": {
				URL:     "https://mcp.linear.app/mcp/readonly",
				Headers: map[string]string{"Authorization": "Bearer secret"},
			},
		},
	}
	path, names, err := writeClaudeMCP(dir, "claude", ec)
	if err != nil {
		t.Fatal(err)
	}
	if len(names) != 1 || names[0] != "linear" {
		t.Fatalf("names = %v", names)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %v", info.Mode().Perm())
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var claude struct {
		Servers map[string]struct {
			Type    string            `json:"type"`
			URL     string            `json:"url"`
			Headers map[string]string `json:"headers"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal(data, &claude); err != nil {
		t.Fatal(err)
	}
	if claude.Servers["linear"].Type != "http" || claude.Servers["linear"].URL == "" {
		t.Fatalf("config claude inesperada: %s", data)
	}
	if claude.Servers["linear"].Headers["Authorization"] != "Bearer secret" {
		t.Fatalf("header ausente: %s", data)
	}

	openPath, err := writeOpencodeMCP(dir, "opencode", ec)
	if err != nil {
		t.Fatal(err)
	}
	data, err = os.ReadFile(openPath)
	if err != nil {
		t.Fatal(err)
	}
	var open struct {
		MCP struct {
			Servers map[string]struct {
				Type  string `json:"type"`
				URL   string `json:"url"`
				OAuth bool   `json:"oauth"`
			} `json:"servers"`
		} `json:"mcp"`
		Permissions []struct {
			Action string `json:"action"`
		} `json:"permissions"`
	}
	if err := json.Unmarshal(data, &open); err != nil {
		t.Fatal(err)
	}
	server := open.MCP.Servers["linear"]
	if server.Type != "remote" || server.URL == "" || server.OAuth {
		t.Fatalf("config opencode inesperada: %s", data)
	}
	if len(open.Permissions) != 1 || open.Permissions[0].Action != "linear_*" {
		t.Fatalf("permissões inesperadas: %s", data)
	}
}

func TestMCPConfigSkipsEmptyAuth(t *testing.T) {
	dir := t.TempDir()
	ec := config.EngineConfig{
		Driver: "claude",
		MCP: map[string]config.MCPServerConfig{
			"linear": {
				URL:     "https://mcp.linear.app/mcp/readonly",
				Headers: map[string]string{"Authorization": "Bearer "},
			},
		},
	}
	path, names, err := writeClaudeMCP(dir, "claude", ec)
	if err != nil {
		t.Fatal(err)
	}
	if path != "" || len(names) != 0 {
		t.Fatalf("MCP sem token deveria ser ignorado: path=%q names=%v", path, names)
	}
	if _, err := os.Stat(filepath.Join(dir, "mcp")); !os.IsNotExist(err) {
		t.Fatal("diretório MCP não deveria ter sido criado")
	}
}

func TestMCPConfigRemoteRegressionFieldsAndPermissions(t *testing.T) {
	dir := t.TempDir()
	ec := config.EngineConfig{
		Driver: "claude",
		MCP: map[string]config.MCPServerConfig{
			"linear": {
				URL:     "https://mcp.linear.app/mcp/readonly",
				Headers: map[string]string{"Authorization": "Bearer token-remoto"},
			},
		},
	}
	claudePath, names, err := writeClaudeMCP(dir, "claude", ec)
	if err != nil {
		t.Fatal(err)
	}
	if len(names) != 1 || names[0] != "linear" {
		t.Fatalf("names = %v", names)
	}
	assertMCPPermissions(t, claudePath)

	var claude struct {
		Servers map[string]map[string]any `json:"mcpServers"`
	}
	data, err := os.ReadFile(claudePath)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &claude); err != nil {
		t.Fatal(err)
	}
	server := claude.Servers["linear"]
	if server["type"] != "http" || server["url"] != "https://mcp.linear.app/mcp/readonly" {
		t.Fatalf("claude remoto inesperado: %s", data)
	}
	headers, ok := server["headers"].(map[string]any)
	if !ok || headers["Authorization"] != "Bearer token-remoto" {
		t.Fatalf("headers claude inesperados: %s", data)
	}
	for _, absent := range []string{"command", "args", "env", "cwd"} {
		if _, ok := server[absent]; ok {
			t.Fatalf("campo local %q não deveria aparecer no remoto: %s", absent, data)
		}
	}

	openPath, err := writeOpencodeMCP(dir, "opencode", ec)
	if err != nil {
		t.Fatal(err)
	}
	assertMCPPermissions(t, openPath)
	data, err = os.ReadFile(openPath)
	if err != nil {
		t.Fatal(err)
	}
	var open struct {
		MCP struct {
			Servers map[string]map[string]any `json:"servers"`
		} `json:"mcp"`
		Permissions []struct {
			Action   string `json:"action"`
			Resource string `json:"resource"`
			Effect   string `json:"effect"`
		} `json:"permissions"`
	}
	if err := json.Unmarshal(data, &open); err != nil {
		t.Fatal(err)
	}
	remote := open.MCP.Servers["linear"]
	if remote["type"] != "remote" || remote["url"] != "https://mcp.linear.app/mcp/readonly" {
		t.Fatalf("opencode remoto inesperado: %s", data)
	}
	if oauth, ok := remote["oauth"]; !ok || oauth != false {
		t.Fatalf("oauth deveria ser false explícito: %s", data)
	}
	if codemode, ok := remote["codemode"]; !ok || codemode != false {
		t.Fatalf("codemode deveria ser false explícito: %s", data)
	}
	openHeaders, ok := remote["headers"].(map[string]any)
	if !ok || openHeaders["Authorization"] != "Bearer token-remoto" {
		t.Fatalf("headers opencode inesperados: %s", data)
	}
	for _, absent := range []string{"command", "cwd", "environment"} {
		if _, ok := remote[absent]; ok {
			t.Fatalf("campo local %q não deveria aparecer no remoto: %s", absent, data)
		}
	}
	if len(open.Permissions) != 1 || open.Permissions[0].Action != "linear_*" {
		t.Fatalf("permissões inesperadas: %s", data)
	}
}

func TestMCPConfigLocalRendering(t *testing.T) {
	dir := t.TempDir()
	ec := config.EngineConfig{
		Driver: "claude",
		MCP: map[string]config.MCPServerConfig{
			"fs": {
				Command:     []string{"npx", "-y", "server-filesystem", "."},
				Cwd:         "/tmp/projeto",
				Environment: map[string]string{"API_KEY": "segredo-local"},
			},
		},
	}
	claudePath, names, err := writeClaudeMCP(dir, "claude", ec)
	if err != nil {
		t.Fatal(err)
	}
	if len(names) != 1 || names[0] != "fs" {
		t.Fatalf("names = %v", names)
	}
	assertMCPPermissions(t, claudePath)
	var claude struct {
		Servers map[string]map[string]any `json:"mcpServers"`
	}
	data, err := os.ReadFile(claudePath)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &claude); err != nil {
		t.Fatal(err)
	}
	local := claude.Servers["fs"]
	if local["type"] != "stdio" || local["command"] != "npx" || local["cwd"] != "/tmp/projeto" {
		t.Fatalf("claude local inesperado: %s", data)
	}
	args, ok := local["args"].([]any)
	if !ok || len(args) != 3 || args[0] != "-y" || args[1] != "server-filesystem" || args[2] != "." {
		t.Fatalf("args inesperados: %s", data)
	}
	env, ok := local["env"].(map[string]any)
	if !ok || env["API_KEY"] != "segredo-local" {
		t.Fatalf("env inesperado: %s", data)
	}
	for _, absent := range []string{"url", "headers"} {
		if _, ok := local[absent]; ok {
			t.Fatalf("campo remoto %q não deveria aparecer no local: %s", absent, data)
		}
	}

	openPath, err := writeOpencodeMCP(dir, "opencode", ec)
	if err != nil {
		t.Fatal(err)
	}
	assertMCPPermissions(t, openPath)
	data, err = os.ReadFile(openPath)
	if err != nil {
		t.Fatal(err)
	}
	var open struct {
		MCP struct {
			Servers map[string]map[string]any `json:"servers"`
		} `json:"mcp"`
		Permissions []struct {
			Action string `json:"action"`
		} `json:"permissions"`
	}
	if err := json.Unmarshal(data, &open); err != nil {
		t.Fatal(err)
	}
	local = open.MCP.Servers["fs"]
	if local["type"] != "local" || local["cwd"] != "/tmp/projeto" {
		t.Fatalf("opencode local inesperado: %s", data)
	}
	cmd, ok := local["command"].([]any)
	if !ok || len(cmd) != 4 || cmd[0] != "npx" || cmd[3] != "." {
		t.Fatalf("command inesperado: %s", data)
	}
	environment, ok := local["environment"].(map[string]any)
	if !ok || environment["API_KEY"] != "segredo-local" {
		t.Fatalf("environment inesperado: %s", data)
	}
	for _, absent := range []string{"url", "oauth", "codemode", "headers"} {
		if _, ok := local[absent]; ok {
			t.Fatalf("campo remoto %q não deveria aparecer no local: %s", absent, data)
		}
	}
	if len(open.Permissions) != 1 || open.Permissions[0].Action != "fs_*" {
		t.Fatalf("permissões inesperadas: %s", data)
	}
}

func TestMCPConfigLocalOmitsEmptyOptionalFields(t *testing.T) {
	dir := t.TempDir()
	ec := config.EngineConfig{
		Driver: "claude",
		MCP: map[string]config.MCPServerConfig{
			"fs": {Command: []string{"helper"}},
		},
	}
	claudePath, _, err := writeClaudeMCP(dir, "claude", ec)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(claudePath)
	if err != nil {
		t.Fatal(err)
	}
	var claude struct {
		Servers map[string]map[string]any `json:"mcpServers"`
	}
	if err := json.Unmarshal(data, &claude); err != nil {
		t.Fatal(err)
	}
	for _, absent := range []string{"args", "env", "cwd", "url", "headers"} {
		if _, ok := claude.Servers["fs"][absent]; ok {
			t.Fatalf("campo %q deveria ser omitido: %s", absent, data)
		}
	}
	openPath, err := writeOpencodeMCP(dir, "opencode", ec)
	if err != nil {
		t.Fatal(err)
	}
	data, err = os.ReadFile(openPath)
	if err != nil {
		t.Fatal(err)
	}
	var open struct {
		MCP struct {
			Servers map[string]map[string]any `json:"servers"`
		} `json:"mcp"`
	}
	if err := json.Unmarshal(data, &open); err != nil {
		t.Fatal(err)
	}
	for _, absent := range []string{"cwd", "environment", "url", "oauth", "codemode", "headers"} {
		if _, ok := open.MCP.Servers["fs"][absent]; ok {
			t.Fatalf("campo %q deveria ser omitido: %s", absent, data)
		}
	}
}

func TestMCPConfigEnabledFalseIgnored(t *testing.T) {
	for _, server := range []config.MCPServerConfig{
		{URL: "https://example.test/mcp", Enabled: boolPtr(false)},
		{Command: []string{"helper"}, Enabled: boolPtr(false)},
	} {
		dir := t.TempDir()
		ec := config.EngineConfig{Driver: "claude", MCP: map[string]config.MCPServerConfig{"srv": server}}
		claudePath, names, err := writeClaudeMCP(dir, "claude", ec)
		if err != nil {
			t.Fatal(err)
		}
		if claudePath != "" || len(names) != 0 {
			t.Fatalf("enabled:false deveria ser ignorado: path=%q names=%v", claudePath, names)
		}
		openPath, err := writeOpencodeMCP(dir, "opencode", ec)
		if err != nil {
			t.Fatal(err)
		}
		if openPath != "" {
			t.Fatalf("enabled:false deveria ser ignorado no opencode: path=%q", openPath)
		}
		if _, err := os.Stat(filepath.Join(dir, "mcp")); !os.IsNotExist(err) {
			t.Fatal("diretório MCP não deveria ter sido criado")
		}
	}
}

func TestMCPConfigEmptyAuthWarningDoesNotLeak(t *testing.T) {
	var logs bytes.Buffer
	original := log.Writer()
	log.SetOutput(&logs)
	defer log.SetOutput(original)

	const secret = "header-secret-sentinel"
	dir := t.TempDir()
	ec := config.EngineConfig{
		Driver: "claude",
		MCP: map[string]config.MCPServerConfig{
			"linear": {
				URL: "https://example.test/mcp",
				Headers: map[string]string{
					"Authorization": "Bearer ",
					"X-Api-Key":     secret,
				},
			},
		},
	}
	path, names, err := writeClaudeMCP(dir, "claude", ec)
	if err != nil {
		t.Fatal(err)
	}
	if path != "" || len(names) != 0 {
		t.Fatalf("MCP sem token deveria ser ignorado: path=%q names=%v", path, names)
	}
	output := logs.String()
	if !strings.Contains(output, "header de autenticação vazio") {
		t.Fatalf("aviso ausente: %q", output)
	}
	if strings.Contains(output, secret) || strings.Contains(output, "Bearer") {
		t.Fatalf("log vazou header: %q", output)
	}
}

func TestMCPConfigInvalidDoesNotLeakSecrets(t *testing.T) {
	const secret = "erro-secret-sentinel"
	dir := t.TempDir()
	ec := config.EngineConfig{
		Driver: "claude",
		MCP: map[string]config.MCPServerConfig{
			"local": {
				Type:    "local",
				Command: []string{"helper"},
				URL:     "https://example.test/mcp",
				Headers: map[string]string{"Authorization": secret},
			},
		},
	}
	if _, _, err := writeClaudeMCP(dir, "claude", ec); err == nil {
		t.Fatal("esperava erro de validação")
	} else if !strings.Contains(err.Error(), "engines.claude.mcp.local.url") || strings.Contains(err.Error(), secret) {
		t.Fatalf("erro inesperado: %v", err)
	}
	if _, err := writeOpencodeMCP(dir, "opencode", ec); err == nil {
		t.Fatal("esperava erro de validação")
	} else if !strings.Contains(err.Error(), "engines.opencode.mcp.local.url") || strings.Contains(err.Error(), secret) {
		t.Fatalf("erro inesperado: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "mcp")); !os.IsNotExist(err) {
		t.Fatal("diretório MCP não deveria ter sido criado")
	}
}

func TestMCPConfigLocalFakeStdioHandshake(t *testing.T) {
	dir := t.TempDir()
	workdir := t.TempDir()
	recordPath := filepath.Join(t.TempDir(), "handshake.json")
	const sentinel = "env-secret-sentinel"

	ec := config.EngineConfig{
		Driver: "claude",
		MCP: map[string]config.MCPServerConfig{
			"fake": {
				Command: []string{
					os.Args[0],
					"-test.run=^TestMCPFakeHelperProcess$",
					"--",
				},
				Cwd: workdir,
				Environment: map[string]string{
					"AIW_MCP_FAKE_HELPER": "1",
					"AIW_MCP_FAKE_OUTPUT": recordPath,
					"AIW_MCP_FAKE_VALUE":  sentinel,
				},
			},
		},
	}

	claudePath, names, err := writeClaudeMCP(dir, "claude", ec)
	if err != nil {
		t.Fatal(err)
	}
	if len(names) != 1 || names[0] != "fake" {
		t.Fatalf("names = %v", names)
	}
	if _, err := os.Stat(recordPath); !os.IsNotExist(err) {
		t.Fatal("renderização não deveria iniciar o servidor MCP local")
	}

	data, err := os.ReadFile(claudePath)
	if err != nil {
		t.Fatal(err)
	}
	var claude struct {
		Servers map[string]struct {
			Type    string            `json:"type"`
			Command string            `json:"command"`
			Args    []string          `json:"args"`
			Env     map[string]string `json:"env"`
			Cwd     string            `json:"cwd"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal(data, &claude); err != nil {
		t.Fatal(err)
	}
	rendered := claude.Servers["fake"]
	if rendered.Type != "stdio" || rendered.Command == "" || rendered.Cwd != workdir {
		t.Fatalf("config renderizada inesperada: %s", data)
	}

	args := append([]string{}, rendered.Args...)
	cmd := exec.Command(rendered.Command, args...)
	cmd.Dir = rendered.Cwd
	cmd.Env = append(os.Environ(), envSlice(rendered.Env)...)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	if _, err := stdin.Write([]byte(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}` + "\n")); err != nil {
		t.Fatal(err)
	}
	reader := bufio.NewReader(stdout)
	line, err := reader.ReadString('\n')
	if err != nil {
		t.Fatalf("lendo resposta initialize: %v (stderr=%s)", err, stderr.String())
	}
	var response struct {
		JSONRPC string `json:"jsonrpc"`
		ID      int    `json:"id"`
		Result  struct {
			ServerInfo struct {
				Name string `json:"name"`
			} `json:"serverInfo"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(line), &response); err != nil {
		t.Fatalf("resposta initialize inválida %q: %v", line, err)
	}
	if response.ID != 1 || response.Result.ServerInfo.Name != "fake-mcp" {
		t.Fatalf("resposta initialize inesperada: %q", line)
	}
	if _, err := stdin.Write([]byte(`{"jsonrpc":"2.0","method":"notifications/initialized"}` + "\n")); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatalf("helper falhou: %v (stderr=%s)", err, stderr.String())
	}

	recordData, err := os.ReadFile(recordPath)
	if err != nil {
		t.Fatalf("helper não gravou registro: %v", err)
	}
	var record struct {
		Cwd   string `json:"cwd"`
		Value string `json:"value"`
	}
	if err := json.Unmarshal(recordData, &record); err != nil {
		t.Fatal(err)
	}
	wantCwd, _ := filepath.EvalSymlinks(workdir)
	gotCwd, _ := filepath.EvalSymlinks(record.Cwd)
	if gotCwd != wantCwd {
		t.Fatalf("cwd = %q, esperado %q", record.Cwd, workdir)
	}
	if record.Value != sentinel {
		t.Fatalf("variável de ambiente não chegou ao processo: %+v", record)
	}
}

func TestMCPFakeHelperProcess(t *testing.T) {
	if os.Getenv("AIW_MCP_FAKE_HELPER") != "1" {
		return
	}
	scanner := bufio.NewScanner(os.Stdin)
	for scanner.Scan() {
		var req struct {
			JSONRPC string          `json:"jsonrpc"`
			ID      json.RawMessage `json:"id"`
			Method  string          `json:"method"`
		}
		if err := json.Unmarshal(scanner.Bytes(), &req); err != nil {
			continue
		}
		switch req.Method {
		case "initialize":
			response := `{"jsonrpc":"2.0","id":` + string(req.ID) + `,"result":{"protocolVersion":"2024-11-05","capabilities":{},"serverInfo":{"name":"fake-mcp","version":"0.1"}}}` + "\n"
			if _, err := os.Stdout.WriteString(response); err != nil {
				os.Exit(2)
			}
		case "notifications/initialized":
			cwd, _ := os.Getwd()
			record, _ := json.Marshal(map[string]string{
				"cwd":   cwd,
				"value": os.Getenv("AIW_MCP_FAKE_VALUE"),
			})
			if path := os.Getenv("AIW_MCP_FAKE_OUTPUT"); path != "" {
				if err := os.WriteFile(path, record, 0o600); err != nil {
					os.Exit(3)
				}
			}
			os.Exit(0)
		}
	}
	os.Exit(1)
}

func assertMCPSecretAbsent(t *testing.T, label, text string, secrets ...string) {
	t.Helper()
	for _, secret := range secrets {
		if strings.Contains(text, secret) {
			t.Fatalf("%s vazou segredo MCP %q", label, secret)
		}
	}
}

func assertMCPPermissions(t *testing.T, path string) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("modo arquivo %s = %o, esperado 600", path, info.Mode().Perm())
	}
	dirInfo, err := os.Stat(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	if dirInfo.Mode().Perm() != 0o700 {
		t.Fatalf("modo diretório %s = %o, esperado 700", filepath.Dir(path), dirInfo.Mode().Perm())
	}
}

func boolPtr(value bool) *bool {
	return &value
}

func envSlice(values map[string]string) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	// Ordem estável não é necessária para o exec, mas facilita debug.
	for i := 0; i < len(keys); i++ {
		for j := i + 1; j < len(keys); j++ {
			if keys[j] < keys[i] {
				keys[i], keys[j] = keys[j], keys[i]
			}
		}
	}
	out := make([]string, 0, len(keys))
	for _, key := range keys {
		out = append(out, key+"="+values[key])
	}
	return out
}
