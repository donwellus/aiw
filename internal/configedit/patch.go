package configedit

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/donwellus/aiw/internal/config"
)

// ParsePatchJSON decodifica um patch JSON no formato {"set": {...}}.
func ParsePatchJSON(data []byte) (Patch, error) {
	var patch Patch
	if err := json.Unmarshal(data, &patch); err != nil {
		return Patch{}, fmt.Errorf("patch inválido: %w", err)
	}
	if len(patch.Set) == 0 {
		return Patch{}, fmt.Errorf("patch vazio: informe set")
	}
	return patch, nil
}

// ParseSetArg converte um argumento --set chave=valor em path e valor canônico.
func ParseSetArg(cfg *config.Config, raw string) (string, any, error) {
	index := strings.Index(raw, "=")
	if index <= 0 {
		return "", nil, fmt.Errorf("--set inválido %q (use chave=valor)", raw)
	}
	path := strings.TrimSpace(raw[:index])
	text := raw[index+1:]
	spec, err := resolveField(cfg, path)
	if err != nil {
		return "", nil, err
	}
	var value any = text
	switch spec.kind {
	case kindStringList, kindLoginList, kindStageMCPList:
		var list []string
		if err := json.Unmarshal([]byte(text), &list); err == nil {
			if list == nil {
				list = []string{}
			}
			value = list
		} else if err := yaml.Unmarshal([]byte(text), &list); err != nil {
			return "", nil, fmt.Errorf("%s: esperado lista de textos", path)
		} else {
			if list == nil {
				list = []string{}
			}
			value = list
		}
	case kindDuration:
		if d, err := time.ParseDuration(strings.TrimSpace(text)); err == nil {
			value = d
		} else if n, err := strconv.ParseInt(strings.TrimSpace(text), 10, 64); err == nil {
			value = n
		} else {
			return "", nil, fmt.Errorf("%s: duração inválida %q", path, text)
		}
	case kindReviewers:
		trimmed := strings.TrimSpace(text)
		if strings.EqualFold(trimmed, config.ReviewersModeAuto) {
			value = config.ReviewersModeAuto
			break
		}
		var list []string
		if err := json.Unmarshal([]byte(text), &list); err == nil {
			value = list
		} else if err := yaml.Unmarshal([]byte(text), &list); err != nil {
			return "", nil, fmt.Errorf("%s: use auto ou lista de logins", path)
		} else {
			value = list
		}
	case kindStringMap:
		var mapping map[string]string
		if err := json.Unmarshal([]byte(text), &mapping); err == nil {
			value = mapping
		} else if err := yaml.Unmarshal([]byte(text), &mapping); err != nil {
			return "", nil, fmt.Errorf("%s: esperado mapa login→comando", path)
		} else {
			value = mapping
		}
	}
	normalized, err := normalizeValue(spec, value)
	if err != nil {
		return "", nil, err
	}
	return spec.path, normalized, nil
}

func canonicalToNode(spec fieldSpec, value any) (*yaml.Node, error) {
	switch spec.kind {
	case kindBool:
		b, ok := value.(bool)
		if !ok {
			return nil, fmt.Errorf("%s: esperado booleano", spec.path)
		}
		return scalarNode("!!bool", strconv.FormatBool(b)), nil
	case kindInt:
		n, err := toInt64(value)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", spec.path, err)
		}
		return scalarNode("!!int", strconv.FormatInt(n, 10)), nil
	case kindNumber:
		f, err := toFloat64(value)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", spec.path, err)
		}
		return scalarNode("!!float", strconv.FormatFloat(f, 'g', -1, 64)), nil
	case kindString, kindStageAgent:
		s, ok := value.(string)
		if !ok {
			return nil, fmt.Errorf("%s: esperado texto", spec.path)
		}
		return scalarNode("!!str", s), nil
	case kindDuration:
		n, err := toInt64(value)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", spec.path, err)
		}
		return scalarNode("!!str", time.Duration(n).String()), nil
	case kindStringList, kindLoginList, kindStageMCPList:
		list, err := toStringList(value)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", spec.path, err)
		}
		node := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
		for _, item := range list {
			node.Content = append(node.Content, scalarNode("!!str", item))
		}
		return node, nil
	case kindGate:
		if b, ok := value.(bool); ok {
			return scalarNode("!!bool", strconv.FormatBool(b)), nil
		}
		s, ok := value.(string)
		if !ok {
			return nil, fmt.Errorf("%s: gate inválido", spec.path)
		}
		return scalarNode("!!str", s), nil
	case kindReviewers:
		switch v := value.(type) {
		case string:
			if !strings.EqualFold(strings.TrimSpace(v), config.ReviewersModeAuto) {
				return nil, fmt.Errorf("%s: use auto ou lista de logins", spec.path)
			}
			return scalarNode("!!str", config.ReviewersModeAuto), nil
		case []string:
			return reviewersSequenceNode(v), nil
		case []any:
			logins := make([]string, 0, len(v))
			for _, item := range v {
				login, ok := item.(string)
				if !ok {
					return nil, fmt.Errorf("%s: esperado lista de logins", spec.path)
				}
				logins = append(logins, login)
			}
			return reviewersSequenceNode(logins), nil
		default:
			return nil, fmt.Errorf("%s: esperado auto ou lista de logins", spec.path)
		}
	case kindStringMap:
		mapping, err := toStringMap(value)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", spec.path, err)
		}
		return stringMapNode(mapping), nil
	}
	return nil, fmt.Errorf("%s: tipo desconhecido", spec.path)
}

