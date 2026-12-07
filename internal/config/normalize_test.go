package config

import (
	"reflect"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func loadBody(t *testing.T, body string) (*Config, error) {
	t.Helper()
	root := writeConfig(t, body)
	return Load(root, "")
}

func mustLoadBody(t *testing.T, body string) *Config {
	t.Helper()
	cfg, err := loadBody(t, body)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	return cfg
}

func hasWarning(cfg *Config, substr string) bool {
	for _, warning := range cfg.Warnings {
		if strings.Contains(warning, substr) {
			return true
		}
	}
	return false
}

func warningsMatching(cfg *Config, substr string) []string {
	var result []string
	for _, warning := range cfg.Warnings {
		if strings.Contains(warning, substr) {
			result = append(result, warning)
		}
	}
	return result
}

const minimalEngines = `engines:
  fake: {driver: fake}
defaults:
  engine: fake
`

func TestConfigAcceptsTasksCodebaseDeliveryMode(t *testing.T) {
	cfg := mustLoadBody(t, minimalEngines+`tasks:
  driver: github
  repo: owner/name
codebase:
  path: ../app
  remote: origin
  branch: main
  test_commands: ["go test ./..."]
delivery:
  mode: pr
  merge: delegated
`)
	if cfg.Tasks == nil {
		t.Fatal("Tasks nil")
	}
	if cfg.Tasks.Driver != "github" || cfg.Tasks.Repo != "owner/name" {
		t.Fatalf("Tasks = %+v", cfg.Tasks)
	}
	if cfg.Codebase.Path != "../app" || cfg.Codebase.Remote != "origin" || cfg.Codebase.Branch != "main" {
		t.Fatalf("Codebase = %+v", cfg.Codebase)
	}
	if !reflect.DeepEqual(cfg.Codebase.TestCommands, []string{"go test ./..."}) {
		t.Fatalf("TestCommands = %v", cfg.Codebase.TestCommands)
	}
	if cfg.Delivery.Mode != "pr" {
		t.Fatalf("delivery.mode = %q", cfg.Delivery.Mode)
	}
	if len(cfg.Sources) != 1 {
		t.Fatalf("sources = %d", len(cfg.Sources))
	}
	if cfg.DefaultSource != "github" {
		t.Fatalf("default_source = %q", cfg.DefaultSource)
	}
}

func TestMigrationSingleSourceToTasks(t *testing.T) {
	cfg := mustLoadBody(t, minimalEngines+`sources:
  folder:
    driver: folder
    path: ./inbox
default_source: folder
`)
	if len(cfg.Sources) != 1 {
		t.Fatalf("sources = %d", len(cfg.Sources))
	}
	if cfg.Sources["folder"].Path != "./inbox" {
		t.Fatalf("source = %+v", cfg.Sources["folder"])
	}
	if cfg.Tasks == nil || cfg.Tasks.Driver != "folder" || cfg.Tasks.Path != "./inbox" {
		t.Fatalf("tasks = %+v", cfg.Tasks)
	}
	if cfg.DefaultSource != "folder" {
		t.Fatalf("default_source = %q", cfg.DefaultSource)
	}
	if !hasWarning(cfg, `sources é legado; migrado para tasks (source "folder")`) {
		t.Fatalf("warnings = %v", cfg.Warnings)
	}
	if !hasWarning(cfg, "default_source é legado") {
		t.Fatalf("warnings = %v", cfg.Warnings)
	}
}

func TestMigrationSingleSourcePreservesAlias(t *testing.T) {
	cfg := mustLoadBody(t, minimalEngines+`sources:
  alias:
    driver: folder
`)
	if len(cfg.Sources) != 1 {
		t.Fatalf("sources = %d", len(cfg.Sources))
	}
	if _, ok := cfg.Sources["alias"]; !ok {
		t.Fatalf("source alias ausente: %+v", cfg.Sources)
	}
	if cfg.DefaultSource != "alias" {
		t.Fatalf("default_source = %q", cfg.DefaultSource)
	}
	if cfg.Tasks == nil || cfg.Tasks.Driver != "folder" {
		t.Fatalf("tasks = %+v", cfg.Tasks)
	}
	if !cfg.Tasks.WriteBackEnabled() {
		t.Fatal("write_back default deveria ser true")
	}
	if cfg.Tasks.Path != "./tasks" || cfg.Tasks.DoneDir != "./tasks/done" || cfg.Tasks.FailedDir != "./tasks/failed" {
		t.Fatalf("defaults não espelhados em Tasks: %+v", cfg.Tasks)
	}
	if !hasWarning(cfg, `sources é legado; migrado para tasks (source "alias")`) {
		t.Fatalf("warnings = %v", cfg.Warnings)
	}
	if hasWarning(cfg, "default_source") {
		t.Fatalf("default_source vazio não deveria avisar: %v", cfg.Warnings)
	}
}

func TestMigrationRejectsMultipleSources(t *testing.T) {
	body := minimalEngines + `sources:
  folder: {driver: folder}
  github: {driver: github}
`
	if _, err := ParseBytes(t.TempDir(), []byte(body)); err == nil {
		t.Fatal("ParseBytes deveria rejeitar múltiplas sources")
	} else if !strings.Contains(err.Error(), "sources com 2 itens; um root = um tasks") {
		t.Fatalf("erro = %v", err)
	}
	root := writeConfig(t, body)
	_, err := Load(root, "")
	if err == nil {
		t.Fatal("Load deveria rejeitar múltiplas sources")
	}
	if !strings.Contains(err.Error(), "sources com 2 itens; um root = um tasks") {
		t.Fatalf("erro = %v", err)
	}
}

func TestMigrationRejectsTasksAndSources(t *testing.T) {
	body := minimalEngines + `tasks:
  driver: folder
  path: ./tasks
sources:
  github:
    driver: github
    repo: owner/name
`
	_, err := ParseBytes(t.TempDir(), []byte(body))
	if err == nil {
		t.Fatal("esperava erro de ambiguidade")
	}
	if !strings.Contains(err.Error(), "config ambíguo: tasks e sources definidos") {
		t.Fatalf("erro = %v", err)
	}
}

func TestNormalizeAcceptsOwnProjection(t *testing.T) {
	body := minimalEngines + `tasks:
  driver: folder
  path: ./tasks
sources:
  folder:
    driver: folder
    path: ./tasks
`
	cfg, err := ParseBytes(t.TempDir(), []byte(body))
	if err != nil {
		t.Fatalf("projeção própria deveria ser aceita: %v", err)
	}
	if cfg.DefaultSource != "folder" {
		t.Fatalf("default_source = %q", cfg.DefaultSource)
	}
	if cfg.Tasks == nil || cfg.Tasks.Path != "./tasks" {
		t.Fatalf("tasks = %+v", cfg.Tasks)
	}

	// sources: {} é equivalente a ausente.
	emptyBody := minimalEngines + `tasks:
  driver: folder
sources: {}
`
	if _, err := ParseBytes(t.TempDir(), []byte(emptyBody)); err != nil {
		t.Fatalf("sources vazio não deveria ser ambiguidade: %v", err)
	}

	// Projeção com default_source igual à chave também é aceita.
	explicitBody := body + "default_source: folder\n"
	if _, err := ParseBytes(t.TempDir(), []byte(explicitBody)); err != nil {
		t.Fatalf("projeção com default_source deveria ser aceita: %v", err)
	}
}

func TestMigrationDefaultSourceDivergence(t *testing.T) {
	cases := []struct {
		name    string
		body    string
		wantMsg string
	}{
		{
			name: "tasks diverge",
			body: minimalEngines + `tasks:
  driver: folder
default_source: github
`,
			wantMsg: `default_source "github" não corresponde ao tasks "folder"`,
		},
		{
			name: "sources legado diverge",
			body: minimalEngines + `sources:
  alias:
    driver: folder
default_source: folder
`,
			wantMsg: `default_source "folder" não corresponde ao tasks "alias"`,
		},
		{
			name: "sem tasks nem sources diverge",
			body: minimalEngines + `default_source: github
`,
			wantMsg: `default_source "github" não corresponde ao tasks "folder"`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ParseBytes(t.TempDir(), []byte(tc.body))
			if err == nil {
				t.Fatal("esperava erro de divergência")
			}
			if !strings.Contains(err.Error(), tc.wantMsg) {
				t.Fatalf("erro = %v; esperado %q", err, tc.wantMsg)
			}
		})
	}
}

