package claude

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/install"
)

func readSettings(t *testing.T, path string) map[string]any {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var parsed map[string]any
	if err := json.Unmarshal(data, &parsed); err != nil {
		t.Fatalf("settings inválido: %v", err)
	}
	return parsed
}

func permissionsOf(t *testing.T, settings map[string]any) map[string]any {
	t.Helper()
	permissions, ok := settings["permissions"].(map[string]any)
	if !ok {
		t.Fatalf("permissions = %T", settings["permissions"])
	}
	return permissions
}

func stringEntries(t *testing.T, value any) []string {
	t.Helper()
	items, ok := value.([]any)
	if !ok {
		t.Fatalf("valor = %T", value)
	}
	var stringsOut []string
	for _, item := range items {
		if text, ok := item.(string); ok {
			stringsOut = append(stringsOut, text)
		}
	}
	return stringsOut
}

func TestSettingsMergePreservesExisting(t *testing.T) {
	stubVersion(t, noVersionWarning, nil)
	root := t.TempDir()
	settingsPath := filepath.Join(root, ".claude", "settings.json")
	if err := os.MkdirAll(filepath.Dir(settingsPath), 0o755); err != nil {
		t.Fatal(err)
	}
	original := `{
  "model": "opus",
  "env": {"X": "1"},
  "permissions": {
    "deny": ["Bash(rm:*)"],
    "additionalDirectories": ["/tmp/x"],
    "defaultMode": "plan",
    "allow": ["Bash(ls:*)", 42],
    "ask": ["mcp__aiw__pause"]
  }
}`
	if err := os.WriteFile(settingsPath, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}
	mustInstall(t, root, install.Options{})

	settings := readSettings(t, settingsPath)
	if settings["model"] != "opus" {
		t.Fatalf("model = %v", settings["model"])
	}
	env, ok := settings["env"].(map[string]any)
	if !ok || env["X"] != "1" {
		t.Fatalf("env = %v", settings["env"])
	}
	permissions := permissionsOf(t, settings)
	deny := stringEntries(t, permissions["deny"])
	if !reflect.DeepEqual(deny, []string{"Bash(rm:*)"}) {
		t.Fatalf("deny = %v", deny)
	}
	dirs := stringEntries(t, permissions["additionalDirectories"])
	if !reflect.DeepEqual(dirs, []string{"/tmp/x"}) {
		t.Fatalf("additionalDirectories = %v", dirs)
	}
	if permissions["defaultMode"] != "plan" {
		t.Fatalf("defaultMode = %v (deveria preservar plan)", permissions["defaultMode"])
	}
	allowRaw := permissions["allow"].([]any)
	if allowRaw[0] != "Bash(ls:*)" || allowRaw[1] != float64(42) {
		t.Fatalf("entradas existentes de allow não preservadas na ordem: %v", allowRaw)
	}
	allow := stringEntries(t, permissions["allow"])
	for _, rule := range allowRules() {
		if !containsString(allow, rule) {
			t.Fatalf("allow sem %q: %v", rule, allow)
		}
	}
	ask := stringEntries(t, permissions["ask"])
	if countString(ask, "mcp__aiw__pause") != 1 {
		t.Fatalf("ask duplicou pause: %v", ask)
	}
	for _, rule := range askRules() {
		if !containsString(ask, rule) {
			t.Fatalf("ask sem %q: %v", rule, ask)
		}
	}
	if len(ask) != len(askRules()) {
		t.Fatalf("ask = %d itens, esperado %d", len(ask), len(askRules()))
	}
}

