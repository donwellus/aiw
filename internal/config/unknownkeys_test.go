package config

import (
	"reflect"
	"strings"
	"testing"
)

const unknownKeysEngineBase = `engines:
  fake: {driver: fake}
defaults:
  engine: fake
`

func parseUnknownKeysConfig(t *testing.T, document string) *Config {
	t.Helper()
	cfg, err := ParseBytes(t.TempDir(), []byte(document))
	if err != nil {
		t.Fatalf("ParseBytes: %v", err)
	}
	return cfg
}

func unknownKeyWarnings(cfg *Config) []string {
	var warnings []string
	for _, warning := range cfg.Warnings {
		if strings.HasPrefix(warning, "chave desconhecida em ") {
			warnings = append(warnings, warning)
		}
	}
	return warnings
}

func assertUnknownKeyWarning(t *testing.T, cfg *Config, want string) {
	t.Helper()
	for _, warning := range cfg.Warnings {
		if warning == want {
			return
		}
	}
	t.Fatalf("aviso %q ausente em %v", want, cfg.Warnings)
}

func TestParseBytesUnknownKeyAtRoot(t *testing.T) {
	cfg := parseUnknownKeysConfig(t, unknownKeysEngineBase+`tasks:
  driver: folder
codebase:
  path: .
bogus_key: xyz
`)
	assertUnknownKeyWarning(t, cfg, "chave desconhecida em bogus_key")
}

func TestParseBytesUnknownKeySuggestsRootField(t *testing.T) {
	cfg := parseUnknownKeysConfig(t, unknownKeysEngineBase+`task:
  driver: folder
codebase:
  path: .
`)
	assertUnknownKeyWarning(t, cfg, "chave desconhecida em task; sugestão: tasks")
}

func TestParseBytesUnknownKeysInModeledSections(t *testing.T) {
	cases := []struct {
		name     string
		document string
		want     string
	}{
		{
			name: "tasks",
			document: unknownKeysEngineBase + `tasks:
  driver: folder
  bogus: x
codebase:
  path: .
`,
			want: "chave desconhecida em tasks.bogus",
		},
		{
			name: "codebase",
			document: unknownKeysEngineBase + `tasks:
  driver: folder
codebase:
  path: .
  bogus: x
`,
			want: "chave desconhecida em codebase.bogus",
		},
		{
			name: "defaults",
			document: `engines:
  fake: {driver: fake}
defaults:
  engine: fake
  bogus: x
tasks:
  driver: folder
codebase:
  path: .
`,
			want: "chave desconhecida em defaults.bogus",
		},
		{
			name: "engines",
			document: `engines:
  fake:
    driver: fake
    bogus: x
defaults:
  engine: fake
tasks:
  driver: folder
codebase:
  path: .
`,
			want: "chave desconhecida em engines.fake.bogus",
		},
		{
			name: "stages",
			document: unknownKeysEngineBase + `stages:
  review:
    engine: fake
    bogus: x
tasks:
  driver: folder
codebase:
  path: .
`,
			want: "chave desconhecida em stages.review.bogus",
		},
		{
			name: "sources",
			document: `engines:
  fake: {driver: fake}
defaults:
  engine: fake
sources:
  folder:
    driver: folder
    bogus: x
codebase:
  path: .
`,
			want: "chave desconhecida em sources.folder.bogus",
		},
		{
			name: "workspace",
			document: unknownKeysEngineBase + `tasks:
  driver: folder
codebase:
  path: .
workspace:
  bogus: x
`,
			want: "chave desconhecida em workspace.bogus",
		},
		{
			name: "delivery",
			document: unknownKeysEngineBase + `tasks:
  driver: folder
codebase:
  path: .
delivery:
  bogus: x
`,
			want: "chave desconhecida em delivery.bogus",
		},
		{
			name: "cleanup",
			document: unknownKeysEngineBase + `tasks:
  driver: folder
codebase:
  path: .
cleanup:
  bogus: x
`,
			want: "chave desconhecida em cleanup.bogus",
		},
		{
			name: "network",
			document: unknownKeysEngineBase + `tasks:
  driver: folder
codebase:
  path: .
network:
  bogus: x
`,
			want: "chave desconhecida em network.bogus",
		},
		{
			name: "intake",
			document: unknownKeysEngineBase + `tasks:
  driver: folder
codebase:
  path: .
intake:
  bogus: x
`,
			want: "chave desconhecida em intake.bogus",
		},
		{
			name: "telemetry",
			document: unknownKeysEngineBase + `tasks:
  driver: folder
codebase:
  path: .
telemetry:
  bogus: x
`,
			want: "chave desconhecida em telemetry.bogus",
		},
		{
			name: "self_update",
			document: unknownKeysEngineBase + `tasks:
  driver: folder
codebase:
  path: .
self_update:
  bogus: x
`,
			want: "chave desconhecida em self_update.bogus",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := parseUnknownKeysConfig(t, tc.document)
			assertUnknownKeyWarning(t, cfg, tc.want)
		})
	}
}

