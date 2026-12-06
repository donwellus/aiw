package claude

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/install"
)

func readMCP(t *testing.T, path string) map[string]any {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var parsed map[string]any
	if err := json.Unmarshal(data, &parsed); err != nil {
		t.Fatalf(".mcp.json inválido: %v", err)
	}
	return parsed
}

func aiwEntry(t *testing.T, parsed map[string]any) map[string]any {
	t.Helper()
	servers, ok := parsed["mcpServers"].(map[string]any)
	if !ok {
		t.Fatalf("mcpServers = %T", parsed["mcpServers"])
	}
	entry, ok := servers["aiw"].(map[string]any)
	if !ok {
		t.Fatalf("mcpServers.aiw = %T", servers["aiw"])
	}
	return entry
}

func TestMCPFirstRunContent(t *testing.T) {
	stubVersion(t, noVersionWarning, nil)
	root := t.TempDir()
	mustInstall(t, root, install.Options{})
	path := filepath.Join(root, ".mcp.json")
	parsed := readMCP(t, path)
	if len(parsed) != 1 {
		t.Fatalf("topo = %v", parsed)
	}
	entry := aiwEntry(t, parsed)
	if entry["command"] != "aiw" {
		t.Fatalf("command = %v", entry["command"])
	}
	wantArgs := []any{"--root", "${CLAUDE_PROJECT_DIR:-.}", "mcp", "--allow-write"}
	if !reflect.DeepEqual(entry["args"], wantArgs) {
		t.Fatalf("args = %#v", entry["args"])
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), `"${CLAUDE_PROJECT_DIR}"`) {
		t.Fatalf("forma sem default não pode aparecer: %s", data)
	}
	if !strings.HasSuffix(string(data), "\n") {
		t.Fatal("arquivo deve terminar com newline")
	}
}

func TestMCPPreservesThirdPartyAndTopKeys(t *testing.T) {
	stubVersion(t, noVersionWarning, nil)
	root := t.TempDir()
	path := filepath.Join(root, ".mcp.json")
	original := `{
  "custom": true,
  "mcpServers": {
    "outro": {"command": "outro", "env": {"A": "B"}},
    "aiw": {"command": "velho", "args": ["x"], "env": {"OLD": "1"}}
  }
}`
	if err := os.WriteFile(path, []byte(original), 0o644); err != nil {
		t.Fatal(err)
	}
	mustInstall(t, root, install.Options{})
	parsed := readMCP(t, path)
	if parsed["custom"] != true {
		t.Fatalf("chave de topo perdida: %v", parsed)
	}
	servers := parsed["mcpServers"].(map[string]any)
	outro, ok := servers["outro"].(map[string]any)
	if !ok || outro["command"] != "outro" {
		t.Fatalf("servidor de terceiro perdido: %v", servers["outro"])
	}
	entry := aiwEntry(t, parsed)
	if entry["command"] != "aiw" {
		t.Fatalf("entrada aiw não corrigida: %v", entry)
	}
	if _, ok := entry["env"]; ok {
		t.Fatalf("entrada gerenciada não deve preservar env: %v", entry)
	}
}

func TestMCPIdempotentBytesAndMtime(t *testing.T) {
	stubVersion(t, noVersionWarning, nil)
	root := t.TempDir()
	mustInstall(t, root, install.Options{})
	path := filepath.Join(root, ".mcp.json")
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-time.Hour).Truncate(time.Second)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
	mustInstall(t, root, install.Options{})
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(before, after) {
		t.Fatalf(".mcp.json reescrito com conteúdo diferente\nantes: %s\ndepois: %s", before, after)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if !info.ModTime().Equal(old) {
		t.Fatalf("mtime mudou: %v", info.ModTime())
	}
}

func TestMCPInvalidJSONIsNeverRepaired(t *testing.T) {
	stubVersion(t, noVersionWarning, nil)
	for _, force := range []bool{false, true} {
		t.Run(map[bool]string{false: "sem force", true: "com force"}[force], func(t *testing.T) {
			root := t.TempDir()
			path := filepath.Join(root, ".mcp.json")
			sentinel := []byte("{invalido")
			if err := os.WriteFile(path, sentinel, 0o644); err != nil {
				t.Fatal(err)
			}
			_, err := NewTarget().Install(context.Background(), root, install.Options{Force: force})
			if err == nil {
				t.Fatal("install deveria falhar com JSON inválido")
			}
			if !strings.Contains(err.Error(), path) || !strings.Contains(err.Error(), "não foi alterado") {
				t.Fatalf("erro sem path/instrução: %v", err)
			}
			data, readErr := os.ReadFile(path)
			if readErr != nil {
				t.Fatal(readErr)
			}
			if !reflect.DeepEqual(data, sentinel) {
				t.Fatalf("arquivo alterado: %s", data)
			}
		})
	}
}

