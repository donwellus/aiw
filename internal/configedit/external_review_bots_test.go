package configedit

import (
	"os"
	"strings"
	"testing"

	"github.com/donwellus/aiw/internal/config"
)

func TestPreviewNormalizesExternalReviewBots(t *testing.T) {
	cfg := reviewersTestConfig(t)
	normalized, err := normalizePatch(cfg, Patch{Set: map[string]any{
		"delivery.external_review_bots": []string{" Review-App ", "review-app"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	got, ok := normalized.Set["delivery.external_review_bots"].([]string)
	if !ok || len(got) != 1 || got[0] != "Review-App" {
		t.Fatalf("valor normalizado = %#v; esperado [Review-App]", normalized.Set["delivery.external_review_bots"])
	}

	content := applyReviewersPatch(t, cfg, Patch{Set: map[string]any{
		"delivery.external_review_bots": []string{" Review-App ", "review-app", "dependabot[bot]"},
	}})
	for _, fragment := range []string{"external_review_bots:", "- Review-App", "- dependabot[bot]"} {
		if !strings.Contains(content, fragment) {
			t.Fatalf("%q ausente:\n%s", fragment, content)
		}
	}
	if strings.Count(content, "- Review-App") != 1 || strings.Contains(content, "- review-app") {
		t.Fatalf("dedupe/case não aplicados:\n%s", content)
	}
	reloaded, err := config.Load(cfg.Root, "")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(reloaded.Delivery.ExternalReviewBots, ",") != "Review-App,dependabot[bot]" {
		t.Fatalf("ExternalReviewBots = %v", reloaded.Delivery.ExternalReviewBots)
	}
}

func TestPreviewRejectsExternalReviewBots(t *testing.T) {
	cases := []struct {
		name  string
		value any
	}{
		{name: "time", value: []string{"org/team"}},
		{name: "entrada vazia", value: []string{""}},
		{name: "escalar auto", value: "auto"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := reviewersTestConfig(t)
			before, err := os.ReadFile(cfg.Path)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := BuildPreview(cfg, nil, Patch{Set: map[string]any{"delivery.external_review_bots": tc.value}}); err == nil || !strings.Contains(err.Error(), "delivery.external_review_bots") {
				t.Fatalf("erro = %v; esperado conter delivery.external_review_bots", err)
			}
			after, err := os.ReadFile(cfg.Path)
			if err != nil {
				t.Fatal(err)
			}
			if string(before) != string(after) {
				t.Fatal("preview inválido alterou o config")
			}
		})
	}
}

func TestParseSetArgExternalReviewBots(t *testing.T) {
	cfg := reviewersTestConfig(t)
	_, value, err := ParseSetArg(cfg, `delivery.external_review_bots=[" Review-App ","review-app"]`)
	if err != nil {
		t.Fatal(err)
	}
	list, ok := value.([]string)
	if !ok || len(list) != 1 || list[0] != "Review-App" {
		t.Fatalf("valor = %#v; esperado [Review-App]", value)
	}
	if _, _, err := ParseSetArg(cfg, "delivery.external_review_bots=auto"); err == nil {
		t.Fatal("escalar auto deveria ser rejeitado")
	}
}
