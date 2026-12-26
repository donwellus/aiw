package pipeline

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/source"
	"github.com/donwellus/aiw/internal/telemetry"
	"github.com/donwellus/aiw/prompts"
)

func TestParsePRArtifact(t *testing.T) {
	t.Parallel()
	valid := []struct {
		name  string
		input string
		title string
		body  string
	}{
		{
			name:  "simples",
			input: "title: fix(ethos): corrige fluxo\n\n## Resumo\n\nCorrige o fluxo.\n",
			title: "fix(ethos): corrige fluxo",
			body:  "## Resumo\n\nCorrige o fluxo.",
		},
		{
			name:  "crlf",
			input: "title: feat: adiciona\r\n\r\nCorpo\r\n",
			title: "feat: adiciona",
			body:  "Corpo",
		},
		{
			name:  "linhas iniciais em branco",
			input: "\n \ntitle: chore: ajusta\n\nCorpo\n",
			title: "chore: ajusta",
			body:  "Corpo",
		},
	}
	for _, tc := range valid {
		t.Run(tc.name, func(t *testing.T) {
			title, body, detail := parsePRArtifact(tc.input)
			if detail != "" {
				t.Fatalf("detail = %q", detail)
			}
			if title != tc.title || body != tc.body {
				t.Fatalf("title=%q body=%q", title, body)
			}
		})
	}

	invalid := []struct {
		name   string
		input  string
		detail string
	}{
		{"ausente", "", "empty_file"},
		{"vazio", "\n \n", "empty_file"},
		{"sem titulo", "## Resumo\n\nCorpo\n", "title_missing"},
		{"titulo vazio", "title:   \n\nCorpo\n", "title_empty"},
		{"titulo multilinha", "title: feat: um\ntitle: dois\n\nCorpo\n", "title_multiline"},
		{"titulo longo", "title: " + strings.Repeat("a", 257) + "\n\nCorpo\n", "title_too_long"},
		{"titulo com prefixo aiw", "title: aiw: feat: x\n\nCorpo\n", "title_aiw_prefix"},
		{"titulo com prefixo AIW", "title: AIW: feat: x\n\nCorpo\n", "title_aiw_prefix"},
		{"titulo com prefixo Aiw", "title: Aiw: feat: x\n\nCorpo\n", "title_aiw_prefix"},
		{"corpo vazio", "title: feat: um\n\n   \n", "body_empty"},
		{"termina no titulo", "title: feat: um", "body_empty"},
	}
	for _, tc := range invalid {
		t.Run(tc.name, func(t *testing.T) {
			_, _, detail := parsePRArtifact(tc.input)
			if detail != tc.detail {
				t.Fatalf("detail = %q, esperado %q", detail, tc.detail)
			}
		})
	}
}