func TestMigrationDefaultSourceRedundantWarns(t *testing.T) {
	t.Run("sources legado igual", func(t *testing.T) {
		cfg := mustLoadBody(t, minimalEngines+`sources:
  alias:
    driver: folder
default_source: alias
`)
		if !hasWarning(cfg, `default_source é legado; o tasks deste root é "alias"`) {
			t.Fatalf("warnings = %v", cfg.Warnings)
		}
	})
	t.Run("tasks igual", func(t *testing.T) {
		cfg := mustLoadBody(t, minimalEngines+`tasks:
  driver: folder
default_source: folder
`)
		if !hasWarning(cfg, `default_source é legado; o tasks deste root é "folder"`) {
			t.Fatalf("warnings = %v", cfg.Warnings)
		}
	})
	t.Run("vazio não avisa", func(t *testing.T) {
		cfg := mustLoadBody(t, minimalEngines+`tasks:
  driver: folder
`)
		if hasWarning(cfg, "default_source") {
			t.Fatalf("warnings = %v", cfg.Warnings)
		}
	})
}

func TestMigrationMissingTasksUsesFolder(t *testing.T) {
	cfg := mustLoadBody(t, minimalEngines)
	if cfg.Tasks == nil {
		t.Fatal("Tasks nil")
	}
	if cfg.DefaultSource != "folder" {
		t.Fatalf("default_source = %q", cfg.DefaultSource)
	}
	if _, ok := cfg.Sources["folder"]; !ok || len(cfg.Sources) != 1 {
		t.Fatalf("sources = %+v", cfg.Sources)
	}
	if !hasWarning(cfg, "tasks ausente; usando driver folder") {
		t.Fatalf("warnings = %v", cfg.Warnings)
	}
}

