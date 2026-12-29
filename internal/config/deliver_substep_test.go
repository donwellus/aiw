package config

import (
	"reflect"
	"strings"
	"testing"
)

func TestStageMCPAllowlistDefaultRestrictedAllStages(t *testing.T) {
	cfg, err := parseStageConfig(t, "")
	if err != nil {
		t.Fatalf("ParseBytes: %v", err)
	}
	for _, stage := range []string{"implement", "test", "review", "correct", "deliver", "intake", "requirements", "architect", "external-sync", "custom"} {
		allow, restricted := cfg.StageMCPAllowlist(stage)
		if !restricted || allow == nil || len(allow) != 0 {
			t.Fatalf("StageMCPAllowlist(%s) = (%#v, %v); esperado lista vazia restrita", stage, allow, restricted)
		}
	}
}

func TestDeliverSubstepsParsingAndNormalization(t *testing.T) {
	cfg, err := parseStageConfig(t, `stages:
  deliver:
    engine: opencode
    agent: " deliver-agent "
    mcp: [" linear "]
    substeps:
      pr:
        model: openai/gpt-5
        agent: " pr-agent "
        mcp: [" linear ", "local"]
      ci-correct:
        model: openai/gpt-5-mini
        agent: ci-agent
        mcp: ["local"]
      conflict:
        agent: conflict-agent
        mcp: []
      external-review:
        model: review-model
      proportional-review:
        agent: prop-agent
`)
	if err != nil {
		t.Fatalf("ParseBytes: %v", err)
	}
	deliver := cfg.Stages["deliver"]
	if deliver.Agent != "deliver-agent" || !reflect.DeepEqual(deliver.MCP, []string{"linear"}) {
		t.Fatalf("deliver = %+v", deliver)
	}
	for _, name := range DeliverSubstepNames() {
		sub, ok := cfg.DeliverSubstep(name)
		if !ok {
			t.Fatalf("substep %s ausente", name)
		}
		if name == "pr" {
			if sub.Model != "openai/gpt-5" || sub.Agent != "pr-agent" || !reflect.DeepEqual(sub.MCP, []string{"linear", "local"}) {
				t.Fatalf("pr = %+v", sub)
			}
		}
	}
	pr, _ := cfg.DeliverSubstep("pr")
	if !pr.IsAgentSet() {
		t.Fatal("pr agent explícito deveria marcar agentSet")
	}
	conflict, _ := cfg.DeliverSubstep("conflict")
	if !conflict.IsAgentSet() {
		t.Fatal("conflict agent explícito deveria marcar agentSet")
	}
	if conflict.MCP == nil || len(conflict.MCP) != 0 {
		t.Fatalf("conflict mcp: [] deveria ser slice não-nil vazio: %#v", conflict.MCP)
	}
	ext, _ := cfg.DeliverSubstep("external-review")
	if ext.IsAgentSet() {
		t.Fatal("external-review agent ausente não deveria marcar agentSet")
	}
	if ext.MCP != nil {
		t.Fatalf("external-review mcp ausente deveria ser nil: %#v", ext.MCP)
	}
	prop, _ := cfg.DeliverSubstep("proportional-review")
	if prop.Model != "" || prop.MCP != nil {
		t.Fatalf("proportional-review = %+v", prop)
	}
	if _, ok := cfg.DeliverSubstep("bogus"); ok {
		t.Fatal("substep desconhecido não deveria ser resolvido")
	}
}

