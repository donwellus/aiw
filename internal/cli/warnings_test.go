package cli

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/configedit"
)

// legacyCLIConfig cobre a migração de sources/default_source/
// workspace.test_commands/delivery.pr. `doctor` valida todos os engines
// configurados, inclusive os defaults claude/opencode; fixá-los como fake
// mantém o teste independente de binários externos (ausentes no CI).
const legacyCLIConfig = `engines:
  fake: {driver: fake}
  claude: {driver: fake}
  opencode: {driver: fake}
defaults:
  engine: fake
telemetry:
  provider: noop
sources:
  folder:
    driver: folder
default_source: folder
workspace:
  test_commands: ["true"]
delivery:
  pr: false
`

func avisoLines(stderr string) []string {
	var messages []string
	for _, line := range strings.Split(stderr, "\n") {
		if strings.HasPrefix(line, "aviso: ") {
			messages = append(messages, strings.TrimPrefix(line, "aviso: "))
		}
	}
	return messages
}

func TestWarningsPrintedToStderrAndJSONPure(t *testing.T) {
	root := writeCLIConfig(t, legacyCLIConfig)
	stdout, stderr, err := runCLIStreams(t, "", "--root", root, "config", "get", "--json")
	if err != nil {
		t.Fatalf("config get: %v\nstderr:\n%s", err, stderr)
	}
	if strings.Contains(stdout, "aviso:") {
		t.Fatalf("stdout não pode conter avisos:\n%s", stdout)
	}
	var info configedit.Info
	if err := json.Unmarshal([]byte(stdout), &info); err != nil {
		t.Fatalf("stdout não é JSON puro: %v\n%s", err, stdout)
	}
	messages := avisoLines(stderr)
	if len(messages) == 0 {
		t.Fatalf("stderr sem avisos:\n%s", stderr)
	}
	cfg, err := config.Load(root, "")
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	if len(messages) != len(cfg.Warnings) {
		t.Fatalf("avisos impressos = %d, warnings = %d\nstderr:\n%s", len(messages), len(cfg.Warnings), stderr)
	}
}

func TestWarningsEmittedOnce(t *testing.T) {
	root := writeCLIConfig(t, legacyCLIConfig)
	_, stderr, err := runCLIStreams(t, "", "--root", root, "config", "get", "--json")
	if err != nil {
		t.Fatalf("config get: %v\nstderr:\n%s", err, stderr)
	}
	cfg, err := config.Load(root, "")
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	messages := avisoLines(stderr)
	if !reflect.DeepEqual(messages, cfg.Warnings) {
		t.Fatalf("avisos impressos diferem de Config.Warnings:\nimpressos: %v\nwarnings: %v", messages, cfg.Warnings)
	}
	seen := map[string]bool{}
	for _, message := range messages {
		if seen[message] {
			t.Fatalf("aviso duplicado: %q (%v)", message, messages)
		}
		seen[message] = true
	}
}

func TestDoctorListsConfigWarnings(t *testing.T) {
	root := writeCLIConfig(t, legacyCLIConfig)
	initGitRepo(t, root)
	out, err := executeRoot(t, "--root", root, "doctor")
	if err != nil {
		t.Fatalf("doctor: %v\n%s", err, out)
	}
	if strings.Contains(out, "aviso:") {
		t.Fatalf("doctor não deve usar a impressão genérica:\n%s", out)
	}
	if !strings.Contains(out, "warn config: ") {
		t.Fatalf("doctor não listou warnings:\n%s", out)
	}
	if !strings.Contains(out, "sources é legado") {
		t.Fatalf("doctor não listou o warning de migração:\n%s", out)
	}
}

// unknownKeyCLIConfig fixa claude/opencode como fake pelo mesmo motivo de
// legacyCLIConfig: o doctor valida todos os engines configurados, inclusive os
// defaults, e os binários externos não existem no CI.
const unknownKeyCLIConfig = `engines:
  fake:
    driver: fake
  claude:
    driver: fake
  opencode:
    driver: fake
defaults:
  engine: fake
tasks:
  driver: folder
  failed_sate: In Progress
codebase:
  path: .
`

const unknownKeyCLIWarning = "chave desconhecida em tasks.failed_sate; sugestão: tasks.failed_state"

func TestUnknownConfigKeyWarnsOnStderrAndJSON(t *testing.T) {
	root := writeCLIConfig(t, unknownKeyCLIConfig)
	stdout, stderr, err := runCLIStreams(t, "", "--root", root, "config", "get", "--json")
	if err != nil {
		t.Fatalf("config get: %v\nstderr:\n%s", err, stderr)
	}
	if strings.Contains(stdout, "aviso:") {
		t.Fatalf("stdout não pode conter avisos:\n%s", stdout)
	}
	var info configedit.Info
	if err := json.Unmarshal([]byte(stdout), &info); err != nil {
		t.Fatalf("stdout não é JSON puro: %v\n%s", err, stdout)
	}
	if !containsWarning(info.Warnings, unknownKeyCLIWarning) {
		t.Fatalf(".warnings sem a chave desconhecida: %v", info.Warnings)
	}
	if !containsWarning(avisoLines(stderr), unknownKeyCLIWarning) {
		t.Fatalf("stderr sem o aviso da chave desconhecida:\n%s", stderr)
	}
}

func TestUnknownConfigKeyTextualGetHasNoWarningsField(t *testing.T) {
	root := writeCLIConfig(t, unknownKeyCLIConfig)
	stdout, stderr, err := runCLIStreams(t, "", "--root", root, "config", "get")
	if err != nil {
		t.Fatalf("config get: %v\nstderr:\n%s", err, stderr)
	}
	if strings.Contains(stdout, "warnings:") {
		t.Fatalf("config get textual não deve ganhar campo warnings:\n%s", stdout)
	}
	if strings.Contains(stdout, "chave desconhecida") {
		t.Fatalf("avisos devem ficar em stderr:\n%s", stdout)
	}
	if !containsWarning(avisoLines(stderr), unknownKeyCLIWarning) {
		t.Fatalf("stderr sem o aviso da chave desconhecida:\n%s", stderr)
	}
}

func TestDoctorReportsUnknownConfigKey(t *testing.T) {
	root := writeCLIConfig(t, unknownKeyCLIConfig)
	initGitRepo(t, root)
	out, err := executeRoot(t, "--root", root, "doctor")
	if err != nil {
		t.Fatalf("doctor: %v\n%s", err, out)
	}
	if !strings.Contains(out, "warn config: "+unknownKeyCLIWarning) {
		t.Fatalf("doctor não listou a chave desconhecida:\n%s", out)
	}
}

func containsWarning(warnings []string, want string) bool {
	for _, warning := range warnings {
		if warning == want {
			return true
		}
	}
	return false
}

func TestInitProducesConfigWithoutWarnings(t *testing.T) {
	root := t.TempDir()
	_, stderr, err := executeRootStreams(t, "--root", root, "init")
	if err != nil {
		t.Fatalf("init: %v\nstderr:\n%s", err, stderr)
	}
	if strings.Contains(stderr, "aviso:") {
		t.Fatalf("init não deveria emitir avisos:\n%s", stderr)
	}
	cfg, err := config.Load(root, "")
	if err != nil {
		t.Fatalf("config.Load: %v", err)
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
		t.Fatalf("delivery.mode = %q", cfg.Delivery.Mode)
	}
}