func TestPrepareAgentPRBody(t *testing.T) {
	t.Parallel()
	makePipeline := func(sourceDriver string) *Pipeline {
		cfg := &config.Config{Sources: map[string]config.SourceConfig{
			"github": {Driver: "github"},
			"linear": {Driver: "linear"},
			"folder": {Driver: "folder"},
		}}
		return New(cfg)
	}
	run := func(sourceName, id string) *RunState {
		return &RunState{ID: "run-1", Source: sourceName, Task: source.Task{ExternalID: id, Source: sourceName}}
	}

	t.Run("github sem vinculo nem run", func(t *testing.T) {
		p := makePipeline("github")
		body := p.prepareAgentPRBody(run("github", "123"), "Resumo")
		if !strings.HasSuffix(body, "Resumo\n\nCloses #123\nRun: run-1\n") {
			t.Fatalf("body = %q", body)
		}
		if strings.Count(body, "Closes #123") != 1 || strings.Count(body, "Run: run-1") != 1 {
			t.Fatalf("duplicou: %q", body)
		}
	})

	t.Run("github deduplica variantes", func(t *testing.T) {
		p := makePipeline("github")
		body := p.prepareAgentPRBody(run("github", "123"), "Resumo\n\nFixes #123\nCloses 123\nRun: run-1\nrun: run-1\n")
		if strings.Count(body, "Closes #123") != 1 {
			t.Fatalf("vinculo duplicado: %q", body)
		}
		if strings.Count(body, "Run: run-1") != 1 {
			t.Fatalf("run duplicada: %q", body)
		}
	})

	t.Run("run id em url nao duplica", func(t *testing.T) {
		p := makePipeline("github")
		body := p.prepareAgentPRBody(run("github", "123"), "Ver https://example.test/runs/run-1")
		if strings.Contains(body, "Run: run-1") {
			t.Fatalf("não deveria acrescentar Run: %q", body)
		}
	})

	t.Run("linear", func(t *testing.T) {
		p := makePipeline("linear")
		body := p.prepareAgentPRBody(run("linear", "ENG-123"), "Resumo")
		if !strings.Contains(body, "Fixes ENG-123") {
			t.Fatalf("body = %q", body)
		}
		if strings.Contains(body, "Closes #") {
			t.Fatalf("linear não deveria usar Closes #: %q", body)
		}
	})

	t.Run("folder sem vinculo inventado", func(t *testing.T) {
		p := makePipeline("folder")
		body := p.prepareAgentPRBody(run("folder", "001"), "Resumo")
		if strings.Contains(body, "Closes") || strings.Contains(body, "Fixes") {
			t.Fatalf("folder não deveria inventar vínculo: %q", body)
		}
		if !strings.Contains(body, "Run: run-1") {
			t.Fatalf("run ausente: %q", body)
		}
	})

	t.Run("prosa nao conta como vinculo", func(t *testing.T) {
		p := makePipeline("github")
		body := p.prepareAgentPRBody(run("github", "123"), "- Closes #123 em lista\n\n> Closes #123")
		if strings.Count(body, "Closes #123") != 3 {
			t.Fatalf("lista/blockquote não podem ser deduplicados: %q", body)
		}
	})
}

func TestRunPRMetaAgentUsesPreexistingArtifact(t *testing.T) {
	t.Setenv("AIW_FAKE_PR_PREEXISTING", "title: fix(ethos): metadado válido\n\nCorpo do agente.\n\nCloses #123\nRun: run-fixo\n")
	_, cfg, ref, task, _ := setupGitHubPRProject(t, "github", "github", "123")
	cfg.Delivery.PRMeta = "agent"
	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()
	seam := installPRSeam(p, "https://github.com/owner/repo/pull/200")
	res, err := p.Run(context.Background(), task, ref, "", Options{AutoApprove: true, DisableWriteBack: true})
	if !errors.Is(err, ErrDeliveryPending) || res == nil {
		t.Fatalf("Run = %+v, %v", res, err)
	}
	run, err := LoadRun(cfg, res.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if seam.Calls != 1 {
		t.Fatalf("seam calls = %d", seam.Calls)
	}
	if seam.Title != "fix(ethos): metadado válido" {
		t.Fatalf("title = %q", seam.Title)
	}
	if !strings.Contains(seam.Body, "Corpo do agente.") {
		t.Fatalf("body = %q", seam.Body)
	}
	if strings.Count(seam.Body, "Closes #123") != 1 || strings.Count(seam.Body, "Run: "+run.ID) != 1 {
		t.Fatalf("vínculo/run duplicados: %q", seam.Body)
	}
	subject := strings.TrimSpace(runTestGit(t, run.Worktree, "log", "-1", "--pretty=%s"))
	if subject != "fix(ethos): metadado válido" {
		t.Fatalf("commit subject = %q", subject)
	}
	if countStepEngineCalls(t, cfg, run.ID, "pr") != 0 {
		t.Fatal("artefato pré-existente não deveria chamar o engine pr")
	}
	prArtifact := filepath.Join(run.Worktree, ".aiw-run", "pr.md")
	data, err := os.ReadFile(prArtifact)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "pull/200") || !strings.Contains(string(data), "title: fix(ethos): metadado válido") {
		t.Fatalf("pr.md em agent não pode receber a URL do PR: %q", string(data))
	}
}

