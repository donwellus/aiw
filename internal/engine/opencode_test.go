package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"log"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/donwellus/aiw/internal/config"
)

func assertCost(t *testing.T, got, want float64) {
	t.Helper()
	if math.Abs(got-want) > 1e-9 {
		t.Fatalf("cost = %v; esperado %v", got, want)
	}
}

func TestParseOpencodeEventsSumsStepFinish(t *testing.T) {
	raw := []byte(`{"type":"session","sessionID":"ses_123"}
{"type":"text","text":"Analisando o repositório"}
{"type":"step_finish","part":{"type":"step-finish","cost":0.001,"tokens":{"input":120,"output":30,"reasoning":9,"cache":{"read":7,"write":3}}}}
{"type":"step_finish","part":{"type":"step-finish","cost":0.002,"tokens":{"input":80,"output":20}}}
`)
	acc := parseOpencodeEvents(raw)
	if acc.sessionID != "ses_123" {
		t.Fatalf("sessionID = %q", acc.sessionID)
	}
	assertCost(t, acc.cost, 0.003)
	if acc.inputTokens != 200 || acc.outputTokens != 50 {
		t.Fatalf("tokens = %d/%d; esperado 200/50", acc.inputTokens, acc.outputTokens)
	}
	if acc.reasoningTokens != 9 || acc.cacheReadTokens != 7 || acc.cacheCreationTokens != 3 {
		t.Fatalf("cache/reasoning = %d/%d/%d; esperado 9/7/3", acc.reasoningTokens, acc.cacheReadTokens, acc.cacheCreationTokens)
	}
	if acc.text() == "" {
		t.Fatal("texto não extraído")
	}
}

func TestParseOpencodeEventsCacheAliases(t *testing.T) {
	raw := []byte(`{"type":"step_finish","cost":0.001,"tokens":{"input":10,"output":5,"reasoning_tokens":2,"cache_read_input_tokens":4,"cache_creation_input_tokens":6}}`)
	acc := parseOpencodeEvents(raw)
	if acc.reasoningTokens != 2 || acc.cacheReadTokens != 4 || acc.cacheCreationTokens != 6 {
		t.Fatalf("cache/reasoning = %d/%d/%d; esperado 2/4/6", acc.reasoningTokens, acc.cacheReadTokens, acc.cacheCreationTokens)
	}
}

func TestParseOpencodeEventsLegacyStepFinish(t *testing.T) {
	raw := []byte(`{"type":"session","sessionID":"ses_1"}
{"type":"step_finish","cost":0.001,"tokens":{"input":120,"output":30}}
{"type":"step_finish","cost":0.002,"tokens":{"input":80,"output":20}}
`)
	acc := parseOpencodeEvents(raw)
	assertCost(t, acc.cost, 0.003)
	if acc.inputTokens != 200 || acc.outputTokens != 50 {
		t.Fatalf("tokens = %d/%d; esperado 200/50", acc.inputTokens, acc.outputTokens)
	}
}

func TestParseOpencodeEventsIgnoresNonStepFinishUsage(t *testing.T) {
	raw := []byte(`{"type":"session","sessionID":"ses_1"}
{"type":"text","text":"mensagem","cost":99,"tokens":{"input":999},"usage":{"input":999}}
{"type":"step_finish","part":{"type":"step-finish","cost":0.003,"tokens":{"input":10,"output":5}},"cost":9,"tokens":{"input":900,"output":900}}
{"type":"tool_result","part":{"type":"tool","cost":7,"tokens":{"input":777}}}
`)
	acc := parseOpencodeEvents(raw)
	assertCost(t, acc.cost, 0.003)
	if acc.inputTokens != 10 || acc.outputTokens != 5 {
		t.Fatalf("tokens = %d/%d; esperado 10/5", acc.inputTokens, acc.outputTokens)
	}
}