func TestLoadWithoutFileWarnsMissingTasks(t *testing.T) {
	cfg, err := Load(t.TempDir(), "")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	matches := warningsMatching(cfg, "tasks ausente; usando driver folder")
	if len(matches) != 1 {
		t.Fatalf("warnings de tasks = %v", matches)
	}
	if hasWarning(cfg, "default_source") {
		t.Fatalf("default_source vazio não deveria avisar: %v", cfg.Warnings)
	}
	if cfg.Tasks == nil || cfg.DefaultSource != "folder" {
		t.Fatalf("tasks/default_source = %+v / %q", cfg.Tasks, cfg.DefaultSource)
	}
}

func TestCodebaseSynthesisPrecedence(t *testing.T) {
	cases := []struct {
		name       string
		body       string
		wantPath   string
		wantOrigin string
	}{
		{
			name: "tasks.repo_path vence",
			body: minimalEngines + `tasks:
  driver: folder
  repo_path: ../app
workspace:
  default_repo: ../other
`,
			wantPath:   "../app",
			wantOrigin: "tasks.repo_path",
		},
		{
			name: "workspace.default_repo",
			body: minimalEngines + `tasks:
  driver: folder
workspace:
  default_repo: ../other
`,
			wantPath:   "../other",
			wantOrigin: "workspace.default_repo",
		},
		{
			name:       "default",
			body:       minimalEngines + "tasks:\n  driver: folder\n",
			wantPath:   ".",
			wantOrigin: "default",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := mustLoadBody(t, tc.body)
			if cfg.Codebase.Path != tc.wantPath {
				t.Fatalf("codebase.path = %q, esperado %q", cfg.Codebase.Path, tc.wantPath)
			}
			want := `codebase ausente; usando path "` + tc.wantPath + `" (origem ` + tc.wantOrigin + `)`
			if !hasWarning(cfg, want) {
				t.Fatalf("warnings = %v; esperado %q", cfg.Warnings, want)
			}
		})
	}
}

