package claude

import "fmt"

// mergeSettings faz o merge semântico do settings.json: preserva chaves e regras
// existentes e adiciona apenas o que falta. Nenhuma das writeTools é adicionada
// a permissions.allow.
func mergeSettings(existing map[string]any) (map[string]any, error) {
	merged, err := deepCopyObject(existing)
	if err != nil {
		return nil, err
	}
	permissions := map[string]any{}
	if raw, ok := merged["permissions"]; ok {
		typed, ok := raw.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("permissions deve ser um objeto JSON")
		}
		permissions = typed
	}
	allow, err := mergeRules(permissions, "allow", allowRules())
	if err != nil {
		return nil, err
	}
	ask, err := mergeRules(permissions, "ask", askRules())
	if err != nil {
		return nil, err
	}
	permissions["allow"] = allow
	permissions["ask"] = ask
	if _, ok := permissions["defaultMode"]; !ok {
		permissions["defaultMode"] = "acceptEdits"
	}
	merged["permissions"] = permissions
	return merged, nil
}

// mergeRules preserva a ordem e as entradas existentes de um array de regras e
// acrescenta, na ordem canônica, apenas as regras ausentes.
func mergeRules(permissions map[string]any, key string, additions []string) ([]any, error) {
	raw, ok := permissions[key]
	if !ok {
		rules := make([]any, 0, len(additions))
		for _, addition := range additions {
			rules = append(rules, addition)
		}
		return rules, nil
	}
	existing, ok := raw.([]any)
	if !ok {
		return nil, fmt.Errorf("permissions.%s deve ser um array", key)
	}
	rules := make([]any, len(existing))
	copy(rules, existing)
	seen := make(map[string]bool, len(existing))
	for _, item := range existing {
		if name, ok := item.(string); ok {
			seen[name] = true
		}
	}
	for _, addition := range additions {
		if seen[addition] {
			continue
		}
		rules = append(rules, addition)
		seen[addition] = true
	}
	return rules, nil
}