func TestParseOpencodeEventsPartialWithoutFinalStepFinish(t *testing.T) {
	t.Run("um step_finish sem final", func(t *testing.T) {
		raw := []byte(`{"type":"session","sessionID":"ses_1"}
{"type":"step_finish","part":{"type":"step-finish","cost":0.004,"tokens":{"input":40,"output":10}}}
{"type":"text","text":"Concluído"}
`)
		acc := parseOpencodeEvents(raw)
		assertCost(t, acc.cost, 0.004)
		if acc.inputTokens != 40 || acc.outputTokens != 10 {
			t.Fatalf("tokens = %d/%d; esperado 40/10", acc.inputTokens, acc.outputTokens)
		}
		if acc.text() == "" {
			t.Fatal("texto não extraído")
		}
	})

	t.Run("nenhum step_finish", func(t *testing.T) {
		raw := []byte(`{"type":"session","sessionID":"ses_2"}
{"type":"text","text":"sem usage"}
`)
		acc := parseOpencodeEvents(raw)
		assertCost(t, acc.cost, 0)
		if acc.inputTokens != 0 || acc.outputTokens != 0 {
			t.Fatalf("tokens = %d/%d; esperado 0/0", acc.inputTokens, acc.outputTokens)
		}
		if acc.sessionID != "ses_2" {
			t.Fatalf("sessionID = %q", acc.sessionID)
		}
		if acc.text() != "sem usage" {
			t.Fatalf("texto = %q", acc.text())
		}
	})
}

func TestParseOpencodeEventsTokensPrecedenceOverUsage(t *testing.T) {
	raw := []byte(`{"type":"step_finish","cost":0.001,"tokens":{"input":10,"output":5},"usage":{"input":100,"output":50}}`)
	acc := parseOpencodeEvents(raw)
	if acc.inputTokens != 10 || acc.outputTokens != 5 {
		t.Fatalf("tokens = %d/%d; esperado 10/5 (tokens tem precedência)", acc.inputTokens, acc.outputTokens)
	}
}

func TestResolveOpencodeModel(t *testing.T) {
	tests := []struct {
		name        string
		reqModel    string
		cfgModel    string
		acc         *opencodeAcc
		wantModel   string
		wantVariant string
	}{
		{name: "req com variante", reqModel: "provider/model#max", wantModel: "provider/model#max", wantVariant: "max"},
		{name: "cfg com variante", cfgModel: "provider/model#max", wantModel: "provider/model#max", wantVariant: "max"},
		{name: "vazio", wantModel: "", wantVariant: ""},
		{
			name:        "evento provider+model+variant",
			acc:         &opencodeAcc{providerID: "p", modelID: "m", variant: "high"},
			wantModel:   "p/m#high",
			wantVariant: "high",
		},
		{name: "evento só model", acc: &opencodeAcc{modelID: "m"}, wantModel: "m", wantVariant: ""},
		{name: "req tem precedência sobre cfg", reqModel: "a/b", cfgModel: "c/d", wantModel: "a/b", wantVariant: ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			gotModel, gotVariant := resolveOpencodeModel(tc.reqModel, tc.cfgModel, tc.acc)
			if gotModel != tc.wantModel || gotVariant != tc.wantVariant {
				t.Fatalf("resolve = (%q, %q); esperado (%q, %q)", gotModel, gotVariant, tc.wantModel, tc.wantVariant)
			}
		})
	}
}

