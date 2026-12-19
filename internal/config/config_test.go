package config

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestLoadDefaults(t *testing.T) {
	cfg, err := Load(t.TempDir(), "")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Defaults.Engine != "opencode" {
		t.Fatalf("engine padrão = %q", cfg.Defaults.Engine)
	}
	if cfg.Defaults.Timeout.Std() != 30*time.Minute {
		t.Fatalf("timeout = %v", cfg.Defaults.Timeout.Std())
	}
	if cfg.Telemetry.Provider != "noop" {
		t.Fatalf("telemetria = %q", cfg.Telemetry.Provider)
	}
	if cfg.Defaults.Workers != 2 {
		t.Fatalf("workers = %d", cfg.Defaults.Workers)
	}
	if cfg.Defaults.Interval.Std() != time.Minute {
		t.Fatalf("interval = %v", cfg.Defaults.Interval.Std())
	}
	if cfg.Defaults.ClaimTTL.Std() != 2*time.Hour {
		t.Fatalf("claim_ttl = %v", cfg.Defaults.ClaimTTL.Std())
	}
	if cfg.Workspace.MaxTestConcurrency != 1 {
		t.Fatalf("max_test_concurrency = %d", cfg.Workspace.MaxTestConcurrency)
	}
	if cfg.DefaultSource != "folder" {
		t.Fatalf("fonte padrão = %q", cfg.DefaultSource)
	}
	if cfg.Tasks == nil {
		t.Fatal("tasks deveria ser materializado")
	}
	if cfg.Codebase.Path != "." {
		t.Fatalf("codebase.path = %q", cfg.Codebase.Path)
	}
	if len(cfg.Sources) != 1 {
		t.Fatalf("sources = %d, esperado 1", len(cfg.Sources))
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	wantWarning := "tasks ausente; usando driver folder"
	found := false
	for _, warning := range cfg.Warnings {
		if warning == wantWarning {
			found = true
		}
	}
	if !found {
		t.Fatalf("warnings = %v; esperado %q", cfg.Warnings, wantWarning)
	}
	if cfg.Workspace.GateModeFor("spec") != GateAuto {
		t.Fatalf("gate spec = %s, esperado auto", cfg.Workspace.GateModeFor("spec"))
	}
	if cfg.Workspace.GateModeFor("intake") != GatePolicy {
		t.Fatalf("gate intake = %s, esperado policy", cfg.Workspace.GateModeFor("intake"))
	}
	if cfg.Defaults.MaxGateRounds != 2 {
		t.Fatalf("max_gate_rounds = %d", cfg.Defaults.MaxGateRounds)
	}
	if cfg.Intake.MinDescriptionChars != 10 {
		t.Fatalf("min_description_chars = %d", cfg.Intake.MinDescriptionChars)
	}
}

func TestLoadExpandsEnvAndDurations(t *testing.T) {
	root := t.TempDir()
	t.Setenv("AIW_TEST_ENGINE", "fake")
	t.Setenv("AIW_TEST_HOST", "http://example.test")
	yaml := `engines:
  fake:
    driver: fake
defaults:
  engine: ${AIW_TEST_ENGINE}
  timeout: 5m
  budget_usd: 2.5
telemetry:
  provider: langfuse
  host: ${AIW_TEST_HOST}
  public_key: pk
  secret_key: sk
sources:
  folder:
    driver: folder
default_source: folder
workspace:
  gates:
    spec: false
`
	path := filepath.Join(root, DefaultConfigPath)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(yaml), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(root, "")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Defaults.Engine != "fake" {
		t.Fatalf("engine = %q", cfg.Defaults.Engine)
	}
	if cfg.Defaults.Timeout.Std() != 5*time.Minute {
		t.Fatalf("timeout = %v", cfg.Defaults.Timeout.Std())
	}
	if cfg.Telemetry.Host != "http://example.test" {
		t.Fatalf("host = %q", cfg.Telemetry.Host)
	}
	if cfg.Workspace.GateModeFor("spec") != GateAuto {
		t.Fatal("gate spec false deveria virar auto")
	}
	if cfg.Workspace.GateModeFor("plan") != GateAuto {
		t.Fatal("gate plan ausente deveria ser auto")
	}
}

func TestLoadExplicitInterval(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, DefaultConfigPath)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	yaml := `engines:
  fake:
    driver: fake
defaults:
  engine: fake
  interval: 30s
sources:
  folder:
    driver: folder
default_source: folder
`
	if err := os.WriteFile(path, []byte(yaml), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(root, "")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Defaults.Interval.Std() != 30*time.Second {
		t.Fatalf("interval = %v", cfg.Defaults.Interval.Std())
	}
}

func TestLoadInvalidStageEngine(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, DefaultConfigPath)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	yaml := `engines:
  fake:
    driver: fake
defaults:
  engine: fake
stages:
  review:
    engine: inexistente
sources:
  folder:
    driver: folder
default_source: folder
`
	if err := os.WriteFile(path, []byte(yaml), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(root, ""); err == nil {
		t.Fatal("esperava erro de validação")
	}
}

func TestWriteDefault(t *testing.T) {
	root := t.TempDir()
	path, err := WriteDefault(root, false)
	if err != nil {
		t.Fatalf("WriteDefault: %v", err)
	}
	if _, err := Load(root, ""); err != nil {
		t.Fatalf("Load após WriteDefault: %v", err)
	}
	cfg, err := Load(root, "")
	if err != nil {
		t.Fatalf("Load após WriteDefault: %v", err)
	}
	if len(cfg.Warnings) != 0 {
		t.Fatalf("warnings inesperados no default: %v", cfg.Warnings)
	}
	if _, err := WriteDefault(root, false); err == nil {
		t.Fatal("esperava erro ao sobrescrever sem force")
	}
	if _, err := WriteDefault(root, true); err != nil {
		t.Fatalf("WriteDefault force: %v", err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("config não existe: %v", err)
	}
}

func TestGateModeParsing(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, DefaultConfigPath)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	yaml := `engines:
  fake:
    driver: fake
defaults:
  engine: fake
sources:
  folder:
    driver: folder
default_source: folder
workspace:
  gates:
    intake: policy
    spec: human
    plan: auto
    review: off
`
	if err := os.WriteFile(path, []byte(yaml), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(root, "")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Workspace.GateModeFor("intake") != GatePolicy {
		t.Fatalf("intake = %s", cfg.Workspace.GateModeFor("intake"))
	}
	if cfg.Workspace.GateModeFor("spec") != GateHuman {
		t.Fatalf("spec = %s", cfg.Workspace.GateModeFor("spec"))
	}
	if cfg.Workspace.GateModeFor("plan") != GateAuto {
		t.Fatalf("plan = %s", cfg.Workspace.GateModeFor("plan"))
	}
	if cfg.Workspace.GateModeFor("review") != GateOff {
		t.Fatalf("review = %s", cfg.Workspace.GateModeFor("review"))
	}
}

func TestGateModeInvalid(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, DefaultConfigPath)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	yaml := `engines:
  fake: {driver: fake}
defaults:
  engine: fake
sources:
  folder: {driver: folder}
default_source: folder
workspace:
  gates:
    spec: qualquer
`
	if err := os.WriteFile(path, []byte(yaml), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(root, ""); err == nil {
		t.Fatal("esperava erro para gate inválido")
	}
}

func TestDeliveryMergeValidation(t *testing.T) {
	for _, value := range []string{"manual", "auto", "delegated"} {
		root := t.TempDir()
		path := filepath.Join(root, DefaultConfigPath)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		yaml := `engines:
  fake: {driver: fake}
defaults:
  engine: fake
sources:
  folder: {driver: folder}
default_source: folder
delivery:
  merge: ` + value + "\n"
		if err := os.WriteFile(path, []byte(yaml), 0o644); err != nil {
			t.Fatal(err)
		}
		cfg, err := Load(root, "")
		if err != nil {
			t.Fatalf("merge %q deveria ser válido: %v", value, err)
		}
		if cfg.Delivery.Merge != value {
			t.Fatalf("merge = %q, esperado %q", cfg.Delivery.Merge, value)
		}
	}
	root := t.TempDir()
	path := filepath.Join(root, DefaultConfigPath)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	yaml := `engines:
  fake: {driver: fake}
defaults:
  engine: fake
sources:
  folder: {driver: folder}
default_source: folder
delivery:
  merge: auto_after_approval
`
	if err := os.WriteFile(path, []byte(yaml), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(root, ""); err == nil {
		t.Fatal("auto_after_approval deveria ser rejeitado")
	} else if !strings.Contains(err.Error(), "delivery.merge inválido") || !strings.Contains(err.Error(), "manual, auto ou delegated") {
		t.Fatalf("mensagem inesperada: %v", err)
	}
}

func TestResumePolicyConfigValidation(t *testing.T) {
	load := func(value string) (*Config, error) {
		root := t.TempDir()
		path := filepath.Join(root, DefaultConfigPath)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		yaml := `engines:
  fake: {driver: fake}
defaults:
  engine: fake
sources:
  folder: {driver: folder}
default_source: folder
delivery:
  resume_policy: ` + value + "\n"
		if err := os.WriteFile(path, []byte(yaml), 0o644); err != nil {
			t.Fatal(err)
		}
		return Load(root, "")
	}

	cfg, err := load("")
	if err != nil {
		t.Fatalf("default: %v", err)
	}
	if got := cfg.Delivery.ResumePolicyValue(); got != "refresh" {
		t.Fatalf("default resume_policy = %q, esperado refresh", got)
	}
	for _, value := range []string{"off", "wait", "rerun", "refresh", " REFRESH "} {
		cfg, err := load(strings.TrimSpace(value))
		if err != nil {
			t.Fatalf("resume_policy %q deveria ser válido: %v", value, err)
		}
		want := strings.ToLower(strings.TrimSpace(value))
		if got := cfg.Delivery.ResumePolicyValue(); got != want {
			t.Fatalf("resume_policy %q -> %q", value, got)
		}
	}
	if _, err := load("invalid"); err == nil || !strings.Contains(err.Error(), "delivery.resume_policy inválido") {
		t.Fatalf("esperava erro de validação, obtive %v", err)
	}
}

func baseValidConfig() *Config {
	cfg := &Config{}
	cfg.applyDefaults()
	return cfg
}

func TestValidateCIFixChecksPatterns(t *testing.T) {
	valid := [][]string{
		{"test*"},
		{"[abc]"},
		{"re:^test"},
		{"verify"},
		{""},
	}
	for _, patterns := range valid {
		cfg := baseValidConfig()
		cfg.Delivery.CIFixChecks = patterns
		if err := cfg.Validate(); err != nil {
			t.Errorf("padrões %v deveriam ser válidos: %v", patterns, err)
		}
	}

	invalid := [][]string{{"test["}, {"re:["}}
	for _, patterns := range invalid {
		cfg := baseValidConfig()
		cfg.Delivery.CIFixChecks = patterns
		err := cfg.Validate()
		if err == nil {
			t.Fatalf("padrões %v deveriam ser rejeitados", patterns)
		}
		if !strings.Contains(err.Error(), "delivery.ci_fix_checks") || !strings.Contains(err.Error(), patterns[0]) {
			t.Fatalf("mensagem inesperada: %v", err)
		}
	}
}

func TestValidateCIFixChecksNoMutation(t *testing.T) {
	cfg := baseValidConfig()
	cfg.Delivery.CIFixChecks = []string{"test["}
	before := append([]string(nil), cfg.Delivery.CIFixChecks...)
	if err := cfg.Validate(); err == nil {
		t.Fatal("esperava erro")
	}
	if !reflect.DeepEqual(cfg.Delivery.CIFixChecks, before) {
		t.Fatalf("slice mutado: %v -> %v", before, cfg.Delivery.CIFixChecks)
	}
}

func TestLoadRejectsInvalidCIFixCheck(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, DefaultConfigPath)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	yaml := `engines:
  fake: {driver: fake}
defaults:
  engine: fake
sources:
  folder: {driver: folder}
default_source: folder
delivery:
  ci_fix_checks: ["test["]
`
	if err := os.WriteFile(path, []byte(yaml), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(root, ""); err == nil {
		t.Fatal("esperava erro para ci_fix_checks inválido")
	}
}

func TestMatchCIFixTestFile(t *testing.T) {
	cases := []struct {
		pattern string
		file    string
		want    bool
	}{
		{"internal/engine/fake.go", "internal/engine/fake.go", true},
		{"internal/engine/fake.go", "INTERNAL/ENGINE/FAKE.GO", true},
		{"internal/engine/fake.go", "./internal/engine/fake.go", true},
		{"internal/engine/fake.go", "internal/engine/../engine/fake.go", true},
		{"scripts/*.sh", "scripts/smoke.sh", true},
		{"scripts/*.sh", "scripts/sub/smoke.sh", false},
		{"re:fake", "internal/engine/fake.go", false},
		{"", "internal/engine/fake.go", false},
		{"internal/engine/fake.go", "", false},
		{"scripts/[", "scripts/smoke.sh", false},
	}
	for _, tc := range cases {
		if got := MatchCIFixTestFile(tc.pattern, tc.file); got != tc.want {
			t.Errorf("MatchCIFixTestFile(%q, %q) = %v, esperado %v", tc.pattern, tc.file, got, tc.want)
		}
	}
}

func TestValidateCIFixTestFilesPatterns(t *testing.T) {
	valid := [][]string{
		{"internal/engine/fake.go"},
		{"scripts/*.sh"},
		{""},
	}
	for _, patterns := range valid {
		cfg := baseValidConfig()
		cfg.Delivery.CIFixTestFiles = patterns
		if err := cfg.Validate(); err != nil {
			t.Errorf("padrões %v deveriam ser válidos: %v", patterns, err)
		}
	}

	cfg := baseValidConfig()
	cfg.Delivery.CIFixTestFiles = []string{"scripts/["}
	err := cfg.Validate()
	if err == nil {
		t.Fatal("padrão inválido deveria ser rejeitado")
	}
	if !strings.Contains(err.Error(), "delivery.ci_fix_test_files") || !strings.Contains(err.Error(), "scripts/[") {
		t.Fatalf("mensagem inesperada: %v", err)
	}
}

func TestValidateCIFixTestFilesNoMutation(t *testing.T) {
	cfg := baseValidConfig()
	cfg.Delivery.CIFixTestFiles = []string{"scripts/["}
	before := append([]string(nil), cfg.Delivery.CIFixTestFiles...)
	if err := cfg.Validate(); err == nil {
		t.Fatal("esperava erro")
	}
	if !reflect.DeepEqual(cfg.Delivery.CIFixTestFiles, before) {
		t.Fatalf("slice mutado: %v -> %v", before, cfg.Delivery.CIFixTestFiles)
	}
}

func TestLoadRejectsInvalidCIFixTestFile(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, DefaultConfigPath)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	yaml := `engines:
  fake: {driver: fake}
defaults:
  engine: fake
sources:
  folder: {driver: folder}
default_source: folder
delivery:
  ci_fix_test_files: ["scripts/["]
`
	if err := os.WriteFile(path, []byte(yaml), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(root, ""); err == nil {
		t.Fatal("esperava erro para ci_fix_test_files inválido")
	}
}

func TestDeliveryMergeDefault(t *testing.T) {
	cfg, err := Load(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Delivery.Merge != "manual" {
		t.Fatalf("merge default = %q", cfg.Delivery.Merge)
	}
	if cfg.Delivery.Mode != "auto" {
		t.Fatalf("mode default = %q, esperado auto", cfg.Delivery.Mode)
	}
}

func TestDeliveryPRDefault(t *testing.T) {
	cfg, err := Load(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Delivery.PREnabled() {
		t.Fatal("delivery.pr deveria ser false por padrão")
	}
	if cfg.Delivery.PR != nil {
		t.Fatalf("delivery.pr = %v, esperado nil", *cfg.Delivery.PR)
	}
	if cfg.Delivery.Mode != "auto" {
		t.Fatalf("mode default = %q, esperado auto", cfg.Delivery.Mode)
	}
	enabled := true
	cfg.Delivery.PR = &enabled
	if !cfg.Delivery.PREnabled() {
		t.Fatal("delivery.pr true não foi respeitado")
	}
}

func TestParseBytesExpandsEnvAndValidates(t *testing.T) {
	root := t.TempDir()
	t.Setenv("AIW_PARSE_ENGINE", "fake")
	data := []byte(`engines:
  fake: {driver: fake}
defaults:
  engine: ${AIW_PARSE_ENGINE}
  timeout: 5m
sources:
  folder: {driver: folder}
default_source: folder
`)
	cfg, err := ParseBytes(root, data)
	if err != nil {
		t.Fatalf("ParseBytes: %v", err)
	}
	if cfg.Defaults.Engine != "fake" || cfg.Defaults.Timeout.Std() != 5*time.Minute {
		t.Fatalf("cfg = %+v", cfg)
	}
	if cfg.Root != root {
		t.Fatalf("root = %q", cfg.Root)
	}
	if _, err := os.Stat(filepath.Join(root, DefaultConfigPath)); !os.IsNotExist(err) {
		t.Fatal("ParseBytes não deveria criar arquivo")
	}
}

func TestParseBytesRejectsInvalid(t *testing.T) {
	data := []byte(`engines:
  fake: {driver: fake}
defaults:
  engine: fake
stages:
  review:
    engine: inexistente
sources:
  folder: {driver: folder}
default_source: folder
`)
	if _, err := ParseBytes(t.TempDir(), data); err == nil {
		t.Fatal("esperava erro de validação")
	}
}

func writeConfig(t *testing.T, body string) string {
	t.Helper()
	root := t.TempDir()
	path := filepath.Join(root, DefaultConfigPath)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return root
}

func TestCollectionConfigParsing(t *testing.T) {
	root := writeConfig(t, `sources:
  github:
    driver: github
    repo: owner/repo
    collection:
      owner: manual
      groups: deny
      others: auto
      approval_label: custom:ok
      cache_ttl: 2m
default_source: github
`)
	cfg, err := Load(root, "")
	if err != nil {
		t.Fatal(err)
	}
	collection := cfg.Sources["github"].Collection
	if collection == nil {
		t.Fatal("collection ausente")
	}
	if collection.Owner != "manual" || collection.Groups != "deny" || collection.Others != "auto" {
		t.Fatalf("collection = %+v", collection)
	}
	if collection.ApprovalLabel != "custom:ok" || collection.CacheTTL.Std() != 2*time.Minute {
		t.Fatalf("collection = %+v", collection)
	}
}

func TestCollectionDefaults(t *testing.T) {
	root := writeConfig(t, `sources:
  github:
    driver: github
    repo: owner/repo
    collection: {}
default_source: github
`)
	cfg, err := Load(root, "")
	if err != nil {
		t.Fatal(err)
	}
	collection := cfg.Sources["github"].Collection
	if collection == nil {
		t.Fatal("collection ausente")
	}
	if collection.Owner != "auto" || collection.Groups != "auto" || collection.Others != "auto" {
		t.Fatalf("níveis default = %+v", collection)
	}
	if collection.ApprovalLabel != "aiw:approved" {
		t.Fatalf("approval_label default = %q", collection.ApprovalLabel)
	}
	if collection.CacheTTL.Std() != 5*time.Minute {
		t.Fatalf("cache_ttl default = %v", collection.CacheTTL.Std())
	}
}

func TestCollectionInvalidLevel(t *testing.T) {
	root := writeConfig(t, `sources:
  github:
    driver: github
    repo: owner/repo
    collection:
      others: moderated
default_source: github
`)
	if _, err := Load(root, ""); err == nil {
		t.Fatal("nível inválido deveria falhar")
	}
}

func TestCollectionRejectsNonGitHubDriver(t *testing.T) {
	root := writeConfig(t, `sources:
  folder:
    driver: folder
    collection:
      others: manual
default_source: folder
`)
	if _, err := Load(root, ""); err == nil {
		t.Fatal("collection em driver não-github deveria falhar")
	}
}

func TestCollectionAbsentPreservesLegacy(t *testing.T) {
	root := writeConfig(t, `sources:
  github:
    driver: github
    repo: owner/repo
default_source: github
`)
	cfg, err := Load(root, "")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Sources["github"].Collection != nil {
		t.Fatalf("collection deveria ser nil: %+v", cfg.Sources["github"].Collection)
	}
}

func TestFileHashUsesRawBytes(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	raw := []byte("telemetry:\n  host: ${AIW_HASH_TEST}\n")
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	before, err := FileHash(path)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	if before != hex.EncodeToString(sum[:]) {
		t.Fatalf("hash = %s", before)
	}
	t.Setenv("AIW_HASH_TEST", "http://changed.test")
	after, err := FileHash(path)
	if err != nil {
		t.Fatal(err)
	}
	if before != after {
		t.Fatalf("hash mudou com env: %s != %s", before, after)
	}
}

func TestFileHashMissingFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "missing.yaml")
	hash, err := FileHash(path)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(nil)
	if hash != hex.EncodeToString(sum[:]) {
		t.Fatalf("hash de arquivo ausente = %s", hash)
	}
}

func TestSelfUpdateRepoParsing(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, DefaultConfigPath)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("self_update:\n  repo: ../aiw\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(root, "")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.SelfUpdate.Repo != "../aiw" {
		t.Fatalf("self_update.repo = %q", cfg.SelfUpdate.Repo)
	}
	if got, want := cfg.ResolvePath(cfg.SelfUpdate.Repo), filepath.Join(root, "..", "aiw"); got != want {
		t.Fatalf("ResolvePath = %q, esperado %q", got, want)
	}
}

func TestPromptDirectoryPrecedence(t *testing.T) {
	root := t.TempDir()
	codebasePath, err := filepath.Abs(filepath.Join(root, "app"))
	if err != nil {
		t.Fatal(err)
	}
	other, err := filepath.Abs(filepath.Join(root, "other"))
	if err != nil {
		t.Fatal(err)
	}
	cfg := &Config{
		Root:          root,
		DefaultSource: "github",
		Codebase:      CodebaseConfig{Path: "app"},
		Sources: map[string]SourceConfig{
			"github": {Driver: "github", RepoPath: "../from-source-repo-path"},
			"plain":  {Driver: "folder"},
		},
	}

	rootPrompts := filepath.Join(root, ".aiw", "prompts")
	codebasePrompts := filepath.Join(codebasePath, ".aiw", "prompts")
	otherPrompts := filepath.Join(other, ".aiw", "prompts")

	tests := []struct {
		name string
		cfg  *Config
		repo string
		want string
	}{
		{
			name: "codebase.path relativo vence source.repo_path",
			cfg:  cfg,
			repo: "",
			want: codebasePrompts,
		},
		{
			name: "repo override vence codebase.path",
			cfg:  cfg,
			repo: "other",
			want: otherPrompts,
		},
		{
			name: "repo override absoluto vence",
			cfg:  cfg,
			repo: other,
			want: otherPrompts,
		},
		{
			name: "codebase.path absoluto",
			cfg: &Config{
				Root:     root,
				Codebase: CodebaseConfig{Path: codebasePath},
			},
			repo: "",
			want: codebasePrompts,
		},
		{
			name: "fallback root sem codebase.path",
			cfg: &Config{
				Root:     root,
				Codebase: CodebaseConfig{},
				Sources: map[string]SourceConfig{
					"github": {Driver: "github", RepoPath: "../from-source-repo-path"},
				},
				DefaultSource: "github",
			},
			repo: "",
			want: rootPrompts,
		},
		{
			name: "source sem repo_path cai no root",
			cfg: &Config{
				Root:          root,
				DefaultSource: "plain",
				Sources: map[string]SourceConfig{
					"plain": {Driver: "folder"},
				},
			},
			repo: "",
			want: rootPrompts,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got := test.cfg.PromptDirectory(test.repo)
			if got != test.want {
				t.Fatalf("PromptDirectory(%q) = %q, esperado %q", test.repo, got, test.want)
			}
			if !filepath.IsAbs(got) {
				t.Fatalf("retorno não absoluto: %q", got)
			}
			if !strings.HasSuffix(got, filepath.Join(".aiw", "prompts")) {
				t.Fatalf("retorno não termina em .aiw/prompts: %q", got)
			}
		})
	}
}

func TestParseEnginePricing(t *testing.T) {
	data := []byte(`engines:
  opencode:
    driver: opencode
    pricing:
      opencode-go/deepseek-v4.1-flash:
        input_per_mtok: 0.14
        output_per_mtok: 0.28
      "provider/model#max":
        input_per_mtok: 0.10
        output_per_mtok: 0.20
defaults:
  engine: opencode
sources:
  folder: {driver: folder}
default_source: folder
`)
	cfg, err := ParseBytes(t.TempDir(), data)
	if err != nil {
		t.Fatalf("ParseBytes: %v", err)
	}
	pricing := cfg.Engines["opencode"].Pricing
	got, ok := pricing["opencode-go/deepseek-v4.1-flash"]
	if !ok {
		t.Fatalf("pricing do modelo ausente: %+v", pricing)
	}
	if got.InputPerMTok != 0.14 || got.OutputPerMTok != 0.28 {
		t.Fatalf("pricing = %+v", got)
	}
	withVariant, ok := pricing["provider/model#max"]
	if !ok {
		t.Fatalf("chave com variante ausente: %+v", pricing)
	}
	if withVariant.InputPerMTok != 0.10 || withVariant.OutputPerMTok != 0.20 {
		t.Fatalf("pricing com variante = %+v", withVariant)
	}
}

func TestParseEnginePricingRejectsNegative(t *testing.T) {
	tests := []struct {
		name  string
		body  string
		model string
	}{
		{
			name:  "input negativo",
			body:  "        input_per_mtok: -0.01\n        output_per_mtok: 0.28\n",
			model: "provider/model",
		},
		{
			name:  "output negativo",
			body:  "        input_per_mtok: 0.14\n        output_per_mtok: -1\n",
			model: "provider/model",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			data := []byte(`engines:
  opencode:
    driver: opencode
    pricing:
      ` + tc.model + `:
` + tc.body + `defaults:
  engine: opencode
sources:
  folder: {driver: folder}
default_source: folder
`)
			_, err := ParseBytes(t.TempDir(), data)
			if err == nil {
				t.Fatal("esperava erro de validação para pricing negativo")
			}
			if !strings.Contains(err.Error(), "engines.opencode.pricing."+tc.model) {
				t.Fatalf("erro = %v; esperado mencionar a chave do modelo", err)
			}
			if !strings.Contains(err.Error(), "negativos") {
				t.Fatalf("erro = %v; esperado mencionar negativos", err)
			}
		})
	}
}

