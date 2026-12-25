package configedit

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/donwellus/aiw/internal/config"
)

func TestBaseUpdatePreviewApplyAndGet(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".aiw"), 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, ".aiw", "config.yaml")
	raw := "tasks:\n  driver: folder\ndelivery:\n  base_update:\n    default_branch: ' WHEN_APPROVED '\n"
	if err := os.WriteFile(path, []byte(raw), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(root, "")
	if err != nil {
		t.Fatal(err)
	}
	info, err := Get(cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	delivery := info.Config.(map[string]any)["delivery"].(map[string]any)
	bu := delivery["base_update"].(map[string]any)
	if bu["default_branch"] != "when_approved" {
		t.Fatalf("default_branch = %#v", bu["default_branch"])
	}
	if _, ok := bu["stacked"]; ok {
		t.Fatalf("chave ausente inventada: %#v", bu)
	}
	preview, err := BuildPreview(cfg, nil, Patch{Set: map[string]any{"delivery.base_update.stacked": " ON_ADVANCE "}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(preview.Diff, "base_update") && !strings.Contains(preview.Diff, "stacked") {
		t.Fatalf("diff sem base_update: %s", preview.Diff)
	}
	if _, err := Apply(cfg, nil, ApplyOptions{PreviewID: preview.PreviewID, Confirm: true, Reason: "teste", Origin: OriginCLI}); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(path)
	loaded, err := config.ParseBytes(root, data)
	if err != nil {
		t.Fatal(err)
	}
	loaded.Path = path
	if policy, ok := loaded.Delivery.BaseUpdatePolicy(config.BaseUpdateKindStacked); !ok || policy != "on_advance" {
		t.Fatalf("stacked = %q/%v", policy, ok)
	}
	if _, err := BuildPreview(loaded, nil, Patch{Set: map[string]any{"delivery.base_update.default_branch": "banana"}}); err == nil || !strings.Contains(err.Error(), "delivery.base_update.default_branch") {
		t.Fatalf("erro inválido = %v", err)
	}
	if _, err := BuildPreview(loaded, nil, Patch{Set: map[string]any{"delivery.base_update.stacked": ""}}); err == nil || !strings.Contains(err.Error(), "delivery.base_update.stacked") {
		t.Fatalf("erro vazio = %v", err)
	}
}

func TestBaseUpdateGetDoesNotInventBlock(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".aiw"), 0o755); err != nil {
		t.Fatal(err)
	}
	raw := "tasks:\n  driver: folder\n"
	if err := os.WriteFile(filepath.Join(root, ".aiw", "config.yaml"), []byte(raw), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(root, "")
	if err != nil {
		t.Fatal(err)
	}
	info, err := Get(cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	if delivery, ok := info.Config.(map[string]any)["delivery"].(map[string]any); ok {
		if _, has := delivery["base_update"]; has {
			t.Fatalf("base_update inventado: %#v", info.Config)
		}
	}
}

func TestBaseUpdatePreviewApplyDefaultBranch(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".aiw"), 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, ".aiw", "config.yaml")
	raw := "tasks:\n  driver: folder\ndelivery:\n  base_update:\n    stacked: ' WAIT '\n"
	if err := os.WriteFile(path, []byte(raw), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(root, "")
	if err != nil {
		t.Fatal(err)
	}
	preview, err := BuildPreview(cfg, nil, Patch{Set: map[string]any{"delivery.base_update.default_branch": " When_Approved "}})
	if err != nil {
		t.Fatalf("preview default_branch: %v", err)
	}
	if !strings.Contains(preview.Diff, "default_branch") || !strings.Contains(preview.Diff, "when_approved") {
		t.Fatalf("diff sem default_branch normalizado: %s", preview.Diff)
	}
	if _, err := Apply(cfg, nil, ApplyOptions{PreviewID: preview.PreviewID, Confirm: true, Reason: "teste", Origin: OriginCLI}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	loaded, err := config.ParseBytes(root, data)
	if err != nil {
		t.Fatal(err)
	}
	loaded.Path = path
	if policy, ok := loaded.Delivery.BaseUpdatePolicy(config.BaseUpdateKindDefaultBranch); !ok || policy != "when_approved" {
		t.Fatalf("default_branch = %q/%v", policy, ok)
	}
	if policy, ok := loaded.Delivery.BaseUpdatePolicy(config.BaseUpdateKindStacked); !ok || policy != "wait" {
		t.Fatalf("stacked preservado = %q/%v", policy, ok)
	}
	// Get após apply exibe ambos os valores normalizados.
	info, err := Get(loaded, nil)
	if err != nil {
		t.Fatal(err)
	}
	delivery := info.Config.(map[string]any)["delivery"].(map[string]any)
	bu := delivery["base_update"].(map[string]any)
	if bu["default_branch"] != "when_approved" || bu["stacked"] != "wait" {
		t.Fatalf("base_update = %#v", bu)
	}
}

func TestBaseUpdateGetDoesNotInventInsideDelivery(t *testing.T) {
	cases := []struct {
		name string
		raw  string
	}{
		{
			name: "delivery sem base_update",
			raw:  "tasks:\n  driver: folder\ndelivery:\n  mode: pr\n",
		},
		{
			name: "base_update vazio",
			raw:  "tasks:\n  driver: folder\ndelivery:\n  base_update: {}\n",
		},
		{
			name: "base_update nulo",
			raw:  "tasks:\n  driver: folder\ndelivery:\n  base_update: null\n",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			if err := os.MkdirAll(filepath.Join(root, ".aiw"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, ".aiw", "config.yaml"), []byte(tc.raw), 0o644); err != nil {
				t.Fatal(err)
			}
			cfg, err := config.Load(root, "")
			if err != nil {
				t.Fatal(err)
			}
			info, err := Get(cfg, nil)
			if err != nil {
				t.Fatal(err)
			}
			delivery, ok := info.Config.(map[string]any)["delivery"].(map[string]any)
			if !ok {
				t.Fatalf("delivery ausente: %#v", info.Config)
			}
			bu, exists := delivery["base_update"]
			if !exists && tc.name != "delivery sem base_update" {
				t.Fatalf("base_update explícito sumiu: %#v", delivery)
			}
			if tc.name == "delivery sem base_update" && exists {
				t.Fatalf("base_update inventado: %#v", delivery)
			}
			if buMap, ok := bu.(map[string]any); ok {
				if _, has := buMap["default_branch"]; has {
					t.Fatalf("default_branch inventado: %#v", buMap)
				}
				if _, has := buMap["stacked"]; has {
					t.Fatalf("stacked inventado: %#v", buMap)
				}
				if len(buMap) != 0 {
					t.Fatalf("base_update deveria permanecer vazio: %#v", buMap)
				}
			}
		})
	}
}
