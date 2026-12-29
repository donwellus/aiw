package cli

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/pipeline"
	"github.com/donwellus/aiw/internal/source"
)

const diagnoseCLIConfig = `engines:
  fake:
    driver: fake
defaults:
  engine: fake
telemetry:
  provider: noop
tasks:
  driver: folder
`

func diagnoseRun(id, worktree string) *pipeline.RunState {
	now := time.Now().UTC()
	return &pipeline.RunState{
		ID:       id,
		Task:     source.Task{ExternalID: "88", Title: "Diagnóstico CLI", Source: "github"},
		Source:   "github",
		Repo:     "owner/repo",
		Worktree: worktree,
		Status:   "paused",
		Stage:    "test",
		Stages: []pipeline.StageState{
			{Name: "intake", Status: "done", Engine: "fake", Model: "model-a", StartedAt: now.Add(-2 * time.Second), EndedAt: now.Add(-time.Second)},
			{Name: "requirements", Status: "done", Engine: "fake", Model: "model-a"},
			{Name: "architect", Status: "pending", Engine: "fake", Model: "model-a"},
			{Name: "implement", Status: "done", Engine: "fake"},
			{Name: "test", Status: "paused", Engine: "fake", Model: "model-b", CostUSD: 0.25},
			{Name: "review", Status: "pending"},
			{Name: "deliver", Status: "pending"},
		},
		Gates:     map[string]string{"spec": "approved", "plan": "pending"},
		Artifacts: map[string]string{},
		CreatedAt: now,
		UpdatedAt: now,
	}
}