func TestCodebaseExplicitWinsWithWarning(t *testing.T) {
	cfg := mustLoadBody(t, minimalEngines+`tasks:
  driver: folder
  repo_path: ../app
codebase:
  path: " ../other "
`)
	if cfg.Codebase.Path != "../other" {
		t.Fatalf("codebase.path = %q", cfg.Codebase.Path)
	}
	want := `codebase.path "../other" diverge de "../app" (origem tasks.repo_path); usando codebase.path`
	if !hasWarning(cfg, want) {
		t.Fatalf("warnings = %v; esperado %q", cfg.Warnings, want)
	}

	equal := mustLoadBody(t, minimalEngines+`tasks:
  driver: folder
  repo_path: ../app
codebase:
  path: ../app
`)
	if hasWarning(equal, "codebase.path") {
		t.Fatalf("path igual não deveria avisar: %v", equal.Warnings)
	}

	missingPath := mustLoadBody(t, minimalEngines+`tasks:
  driver: folder
  repo_path: ../app
codebase:
  remote: origin
`)
	if missingPath.Codebase.Path != "../app" {
		t.Fatalf("codebase.path = %q", missingPath.Codebase.Path)
	}
	if !hasWarning(missingPath, `codebase.path ausente; usando "../app" (origem tasks.repo_path)`) {
		t.Fatalf("warnings = %v", missingPath.Warnings)
	}
}

func TestWorkspaceTestCommandsAlias(t *testing.T) {
	t.Run("só legado copia", func(t *testing.T) {
		cfg := mustLoadBody(t, minimalEngines+`tasks:
  driver: folder
codebase:
  path: .
workspace:
  test_commands: ["go test ./..."]
`)
		if !reflect.DeepEqual(cfg.Codebase.TestCommands, []string{"go test ./..."}) {
			t.Fatalf("codebase.test_commands = %v", cfg.Codebase.TestCommands)
		}
		if cfg.Workspace.TestCommands != nil {
			t.Fatalf("workspace.test_commands deveria ser limpo: %v", cfg.Workspace.TestCommands)
		}
		if !hasWarning(cfg, "workspace.test_commands é legado; use codebase.test_commands") {
			t.Fatalf("warnings = %v", cfg.Warnings)
		}
	})

	t.Run("codebase vence", func(t *testing.T) {
		cfg := mustLoadBody(t, minimalEngines+`tasks:
  driver: folder
codebase:
  path: .
  test_commands: ["true"]
workspace:
  test_commands: ["false"]
`)
		if !reflect.DeepEqual(cfg.Codebase.TestCommands, []string{"true"}) {
			t.Fatalf("codebase.test_commands = %v", cfg.Codebase.TestCommands)
		}
		if cfg.Workspace.TestCommands != nil {
			t.Fatalf("workspace.test_commands deveria ser limpo: %v", cfg.Workspace.TestCommands)
		}
		if !hasWarning(cfg, "workspace.test_commands difere de codebase.test_commands; codebase.test_commands vence") {
			t.Fatalf("warnings = %v", cfg.Warnings)
		}
	})

	t.Run("iguais sem warning", func(t *testing.T) {
		cfg := mustLoadBody(t, minimalEngines+`tasks:
  driver: folder
codebase:
  path: .
  test_commands: ["true"]
workspace:
  test_commands: ["true"]
`)
		if cfg.Workspace.TestCommands != nil {
			t.Fatalf("workspace.test_commands deveria ser limpo: %v", cfg.Workspace.TestCommands)
		}
		if hasWarning(cfg, "test_commands") {
			t.Fatalf("warnings = %v", cfg.Warnings)
		}
	})
}

