package configedit

import (
	"strings"
	"testing"

	"github.com/donwellus/aiw/internal/config"
)

func TestCleanupAllowlistAccepts(t *testing.T) {
	cfg := newTestConfig(t, "")
	preview, err := BuildPreview(cfg, nil, Patch{Set: map[string]any{
		"cleanup.enabled":       true,
		"cleanup.on_success":    false,
		"cleanup.interval":      "5m",
		"cleanup.keep_branches": true,
		"cleanup.force":         true,
	}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(preview.Diff, "cleanup:") {
		t.Fatalf("diff sem bloco cleanup: %s", preview.Diff)
	}
	for _, fragment := range []string{"enabled: true", "on_success: false", "interval: 5m0s", "keep_branches: true", "force: true"} {
		if !strings.Contains(preview.Diff, fragment) {
			t.Fatalf("diff sem %s: %s", fragment, preview.Diff)
		}
	}
	for _, raw := range []string{
		"cleanup.enabled=true",
		"cleanup.on_success=false",
		"cleanup.interval=5m",
		"cleanup.keep_branches=true",
		"cleanup.force=true",
	} {
		if _, _, err := ParseSetArg(cfg, raw); err != nil {
			t.Fatalf("ParseSetArg(%q): %v", raw, err)
		}
	}
}

func TestCleanupAllowlistRejects(t *testing.T) {
	cfg := newTestConfig(t, "")
	if _, err := BuildPreview(cfg, nil, Patch{Set: map[string]any{"cleanup.desconhecido": true}}); err == nil {
		t.Fatal("path fora da allowlist deveria falhar")
	}
	if _, err := BuildPreview(cfg, nil, Patch{Set: map[string]any{"cleanup.enabled": "banana"}}); err == nil {
		t.Fatal("tipo inválido deveria falhar")
	}
	if _, err := BuildPreview(cfg, nil, Patch{Set: map[string]any{"cleanup.interval": "abc"}}); err == nil {
		t.Fatal("duração inválida deveria falhar")
	}
}

func TestCleanupPreviewNegativeInterval(t *testing.T) {
	cfg := newTestConfig(t, "")
	if _, err := BuildPreview(cfg, nil, Patch{Set: map[string]any{"cleanup.interval": "-1s"}}); err == nil {
		t.Fatal("interval negativo deveria falhar na validação do YAML")
	}
}

func TestCleanupPreviewApply(t *testing.T) {
	cfg := newTestConfig(t, "")
	store := newTestStore(t, cfg)
	preview, err := BuildPreview(cfg, store, Patch{Set: map[string]any{
		"cleanup.enabled":  true,
		"cleanup.interval": "5m",
	}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Apply(cfg, store, ApplyOptions{
		PreviewID: preview.PreviewID,
		Confirm:   true,
		Reason:    "liga cleanup",
		Origin:    OriginCLI,
	}); err != nil {
		t.Fatal(err)
	}
	reloaded, err := config.Load(cfg.Root, "")
	if err != nil {
		t.Fatal(err)
	}
	if !reloaded.Cleanup.Enabled {
		t.Fatal("cleanup.enabled não foi persistido")
	}
	if got := reloaded.Cleanup.IntervalValue(); got.String() != "5m0s" {
		t.Fatalf("cleanup.interval = %s", got)
	}
}