func saveDiagnoseRun(t *testing.T, root string, run *pipeline.RunState) *config.Config {
	t.Helper()
	cfg, err := config.Load(root, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := pipeline.SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	return cfg
}

func writeDiagnoseEvents(t *testing.T, cfg *config.Config, runID string, lines ...string) {
	t.Helper()
	dir := filepath.Join(cfg.RunsDir(), runID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "events.jsonl"), []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func writeDiagnoseArtifact(t *testing.T, worktree, name, content string) {
	t.Helper()
	dir := filepath.Join(worktree, ".aiw-run")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func diagnoseEvent(t *testing.T, name string, fields map[string]any) string {
	t.Helper()
	entry := map[string]any{"time": "2026-12-24T10:00:00Z", "name": name}
	for key, value := range fields {
		entry[key] = value
	}
	data, err := json.Marshal(entry)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestDiagnoseHelpAndFlags(t *testing.T) {
	out, err := executeRoot(t, "--help")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "diagnose") {
		t.Fatalf("--help sem diagnose:\n%s", out)
	}
	cmd := newDiagnoseCommand(&rootOptions{})
	for _, name := range []string{"stage", "json", "tail", "engine-details", "raw"} {
		if cmd.Flags().Lookup(name) == nil {
			t.Fatalf("flag --%s ausente", name)
		}
	}
	if got := cmd.Flags().Lookup("tail").DefValue; got != "20" {
		t.Fatalf("default de --tail = %q; esperado 20", got)
	}
	out, err = executeRoot(t, "diagnose", "--help")
	if err != nil {
		t.Fatal(err)
	}
	for _, token := range []string{"--stage", "--json", "--tail", "20", "--engine-details", "--raw"} {
		if !strings.Contains(out, token) {
			t.Fatalf("diagnose --help sem %q:\n%s", token, out)
		}
	}
}

func TestDiagnoseUsageErrors(t *testing.T) {
	root := writeCLIConfig(t, diagnoseCLIConfig)
	worktree := t.TempDir()
	run := diagnoseRun("run-usage", worktree)
	cfg := saveDiagnoseRun(t, root, run)

	stdout, _, err := runCLIStreams(t, "", "--root", root, "diagnose")
	if err == nil || !strings.Contains(err.Error(), "informe o run-id") {
		t.Fatalf("sem run-id erro = %v, stdout=%q", err, stdout)
	}
	if stdout != "" {
		t.Fatalf("stdout deveria ficar vazio em erro: %q", stdout)
	}

	stdout, _, err = runCLIStreams(t, "", "--root", root, "diagnose", "run-inexistente")
	if err == nil || !strings.Contains(err.Error(), "run-inexistente") {
		t.Fatalf("run inexistente erro = %v", err)
	}
	if stdout != "" {
		t.Fatalf("stdout deveria ficar vazio: %q", stdout)
	}

	stdout, _, err = runCLIStreams(t, "", "--root", root, "diagnose", run.ID, "--tail", "-1")
	if err == nil || !strings.Contains(err.Error(), "--tail") {
		t.Fatalf("tail negativo erro = %v", err)
	}
	if stdout != "" {
		t.Fatalf("stdout deveria ficar vazio: %q", stdout)
	}

	stdout, _, err = runCLIStreams(t, "", "--root", root, "diagnose", run.ID, "--stage", "desconhecido")
	if err == nil || !strings.Contains(err.Error(), "intake") || !strings.Contains(err.Error(), "requirements") {
		t.Fatalf("stage inválido erro = %v", err)
	}
	if stdout != "" {
		t.Fatalf("stdout deveria ficar vazio: %q", stdout)
	}

	// --tail 0 comporta-se como default e --json continua JSON puro.
	stdout, _, err = runCLIStreams(t, "", "--root", root, "diagnose", run.ID, "--json", "--tail", "0")
	if err != nil {
		t.Fatalf("tail 0 falhou: %v", err)
	}
	var report struct {
		Tail int `json:"tail"`
	}
	if err := json.Unmarshal([]byte(stdout), &report); err != nil {
		t.Fatalf("stdout não é JSON puro: %v\n%s", err, stdout)
	}
	if report.Tail != 20 {
		t.Fatalf("tail = %d; esperado 20", report.Tail)
	}
	_ = cfg
}

func TestDiagnoseScenarios(t *testing.T) {
	type fixture struct {
		name       string
		build      func(t *testing.T, root, worktree string) (*config.Config, *pipeline.RunState)
		wantText   []string
		wantAction string
		validate   func(t *testing.T, report map[string]any)
	}
	fixtures := []fixture{
		{
			name: "failed",
			build: func(t *testing.T, root, worktree string) (*config.Config, *pipeline.RunState) {
				run := diagnoseRun("run-failed", worktree)
				run.Status = "failed"
				run.Error = "falha principal ghp_cli123456"
				run.Stages[4].Error = "exit 1"
				cfg := saveDiagnoseRun(t, root, run)
				writeDiagnoseEvents(t, cfg, run.ID,
					diagnoseEvent(t, "stage.failed", map[string]any{"stage": "test", "reason": "exit 1"}),
				)
				writeDiagnoseArtifact(t, worktree, "test.log", "primeira linha\nultima linha\n")
				return cfg, run
			},
			wantText:   []string{"== Resumo ==", "== Stages ==", "== Eventos relevantes ==", "== Artefatos-chave ==", "== CI ==", "stage.failed", "test.log", "<redacted>"},
			wantAction: "resume",
			validate: func(t *testing.T, report map[string]any) {
				summary := report["summary"].(map[string]any)
				if summary["error"] == "" || strings.Contains(summary["error"].(string), "ghp_cli123456") {
					t.Fatalf("summary.error inesperado: %v", summary["error"])
				}
			},
		},
		{
			name: "gate spec",
			build: func(t *testing.T, root, worktree string) (*config.Config, *pipeline.RunState) {
				run := diagnoseRun("run-gate-spec", worktree)
				run.Stage = "requirements"
				run.Gates["spec"] = "escalated"
				cfg := saveDiagnoseRun(t, root, run)
				writeDiagnoseEvents(t, cfg, run.ID,
					diagnoseEvent(t, "validation.rejected", map[string]any{"gate": "spec", "reason": "faltou critério"}),
					diagnoseEvent(t, "gate.escalated", map[string]any{"gate": "spec"}),
				)
				writeDiagnoseArtifact(t, worktree, "spec-review.md", "revisão\nBLOCKING: falta critério verificável\n")
				return cfg, run
			},
			wantText:   []string{"spec-review.md", "BLOCKING: falta critério verificável", "validation.rejected", "gate.escalated"},
			wantAction: "refine",
		},
		{
			name: "gate plan",
			build: func(t *testing.T, root, worktree string) (*config.Config, *pipeline.RunState) {
				run := diagnoseRun("run-gate-plan", worktree)
				run.Stage = "architect"
				run.Gates["plan"] = "escalated"
				cfg := saveDiagnoseRun(t, root, run)
				writeDiagnoseEvents(t, cfg, run.ID,
					diagnoseEvent(t, "gate.escalated", map[string]any{"gate": "plan"}),
				)
				writeDiagnoseArtifact(t, worktree, "plan-review.md", "BLOCKING: dividir em partes\n")
				return cfg, run
			},
			wantText:   []string{"plan-review.md", "BLOCKING: dividir em partes"},
			wantAction: "refine",
		},
		{
			name: "ci blocked",
			build: func(t *testing.T, root, worktree string) (*config.Config, *pipeline.RunState) {
				run := diagnoseRun("run-ci-blocked", worktree)
				run.Stage = "deliver"
				run.CIFix = &pipeline.CIFixState{
					LastError: "CI verify falhou",
					CILogs: map[string]pipeline.CILogState{
						"verify": {
							Check: "verify", Provider: "github", ProviderRunID: "11", ProviderJobID: "22",
							Conclusion: "FAILURE", URL: "https://github.example/checks/22",
						},
					},
				}
				cfg := saveDiagnoseRun(t, root, run)
				writeDiagnoseEvents(t, cfg, run.ID,
					diagnoseEvent(t, "ci.fix.blocked", map[string]any{"check": "verify", "reason": "CI falhou"}),
				)
				runDir := filepath.Join(cfg.RunsDir(), run.ID)
				if err := os.WriteFile(filepath.Join(runDir, "ci-failure-verify.log"), []byte("falha de ci\n"), 0o644); err != nil {
					t.Fatal(err)
				}
				writeDiagnoseArtifact(t, worktree, "ci-blockers.md", "Check: verify\nProvider: github\nRun: 11\nJob: 22\nCheck URL: https://github.example/checks/22\nConclusão: FAILURE\nArquivo do log: /tmp/inexistente.log\n")
				return cfg, run
			},
			wantText:   []string{"== CI ==", "verify", "FAILURE", "https://github.example/checks/22", "ci-failure-verify.log", "ci-blockers.md"},
			wantAction: "ci_decision",
			validate: func(t *testing.T, report map[string]any) {
				ci := report["ci"].([]any)
				if len(ci) != 1 {
					t.Fatalf("ci = %+v", ci)
				}
				entry := ci[0].(map[string]any)
				if entry["check"] != "verify" || entry["conclusion"] != "FAILURE" || entry["log_available"] != true {
					t.Fatalf("ci entry inesperada: %+v", entry)
				}
			},
		},
		{
			name: "needs input",
			build: func(t *testing.T, root, worktree string) (*config.Config, *pipeline.RunState) {
				run := diagnoseRun("run-needs-input", worktree)
				run.Status = "needs_input"
				run.Stage = "intake"
				cfg := saveDiagnoseRun(t, root, run)
				writeDiagnoseEvents(t, cfg, run.ID,
					diagnoseEvent(t, "run.needs_input", map[string]any{}),
					diagnoseEvent(t, "stage.needs_input", map[string]any{"stage": "intake"}),
					diagnoseEvent(t, "engine.call", map[string]any{"stage": "intake", "step": "intake", "engine": "fake"}),
				)
				writeDiagnoseArtifact(t, worktree, "questions.md", "Qual o escopo?\n")
				return cfg, run
			},
			wantText:   []string{"questions.md", "Qual o escopo?", "run.needs_input", "stage.needs_input"},
			wantAction: "resume",
		},
		{
			name: "delivery manual review",
			build: func(t *testing.T, root, worktree string) (*config.Config, *pipeline.RunState) {
				run := diagnoseRun("run-manual-review", worktree)
				run.Status = "paused"
				run.Stage = "deliver"
				run.PRURL = "https://github.example/owner/repo/pull/9"
				run.Delivery = &pipeline.DeliveryState{
					Provider:   "github",
					Kind:       "pull_request",
					Status:     "manual_review",
					URL:        run.PRURL,
					ExternalID: "9",
				}
				cfg := saveDiagnoseRun(t, root, run)
				writeDiagnoseEvents(t, cfg, run.ID)
				return cfg, run
			},
			wantText:   []string{"awaiting_review", "owner/repo/pull/9", "external_id=9"},
			wantAction: "merge",
			validate: func(t *testing.T, report map[string]any) {
				summary := report["summary"].(map[string]any)
				delivery := summary["delivery"].(map[string]any)
				if delivery["provider"] != "github" || delivery["status"] != "awaiting_review" {
					t.Fatalf("delivery inesperado: %+v", delivery)
				}
				if summary["pr_url"] != "https://github.example/owner/repo/pull/9" {
					t.Fatalf("pr_url inesperado: %v", summary["pr_url"])
				}
			},
		},
		{
			name: "delivery legacy pr review",
			build: func(t *testing.T, root, worktree string) (*config.Config, *pipeline.RunState) {
				run := diagnoseRun("run-legacy-pr-review", worktree)
				run.Status = "paused"
				run.Stage = "deliver"
				run.PRURL = "https://github.example/owner/repo/pull/9"
				run.Delivery = &pipeline.DeliveryState{
					Provider:   "github",
					Kind:       "pull_request",
					Status:     "pr_review",
					URL:        run.PRURL,
					ExternalID: "9",
				}
				cfg := saveDiagnoseRun(t, root, run)
				writeDiagnoseEvents(t, cfg, run.ID)
				return cfg, run
			},
			wantText:   []string{"awaiting_review", "owner/repo/pull/9", "external_id=9"},
			wantAction: "merge",
			validate: func(t *testing.T, report map[string]any) {
				summary := report["summary"].(map[string]any)
				delivery := summary["delivery"].(map[string]any)
				if delivery["status"] != "awaiting_review" {
					t.Fatalf("delivery inesperado: %+v", delivery)
				}
			},
		},
		{
			name: "delivery needs decision",
			build: func(t *testing.T, root, worktree string) (*config.Config, *pipeline.RunState) {
				run := diagnoseRun("run-needs-decision", worktree)
				run.Status = "paused"
				run.Stage = "deliver"
				run.PRURL = "https://github.example/owner/repo/pull/9"
				run.Delivery = &pipeline.DeliveryState{
					Provider:   "github",
					Kind:       "pull_request",
					Status:     "needs_decision",
					URL:        run.PRURL,
					ExternalID: "9",
				}
				cfg := saveDiagnoseRun(t, root, run)
				writeDiagnoseEvents(t, cfg, run.ID)
				return cfg, run
			},
			wantText:   []string{"needs_decision", "owner/repo/pull/9"},
			wantAction: "",
			validate: func(t *testing.T, report map[string]any) {
				summary := report["summary"].(map[string]any)
				delivery := summary["delivery"].(map[string]any)
				if delivery["status"] != "needs_decision" {
					t.Fatalf("delivery inesperado: %+v", delivery)
				}
			},
		},
	}

	for _, tc := range fixtures {
		t.Run(tc.name, func(t *testing.T) {
			root := writeCLIConfig(t, diagnoseCLIConfig)
			worktree := t.TempDir()
			cfg, run := tc.build(t, root, worktree)

			stdout, _, err := runCLIStreams(t, "", "--root", root, "diagnose", run.ID)
			if err != nil {
				t.Fatalf("diagnose texto falhou: %v\n%s", err, stdout)
			}
			for _, want := range tc.wantText {
				if !strings.Contains(stdout, want) {
					t.Fatalf("texto sem %q:\n%s", want, stdout)
				}
			}

			jsonOut, _, err := runCLIStreams(t, "", "--root", root, "diagnose", run.ID, "--json")
			if err != nil {
				t.Fatalf("diagnose json falhou: %v\n%s", err, jsonOut)
			}
			var report map[string]any
			if err := json.Unmarshal([]byte(jsonOut), &report); err != nil {
				t.Fatalf("json inválido: %v\n%s", err, jsonOut)
			}
			summary := report["summary"].(map[string]any)
			next := summary["next_step"].(map[string]any)
			if next["action"] != tc.wantAction {
				t.Fatalf("next_step.action = %v; esperado %s", next["action"], tc.wantAction)
			}
			if tc.validate != nil {
				tc.validate(t, report)
			}
			if _, ok := summary["stage_filter"]; ok {
				t.Fatalf("stage_filter não deveria estar presente sem --stage: %+v", summary)
			}
			if _, ok := report["engine_details"]; ok {
				t.Fatal("engine_details não deveria estar presente sem flag")
			}
			if _, ok := report["raw"]; ok {
				t.Fatal("raw não deveria estar presente sem flag")
			}
			_ = cfg
		})
	}
}

func TestDiagnoseStageFilterTailAndRaw(t *testing.T) {
	root := writeCLIConfig(t, diagnoseCLIConfig)
	worktree := t.TempDir()
	run := diagnoseRun("run-stage-tail", worktree)
	run.Stage = "implement"
	cfg := saveDiagnoseRun(t, root, run)
	lines := []string{
		diagnoseEvent(t, "validation.rejected", map[string]any{"gate": "spec", "reason": "spec"}),
		diagnoseEvent(t, "gate.escalated", map[string]any{"gate": "plan"}),
	}
	for i := 0; i < 60; i++ {
		lines = append(lines, diagnoseEvent(t, "stage.failed", map[string]any{"stage": "implement", "reason": "falha"}))
	}
	writeDiagnoseEvents(t, cfg, run.ID, lines...)
	writeDiagnoseArtifact(t, worktree, "spec-review.md", "BLOCKING: spec\n")
	writeDiagnoseArtifact(t, worktree, "plan-review.md", "BLOCKING: plan\n")

	jsonOut, _, err := runCLIStreams(t, "", "--root", root, "diagnose", run.ID, "--stage", "architect", "--json")
	if err != nil {
		t.Fatalf("stage filter falhou: %v\n%s", err, jsonOut)
	}
	var report struct {
		Summary struct {
			StageFilter string `json:"stage_filter"`
		} `json:"summary"`
		Stages    []map[string]any `json:"stages"`
		Events    []map[string]any `json:"events"`
		Artifacts []map[string]any `json:"artifacts"`
	}
	if err := json.Unmarshal([]byte(jsonOut), &report); err != nil {
		t.Fatal(err)
	}
	if report.Summary.StageFilter != "architect" {
		t.Fatalf("stage_filter = %q", report.Summary.StageFilter)
	}
	if len(report.Stages) != 1 || report.Stages[0]["name"] != "architect" {
		t.Fatalf("stages filtrados inesperados: %+v", report.Stages)
	}
	if len(report.Events) != 1 || report.Events[0]["name"] != "gate.escalated" {
		t.Fatalf("events filtrados inesperados: %+v", report.Events)
	}
	if len(report.Artifacts) != 1 || report.Artifacts[0]["name"] != "plan-review.md" {
		t.Fatalf("artifacts filtrados inesperados: %+v", report.Artifacts)
	}
	textOut, _, err := runCLIStreams(t, "", "--root", root, "diagnose", run.ID, "--stage", "architect")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(textOut, "filtro: stage=architect") {
		t.Fatalf("texto sem filtro de estágio:\n%s", textOut)
	}
	if strings.Contains(textOut, "spec-review.md") {
		t.Fatalf("artefato de outro estágio vazou:\n%s", textOut)
	}

	// Estágio válido sem eventos/artefatos não falha.
	emptyOut, _, err := runCLIStreams(t, "", "--root", root, "diagnose", run.ID, "--stage", "deliver", "--json")
	if err != nil {
		t.Fatalf("estágio vazio falhou: %v\n%s", err, emptyOut)
	}

	// --tail 50 retorna 50; --tail 0 retorna default 20.
	for _, tc := range []struct {
		tail string
		want int
	}{
		{"50", 50},
		{"0", 20},
		{"200", 62},
	} {
		out, _, err := runCLIStreams(t, "", "--root", root, "diagnose", run.ID, "--tail", tc.tail, "--json")
		if err != nil {
			t.Fatalf("tail %s falhou: %v", tc.tail, err)
		}
		var decoded struct {
			Events []map[string]any `json:"events"`
			Tail   int              `json:"tail"`
		}
		if err := json.Unmarshal([]byte(out), &decoded); err != nil {
			t.Fatal(err)
		}
		if len(decoded.Events) != tc.want {
			t.Fatalf("tail %s: %d eventos; esperado %d", tc.tail, len(decoded.Events), tc.want)
		}
	}

	// --raw com segredo redigido e truncado; sem flag, ausente.
	runDir := filepath.Join(cfg.RunsDir(), run.ID)
	rawText := strings.Repeat("dado ", 8000) + " ghp_cliraw123456"
	record := map[string]any{
		"time": "2026-12-24T10:00:00Z", "name": "engine.error",
		"stage": "implement", "step": "implement", "engine": "fake",
		"command": "fake --prompt <prompt>", "exit_code": 1, "stderr": "erro sk-clistderr",
		"raw": rawText, "raw_truncated": false, "raw_original_bytes": len(rawText),
		"artifact_paths": []string{filepath.Join(runDir, "engine-errors.jsonl")},
	}
	data, _ := json.Marshal(record)
	if err := os.WriteFile(filepath.Join(runDir, "engine-errors.jsonl"), append(data, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	rawOut, stderr, err := runCLIStreams(t, "", "--root", root, "diagnose", run.ID, "--raw", "--json")
	if err != nil {
		t.Fatalf("raw falhou: %v\n%s", err, rawOut)
	}
	var rawReport struct {
		Raw []map[string]any `json:"raw"`
	}
	if err := json.Unmarshal([]byte(rawOut), &rawReport); err != nil {
		t.Fatalf("raw não é JSON puro: %v\n%s\nstderr=%s", err, rawOut, stderr)
	}
	if len(rawReport.Raw) != 1 {
		t.Fatalf("raw inesperado: %+v", rawReport.Raw)
	}
	for _, secret := range []string{"ghp_cliraw123456", "sk-clistderr"} {
		if strings.Contains(rawOut, secret) {
			t.Fatalf("segredo %q vazou em --raw", secret)
		}
	}
	if rawReport.Raw[0]["raw_truncated"] != true {
		t.Fatalf("raw_truncated = %v", rawReport.Raw[0]["raw_truncated"])
	}
}

func TestDiagnoseEngineDetailsDegradedAndConfigWarnings(t *testing.T) {
	configWithWarning := strings.Replace(legacyCLIConfig, "opencode: {driver: fake}", "opencode: {driver: opencode}", 1)
	root := writeCLIConfig(t, configWithWarning)
	worktree := t.TempDir()
	run := diagnoseRun("run-engine-details", worktree)
	run.Stages[0].Engine = "opencode"
	cfg := saveDiagnoseRun(t, root, run)
	writeDiagnoseEvents(t, cfg, run.ID,
		diagnoseEvent(t, "engine.call", map[string]any{"stage": "intake", "step": "intake", "engine": "opencode"}),
	)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("AIW_DIAGNOSE_OPENCODE_DB", filepath.Join(t.TempDir(), "ausente.db"))

	stdout, stderr, err := runCLIStreams(t, "", "--root", root, "diagnose", run.ID, "--engine-details", "--json")
	if err != nil {
		t.Fatalf("engine-details degradado falhou: %v\nstderr=%s", err, stderr)
	}
	if strings.Contains(stdout, "aviso:") {
		t.Fatalf("stdout não pode conter avisos:\n%s", stdout)
	}
	if len(avisoLines(stderr)) == 0 {
		t.Fatalf("warnings de config deveriam ir para stderr:\n%s", stderr)
	}
	var report struct {
		EngineDetails []struct {
			Engine    string   `json:"engine"`
			Available bool     `json:"available"`
			Warnings  []string `json:"warnings"`
			Items     []any    `json:"items"`
		} `json:"engine_details"`
	}
	if err := json.Unmarshal([]byte(stdout), &report); err != nil {
		t.Fatalf("stdout não é JSON puro: %v\n%s", err, stdout)
	}
	if len(report.EngineDetails) == 0 {
		t.Fatalf("engine_details ausente: %+v", report)
	}
	found := false
	for _, detail := range report.EngineDetails {
		if detail.Engine == "opencode" {
			found = true
			if detail.Available || len(detail.Warnings) == 0 || detail.Items == nil {
				t.Fatalf("detalhe opencode degradado inesperado: %+v", detail)
			}
		}
	}
	if !found {
		t.Fatalf("engine opencode ausente: %+v", report.EngineDetails)
	}
}

func TestDiagnoseReadOnlyCLI(t *testing.T) {
	root := writeCLIConfig(t, diagnoseCLIConfig)
	worktree := t.TempDir()
	run := diagnoseRun("run-readonly", worktree)
	run.Status = "failed"
	cfg := saveDiagnoseRun(t, root, run)
	writeDiagnoseEvents(t, cfg, run.ID,
		diagnoseEvent(t, "stage.failed", map[string]any{"stage": "test"}),
	)
	writeDiagnoseArtifact(t, worktree, "test.log", "falha\n")

	beforeRoot := snapshotDir(t, root)
	beforeWorktree := snapshotDir(t, worktree)
	t.Setenv("AIW_DIAGNOSE_OPENCODE_DB", filepath.Join(t.TempDir(), "nao-existe.db"))
	t.Setenv("AIW_DIAGNOSE_CLAUDE_PROJECTS_DIR", filepath.Join(t.TempDir(), "nao-existe"))
	for _, args := range [][]string{
		{"diagnose", run.ID, "--json"},
		{"diagnose", run.ID, "--json", "--raw", "--engine-details"},
		{"diagnose", run.ID},
	} {
		all := append([]string{"--root", root}, args...)
		if _, _, err := runCLIStreams(t, "", all...); err != nil {
			t.Fatalf("%v falhou: %v", args, err)
		}
	}
	assertDirSnapshotEqual(t, beforeRoot, snapshotDir(t, root))
	assertDirSnapshotEqual(t, beforeWorktree, snapshotDir(t, worktree))
	if _, err := os.Stat(filepath.Join(root, ".aiw", "state")); !os.IsNotExist(err) {
		t.Fatalf(".aiw/state não deveria ser criado: %v", err)
	}
}

type dirSnapshotEntry struct {
	Size int64
	Mode os.FileMode
	Hash string
}

func snapshotDir(t *testing.T, root string) map[string]dirSnapshotEntry {
	t.Helper()
	out := map[string]dirSnapshotEntry{}
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		if entry.IsDir() {
			out[rel+"/"] = dirSnapshotEntry{Mode: info.Mode()}
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(data)
		out[rel] = dirSnapshotEntry{Size: info.Size(), Mode: info.Mode(), Hash: hex.EncodeToString(sum[:])}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func assertDirSnapshotEqual(t *testing.T, before, after map[string]dirSnapshotEntry) {
	t.Helper()
	if len(before) != len(after) {
		t.Fatalf("árvore mudou: antes=%d depois=%d", len(before), len(after))
	}
	for path, want := range before {
		got, ok := after[path]
		if !ok {
			t.Fatalf("arquivo removido: %s", path)
		}
		if got != want {
			t.Fatalf("arquivo alterado: %s antes=%+v depois=%+v", path, want, got)
		}
	}
}
