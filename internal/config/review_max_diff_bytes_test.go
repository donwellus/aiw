package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func reviewMaxDiffBytesYAML(extra string) string {
	return `engines:
  fake:
    driver: fake
defaults:
  engine: fake
` + extra + `sources:
  folder:
    driver: folder
default_source: folder
`
}

func TestReviewMaxDiffBytesLoadAndValidate(t *testing.T) {
	cases := []struct {
		name      string
		extra     string
		wantValue int
		wantNil   bool
		wantErr   []string
	}{
		{
			name:      "ausente",
			wantValue: DefaultReviewMaxDiffBytes,
			wantNil:   true,
		},
		{
			name:      "explicito 60000",
			extra:     "  review_max_diff_bytes: 60000\n",
			wantValue: 60000,
		},
		{
			name:      "explicito 1",
			extra:     "  review_max_diff_bytes: 1\n",
			wantValue: 1,
		},
		{
			name:    "zero",
			extra:   "  review_max_diff_bytes: 0\n",
			wantErr: []string{"defaults.review_max_diff_bytes", "0"},
		},
		{
			name:    "negativo",
			extra:   "  review_max_diff_bytes: -1\n",
			wantErr: []string{"defaults.review_max_diff_bytes", "-1"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			document := reviewMaxDiffBytesYAML(tc.extra)
			cfg, err := ParseBytes(t.TempDir(), []byte(document))
			checkReviewMaxDiffBytesResult(t, "ParseBytes", cfg, err, tc.wantValue, tc.wantNil, tc.wantErr)

			root := t.TempDir()
			path := filepath.Join(root, DefaultConfigPath)
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(document), 0o644); err != nil {
				t.Fatal(err)
			}
			loaded, loadErr := Load(root, "")
			checkReviewMaxDiffBytesResult(t, "Load", loaded, loadErr, tc.wantValue, tc.wantNil, tc.wantErr)
		})
	}
}

func checkReviewMaxDiffBytesResult(t *testing.T, source string, cfg *Config, err error, wantValue int, wantNil bool, wantErr []string) {
	t.Helper()
	if len(wantErr) > 0 {
		if err == nil {
			t.Fatalf("%s deveria falhar", source)
		}
		for _, fragment := range wantErr {
			if !strings.Contains(err.Error(), fragment) {
				t.Fatalf("%s: erro %q sem %q", source, err, fragment)
			}
		}
		return
	}
	if err != nil {
		t.Fatalf("%s: %v", source, err)
	}
	if wantNil && cfg.Defaults.ReviewMaxDiffBytes != nil {
		t.Fatalf("%s: ReviewMaxDiffBytes = %v, quer nil", source, *cfg.Defaults.ReviewMaxDiffBytes)
	}
	if !wantNil && cfg.Defaults.ReviewMaxDiffBytes == nil {
		t.Fatalf("%s: ReviewMaxDiffBytes nil, quer %d", source, wantValue)
	}
	if got := cfg.Defaults.ReviewMaxDiffBytesValue(); got != wantValue {
		t.Fatalf("%s: valor = %d, quer %d", source, got, wantValue)
	}
}

func TestDefaultConfigYAMLHasCommentedReviewMaxDiffBytes(t *testing.T) {
	if !strings.Contains(DefaultConfigYAML, "# review_max_diff_bytes:") {
		t.Fatal("DefaultConfigYAML sem review_max_diff_bytes comentado")
	}
	cfg, err := ParseBytes(t.TempDir(), []byte(DefaultConfigYAML))
	if err != nil {
		t.Fatalf("ParseBytes(DefaultConfigYAML): %v", err)
	}
	if cfg.Defaults.ReviewMaxDiffBytes != nil {
		t.Fatalf("review_max_diff_bytes não deveria estar ativo: %v", *cfg.Defaults.ReviewMaxDiffBytes)
	}
	if got := cfg.Defaults.ReviewMaxDiffBytesValue(); got != DefaultReviewMaxDiffBytes {
		t.Fatalf("valor default = %d, quer %d", got, DefaultReviewMaxDiffBytes)
	}
	if warnings := unknownKeyWarnings(cfg); len(warnings) != 0 {
		t.Fatalf("chave desconhecida no DefaultConfigYAML: %v", warnings)
	}
}