func TestDeliverSubstepPrecedenceHelpers(t *testing.T) {
	cfg, err := parseStageConfig(t, `stages:
  deliver:
    engine: opencode
    agent: deliver-agent
    mcp: ["linear"]
    substeps:
      pr:
        mcp: ["local"]
      ci-correct:
        mcp: []
        agent: ci-agent
      conflict:
        model: conflict-model
`)
	if err != nil {
		t.Fatalf("ParseBytes: %v", err)
	}
	// mcp: substep > deliver.mcp > default []
	allow, restricted := cfg.DeliverMCPAllowlist("pr")
	if !restricted || !reflect.DeepEqual(allow, []string{"local"}) {
		t.Fatalf("pr allow = (%#v, %v)", allow, restricted)
	}
	allow, restricted = cfg.DeliverMCPAllowlist("ci-correct")
	if !restricted || allow == nil || len(allow) != 0 {
		t.Fatalf("ci-correct allow = (%#v, %v); esperado vazio restrito", allow, restricted)
	}
	allow, restricted = cfg.DeliverMCPAllowlist("conflict")
	if !restricted || !reflect.DeepEqual(allow, []string{"linear"}) {
		t.Fatalf("conflict allow = (%#v, %v); esperado herdar deliver.mcp", allow, restricted)
	}
	// agent: substep > deliver.agent
	if got := cfg.DeliverAgentForEngine("ci-correct", "opencode"); got != "ci-agent" {
		t.Fatalf("ci-correct agent = %q", got)
	}
	if got := cfg.DeliverAgentForEngine("conflict", "opencode"); got != "deliver-agent" {
		t.Fatalf("conflict agent = %q; esperado fallback deliver.agent", got)
	}
	// model: substep > ausente = sem override
	if got, ok := cfg.DeliverModelOverride("conflict"); !ok || got != "conflict-model" {
		t.Fatalf("conflict model = (%q, %v)", got, ok)
	}
	if got, ok := cfg.DeliverModelOverride("pr"); ok || got != "" {
		t.Fatalf("pr model = (%q, %v); esperado sem override", got, ok)
	}
	// profile/engine não mudam
	if StageProfile("deliver") != "default" {
		t.Fatalf("profile = %q", StageProfile("deliver"))
	}
	if cfg.StageEngine("deliver") != "opencode" {
		t.Fatalf("engine = %q", cfg.StageEngine("deliver"))
	}
}

func TestDeliverSubstepValidationPaths(t *testing.T) {
	cases := []struct {
		name     string
		extra    string
		wantPath string
	}{
		{
			name:     "agent vazio",
			extra:    "stages:\n  deliver:\n    substeps:\n      pr:\n        agent: \"\"\n",
			wantPath: "stages.deliver.substeps.pr.agent",
		},
		{
			name:     "agent só espaços",
			extra:    "stages:\n  deliver:\n    substeps:\n      pr:\n        agent: \"   \"\n",
			wantPath: "stages.deliver.substeps.pr.agent",
		},
		{
			name:     "agent com espaço",
			extra:    "stages:\n  deliver:\n    substeps:\n      pr:\n        agent: \"bad agent\"\n",
			wantPath: "stages.deliver.substeps.pr.agent",
		},
		{
			name:     "agent com controle",
			extra:    "stages:\n  deliver:\n    substeps:\n      pr:\n        agent: \"aiw\\x01bad\"\n",
			wantPath: "stages.deliver.substeps.pr.agent",
		},
		{
			name:     "mcp item vazio",
			extra:    "stages:\n  deliver:\n    substeps:\n      pr:\n        mcp: [\"linear\", \"  \"]\n",
			wantPath: "stages.deliver.substeps.pr.mcp",
		},
		{
			name:     "mcp duplicado",
			extra:    "stages:\n  deliver:\n    substeps:\n      pr:\n        mcp: [\"linear\", \" linear \"]\n",
			wantPath: "stages.deliver.substeps.pr.mcp",
		},
		{
			name:     "mcp inexistente",
			extra:    "stages:\n  deliver:\n    substeps:\n      pr:\n        mcp: [\"inexistente\"]\n",
			wantPath: "stages.deliver.substeps.pr.mcp",
		},
		{
			name:     "mcp validado contra engine de deliver",
			extra:    "stages:\n  deliver:\n    engine: claude\n    substeps:\n      ci-correct:\n        mcp: [\"local\"]\n",
			wantPath: "stages.deliver.substeps.ci-correct.mcp",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := parseStageConfig(t, tc.extra)
			if err == nil {
				t.Fatal("esperava erro")
			}
			if !strings.Contains(err.Error(), tc.wantPath) {
				t.Fatalf("erro = %v; esperado citar %s", err, tc.wantPath)
			}
			for _, secret := range []string{"secret-header-sentinel", "env-secret-sentinel"} {
				if strings.Contains(err.Error(), secret) {
					t.Fatalf("erro vazou segredo: %v", err)
				}
			}
		})
	}
}

