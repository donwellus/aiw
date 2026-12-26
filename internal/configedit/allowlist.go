package configedit

import (
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/donwellus/aiw/internal/config"
)

var deliveryFields = map[string]fieldKind{
	"pr":                           kindBool,
	"merge":                        kindString,
	"method":                       kindString,
	"pr_meta":                      kindString,
	"branch_prefix":                kindString,
	"require_ci":                   kindBool,
	"required_checks":              kindStringList,
	"ci_timeout":                   kindDuration,
	"ci_poll_interval":             kindDuration,
	"max_fix_rounds":               kindInt,
	"guided_rounds":                kindInt,
	"ci_fix":                       kindBool,
	"ci_fix_checks":                kindStringList,
	"max_ci_fix_rounds":            kindInt,
	"merge_concurrency":            kindInt,
	"external_review":              kindString,
	"external_reply":               kindString,
	"external_review_bots":         kindLoginList,
	"external_review_bot_commands": kindStringMap,
	"resolve_conflicts":            kindString,
	"conflict_max_rounds":          kindInt,
	"poll_interval":                kindDuration,
	"max_added_lines":              kindInt,
	"reviewers":                    kindReviewers,
	"reviewers_count":              kindInt,
}

var codebaseFields = map[string]fieldKind{
	"lint_commands": kindStringList,
}

var defaultsFields = map[string]fieldKind{
	"workers":               kindInt,
	"budget_usd":            kindNumber,
	"timeout":               kindDuration,
	"max_test_retries":      kindInt,
	"max_review_rounds":     kindInt,
	"max_gate_rounds":       kindInt,
	"claim_ttl":             kindDuration,
	"drain_timeout":         kindDuration,
	"review_max_diff_bytes": kindInt,
}

var dependenciesFields = map[string]fieldKind{
	"start_after": kindString,
}

var baseUpdateFields = map[string]fieldKind{
	"default_branch": kindString,
	"stacked":        kindString,
}

var cleanupFields = map[string]fieldKind{
	"enabled":       kindBool,
	"on_success":    kindBool,
	"interval":      kindDuration,
	"keep_branches": kindBool,
	"force":         kindBool,
}

var tasksFields = map[string]fieldKind{
	"running_state":  kindString,
	"done_state":     kindString,
	"failed_state":   kindString,
	"pending_state":  kindString,
	"canceled_state": kindString,
}

var validStages = map[string]bool{
	"intake":       true,
	"requirements": true,
	"architect":    true,
	"implement":    true,
	"test":         true,
	"review":       true,
	"deliver":      true,
	"correct":      true,
}

var validGates = map[string]bool{
	"intake": true,
	"spec":   true,
	"plan":   true,
	"review": true,
}

var allowedGateNames = map[string]bool{
	"auto":   true,
	"human":  true,
	"policy": true,
	"off":    true,
	"on":     true,
	"true":   true,
	"false":  true,
}

