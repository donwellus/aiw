package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/donwellus/aiw/internal/configedit"
)

const cliConfigBase = `engines:
  fake:
    driver: fake
defaults:
  engine: fake
tasks:
  driver: folder
codebase:
  path: .
delivery:
  mode: local
`

func writeCLIConfig(t *testing.T, content string) string {
	t.Helper()
	root := t.TempDir()
	path := filepath.Join(root, ".aiw", "config.yaml")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return root
}

func runCLI(t *testing.T, stdin string, args ...string) (string, error) {
	t.Helper()
	stdout, _, err := runCLIStreams(t, stdin, args...)
	return stdout, err
}

func runCLIStreams(t *testing.T, stdin string, args ...string) (string, string, error) {
	t.Helper()
	cmd := NewRoot()
	var stdout, stderr bytes.Buffer
	cmd.SetOut(&stdout)
	cmd.SetErr(&stderr) // nunca SetErr(&stdout)
	cmd.SetIn(strings.NewReader(stdin))
	cmd.SetArgs(args)
	err := cmd.Execute()
	return stdout.String(), stderr.String(), err
}

func TestConfigGetRedacted(t *testing.T) {
	root := writeCLIConfig(t, `engines:
  fake:
    driver: fake
    mcp:
      linear:
        url: https://example.test/mcp
        headers:
          Authorization: Bearer cli-secret
defaults:
  engine: fake
telemetry:
  provider: langfuse
  public_key: pk-cli
  secret_key: sk-cli
tasks:
  driver: folder
codebase:
  path: .
`)
	out, stderr, err := runCLIStreams(t, "", "--root", root, "config", "get", "--json")
	if err != nil {
		t.Fatalf("config get: %v\n%s", err, out)
	}
	if strings.Contains(stderr, "aviso:") {
		t.Fatalf("config novo não deveria gerar warnings: %s", stderr)
	}
	for _, secret := range []string{"cli-secret", "pk-cli", "sk-cli"} {
		if strings.Contains(out, secret) {
			t.Fatalf("saída vazou segredo %q: %s", secret, out)
		}
	}
	var info configedit.Info
	if err := json.Unmarshal([]byte(out), &info); err != nil {
		t.Fatalf("json inválido: %v\n%s", err, out)
	}
	if info.Path == "" || info.Hash == "" || info.Root == "" {
		t.Fatalf("info incompleto: %+v", info)
	}
}

func TestConfigPreviewDoesNotModify(t *testing.T) {
	root := writeCLIConfig(t, cliConfigBase)
	path := filepath.Join(root, ".aiw", "config.yaml")
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	out, _, err := runCLIStreams(t, "", "--root", root, "config", "preview", "--set", "delivery.method=merge", "--json")
	if err != nil {
		t.Fatalf("config preview: %v\n%s", err, out)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Fatal("preview alterou o config")
	}
	var preview configedit.Preview
	if err := json.Unmarshal([]byte(out), &preview); err != nil {
		t.Fatalf("json inválido: %v\n%s", err, out)
	}
	if !strings.HasPrefix(preview.PreviewID, "cp-") || preview.Diff == "" {
		t.Fatalf("preview = %+v", preview)
	}
}

func TestConfigPreviewReportsResultConfigWarnings(t *testing.T) {
	root := writeCLIConfig(t, unknownKeyCLIConfig)
	path := filepath.Join(root, ".aiw", "config.yaml")
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	out, _, err := runCLIStreams(t, "", "--root", root, "config", "preview", "--set", "defaults.workers=3", "--json")
	if err != nil {
		t.Fatalf("config preview: %v\n%s", err, out)
	}
	var preview configedit.Preview
	if err := json.Unmarshal([]byte(out), &preview); err != nil {
		t.Fatalf("json inválido: %v\n%s", err, out)
	}
	if !containsWarning(preview.Warnings, unknownKeyCLIWarning) {
		t.Fatalf("preview.warnings sem o aviso do config resultante: %v", preview.Warnings)
	}
	if !containsWarning(preview.Warnings, "o preview não aplica nada; use apply com preview_id e confirmação") {
		t.Fatalf("avisos fixos de preview ausentes: %v", preview.Warnings)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Fatal("preview alterou o config")
	}

	out, _, err = runCLIStreams(t, "", "--root", root, "config", "preview", "--set", "defaults.workers=3")
	if err != nil {
		t.Fatalf("config preview textual: %v\n%s", err, out)
	}
	if !strings.Contains(out, "aviso: "+unknownKeyCLIWarning) {
		t.Fatalf("preview textual sem aviso do config resultante:\n%s", out)
	}
}

func TestConfigPreviewPatchThenSet(t *testing.T) {
	root := writeCLIConfig(t, cliConfigBase)
	patchPath := filepath.Join(t.TempDir(), "patch.json")
	if err := os.WriteFile(patchPath, []byte(`{"set":{"delivery.method":"merge","delivery.pr":true}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	out, _, err := runCLIStreams(t, "", "--root", root, "config", "preview", "--patch", patchPath, "--set", "delivery.method=rebase", "--json")
	if err != nil {
		t.Fatalf("config preview: %v\n%s", err, out)
	}
	var preview configedit.Preview
	if err := json.Unmarshal([]byte(out), &preview); err != nil {
		t.Fatalf("json inválido: %v\n%s", err, out)
	}
	if preview.Patch.Set["delivery.method"] != "rebase" {
		t.Fatalf("set não sobrescreveu patch: %+v", preview.Patch.Set)
	}
	if preview.Patch.Set["delivery.pr"] != true {
		t.Fatalf("patch perdido: %+v", preview.Patch.Set)
	}
}

func TestConfigApplyRequiresFlags(t *testing.T) {
	root := writeCLIConfig(t, cliConfigBase)
	path := filepath.Join(root, ".aiw", "config.yaml")
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	cases := [][]string{
		{"--root", root, "config", "apply"},
		{"--root", root, "config", "apply", "--preview-id", "cp-0123456789abcdef"},
		{"--root", root, "config", "apply", "--preview-id", "cp-0123456789abcdef", "--confirm"},
		{"--root", root, "config", "apply", "--confirm", "--reason", "x"},
	}
	for _, args := range cases {
		if _, err := runCLI(t, "", args...); err == nil {
			t.Fatalf("args %v deveriam falhar", args)
		}
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Fatal("apply inválido alterou o config")
	}
}

func TestConfigApplyWritesBackup(t *testing.T) {
	root := writeCLIConfig(t, cliConfigBase)
	out, _, err := runCLIStreams(t, "", "--root", root, "config", "preview", "--set", "delivery.pr=true", "--json")
	if err != nil {
		t.Fatalf("preview: %v\n%s", err, out)
	}
	var preview configedit.Preview
	if err := json.Unmarshal([]byte(out), &preview); err != nil {
		t.Fatal(err)
	}
	out, _, err = runCLIStreams(t, "", "--root", root, "config", "apply", "--preview-id", preview.PreviewID, "--confirm", "--reason", "teste", "--json")
	if err != nil {
		t.Fatalf("apply: %v\n%s", err, out)
	}
	var result configedit.ApplyResult
	if err := json.Unmarshal([]byte(out), &result); err != nil {
		t.Fatalf("json inválido: %v\n%s", err, out)
	}
	if !result.Applied || result.BackupPath == "" || result.AuditPath == "" {
		t.Fatalf("result = %+v", result)
	}
	if _, err := os.Stat(result.BackupPath); err != nil {
		t.Fatalf("backup: %v", err)
	}
	if _, err := os.Stat(result.AuditPath); err != nil {
		t.Fatalf("audit: %v", err)
	}
}