func TestParseBytesUnknownKeysInNestedStructs(t *testing.T) {
	cases := []struct {
		name     string
		document string
		want     string
	}{
		{
			name: "tasks collection",
			document: `engines:
  fake: {driver: fake}
defaults:
  engine: fake
tasks:
  driver: github
  repo: owner/name
  collection:
    owner: auto
    bogus: x
codebase:
  path: .
`,
			want: "chave desconhecida em tasks.collection.bogus",
		},
		{
			name: "engines mcp server",
			document: `engines:
  fake:
    driver: fake
    mcp:
      linear:
        url: https://example.test/mcp
        bogus: x
defaults:
  engine: fake
tasks:
  driver: folder
codebase:
  path: .
`,
			want: "chave desconhecida em engines.fake.mcp.linear.bogus",
		},
		{
			name: "servidor local não gera aviso",
			document: `engines:
  fake:
    driver: fake
    mcp:
      fs:
        type: local
        command: ["npx", "-y", "server-filesystem", "."]
        cwd: .
        environment:
          API_KEY: valor
        enabled: true
defaults:
  engine: fake
tasks:
  driver: folder
codebase:
  path: .
`,
			want: "",
		},
		{
			name: "chave desconhecida em servidor local",
			document: `engines:
  fake:
    driver: fake
    mcp:
      fs:
        command: ["helper"]
        bogus: x
defaults:
  engine: fake
tasks:
  driver: folder
codebase:
  path: .
`,
			want: "chave desconhecida em engines.fake.mcp.fs.bogus",
		},
		{
			name: "chave desconhecida com sugestão em servidor local",
			document: `engines:
  fake:
    driver: fake
    mcp:
      fs:
        command: ["helper"]
        comand: ["outro"]
defaults:
  engine: fake
tasks:
  driver: folder
codebase:
  path: .
`,
			want: "chave desconhecida em engines.fake.mcp.fs.comand; sugestão: engines.fake.mcp.fs.command",
		},
		{
			name: "engines pricing model",
			document: `engines:
  fake:
    driver: fake
    pricing:
      modelo:
        input_per_mtok: 1
        bogus: x
defaults:
  engine: fake
tasks:
  driver: folder
codebase:
  path: .
`,
			want: "chave desconhecida em engines.fake.pricing.modelo.bogus",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := parseUnknownKeysConfig(t, tc.document)
			if tc.want == "" {
				if warnings := unknownKeyWarnings(cfg); len(warnings) != 0 {
					t.Fatalf("avisos inesperados: %v", warnings)
				}
				return
			}
			assertUnknownKeyWarning(t, cfg, tc.want)
		})
	}
}

func TestParseBytesFreeMapNamesDoNotWarn(t *testing.T) {
	document := `engines:
  qualquer:
    driver: fake
    mcp:
      servidor-livre:
        url: https://example.test/mcp
        headers:
          X-Header-Livre: valor
    pricing:
      modelo/livre:
        input_per_mtok: 1
        output_per_mtok: 2
defaults:
  engine: qualquer
stages:
  estagio-livre:
    engine: qualquer
tasks:
  driver: folder
codebase:
  path: .
workspace:
  repo_map:
    chave-livre: ../app
  gates:
    gate-livre: human
`
	cfg := parseUnknownKeysConfig(t, document)
	if warnings := unknownKeyWarnings(cfg); len(warnings) != 0 {
		t.Fatalf("nomes livres geraram avisos: %v", warnings)
	}
}

func TestParseBytesUnknownKeySuggestion(t *testing.T) {
	document := unknownKeysEngineBase + `tasks:
  driver: folder
  failed_sate: In Progress
codebase:
  path: .
`
	cfg := parseUnknownKeysConfig(t, document)
	assertUnknownKeyWarning(t, cfg, "chave desconhecida em tasks.failed_sate; sugestão: tasks.failed_state")
}

func TestSuggestYAMLField(t *testing.T) {
	cases := []struct {
		name       string
		key        string
		candidates []string
		want       string
		wantOK     bool
	}{
		{name: "única", key: "drivr", candidates: []string{"driver", "path"}, want: "driver", wantOK: true},
		{name: "empate", key: "cat", candidates: []string{"bat", "cats"}, wantOK: false},
		{name: "distância maior", key: "zzzz", candidates: []string{"driver"}, wantOK: false},
		{name: "idêntica não sugere", key: "driver", candidates: []string{"driver"}, wantOK: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := suggestYAMLField(tc.key, tc.candidates)
			if ok != tc.wantOK || got != tc.want {
				t.Fatalf("suggestYAMLField(%q, %v) = %q, %v; want %q, %v", tc.key, tc.candidates, got, ok, tc.want, tc.wantOK)
			}
		})
	}
}

