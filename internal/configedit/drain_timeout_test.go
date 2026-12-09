package configedit

import (
	"strings"
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/config"
)

func TestDrainTimeoutAllowlistAccepts(t *testing.T) {
	cfg := newTestConfig(t, "")
	preview, err := BuildPreview(cfg, nil, Patch{Set: map[string]any{
		"defaults.drain_timeout": "10m",
	}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(preview.Diff, "drain_timeout") || !strings.Contains(preview.Diff, "10m0s") {
		t.Fatalf("diff sem drain_timeout/10m0s: %s", preview.Diff)
	}
	if _, _, err := ParseSetArg(cfg, "defaults.drain_timeout=10m"); err != nil {
		t.Fatalf("ParseSetArg: %v", err)
	}
}

func TestDrainTimeoutPreviewApply(t *testing.T) {
	cfg := newTestConfig(t, "")
	store := newTestStore(t, cfg)
	preview, err := BuildPreview(cfg, store, Patch{Set: map[string]any{
		"defaults.drain_timeout": "10m",
	}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Apply(cfg, store, ApplyOptions{
		PreviewID: preview.PreviewID,
		Confirm:   true,
		Reason:    "ajusta drain",
		Origin:    OriginCLI,
	}); err != nil {
		t.Fatal(err)
	}
	reloaded, err := config.Load(cfg.Root, "")
	if err != nil {
		t.Fatal(err)
	}
	value, ok := reloaded.Defaults.DrainTimeoutValue()
	if !ok || value != 10*time.Minute {
		t.Fatalf("drain_timeout = %s presente=%t", value, ok)
	}
}

func TestDrainTimeoutPreviewRejectsOutOfRange(t *testing.T) {
	for _, value := range []string{"0", "-1s", "3601s"} {
		t.Run(value, func(t *testing.T) {
			cfg := newTestConfig(t, "")
			_, err := BuildPreview(cfg, nil, Patch{Set: map[string]any{
				"defaults.drain_timeout": value,
			}})
			if err == nil || !strings.Contains(err.Error(), "defaults.drain_timeout") {
				t.Fatalf("erro = %v", err)
			}
		})
	}
}

func TestDrainTimeoutAllowlistRejectsOutsidePath(t *testing.T) {
	cfg := newTestConfig(t, "")
	if _, err := BuildPreview(cfg, nil, Patch{Set: map[string]any{
		"defaults.drain_timeout_extra": "10m",
	}}); err == nil {
		t.Fatal("path fora da allowlist deveria falhar")
	}
}