func TestDeliveryPRMigration(t *testing.T) {
	cases := []struct {
		name        string
		body        string
		wantMode    string
		wantWarning string
	}{
		{name: "pr true", body: "delivery:\n  pr: true\n", wantMode: "pr", wantWarning: `delivery.pr é legado; use delivery.mode (derivado "pr")`},
		{name: "pr false", body: "delivery:\n  pr: false\n", wantMode: "local", wantWarning: `delivery.pr é legado; use delivery.mode (derivado "local")`},
		{name: "ausente", body: "", wantMode: "auto"},
		{name: "mode explícito normalizado", body: "delivery:\n  mode: \" PR \"\n", wantMode: "pr"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := mustLoadBody(t, minimalEngines+"tasks:\n  driver: folder\n"+tc.body)
			if cfg.Delivery.Mode != tc.wantMode {
				t.Fatalf("mode = %q, esperado %q", cfg.Delivery.Mode, tc.wantMode)
			}
			if tc.wantWarning == "" {
				if hasWarning(cfg, "delivery.") {
					t.Fatalf("warnings = %v", cfg.Warnings)
				}
				return
			}
			if !hasWarning(cfg, tc.wantWarning) {
				t.Fatalf("warnings = %v; esperado %q", cfg.Warnings, tc.wantWarning)
			}
		})
	}

	cfg := mustLoadBody(t, minimalEngines+"tasks:\n  driver: folder\ndelivery:\n  pr: true\n")
	if cfg.Delivery.PR == nil || !*cfg.Delivery.PR {
		t.Fatal("delivery.pr não deveria ser apagado")
	}
}

func TestDeliveryModeExplicitWins(t *testing.T) {
	consistent := mustLoadBody(t, minimalEngines+`tasks:
  driver: folder
delivery:
  mode: pr
  pr: true
`)
	if consistent.Delivery.Mode != "pr" {
		t.Fatalf("mode = %q", consistent.Delivery.Mode)
	}
	if hasWarning(consistent, "delivery.") {
		t.Fatalf("modo consistente não deveria avisar: %v", consistent.Warnings)
	}

	conflict := mustLoadBody(t, minimalEngines+`tasks:
  driver: folder
delivery:
  mode: local
  pr: true
`)
	if conflict.Delivery.Mode != "local" {
		t.Fatalf("mode = %q", conflict.Delivery.Mode)
	}
	if conflict.Delivery.PR == nil || !*conflict.Delivery.PR {
		t.Fatal("delivery.pr não deveria ser apagado")
	}
	if !hasWarning(conflict, `delivery.mode "local" conflita com delivery.pr; modo explícito vence (gate atual inalterado)`) {
		t.Fatalf("warnings = %v", conflict.Warnings)
	}
}

func TestDeliveryModeValidation(t *testing.T) {
	_, err := ParseBytes(t.TempDir(), []byte(minimalEngines+`tasks:
  driver: folder
delivery:
  mode: bogus
`))
	if err == nil {
		t.Fatal("esperava erro de mode inválido")
	}
	if !strings.Contains(err.Error(), `delivery.mode inválido "bogus" (use auto, pr, local ou none)`) {
		t.Fatalf("erro = %v", err)
	}
}

func TestNormalizeIdempotent(t *testing.T) {
	cfg := mustLoadBody(t, minimalEngines+`sources:
  alias:
    driver: folder
workspace:
  test_commands: ["true"]
delivery:
  pr: false
`)
	firstSources := copySources(cfg.Sources)
	firstTasks := *cfg.Tasks
	firstCodebase := cfg.Codebase
	firstMode := cfg.Delivery.Mode
	firstDefault := cfg.DefaultSource
	firstWarnings := append([]string(nil), cfg.Warnings...)

	for i := 0; i < 2; i++ {
		if err := cfg.Normalize(); err != nil {
			t.Fatalf("Normalize #%d: %v", i+2, err)
		}
	}
	if !reflect.DeepEqual(cfg.Sources, firstSources) {
		t.Fatalf("sources mudou: %+v -> %+v", firstSources, cfg.Sources)
	}
	if !reflect.DeepEqual(*cfg.Tasks, firstTasks) {
		t.Fatalf("tasks mudou: %+v -> %+v", firstTasks, *cfg.Tasks)
	}
	if !reflect.DeepEqual(cfg.Codebase, firstCodebase) {
		t.Fatalf("codebase mudou: %+v -> %+v", firstCodebase, cfg.Codebase)
	}
	if cfg.Delivery.Mode != firstMode {
		t.Fatalf("mode mudou: %q -> %q", firstMode, cfg.Delivery.Mode)
	}
	if cfg.DefaultSource != firstDefault {
		t.Fatalf("default_source mudou: %q -> %q", firstDefault, cfg.DefaultSource)
	}
	if !reflect.DeepEqual(cfg.Warnings, firstWarnings) {
		t.Fatalf("warnings mudaram: %v -> %v", firstWarnings, cfg.Warnings)
	}
}