func resolveField(cfg *config.Config, path string) (fieldSpec, error) {
	trimmed := strings.TrimSpace(path)
	if trimmed == "" {
		return fieldSpec{}, fmt.Errorf("path vazio")
	}
	if strings.ContainsAny(trimmed, "/\\") {
		return fieldSpec{}, fmt.Errorf("path inválido: %s", path)
	}
	parts := strings.Split(trimmed, ".")
	for _, part := range parts {
		if part == "" || part == "." || part == ".." {
			return fieldSpec{}, fmt.Errorf("path inválido: %s", path)
		}
	}
	if len(parts) == 2 && parts[0] == "delivery" {
		if kind, ok := deliveryFields[parts[1]]; ok {
			return fieldSpec{path: trimmed, kind: kind}, nil
		}
	}
	if len(parts) == 2 && parts[0] == "codebase" {
		if kind, ok := codebaseFields[parts[1]]; ok {
			return fieldSpec{path: trimmed, kind: kind}, nil
		}
	}
	if len(parts) == 2 && parts[0] == "defaults" {
		if kind, ok := defaultsFields[parts[1]]; ok {
			return fieldSpec{path: trimmed, kind: kind}, nil
		}
	}
	if len(parts) == 2 && parts[0] == "dependencies" {
		if kind, ok := dependenciesFields[parts[1]]; ok {
			return fieldSpec{path: trimmed, kind: kind}, nil
		}
	}
	if len(parts) == 2 && parts[0] == "cleanup" {
		if kind, ok := cleanupFields[parts[1]]; ok {
			return fieldSpec{path: trimmed, kind: kind}, nil
		}
	}
	if len(parts) == 2 && parts[0] == "tasks" {
		if kind, ok := tasksFields[parts[1]]; ok {
			return fieldSpec{path: trimmed, kind: kind}, nil
		}
	}
	if len(parts) == 3 && parts[0] == "delivery" && parts[1] == "base_update" {
		if kind, ok := baseUpdateFields[parts[2]]; ok {
			return fieldSpec{path: trimmed, kind: kind}, nil
		}
	}
	if len(parts) == 3 && parts[0] == "workspace" && parts[1] == "gates" {
		if !validGates[parts[2]] {
			return fieldSpec{}, fmt.Errorf("gate inválido: %s", parts[2])
		}
		return fieldSpec{path: trimmed, kind: kindGate}, nil
	}
	if len(parts) == 3 && parts[0] == "stages" {
		if !validStages[parts[1]] {
			return fieldSpec{}, fmt.Errorf("stage inválido: %s", parts[1])
		}
		switch parts[2] {
		case "engine", "model":
			return fieldSpec{path: trimmed, kind: kindString}, nil
		case "agent":
			return fieldSpec{path: trimmed, kind: kindStageAgent}, nil
		case "mcp":
			return fieldSpec{path: trimmed, kind: kindStageMCPList}, nil
		}
	}
	_ = cfg
	return fieldSpec{}, fmt.Errorf("path fora da allowlist: %s", path)
}

func normalizePatch(cfg *config.Config, patch Patch) (Patch, error) {
	if len(patch.Set) == 0 {
		return Patch{}, fmt.Errorf("patch vazio")
	}
	out := Patch{Set: make(map[string]any, len(patch.Set))}
	// Fase 1: normaliza todos os campos e valida engines explicitamente
	// alterados. A allowlist de MCP é validada na fase 2 contra o engine
	// efetivo do estágio, considerando um engine alterado no mesmo patch.
	for path, value := range patch.Set {
		if value == nil {
			return Patch{}, fmt.Errorf("valor nulo não permitido para %s", path)
		}
		spec, err := resolveField(cfg, path)
		if err != nil {
			return Patch{}, err
		}
		normalized, err := normalizeValue(spec, value)
		if err != nil {
			return Patch{}, err
		}
		if strings.HasPrefix(spec.path, "stages.") && strings.HasSuffix(spec.path, ".engine") {
			engine, _ := normalized.(string)
			if _, ok := cfg.Engines[engine]; !ok {
				return Patch{}, fmt.Errorf("%s: engine %q não configurado", spec.path, engine)
			}
		}
		if spec.path != path {
			out.Set[spec.path] = normalized
			continue
		}
		out.Set[path] = normalized
	}
	// Fase 2: valida allowlist explícita de MCP contra o engine efetivo do
	// estágio (patch de engine vence o config atual).
	for path, value := range out.Set {
		if !strings.HasPrefix(path, "stages.") || !strings.HasSuffix(path, ".mcp") {
			continue
		}
		stage := strings.TrimSuffix(strings.TrimPrefix(path, "stages."), ".mcp")
		engineName := cfg.StageEngine(stage)
		if patched, ok := out.Set["stages."+stage+".engine"]; ok {
			if name, ok := patched.(string); ok && name != "" {
				engineName = name
			}
		}
		ec, err := cfg.EngineConfig(engineName)
		if err != nil {
			return Patch{}, fmt.Errorf("%s: %w", path, err)
		}
		names, ok := value.([]string)
		if !ok {
			return Patch{}, fmt.Errorf("%s: esperado lista de textos", path)
		}
		if err := config.ValidateStageMCPList(stage, engineName, ec, names); err != nil {
			return Patch{}, err
		}
	}
	return out, nil
}

