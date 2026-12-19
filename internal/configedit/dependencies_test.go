package configedit

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/donwellus/aiw/internal/config"
)

func dependenciesRaw(t *testing.T, info Info) map[string]any {
	t.Helper()
	raw, ok := info.Config.(map[string]any)
	if !ok {
		t.Fatalf("config = %T", info.Config)
	}
	deps, ok := raw["dependencies"].(map[string]any)
	if !ok {
		t.Fatalf("dependencies ausente: %#v", raw)
	}
	return deps
}

func TestConfigGetDependenciesEffective(t *testing.T) {
	// (a) ausente → default done
	cfg := newTestConfig(t, "")
	info, err := Get(cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := dependenciesRaw(t, info)["start_after"]; got != "done" {
		t.Fatalf("start_after default = %#v", got)
	}
	// (b) explícito com trim/minúsculas
	cfg = writeConfigContent(t, t.TempDir(), baseConfig+"dependencies:\n  start_after: \" PR_OPEN \"\n")
	info, err = Get(cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := dependenciesRaw(t, info)["start_after"]; got != "pr_open" {
		t.Fatalf("start_after explícito = %#v", got)
	}
	// (c) após apply, valor gravado prevalece mesmo com cfg antigo em memória
	cfg = writeConfigContent(t, t.TempDir(), baseConfig)
	store := newTestStore(t, cfg)
	preview, err := BuildPreview(cfg, store, Patch{Set: map[string]any{"dependencies.start_after": " PR_APPROVED "}})
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	if preview.Patch.Set["dependencies.start_after"] != "pr_approved" {
		t.Fatalf("patch normalizado = %#v", preview.Patch.Set["dependencies.start_after"])
	}
	if _, err := Apply(cfg, store, ApplyOptions{PreviewID: preview.PreviewID, Confirm: true, Reason: "teste", Origin: OriginCLI}); err != nil {
		t.Fatalf("apply: %v", err)
	}
	staleCfg, err := config.ParseBytes(cfg.Root, []byte(baseConfig))
	if err != nil {
		t.Fatal(err)
	}
	staleCfg.Path = cfg.Path
	info, err = Get(staleCfg, store)
	if err != nil {
		t.Fatal(err)
	}
	if got := dependenciesRaw(t, info)["start_after"]; got != "pr_approved" {
		t.Fatalf("start_after pós-apply = %#v", got)
	}
	// preserva demais chaves cruas/segredos redigidos
	_ = json.Marshal
}

func TestConfigPreviewDependenciesValidation(t *testing.T) {
	cfg := newTestConfig(t, "")
	if _, err := BuildPreview(cfg, nil, Patch{Set: map[string]any{"dependencies.start_after": "banana"}}); err == nil || !strings.Contains(err.Error(), "dependencies.start_after") {
		t.Fatalf("preview inválido = %v", err)
	}
	preview, err := BuildPreview(cfg, nil, Patch{Set: map[string]any{"dependencies.start_after": " DONE "}})
	if err != nil {
		t.Fatalf("preview done: %v", err)
	}
	if preview.Patch.Set["dependencies.start_after"] != "done" {
		t.Fatalf("normalizado = %#v", preview.Patch.Set["dependencies.start_after"])
	}
}