func TestRunPRMetaAgentEngineWritesArtifact(t *testing.T) {
	t.Setenv("AIW_FAKE_PR_META", "title: feat(api): metadado gerado\n\nCorpo gerado.\n")
	_, cfg, ref, task, _ := setupGitHubPRProject(t, "github", "github", "123")
	cfg.Delivery.PRMeta = "agent"
	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()
	seam := installPRSeam(p, "https://github.com/owner/repo/pull/201")
	res, err := p.Run(context.Background(), task, ref, "", Options{AutoApprove: true, DisableWriteBack: true})
	if !errors.Is(err, ErrDeliveryPending) || res == nil {
		t.Fatalf("Run = %+v, %v", res, err)
	}
	run, _ := LoadRun(cfg, res.RunID)
	if seam.Title != "feat(api): metadado gerado" {
		t.Fatalf("title = %q", seam.Title)
	}
	if countStepEngineCalls(t, cfg, run.ID, "pr") != 1 {
		t.Fatal("engine pr deveria ser chamado uma vez")
	}
}

func TestRunPRMetaAgentEngineStdout(t *testing.T) {
	t.Setenv("AIW_FAKE_PR_META", "stdout:title: chore: via stdout\n\nCorpo via stdout.\n")
	_, cfg, ref, task, _ := setupGitHubPRProject(t, "github", "github", "123")
	cfg.Delivery.PRMeta = "agent"
	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()
	seam := installPRSeam(p, "https://github.com/owner/repo/pull/202")
	res, err := p.Run(context.Background(), task, ref, "", Options{AutoApprove: true, DisableWriteBack: true})
	if !errors.Is(err, ErrDeliveryPending) || res == nil {
		t.Fatalf("Run = %+v, %v", res, err)
	}
	if seam.Title != "chore: via stdout" {
		t.Fatalf("title = %q", seam.Title)
	}
}

func TestRunPRMetaFallbackFormats(t *testing.T) {
	cases := []struct {
		name   string
		env    string
		reason string
		detail string
	}{
		{"missing", "empty", "missing", ""},
		{"invalid", "-", "invalid", "title_missing"},
		{"engine_error", "", "engine_error", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.env != "" {
				t.Setenv("AIW_FAKE_PR_META", tc.env)
			}
			if tc.name == "engine_error" {
				t.Setenv("AIW_FAKE_PR_ERROR", "boom")
			}
			_, cfg, ref, task, _ := setupGitHubPRProject(t, "github", "github", "123")
			cfg.Delivery.PRMeta = "agent"
			p := New(cfg)
			p.Telemetry = telemetry.NewRecorder()
			seam := installPRSeam(p, "https://github.com/owner/repo/pull/203")
			res, err := p.Run(context.Background(), task, ref, "", Options{AutoApprove: true, DisableWriteBack: true})
			if !errors.Is(err, ErrDeliveryPending) || res == nil {
				t.Fatalf("Run = %+v, %v", res, err)
			}
			run, _ := LoadRun(cfg, res.RunID)
			if seam.Title != "feat(fake): metadado de PR" {
				t.Fatalf("title = %q", seam.Title)
			}
			subject := strings.TrimSpace(runTestGit(t, run.Worktree, "log", "-1", "--pretty=%s"))
			if subject != "feat(fake): metadado de PR" {
				t.Fatalf("subject = %q", subject)
			}
			event := lastPRMetaEvent(t, cfg, run.ID, "delivery.pr_meta_fallback")
			if event == nil {
				t.Fatal("evento de fallback ausente")
			}
			if event["reason"] != tc.reason {
				t.Fatalf("reason = %v, esperado %q", event["reason"], tc.reason)
			}
			if event["path"] != filepath.Join(run.Worktree, ".aiw-run", "pr.md") {
				t.Fatalf("path = %v", event["path"])
			}
			if tc.detail != "" && event["detail"] != tc.detail {
				t.Fatalf("detail = %v, esperado %q", event["detail"], tc.detail)
			}
		})
	}
}