func TestEstimatePricingCost(t *testing.T) {
	base := map[string]config.ModelPricing{
		"provider/model":      {InputPerMTok: 0.14, OutputPerMTok: 0.28},
		"provider/model#max":  {InputPerMTok: 0.10, OutputPerMTok: 0.20},
		"provider/other":      {InputPerMTok: 0.14, OutputPerMTok: 0.28},
		"provider/other#max":  {InputPerMTok: 0.10, OutputPerMTok: 0.20},
		"provider/zero-price": {},
	}
	tests := []struct {
		name         string
		pricing      map[string]config.ModelPricing
		model        string
		inputTokens  int
		outputTokens int
		want         float64
	}{
		{
			name:         "formula base",
			pricing:      base,
			model:        "provider/model",
			inputTokens:  1_000_000,
			outputTokens: 1_000_000,
			want:         0.42,
		},
		{
			name:         "chave exata tem precedência",
			pricing:      base,
			model:        "provider/model#max",
			inputTokens:  1_000_000,
			outputTokens: 1_000_000,
			want:         0.30,
		},
		{
			name:         "fallback para chave sem variante",
			pricing:      base,
			model:        "provider/other#high",
			inputTokens:  1_000_000,
			outputTokens: 1_000_000,
			want:         0.42,
		},
		{
			name:         "sem pricing",
			pricing:      nil,
			model:        "provider/model",
			inputTokens:  1_000_000,
			outputTokens: 1_000_000,
			want:         0,
		},
		{
			name:         "modelo vazio",
			pricing:      base,
			model:        "",
			inputTokens:  1_000_000,
			outputTokens: 1_000_000,
			want:         0,
		},
		{
			name:         "preço zero explícito",
			pricing:      base,
			model:        "provider/zero-price",
			inputTokens:  1_000_000,
			outputTokens: 1_000_000,
			want:         0,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := estimatePricingCost(tc.pricing, tc.model, tc.inputTokens, tc.outputTokens)
			assertCost(t, got, tc.want)
		})
	}
}

func writeOpencodeFakeBin(t *testing.T, lines ...string) string {
	t.Helper()
	dir := t.TempDir()
	script := filepath.Join(dir, "opencode-fake.sh")
	body := "#!/bin/sh\n"
	for _, line := range lines {
		body += "printf '%s\\n' '" + line + "'\n"
	}
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	return script
}