func normalizeValue(spec fieldSpec, value any) (any, error) {
	switch spec.kind {
	case kindBool:
		return toBool(value)
	case kindInt:
		n, err := toInt64(value)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", spec.path, err)
		}
		if spec.path == "delivery.guided_rounds" && n < 0 {
			return nil, fmt.Errorf("%s: não pode ser negativo", spec.path)
		}
		return n, nil
	case kindNumber:
		f, err := toFloat64(value)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", spec.path, err)
		}
		return f, nil
	case kindString:
		s, ok := value.(string)
		if !ok {
			return nil, fmt.Errorf("%s: esperado texto", spec.path)
		}
		if spec.path == "dependencies.start_after" {
			return config.NormalizeStartAfter(s)
		}
		if strings.HasPrefix(spec.path, "delivery.base_update.") {
			return config.NormalizeBaseUpdatePolicy(spec.path, s)
		}
		return s, nil
	case kindStageAgent:
		s, ok := value.(string)
		if !ok {
			return nil, fmt.Errorf("%s: esperado texto", spec.path)
		}
		normalized, err := config.NormalizeStageAgent(s)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", spec.path, err)
		}
		return normalized, nil
	case kindStageMCPList:
		list, err := toStringList(value)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", spec.path, err)
		}
		normalized, err := config.NormalizeStageMCP(list)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", spec.path, err)
		}
		return normalized, nil
	case kindDuration:
		d, err := toDuration(value)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", spec.path, err)
		}
		return int64(d), nil
	case kindStringList:
		list, err := toStringList(value)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", spec.path, err)
		}
		return list, nil
	case kindLoginList:
		list, err := toStringList(value)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", spec.path, err)
		}
		normalized, err := config.NormalizeReviewersList(list)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", spec.path, err)
		}
		return normalized, nil
	case kindGate:
		return normalizeGate(value)
	case kindReviewers:
		return normalizeReviewersValue(spec.path, value)
	case kindStringMap:
		return normalizeStringMapValue(spec.path, value)
	default:
		return nil, fmt.Errorf("%s: tipo desconhecido", spec.path)
	}
}

// normalizeReviewersValue mantém a distinção entre o escalar `auto` e uma
// sequência de logins. A lista é normalizada pela mesma regra usada no load.
func normalizeReviewersValue(path string, value any) (any, error) {
	switch v := value.(type) {
	case string:
		parsed, err := config.ParseReviewersScalar(v)
		if err != nil {
			return nil, err
		}
		if !parsed.Enabled() {
			return []string{}, nil
		}
		if parsed.Auto {
			return "auto", nil
		}
		return []string{}, nil
	case []string:
		return normalizeReviewersLogins(path, v)
	case []any:
		logins := make([]string, 0, len(v))
		for _, item := range v {
			login, ok := item.(string)
			if !ok {
				return nil, fmt.Errorf("%s: esperado lista de logins", path)
			}
			logins = append(logins, login)
		}
		return normalizeReviewersLogins(path, logins)
	default:
		return nil, fmt.Errorf("%s: esperado auto ou lista de logins", path)
	}
}

func normalizeReviewersLogins(path string, logins []string) ([]string, error) {
	normalized, err := config.NormalizeReviewersList(logins)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return normalized, nil
}

