package config

import (
	"strings"
	"testing"
)

func TestDeliveryExternalReviewBotCommandsConfig(t *testing.T) {
	cases := []struct {
		name     string
		delivery string
		want     map[string]string
		wantErr  string
	}{
		{name: "ausente", delivery: "  merge: manual\n"},
		{
			name:     "mapa vazio",
			delivery: "  external_review_bot_commands: {}\n",
			want:     map[string]string{},
		},
		{
			name: "trim e dedupe case-insensitive",
			delivery: `  external_review_bot_commands:
    " Review-App ": " @review-app review "
    "review-app": "@outro review"
`,
			want: map[string]string{"Review-App": "@review-app review"},
		},
		{
			name: "login com barra rejeitado",
			delivery: `  external_review_bot_commands:
    "org/team": "review"
`,
			wantErr: "delivery.external_review_bot_commands",
		},
		{
			name: "login vazio rejeitado",
			delivery: `  external_review_bot_commands:
    " ": "review"
`,
			wantErr: "delivery.external_review_bot_commands",
		},
		{
			name: "comando vazio rejeitado",
			delivery: `  external_review_bot_commands:
    "review-app": " "
`,
			wantErr: "delivery.external_review_bot_commands",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := parseReviewersConfig(t, tc.delivery)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("erro = %v; esperado conter %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("ParseBytes: %v", err)
			}
			got := cfg.Delivery.ExternalReviewBotCommands
			if len(got) != len(tc.want) {
				t.Fatalf("ExternalReviewBotCommands = %v; want %v", got, tc.want)
			}
			for login, command := range tc.want {
				if got[login] != command {
					t.Fatalf("ExternalReviewBotCommands = %v; want %v", got, tc.want)
				}
			}
		})
	}
}

func TestExternalReviewBotCommandLookup(t *testing.T) {
	commands := map[string]string{"Review-App": "@review-app review"}
	if command, ok := ExternalReviewBotCommand(commands, " review-app "); !ok || command != "@review-app review" {
		t.Fatalf("lookup = %q, %v; esperado comando normalizado", command, ok)
	}
	if _, ok := ExternalReviewBotCommand(commands, "outro"); ok {
		t.Fatal("login sem comando deveria retornar false")
	}
	if _, ok := ExternalReviewBotCommand(map[string]string{" ": "x"}, "ana"); ok {
		t.Fatal("comando vazio não deveria ser retornado")
	}
	// Mapas montados programaticamente, sem Normalize, continuam funcionando.
	if command, ok := ExternalReviewBotCommand(map[string]string{" ana ": "review"}, "ANA"); !ok || command != "review" {
		t.Fatalf("fallback = %q, %v", command, ok)
	}
}

func TestUnknownKeysExternalReviewBotCommands(t *testing.T) {
	cfg := parseUnknownKeysConfig(t, unknownKeysEngineBase+`tasks:
  driver: folder
codebase:
  path: .
delivery:
  external_review_bot_commands:
    "review-app": "@review-app review"
`)
	if warnings := unknownKeyWarnings(cfg); len(warnings) != 0 {
		t.Fatalf("external_review_bot_commands gerou avisos de chave desconhecida: %v", warnings)
	}
}