func TestRunPRMetaFallbackMatrix(t *testing.T) {
	cases := []struct {
		name           string
		preexisting    string
		meta           string
		engineErr      string
		reason         string
		detail         string
		engineCalls    int
		removeArtifact bool
	}{
		{
			name:        "artefato vazio",
			preexisting: "\n \n",
			reason:      "invalid",
			detail:      "empty_file",
		},
		{
			name:        "artefato sem title",
			preexisting: "## Resumo\n\nCorpo sem cabeçalho.\n",
			reason:      "invalid",
			detail:      "title_missing",
		},
		{
			name:        "titulo multilinha",
			preexisting: "title: feat: primeiro\ntitle: segundo\n\nCorpo.\n",
			reason:      "invalid",
			detail:      "title_multiline",
		},
		{
			name:        "titulo com 257 runas",
			preexisting: "title: " + strings.Repeat("a", 257) + "\n\nCorpo.\n",
			reason:      "invalid",
			detail:      "title_too_long",
		},
		{
			name:        "corpo vazio",
			preexisting: "title: feat: título\n\n   \n",
			reason:      "invalid",
			detail:      "body_empty",
		},
		{
			name:           "engine grava artefato valido mas falha",
			meta:           "title: feat: metadado gravado\n\nCorpo gravado pelo engine.\n",
			engineErr:      "boom",
			reason:         "engine_error",
			detail:         "falha simulada do engine pr: boom",
			engineCalls:    1,
			removeArtifact: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p, cfg, run, seam := runPRMetaScenario(t, prMetaScenario{
				preexisting: tc.preexisting,
				meta:        tc.meta,
				engineErr:   tc.engineErr,
			})
			event := assertPRMetaFallbackBase(t, p, run, seam, tc.reason)
			if event["detail"] != tc.detail {
				t.Fatalf("detail = %v, esperado %q", event["detail"], tc.detail)
			}
			if tc.removeArtifact {
				artifact := filepath.Join(run.Worktree, ".aiw-run", "pr.md")
				if _, err := os.Stat(artifact); !os.IsNotExist(err) {
					t.Fatalf("artefato de engine com erro deveria ser removido: %v", err)
				}
			}
			if countStepEngineCalls(t, cfg, run.ID, "pr") != tc.engineCalls {
				t.Fatalf("engine pr chamado %d vez(es), esperado %d", countStepEngineCalls(t, cfg, run.ID, "pr"), tc.engineCalls)
			}
		})
	}
}

func TestRunPRMetaFallbackReadError(t *testing.T) {
	p, cfg, run, seam := runPRMetaScenario(t, prMetaScenario{preexistingDir: true})
	event := assertPRMetaFallbackBase(t, p, run, seam, "read_error")
	detail, _ := event["detail"].(string)
	if !strings.Contains(detail, "diretório") {
		t.Fatalf("detail = %q, esperado erro de diretório", detail)
	}
	if countStepEngineCalls(t, cfg, run.ID, "pr") != 0 {
		t.Fatal("artefato ilegível não deveria chamar o engine pr")
	}
}

func TestRunPRMetaFallbackWriteError(t *testing.T) {
	p, cfg, run, seam := runPRMetaScenario(t, prMetaScenario{
		blockArtifactDir: true,
		meta:             "stdout:title: feat: via stdout\n\nCorpo via stdout.\n",
	})
	// Sem .aiw-run utilizável, o pr.json fica ilegível e a entrega bloqueia.
	if seam.Calls != 0 {
		t.Fatalf("não deveria criar PR: %+v", seam)
	}
	blocked := lastPRMetaEvent(t, cfg, run.ID, "delivery.pr_json_blocked")
	if blocked == nil {
		t.Fatalf("evento delivery.pr_json_blocked ausente; logs=%v", p.Log)
	}
	if reason, _ := blocked["reason"].(string); reason != "read_error" {
		t.Fatalf("reason = %q; esperado read_error", reason)
	}
	if countStepEngineCalls(t, cfg, run.ID, "pr") != 2 {
		t.Fatalf("esperado 1 geração de pr.md + 1 retry do pr.json, foi %d", countStepEngineCalls(t, cfg, run.ID, "pr"))
	}
}