func TestParseBytesUnknownKeyKeepsConfigUsable(t *testing.T) {
	document := `engines:
  fake: {driver: fake}
defaults:
  engine: fake
tasks:
  driver: folder
  path: ./tasks
  failed_sate: In Progress
codebase:
  path: .
`
	cfg := parseUnknownKeysConfig(t, document)
	if cfg.Tasks == nil {
		t.Fatal("tasks nil")
	}
	if cfg.Tasks.FailedState != "" {
		t.Fatalf("failed_state aplicado a partir da chave desconhecida: %q", cfg.Tasks.FailedState)
	}
	if cfg.DefaultSource != "folder" {
		t.Fatalf("default_source = %q", cfg.DefaultSource)
	}
	if source, ok := cfg.Sources["folder"]; !ok || source.FailedState != "" {
		t.Fatalf("source folder = %+v", source)
	}
	if len(unknownKeyWarnings(cfg)) != 1 {
		t.Fatalf("avisos = %v", cfg.Warnings)
	}
}

func TestParseBytesValidConfigNoUnknownKeyWarnings(t *testing.T) {
	for name, document := range map[string]string{
		"base":    unknownKeysEngineBase + "tasks:\n  driver: folder\ncodebase:\n  path: .\n",
		"default": DefaultConfigYAML,
	} {
		t.Run(name, func(t *testing.T) {
			cfg := parseUnknownKeysConfig(t, document)
			if warnings := unknownKeyWarnings(cfg); len(warnings) != 0 {
				t.Fatalf("config válida gerou avisos: %v", warnings)
			}
		})
	}
}

func TestParseBytesLegacyConfigKeepsOnlyMigrationWarnings(t *testing.T) {
	document := `engines:
  fake: {driver: fake}
defaults:
  engine: fake
sources:
  folder:
    driver: folder
default_source: folder
workspace:
  test_commands: ["true"]
delivery:
  pr: false
codebase:
  path: .
`
	cfg := parseUnknownKeysConfig(t, document)
	if warnings := unknownKeyWarnings(cfg); len(warnings) != 0 {
		t.Fatalf("config legada gerou avisos de chave desconhecida: %v", warnings)
	}
	if len(cfg.Warnings) == 0 {
		t.Fatal("avisos de migração deveriam permanecer")
	}
}

func TestParseBytesAliasAndMergeDoNotWarn(t *testing.T) {
	document := `engines:
  fake: &fake
    driver: fake
  copia: *fake
  copia-merge:
    <<: *fake
defaults:
  engine: fake
tasks:
  driver: folder
codebase:
  path: .
`
	cfg := parseUnknownKeysConfig(t, document)
	if warnings := unknownKeyWarnings(cfg); len(warnings) != 0 {
		t.Fatalf("alias/merge gerou avisos: %v", warnings)
	}
	if cfg.Engines["copia"].Driver != "fake" {
		t.Fatalf("alias não decodificado: %+v", cfg.Engines["copia"])
	}
	if cfg.Engines["copia-merge"].Driver != "fake" {
		t.Fatalf("merge não decodificado: %+v", cfg.Engines["copia-merge"])
	}
}

func TestParseBytesUnknownKeyWarningOrder(t *testing.T) {
	document := unknownKeysEngineBase + `tasks:
  driver: folder
codebase:
  path: .
primeira_chave: x
segunda_chave: y
`
	cfg := parseUnknownKeysConfig(t, document)
	got := unknownKeyWarnings(cfg)
	want := []string{
		"chave desconhecida em primeira_chave",
		"chave desconhecida em segunda_chave",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ordem = %v; want %v", got, want)
	}
}

func TestParseBytesEmptyAndNullDocumentNoUnknownKeyWarnings(t *testing.T) {
	for name, document := range map[string]string{
		"vazio": "",
		"nulo":  "null\n",
	} {
		t.Run(name, func(t *testing.T) {
			cfg := parseUnknownKeysConfig(t, document)
			if warnings := unknownKeyWarnings(cfg); len(warnings) != 0 {
				t.Fatalf("documento %s gerou avisos: %v", name, warnings)
			}
		})
	}
}

func TestParseBytesMalformedYAMLStillFails(t *testing.T) {
	if _, err := ParseBytes(t.TempDir(), []byte("tasks: [\n")); err == nil {
		t.Fatal("YAML malformado deveria falhar")
	}
}
