package pipeline

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/source"
	"github.com/donwellus/aiw/internal/telemetry"
)

func researchTestConfig(t *testing.T, script string) *config.Config {
	t.Helper()
	return &config.Config{
		Root: t.TempDir(),
		Engines: map[string]config.EngineConfig{
			"opencode": {
				Driver: "opencode",
				Bin:    script,
				MCP: map[string]config.MCPServerConfig{
					"allowed": {
						Command:     []string{"helper", "--serve"},
						Environment: map[string]string{"API_KEY": "env-secret-sentinel"},
					},
					"blocked": {
						URL:     "https://mcp.example.test/mcp",
						Headers: map[string]string{"Authorization": "Bearer header-secret-sentinel"},
					},
				},
			},
			"fake": {Driver: "fake"},
		},
		Defaults: config.Defaults{Engine: "opencode", Timeout: config.Duration(time.Minute)},
		Stages: map[string]config.StageConfig{
			"intake":       {Engine: "opencode", MCP: []string{"allowed"}},
			"requirements": {Engine: "opencode", MCP: []string{"allowed"}},
			"architect":    {Engine: "opencode", MCP: []string{"allowed"}},
			"implement":    {Engine: "opencode"},
		},
	}
}

func TestResolveStageExecutionDefaultsAndOverrides(t *testing.T) {
	t.Parallel()
	cfg := &config.Config{
		Root: t.TempDir(),
		Engines: map[string]config.EngineConfig{
			"opencode": {
				Driver: "opencode",
				Bin:    "opencode",
				MCP: map[string]config.MCPServerConfig{
					"allowed": {Command: []string{"helper"}},
				},
			},
			"fake": {Driver: "fake"},
		},
		Defaults: config.Defaults{Engine: "opencode"},
		Stages: map[string]config.StageConfig{
			"requirements": {Engine: "opencode", MCP: []string{"allowed"}},
			"intake":       {Engine: "opencode"},
			"implement":    {Engine: "opencode"},
			"review":       {Engine: "opencode", MCP: []string{"allowed"}},
		},
	}
	p := New(cfg)

	research, err := p.resolveStageExecution("requirements", "opencode")
	if err != nil {
		t.Fatal(err)
	}
	if research.Agent != "aiw-research" || research.Profile != "research" || !research.Restricted || len(research.MCP) != 1 || research.MCP[0] != "allowed" {
		t.Fatalf("requirements = %+v", research)
	}

	defaultResearch, err := p.resolveStageExecution("intake", "opencode")
	if err != nil {
		t.Fatal(err)
	}
	if defaultResearch.Agent != "aiw-research" || defaultResearch.Profile != "research" || !defaultResearch.Restricted || len(defaultResearch.MCP) != 0 {
		t.Fatalf("intake default = %+v", defaultResearch)
	}

	impl, err := p.resolveStageExecution("implement", "opencode")
	if err != nil {
		t.Fatal(err)
	}
	if impl.Agent != "" || impl.Profile != "default" || impl.Restricted || len(impl.MCP) != 1 || impl.MCP[0] != "allowed" {
		t.Fatalf("implement = %+v", impl)
	}

	review, err := p.resolveStageExecution("review", "opencode")
	if err != nil {
		t.Fatal(err)
	}
	if review.Agent != "" || review.Profile != "default" || !review.Restricted || len(review.MCP) != 1 {
		t.Fatalf("review = %+v", review)
	}

	fakeResearch, err := p.resolveStageExecution("intake", "fake")
	if err != nil {
		t.Fatal(err)
	}
	if fakeResearch.Agent != "" || fakeResearch.Profile != "research" || !fakeResearch.Restricted || len(fakeResearch.MCP) != 0 {
		t.Fatalf("intake fake = %+v", fakeResearch)
	}

	override, err := p.resolveStageExecution("requirements", "fake")
	if err != nil {
		t.Fatal(err)
	}
	if override.Agent != "" || override.Profile != "research" || !override.Restricted || len(override.MCP) != 0 {
		t.Fatalf("override fake = %+v", override)
	}
	if len(override.Unavailable) != 1 || override.Unavailable[0] != "allowed" {
		t.Fatalf("override unavailable = %v", override.Unavailable)
	}
}

