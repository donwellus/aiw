package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/netcheck"
)

type Opencode struct {
	name    string
	cfg     config.EngineConfig
	dataDir string
}

func NewOpencode(name string, cfg config.EngineConfig, dataDir string) (*Opencode, error) {
	if cfg.Bin == "" {
		cfg.Bin = "opencode"
	}
	if _, err := exec.LookPath(cfg.Bin); err != nil {
		return nil, fmt.Errorf("binário %q do engine %s não encontrado: %w", cfg.Bin, name, err)
	}
	if _, err := writeOpencodeMCP(dataDir, name, cfg); err != nil {
		return nil, err
	}
	return &Opencode{name: name, cfg: cfg, dataDir: dataDir}, nil
}

func (o *Opencode) Name() string {
	return o.name
}

func (o *Opencode) Run(ctx context.Context, req Request) (Result, error) {
	start := time.Now()
	cctx := ctx
	if req.Timeout > 0 {
		var cancel context.CancelFunc
		cctx, cancel = context.WithTimeout(ctx, req.Timeout)
		defer cancel()
	}

	requestedModel := req.Model
	if requestedModel == "" {
		requestedModel = o.cfg.Model
	}
	mcpPath, _, err := writeOpencodeMCPFiltered(o.dataDir, o.name, o.cfg, req.MCPRestricted, req.MCPAllowlist)
	if err != nil {
		return Result{ExitCode: -1, Stderr: err.Error(), ArtifactPaths: []string{}}, err
	}
	args := []string{"run", "--format", "json"}
	if requestedModel != "" {
		args = append(args, "--model", requestedModel)
	}
	if o.cfg.AutoApprove {
		args = append(args, "--auto")
	}
	if agent := strings.TrimSpace(req.Agent); agent != "" {
		args = append(args, "--agent", agent)
	}
	args = append(args, o.cfg.ExtraArgs...)
	if strings.HasPrefix(strings.TrimSpace(req.Prompt), "-") {
		args = append(args, "--")
	}
	args = append(args, req.Prompt)

	cmd := exec.CommandContext(cctx, o.cfg.Bin, args...)
	cmd.Dir = req.Workdir
	reserved := []string{}
	if mcpPath != "" {
		reserved = append(reserved, "OPENCODE_CONFIG="+mcpPath)
	}
	cmd.Env = commandEnv(req.Env, reserved...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	runErr := cmd.Run()
	acc := parseOpencodeEvents(stdout.Bytes())
	effectiveModel, modelVariant := resolveOpencodeModel(req.Model, o.cfg.Model, acc)
	cost := acc.cost
	if cost == 0 {
		cost = estimatePricingCost(o.cfg.Pricing, effectiveModel, acc.inputTokens, acc.outputTokens)
	}
	result := Result{
		Output:    acc.text(),
		SessionID: acc.sessionID,
		Usage: Usage{
			InputTokens:              acc.inputTokens,
			OutputTokens:             acc.outputTokens,
			CostUSD:                  cost,
			CacheCreationInputTokens: acc.cacheCreationTokens,
			CacheReadInputTokens:     acc.cacheReadTokens,
			ReasoningTokens:          acc.reasoningTokens,
		},
		Model:         effectiveModel,
		ModelVariant:  modelVariant,
		Raw:           stdout.Bytes(),
		Command:       displayCommand(o.cfg.Bin, args[:len(args)-1]),
		Duration:      time.Since(start),
		ExitCode:      -1,
		ArtifactPaths: []string{},
	}
	if result.Output == "" {
		result.Output = strings.TrimSpace(stdout.String())
	}
	if runErr != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = strings.TrimSpace(stdout.String())
		}
		result.ExitCode = exitCode(runErr)
		result.Stderr = stderr.String()
		if result.Stderr == "" {
			result.Stderr = stdout.String()
		}
		classified := netcheck.ClassifyOutput("engine:"+o.name+"/"+req.Stage, msg, exitCode(runErr), runErr)
		if netcheck.IsNetwork(classified) {
			return result, classified
		}
		return result, fmt.Errorf("opencode falhou no estágio %s: %w: %s", req.Stage, runErr, truncate(msg, 2000))
	}
	result.ExitCode = 0
	return result, nil
}

