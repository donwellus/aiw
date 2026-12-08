package config

import (
	"reflect"
	"strings"

	"gopkg.in/yaml.v3"
)

// detectUnknownKeys varre o documento YAML e registra em Warnings cada chave
// que não corresponde a uma tag `yaml` dos tipos de config. A detecção é
// tolerante: nunca falha o load, apenas avisa. Deve rodar depois da expansão
// de ambiente e antes de Normalize, preservando a ordem do documento.
func (c *Config) detectUnknownKeys(document string) {
	if strings.TrimSpace(document) == "" {
		return
	}
	var root yaml.Node
	if err := yaml.Unmarshal([]byte(document), &root); err != nil {
		// O unmarshal principal já validou o documento; aqui a árvore é
		// apenas uma segunda leitura para os avisos.
		return
	}
	walker := &unknownKeyWalker{cfg: c, visiting: map[*yaml.Node]bool{}}
	walker.walk(&root, reflect.TypeOf(Config{}), "")
}

type unknownKeyWalker struct {
	cfg      *Config
	visiting map[*yaml.Node]bool
}

func (w *unknownKeyWalker) walk(node *yaml.Node, typ reflect.Type, path string) {
	node = resolveYAMLNode(node)
	typ = indirectType(typ)
	if node == nil || typ == nil {
		return
	}
	if w.visiting[node] {
		// Ancora reutilizada no caminho atual (inclusive ciclo): não
		// revalidate o mesmo nó para não recursar indefinidamente.
		return
	}
	w.visiting[node] = true
	defer delete(w.visiting, node)

	switch node.Kind {
	case yaml.DocumentNode:
		for _, child := range node.Content {
			w.walk(child, typ, path)
		}
	case yaml.MappingNode:
		switch typ.Kind() {
		case reflect.Struct:
			w.walkStruct(node, typ, path)
		case reflect.Map:
			w.walkMap(node, typ, path)
		}
	case yaml.SequenceNode:
		w.walkSequence(node, typ, path)
	}
}

func (w *unknownKeyWalker) walkStruct(node *yaml.Node, typ reflect.Type, path string) {
	fields := yamlFieldTypes(typ)
	names := make([]string, 0, len(fields))
	for name := range fields {
		names = append(names, name)
	}
	for i := 0; i+1 < len(node.Content); i += 2 {
		keyNode := node.Content[i]
		if keyNode.Kind != yaml.ScalarNode {
			continue
		}
		key := keyNode.Value
		if key == "<<" || keyNode.Tag == "!!merge" {
			continue
		}
		fieldType, known := fields[key]
		if known {
			w.walk(node.Content[i+1], fieldType, joinYAMLPath(path, key))
			continue
		}
		message := "chave desconhecida em " + joinYAMLPath(path, key)
		if suggestion, ok := suggestYAMLField(key, names); ok {
			message += "; sugestão: " + joinYAMLPath(path, suggestion)
		}
		w.cfg.addWarning(message)
	}
}

// walkMap percorre mapas com nomes livres (engines, sources, stages, mcp,
// pricing, headers, repo_map, gates). O nome da entrada não é validado; apenas
// o valor struct é comparado com as tags.
func (w *unknownKeyWalker) walkMap(node *yaml.Node, typ reflect.Type, path string) {
	if typ.Key().Kind() != reflect.String {
		return
	}
	element := typ.Elem()
	for i := 0; i+1 < len(node.Content); i += 2 {
		keyNode := node.Content[i]
		if keyNode.Kind != yaml.ScalarNode {
			continue
		}
		key := keyNode.Value
		if key == "<<" || keyNode.Tag == "!!merge" {
			continue
		}
		w.walk(node.Content[i+1], element, joinYAMLPath(path, key))
	}
}

func (w *unknownKeyWalker) walkSequence(node *yaml.Node, typ reflect.Type, path string) {
	switch typ.Kind() {
	case reflect.Slice, reflect.Array:
		element := typ.Elem()
		for _, child := range node.Content {
			w.walk(child, element, path)
		}
	}
}

// yamlFieldTypes mapeia cada nome de tag `yaml` de uma struct para o tipo do
// campo. Campos não exportados e com tag "-" ficam de fora.
func yamlFieldTypes(typ reflect.Type) map[string]reflect.Type {
	fields := make(map[string]reflect.Type, typ.NumField())
	for i := 0; i < typ.NumField(); i++ {
		field := typ.Field(i)
		if field.PkgPath != "" {
			continue
		}
		name, _, _ := strings.Cut(field.Tag.Get("yaml"), ",")
		if name == "-" {
			continue
		}
		if name == "" {
			name = strings.ToLower(field.Name)
		}
		fields[name] = field.Type
	}
	return fields
}

func indirectType(typ reflect.Type) reflect.Type {
	for typ != nil && typ.Kind() == reflect.Pointer {
		typ = typ.Elem()
	}
	return typ
}

// resolveYAMLNode segue aliases até o nó alvo, com proteção contra ciclos.
func resolveYAMLNode(node *yaml.Node) *yaml.Node {
	seen := map[*yaml.Node]bool{}
	for node != nil && node.Kind == yaml.AliasNode {
		if seen[node] {
			return nil
		}
		seen[node] = true
		node = node.Alias
	}
	return node
}

func joinYAMLPath(prefix, key string) string {
	if prefix == "" {
		return key
	}
	return prefix + "." + key
}

// suggestYAMLField devolve a única tag do mesmo struct a distância de edição
// ≤ 2. Empates ou distâncias maiores não geram sugestão.
func suggestYAMLField(key string, candidates []string) (string, bool) {
	best := ""
	bestDistance := 1 << 30
	tie := false
	for _, candidate := range candidates {
		if candidate == key {
			continue
		}
		distance := levenshteinDistance(key, candidate)
		switch {
		case distance < bestDistance:
			best = candidate
			bestDistance = distance
			tie = false
		case distance == bestDistance:
			tie = true
		}
	}
	if best == "" || tie || bestDistance > 2 {
		return "", false
	}
	return best, true
}

// levenshteinDistance calcula a distância de edição (inserção, remoção e
// substituição com custo 1) sobre runas.
func levenshteinDistance(a, b string) int {
	ar := []rune(a)
	br := []rune(b)
	if len(ar) == 0 {
		return len(br)
	}
	if len(br) == 0 {
		return len(ar)
	}
	previous := make([]int, len(br)+1)
	current := make([]int, len(br)+1)
	for j := 0; j <= len(br); j++ {
		previous[j] = j
	}
	for i := 1; i <= len(ar); i++ {
		current[0] = i
		for j := 1; j <= len(br); j++ {
			cost := 1
			if ar[i-1] == br[j-1] {
				cost = 0
			}
			insert := current[j-1] + 1
			remove := previous[j] + 1
			replace := previous[j-1] + cost
			current[j] = minInt(insert, remove, replace)
		}
		previous, current = current, previous
	}
	return previous[len(br)]
}

func minInt(values ...int) int {
	result := values[0]
	for _, value := range values[1:] {
		if value < result {
			result = value
		}
	}
	return result
}