// normalizeStringMapValue aceita o mapa já tipado, um mapa genérico com valores
// textuais ou um objeto JSON/YAML em texto. A normalização é a mesma do load de
// delivery.external_review_bot_commands.
func normalizeStringMapValue(path string, value any) (any, error) {
	switch v := value.(type) {
	case map[string]string:
		return normalizeStringMap(path, v)
	case map[string]any:
		raw := make(map[string]string, len(v))
		for login, item := range v {
			text, ok := item.(string)
			if !ok {
				return nil, fmt.Errorf("%s: esperado mapa login→comando", path)
			}
			raw[login] = text
		}
		return normalizeStringMap(path, raw)
	case string:
		var raw map[string]string
		if err := json.Unmarshal([]byte(v), &raw); err != nil {
			if err := yaml.Unmarshal([]byte(v), &raw); err != nil {
				return nil, fmt.Errorf("%s: esperado mapa login→comando", path)
			}
		}
		return normalizeStringMap(path, raw)
	default:
		return nil, fmt.Errorf("%s: esperado mapa login→comando", path)
	}
}

func normalizeStringMap(path string, raw map[string]string) (any, error) {
	normalized, err := config.NormalizeExternalReviewBotCommands(raw)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return normalized, nil
}

func toBool(value any) (bool, error) {
	switch v := value.(type) {
	case bool:
		return v, nil
	case string:
		switch strings.ToLower(strings.TrimSpace(v)) {
		case "true":
			return true, nil
		case "false":
			return false, nil
		}
	}
	return false, fmt.Errorf("esperado booleano")
}

func toInt64(value any) (int64, error) {
	switch v := value.(type) {
	case int:
		return int64(v), nil
	case int64:
		return v, nil
	case int32:
		return int64(v), nil
	case float64:
		if math.Trunc(v) != v || v > math.MaxInt64 || v < math.MinInt64 {
			return 0, fmt.Errorf("esperado inteiro")
		}
		return int64(v), nil
	case json.Number:
		return v.Int64()
	case string:
		return strconv.ParseInt(strings.TrimSpace(v), 10, 64)
	}
	return 0, fmt.Errorf("esperado inteiro")
}

func toFloat64(value any) (float64, error) {
	switch v := value.(type) {
	case float64:
		return v, nil
	case int:
		return float64(v), nil
	case int64:
		return float64(v), nil
	case json.Number:
		return v.Float64()
	case string:
		return strconv.ParseFloat(strings.TrimSpace(v), 64)
	}
	return 0, fmt.Errorf("esperado número")
}

func toDuration(value any) (time.Duration, error) {
	switch v := value.(type) {
	case time.Duration:
		return v, nil
	case string:
		return time.ParseDuration(strings.TrimSpace(v))
	case int:
		return time.Duration(v), nil
	case int64:
		return time.Duration(v), nil
	case float64:
		if math.Trunc(v) != v {
			return 0, fmt.Errorf("esperado duração")
		}
		return time.Duration(int64(v)), nil
	case json.Number:
		n, err := v.Int64()
		if err != nil {
			return 0, fmt.Errorf("esperado duração")
		}
		return time.Duration(n), nil
	}
	return 0, fmt.Errorf("esperado duração")
}

func toStringList(value any) ([]string, error) {
	switch v := value.(type) {
	case []string:
		out := make([]string, len(v))
		copy(out, v)
		return out, nil
	case []any:
		out := make([]string, 0, len(v))
		for _, item := range v {
			s, ok := item.(string)
			if !ok {
				return nil, fmt.Errorf("esperado lista de textos")
			}
			out = append(out, s)
		}
		return out, nil
	case string:
		var out []string
		if err := json.Unmarshal([]byte(v), &out); err == nil {
			return out, nil
		}
		return nil, fmt.Errorf("esperado lista de textos")
	}
	return nil, fmt.Errorf("esperado lista de textos")
}

func normalizeGate(value any) (any, error) {
	switch v := value.(type) {
	case bool:
		return v, nil
	case string:
		text := strings.ToLower(strings.TrimSpace(v))
		if !allowedGateNames[text] {
			return nil, fmt.Errorf("gate inválido %q (use auto, human, policy, off, on, true ou false)", v)
		}
		switch text {
		case "true":
			return true, nil
		case "false":
			return false, nil
		}
		return text, nil
	}
	return nil, fmt.Errorf("gate inválido")
}
