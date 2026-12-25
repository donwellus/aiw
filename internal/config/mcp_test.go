package config

import (
	"strings"
	"testing"
)

func mcpConfigDocument(serverBlock string) string {
	return `engines:
  fake:
    driver: fake
    mcp:
      srv:
` + serverBlock + `defaults:
  engine: fake
sources:
  folder:
    driver: folder
default_source: folder
`
}

func TestMCPServerConfigValidAndInference(t *testing.T) {
	cases := []struct {
		name     string
		block    string
		wantType string
	}{
		{
			name: "remoto legado sem type",
			block: `        url: https://example.test/mcp
        headers:
          Authorization: Bearer token
`,
			wantType: "remote",
		},
		{
			name: "remoto explícito",
			block: `        type: remote
        url: https://example.test/mcp
`,
			wantType: "remote",
		},
		{
			name: "tipo com caixa e espaços",
			block: `        type: " Remote "
        url: https://example.test/mcp
`,
			wantType: "remote",
		},
		{
			name: "local explícito",
			block: `        type: local
        command: ["npx", "-y", "server-filesystem", "."]
        cwd: .
        environment:
          API_KEY: value
`,
			wantType: "local",
		},
		{
			name: "local inferido",
			block: `        command: ["helper", "--stdio"]
`,
			wantType: "local",
		},
		{
			name: "local desabilitado ainda válido",
			block: `        command: ["helper"]
        enabled: false
`,
			wantType: "local",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := ParseBytes(t.TempDir(), []byte(mcpConfigDocument(tc.block)))
			if err != nil {
				t.Fatalf("ParseBytes: %v", err)
			}
			server := cfg.Engines["fake"].MCP["srv"]
			got, err := server.ResolveType()
			if err != nil {
				t.Fatalf("ResolveType: %v", err)
			}
			if got != tc.wantType {
				t.Fatalf("tipo = %q, esperado %q", got, tc.wantType)
			}
		})
	}
}

func TestMCPServerConfigInvalid(t *testing.T) {
	const secret = "segredo-sentinela-202"
	cases := []struct {
		name     string
		block    string
		wantPath string
	}{
		{
			name:     "type inválido",
			block:    "        type: stdio\n        url: https://example.test/mcp\n",
			wantPath: "engines.fake.mcp.srv.type",
		},
		{
			name:     "remoto sem url",
			block:    "        type: remote\n",
			wantPath: "engines.fake.mcp.srv.url",
		},
		{
			name: "remoto com command",
			block: `        type: remote
        url: https://example.test/mcp
        command: ["luggage-secret"]
`,
			wantPath: "engines.fake.mcp.srv.command",
		},
		{
			name: "remoto com cwd",
			block: `        url: https://example.test/mcp
        cwd: /tmp/segredo
`,
			wantPath: "engines.fake.mcp.srv.cwd",
		},
		{
			name: "remoto com environment",
			block: `        url: https://example.test/mcp
        environment:
          API_KEY: ` + secret + `
`,
			wantPath: "engines.fake.mcp.srv.environment",
		},
		{
			name:     "local sem command",
			block:    "        type: local\n",
			wantPath: "engines.fake.mcp.srv.command",
		},
		{
			name:     "local command vazio",
			block:    "        command: []\n        cwd: .\n",
			wantPath: "engines.fake.mcp.srv.",
		},
		{
			name:     "local command0 vazio",
			block:    "        command: [\"  \"]\n",
			wantPath: "engines.fake.mcp.srv.command",
		},
		{
			name: "local com url",
			block: `        type: local
        command: ["helper"]
        url: https://example.test/mcp
`,
			wantPath: "engines.fake.mcp.srv.url",
		},
		{
			name: "local com headers",
			block: `        command: ["helper"]
        headers:
          Authorization: Bearer ` + secret + `
`,
			wantPath: "engines.fake.mcp.srv.headers",
		},
		{
			name: "ambíguo url e command",
			block: `        url: https://example.test/mcp
        command: ["helper"]
`,
			wantPath: "engines.fake.mcp.srv.type",
		},
		{
			name:     "sem url nem command",
			block:    "        headers:\n          Authorization: Bearer " + secret + "\n",
			wantPath: "engines.fake.mcp.srv.type",
		},
		{
			name: "desabilitado com estrutura inválida",
			block: `        type: remote
        enabled: false
        environment:
          API_KEY: ` + secret + `
`,
			wantPath: "engines.fake.mcp.srv.url",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ParseBytes(t.TempDir(), []byte(mcpConfigDocument(tc.block)))
			if err == nil {
				t.Fatal("esperava erro de validação")
			}
			msg := err.Error()
			if !strings.Contains(msg, tc.wantPath) {
				t.Fatalf("erro %q não contém %q", msg, tc.wantPath)
			}
			if strings.Contains(msg, secret) {
				t.Fatalf("erro vazou sentinela: %q", msg)
			}
		})
	}
}

func TestValidateMCPServerErrorsDoNotLeakValues(t *testing.T) {
	const secret = "valor-secreto-sentinela"
	err := ValidateMCPServer("fake", "srv", MCPServerConfig{
		Type:        "local",
		Command:     []string{"helper"},
		Headers:     map[string]string{"Authorization": secret},
		Environment: map[string]string{"API_KEY": secret},
	})
	if err == nil {
		t.Fatal("esperava erro")
	}
	if !strings.Contains(err.Error(), "engines.fake.mcp.srv.headers") {
		t.Fatalf("erro inesperado: %v", err)
	}
	if strings.Contains(err.Error(), secret) {
		t.Fatalf("erro vazou valor: %v", err)
	}
}