type opencodeAcc struct {
	sessionID           string
	cost                float64
	inputTokens         int
	outputTokens        int
	cacheCreationTokens int
	cacheReadTokens     int
	reasoningTokens     int
	modelID             string
	providerID          string
	variant             string
	texts               []string
}

func (a *opencodeAcc) text() string {
	if len(a.texts) == 0 {
		return ""
	}
	return truncate(strings.Join(a.texts, "\n"), 200000)
}

func parseOpencodeEvents(raw []byte) *opencodeAcc {
	acc := &opencodeAcc{}
	for _, line := range bytes.Split(raw, []byte("\n")) {
		line = bytes.TrimSpace(line)
		if len(line) == 0 {
			continue
		}
		var value any
		if err := json.Unmarshal(line, &value); err != nil {
			continue
		}
		collectOpencodeUsage(value, acc)
		walkOpencode(value, acc)
	}
	return acc
}

// collectOpencodeUsage contabiliza cada evento step_finish exatamente uma vez.
// Ele não desce em mapas arbitrários: evita capturar cost/tokens/usage de
// mensagens acumuladas ou payloads de ferramentas.
func collectOpencodeUsage(value any, acc *opencodeAcc) {
	switch typed := value.(type) {
	case map[string]any:
		part, _ := typed["part"].(map[string]any)
		if !isStepFinish(typed) && !isStepFinish(part) {
			return
		}
		captureModelFields(typed, acc)
		captureModelFields(part, acc)
		source := typed
		if hasUsageFields(part) {
			source = part
		}
		if f, ok := toFloat(source["cost"]); ok {
			acc.cost += f
		}
		if m, ok := source["tokens"].(map[string]any); ok {
			acc.inputTokens += tokenField(m, "input", "input_tokens", "prompt")
			acc.outputTokens += tokenField(m, "output", "output_tokens", "completion")
			acc.reasoningTokens += tokenField(m, "reasoning", "reasoning_tokens")
			read, write := cacheTokenFields(m)
			acc.cacheReadTokens += read
			acc.cacheCreationTokens += write
			return
		}
		if m, ok := source["usage"].(map[string]any); ok {
			acc.inputTokens += tokenField(m, "input", "input_tokens", "prompt_tokens")
			acc.outputTokens += tokenField(m, "output", "output_tokens", "completion_tokens")
			acc.reasoningTokens += tokenField(m, "reasoning", "reasoning_tokens")
			read, write := cacheTokenFields(m)
			acc.cacheReadTokens += read
			acc.cacheCreationTokens += write
		}
	case []any:
		for _, item := range typed {
			collectOpencodeUsage(item, acc)
		}
	}
}

func isStepFinish(m map[string]any) bool {
	if m == nil {
		return false
	}
	t, _ := m["type"].(string)
	t = strings.ReplaceAll(strings.ToLower(strings.TrimSpace(t)), "-", "_")
	return t == "step_finish"
}

func hasUsageFields(m map[string]any) bool {
	if m == nil {
		return false
	}
	_, cost := m["cost"]
	_, tokens := m["tokens"]
	_, usage := m["usage"]
	return cost || tokens || usage
}

func captureModelFields(m map[string]any, acc *opencodeAcc) {
	if m == nil {
		return
	}
	for _, key := range []string{"providerID", "providerId", "provider_id"} {
		if s, ok := m[key].(string); ok && strings.TrimSpace(s) != "" {
			acc.providerID = strings.TrimSpace(s)
		}
	}
	for _, key := range []string{"modelID", "modelId", "model_id"} {
		if s, ok := m[key].(string); ok && strings.TrimSpace(s) != "" {
			acc.modelID = strings.TrimSpace(s)
		}
	}
	if s, ok := m["variant"].(string); ok && strings.TrimSpace(s) != "" {
		acc.variant = strings.TrimSpace(s)
	}
}

func walkOpencode(value any, acc *opencodeAcc) {
	switch typed := value.(type) {
	case map[string]any:
		for key, raw := range typed {
			switch key {
			case "sessionID", "sessionId", "session_id":
				if s, ok := raw.(string); ok && s != "" {
					acc.sessionID = s
				}
			case "text":
				if s, ok := raw.(string); ok && s != "" && isTextPart(typed) {
					acc.texts = appendUnique(acc.texts, s)
				}
			}
			walkOpencode(raw, acc)
		}
	case []any:
		for _, item := range typed {
			walkOpencode(item, acc)
		}
	}
}

