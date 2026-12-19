package cli

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/donwellus/aiw/internal/configedit"
)

func cliConfigGetDeps(t *testing.T, root string) string {
	t.Helper()
	out, _, err := runCLIStreams(t, "", "--root", root, "config", "get", "--json")
	if err != nil {
		t.Fatalf("config get: %v\n%s", err, out)
	}
	var info configedit.Info
	if err := json.Unmarshal([]byte(out), &info); err != nil {
		t.Fatalf("json inválido: %v\n%s", err, out)
	}
	raw, ok := info.Config.(map[string]any)
	if !ok {
		t.Fatalf("config = %T", info.Config)
	}
	deps, ok := raw["dependencies"].(map[string]any)
	if !ok {
		t.Fatalf("dependencies ausente: %#v", raw)
	}
	value, _ := deps["start_after"].(string)
	return value
}

func TestCLIConfigGetDependenciesStartAfter(t *testing.T) {
	// sem a chave → default done
	root := writeCLIConfig(t, cliConfigBase)
	if got := cliConfigGetDeps(t, root); got != "done" {
		t.Fatalf("default = %q", got)
	}
	// valor explícito normalizado
	root = writeCLIConfig(t, cliConfigBase+"dependencies:\n  start_after: \" PR_OPEN \"\n")
	if got := cliConfigGetDeps(t, root); got != "pr_open" {
		t.Fatalf("explícito = %q", got)
	}
	// preview/apply e get posterior refletem o valor aplicado
	root = writeCLIConfig(t, cliConfigBase)
	out, _, err := runCLIStreams(t, "", "--root", root, "config", "preview", "--set", "dependencies.start_after=PR_APPROVED", "--json")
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
	if got := cliConfigGetDeps(t, root); got != "pr_approved" {
		t.Fatalf("pós-apply = %q", got)
	}
	// valor inválido rejeitado no preview
	root = writeCLIConfig(t, cliConfigBase)
	if _, _, err := runCLIStreams(t, "", "--root", root, "config", "preview", "--set", "dependencies.start_after=banana", "--json"); err == nil || !strings.Contains(err.Error(), "dependencies.start_after") {
		t.Fatalf("preview inválido err = %v", err)
	}
}