func TestDeliverSubstepUnknownNameWarns(t *testing.T) {
	cfg, err := parseStageConfig(t, `stages:
  deliver:
    engine: opencode
    mcp: ["linear"]
    substeps:
      bogus:
        model: x
        mcp: ["linear"]
`)
	if err != nil {
		t.Fatalf("ParseBytes não deveria falhar para substep desconhecido: %v", err)
	}
	var found bool
	for _, warning := range cfg.Warnings {
		if strings.Contains(warning, "stages.deliver.substeps.bogus desconhecido") {
			found = true
			for _, name := range DeliverSubstepNames() {
				if !strings.Contains(warning, name) {
					t.Fatalf("warning %q não cita nome válido %q", warning, name)
				}
			}
		}
	}
	if !found {
		t.Fatalf("warning de substep desconhecido ausente: %v", cfg.Warnings)
	}
	if _, ok := cfg.DeliverSubstep("bogus"); ok {
		t.Fatal("substep desconhecido não deveria ser resolvido")
	}
	allow, restricted := cfg.DeliverMCPAllowlist("bogus")
	if !restricted || !reflect.DeepEqual(allow, []string{"linear"}) {
		t.Fatalf("allowlist de bogus = (%#v, %v); esperado cair no deliver", allow, restricted)
	}
}

func TestDeliverSubstepUnknownKeyWarnsWithPath(t *testing.T) {
	cfg, err := parseStageConfig(t, `stages:
  deliver:
    substeps:
      pr:
        model: m
        agent: a
        mcp: ["linear"]
        bogus: x
`)
	if err != nil {
		t.Fatalf("ParseBytes: %v", err)
	}
	var found bool
	for _, warning := range cfg.Warnings {
		if strings.Contains(warning, "stages.deliver.substeps.pr.bogus") {
			found = true
		}
		for _, known := range []string{"stages.deliver.substeps.pr.model", "stages.deliver.substeps.pr.agent", "stages.deliver.substeps.pr.mcp"} {
			if strings.Contains(warning, known) {
				t.Fatalf("chave conhecida gerou warning: %v", warning)
			}
		}
	}
	if !found {
		t.Fatalf("warning de chave desconhecida ausente: %v", cfg.Warnings)
	}
}

func TestSubstepsOnNonDeliverStageWarnsAndIgnored(t *testing.T) {
	cfg, err := parseStageConfig(t, `stages:
  implement:
    engine: opencode
    substeps:
      pr:
        model: ignored
`)
	if err != nil {
		t.Fatalf("ParseBytes: %v", err)
	}
	var found bool
	for _, warning := range cfg.Warnings {
		if strings.Contains(warning, "stages.implement.substeps ignorado") {
			found = true
		}
	}
	if !found {
		t.Fatalf("warning de substeps ignorado ausente: %v", cfg.Warnings)
	}
	if _, ok := cfg.DeliverSubstep("pr"); ok {
		t.Fatal("substeps de implement não deveriam afetar deliver")
	}
}

func TestDeliverSubstepNormalizeIdempotent(t *testing.T) {
	cfg, err := parseStageConfig(t, `stages:
  deliver:
    substeps:
      bogus:
        model: x
      pr:
        agent: " a "
        mcp: []
      ci-correct:
        mcp: [" linear "]
`)
	if err != nil {
		t.Fatalf("ParseBytes: %v", err)
	}
	warningsBefore := append([]string{}, cfg.Warnings...)
	prBefore, _ := cfg.DeliverSubstep("pr")
	ciBefore, _ := cfg.DeliverSubstep("ci-correct")
	if err := cfg.Normalize(); err != nil {
		t.Fatalf("Normalize 2: %v", err)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Validate 2: %v", err)
	}
	if err := cfg.Normalize(); err != nil {
		t.Fatalf("Normalize 3: %v", err)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Validate 3: %v", err)
	}
	if !reflect.DeepEqual(warningsBefore, cfg.Warnings) {
		t.Fatalf("warnings mudaram: antes=%v depois=%v", warningsBefore, cfg.Warnings)
	}
	prAfter, _ := cfg.DeliverSubstep("pr")
	if prAfter.MCP == nil || len(prAfter.MCP) != 0 {
		t.Fatalf("pr mcp: [] perdeu semântica após normalize: %#v", prAfter.MCP)
	}
	if prAfter.Agent != "a" || !prAfter.IsAgentSet() {
		t.Fatalf("pr agent = %q agentSet=%v", prAfter.Agent, prAfter.IsAgentSet())
	}
	ciAfter, _ := cfg.DeliverSubstep("ci-correct")
	if !reflect.DeepEqual(ciBefore, ciAfter) {
		t.Fatalf("ci-correct mudou: %+v -> %+v", ciBefore, ciAfter)
	}
	if !reflect.DeepEqual(prBefore.MCP, prAfter.MCP) && (prBefore.MCP == nil) != (prAfter.MCP == nil) {
		t.Fatal("semântica nil vs [] mudou")
	}
}