func writeResearchOpencodeScript(t *testing.T, captureDir string) string {
	t.Helper()
	dir := t.TempDir()
	script := filepath.Join(dir, "opencode-research-fake.sh")
	body := `#!/bin/sh
stage=intake
case "$*" in
  *"agente de intake"*) stage=intake ;;
  *"agente de requisitos"*) stage=requirements ;;
  *"agente de arquitetura"*) stage=architect ;;
esac
if [ -n "$OPENCODE_CONFIG" ]; then
  cp "$OPENCODE_CONFIG" "$CAPTURE_DIR/$stage-config.json"
fi
mkdir -p .aiw-run
{
  printf '\n## %s\n' "$stage"
  printf -- '- Fonte: https://example.test/%s\n' "$stage"
  printf -- '- Consulta: query-%s\n' "$stage"
  printf -- '- Comando: comando-%s\n' "$stage"
  if [ -n "$OPENCODE_CONFIG" ] && grep -q '"allowed"' "$OPENCODE_CONFIG"; then
    printf -- '- MCP: allowed\n'
  fi
  if [ -n "$OPENCODE_CONFIG" ] && grep -q '"blocked"' "$OPENCODE_CONFIG"; then
    printf -- '- MCP: BLOCKED-LEAKED\n'
  fi
  printf -- '- Conclusão: resultado-%s\n' "$stage"
} >> .aiw-run/research.md
case "$stage" in
  intake) printf '%s\n' '{"type":"text","text":"# Intake\n\nDECISION: READY\nRISK: LOW\n"}' ;;
  requirements) printf '%s\n' '{"type":"text","text":"# Spec\n\n## Contexto\n\nok\n"}' ;;
  architect) printf '%s\n' '{"type":"text","text":"# Plano\n\n## Abordagem\n\nok\n"}' ;;
esac
`
	body = strings.ReplaceAll(body, "$CAPTURE_DIR", captureDir)
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	return script
}

