package config

import (
	"reflect"
	"strings"
	"testing"
)

const stageProfileBase = `engines:
  opencode:
    driver: opencode
    bin: opencode
    mcp:
      linear:
        url: https://mcp.linear.app/mcp/readonly
        headers:
          Authorization: Bearer secret-header-sentinel
      local:
        command: ["helper"]
        environment:
          API_KEY: env-secret-sentinel
      disabled:
        command: ["helper"]
        enabled: false
  claude:
    driver: claude
    mcp:
      linear:
        url: https://mcp.linear.app/mcp/readonly
  fake:
    driver: fake
defaults:
  engine: opencode
sources:
  folder: {driver: folder}
default_source: folder
`

func parseStageConfig(t *testing.T, extra string) (*Config, error) {
	t.Helper()
	return ParseBytes(t.TempDir(), []byte(stageProfileBase+extra))
}

func TestStageConfigAgentAndMCPNormalization(t *testing.T) {
	cfg, err := parseStageConfig(t, `stages:
  requirements:
    engine: opencode
    agent: " aiw-research "
    mcp: [" linear ", "local"]
  review:
    engine: opencode
    mcp: []
`)
	if err != nil {
		t.Fatalf("ParseBytes: %v", err)
	}
	req := cfg.Stages["requirements"]
	if req.Agent != "aiw-research" {
		t.Fatalf("agent = %q", req.Agent)
	}
	if !reflect.DeepEqual(req.MCP, []string{"linear", "local"}) {
		t.Fatalf("mcp = %#v", req.MCP)
	}
	rev := cfg.Stages["review"]
	if rev.MCP == nil || len(rev.MCP) != 0 {
		t.Fatalf("mcp: [] deveria ser slice não-nil vazio: %#v", rev.MCP)
	}
	if _, ok := cfg.Stages["intake"]; ok {
		t.Fatal("stage intake não deveria existir")
	}
	absent, restricted := cfg.StageMCPAllowlist("implement")
	if !restricted || absent == nil || len(absent) != 0 {
		t.Fatalf("implement ausente = (%#v, %v); esperado lista vazia restrita", absent, restricted)
	}
	empty, restricted := cfg.StageMCPAllowlist("review")
	if !restricted || len(empty) != 0 || empty == nil {
		t.Fatalf("review mcp: [] = (%#v, %v); esperado lista vazia restrita", empty, restricted)
	}
	research, restricted := cfg.StageMCPAllowlist("intake")
	if !restricted || len(research) != 0 || research == nil {
		t.Fatalf("intake default = (%#v, %v); esperado lista vazia restrita", research, restricted)
	}
}

