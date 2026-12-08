package config

import (
	"strings"
	"testing"
)

const reviewersConfigBase = `engines:
  fake: {driver: fake}
defaults:
  engine: fake
tasks:
  driver: folder
codebase:
  path: .
delivery:
`

func parseReviewersConfig(t *testing.T, delivery string) (*Config, error) {
	t.Helper()
	return ParseBytes(t.TempDir(), []byte(reviewersConfigBase+delivery))
}

func TestDeliveryReviewersConfig(t *testing.T) {
	cases := []struct {
		name       string
		delivery   string
		wantAuto   bool
		wantLogins []string
		wantErr    string
	}{
		{name: "ausente", delivery: "  merge: manual\n"},
		{name: "null", delivery: "  reviewers: null\n"},
		{name: "vazio", delivery: "  reviewers:\n"},
		{name: "lista vazia", delivery: "  reviewers: []\n"},
		{name: "string vazia", delivery: "  reviewers: \"\"\n"},
		{name: "lista fixa", delivery: "  reviewers: [alice, bob]\n", wantLogins: []string{"alice", "bob"}},
		{
			name:       "lista com trim e dedupe case-insensitive",
			delivery:   "  reviewers: [ alice , Alice , bob ]\n",
			wantLogins: []string{"alice", "bob"},
		},
		{name: "auto", delivery: "  reviewers: auto\n", wantAuto: true},
		{name: "auto maiúsculo", delivery: "  reviewers: AUTO\n", wantAuto: true},
		{name: "auto com espaços", delivery: "  reviewers: \" auto \"\n", wantAuto: true},
		{name: "lista com auto literal", delivery: "  reviewers: [auto]\n", wantLogins: []string{"auto"}},
		{
			name:       "bot permitido na lista",
			delivery:   "  reviewers:\n    - dependabot[bot]\n",
			wantLogins: []string{"dependabot[bot]"},
		},
		{name: "time rejeitado", delivery: "  reviewers: [org/team]\n", wantErr: "delivery.reviewers"},
		{name: "entrada vazia rejeitada", delivery: "  reviewers: [\"\"]\n", wantErr: "delivery.reviewers"},
		{name: "entrada vazia no meio", delivery: "  reviewers: [alice, \"\"]\n", wantErr: "delivery.reviewers"},
		{name: "escalar desconhecido", delivery: "  reviewers: all\n", wantErr: "delivery.reviewers"},
		{name: "escalar booleano", delivery: "  reviewers: true\n", wantErr: "delivery.reviewers"},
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
			got := cfg.Delivery.Reviewers
			if got.Auto != tc.wantAuto {
				t.Fatalf("Auto = %v; want %v", got.Auto, tc.wantAuto)
			}
			if len(tc.wantLogins) == 0 {
				if len(got.Logins) != 0 {
					t.Fatalf("Logins = %v; want vazio", got.Logins)
				}
				if tc.wantAuto {
					if !got.Enabled() {
						t.Fatal("auto deveria estar ativado")
					}
					return
				}
				if got.Enabled() {
					t.Fatal("reviewers deveria estar desativado")
				}
				return
			}
			if strings.Join(got.Logins, ",") != strings.Join(tc.wantLogins, ",") {
				t.Fatalf("Logins = %v; want %v", got.Logins, tc.wantLogins)
			}
			if !got.Enabled() {
				t.Fatal("reviewers deveria estar ativado")
			}
		})
	}
}

func TestDeliveryReviewersCountDefault(t *testing.T) {
	cases := []struct {
		name     string
		delivery string
		want     int
		wantErr  string
	}{
		{name: "ausente", delivery: "  merge: manual\n", want: 2},
		{name: "zero normaliza", delivery: "  reviewers: auto\n  reviewers_count: 0\n", want: 2},
		{name: "explícito", delivery: "  reviewers: auto\n  reviewers_count: 3\n", want: 3},
		{name: "negativo", delivery: "  reviewers_count: -1\n", wantErr: "delivery.reviewers_count"},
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
			if cfg.Delivery.ReviewersCount != tc.want {
				t.Fatalf("ReviewersCount = %d; want %d", cfg.Delivery.ReviewersCount, tc.want)
			}
			if got := cfg.Delivery.ReviewersCountValue(); got != tc.want {
				t.Fatalf("ReviewersCountValue = %d; want %d", got, tc.want)
			}
		})
	}
}

func TestReviewersConfigValidateDirect(t *testing.T) {
	if err := (ReviewersConfig{Logins: []string{"alice"}}).Validate(); err != nil {
		t.Fatalf("lista válida: %v", err)
	}
	if err := (ReviewersConfig{Logins: []string{"org/team"}}).Validate(); err == nil || !strings.Contains(err.Error(), "delivery.reviewers") {
		t.Fatalf("time deveria falhar: %v", err)
	}
	if err := (ReviewersConfig{Auto: true, Logins: []string{"org/team"}}).Validate(); err != nil {
		t.Fatalf("auto ignora logins residuais: %v", err)
	}
}

func TestUnknownKeysReviewers(t *testing.T) {
	cfg := parseUnknownKeysConfig(t, unknownKeysEngineBase+`tasks:
  driver: folder
codebase:
  path: .
delivery:
  reviewers: [alice, bob]
  reviewers_count: 2
`)
	if warnings := unknownKeyWarnings(cfg); len(warnings) != 0 {
		t.Fatalf("reviewers gerou avisos de chave desconhecida: %v", warnings)
	}
}