func TestParseEnginePricingAllowsZero(t *testing.T) {
	data := []byte(`engines:
  opencode:
    driver: opencode
    pricing:
      provider/model:
        input_per_mtok: 0
        output_per_mtok: 0
defaults:
  engine: opencode
sources:
  folder: {driver: folder}
default_source: folder
`)
	if _, err := ParseBytes(t.TempDir(), data); err != nil {
		t.Fatalf("zero deveria ser permitido: %v", err)
	}
}

func TestParseLinearSourceAssignee(t *testing.T) {
	tests := []struct {
		name string
		yaml string
		want string
	}{
		{
			name: "presente em tasks",
			yaml: "tasks:\n  driver: linear\n  team: ENG\n  assignee: me\n",
			want: "me",
		},
		{
			name: "ausente",
			yaml: "tasks:\n  driver: linear\n  team: ENG\n",
			want: "",
		},
		{
			name: "presente em sources legado",
			yaml: "sources:\n  linear:\n    driver: linear\n    team: ENG\n    assignee: ana@example.com\n",
			want: "ana@example.com",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			cfg, err := ParseBytes(t.TempDir(), []byte(test.yaml))
			if err != nil {
				t.Fatalf("ParseBytes: %v", err)
			}
			if cfg.Tasks == nil {
				t.Fatal("Tasks não materializado")
			}
			if cfg.Tasks.Assignee != test.want {
				t.Fatalf("Tasks.Assignee = %q, esperado %q", cfg.Tasks.Assignee, test.want)
			}
			if got := cfg.Sources[cfg.DefaultSource].Assignee; got != test.want {
				t.Fatalf("Sources[%q].Assignee = %q, esperado %q", cfg.DefaultSource, got, test.want)
			}
		})
	}
}

