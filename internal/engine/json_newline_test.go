package engine

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestMCPFileEndsWithNewline(t *testing.T) {
	dataDir := t.TempDir()
	path, err := writeMCPFile(dataDir, "fake-opencode.json", map[string]any{"mcpServers": map[string]any{}})
	if err != nil {
		t.Fatal(err)
	}
	if path != filepath.Join(dataDir, "mcp", "fake-opencode.json") {
		t.Fatalf("path = %s", path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasSuffix(data, []byte("\n")) || bytes.HasSuffix(data, []byte("\n\n")) || !json.Valid(data) {
		t.Fatalf("MCP JSON inválido/sem newline: %q", data)
	}
}
