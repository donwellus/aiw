package configedit

import (
	"os"
	"strings"
	"testing"

	"github.com/donwellus/aiw/internal/config"
)

func TestPreviewNormalizesExternalReviewBotCommands(t *testing.T) {
	cfg := reviewersTestConfig(t)
	normalized, err := normalizePatch(cfg, Patch{Set: map[string]any{
		"delivery.external_review_bot_commands": map[string]any{
			" Review-App ": " @review-app review ",
			"review-app":   "@outro review",
		},
	}})
	if err != nil {
		t.Fatal(err)
	}
	got, ok := normalized.Set["delivery.external_review_bot_commands"].(map[string]string)
	if !ok || len(got) != 1 || got["Review-App"] != "@review-app review" {
		t.Fatalf("valor normalizado = %#v; esperado só Review-App", normalized.Set["delivery.external_review_bot_commands"])
	}

	content := applyReviewersPatch(t, cfg, Patch{Set: map[string]any{
		"delivery.external_review_bot_commands": map[string]string{
			"coderabbitai[bot]": "@coderabbitai review",
			"review-app":        "@review-app review",
		},
	}})
	for _, fragment := range []string{"external_review_bot_commands:", "coderabbitai[bot]", "@coderabbitai review", "review-app"} {
		if !strings.Contains(content, fragment) {
			t.Fatalf("%q ausente:\n%s", fragment, content)
		}
	}
	reloaded, err := config.Load(cfg.Root, "")
	if err != nil {
		t.Fatal(err)
	}
	commands := reloaded.Delivery.ExternalReviewBotCommands
	if len(commands) != 2 || commands["coderabbitai[bot]"] != "@coderabbitai review" || commands["review-app"] != "@review-app review" {
		t.Fatalf("ExternalReviewBotCommands = %v", commands)
	}
}

func TestParseSetArgExternalReviewBotCommands(t *testing.T) {
	cfg := reviewersTestConfig(t)
	path, value, err := ParseSetArg(cfg, `delivery.external_review_bot_commands={"coderabbitai[bot]":"@coderabbitai review"}`)
	if err != nil {
		t.Fatal(err)
	}
	if path != "delivery.external_review_bot_commands" {
		t.Fatalf("path = %q", path)
	}
	mapping, ok := value.(map[string]string)
	if !ok || len(mapping) != 1 || mapping["coderabbitai[bot]"] != "@coderabbitai review" {
		t.Fatalf("valor = %#v", value)
	}

	// YAML flow map também é aceito quando o JSON falha.
	_, value, err = ParseSetArg(cfg, `delivery.external_review_bot_commands={review-app: "@review-app review"}`)
	if err != nil {
		t.Fatal(err)
	}
	if mapping, ok := value.(map[string]string); !ok || mapping["review-app"] != "@review-app review" {
		t.Fatalf("valor YAML = %#v", value)
	}
}

func TestPreviewRejectsExternalReviewBotCommands(t *testing.T) {
	cases := []struct {
		name  string
		value any
	}{
		{name: "lista", value: []string{"review-app"}},
		{name: "escalar", value: "auto"},
		{name: "login vazio", value: map[string]string{"": "@review-app review"}},
		{name: "comando vazio", value: map[string]string{"review-app": ""}},
		{name: "time", value: map[string]string{"org/team": "review"}},
		{name: "valor numérico", value: map[string]any{"review-app": 1}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := reviewersTestConfig(t)
			before, err := os.ReadFile(cfg.Path)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := BuildPreview(cfg, nil, Patch{Set: map[string]any{"delivery.external_review_bot_commands": tc.value}}); err == nil || !strings.Contains(err.Error(), "delivery.external_review_bot_commands") {
				t.Fatalf("erro = %v; esperado conter delivery.external_review_bot_commands", err)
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