func TestDefaultConfigYAMLIncludesLinearAssignee(t *testing.T) {
	if !strings.Contains(DefaultConfigYAML, "assignee: me") {
		t.Fatal("DefaultConfigYAML sem exemplo de assignee")
	}
	if _, err := ParseBytes(t.TempDir(), []byte(DefaultConfigYAML)); err != nil {
		t.Fatalf("DefaultConfigYAML inválido: %v", err)
	}
}

func TestDeliveryPollInterval(t *testing.T) {
	load := func(extra string) (*Config, error) {
		root := t.TempDir()
		path := filepath.Join(root, DefaultConfigPath)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		yaml := `engines:
  fake: {driver: fake}
defaults:
  engine: fake
sources:
  folder: {driver: folder}
default_source: folder
delivery:
` + extra
		if err := os.WriteFile(path, []byte(yaml), 0o644); err != nil {
			t.Fatal(err)
		}
		return Load(root, "")
	}

	cfg, err := load("  merge: delegated\n")
	if err != nil {
		t.Fatalf("default: %v", err)
	}
	if cfg.Delivery.PollInterval != nil {
		t.Fatalf("PollInterval deveria ser nil no default: %+v", cfg.Delivery.PollInterval)
	}
	if got := cfg.Delivery.PollIntervalValue(); got != 5*time.Minute {
		t.Fatalf("PollIntervalValue default = %s", got)
	}

	cfg, err = load("  poll_interval: 0\n")
	if err != nil {
		t.Fatalf("zero: %v", err)
	}
	if cfg.Delivery.PollInterval == nil || cfg.Delivery.PollIntervalValue() != 0 {
		t.Fatalf("poll_interval 0 = %+v", cfg.Delivery.PollInterval)
	}

	cfg, err = load("  poll_interval: 30s\n")
	if err != nil {
		t.Fatalf("30s: %v", err)
	}
	if got := cfg.Delivery.PollIntervalValue(); got != 30*time.Second {
		t.Fatalf("poll_interval 30s = %s", got)
	}

	if _, err := load("  poll_interval: -1s\n"); err == nil || !strings.Contains(err.Error(), "delivery.poll_interval") {
		t.Fatalf("negativo deveria falhar com delivery.poll_interval: %v", err)
	}

	parsed, err := ParseBytes(t.TempDir(), []byte(`engines:
  fake: {driver: fake}
defaults:
  engine: fake
sources:
  folder: {driver: folder}
default_source: folder
delivery:
  poll_interval: -1s
`))
	if err == nil || !strings.Contains(err.Error(), "delivery.poll_interval") {
		t.Fatalf("ParseBytes negativo = %v", err)
	}
	_ = parsed
}

