package config

import (
	"os"
	"path/filepath"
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
	if cfg.Defaults.ClaimTTL.Std() != 2*time.Hour {
		t.Fatalf("claim_ttl = %v", cfg.Defaults.ClaimTTL.Std())
	}
	if cfg.Workspace.MaxTestConcurrency != 1 {
		t.Fatalf("max_test_concurrency = %d", cfg.Workspace.MaxTestConcurrency)
	}
	if cfg.DefaultSource != "folder" {
		t.Fatalf("fonte padrão = %q", cfg.DefaultSource)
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
	for _, value := range []string{"manual", "auto"} {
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
}

func TestDeliveryPRDefault(t *testing.T) {
	cfg, err := Load(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Delivery.PREnabled() {
		t.Fatal("delivery.pr deveria ser false por padrão")
	}
	enabled := true
	cfg.Delivery.PR = &enabled
	if !cfg.Delivery.PREnabled() {
		t.Fatal("delivery.pr true não foi respeitado")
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
