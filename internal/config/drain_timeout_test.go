package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func drainTimeoutYAML(extra string) string {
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

func TestDrainTimeoutLoadAndValidate(t *testing.T) {
	cases := []struct {
		name        string
		extra       string
		wantValue   time.Duration
		wantPresent bool
		wantErr     []string
	}{
		{
			name:        "ausente",
			extra:       "",
			wantPresent: false,
		},
		{
			name:        "10m",
			extra:       "  drain_timeout: 10m\n",
			wantValue:   10 * time.Minute,
			wantPresent: true,
		},
		{
			name:        "1h",
			extra:       "  drain_timeout: 1h\n",
			wantValue:   time.Hour,
			wantPresent: true,
		},
		{
			name:    "zero",
			extra:   "  drain_timeout: 0\n",
			wantErr: []string{"defaults.drain_timeout"},
		},
		{
			name:    "negativo",
			extra:   "  drain_timeout: -1s\n",
			wantErr: []string{"defaults.drain_timeout"},
		},
		{
			name:    "acima de 1h",
			extra:   "  drain_timeout: 3601s\n",
			wantErr: []string{"defaults.drain_timeout", "1h"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			document := drainTimeoutYAML(tc.extra)
			cfg, parseErr := ParseBytes(t.TempDir(), []byte(document))
			checkDrainTimeoutResult(t, "ParseBytes", cfg, parseErr, tc.wantValue, tc.wantPresent, tc.wantErr)

			root := t.TempDir()
			path := filepath.Join(root, DefaultConfigPath)
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(document), 0o644); err != nil {
				t.Fatal(err)
			}
			loaded, loadErr := Load(root, "")
			checkDrainTimeoutResult(t, "Load", loaded, loadErr, tc.wantValue, tc.wantPresent, tc.wantErr)
		})
	}
}

func checkDrainTimeoutResult(t *testing.T, source string, cfg *Config, err error, wantValue time.Duration, wantPresent bool, wantErr []string) {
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
	value, present := cfg.Defaults.DrainTimeoutValue()
	if present != wantPresent {
		t.Fatalf("%s: presente = %t, quer %t", source, present, wantPresent)
	}
	if !wantPresent {
		if cfg.Defaults.DrainTimeout != nil {
			t.Fatalf("%s: DrainTimeout = %v, quer nil", source, cfg.Defaults.DrainTimeout)
		}
		return
	}
	if value != wantValue {
		t.Fatalf("%s: valor = %s, quer %s", source, value, wantValue)
	}
}

func TestDefaultConfigYAMLHasCommentedDrainTimeout(t *testing.T) {
	if !strings.Contains(DefaultConfigYAML, "# drain_timeout:") {
		t.Fatal("DefaultConfigYAML sem drain_timeout comentado")
	}
	cfg, err := ParseBytes(t.TempDir(), []byte(DefaultConfigYAML))
	if err != nil {
		t.Fatalf("ParseBytes(DefaultConfigYAML): %v", err)
	}
	if cfg.Defaults.DrainTimeout != nil {
		t.Fatalf("drain_timeout não deveria estar ativo: %v", cfg.Defaults.DrainTimeout)
	}
	if warnings := unknownKeyWarnings(cfg); len(warnings) != 0 {
		t.Fatalf("chave desconhecida no DefaultConfigYAML: %v", warnings)
	}
}