func TestDeliveryMaxAddedLines(t *testing.T) {
	load := func(extra string) (*Config, error) {
		root := t.TempDir()
		path := filepath.Join(root, DefaultConfigPath)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		yaml := `engines:
  fake: {driver: fake}
defaults:
  engine: fake
sources:
  folder: {driver: folder}
default_source: folder
delivery:
` + extra
		if err := os.WriteFile(path, []byte(yaml), 0o644); err != nil {
			t.Fatal(err)
		}
		return Load(root, "")
	}

	cfg, err := load("  mode: local\n")
	if err != nil {
		t.Fatalf("default: %v", err)
	}
	if cfg.Delivery.MaxAddedLines != nil {
		t.Fatalf("MaxAddedLines deveria ser nil no default: %+v", cfg.Delivery.MaxAddedLines)
	}
	if got := cfg.Delivery.MaxAddedLinesValue(); got != 1000 {
		t.Fatalf("MaxAddedLinesValue default = %d", got)
	}

	cfg, err = load("  max_added_lines: 0\n")
	if err != nil {
		t.Fatalf("zero: %v", err)
	}
	if cfg.Delivery.MaxAddedLines == nil || *cfg.Delivery.MaxAddedLines != 0 || cfg.Delivery.MaxAddedLinesValue() != 0 {
		t.Fatalf("max_added_lines 0 = %+v (valor=%d)", cfg.Delivery.MaxAddedLines, cfg.Delivery.MaxAddedLinesValue())
	}

	cfg, err = load("  max_added_lines: 2500\n")
	if err != nil {
		t.Fatalf("positivo: %v", err)
	}
	if got := cfg.Delivery.MaxAddedLinesValue(); got != 2500 {
		t.Fatalf("max_added_lines 2500 = %d", got)
	}

	if _, err := load("  max_added_lines: -1\n"); err == nil || !strings.Contains(err.Error(), "delivery.max_added_lines") {
		t.Fatalf("negativo deveria falhar com delivery.max_added_lines: %v", err)
	}
	parsed, err := ParseBytes(t.TempDir(), []byte(`engines:
  fake: {driver: fake}
defaults:
  engine: fake
sources:
  folder: {driver: folder}
default_source: folder
delivery:
  max_added_lines: -1
`))
	if err == nil || !strings.Contains(err.Error(), "delivery.max_added_lines") {
		t.Fatalf("ParseBytes negativo = %v", err)
	}
	_ = parsed
}