func TestRunPRMetaFallbackRenderError(t *testing.T) {
	p, cfg, run, seam := runPRMetaScenario(t, prMetaScenario{
		customPrompt: "{{if .Task.Title}}{{.Task.Missing}}{{end}}",
	})
	event := assertPRMetaFallbackBase(t, p, run, seam, "render_error")
	if detail, _ := event["detail"].(string); strings.TrimSpace(detail) == "" {
		t.Fatal("render_error deveria registrar detail")
	}
	if countStepEngineCalls(t, cfg, run.ID, "pr") != 0 {
		t.Fatal("falha de renderização não deveria chamar o engine pr")
	}
}

type prMetaScenario struct {
	preexisting      string
	preexistingDir   bool
	blockArtifactDir bool
	meta             string
	engineErr        string
	customPrompt     string
}

// runPRMetaScenario executa o pipeline completo com pr_meta: agent e devolve os
// elementos necessários para validar o fallback (commit, título/corpo do PR e
// eventos). O pipeline fake grava o artefato no estágio implement.
func runPRMetaScenario(t *testing.T, sc prMetaScenario) (*Pipeline, *config.Config, *RunState, *prSeamCapture) {
	t.Helper()
	if sc.preexisting != "" {
		t.Setenv("AIW_FAKE_PR_PREEXISTING", sc.preexisting)
	}
	if sc.preexistingDir {
		t.Setenv("AIW_FAKE_PR_PREEXISTING_DIR", "1")
	}
	if sc.blockArtifactDir {
		t.Setenv("AIW_FAKE_PR_BLOCK_ARTIFACT_DIR", "1")
	}
	if sc.meta != "" {
		t.Setenv("AIW_FAKE_PR_META", sc.meta)
	}
	if sc.engineErr != "" {
		t.Setenv("AIW_FAKE_PR_ERROR", sc.engineErr)
	}
	_, cfg, ref, task, _ := setupGitHubPRProject(t, "github", "github", "123")
	cfg.Delivery.PRMeta = "agent"
	var p *Pipeline
	if sc.customPrompt != "" {
		dir := filepath.Join(cfg.Root, ".aiw", "prompts-test")
		writeTestFile(t, filepath.Join(dir, "pr.md"), sc.customPrompt)
		set, warnings, err := prompts.Load(dir)
		if err != nil {
			t.Fatalf("prompts.Load: %v", err)
		}
		if len(warnings) != 0 {
			t.Fatalf("warnings inesperados: %+v", warnings)
		}
		p = NewWithPrompts(cfg, set)
	} else {
		p = New(cfg)
	}
	p.Telemetry = telemetry.NewRecorder()
	seam := installPRSeam(p, "https://github.com/owner/repo/pull/299")
	res, err := p.Run(context.Background(), task, ref, "", Options{AutoApprove: true, DisableWriteBack: true})
	if !errors.Is(err, ErrDeliveryPending) || res == nil {
		t.Fatalf("Run = %+v, %v", res, err)
	}
	run, err := LoadRun(cfg, res.RunID)
	if err != nil {
		t.Fatal(err)
	}
	return p, cfg, run, seam
}

// assertPRMetaFallbackBase valida a entrega pelo pr.json válido do fake (o
// pr.md inválido é apenas diagnóstico) e exige exatamente um
// delivery.pr_meta_fallback com path absoluto.
func assertPRMetaFallbackBase(t *testing.T, p *Pipeline, run *RunState, seam *prSeamCapture, reason string) map[string]any {
	t.Helper()
	if seam.Title != "feat(fake): metadado de PR" {
		t.Fatalf("title = %q", seam.Title)
	}
	wantBody := p.prBody(run, p.readWork(run, "spec.md"))
	if seam.Body != wantBody {
		t.Fatalf("corpo = %q, esperado %q", seam.Body, wantBody)
	}
	subject := strings.TrimSpace(runTestGit(t, run.Worktree, "log", "-1", "--pretty=%s"))
	if subject != "feat(fake): metadado de PR" {
		t.Fatalf("subject = %q", subject)
	}
	var events []map[string]any
	for _, event := range readPRMetaEvents(t, p.Cfg, run.ID) {
		if event["name"] == "delivery.pr_meta_fallback" {
			events = append(events, event)
		}
	}
	if len(events) != 1 {
		t.Fatalf("eventos delivery.pr_meta_fallback = %d, esperado 1: %+v", len(events), events)
	}
	event := events[0]
	if event["reason"] != reason {
		t.Fatalf("reason = %v, esperado %q", event["reason"], reason)
	}
	if event["path"] != filepath.Join(run.Worktree, ".aiw-run", "pr.md") {
		t.Fatalf("path = %v", event["path"])
	}
	return event
}

