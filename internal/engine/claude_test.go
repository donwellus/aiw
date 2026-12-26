package engine

import (
	"bytes"
	"context"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/donwellus/aiw/internal/config"
)

type claudeFake struct {
	bin       string
	argsPath  string
	stdinPath string
}

func newClaudeFake(t *testing.T) claudeFake {
	t.Helper()
	dir := t.TempDir()
	f := claudeFake{
		bin:       filepath.Join(dir, "claude"),
		argsPath:  filepath.Join(dir, "args.txt"),
		stdinPath: filepath.Join(dir, "stdin.txt"),
	}
	script := `#!/bin/sh
printf '%s\n' "$@" > "$CLAUDE_ARGS_FILE"
cat > "$CLAUDE_STDIN_FILE"
printf '%s\n' '{"type":"result","subtype":"success","is_error":false,"result":"ok","session_id":"sess-fake","total_cost_usd":0.0123,"usage":{"input_tokens":10,"output_tokens":5}}'
`
	if err := os.WriteFile(f.bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f claudeFake) env() []string {
	return []string{"CLAUDE_ARGS_FILE=" + f.argsPath, "CLAUDE_STDIN_FILE=" + f.stdinPath}
}

func (f claudeFake) readArgs(t *testing.T) []string {
	t.Helper()
	data, err := os.ReadFile(f.argsPath)
	if err != nil {
		t.Fatal(err)
	}
	trimmed := strings.TrimSuffix(string(data), "\n")
	if trimmed == "" {
		return nil
	}
	return strings.Split(trimmed, "\n")
}

func (f claudeFake) readStdin(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(f.stdinPath)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func containsArg(args []string, target string) bool {
	for _, arg := range args {
		if arg == target {
			return true
		}
	}
	return false
}

func countArg(args []string, target string) int {
	count := 0
	for _, arg := range args {
		if arg == target {
			count++
		}
	}
	return count
}

func indexArg(args []string, target string) int {
	for i, arg := range args {
		if arg == target {
			return i
		}
	}
	return -1
}

func TestClaudeRunPromptViaStdinAndAllowedTools(t *testing.T) {
	fake := newClaudeFake(t)
	dataDir := t.TempDir()
	cfg := config.EngineConfig{
		Driver:         "claude",
		Bin:            fake.bin,
		Model:          "claude-cfg-model",
		PermissionMode: "acceptEdits",
		AllowedTools:   []string{"Read", "Grep", "Bash(git *)"},
		ExtraArgs:      []string{"--verbose", "--extra-flag", "valor"},
		MCP: map[string]config.MCPServerConfig{
			"linear": {
				URL:     "https://mcp.linear.app/mcp/readonly",
				Headers: map[string]string{"Authorization": "Bearer token"},
			},
		},
	}
	c, err := NewClaude("claude", cfg, dataDir)
	if err != nil {
		t.Fatal(err)
	}

	prompt := "prompt-sentinel-claude-123\nsegunda linha do prompt"
	req := Request{
		Stage:     "intake",
		Prompt:    prompt,
		Workdir:   t.TempDir(),
		Model:     "claude-request-model",
		SessionID: "sess-request-1",
		Env:       fake.env(),
	}
	res, err := c.Run(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}

	mcpPath := filepath.Join(dataDir, "mcp", "claude-claude.json")
	expected := []string{
		"-p", "--output-format", "json",
		"--permission-mode", "acceptEdits",
		"--model", "claude-request-model",
		"--session-id", "sess-request-1",
		"--mcp-config", mcpPath,
		"--verbose", "--extra-flag", "valor",
		"--allowedTools", "Read", "Grep", "Bash(git *)", "mcp__linear",
	}

	actualArgs := fake.readArgs(t)
	if !slices.Equal(actualArgs, expected) {
		t.Fatalf("argv inesperado:\n obtido: %#v\nesperado: %#v", actualArgs, expected)
	}

	if got := fake.readStdin(t); got != prompt {
		t.Fatalf("stdin = %q, esperado %q", got, prompt)
	}
	for _, arg := range actualArgs {
		if strings.Contains(arg, "prompt-sentinel-claude-123") {
			t.Fatalf("prompt não deveria aparecer em argv: %q", arg)
		}
	}

	if n := countArg(actualArgs, "--allowedTools"); n != 1 {
		t.Fatalf("--allowedTools apareceu %d vezes, esperado 1", n)
	}
	idx := indexArg(actualArgs, "--allowedTools")
	if want := len(actualArgs) - 1 - 4; idx != want {
		t.Fatalf("índice de --allowedTools = %d, esperado %d", idx, want)
	}
	tools := actualArgs[idx+1:]
	if !slices.Equal(tools, []string{"Read", "Grep", "Bash(git *)", "mcp__linear"}) {
		t.Fatalf("tools = %#v", tools)
	}

	verboseIdx := indexArg(actualArgs, "--verbose")
	if verboseIdx < 0 || verboseIdx > idx {
		t.Fatalf("--verbose (idx %d) deveria vir antes de --allowedTools (idx %d)", verboseIdx, idx)
	}
	if got := actualArgs[verboseIdx:]; !slices.Equal(got[:3], []string{"--verbose", "--extra-flag", "valor"}) {
		t.Fatalf("extra_args não preservados: %#v", got)
	}
	if containsArg(actualArgs, "claude-cfg-model") {
		t.Fatal("cfg.Model não deveria ser usado quando req.Model está preenchido")
	}

	if res.Output != "ok" || res.SessionID != "sess-fake" {
		t.Fatalf("resultado inesperado: %+v", res)
	}
	if res.Usage.InputTokens != 10 || res.Usage.OutputTokens != 5 || res.Usage.CostUSD != 0.0123 {
		t.Fatalf("usage inesperado: %+v", res.Usage)
	}

	wantCommand := displayCommand(fake.bin, expected)
	if res.Command != wantCommand {
		t.Fatalf("Command = %q, esperado %q", res.Command, wantCommand)
	}
	if strings.Contains(res.Command, "prompt-sentinel-claude-123") {
		t.Fatalf("Command não deveria conter o prompt: %q", res.Command)
	}

	if helperArgs := c.claudeArgs(req); !slices.Equal(helperArgs, expected) {
		t.Fatalf("claudeArgs inesperado:\n obtido: %#v\nesperado: %#v", helperArgs, expected)
	}
}

func TestClaudeRunParsesCacheUsage(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "claude")
	script := `#!/bin/sh
cat >/dev/null
printf '%s\n' '{"type":"result","subtype":"success","is_error":false,"result":"ok","session_id":"sess-cache","total_cost_usd":0.02,"usage":{"input_tokens":10,"output_tokens":5,"cache_creation_input_tokens":30,"cache_read_input_tokens":70}}'
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	c, err := NewClaude("claude", config.EngineConfig{Driver: "claude", Bin: bin}, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	res, err := c.Run(context.Background(), Request{Stage: "intake", Prompt: "p", Workdir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if res.Usage.CacheCreationInputTokens != 30 || res.Usage.CacheReadInputTokens != 70 {
		t.Fatalf("cache usage inesperado: %+v", res.Usage)
	}
	if res.Usage.InputTokens != 10 || res.Usage.OutputTokens != 5 || res.Usage.CostUSD != 0.02 {
		t.Fatalf("usage base inesperado: %+v", res.Usage)
	}
}

func TestClaudeRunWithoutAllowedTools(t *testing.T) {
	fake := newClaudeFake(t)
	cfg := config.EngineConfig{Driver: "claude", Bin: fake.bin}
	c, err := NewClaude("claude", cfg, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	prompt := "sentinel-sem-tools"
	res, err := c.Run(context.Background(), Request{
		Stage:   "intake",
		Prompt:  prompt,
		Workdir: t.TempDir(),
		Env:     fake.env(),
	})
	if err != nil {
		t.Fatal(err)
	}

	expected := []string{"-p", "--output-format", "json"}
	actualArgs := fake.readArgs(t)
	if !slices.Equal(actualArgs, expected) {
		t.Fatalf("argv inesperado: %#v", actualArgs)
	}
	if containsArg(actualArgs, "--allowedTools") {
		t.Fatal("--allowedTools não deveria ser emitido sem ferramentas")
	}
	if containsArg(actualArgs, "--mcp-config") {
		t.Fatal("--mcp-config não deveria ser emitido sem MCP")
	}
	if got := fake.readStdin(t); got != prompt {
		t.Fatalf("stdin = %q, esperado %q", got, prompt)
	}
	for _, arg := range actualArgs {
		if strings.Contains(arg, prompt) {
			t.Fatalf("prompt não deveria aparecer em argv: %q", arg)
		}
	}
	if res.Output != "ok" || res.SessionID != "sess-fake" {
		t.Fatalf("resultado inesperado: %+v", res)
	}
	if res.Usage.InputTokens != 10 || res.Usage.OutputTokens != 5 || res.Usage.CostUSD != 0.0123 {
		t.Fatalf("usage inesperado: %+v", res.Usage)
	}
	if want := displayCommand(fake.bin, expected); res.Command != want {
		t.Fatalf("Command = %q, esperado %q", res.Command, want)
	}
}

func TestClaudeRunMCPSecretsNotLeakedToArgvStdinResultOrLogs(t *testing.T) {
	fake := newClaudeFake(t)
	dataDir := filepath.Join(t.TempDir(), ".aiw")
	const headerSecret = "header-sentinel-claude-1"
	const envSecret = "env-sentinel-claude-2"

	var logs bytes.Buffer
	original := log.Writer()
	log.SetOutput(&logs)
	defer log.SetOutput(original)

	cfg := config.EngineConfig{
		Driver: "claude",
		Bin:    fake.bin,
		MCP: map[string]config.MCPServerConfig{
			"remote": {
				URL:     "https://mcp.example.test/mcp",
				Headers: map[string]string{"Authorization": "Bearer " + headerSecret},
			},
			"local": {
				Command:     []string{"helper", "--serve"},
				Environment: map[string]string{"API_KEY": envSecret},
			},
		},
	}
	c, err := NewClaude("claude", cfg, dataDir)
	if err != nil {
		t.Fatal(err)
	}

	prompt := "prompt-claude-mcp-sentinels"
	res, err := c.Run(context.Background(), Request{
		Stage:   "implement",
		Prompt:  prompt,
		Workdir: t.TempDir(),
		Env:     fake.env(),
	})
	if err != nil {
		t.Fatal(err)
	}

	// Os segredos devem existir apenas no arquivo MCP gerado, com 0600.
	mcpPath := filepath.Join(dataDir, "mcp", "claude-claude.json")
	assertMCPPermissions(t, mcpPath)
	mcpData, err := os.ReadFile(mcpPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{headerSecret, envSecret} {
		if !strings.Contains(string(mcpData), secret) {
			t.Fatalf("segredo MCP ausente do arquivo %s: %s", mcpPath, mcpData)
		}
	}

	args := fake.readArgs(t)
	joinedArgs := strings.Join(args, "\n")
	checks := []struct {
		label string
		value string
	}{
		{"argv", joinedArgs},
		{"stdin", fake.readStdin(t)},
		{"Result.Command", res.Command},
		{"Result.Output", res.Output},
		{"Result.Raw/eventos", string(res.Raw)},
		{"Result.SessionID", res.SessionID},
		{"Result.Model", res.Model},
		{"Result.ModelVariant", res.ModelVariant},
		{"logs", logs.String()},
	}
	for _, check := range checks {
		assertMCPSecretAbsent(t, check.label, check.value, headerSecret, envSecret)
	}
	if !containsArg(args, "--mcp-config") || !containsArg(args, "mcp__remote") || !containsArg(args, "mcp__local") {
		t.Fatalf("argv deveria referenciar o arquivo MCP e as ferramentas: %#v", args)
	}
}

func TestClaudeArgsOrdering(t *testing.T) {
	cfg := config.EngineConfig{
		Model:          "claude-cfg-model",
		PermissionMode: "acceptEdits",
		AllowedTools:   []string{"Read", "Grep"},
		ExtraArgs:      []string{"--verbose"},
	}
	original := slices.Clone(cfg.AllowedTools)
	c := &Claude{name: "claude", cfg: cfg, mcpPath: "/tmp/mcp.json", mcpNames: []string{"linear", "sentry"}}

	req := Request{Prompt: "prompt-sentinela-xyz", SessionID: "sess-1"}
	args := c.claudeArgs(req)
	expected := []string{
		"-p", "--output-format", "json",
		"--permission-mode", "acceptEdits",
		"--model", "claude-cfg-model",
		"--session-id", "sess-1",
		"--mcp-config", "/tmp/mcp.json",
		"--verbose",
		"--allowedTools", "Read", "Grep", "mcp__linear", "mcp__sentry",
	}
	if !slices.Equal(args, expected) {
		t.Fatalf("args = %#v, esperado %#v", args, expected)
	}
	for _, arg := range args {
		if strings.Contains(arg, "prompt-sentinela-xyz") {
			t.Fatalf("prompt não deveria aparecer em argv: %q", arg)
		}
	}
	if !slices.Equal(c.cfg.AllowedTools, original) {
		t.Fatalf("AllowedTools mutado: %#v", c.cfg.AllowedTools)
	}

	c.cfg.Model = "fallback-model"
	req.Model = "req-model"
	if !containsArg(c.claudeArgs(req), "req-model") {
		t.Fatal("req.Model deveria vencer cfg.Model")
	}
	req.Model = ""
	if args := c.claudeArgs(req); !containsArg(args, "fallback-model") {
		t.Fatalf("deveria usar cfg.Model como fallback: %#v", args)
	}

	c.mcpPath = ""
	c.mcpNames = nil
	c.cfg.AllowedTools = nil
	c.cfg.ExtraArgs = nil
	c.cfg.PermissionMode = ""
	c.cfg.Model = ""
	req.SessionID = ""
	args = c.claudeArgs(req)
	if containsArg(args, "--allowedTools") {
		t.Fatalf("--allowedTools não deveria aparecer sem tools: %#v", args)
	}
	if !slices.Equal(args, []string{"-p", "--output-format", "json"}) {
		t.Fatalf("args = %#v", args)
	}
}