func TestNormalizeWithoutLoader(t *testing.T) {
	cfg := &Config{
		Root: t.TempDir(),
		Sources: map[string]SourceConfig{
			"folder": {Driver: "folder", Path: "./tasks"},
		},
	}
	if err := cfg.Normalize(); err != nil {
		t.Fatalf("Normalize: %v", err)
	}
	if cfg.DefaultSource != "folder" {
		t.Fatalf("default_source = %q", cfg.DefaultSource)
	}
	if cfg.Tasks == nil {
		t.Fatal("Tasks nil")
	}
	if cfg.Codebase.Path != "." {
		t.Fatalf("codebase.path = %q", cfg.Codebase.Path)
	}
	if cfg.Delivery.Mode != "auto" {
		t.Fatalf("mode = %q", cfg.Delivery.Mode)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
}

func TestNormalizeFastPathStillAppliesCodebaseAndDelivery(t *testing.T) {
	body := minimalEngines + `tasks:
  driver: folder
  path: ./tasks
sources:
  folder:
    driver: folder
    path: ./tasks
delivery:
  pr: true
`
	cfg, err := ParseBytes(t.TempDir(), []byte(body))
	if err != nil {
		t.Fatalf("ParseBytes: %v", err)
	}
	if cfg.Codebase.Path != "." {
		t.Fatalf("codebase.path = %q", cfg.Codebase.Path)
	}
	if !hasWarning(cfg, "codebase ausente") {
		t.Fatalf("warnings = %v", cfg.Warnings)
	}
	if cfg.Delivery.Mode != "pr" {
		t.Fatalf("mode = %q", cfg.Delivery.Mode)
	}
	if !hasWarning(cfg, "delivery.pr é legado") {
		t.Fatalf("warnings = %v", cfg.Warnings)
	}

	sources := copySources(cfg.Sources)
	tasks := *cfg.Tasks
	codebase := cfg.Codebase
	mode := cfg.Delivery.Mode
	warnings := append([]string(nil), cfg.Warnings...)
	if err := cfg.Normalize(); err != nil {
		t.Fatalf("segunda Normalize: %v", err)
	}
	if !reflect.DeepEqual(cfg.Sources, sources) || !reflect.DeepEqual(*cfg.Tasks, tasks) {
		t.Fatal("sources/tasks mudaram na segunda normalização")
	}
	if !reflect.DeepEqual(cfg.Codebase, codebase) || cfg.Delivery.Mode != mode {
		t.Fatal("codebase/mode mudaram na segunda normalização")
	}
	if !reflect.DeepEqual(cfg.Warnings, warnings) {
		t.Fatalf("warnings duplicados: %v -> %v", warnings, cfg.Warnings)
	}
}

func TestNormalizeLegacyAliasTwice(t *testing.T) {
	cfg, err := ParseBytes(t.TempDir(), []byte(minimalEngines+`sources:
  alias:
    driver: folder
`))
	if err != nil {
		t.Fatalf("ParseBytes: %v", err)
	}
	if cfg.DefaultSource != "alias" {
		t.Fatalf("default_source = %q", cfg.DefaultSource)
	}
	if cfg.Tasks == nil || cfg.Tasks.Driver != "folder" {
		t.Fatalf("tasks = %+v", cfg.Tasks)
	}
	sources := copySources(cfg.Sources)
	tasks := *cfg.Tasks
	if err := cfg.Normalize(); err != nil {
		t.Fatalf("segunda Normalize: %v", err)
	}
	if !reflect.DeepEqual(cfg.Sources, sources) {
		t.Fatalf("sources mudou: %+v -> %+v", sources, cfg.Sources)
	}
	if !reflect.DeepEqual(*cfg.Tasks, tasks) {
		t.Fatalf("tasks mudou: %+v -> %+v", tasks, *cfg.Tasks)
	}
	if cfg.DefaultSource != "alias" {
		t.Fatalf("default_source = %q", cfg.DefaultSource)
	}
}

func TestNormalizeWithoutTasksMaterializesFolder(t *testing.T) {
	cfg := &Config{Root: t.TempDir()}
	for i := 0; i < 2; i++ {
		if err := cfg.Normalize(); err != nil {
			t.Fatalf("Normalize #%d: %v", i+1, err)
		}
	}
	if _, ok := cfg.Sources["folder"]; !ok || len(cfg.Sources) != 1 {
		t.Fatalf("sources = %+v", cfg.Sources)
	}
	if cfg.DefaultSource != "folder" {
		t.Fatalf("default_source = %q", cfg.DefaultSource)
	}
	if cfg.Tasks == nil {
		t.Fatal("Tasks nil")
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	if len(warningsMatching(cfg, "tasks ausente; usando driver folder")) != 1 {
		t.Fatalf("warnings = %v", cfg.Warnings)
	}
}

func TestValidateRequiresSingleSource(t *testing.T) {
	cfg := baseValidConfig()
	cfg.Sources = map[string]SourceConfig{}
	cfg.DefaultSource = ""
	err := cfg.Validate()
	if err == nil || !strings.Contains(err.Error(), "esperava exatamente 1 source, encontrados 0") {
		t.Fatalf("erro = %v", err)
	}

	cfg = baseValidConfig()
	cfg.Sources["github"] = SourceConfig{Driver: "github"}
	err = cfg.Validate()
	if err == nil || !strings.Contains(err.Error(), "esperava exatamente 1 source, encontrados 2") {
		t.Fatalf("erro = %v", err)
	}
}

func TestApplyDefaultsDoesNotInjectFolder(t *testing.T) {
	cfg := &Config{Sources: map[string]SourceConfig{"github": {Driver: "github"}}}
	cfg.applyDefaults()
	if _, ok := cfg.Sources["folder"]; ok {
		t.Fatalf("folder não deveria ser injetado: %+v", cfg.Sources)
	}
	if len(cfg.Sources) != 1 || cfg.DefaultSource != "github" {
		t.Fatalf("sources/default = %+v / %q", cfg.Sources, cfg.DefaultSource)
	}

	withTasks := &Config{Tasks: &SourceConfig{Driver: "github"}}
	withTasks.applyDefaults()
	if _, ok := withTasks.Sources["folder"]; ok {
		t.Fatalf("folder não deveria ser injetado: %+v", withTasks.Sources)
	}
	if _, ok := withTasks.Sources["github"]; !ok || withTasks.DefaultSource != "github" {
		t.Fatalf("sources/default = %+v / %q", withTasks.Sources, withTasks.DefaultSource)
	}
}

func TestApplyDefaultsMaterializesFromTasks(t *testing.T) {
	cfg := &Config{Tasks: &SourceConfig{Driver: "github", Repo: "owner/name"}}
	cfg.applyDefaults()
	if len(cfg.Sources) != 1 {
		t.Fatalf("sources = %+v", cfg.Sources)
	}
	if got := cfg.Sources["github"]; got.Repo != "owner/name" {
		t.Fatalf("source = %+v", got)
	}
	if cfg.DefaultSource != "github" {
		t.Fatalf("default_source = %q", cfg.DefaultSource)
	}

	blank := &Config{Tasks: &SourceConfig{}}
	blank.applyDefaults()
	if _, ok := blank.Sources["folder"]; !ok || blank.DefaultSource != "folder" {
		t.Fatalf("sources/default = %+v / %q", blank.Sources, blank.DefaultSource)
	}
	if blank.Sources["folder"].Path != "./tasks" {
		t.Fatalf("path = %q", blank.Sources["folder"].Path)
	}
}

func TestSourceConfigLookupAllowsMultipleSources(t *testing.T) {
	cfg := &Config{
		DefaultSource: "folder",
		Sources: map[string]SourceConfig{
			"folder": {Driver: "folder"},
			"github": {Driver: "github"},
		},
	}
	if _, err := cfg.SourceConfig("github"); err != nil {
		t.Fatalf("SourceConfig(github): %v", err)
	}
	got, err := cfg.SourceConfig("")
	if err != nil {
		t.Fatalf("SourceConfig(vazio): %v", err)
	}
	if got.Driver != "folder" {
		t.Fatalf("SourceConfig(vazio) = %+v", got)
	}
	if _, err := cfg.SourceConfig("nope"); err == nil {
		t.Fatal("SourceConfig(nope) deveria falhar")
	}
}

func TestSourceAliasStrict(t *testing.T) {
	multiple := &Config{
		DefaultSource: "folder",
		Sources: map[string]SourceConfig{
			"folder": {Driver: "folder"},
			"github": {Driver: "github"},
		},
	}
	if _, err := multiple.SourceAlias(""); err == nil || !strings.Contains(err.Error(), "esperava exatamente 1 source, encontrados 2") {
		t.Fatalf("erro = %v", err)
	}

	cfg := &Config{
		DefaultSource: "folder",
		Sources:       map[string]SourceConfig{"folder": {Driver: "folder"}},
	}
	resolved, err := cfg.SourceAlias("")
	if err != nil || resolved != "folder" {
		t.Fatalf("SourceAlias(vazio) = %q, %v", resolved, err)
	}
	resolved, err = cfg.SourceAlias("folder")
	if err != nil || resolved != "folder" {
		t.Fatalf("SourceAlias(folder) = %q, %v", resolved, err)
	}
	_, err = cfg.SourceAlias("nope")
	if err == nil || !strings.Contains(err.Error(), `fonte "nope" não existe; o tasks deste root é "folder"`) {
		t.Fatalf("erro = %v", err)
	}
}

func TestDefaultConfigYAMLNoMigrationWarnings(t *testing.T) {
	cfg, err := ParseBytes(t.TempDir(), []byte(DefaultConfigYAML))
	if err != nil {
		t.Fatalf("ParseBytes: %v", err)
	}
	if len(cfg.Warnings) != 0 {
		t.Fatalf("warnings = %v", cfg.Warnings)
	}
	if cfg.Tasks == nil || cfg.Tasks.Driver != "folder" {
		t.Fatalf("tasks = %+v", cfg.Tasks)
	}
	if cfg.Codebase.Path != "." {
		t.Fatalf("codebase.path = %q", cfg.Codebase.Path)
	}
	if cfg.Delivery.Mode != "local" {
		t.Fatalf("mode = %q", cfg.Delivery.Mode)
	}

	var raw map[string]any
	if err := yaml.Unmarshal([]byte(DefaultConfigYAML), &raw); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	for _, key := range []string{"sources", "default_source"} {
		if _, ok := raw[key]; ok {
			t.Fatalf("%s não deveria existir no default", key)
		}
	}
	if _, ok := raw["tasks"]; !ok {
		t.Fatal("tasks ausente no default")
	}
	if _, ok := raw["codebase"]; !ok {
		t.Fatal("codebase ausente no default")
	}
	deliveryRaw, ok := raw["delivery"].(map[string]any)
	if !ok {
		t.Fatal("delivery ausente no default")
	}
	if _, ok := deliveryRaw["pr"]; ok {
		t.Fatal("delivery.pr não deveria existir no default")
	}
	if deliveryRaw["mode"] != "local" {
		t.Fatalf("delivery.mode = %v", deliveryRaw["mode"])
	}
	workspaceRaw, ok := raw["workspace"].(map[string]any)
	if !ok {
		t.Fatal("workspace ausente no default")
	}
	if _, ok := workspaceRaw["test_commands"]; ok {
		t.Fatal("workspace.test_commands não deveria existir no default")
	}
}

func copySources(sources map[string]SourceConfig) map[string]SourceConfig {
	result := make(map[string]SourceConfig, len(sources))
	for key, value := range sources {
		result[key] = value
	}
	return result
}