func TestRunPRMetaNoneModeIgnoresAgent(t *testing.T) {
	t.Setenv("AIW_FAKE_PR_ERROR", "boom")
	_, cfg, ref, task := setupProject(t, "    spec: auto\n    plan: auto\n")
	cfg.Delivery.Mode = DeliveryModeNone
	cfg.Delivery.PRMeta = "agent"
	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()
	res, err := p.Run(context.Background(), task, ref, "", Options{AutoApprove: true, DisableWriteBack: true})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	run, err := LoadRun(cfg, res.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if countStepEngineCalls(t, cfg, run.ID, "pr") != 0 {
		t.Fatal("modo none não deveria chamar o engine pr")
	}
	subject := strings.TrimSpace(runTestGit(t, run.Worktree, "log", "-1", "--pretty=%s"))
	if subject != "feat(fake): metadado de PR" {
		t.Fatalf("subject = %q", subject)
	}
	if lastPRMetaEvent(t, cfg, run.ID, "delivery.pr_meta_fallback") != nil {
		t.Fatal("modo none não deveria emitir fallback")
	}
}

func TestRunPRMetaLocalModeIgnoresAgent(t *testing.T) {
	t.Setenv("AIW_FAKE_PR_ERROR", "boom")
	_, cfg, ref, task := setupProject(t, "    spec: auto\n    plan: auto\n")
	cfg.Delivery.Mode = DeliveryModeLocal
	cfg.Delivery.PRMeta = "agent"
	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()
	res, err := p.Run(context.Background(), task, ref, "", Options{AutoApprove: true, DisableWriteBack: true})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	run, err := LoadRun(cfg, res.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if countStepEngineCalls(t, cfg, run.ID, "pr") != 0 {
		t.Fatal("modo local não deveria chamar o engine pr")
	}
	subject := strings.TrimSpace(runTestGit(t, run.Worktree, "log", "-1", "--pretty=%s"))
	if subject != "feat(fake): metadado de PR" {
		t.Fatalf("subject = %q", subject)
	}
	if lastPRMetaEvent(t, cfg, run.ID, "delivery.pr_meta_fallback") != nil {
		t.Fatal("modo local não deveria emitir fallback")
	}
}

func TestRunPRMetaFixedDoesNotCallEngine(t *testing.T) {
	t.Parallel()
	_, cfg, ref, task, _ := setupGitHubPRProject(t, "github", "github", "123")
	cfg.Delivery.PRMeta = "fixed"
	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()
	seam := installPRSeam(p, "https://github.com/owner/repo/pull/204")
	res, err := p.Run(context.Background(), task, ref, "", Options{AutoApprove: true, DisableWriteBack: true})
	if !errors.Is(err, ErrDeliveryPending) || res == nil {
		t.Fatalf("Run = %+v, %v", res, err)
	}
	run, _ := LoadRun(cfg, res.RunID)
	if seam.Title != "feat(fake): metadado de PR" {
		t.Fatalf("title = %q", seam.Title)
	}
	if countStepEngineCalls(t, cfg, run.ID, "pr") != 0 {
		t.Fatal("pr_meta fixed não deveria chamar o engine pr")
	}
	if lastPRMetaEvent(t, cfg, run.ID, "delivery.pr_meta_fallback") != nil {
		t.Fatal("pr_meta fixed não deveria emitir fallback")
	}
	prArtifact := filepath.Join(run.Worktree, ".aiw-run", "pr.md")
	data, err := os.ReadFile(prArtifact)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "pull/204") {
		t.Fatalf("fixed deveria gravar URL em pr.md: %q", string(data))
	}
}

func TestDeliverPRExistingKeepsHostMetadata(t *testing.T) {
	t.Parallel()
	_, cfg, ref, task, _ := setupGitHubPRProject(t, "github", "github", "123")
	cfg.Delivery.Merge = "manual"
	cfg.Delivery.PRMeta = "agent"
	run, wt := seedDeliveryRun(t, cfg, task, ref, "run-pr-existing", DeliveryModePR)
	run.PRURL = "https://github.com/owner/repo/pull/77"
	run.Delivery = &DeliveryState{
		Provider:   "github",
		Kind:       "pull_request",
		URL:        run.PRURL,
		ExternalID: "77",
		Branch:     run.Branch,
		Status:     "open",
	}
	if err := SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	artifact := filepath.Join(wt.Path, ".aiw-run", "pr.md")
	writeTestFile(t, artifact, "title: feat: metadado existente\n\nCorpo existente.\n")
	before, err := os.ReadFile(artifact)
	if err != nil {
		t.Fatal(err)
	}

	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()
	seam := installPRSeam(p, "https://github.com/owner/repo/pull/999")
	meta := &deliveryMetadata{Title: "hotfix: título novo", Body: "Corpo novo.\n", Valid: true, Source: "pr.md"}
	err = p.deliverPR(context.Background(), run, nil, Options{}, 0, wt, meta)
	if !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("deliverPR = %v, esperado ErrDeliveryPending", err)
	}
	if seam.Calls != 0 {
		t.Fatalf("PR existente não pode ser reescrito/recriado (calls=%d)", seam.Calls)
	}
	if run.PRURL != "https://github.com/owner/repo/pull/77" {
		t.Fatalf("PRURL = %q", run.PRURL)
	}
	after, err := os.ReadFile(artifact)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(before) {
		t.Fatalf("pr.md foi reescrito: antes=%q depois=%q", string(before), string(after))
	}
}

