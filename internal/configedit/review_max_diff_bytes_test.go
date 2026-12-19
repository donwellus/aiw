package configedit

import (
	"strings"
	"testing"

	"github.com/donwellus/aiw/internal/config"
)

func TestReviewMaxDiffBytesAllowlistAccepts(t *testing.T) {
	cfg := newTestConfig(t, "")
	preview, err := BuildPreview(cfg, nil, Patch{Set: map[string]any{
		"defaults.review_max_diff_bytes": 60000,
	}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(preview.Diff, "review_max_diff_bytes") || !strings.Contains(preview.Diff, "60000") {
		t.Fatalf("diff sem review_max_diff_bytes/60000: %s", preview.Diff)
	}
	if _, _, err := ParseSetArg(cfg, "defaults.review_max_diff_bytes=60000"); err != nil {
		t.Fatalf("ParseSetArg: %v", err)
	}
	if _, _, err := ParseSetArg(cfg, "defaults.review_max_diff_bytes=1"); err != nil {
		t.Fatalf("ParseSetArg(1): %v", err)
	}
}

func TestReviewMaxDiffBytesPreviewApply(t *testing.T) {
	cfg := newTestConfig(t, "")
	store := newTestStore(t, cfg)
	preview, err := BuildPreview(cfg, store, Patch{Set: map[string]any{
		"defaults.review_max_diff_bytes": 12345,
	}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Apply(cfg, store, ApplyOptions{
		PreviewID: preview.PreviewID,
		Confirm:   true,
		Reason:    "ajusta limite de diff",
		Origin:    OriginCLI,
	}); err != nil {
		t.Fatal(err)
	}
	reloaded, err := config.Load(cfg.Root, "")
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.Defaults.ReviewMaxDiffBytes == nil || reloaded.Defaults.ReviewMaxDiffBytesValue() != 12345 {
		t.Fatalf("review_max_diff_bytes = %v", reloaded.Defaults.ReviewMaxDiffBytes)
	}
}

func TestReviewMaxDiffBytesPreviewRejectsOutOfRange(t *testing.T) {
	for _, value := range []string{"0", "-1"} {
		t.Run(value, func(t *testing.T) {
			cfg := newTestConfig(t, "")
			_, err := BuildPreview(cfg, nil, Patch{Set: map[string]any{
				"defaults.review_max_diff_bytes": value,
			}})
			if err == nil || !strings.Contains(err.Error(), "defaults.review_max_diff_bytes") {
				t.Fatalf("erro = %v", err)
			}
		})
	}
}

func TestReviewMaxDiffBytesAllowlistRejectsOutsidePath(t *testing.T) {
	cfg := newTestConfig(t, "")
	if _, err := BuildPreview(cfg, nil, Patch{Set: map[string]any{
		"defaults.review_max_diff_bytes_extra": 10,
	}}); err == nil {
		t.Fatal("path fora da allowlist deveria falhar")
	}
}
