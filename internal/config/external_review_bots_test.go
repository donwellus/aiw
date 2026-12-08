package config

import (
	"strings"
	"testing"
)

func TestDeliveryExternalReviewBotsConfig(t *testing.T) {
	cases := []struct {
		name     string
		delivery string
		want     []string
		wantErr  string
	}{
		{name: "ausente", delivery: "  merge: manual\n"},
		{name: "lista vazia", delivery: "  external_review_bots: []\n"},
		{
			name:     "trim e dedupe case-insensitive",
			delivery: "  external_review_bots: [ \" Review-App \", \"review-app\", \"dependabot[bot]\" ]\n",
			want:     []string{"Review-App", "dependabot[bot]"},
		},
		{name: "time rejeitado", delivery: "  external_review_bots: [org/team]\n", wantErr: "delivery.external_review_bots"},
		{name: "entrada vazia rejeitada", delivery: "  external_review_bots: [\"\"]\n", wantErr: "delivery.external_review_bots"},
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
			got := cfg.Delivery.ExternalReviewBots
			if len(got) == 0 && len(tc.want) == 0 {
				return
			}
			if strings.Join(got, ",") != strings.Join(tc.want, ",") {
				t.Fatalf("ExternalReviewBots = %v; want %v", got, tc.want)
			}
		})
	}
}

func TestUnknownKeysExternalReviewBots(t *testing.T) {
	cfg := parseUnknownKeysConfig(t, unknownKeysEngineBase+`tasks:
  driver: folder
codebase:
  path: .
delivery:
  external_review_bots: ["review-app", "dependabot[bot]"]
`)
	if warnings := unknownKeyWarnings(cfg); len(warnings) != 0 {
		t.Fatalf("external_review_bots gerou avisos de chave desconhecida: %v", warnings)
	}
}