func TestPipelineResearchEvidenceAndMetadata(t *testing.T) {
	t.Parallel()
	captureDir := t.TempDir()
	script := writeResearchOpencodeScript(t, captureDir)
	cfg := researchTestConfig(t, script)
	p := New(cfg)
	p.Telemetry = telemetry.NewRecorder()
	worktree := t.TempDir()
	run := newRunState("run-research", &source.Task{Source: "folder", Title: "Pesquisa"}, source.Ref{Source: "folder", ID: "t"}, "folder", "repo")
	run.Worktree = worktree
	if err := SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	trace := p.Telemetry.Start(context.Background(), telemetry.TraceInfo{ID: run.ID, Name: "test.research"})

	for _, stage := range []string{"intake", "requirements", "architect"} {
		if err := p.runArtifactStage(context.Background(), run, trace, stage, stage+".md", 0, ""); err != nil {
			t.Fatalf("runArtifactStage %s: %v", stage, err)
		}
	}

	researchPath := filepath.Join(worktree, ".aiw-run", "research.md")
	data, err := os.ReadFile(researchPath)
	if err != nil {
		t.Fatalf("research.md ausente: %v", err)
	}
	research := string(data)
	for _, want := range []string{
		"## intake", "## requirements", "## architect",
		"https://example.test/intake", "https://example.test/requirements", "https://example.test/architect",
		"query-requirements", "comando-requirements", "resultado-architect", "MCP: allowed",
	} {
		if !strings.Contains(research, want) {
			t.Fatalf("research.md sem %q:\n%s", want, research)
		}
	}
	if strings.Contains(research, "BLOCKED-LEAKED") {
		t.Fatalf("servidor não autorizado apareceu na evidência:\n%s", research)
	}

	mirrored := filepath.Join(runDirForCfg(cfg, run.ID), "research.md")
	mirroredData, err := os.ReadFile(mirrored)
	if err != nil {
		t.Fatalf("research.md não espelhado: %v", err)
	}
	if string(mirroredData) != research {
		t.Fatal("research.md espelhado diverge do worktree")
	}
	if run.Artifacts["research.md"] != mirrored {
		t.Fatalf("run.Artifacts[research.md] = %q; esperado %q", run.Artifacts["research.md"], mirrored)
	}

	loaded, err := LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, stage := range []string{"intake", "requirements", "architect"} {
		st := loaded.stage(stage)
		if st == nil {
			t.Fatalf("stage %s ausente", stage)
		}
		if st.Agent != "aiw-research" || st.Profile != "research" || !st.MCPRestricted {
			t.Fatalf("stage %s metadata = %+v", stage, st)
		}
		if len(st.MCP) != 1 || st.MCP[0] != "allowed" {
			t.Fatalf("stage %s mcp = %v", stage, st.MCP)
		}
	}

	events := readEvents(t, cfg, run.ID)
	found := map[string]bool{}
	for _, event := range events {
		if event["name"] != "engine.call" {
			continue
		}
		stage, _ := event["stage"].(string)
		if stage != "intake" && stage != "requirements" && stage != "architect" {
			continue
		}
		found[stage] = true
		if event["agent"] != "aiw-research" || event["profile"] != "research" || event["mcp_restricted"] != true {
			t.Fatalf("evento %s = %+v", stage, event)
		}
		mcpList, ok := event["mcp"].([]any)
		if !ok || len(mcpList) != 1 || mcpList[0] != "allowed" {
			t.Fatalf("evento %s mcp = %#v", stage, event["mcp"])
		}
	}
	for _, stage := range []string{"intake", "requirements", "architect"} {
		if !found[stage] {
			t.Fatalf("evento engine.call de %s ausente", stage)
		}
	}

	// Config usado pelo engine tinha apenas o servidor autorizado.
	for _, stage := range []string{"intake", "requirements", "architect"} {
		configData, err := os.ReadFile(filepath.Join(captureDir, stage+"-config.json"))
		if err != nil {
			t.Fatalf("config capturado de %s: %v", stage, err)
		}
		text := string(configData)
		if !strings.Contains(text, `"allowed"`) || strings.Contains(text, `"blocked"`) {
			t.Fatalf("config de %s com servidores inesperados:\n%s", stage, text)
		}
	}

	// Segredos nunca saem do arquivo 0600: ausentes de run.json, eventos,
	// evidência e prompts renderizados.
	runJSON, err := os.ReadFile(filepath.Join(cfg.RunsDir(), run.ID, "run.json"))
	if err != nil {
		t.Fatal(err)
	}
	eventsRaw, err := os.ReadFile(filepath.Join(cfg.RunsDir(), run.ID, "events.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	promptData := p.promptData(run)
	for _, stage := range []string{"intake", "requirements", "architect"} {
		prompt, err := p.renderPrompt(run, stage, promptData)
		if err != nil {
			t.Fatalf("renderPrompt %s: %v", stage, err)
		}
		for _, want := range []string{researchPath, "research.md", "Nenhuma fonte externa consultada", "URLs", "MCP"} {
			if !strings.Contains(prompt, want) {
				t.Fatalf("prompt %s sem %q:\n%s", stage, want, prompt)
			}
		}
		for _, secret := range []string{"env-secret-sentinel", "header-secret-sentinel"} {
			if strings.Contains(prompt, secret) {
				t.Fatalf("prompt %s vazou segredo", stage)
			}
		}
	}
	for label, content := range map[string]string{
		"run.json": string(runJSON),
		"events":   string(eventsRaw),
		"research": research,
		"all prompts": func() string {
			var b strings.Builder
			for _, stage := range []string{"intake", "requirements", "architect"} {
				prompt, _ := p.renderPrompt(run, stage, promptData)
				b.WriteString(prompt)
			}
			return b.String()
		}(),
	} {
		for _, secret := range []string{"env-secret-sentinel", "header-secret-sentinel"} {
			if strings.Contains(content, secret) {
				t.Fatalf("%s vazou segredo MCP", label)
			}
		}
	}
}

func runDirForCfg(cfg *config.Config, runID string) string {
	return filepath.Join(cfg.RunsDir(), runID)
}
