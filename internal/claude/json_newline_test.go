package claude

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestClaudeJSONObjectEndsWithNewline(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	if err := writeJSONObject(path, map[string]any{"a": 1}, 0o600); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasSuffix(data, []byte("\n")) || bytes.HasSuffix(data, []byte("\n\n")) || !json.Valid(data) {
		t.Fatalf("settings JSON inválido/sem newline: %q", data)
	}
}