func TestRunPRMetaCancellationPropagates(t *testing.T) {
	for _, failure := range []string{"canceled", "wrapped_canceled", "deadline", "wrapped_deadline"} {
		t.Run(failure, func(t *testing.T) {
			t.Setenv("AIW_FAKE_PR_ERROR", failure)
			_, cfg, ref, task, _ := setupGitHubPRProject(t, "github", "github", "123")
			cfg.Delivery.PRMeta = "agent"
			p := New(cfg)
			p.Telemetry = telemetry.NewRecorder()
			seam := installPRSeam(p, "https://github.com/owner/repo/pull/205")
			res, err := p.Run(context.Background(), task, ref, "", Options{AutoApprove: true, DisableWriteBack: true})
			if !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("err = %v", err)
			}
			if seam.Calls != 0 {
				t.Fatalf("não deveria criar PR (calls=%d)", seam.Calls)
			}
			if res == nil || (res.Status != "failed" && res.Status != "canceled") {
				t.Fatalf("res = %+v", res)
			}
			if lastPRMetaEvent(t, cfg, res.RunID, "delivery.pr_meta_fallback") != nil {
				t.Fatal("cancelamento não deveria emitir fallback")
			}
		})
	}
}

func countStepEngineCalls(t *testing.T, cfg *config.Config, runID, step string) int {
	t.Helper()
	count := 0
	for _, event := range readPRMetaEvents(t, cfg, runID) {
		if event["name"] == "engine.call" && event["step"] == step {
			count++
		}
	}
	return count
}

func lastPRMetaEvent(t *testing.T, cfg *config.Config, runID, name string) map[string]any {
	t.Helper()
	var found map[string]any
	for _, event := range readPRMetaEvents(t, cfg, runID) {
		if event["name"] == name {
			found = event
		}
	}
	return found
}

func readPRMetaEvents(t *testing.T, cfg *config.Config, runID string) []map[string]any {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(cfg.RunsDir(), runID, "events.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	var events []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var event map[string]any
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			t.Fatal(err)
		}
		events = append(events, event)
	}
	return events
}