func isTextPart(m map[string]any) bool {
	if t, ok := m["type"].(string); ok && strings.Contains(strings.ToLower(t), "text") {
		return true
	}
	if part, ok := m["part"].(map[string]any); ok {
		if t, ok := part["type"].(string); ok && strings.Contains(strings.ToLower(t), "text") {
			return true
		}
	}
	return false
}

// cacheTokenFields extrai tokens de cache do mapa de uso. Aceita o bloco
// aninhado "cache" (read/write) usado pelo opencode e aliases planos usados
// por outros provedores. Blocos aninhados têm precedência.
func cacheTokenFields(m map[string]any) (read, write int) {
	if cache, ok := m["cache"].(map[string]any); ok {
		read = tokenField(cache, "read", "cache_read_input_tokens", "cache_read")
		write = tokenField(cache, "write", "creation", "cache_creation_input_tokens", "cache_write")
	}
	if read == 0 {
		read = tokenField(m, "cache_read_input_tokens", "cache_read", "cacheRead")
	}
	if write == 0 {
		write = tokenField(m, "cache_creation_input_tokens", "cache_write", "cache_write_input_tokens", "cacheCreation")
	}
	return read, write
}

// tokenField devolve o primeiro alias presente e conversível em inteiro.
// A precedência evita contar o mesmo campo duas vezes quando o evento traz
// mais de um alias (ex.: "input" e "prompt_tokens").
func tokenField(m map[string]any, keys ...string) int {
	for _, key := range keys {
		raw, exists := m[key]
		if !exists {
			continue
		}
		if f, ok := toFloat(raw); ok {
			return int(f)
		}
	}
	return 0
}

func toFloat(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case float32:
		return float64(n), true
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	case json.Number:
		f, err := n.Float64()
		return f, err == nil
	case string:
		f, err := strconv.ParseFloat(n, 64)
		return f, err == nil
	default:
		return 0, false
	}
}

func (a *opencodeAcc) eventModel() string {
	if a == nil {
		return ""
	}
	switch {
	case a.providerID != "" && a.modelID != "":
		return a.providerID + "/" + a.modelID
	case a.modelID != "":
		return a.modelID
	default:
		return ""
	}
}

// resolveOpencodeModel devolve o modelo efetivo (string completa, com variante)
// e a variante separada do sufixo "#". Prefere campos futuros do evento quando
// presentes; caso contrário, usa o modelo solicitado/configurado.
func resolveOpencodeModel(reqModel, cfgModel string, acc *opencodeAcc) (string, string) {
	model := strings.TrimSpace(reqModel)
	if model == "" {
		model = strings.TrimSpace(cfgModel)
	}
	if acc != nil {
		if ev := acc.eventModel(); ev != "" {
			model = ev
		}
	}
	if model == "" {
		return "", ""
	}
	base, variant := SplitModelVariant(model)
	if variant == "" && acc != nil && acc.variant != "" {
		variant = acc.variant
	}
	if base == "" {
		return "", ""
	}
	if variant != "" {
		return base + "#" + variant, variant
	}
	return base, ""
}

func estimatePricingCost(pricing map[string]config.ModelPricing, model string, inputTokens, outputTokens int) float64 {
	p, ok := lookupModelPricing(pricing, model)
	if !ok {
		return 0
	}
	return float64(inputTokens)/1_000_000.0*p.InputPerMTok +
		float64(outputTokens)/1_000_000.0*p.OutputPerMTok
}

func lookupModelPricing(pricing map[string]config.ModelPricing, model string) (config.ModelPricing, bool) {
	model = strings.TrimSpace(model)
	if model == "" || len(pricing) == 0 {
		return config.ModelPricing{}, false
	}
	if p, ok := pricing[model]; ok {
		return p, true
	}
	base, _ := SplitModelVariant(model)
	if base != "" && base != model {
		if p, ok := pricing[base]; ok {
			return p, true
		}
	}
	return config.ModelPricing{}, false
}

func appendUnique(items []string, value string) []string {
	for _, item := range items {
		if item == value {
			return items
		}
	}
	return append(items, value)
}
