package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/donwellus/aiw/internal/config"
)

func writeOpencodeArgCaptureScript(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	script := filepath.Join(dir, "opencode-capture.sh")
	body := `#!/bin/sh
printf '%s\n' "$@" > "$CAPTURE_ARGS"
env > "$CAPTURE_ENV"
printf '%s' "$OPENCODE_CONFIG" > "$CAPTURE_CONFIG"
printf '%s\n' '{"type":"text","text":"ok"}'
`
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	return script
}

func TestOpencodeRunAddsAgentArgStableOrder(t *testing.T) {
	script := writeOpencodeArgCaptureScript(t)
	argsPath := filepath.Join(t.TempDir(), "args.txt")
	cfg := config.EngineConfig{
		Driver:    "opencode",
		Bin:       script,
		ExtraArgs: []string{"--extra", "value"},
	}
	eng, err := NewOpencode("opencode", cfg, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	res, err := eng.Run(context.Background(), Request{
		Stage:   "requirements",
		Prompt:  "prompt-sentinel",
		Workdir: t.TempDir(),
		Model:   "provider/model",
		Agent:   "aiw-research",
		Env:     []string{"CAPTURE_ARGS=" + argsPath},
	})
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(argsPath)
	if err != nil {
		t.Fatal(err)
	}
	args := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	want := []string{"run", "--format", "json", "--model", "provider/model", "--agent", "aiw-research", "--extra", "value", "prompt-sentinel"}
	if strings.Join(args, "|") != strings.Join(want, "|") {
		t.Fatalf("argv = %#v; esperado %#v", args, want)
	}
	if !strings.Contains(res.Command, "--agent aiw-research") {
		t.Fatalf("Command = %q; esperado conter --agent", res.Command)
	}
	if strings.Contains(res.Command, "prompt-sentinel") {
		t.Fatalf("Command não deveria conter prompt: %q", res.Command)
	}

	// Sem agente, --agent não é emitido.
	if _, err := eng.Run(context.Background(), Request{
		Stage:   "implement",
		Prompt:  "sem-agent",
		Workdir: t.TempDir(),
		Env:     []string{"CAPTURE_ARGS=" + argsPath},
	}); err != nil {
		t.Fatal(err)
	}
	data, err = os.ReadFile(argsPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "--agent") {
		t.Fatalf("argv sem agente contém --agent:\n%s", data)
	}
}

func restrictedOpencodeConfig(t *testing.T) config.EngineConfig {
	t.Helper()
	return config.EngineConfig{
		Driver: "opencode",
		Bin:    "opencode",
		MCP: map[string]config.MCPServerConfig{
			"allowed": {
				Command:     []string{"helper", "--serve"},
				Environment: map[string]string{"API_KEY": "env-secret-sentinel"},
			},
			"blocked": {
				URL:     "https://mcp.example.test/mcp",
				Headers: map[string]string{"Authorization": "Bearer header-secret-sentinel"},
			},
		},
	}
}

func readJSONMap(t *testing.T, path string) map[string]any {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var parsed map[string]any
	if err := json.Unmarshal(data, &parsed); err != nil {
		t.Fatalf("json inválido em %s: %v", path, err)
	}
	return parsed
}

func opencodeServerKeys(parsed map[string]any) []string {
	mcpMap, _ := parsed["mcp"].(map[string]any)
	servers, _ := mcpMap["servers"].(map[string]any)
	keys := make([]string, 0, len(servers))
	for key := range servers {
		keys = append(keys, key)
	}
	return keys
}

func opencodePermissionActions(parsed map[string]any) []string {
	raw, _ := parsed["permissions"].([]any)
	actions := make([]string, 0, len(raw))
	for _, item := range raw {
		entry, _ := item.(map[string]any)
		if action, ok := entry["action"].(string); ok {
			actions = append(actions, action)
		}
	}
	return actions
}

func TestOpencodeMCPRestrictedPerCall(t *testing.T) {
	script := writeOpencodeArgCaptureScript(t)
	dataDir := filepath.Join(t.TempDir(), ".aiw")
	cfg := restrictedOpencodeConfig(t)
	cfg.Bin = script
	eng, err := NewOpencode("opencode", cfg, dataDir)
	if err != nil {
		t.Fatal(err)
	}
	configOut := filepath.Join(t.TempDir(), "config.txt")
	envOut := filepath.Join(t.TempDir(), "env.txt")
	argsOut := filepath.Join(t.TempDir(), "args.txt")
	res, err := eng.Run(context.Background(), Request{
		Stage:         "requirements",
		Prompt:        "prompt",
		Workdir:       t.TempDir(),
		Agent:         "aiw-research",
		MCPRestricted: true,
		MCPAllowlist:  []string{"allowed"},
		Env: []string{
			"CAPTURE_CONFIG=" + configOut,
			"CAPTURE_ENV=" + envOut,
			"CAPTURE_ARGS=" + argsOut,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	pathData, err := os.ReadFile(configOut)
	if err != nil {
		t.Fatal(err)
	}
	usedPath := strings.TrimSpace(string(pathData))
	if usedPath == "" || strings.HasSuffix(usedPath, "opencode-opencode.json") {
		t.Fatalf("OPENCODE_CONFIG = %q; esperado arquivo filtrado por hash", usedPath)
	}
	assertMCPPermissions(t, usedPath)
	parsed := readJSONMap(t, usedPath)
	servertKeys := opencodeServerKeys(parsed)
	if len(servertKeys) != 1 || servertKeys[0] != "allowed" {
		t.Fatalf("servidores = %v; esperado apenas allowed", servertKeys)
	}
	actions := opencodePermissionActions(parsed)
	if len(actions) != 1 || actions[0] != "allowed_*" {
		t.Fatalf("permissões = %v; esperado allowed_*", actions)
	}
	envData, _ := os.ReadFile(envOut)
	argsData, _ := os.ReadFile(argsOut)
	for _, secret := range []string{"env-secret-sentinel", "header-secret-sentinel"} {
		for label, value := range map[string]string{
			"env":     string(envData),
			"args":    string(argsData),
			"command": res.Command,
			"output":  res.Output,
			"raw":     string(res.Raw),
		} {
			assertMCPSecretAbsent(t, label, value, secret)
		}
	}

	// Restrição vazia gera arquivo próprio sem servidores nem permissões.
	configOutEmpty := filepath.Join(t.TempDir(), "config-empty.txt")
	if _, err := eng.Run(context.Background(), Request{
		Stage:         "requirements",
		Prompt:        "prompt",
		Workdir:       t.TempDir(),
		MCPRestricted: true,
		MCPAllowlist:  []string{},
		Env:           []string{"CAPTURE_CONFIG=" + configOutEmpty},
	}); err != nil {
		t.Fatal(err)
	}
	emptyPathData, _ := os.ReadFile(configOutEmpty)
	emptyUsed := strings.TrimSpace(string(emptyPathData))
	if emptyUsed == "" || emptyUsed == usedPath {
		t.Fatalf("config restrito vazio = %q; esperado arquivo próprio", emptyUsed)
	}
	parsedEmpty := readJSONMap(t, emptyUsed)
	if keys := opencodeServerKeys(parsedEmpty); len(keys) != 0 {
		t.Fatalf("config vazio expôs servidores: %v", keys)
	}
	if actions := opencodePermissionActions(parsedEmpty); len(actions) != 0 {
		t.Fatalf("config vazio expôs permissões: %v", actions)
	}
}

func TestOpencodeMCPRestrictedConcurrentCalls(t *testing.T) {
	script := writeOpencodeArgCaptureScript(t)
	dataDir := filepath.Join(t.TempDir(), ".aiw")
	cfg := restrictedOpencodeConfig(t)
	cfg.Bin = script
	eng, err := NewOpencode("opencode", cfg, dataDir)
	if err != nil {
		t.Fatal(err)
	}
	const calls = 12
	var wg sync.WaitGroup
	errs := make(chan error, calls)
	for i := 0; i < calls; i++ {
		i := i
		wg.Add(1)
		go func() {
			defer wg.Done()
			allow := "allowed"
			if i%2 == 1 {
				allow = "blocked"
			}
			configOut := filepath.Join(t.TempDir(), fmt.Sprintf("config-%d.txt", i))
			if _, err := eng.Run(context.Background(), Request{
				Stage:         "requirements",
				Prompt:        "prompt",
				Workdir:       t.TempDir(),
				MCPRestricted: true,
				MCPAllowlist:  []string{allow},
				Env: []string{
					"CAPTURE_CONFIG=" + configOut,
					"CAPTURE_ARGS=" + filepath.Join(t.TempDir(), "args.txt"),
				},
			}); err != nil {
				errs <- err
				return
			}
			pathData, err := os.ReadFile(configOut)
			if err != nil {
				errs <- err
				return
			}
			parsed := readJSONMap(t, strings.TrimSpace(string(pathData)))
			keys := opencodeServerKeys(parsed)
			if len(keys) != 1 || keys[0] != allow {
				errs <- fmt.Errorf("chamada %d esperava %s, obteve %v", i, allow, keys)
				return
			}
			actions := opencodePermissionActions(parsed)
			if len(actions) != 1 || actions[0] != allow+"_*" {
				errs <- fmt.Errorf("chamada %d permissões = %v", i, actions)
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
}

func TestOpencodeMCPFilteredNoSecretsInLogs(t *testing.T) {
	script := writeOpencodeArgCaptureScript(t)
	dataDir := filepath.Join(t.TempDir(), ".aiw")
	cfg := restrictedOpencodeConfig(t)
	cfg.Bin = script
	var logs bytes.Buffer
	original := log.Writer()
	log.SetOutput(&logs)
	defer log.SetOutput(original)
	eng, err := NewOpencode("opencode", cfg, dataDir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := eng.Run(context.Background(), Request{
		Stage:         "requirements",
		Prompt:        "prompt",
		Workdir:       t.TempDir(),
		MCPRestricted: true,
		MCPAllowlist:  []string{"allowed"},
	}); err != nil {
		t.Fatal(err)
	}
	assertMCPSecretAbsent(t, "logs", logs.String(), "env-secret-sentinel", "header-secret-sentinel")
}

func TestClaudeMCPRestrictedPerCall(t *testing.T) {
	fake := newClaudeFake(t)
	dataDir := filepath.Join(t.TempDir(), ".aiw")
	cfg := config.EngineConfig{
		Driver:       "claude",
		Bin:          fake.bin,
		AllowedTools: []string{"Read"},
		MCP: map[string]config.MCPServerConfig{
			"allowed": {
				Command:     []string{"helper", "--serve"},
				Environment: map[string]string{"API_KEY": "env-secret-sentinel"},
			},
			"blocked": {
				URL:     "https://mcp.example.test/mcp",
				Headers: map[string]string{"Authorization": "Bearer header-secret-sentinel"},
			},
		},
	}
	c, err := NewClaude("claude", cfg, dataDir)
	if err != nil {
		t.Fatal(err)
	}
	res, err := c.Run(context.Background(), Request{
		Stage:         "requirements",
		Prompt:        "prompt",
		Workdir:       t.TempDir(),
		Agent:         "aiw-research",
		MCPRestricted: true,
		MCPAllowlist:  []string{"allowed"},
		Env:           fake.env(),
	})
	if err != nil {
		t.Fatal(err)
	}
	args := fake.readArgs(t)
	if containsArg(args, "--agent") {
		t.Fatalf("Claude não deve receber --agent: %#v", args)
	}
	idx := indexArg(args, "--mcp-config")
	if idx < 0 || idx+1 >= len(args) {
		t.Fatalf("--mcp-config ausente: %#v", args)
	}
	mcpPath := args[idx+1]
	if strings.HasSuffix(mcpPath, "claude-claude.json") {
		t.Fatalf("--mcp-config = %q; esperado arquivo filtrado", mcpPath)
	}
	assertMCPPermissions(t, mcpPath)
	parsed := readJSONMap(t, mcpPath)
	servers, _ := parsed["mcpServers"].(map[string]any)
	if len(servers) != 1 || servers["allowed"] == nil {
		t.Fatalf("servidores claude = %#v; esperado apenas allowed", servers)
	}
	if !containsArg(args, "mcp__allowed") || containsArg(args, "mcp__blocked") {
		t.Fatalf("allowedTools inesperados: %#v", args)
	}
	for _, secret := range []string{"env-secret-sentinel", "header-secret-sentinel"} {
		for label, value := range map[string]string{
			"args":    strings.Join(args, "\n"),
			"stdin":   fake.readStdin(t),
			"command": res.Command,
			"output":  res.Output,
			"raw":     string(res.Raw),
		} {
			assertMCPSecretAbsent(t, label, value, secret)
		}
	}
}

func TestActiveMCPNames(t *testing.T) {
	disabled := false
	ec := config.EngineConfig{MCP: map[string]config.MCPServerConfig{
		"zeta":     {Command: []string{"helper"}},
		"alpha":    {URL: "https://example.test/mcp", Headers: map[string]string{"Authorization": "Bearer token"}},
		"disabled": {Command: []string{"helper"}, Enabled: &disabled},
	}}
	names, err := ActiveMCPNames("opencode", ec)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(names, ",") != "alpha,zeta" {
		t.Fatalf("names = %v", names)
	}
}