func TestMCPInvalidShapes(t *testing.T) {
	stubVersion(t, noVersionWarning, nil)
	tests := map[string]string{
		"topo array":            `[]`,
		"topo nulo":             `null`,
		"mcpServers nulo":       `{"mcpServers": null}`,
		"mcpServers string":     `{"mcpServers": "x"}`,
		"mcpServers com array":  `{"mcpServers": []}`,
		"mcpServers com número": `{"mcpServers": 1}`,
	}
	for name, content := range tests {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			path := filepath.Join(root, ".mcp.json")
			if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}
			_, err := NewTarget().Install(context.Background(), root, install.Options{Force: true})
			if err == nil {
				t.Fatalf("install deveria falhar para %s", content)
			}
			data, readErr := os.ReadFile(path)
			if readErr != nil {
				t.Fatal(readErr)
			}
			if string(data) != content {
				t.Fatalf("arquivo alterado: %s", data)
			}
		})
	}
}

var envDefaultPattern = regexp.MustCompile(`^\$\{([A-Za-z_][A-Za-z0-9_]*):-(.*)\}$`)

// expandEnvDefault aplica a semântica documentada `${VAR:-default}` do Claude
// Code: variável definida e não vazia → valor; caso contrário → default.
func expandEnvDefault(arg string, lookup func(string) string) string {
	match := envDefaultPattern.FindStringSubmatch(arg)
	if match == nil {
		return arg
	}
	if value := lookup(match[1]); value != "" {
		return value
	}
	return match[2]
}

func TestMCPRootExpansionBehavior(t *testing.T) {
	stubVersion(t, noVersionWarning, nil)
	root := t.TempDir()
	mustInstall(t, root, install.Options{})
	entry := aiwEntry(t, readMCP(t, filepath.Join(root, ".mcp.json")))
	rawArgs, ok := entry["args"].([]any)
	if !ok {
		t.Fatalf("args = %T", entry["args"])
	}
	args := make([]string, len(rawArgs))
	for index, raw := range rawArgs {
		args[index] = raw.(string)
	}
	rootIndex := -1
	for index, arg := range args {
		if arg == "--root" {
			rootIndex = index + 1
		}
	}
	if rootIndex < 0 || rootIndex >= len(args) {
		t.Fatalf("--root ausente em %v", args)
	}
	template := args[rootIndex]
	if template == "${CLAUDE_PROJECT_DIR}" {
		t.Fatal("args usa a forma sem default")
	}

	stub := filepath.Join(t.TempDir(), "aiw")
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$AIW_ARGV_OUT\"\n"
	if err := os.WriteFile(stub, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	run := func(t *testing.T, projectDir string, defined bool) []string {
		t.Helper()
		out := filepath.Join(t.TempDir(), "argv")
		t.Setenv("AIW_ARGV_OUT", out)
		lookup := func(string) string { return "" }
		if defined {
			lookup = func(name string) string {
				if name == "CLAUDE_PROJECT_DIR" {
					return projectDir
				}
				return ""
			}
		}
		expanded := make([]string, len(args))
		for index, arg := range args {
			expanded[index] = expandEnvDefault(arg, lookup)
		}
		cmd := exec.Command(stub, expanded...)
		cmd.Env = append(os.Environ(), "AIW_ARGV_OUT="+out)
		if err := cmd.Run(); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(out)
		if err != nil {
			t.Fatal(err)
		}
		return strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	}

	defined := run(t, root, true)
	for _, line := range defined {
		if line == "${CLAUDE_PROJECT_DIR:-.}" || line == "${CLAUDE_PROJECT_DIR}" {
			t.Fatalf("token não expandido no argv: %v", defined)
		}
	}
	if defined[rootIndex] != root {
		t.Fatalf("root com variável definida = %q, esperado %q", defined[rootIndex], root)
	}
	undefined := run(t, root, false)
	if undefined[rootIndex] != "." {
		t.Fatalf("root sem variável = %q, esperado %q", undefined[rootIndex], ".")
	}
}

func TestMCPGlobalDoesNotTouchProject(t *testing.T) {
	stubVersion(t, noVersionWarning, nil)
	home := t.TempDir()
	t.Setenv("HOME", home)
	root := t.TempDir()
	mustInstall(t, root, install.Options{Global: true})
	if _, err := os.Stat(filepath.Join(root, ".mcp.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf(".mcp.json não deveria existir: %v", err)
	}
}