func TestSettingsDefaultModeAddedOnlyWhenAbsent(t *testing.T) {
	stubVersion(t, noVersionWarning, nil)
	t.Run("ausente", func(t *testing.T) {
		root := t.TempDir()
		mustInstall(t, root, install.Options{})
		settings := readSettings(t, filepath.Join(root, ".claude", "settings.json"))
		permissions := permissionsOf(t, settings)
		if permissions["defaultMode"] != "acceptEdits" {
			t.Fatalf("defaultMode = %v", permissions["defaultMode"])
		}
	})
	t.Run("nulo preservado", func(t *testing.T) {
		root := t.TempDir()
		settingsPath := filepath.Join(root, ".claude", "settings.json")
		if err := os.MkdirAll(filepath.Dir(settingsPath), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(settingsPath, []byte(`{"permissions":{"defaultMode":null}}`), 0o644); err != nil {
			t.Fatal(err)
		}
		mustInstall(t, root, install.Options{})
		settings := readSettings(t, settingsPath)
		permissions := permissionsOf(t, settings)
		if value, ok := permissions["defaultMode"]; !ok || value != nil {
			t.Fatalf("defaultMode nulo deveria ser preservado: %v", value)
		}
	})
}

func TestSettingsInvalidJSON(t *testing.T) {
	stubVersion(t, noVersionWarning, nil)
	root := t.TempDir()
	settingsPath := filepath.Join(root, ".claude", "settings.json")
	if err := os.MkdirAll(filepath.Dir(settingsPath), 0o755); err != nil {
		t.Fatal(err)
	}
	sentinel := []byte("{invalido")
	if err := os.WriteFile(settingsPath, sentinel, 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := NewTarget().Install(context.Background(), root, install.Options{Force: true})
	if err == nil {
		t.Fatal("install deveria falhar")
	}
	if !strings.Contains(err.Error(), settingsPath) || !strings.Contains(err.Error(), "não foi alterado") {
		t.Fatalf("erro sem path/instrução: %v", err)
	}
	data, readErr := os.ReadFile(settingsPath)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if !reflect.DeepEqual(data, sentinel) {
		t.Fatalf("settings alterado: %s", data)
	}
}

func TestSettingsInvalidShapes(t *testing.T) {
	stubVersion(t, noVersionWarning, nil)
	tests := map[string]string{
		"topo array":          `[]`,
		"topo nulo":           `null`,
		"permissions nulo":    `{"permissions": null}`,
		"permissions array":   `{"permissions": []}`,
		"allow string":        `{"permissions": {"allow": "Read"}}`,
		"ask objeto":          `{"permissions": {"ask": {}}}`,
		"allow nulo":          `{"permissions": {"allow": null}}`,
		"permissions string":  `{"permissions": "x"}`,
		"permissions inteiro": `{"permissions": 1}`,
	}
	for name, content := range tests {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			path := filepath.Join(root, ".claude", "settings.json")
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}
			if _, err := NewTarget().Install(context.Background(), root, install.Options{}); err == nil {
				t.Fatalf("install deveria falhar para %s", content)
			}
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if string(data) != content {
				t.Fatalf("arquivo alterado: %s", data)
			}
		})
	}
}

func TestSettingsBackup(t *testing.T) {
	stubVersion(t, noVersionWarning, nil)
	root := t.TempDir()
	settingsPath := filepath.Join(root, ".claude", "settings.json")
	if err := os.MkdirAll(filepath.Dir(settingsPath), 0o755); err != nil {
		t.Fatal(err)
	}
	original := []byte(`{"model":"x"}`)
	if err := os.WriteFile(settingsPath, original, 0o600); err != nil {
		t.Fatal(err)
	}
	result := mustInstall(t, root, install.Options{})
	backupPath := settingsPath + ".bak"
	backup, err := os.ReadFile(backupPath)
	if err != nil {
		t.Fatalf("backup ausente: %v", err)
	}
	if !reflect.DeepEqual(backup, original) {
		t.Fatalf("backup = %s", backup)
	}
	info, err := os.Stat(backupPath)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("modo do backup = %v", info.Mode().Perm())
	}
	for _, file := range result.Files {
		if file.Path == backupPath {
			t.Fatalf("backup não pode entrar em Result.Files: %+v", file)
		}
	}
	if strings.Contains(result.Hint, ".bak") {
		t.Fatalf("hint não pode citar backup: %q", result.Hint)
	}

	old := time.Now().Add(-time.Hour).Truncate(time.Second)
	for _, path := range []string{settingsPath, backupPath} {
		if err := os.Chtimes(path, old, old); err != nil {
			t.Fatal(err)
		}
	}
	mustInstall(t, root, install.Options{})
	for _, path := range []string{settingsPath, backupPath} {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if !info.ModTime().Equal(old) {
			t.Fatalf("%s foi reescrito na segunda execução", path)
		}
	}
}

func TestSettingsNoBackupWithoutChangeOrFile(t *testing.T) {
	stubVersion(t, noVersionWarning, nil)
	t.Run("arquivo ausente", func(t *testing.T) {
		root := t.TempDir()
		mustInstall(t, root, install.Options{})
		if _, err := os.Stat(filepath.Join(root, ".claude", "settings.json.bak")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("backup não deveria existir: %v", err)
		}
	})
	t.Run("sem mudança", func(t *testing.T) {
		root := t.TempDir()
		mustInstall(t, root, install.Options{})
		backupPath := filepath.Join(root, ".claude", "settings.json.bak")
		if _, err := os.Stat(backupPath); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("backup não deveria existir: %v", err)
		}
		mustInstall(t, root, install.Options{})
		if _, err := os.Stat(backupPath); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("backup não deveria existir após execução idempotente: %v", err)
		}
	})
}

func containsString(items []string, wanted string) bool {
	for _, item := range items {
		if item == wanted {
			return true
		}
	}
	return false
}

func countString(items []string, wanted string) int {
	count := 0
	for _, item := range items {
		if item == wanted {
			count++
		}
	}
	return count
}
