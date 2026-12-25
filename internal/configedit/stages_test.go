package configedit

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/donwellus/aiw/internal/config"
)

const stageEditConfig = `engines:
  opencode:
    driver: opencode
    bin: opencode
    mcp:
      linear:
        url: https://mcp.linear.app/mcp/readonly
        headers:
          Authorization: Bearer secret-sentinel
      local:
        command: ["helper"]
        environment:
          API_KEY: env-secret-sentinel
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

func TestConfigEditAcceptsStageAgentAndMCP(t *testing.T) {
	cfg := writeConfigContent(t, t.TempDir(), stageEditConfig)
	cfg.Stages = map[string]config.StageConfig{}
	patch, err := normalizePatch(cfg, Patch{Set: map[string]any{
		"stages.requirements.engine": "opencode",
		"stages.requirements.agent":  " aiw-research ",
		"stages.requirements.mcp":    []any{" linear ", "local"},
		"stages.review.engine":       "opencode",
		"stages.review.mcp":          []string{},
	}})
	if err != nil {
		t.Fatalf("normalizePatch: %v", err)
	}
	if got := patch.Set["stages.requirements.agent"]; got != "aiw-research" {
		t.Fatalf("agent = %#v", got)
	}
	if got := patch.Set["stages.requirements.mcp"]; !reflect.DeepEqual(got, []string{"linear", "local"}) {
		t.Fatalf("mcp = %#v", got)
	}
	if got := patch.Set["stages.review.mcp"]; !reflect.DeepEqual(got, []string{}) {
		t.Fatalf("mcp vazio = %#v", got)
	}
}

func TestConfigEditRejectsInvalidStageValues(t *testing.T) {
	cfg := writeConfigContent(t, t.TempDir(), stageEditConfig)
	cases := []struct {
		name  string
		set   map[string]any
		field string
	}{
		{"agente vazio", map[string]any{"stages.requirements.agent": ""}, "stages.requirements.agent"},
		{"agente com espaço", map[string]any{"stages.requirements.agent": "aiw research"}, "stages.requirements.agent"},
		{"mcp vazio", map[string]any{"stages.requirements.mcp": []any{"linear", " "}}, "stages.requirements.mcp"},
		{"mcp duplicado", map[string]any{"stages.requirements.mcp": []any{"linear", " linear "}}, "stages.requirements.mcp"},
		{"mcp inexistente", map[string]any{"stages.requirements.mcp": []any{"linear", "ghost"}}, "stages.requirements.mcp"},
		{"mcp inexistente no engine do patch", map[string]any{"stages.requirements.engine": "claude", "stages.requirements.mcp": []any{"linear"}}, "stages.requirements.mcp"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := normalizePatch(cfg, Patch{Set: tc.set})
			if err == nil {
				t.Fatal("esperava erro")
			}
			if !strings.Contains(err.Error(), tc.field) {
				t.Fatalf("erro = %v; esperado citar %s", err, tc.field)
			}
			if strings.Contains(err.Error(), "secret-sentinel") || strings.Contains(err.Error(), "env-secret-sentinel") {
				t.Fatalf("erro vazou segredo: %v", err)
			}
		})
	}
}

func TestConfigEditStageMCPAbsentVsEmptyRoundtrip(t *testing.T) {
	root := t.TempDir()
	cfg := writeConfigContent(t, root, stageEditConfig)
	store := newTestStore(t, cfg)

	path, value, err := ParseSetArg(cfg, "stages.requirements.agent=aiw-research")
	if err != nil {
		t.Fatalf("ParseSetArg agent: %v", err)
	}
	pathMCP, mcpValue, err := ParseSetArg(cfg, "stages.requirements.mcp=[]")
	if err != nil {
		t.Fatalf("ParseSetArg mcp: %v", err)
	}
	if path != "stages.requirements.agent" || value != "aiw-research" {
		t.Fatalf("agent = (%q, %#v)", path, value)
	}
	if pathMCP != "stages.requirements.mcp" || !reflect.DeepEqual(mcpValue, []string{}) {
		t.Fatalf("mcp = (%q, %#v)", pathMCP, mcpValue)
	}

	preview, err := BuildPreview(cfg, store, Patch{Set: map[string]any{
		path:    value,
		pathMCP: mcpValue,
	}})
	if err != nil {
		t.Fatalf("BuildPreview: %v", err)
	}
	if _, err := Apply(cfg, store, ApplyOptions{PreviewID: preview.PreviewID, Confirm: true, Reason: "teste", Origin: OriginCLI}); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(root, ".aiw", "config.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "mcp: []") {
		t.Fatalf("config sem mcp: []:\n%s", raw)
	}
	reloaded, err := config.Load(root, "")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	sc := reloaded.Stages["requirements"]
	if sc.Agent != "aiw-research" {
		t.Fatalf("agent recarregado = %q", sc.Agent)
	}
	if sc.MCP == nil || len(sc.MCP) != 0 {
		t.Fatalf("mcp recarregado deveria ser [] restrito: %#v", sc.MCP)
	}
	allow, restricted := reloaded.StageMCPAllowlist("requirements")
	if !restricted || allow == nil || len(allow) != 0 {
		t.Fatalf("allowlist recarregada = (%#v, %v)", allow, restricted)
	}
}

func TestConfigEditStageMCPListParseSetArg(t *testing.T) {
	cfg := writeConfigContent(t, t.TempDir(), stageEditConfig)
	_, value, err := ParseSetArg(cfg, "stages.requirements.mcp= linear ")
	if err == nil {
		t.Fatal("escalar único não deveria ser aceito como lista")
	}
	path, value, err := ParseSetArg(cfg, `stages.requirements.mcp=["linear","local"]`)
	if err != nil {
		t.Fatalf("ParseSetArg: %v", err)
	}
	if path != "stages.requirements.mcp" || !reflect.DeepEqual(value, []string{"linear", "local"}) {
		t.Fatalf("mcp = (%q, %#v)", path, value)
	}
	if _, err := normalizePatch(cfg, Patch{Set: map[string]any{path: value, "stages.requirements.engine": "opencode"}}); err != nil {
		t.Fatalf("normalizePatch: %v", err)
	}
}