func TestOpencodeRunPricingAndModel(t *testing.T) {
	pricing := map[string]config.ModelPricing{
		"provider/model": {InputPerMTok: 0.14, OutputPerMTok: 0.28},
	}

	t.Run("fallback aplicado com custo 0", func(t *testing.T) {
		bin := writeOpencodeFakeBin(t, `{"type":"step_finish","part":{"type":"step-finish","cost":0,"tokens":{"input":1000000,"output":500000}}}`)
		cfg := config.EngineConfig{Driver: "opencode", Bin: bin, Pricing: pricing}
		eng, err := NewOpencode("opencode", cfg, t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		res, err := eng.Run(context.Background(), Request{Stage: "implement", Workdir: t.TempDir(), Prompt: "x", Model: "provider/model#max"})
		if err != nil {
			t.Fatal(err)
		}
		assertCost(t, res.Usage.CostUSD, 0.28)
		if res.Model != "provider/model#max" || res.ModelVariant != "max" {
			t.Fatalf("model = %q variant = %q", res.Model, res.ModelVariant)
		}
	})

	t.Run("custo reportado preservado", func(t *testing.T) {
		bin := writeOpencodeFakeBin(t, `{"type":"step_finish","part":{"type":"step-finish","cost":0.01,"tokens":{"input":1000000,"output":500000}}}`)
		cfg := config.EngineConfig{Driver: "opencode", Bin: bin, Pricing: pricing}
		eng, err := NewOpencode("opencode", cfg, t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		res, err := eng.Run(context.Background(), Request{Stage: "implement", Workdir: t.TempDir(), Prompt: "x", Model: "provider/model"})
		if err != nil {
			t.Fatal(err)
		}
		assertCost(t, res.Usage.CostUSD, 0.01)
	})

	t.Run("sem pricing custo permanece 0", func(t *testing.T) {
		bin := writeOpencodeFakeBin(t, `{"type":"step_finish","part":{"type":"step-finish","cost":0,"tokens":{"input":1000000,"output":500000}}}`)
		cfg := config.EngineConfig{Driver: "opencode", Bin: bin}
		eng, err := NewOpencode("opencode", cfg, t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		res, err := eng.Run(context.Background(), Request{Stage: "implement", Workdir: t.TempDir(), Prompt: "x", Model: "provider/model"})
		if err != nil {
			t.Fatal(err)
		}
		assertCost(t, res.Usage.CostUSD, 0)
	})

	t.Run("sem modelo algum", func(t *testing.T) {
		bin := writeOpencodeFakeBin(t, `{"type":"text","text":"ok"}`)
		cfg := config.EngineConfig{Driver: "opencode", Bin: bin, Pricing: pricing}
		eng, err := NewOpencode("opencode", cfg, t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		res, err := eng.Run(context.Background(), Request{Stage: "implement", Workdir: t.TempDir(), Prompt: "x"})
		if err != nil {
			t.Fatal(err)
		}
		if res.Model != "" || res.ModelVariant != "" {
			t.Fatalf("model = %q variant = %q; esperado vazio", res.Model, res.ModelVariant)
		}
	})
}

func TestOpencodeRunSetsOpencodeConfigAndHidesMCPSecrets(t *testing.T) {
	dir := t.TempDir()
	dataDir := filepath.Join(t.TempDir(), ".aiw")
	argsPath := filepath.Join(dir, "args.txt")
	envPath := filepath.Join(dir, "env.txt")
	configOutPath := filepath.Join(dir, "opencode-config.txt")
	const headerSecret = "header-sentinel-opencode-1"
	const envSecret = "env-sentinel-opencode-2"

	var logs bytes.Buffer
	original := log.Writer()
	log.SetOutput(&logs)
	defer log.SetOutput(original)

	script := filepath.Join(dir, "opencode-fake.sh")
	body := `#!/bin/sh
printf '%s\n' "$@" > "$OPENCODE_ARGS_FILE"
env > "$OPENCODE_ENV_FILE"
printf '%s' "$OPENCODE_CONFIG" > "$OPENCODE_CONFIG_OUT"
printf '%s\n' '{"type":"step_finish","part":{"type":"step-finish","cost":0.001,"tokens":{"input":10,"output":5}}}'
printf '%s\n' '{"type":"text","text":"ok"}'
`
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}

	cfg := config.EngineConfig{
		Driver: "opencode",
		Bin:    script,
		MCP: map[string]config.MCPServerConfig{
			"remote": {
				URL:     "https://mcp.example.test/mcp",
				Headers: map[string]string{"Authorization": "Bearer " + headerSecret},
			},
			"local": {
				Command:     []string{"helper", "--serve"},
				Cwd:         t.TempDir(),
				Environment: map[string]string{"API_KEY": envSecret},
			},
		},
	}
	eng, err := NewOpencode("opencode", cfg, dataDir)
	if err != nil {
		t.Fatal(err)
	}

	expectedConfigPath := filepath.Join(dataDir, "mcp", "opencode-opencode.json")
	if !strings.HasSuffix(expectedConfigPath, filepath.Join(".aiw", "mcp", "opencode-opencode.json")) {
		t.Fatalf("caminho MCP inesperado: %s", expectedConfigPath)
	}
	assertMCPPermissions(t, expectedConfigPath)
	mcpData, err := os.ReadFile(expectedConfigPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{headerSecret, envSecret} {
		if !strings.Contains(string(mcpData), secret) {
			t.Fatalf("segredo MCP ausente do arquivo %s: %s", expectedConfigPath, mcpData)
		}
	}
	var open struct {
		Permissions []struct {
			Action string `json:"action"`
		} `json:"permissions"`
	}
	if err := json.Unmarshal(mcpData, &open); err != nil {
		t.Fatal(err)
	}
	actions := map[string]bool{}
	for _, permission := range open.Permissions {
		actions[permission.Action] = true
	}
	for _, want := range []string{"remote_*", "local_*"} {
		if !actions[want] {
			t.Fatalf("permissão %q ausente em %s", want, mcpData)
		}
	}

	res, err := eng.Run(context.Background(), Request{
		Stage:   "implement",
		Prompt:  "prompt-opencode-mcp-sentinels",
		Workdir: t.TempDir(),
		Env: []string{
			"OPENCODE_ARGS_FILE=" + argsPath,
			"OPENCODE_ENV_FILE=" + envPath,
			"OPENCODE_CONFIG_OUT=" + configOutPath,
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	configData, err := os.ReadFile(configOutPath)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(string(configData)); got != expectedConfigPath {
		t.Fatalf("OPENCODE_CONFIG = %q, esperado %q", got, expectedConfigPath)
	}
	argsData, err := os.ReadFile(argsPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(argsData), "prompt-opencode-mcp-sentinels") {
		t.Fatalf("prompt ausente do argv capturado: %s", argsData)
	}
	envData, err := os.ReadFile(envPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(envData), "OPENCODE_CONFIG="+expectedConfigPath) {
		t.Fatalf("OPENCODE_CONFIG ausente do ambiente do processo: %s", envData)
	}

	checks := []struct {
		label string
		value string
	}{
		{"argv", string(argsData)},
		{"env", string(envData)},
		{"Result.Command", res.Command},
		{"Result.Output", res.Output},
		{"Result.Raw/eventos", string(res.Raw)},
		{"Result.SessionID", res.SessionID},
		{"Result.Model", res.Model},
		{"Result.ModelVariant", res.ModelVariant},
		{"logs", logs.String()},
	}
	for _, check := range checks {
		assertMCPSecretAbsent(t, check.label, check.value, headerSecret, envSecret)
	}
}

func TestOpencodeRunUsesWorkdirWithoutDirFlag(t *testing.T) {
	dir := t.TempDir()
	workdir := filepath.Join(dir, "worktree")
	if err := os.MkdirAll(workdir, 0o755); err != nil {
		t.Fatal(err)
	}
	argsPath := filepath.Join(dir, "args.txt")
	cwdPath := filepath.Join(dir, "cwd.txt")
	t.Setenv("ARGS_FILE", argsPath)
	t.Setenv("CWD_FILE", cwdPath)

	script := filepath.Join(dir, "opencode-fake.sh")
	body := "#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$ARGS_FILE\"\npwd > \"$CWD_FILE\"\nprintf '%s\\n' '{\"type\":\"text\",\"text\":\"ok\"}'\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := config.EngineConfig{Driver: "opencode", Bin: script}
	eng, err := NewOpencode("opencode", cfg, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	res, err := eng.Run(context.Background(), Request{Stage: "implement", Workdir: workdir, Prompt: "x", Model: "provider/model"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Output != "ok" {
		t.Fatalf("output = %q; esperado ok", res.Output)
	}

	argsData, err := os.ReadFile(argsPath)
	if err != nil {
		t.Fatal(err)
	}
	args := strings.Split(strings.TrimSpace(string(argsData)), "\n")
	for _, arg := range args {
		if arg == "--dir" || arg == workdir {
			t.Fatalf("args não devem conter --dir nem o worktree: %v", args)
		}
	}
	joined := " " + strings.Join(args, " ") + " "
	for _, want := range []string{" run ", " --format ", " json ", " --model ", " provider/model ", " x "} {
		if !strings.Contains(joined, want) {
			t.Fatalf("args = %v; falta %q", args, want)
		}
	}

	cwdData, err := os.ReadFile(cwdPath)
	if err != nil {
		t.Fatal(err)
	}
	got := strings.TrimSpace(string(cwdData))
	want := workdir
	// Em macOS /var é symlink para /private/var; o pwd do shell devolve o caminho
	// canônico, então comparamos os dois lados resolvidos.
	if resolved, err := filepath.EvalSymlinks(want); err == nil {
		want = resolved
	}
	if resolved, err := filepath.EvalSymlinks(got); err == nil {
		got = resolved
	}
	if got != want {
		t.Fatalf("cwd = %q; esperado %q", got, workdir)
	}
}