func TestStageConfigInvalidValues(t *testing.T) {
	cases := []struct {
		name     string
		extra    string
		wantPath string
	}{
		{
			name:     "agente vazio",
			extra:    "stages:\n  requirements:\n    engine: opencode\n    agent: \"\"\n",
			wantPath: "stages.requirements.agent",
		},
		{
			name:     "agente só espaços",
			extra:    "stages:\n  requirements:\n    engine: opencode\n    agent: \"   \"\n",
			wantPath: "stages.requirements.agent",
		},
		{
			name:     "agente com espaço",
			extra:    "stages:\n  requirements:\n    engine: opencode\n    agent: \"aiw research\"\n",
			wantPath: "stages.requirements.agent",
		},
		{
			name:     "agente com controle",
			extra:    "stages:\n  requirements:\n    engine: opencode\n    agent: \"aiw\\x01research\"\n",
			wantPath: "stages.requirements.agent",
		},
		{
			name:     "mcp vazio item",
			extra:    "stages:\n  requirements:\n    engine: opencode\n    mcp: [\"linear\", \"  \"]\n",
			wantPath: "stages.requirements.mcp",
		},
		{
			name:     "mcp duplicado após trim",
			extra:    "stages:\n  requirements:\n    engine: opencode\n    mcp: [\"linear\", \" linear \"]\n",
			wantPath: "stages.requirements.mcp",
		},
		{
			name:     "mcp inexistente",
			extra:    "stages:\n  requirements:\n    engine: opencode\n    mcp: [\"inexistente\"]\n",
			wantPath: "stages.requirements.mcp",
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

func TestStageMCPEnabledFalseAndMissingName(t *testing.T) {
	cfg, err := parseStageConfig(t, `stages:
  requirements:
    engine: opencode
    mcp: ["disabled"]
`)
	if err != nil {
		t.Fatalf("disabled deveria ser aceito na validação estrutural: %v", err)
	}
	allow, restricted := cfg.StageMCPAllowlist("requirements")
	if !restricted || !reflect.DeepEqual(allow, []string{"disabled"}) {
		t.Fatalf("allowlist = (%v, %v)", allow, restricted)
	}
}

func TestStageProfileAndAgentResolution(t *testing.T) {
	cfg, err := parseStageConfig(t, `stages:
  requirements:
    engine: opencode
    mcp: ["linear"]
  implement:
    engine: opencode
  review:
    engine: claude
  intake:
    engine: claude
`)
	if err != nil {
		t.Fatalf("ParseBytes: %v", err)
	}
	for _, stage := range []string{"requirements", "architect", "intake"} {
		if got := StageProfile(stage); got != "research" {
			t.Fatalf("%s profile = %q", stage, got)
		}
	}
	for _, stage := range []string{"implement", "review", "test", "deliver", "correct"} {
		if got := StageProfile(stage); got != "default" {
			t.Fatalf("%s profile = %q", stage, got)
		}
	}
	if got := cfg.StageAgentForEngine("requirements", "opencode"); got != "aiw-research" {
		t.Fatalf("requirements opencode agent = %q", got)
	}
	if got := cfg.StageAgentForEngine("architect", "opencode"); got != "aiw-research" {
		t.Fatalf("architect opencode agent = %q", got)
	}
	if got := cfg.StageAgentForEngine("implement", "opencode"); got != "" {
		t.Fatalf("implement opencode agent = %q", got)
	}
	if got := cfg.StageAgentForEngine("intake", "claude"); got != "" {
		t.Fatalf("intake claude default agent = %q", got)
	}
	if got := cfg.StageAgentForEngine("requirements", "fake"); got != "" {
		t.Fatalf("requirements fake default agent = %q", got)
	}
	allow, restricted := cfg.StageMCPAllowlist("requirements")
	if !restricted || !reflect.DeepEqual(allow, []string{"linear"}) {
		t.Fatalf("requirements allow = (%v, %v)", allow, restricted)
	}
	allow, restricted = cfg.StageMCPAllowlist("implement")
	if !restricted || allow == nil || len(allow) != 0 {
		t.Fatalf("implement allow = (%#v, %v); esperado lista vazia restrita", allow, restricted)
	}
}

func TestStageExplicitAgentOverridesDefault(t *testing.T) {
	cfg, err := parseStageConfig(t, `stages:
  requirements:
    engine: opencode
    agent: custom-agent
`)
	if err != nil {
		t.Fatalf("ParseBytes: %v", err)
	}
	if got := cfg.StageAgentForEngine("requirements", "opencode"); got != "custom-agent" {
		t.Fatalf("agent = %q", got)
	}
}

func TestStageUnknownKeysNoWarning(t *testing.T) {
	cfg, err := parseStageConfig(t, `stages:
  requirements:
    engine: opencode
    agent: aiw-research
    mcp: ["linear"]
`)
	if err != nil {
		t.Fatalf("ParseBytes: %v", err)
	}
	for _, warning := range cfg.Warnings {
		if strings.Contains(warning, "stages.requirements.agent") || strings.Contains(warning, "stages.requirements.mcp") {
			t.Fatalf("chave conhecida gerou warning: %v", warning)
		}
	}
	if _, err := parseStageConfig(t, "stages:\n  requirements:\n    agnt: aiw-research\n"); err != nil {
		t.Fatalf("ParseBytes bogus: %v", err)
	}
}

func TestStageConfigExternalSyncMCPRestricted(t *testing.T) {
	cfg, err := parseStageConfig(t, "")
	if err != nil {
		t.Fatalf("ParseBytes: %v", err)
	}
	allow, restricted := cfg.StageMCPAllowlist("external-sync")
	if !restricted || allow == nil || len(allow) != 0 {
		t.Fatalf("StageMCPAllowlist(external-sync) = (%#v, %v); esperado vazio restrito", allow, restricted)
	}
	if StageProfile("external-sync") != "default" {
		t.Fatalf("profile = %q", StageProfile("external-sync"))
	}
	if cfg.StageEngine("external-sync") != "opencode" {
		t.Fatalf("engine = %q", cfg.StageEngine("external-sync"))
	}
	if cfg.StageAgentForEngine("external-sync", "opencode") != "" {
		t.Fatalf("agente default deveria ser vazio: %q", cfg.StageAgentForEngine("external-sync", "opencode"))
	}

	explicit, err := parseStageConfig(t, `stages:
  external-sync:
    mcp: ["linear"]
`)
	if err != nil {
		t.Fatalf("ParseBytes explicit: %v", err)
	}
	allow, restricted = explicit.StageMCPAllowlist("external-sync")
	if !restricted || len(allow) != 1 || allow[0] != "linear" {
		t.Fatalf("allowlist explícita = (%#v, %v)", allow, restricted)
	}
}
