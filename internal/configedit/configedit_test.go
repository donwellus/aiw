package configedit

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/control"
	"github.com/donwellus/aiw/internal/state"
)

const baseConfig = `engines:
  fake:
    driver: fake
  claude:
    driver: claude
defaults:
  engine: fake
sources:
  folder:
    driver: folder
default_source: folder
`

const tasksConfig = `engines:
  fake:
    driver: fake
  claude:
    driver: claude
defaults:
  engine: fake
tasks:
  driver: folder
  path: ./tasks
`

func writeConfigContent(t *testing.T, root, content string) *config.Config {
	t.Helper()
	path := filepath.Join(root, ".aiw", "config.yaml")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(root, "")
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func newTestConfig(t *testing.T, extra string) *config.Config {
	t.Helper()
	return writeConfigContent(t, t.TempDir(), baseConfig+extra)
}

func newTestStore(t *testing.T, cfg *config.Config) *state.Store {
	t.Helper()
	store, err := state.Open(cfg.StateDir())
	if err != nil {
		t.Fatal(err)
	}
	return store
}

func TestBytesHashAndFileHash(t *testing.T) {
	if got := BytesHash([]byte("abc")); got != "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad" {
		t.Fatalf("hash = %s", got)
	}
	if _, err := FileHash(filepath.Join(t.TempDir(), "missing.yaml")); err == nil || !strings.Contains(err.Error(), "config não encontrado") {
		t.Fatalf("erro = %v", err)
	}
}

func TestGetRedactsSecrets(t *testing.T) {
	cfg := writeConfigContent(t, t.TempDir(), `engines:
  fake:
    driver: fake
  claude:
    driver: claude
    mcp:
      linear:
        url: https://example.test/mcp
        headers:
          Authorization: Bearer token-secret
      local:
        command: ["helper"]
        cwd: .
        environment:
          API_KEY: env-secret
      onlyenv:
        command: ["helper2"]
        environment:
          ONLY: onlyenv-secret
defaults:
  engine: fake
telemetry:
  provider: langfuse
  public_key: pk-secret
  secret_key: sk-secret
sources:
  folder:
    driver: folder
    token_env: TOKEN_ENV_NAME
default_source: folder
`)
	info, err := Get(cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(info)
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	for _, secret := range []string{"pk-secret", "sk-secret", "token-secret", "env-secret", "onlyenv-secret"} {
		if strings.Contains(text, secret) {
			t.Fatalf("segredo %q não foi redigido: %s", secret, text)
		}
	}
	raw, ok := info.Config.(map[string]any)
	if !ok {
		t.Fatalf("config = %T", info.Config)
	}
	telemetry := raw["telemetry"].(map[string]any)
	if telemetry["public_key"] != RedactedMarker || telemetry["secret_key"] != RedactedMarker {
		t.Fatalf("telemetry = %+v", telemetry)
	}
	engines := raw["engines"].(map[string]any)
	claude := engines["claude"].(map[string]any)
	headers := claude["mcp"].(map[string]any)["linear"].(map[string]any)["headers"].(map[string]any)
	if headers["Authorization"] != RedactedMarker {
		t.Fatalf("headers = %+v", headers)
	}
	environment := claude["mcp"].(map[string]any)["local"].(map[string]any)["environment"].(map[string]any)
	if environment["API_KEY"] != RedactedMarker {
		t.Fatalf("environment = %+v", environment)
	}
	onlyEnv := claude["mcp"].(map[string]any)["onlyenv"].(map[string]any)["environment"].(map[string]any)
	if onlyEnv["ONLY"] != RedactedMarker {
		t.Fatalf("environment sem headers = %+v", onlyEnv)
	}
	sources := raw["sources"].(map[string]any)
	folder := sources["folder"].(map[string]any)
	if folder["token_env"] != "TOKEN_ENV_NAME" {
		t.Fatalf("*_env não deveria ser redigido: %+v", folder)
	}
	if info.Path == "" || info.Root == "" || info.Hash == "" {
		t.Fatalf("info incompleto: %+v", info)
	}
}

func writeDaemon(t *testing.T, cfg *config.Config, hash string, startedAt time.Time) {
	t.Helper()
	if err := control.WriteDaemonInfo(cfg, control.DaemonInfo{
		PID:        12345,
		StartedAt:  startedAt,
		Workers:    1,
		Interval:   "1m",
		Root:       cfg.Root,
		ConfigPath: cfg.Path,
		ConfigHash: hash,
	}); err != nil {
		t.Fatal(err)
	}
}

func TestGetIncludesConfigWarnings(t *testing.T) {
	cfg := writeConfigContent(t, t.TempDir(), `engines:
  fake:
    driver: fake
defaults:
  engine: fake
tasks:
  driver: folder
  failed_sate: In Progress
codebase:
  path: .
`)
	info, err := Get(cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := "chave desconhecida em tasks.failed_sate; sugestão: tasks.failed_state"
	if len(info.Warnings) != len(cfg.Warnings) {
		t.Fatalf("Info.Warnings = %v; config warnings = %v", info.Warnings, cfg.Warnings)
	}
	if info.Warnings[0] != want {
		t.Fatalf("Info.Warnings = %v; want %q primeiro", info.Warnings, want)
	}
	if &info.Warnings[0] == &cfg.Warnings[0] {
		t.Fatal("Info.Warnings não é cópia de Config.Warnings")
	}
}

func TestPreviewIncludesResultConfigWarnings(t *testing.T) {
	cfg := writeConfigContent(t, t.TempDir(), `engines:
  fake:
    driver: fake
defaults:
  engine: fake
tasks:
  driver: folder
  failed_sate: In Progress
codebase:
  path: .
`)
	preview, err := BuildPreview(cfg, nil, Patch{Set: map[string]any{"delivery.method": "merge"}})
	if err != nil {
		t.Fatal(err)
	}
	want := "chave desconhecida em tasks.failed_sate; sugestão: tasks.failed_state"
	seen := map[string]bool{}
	found := false
	for _, warning := range preview.Warnings {
		if seen[warning] {
			t.Fatalf("aviso duplicado no preview: %q (%v)", warning, preview.Warnings)
		}
		seen[warning] = true
		if warning == want {
			found = true
		}
	}
	if !found {
		t.Fatalf("preview.Warnings sem aviso do config resultante: %v", preview.Warnings)
	}
	if !containsPreviewWarning(preview.Warnings, "o preview não aplica nada; use apply com preview_id e confirmação") {
		t.Fatalf("avisos fixos de preview ausentes: %v", preview.Warnings)
	}
}

func containsPreviewWarning(warnings []string, want string) bool {
	for _, warning := range warnings {
		if warning == want {
			return true
		}
	}
	return false
}

func TestGetRestartRequiredWithConfigHash(t *testing.T) {
	cfg := newTestConfig(t, "")
	hash, err := FileHash(cfg.Path)
	if err != nil {
		t.Fatal(err)
	}
	writeDaemon(t, cfg, "old-hash", time.Now().Add(-time.Hour))
	info, err := Get(cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !info.DaemonActive || !info.RestartRequired {
		t.Fatalf("info = %+v", info)
	}
	writeDaemon(t, cfg, hash, time.Now().Add(-time.Hour))
	info, err = Get(cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	if info.RestartRequired {
		t.Fatalf("não deveria exigir restart: %+v", info)
	}
}

func TestGetRestartRequiredFallbackMTime(t *testing.T) {
	cfg := newTestConfig(t, "")
	writeDaemon(t, cfg, "", time.Now().Add(-time.Hour))
	info, err := Get(cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !info.RestartRequired {
		t.Fatalf("mtime posterior ao start deveria exigir restart: %+v", info)
	}
	writeDaemon(t, cfg, "", time.Now().Add(time.Hour))
	info, err = Get(cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	if info.RestartRequired {
		t.Fatalf("start futuro não deveria exigir restart: %+v", info)
	}
}

func TestAllowlistRejects(t *testing.T) {
	cfg := newTestConfig(t, "")
	paths := []string{
		"engines.fake.driver",
		"engines.fake.mcp.linear.headers.Authorization",
		"telemetry.public_key",
		"telemetry.secret_key",
		"sources.folder.path",
		"source.folder.path",
		"intake.min_description_chars",
		"default_source",
		"defaults.engine",
		"workspace.default_repo",
		"workspace.test_commands",
		"workspace.max_test_concurrency",
		"workspace.repo_map.app",
		"delivery.inexistente",
		"stages.inexistente.engine",
		"workspace.gates.custom",
		"..config",
	}
	for _, path := range paths {
		if _, err := normalizePatch(cfg, Patch{Set: map[string]any{path: "x"}}); err == nil {
			t.Fatalf("path %q deveria ser rejeitado", path)
		}
	}
}

func TestAllowlistAccepts(t *testing.T) {
	cfg := newTestConfig(t, "")
	cases := map[string]any{
		"delivery.pr":                           true,
		"delivery.merge":                        "auto",
		"delivery.method":                       "merge",
		"delivery.pr_meta":                      "agent",
		"delivery.branch_prefix":                "type",
		"delivery.require_ci":                   false,
		"delivery.required_checks":              []string{"verify"},
		"delivery.ci_timeout":                   "30m",
		"delivery.ci_poll_interval":             "10s",
		"delivery.max_fix_rounds":               int64(2),
		"delivery.ci_fix":                       true,
		"delivery.ci_fix_checks":                []string{"verify"},
		"delivery.max_ci_fix_rounds":            int64(2),
		"delivery.merge_concurrency":            int64(1),
		"delivery.external_review":              "ignore",
		"delivery.external_reply":               "auto",
		"delivery.external_review_bots":         []string{"dependabot[bot]"},
		"delivery.external_review_bot_commands": map[string]string{"review-app": "@review-app review"},
		"delivery.resolve_conflicts":            "off",
		"delivery.conflict_max_rounds":          int64(1),
		"delivery.max_added_lines":              int64(1500),
		"delivery.reviewers":                    "auto",
		"delivery.reviewers_count":              int64(2),
		"defaults.workers":                      int64(3),
		"defaults.budget_usd":                   2.5,
		"defaults.timeout":                      "45m",
		"defaults.max_test_retries":             int64(2),
		"defaults.max_review_rounds":            int64(2),
		"defaults.max_gate_rounds":              int64(2),
		"defaults.claim_ttl":                    "1h",
		"workspace.gates.intake":                "policy",
		"workspace.gates.review":                "human",
		"stages.review.engine":                  "fake",
		"stages.review.model":                   "model-x",
	}
	for path, value := range cases {
		if _, err := normalizePatch(cfg, Patch{Set: map[string]any{path: value}}); err != nil {
			t.Fatalf("path %q deveria ser aceito: %v", path, err)
		}
	}
}

func TestPatchRejectsEmpty(t *testing.T) {
	cfg := newTestConfig(t, "")
	for _, patch := range []Patch{{}, {Set: map[string]any{}}} {
		if _, err := normalizePatch(cfg, patch); err == nil {
			t.Fatal("patch vazio deveria falhar")
		}
	}
}

func TestPatchRejectsNullValue(t *testing.T) {
	cfg := newTestConfig(t, "")
	if _, err := normalizePatch(cfg, Patch{Set: map[string]any{"delivery.pr": nil}}); err == nil {
		t.Fatal("valor nulo deveria falhar")
	}
}

func TestPatchRejectsUnknownStage(t *testing.T) {
	cfg := newTestConfig(t, "")
	if _, err := normalizePatch(cfg, Patch{Set: map[string]any{"stages.custom.engine": "fake"}}); err == nil {
		t.Fatal("stage desconhecido deveria falhar")
	}
}

func TestPatchRejectsGateInvalido(t *testing.T) {
	cfg := newTestConfig(t, "")
	if _, err := normalizePatch(cfg, Patch{Set: map[string]any{"workspace.gates.intake": "talvez"}}); err == nil {
		t.Fatal("gate inválido deveria falhar")
	}
}

func TestPatchRejectsEngineInexistente(t *testing.T) {
	cfg := newTestConfig(t, "")
	if _, err := normalizePatch(cfg, Patch{Set: map[string]any{"stages.review.engine": "inexistente"}}); err == nil {
		t.Fatal("engine inexistente deveria falhar")
	}
}

func TestParseSetArg(t *testing.T) {
	cfg := newTestConfig(t, "")
	cases := []struct {
		raw   string
		check func(any) bool
	}{
		{raw: "delivery.pr=true", check: func(v any) bool { return v == true }},
		{raw: "defaults.workers=3", check: func(v any) bool { return v == int64(3) }},
		{raw: "defaults.budget_usd=2.5", check: func(v any) bool { return v == 2.5 }},
		{raw: "defaults.timeout=30m", check: func(v any) bool { return v == int64(30*time.Minute) }},
		{raw: "defaults.timeout=60000000000", check: func(v any) bool { return v == int64(60*time.Second) }},
		{raw: "delivery.method=fast-forward", check: func(v any) bool { return v == "fast-forward" }},
		{raw: "delivery.required_checks=[verify, security]", check: func(v any) bool {
			list, ok := v.([]string)
			return ok && len(list) == 2 && list[0] == "verify" && list[1] == "security"
		}},
		{raw: `delivery.required_checks=["a","b"]`, check: func(v any) bool {
			list, ok := v.([]string)
			return ok && len(list) == 2 && list[0] == "a" && list[1] == "b"
		}},
		{raw: "workspace.gates.review=human", check: func(v any) bool { return v == "human" }},
		{raw: "workspace.gates.review=false", check: func(v any) bool { return v == false }},
	}
	for _, tc := range cases {
		_, value, err := ParseSetArg(cfg, tc.raw)
		if err != nil {
			t.Fatalf("%q: %v", tc.raw, err)
		}
		if !tc.check(value) {
			t.Fatalf("%q = %#v", tc.raw, value)
		}
	}
}

func TestPreviewDoesNotModifyFile(t *testing.T) {
	cfg := newTestConfig(t, "")
	before, err := os.ReadFile(cfg.Path)
	if err != nil {
		t.Fatal(err)
	}
	preview, err := BuildPreview(cfg, nil, Patch{Set: map[string]any{"delivery.pr": true}})
	if err != nil {
		t.Fatal(err)
	}
	after, err := os.ReadFile(cfg.Path)
	if err != nil {
		t.Fatal(err)
	}
	if BytesHash(before) != BytesHash(after) {
		t.Fatal("preview alterou o arquivo")
	}
	if !strings.HasPrefix(preview.PreviewID, "cp-") {
		t.Fatalf("preview_id = %s", preview.PreviewID)
	}
	if !strings.Contains(preview.Diff, "+") || !strings.Contains(preview.Diff, "-") {
		t.Fatalf("diff inesperado: %s", preview.Diff)
	}
	if _, err := os.Stat(previewPath(cfg, preview.PreviewID)); err != nil {
		t.Fatalf("preview não persistido: %v", err)
	}
}

func TestPreviewListsActiveRuns(t *testing.T) {
	cfg := newTestConfig(t, "")
	store := newTestStore(t, cfg)
	records := []state.TaskRecord{
		{Source: "folder", ID: "task-1", Status: "running", RunID: "run-1"},
		{Source: "folder", ID: "task-2", Status: "paused", RunID: "run-2"},
		{Source: "folder", ID: "task-3", Status: "succeeded", RunID: "run-3"},
		{Source: "folder", ID: "task-4", Status: "running", RunID: "run-1"},
	}
	for _, record := range records {
		if err := store.Put(record); err != nil {
			t.Fatal(err)
		}
	}
	preview, err := BuildPreview(cfg, store, Patch{Set: map[string]any{"delivery.pr": true}})
	if err != nil {
		t.Fatal(err)
	}
	if len(preview.ActiveRuns) != 2 {
		t.Fatalf("runs ativas = %+v", preview.ActiveRuns)
	}
	if preview.ActiveRuns[0].RunID != "run-1" || preview.ActiveRuns[1].RunID != "run-2" {
		t.Fatalf("runs ativas = %+v", preview.ActiveRuns)
	}
}

func TestPreviewRejectsInvalidValue(t *testing.T) {
	cfg := newTestConfig(t, "")
	if _, err := BuildPreview(cfg, nil, Patch{Set: map[string]any{"defaults.workers": "abc"}}); err == nil {
		t.Fatal("valor inválido deveria falhar")
	}
}

func TestPreviewRejectsConfigInvalido(t *testing.T) {
	cfg := newTestConfig(t, "")
	if _, err := BuildPreview(cfg, nil, Patch{Set: map[string]any{"delivery.merge": "banana"}}); err == nil {
		t.Fatal("config inválido deveria falhar")
	}
}

func TestConfigeditDeliveryMeta(t *testing.T) {
	for _, set := range []map[string]any{
		{"delivery.pr_meta": "outro"},
		{"delivery.branch_prefix": "outro"},
	} {
		cfg := newTestConfig(t, "")
		before, err := os.ReadFile(cfg.Path)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := BuildPreview(cfg, nil, Patch{Set: set}); err == nil {
			t.Fatalf("valor inválido %v deveria falhar", set)
		}
		after, err := os.ReadFile(cfg.Path)
		if err != nil {
			t.Fatal(err)
		}
		if string(after) != string(before) {
			t.Fatalf("preview de %v gravou config", set)
		}
	}
}

func TestPreviewPreservesComments(t *testing.T) {
	content := baseConfig + "# comentário de delivery\ndelivery:\n  pr: false # inline\n"
	cfg := writeConfigContent(t, t.TempDir(), content)
	preview, err := BuildPreview(cfg, nil, Patch{Set: map[string]any{"delivery.method": "merge"}})
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(cfg.Path)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != content {
		t.Fatal("preview alterou o conteúdo")
	}
	if !strings.Contains(preview.Diff, "+") {
		t.Fatalf("diff = %s", preview.Diff)
	}
}

func TestApplyRequiresPreviewID(t *testing.T) {
	cfg := newTestConfig(t, "")
	store := newTestStore(t, cfg)
	if _, err := Apply(cfg, store, ApplyOptions{Confirm: true, Reason: "x", Origin: OriginCLI}); err == nil || !strings.Contains(err.Error(), "preview_id") {
		t.Fatalf("erro = %v", err)
	}
}

func TestApplyRequiresConfirm(t *testing.T) {
	cfg := newTestConfig(t, "")
	store := newTestStore(t, cfg)
	if _, err := Apply(cfg, store, ApplyOptions{PreviewID: "cp-0123456789abcdef", Reason: "x", Origin: OriginCLI}); err == nil || !strings.Contains(err.Error(), "confirm") {
		t.Fatalf("erro = %v", err)
	}
}

func TestApplyRequiresReason(t *testing.T) {
	cfg := newTestConfig(t, "")
	store := newTestStore(t, cfg)
	if _, err := Apply(cfg, store, ApplyOptions{PreviewID: "cp-0123456789abcdef", Confirm: true, Origin: OriginCLI}); err == nil || !strings.Contains(err.Error(), "motivo") {
		t.Fatalf("erro = %v", err)
	}
}

func TestApplyRequiresValidOrigin(t *testing.T) {
	cfg := newTestConfig(t, "")
	store := newTestStore(t, cfg)
	if _, err := Apply(cfg, store, ApplyOptions{PreviewID: "cp-0123456789abcdef", Confirm: true, Reason: "x", Origin: "outro"}); err == nil || !strings.Contains(err.Error(), "origem") {
		t.Fatalf("erro = %v", err)
	}
}

func TestApplyWritesBackupAndAudit(t *testing.T) {
	cfg := newTestConfig(t, "")
	store := newTestStore(t, cfg)
	preview, err := BuildPreview(cfg, store, Patch{Set: map[string]any{"delivery.pr": true}})
	if err != nil {
		t.Fatal(err)
	}
	result, err := Apply(cfg, store, ApplyOptions{PreviewID: preview.PreviewID, Confirm: true, Reason: "ajusta pr", Origin: OriginCLI})
	if err != nil {
		t.Fatal(err)
	}
	if !result.Applied || result.BackupPath == "" || result.AuditPath == "" {
		t.Fatalf("result = %+v", result)
	}
	if _, err := os.Stat(result.BackupPath); err != nil {
		t.Fatalf("backup: %v", err)
	}
	data, err := os.ReadFile(result.AuditPath)
	if err != nil {
		t.Fatal(err)
	}
	var audit auditRecord
	if err := json.Unmarshal(data, &audit); err != nil {
		t.Fatal(err)
	}
	if audit.Origin != OriginCLI || audit.Reason != "ajusta pr" || !audit.Applied {
		t.Fatalf("audit = %+v", audit)
	}
	if audit.BaseHash != preview.BaseHash || audit.NewHash != preview.NewHash {
		t.Fatalf("hashes = %+v", audit)
	}
	if _, err := os.Stat(previewPath(cfg, preview.PreviewID)); !os.IsNotExist(err) {
		t.Fatal("preview deveria ter sido consumido")
	}
}

func TestApplyRejectsHashConflict(t *testing.T) {
	cfg := newTestConfig(t, "")
	store := newTestStore(t, cfg)
	preview, err := BuildPreview(cfg, store, Patch{Set: map[string]any{"delivery.pr": true}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfg.Path, []byte(baseConfig+"# alterado\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Apply(cfg, store, ApplyOptions{PreviewID: preview.PreviewID, Confirm: true, Reason: "x", Origin: OriginCLI}); err == nil || !strings.Contains(err.Error(), "hash") {
		t.Fatalf("erro = %v", err)
	}
	if _, err := os.Stat(previewPath(cfg, preview.PreviewID)); err != nil {
		t.Fatal("preview não deveria ser consumido")
	}
}

func TestApplyRejectsExpiredPreview(t *testing.T) {
	cfg := newTestConfig(t, "")
	store := newTestStore(t, cfg)
	preview, err := BuildPreview(cfg, store, Patch{Set: map[string]any{"delivery.pr": true}})
	if err != nil {
		t.Fatal(err)
	}
	preview.ExpiresAt = time.Now().Add(-time.Hour)
	if err := persistPreview(cfg, preview); err != nil {
		t.Fatal(err)
	}
	if _, err := Apply(cfg, store, ApplyOptions{PreviewID: preview.PreviewID, Confirm: true, Reason: "x", Origin: OriginCLI}); err == nil || !strings.Contains(err.Error(), "expirado") {
		t.Fatalf("erro = %v", err)
	}
}

func TestApplyRejectsMissingPreview(t *testing.T) {
	cfg := newTestConfig(t, "")
	store := newTestStore(t, cfg)
	if _, err := Apply(cfg, store, ApplyOptions{PreviewID: "cp-0123456789abcdef", Confirm: true, Reason: "x", Origin: OriginCLI}); err == nil || !strings.Contains(err.Error(), "não encontrado") {
		t.Fatalf("erro = %v", err)
	}
}

func TestApplyInvalidDoesNotWrite(t *testing.T) {
	cfg := newTestConfig(t, "")
	store := newTestStore(t, cfg)
	before, err := os.ReadFile(cfg.Path)
	if err != nil {
		t.Fatal(err)
	}
	preview, err := BuildPreview(cfg, store, Patch{Set: map[string]any{"delivery.pr": true}})
	if err != nil {
		t.Fatal(err)
	}
	preview.Patch.Set["stages.review.engine"] = "inexistente"
	if err := persistPreview(cfg, preview); err != nil {
		t.Fatal(err)
	}
	if _, err := Apply(cfg, store, ApplyOptions{PreviewID: preview.PreviewID, Confirm: true, Reason: "x", Origin: OriginCLI}); err == nil {
		t.Fatal("apply inválido deveria falhar")
	}
	after, err := os.ReadFile(cfg.Path)
	if err != nil {
		t.Fatal(err)
	}
	if BytesHash(before) != BytesHash(after) {
		t.Fatal("arquivo alterado em apply inválido")
	}
}

func TestApplyRejectsOtherConfigPath(t *testing.T) {
	cfg := newTestConfig(t, "")
	store := newTestStore(t, cfg)
	preview, err := BuildPreview(cfg, store, Patch{Set: map[string]any{"delivery.pr": true}})
	if err != nil {
		t.Fatal(err)
	}
	preview.ConfigPath = filepath.Join(t.TempDir(), ".aiw", "config.yaml")
	if err := persistPreview(cfg, preview); err != nil {
		t.Fatal(err)
	}
	if _, err := Apply(cfg, store, ApplyOptions{PreviewID: preview.PreviewID, Confirm: true, Reason: "x", Origin: OriginCLI}); err == nil || !strings.Contains(err.Error(), "outro config") {
		t.Fatalf("erro = %v", err)
	}
}

func TestApplyLockRejectsConcurrent(t *testing.T) {
	cfg := newTestConfig(t, "")
	store := newTestStore(t, cfg)
	preview, err := BuildPreview(cfg, store, Patch{Set: map[string]any{"delivery.pr": true}})
	if err != nil {
		t.Fatal(err)
	}
	if err := ensureDir(filepath.Dir(applyLockPath(cfg))); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(applyLockPath(cfg), []byte("999\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Apply(cfg, store, ApplyOptions{PreviewID: preview.PreviewID, Confirm: true, Reason: "x", Origin: OriginCLI}); err == nil || !strings.Contains(err.Error(), "apply em andamento") {
		t.Fatalf("erro = %v", err)
	}
}

func TestApplyPreservesComments(t *testing.T) {
	content := baseConfig + "# comentário de delivery\ndelivery:\n  pr: false # inline\n"
	cfg := writeConfigContent(t, t.TempDir(), content)
	store := newTestStore(t, cfg)
	preview, err := BuildPreview(cfg, store, Patch{Set: map[string]any{"delivery.method": "merge"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Apply(cfg, store, ApplyOptions{PreviewID: preview.PreviewID, Confirm: true, Reason: "x", Origin: OriginCLI}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(cfg.Path)
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	if !strings.Contains(text, "# comentário de delivery") || !strings.Contains(text, "# inline") {
		t.Fatalf("comentários perdidos:\n%s", text)
	}
	if !strings.Contains(text, "method: merge") {
		t.Fatalf("patch não aplicado:\n%s", text)
	}
}

func TestApplyRestoresOnPostRenameHashMismatch(t *testing.T) {
	cfg := newTestConfig(t, "")
	store := newTestStore(t, cfg)
	before, err := os.ReadFile(cfg.Path)
	if err != nil {
		t.Fatal(err)
	}
	preview, err := BuildPreview(cfg, store, Patch{Set: map[string]any{"delivery.pr": true}})
	if err != nil {
		t.Fatal(err)
	}
	afterRenameHook = func(path string) {
		_ = os.WriteFile(path, []byte("corrompido: [\n"), 0o644)
	}
	defer func() { afterRenameHook = nil }()
	if _, err := Apply(cfg, store, ApplyOptions{PreviewID: preview.PreviewID, Confirm: true, Reason: "x", Origin: OriginCLI}); err == nil {
		t.Fatal("apply deveria detectar hash divergente")
	}
	after, err := os.ReadFile(cfg.Path)
	if err != nil {
		t.Fatal(err)
	}
	if BytesHash(before) != BytesHash(after) {
		t.Fatal("arquivo não foi restaurado")
	}
}

func TestConfigEditRejectsWorktreePath(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, ".aiw", "worktrees", "run-1", ".aiw", "config.yaml")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(baseConfig), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{Root: root, Path: path}
	if _, err := Get(cfg, nil); err == nil || !strings.Contains(err.Error(), "worktree") {
		t.Fatalf("Get erro = %v", err)
	}
	if _, err := BuildPreview(cfg, nil, Patch{Set: map[string]any{"delivery.pr": true}}); err == nil || !strings.Contains(err.Error(), "worktree") {
		t.Fatalf("BuildPreview erro = %v", err)
	}
	if _, err := Apply(cfg, nil, ApplyOptions{PreviewID: "cp-0123456789abcdef", Confirm: true, Reason: "x", Origin: OriginCLI}); err == nil || !strings.Contains(err.Error(), "worktree") {
		t.Fatalf("Apply erro = %v", err)
	}
}

func TestRestartRequiredAfterApply(t *testing.T) {
	cfg := newTestConfig(t, "")
	store := newTestStore(t, cfg)
	writeDaemon(t, cfg, "old-hash", time.Now().Add(-time.Hour))
	preview, err := BuildPreview(cfg, store, Patch{Set: map[string]any{"delivery.pr": true}})
	if err != nil {
		t.Fatal(err)
	}
	if !preview.RestartRequired {
		t.Fatalf("preview deveria exigir restart: %+v", preview)
	}
	if _, err := Apply(cfg, store, ApplyOptions{PreviewID: preview.PreviewID, Confirm: true, Reason: "x", Origin: OriginCLI}); err != nil {
		t.Fatal(err)
	}
	info, err := Get(cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !info.RestartRequired {
		t.Fatalf("após apply com daemon antigo, restart_required deveria ser true: %+v", info)
	}
	if err := os.Remove(control.DaemonPath(cfg)); err != nil {
		t.Fatal(err)
	}
	info, err = Get(cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	if info.RestartRequired {
		t.Fatalf("sem daemon, restart_required deveria ser false: %+v", info)
	}
}

func TestPreviewAndApplyDurationListGate(t *testing.T) {
	cfg := newTestConfig(t, "")
	store := newTestStore(t, cfg)
	patch := Patch{Set: map[string]any{
		"delivery.ci_timeout":      "45m",
		"delivery.required_checks": []string{"verify", "security"},
		"workspace.gates.review":   "human",
		"stages.review.engine":     "fake",
	}}
	preview, err := BuildPreview(cfg, store, patch)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Apply(cfg, store, ApplyOptions{PreviewID: preview.PreviewID, Confirm: true, Reason: "x", Origin: OriginCLI}); err != nil {
		t.Fatal(err)
	}
	loaded, err := config.Load(cfg.Root, "")
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Delivery.CITimeout.Std() != 45*time.Minute {
		t.Fatalf("ci_timeout = %v", loaded.Delivery.CITimeout.Std())
	}
	if len(loaded.Delivery.RequiredChecks) != 2 {
		t.Fatalf("required_checks = %+v", loaded.Delivery.RequiredChecks)
	}
	if loaded.Workspace.GateModeFor("review") != config.GateHuman {
		t.Fatalf("gate review = %s", loaded.Workspace.GateModeFor("review"))
	}
	if loaded.Stages["review"].Engine != "fake" {
		t.Fatalf("stage review = %+v", loaded.Stages["review"])
	}
}

func TestAllowlistRejectsNewConfigFields(t *testing.T) {
	cfg := newTestConfig(t, "")
	paths := []string{
		"tasks.driver",
		"tasks.path",
		"tasks.states",
		"codebase.path",
		"codebase.remote",
		"codebase.branch",
		"codebase.test_commands",
		"delivery.mode",
		"workspace.test_commands",
	}
	for _, path := range paths {
		if _, err := resolveField(cfg, path); err == nil {
			t.Fatalf("%s deveria continuar fora da allowlist", path)
		} else if !strings.Contains(err.Error(), "fora da allowlist") {
			t.Fatalf("%s: erro = %v", path, err)
		}
	}
}

func TestPreviewAndApplyCodebaseLintCommands(t *testing.T) {
	root := t.TempDir()
	cfg := writeConfigContent(t, root, baseConfig+`codebase:
  path: .
  # comentário preservado
  test_commands: ["go test ./..."]
`)
	store := newTestStore(t, cfg)
	patch := Patch{Set: map[string]any{
		"codebase.lint_commands": []string{"golangci-lint run ./...", "ruff check ."},
	}}
	preview, err := BuildPreview(cfg, store, patch)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(preview.Diff, "lint_commands") {
		t.Fatalf("diff sem lint_commands:\n%s", preview.Diff)
	}
	if _, err := Apply(cfg, store, ApplyOptions{PreviewID: preview.PreviewID, Confirm: true, Reason: "lint", Origin: OriginCLI}); err != nil {
		t.Fatal(err)
	}
	loaded, err := config.Load(root, "")
	if err != nil {
		t.Fatal(err)
	}
	if got, want := loaded.LintCommands(), []string{"golangci-lint run ./...", "ruff check ."}; strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("LintCommands = %v, esperado %v", got, want)
	}
	if got := loaded.TestCommands(); len(got) != 1 || got[0] != "go test ./..." {
		t.Fatalf("test_commands alterado: %v", got)
	}
	raw, err := os.ReadFile(filepath.Join(root, ".aiw", "config.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "# comentário preservado") {
		t.Fatalf("comentário perdido no apply:\n%s", raw)
	}

	clearPreview, err := BuildPreview(loaded, store, Patch{Set: map[string]any{"codebase.lint_commands": []string{}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Apply(loaded, store, ApplyOptions{PreviewID: clearPreview.PreviewID, Confirm: true, Reason: "limpar", Origin: OriginCLI}); err != nil {
		t.Fatal(err)
	}
	cleared, err := config.Load(root, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(cleared.LintCommands()) != 0 {
		t.Fatalf("LintCommands deveria estar vazio: %v", cleared.LintCommands())
	}
}

func TestPreviewRejectsInvalidCodebaseLintCommands(t *testing.T) {
	cfg := newTestConfig(t, "")
	if _, err := BuildPreview(cfg, nil, Patch{Set: map[string]any{"codebase.lint_commands": 42}}); err == nil || !strings.Contains(err.Error(), "esperado lista de textos") {
		t.Fatalf("erro = %v", err)
	}
	if _, err := BuildPreview(cfg, nil, Patch{Set: map[string]any{"codebase.lint_commands": nil}}); err == nil || !strings.Contains(err.Error(), "valor nulo não permitido") {
		t.Fatalf("erro = %v", err)
	}
}

func TestPreviewAndApplyTasksStateFields(t *testing.T) {
	cfg := writeConfigContent(t, t.TempDir(), tasksConfig)
	store := newTestStore(t, cfg)
	patch := Patch{Set: map[string]any{
		"tasks.running_state":  "Doing",
		"tasks.done_state":     "Shipped",
		"tasks.failed_state":   "none",
		"tasks.pending_state":  "Backlog",
		"tasks.canceled_state": "Canceled",
	}}
	preview, err := BuildPreview(cfg, store, patch)
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"running_state", "done_state", "failed_state", "pending_state", "canceled_state"} {
		if !strings.Contains(preview.Diff, field) {
			t.Fatalf("diff sem %q:\n%s", field, preview.Diff)
		}
	}
	result, err := Apply(cfg, store, ApplyOptions{PreviewID: preview.PreviewID, Confirm: true, Reason: "estados linear", Origin: OriginCLI})
	if err != nil {
		t.Fatal(err)
	}
	if result.RestartRequired {
		t.Fatalf("sem daemon ativo, restart_required deveria ser false: %+v", result)
	}
	loaded, err := config.Load(cfg.Root, "")
	if err != nil {
		t.Fatal(err)
	}
	check := func(label string, sc config.SourceConfig) {
		t.Helper()
		if sc.RunningState != "Doing" || sc.DoneState != "Shipped" || sc.FailedState != "none" || sc.PendingState != "Backlog" || sc.CanceledState != "Canceled" {
			t.Fatalf("%s = %+v", label, sc)
		}
	}
	if loaded.Tasks == nil {
		t.Fatal("tasks ausente após apply")
	}
	check("tasks", *loaded.Tasks)
	check("source", loaded.Sources[loaded.DefaultSource])
}

func TestPreviewRejectsInvalidTasksStateType(t *testing.T) {
	cfg := writeConfigContent(t, t.TempDir(), tasksConfig)
	if _, err := BuildPreview(cfg, nil, Patch{Set: map[string]any{"tasks.canceled_state": 123}}); err == nil || !strings.Contains(err.Error(), "esperado texto") {
		t.Fatalf("erro = %v", err)
	}
}

func TestConfigPreviewDeliveryPollInterval(t *testing.T) {
	cfg := newTestConfig(t, "delivery:\n  mode: local\n")
	store := newTestStore(t, cfg)
	preview, err := BuildPreview(cfg, store, Patch{Set: map[string]any{"delivery.poll_interval": "5m"}})
	if err != nil {
		t.Fatalf("BuildPreview: %v", err)
	}
	if !strings.Contains(preview.Diff, "poll_interval") {
		t.Fatalf("diff sem poll_interval:\n%s", preview.Diff)
	}
	// Sem daemon ativo, restart_required é false por definição.
	if preview.RestartRequired {
		t.Fatalf("restart_required sem daemon = %v", preview.RestartRequired)
	}
	if _, err := Apply(cfg, store, ApplyOptions{
		PreviewID: preview.PreviewID,
		Confirm:   true,
		Reason:    "teste poll interval",
		Origin:    OriginCLI,
	}); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	reloaded, err := config.Load(cfg.Root, "")
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	if got := reloaded.Delivery.PollIntervalValue(); got != 5*time.Minute {
		t.Fatalf("poll_interval após apply = %s", got)
	}

	invalid := newTestConfig(t, "delivery:\n  mode: local\n")
	if _, err := BuildPreview(invalid, nil, Patch{Set: map[string]any{"delivery.poll_interval": "-1s"}}); err == nil || !strings.Contains(err.Error(), "delivery.poll_interval") {
		t.Fatalf("negativo deveria falhar com delivery.poll_interval: %v", err)
	}
}

func TestConfigPreviewDeliveryMaxAddedLines(t *testing.T) {
	cfg := newTestConfig(t, "delivery:\n  mode: local\n")
	store := newTestStore(t, cfg)
	preview, err := BuildPreview(cfg, store, Patch{Set: map[string]any{"delivery.max_added_lines": 0}})
	if err != nil {
		t.Fatalf("BuildPreview zero: %v", err)
	}
	if !strings.Contains(preview.Diff, "max_added_lines") {
		t.Fatalf("diff sem max_added_lines:\n%s", preview.Diff)
	}
	if _, err := Apply(cfg, store, ApplyOptions{
		PreviewID: preview.PreviewID,
		Confirm:   true,
		Reason:    "teste max added lines",
		Origin:    OriginCLI,
	}); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	reloaded, err := config.Load(cfg.Root, "")
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	if reloaded.Delivery.MaxAddedLines == nil || *reloaded.Delivery.MaxAddedLines != 0 {
		t.Fatalf("max_added_lines após apply = %+v, esperado 0 explícito", reloaded.Delivery.MaxAddedLines)
	}
	if got := reloaded.Delivery.MaxAddedLinesValue(); got != 0 {
		t.Fatalf("MaxAddedLinesValue após apply = %d", got)
	}

	invalid := newTestConfig(t, "delivery:\n  mode: local\n")
	if _, err := BuildPreview(invalid, nil, Patch{Set: map[string]any{"delivery.max_added_lines": -1}}); err == nil || !strings.Contains(err.Error(), "delivery.max_added_lines") {
		t.Fatalf("negativo deveria falhar com delivery.max_added_lines: %v", err)
	}
}