func scalarNode(tag, value string) *yaml.Node {
	return &yaml.Node{Kind: yaml.ScalarNode, Tag: tag, Value: value}
}

func reviewersSequenceNode(logins []string) *yaml.Node {
	node := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
	for _, login := range logins {
		node.Content = append(node.Content, scalarNode("!!str", login))
	}
	return node
}

func toStringMap(value any) (map[string]string, error) {
	switch v := value.(type) {
	case map[string]string:
		return v, nil
	case map[string]any:
		out := make(map[string]string, len(v))
		for key, item := range v {
			text, ok := item.(string)
			if !ok {
				return nil, fmt.Errorf("esperado mapa login→comando")
			}
			out[key] = text
		}
		return out, nil
	default:
		return nil, fmt.Errorf("esperado mapa login→comando")
	}
}

func stringMapNode(mapping map[string]string) *yaml.Node {
	keys := make([]string, 0, len(mapping))
	for key := range mapping {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	node := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	for _, key := range keys {
		node.Content = append(node.Content,
			scalarNode("!!str", key),
			scalarNode("!!str", mapping[key]),
		)
	}
	return node
}

func applyPatchToRaw(rawBytes []byte, cfg *config.Config, patch Patch) ([]byte, error) {
	var doc yaml.Node
	if len(bytes.TrimSpace(rawBytes)) == 0 {
		doc.Kind = yaml.DocumentNode
		doc.Content = []*yaml.Node{{Kind: yaml.MappingNode, Tag: "!!map"}}
	} else if err := yaml.Unmarshal(rawBytes, &doc); err != nil {
		return nil, fmt.Errorf("config inválida: %w", err)
	}
	if doc.Kind == 0 {
		doc.Kind = yaml.DocumentNode
		doc.Content = []*yaml.Node{{Kind: yaml.MappingNode, Tag: "!!map"}}
	}
	root := &doc
	if doc.Kind == yaml.DocumentNode {
		if len(doc.Content) == 0 {
			doc.Content = []*yaml.Node{{Kind: yaml.MappingNode, Tag: "!!map"}}
		}
		root = doc.Content[0]
	}
	if root.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("config raiz não é um mapa YAML")
	}

	paths := make([]string, 0, len(patch.Set))
	for path := range patch.Set {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	for _, path := range paths {
		spec, err := resolveField(cfg, path)
		if err != nil {
			return nil, err
		}
		node, err := canonicalToNode(spec, patch.Set[path])
		if err != nil {
			return nil, err
		}
		setPath(root, strings.Split(path, "."), node)
	}

	var buf bytes.Buffer
	encoder := yaml.NewEncoder(&buf)
	encoder.SetIndent(2)
	if err := encoder.Encode(&doc); err != nil {
		return nil, err
	}
	if err := encoder.Close(); err != nil {
		return nil, err
	}
	newBytes := buf.Bytes()
	if _, err := config.ParseBytes(cfg.Root, newBytes); err != nil {
		return nil, err
	}
	return newBytes, nil
}

func setPath(mapping *yaml.Node, path []string, value *yaml.Node) {
	key := path[0]
	for i := 0; i+1 < len(mapping.Content); i += 2 {
		if mapping.Content[i].Value != key {
			continue
		}
		existing := mapping.Content[i+1]
		if len(path) == 1 {
			replaceNode(existing, value)
			return
		}
		if existing.Kind != yaml.MappingNode {
			existing.Kind = yaml.MappingNode
			existing.Tag = "!!map"
			existing.Value = ""
			existing.Style = 0
			existing.Content = nil
		}
		setPath(existing, path[1:], value)
		return
	}
	if len(path) == 1 {
		mapping.Content = append(mapping.Content,
			scalarNode("!!str", key),
			value,
		)
		return
	}
	child := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	mapping.Content = append(mapping.Content, scalarNode("!!str", key), child)
	setPath(child, path[1:], value)
}

func replaceNode(dst, src *yaml.Node) {
	head, line, foot := dst.HeadComment, dst.LineComment, dst.FootComment
	style := dst.Style
	*dst = *src
	dst.HeadComment, dst.LineComment, dst.FootComment = head, line, foot
	if dst.Kind == yaml.ScalarNode && style != 0 && style&yaml.TaggedStyle == 0 {
		dst.Style = style
	}
}
