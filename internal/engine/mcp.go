package engine

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/jsonfile"
)

type claudeMCPFile struct {
	Servers map[string]claudeMCPServer `json:"mcpServers"`
}

type claudeMCPServer struct {
	Type    string            `json:"type"`
	URL     string            `json:"url,omitempty"`
	Headers map[string]string `json:"headers,omitempty"`
	Command string            `json:"command,omitempty"`
	Args    []string          `json:"args,omitempty"`
	Env     map[string]string `json:"env,omitempty"`
	Cwd     string            `json:"cwd,omitempty"`
}

type opencodeMCPFile struct {
	MCP struct {
		Servers map[string]opencodeMCPServer `json:"servers"`
	} `json:"mcp"`
	Permissions []opencodePermission `json:"permissions,omitempty"`
}

type opencodeMCPServer struct {
	Type        string            `json:"type"`
	URL         string            `json:"url,omitempty"`
	OAuth       *bool             `json:"oauth,omitempty"`
	Codemode    *bool             `json:"codemode,omitempty"`
	Headers     map[string]string `json:"headers,omitempty"`
	Command     []string          `json:"command,omitempty"`
	Cwd         string            `json:"cwd,omitempty"`
	Environment map[string]string `json:"environment,omitempty"`
}

type opencodePermission struct {
	Action   string `json:"action"`
	Resource string `json:"resource"`
	Effect   string `json:"effect"`
}

func activeMCPServers(engineName string, ec config.EngineConfig) (map[string]config.MCPServerConfig, error) {
	servers := map[string]config.MCPServerConfig{}
	names := make([]string, 0, len(ec.MCP))
	for name := range ec.MCP {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		server := ec.MCP[name]
		if server.Enabled != nil && !*server.Enabled {
			continue
		}
		if err := config.ValidateMCPServer(engineName, name, server); err != nil {
			return nil, err
		}
		typ, err := server.ResolveType()
		if err != nil {
			return nil, fmt.Errorf("engines.%s.mcp.%s.type: %w", engineName, name, err)
		}
		if typ == "remote" && !validMCPHeaders(server.Headers) {
			log.Printf("aviso: MCP %q ignorado: header de autenticação vazio", name)
			continue
		}
		servers[name] = server
	}
	return servers, nil
}

func validMCPHeaders(headers map[string]string) bool {
	for key, value := range headers {
		trimmed := strings.TrimSpace(value)
		if strings.EqualFold(trimmed, "Bearer") && strings.Contains(strings.ToLower(key), "authorization") {
			return false
		}
		if trimmed == "" {
			return false
		}
	}
	return true
}

func mcpNames(servers map[string]config.MCPServerConfig) []string {
	names := make([]string, 0, len(servers))
	for name := range servers {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// ActiveMCPNames devolve os nomes ordenados dos servidores MCP ativos
// (habilitados e renderizáveis) do engine. Nunca inclui valores sensíveis.
func ActiveMCPNames(engineName string, ec config.EngineConfig) ([]string, error) {
	servers, err := activeMCPServers(engineName, ec)
	if err != nil {
		return nil, err
	}
	names := mcpNames(servers)
	if names == nil {
		return []string{}, nil
	}
	return names, nil
}

func selectMCPServers(engineName string, ec config.EngineConfig, restricted bool, allow []string) (map[string]config.MCPServerConfig, error) {
	servers, err := activeMCPServers(engineName, ec)
	if err != nil {
		return nil, err
	}
	if !restricted {
		return servers, nil
	}
	allowed := make(map[string]bool, len(allow))
	for _, name := range allow {
		trimmed := strings.TrimSpace(name)
		if trimmed != "" {
			allowed[trimmed] = true
		}
	}
	selected := map[string]config.MCPServerConfig{}
	for name, server := range servers {
		if allowed[name] {
			selected[name] = server
		}
	}
	return selected, nil
}

func shortHashMCPAllowlist(allow []string) string {
	names := make([]string, 0, len(allow))
	seen := map[string]bool{}
	for _, name := range allow {
		trimmed := strings.TrimSpace(name)
		if trimmed == "" || seen[trimmed] {
			continue
		}
		seen[trimmed] = true
		names = append(names, trimmed)
	}
	sort.Strings(names)
	h := sha256.New()
	for _, name := range names {
		_, _ = h.Write([]byte(name))
		_, _ = h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

func writeClaudeMCP(dataDir, engineName string, ec config.EngineConfig) (string, []string, error) {
	return writeClaudeMCPFiltered(dataDir, engineName, ec, false, nil)
}

func writeClaudeMCPFiltered(dataDir, engineName string, ec config.EngineConfig, restricted bool, allow []string) (string, []string, error) {
	servers, err := selectMCPServers(engineName, ec, restricted, allow)
	if err != nil {
		return "", nil, err
	}
	if !restricted && len(servers) == 0 {
		return "", nil, nil
	}
	file := claudeMCPFile{Servers: map[string]claudeMCPServer{}}
	for _, name := range mcpNames(servers) {
		server := servers[name]
		typ, err := server.ResolveType()
		if err != nil {
			return "", nil, fmt.Errorf("engines.%s.mcp.%s.type: %w", engineName, name, err)
		}
		switch typ {
		case "remote":
			file.Servers[name] = claudeMCPServer{
				Type:    "http",
				URL:     server.URL,
				Headers: server.Headers,
			}
		case "local":
			if len(server.Command) == 0 || strings.TrimSpace(server.Command[0]) == "" {
				return "", nil, fmt.Errorf("engines.%s.mcp.%s.command: servidor local exige command não vazio", engineName, name)
			}
			var args []string
			if len(server.Command) > 1 {
				args = server.Command[1:]
			}
			file.Servers[name] = claudeMCPServer{
				Type:    "stdio",
				Command: server.Command[0],
				Args:    args,
				Env:     server.Environment,
				Cwd:     server.Cwd,
			}
		default:
			return "", nil, fmt.Errorf("engines.%s.mcp.%s.type: type inválido (use remote ou local)", engineName, name)
		}
	}
	name := engineName + "-claude.json"
	if restricted {
		name = engineName + "-claude-" + shortHashMCPAllowlist(allow) + ".json"
	}
	path, err := writeMCPFile(dataDir, name, file)
	return path, mcpNames(servers), err
}

func writeOpencodeMCP(dataDir, engineName string, ec config.EngineConfig) (string, error) {
	path, _, err := writeOpencodeMCPFiltered(dataDir, engineName, ec, false, nil)
	return path, err
}

func writeOpencodeMCPFiltered(dataDir, engineName string, ec config.EngineConfig, restricted bool, allow []string) (string, []string, error) {
	servers, err := selectMCPServers(engineName, ec, restricted, allow)
	if err != nil {
		return "", nil, err
	}
	if !restricted && len(servers) == 0 {
		return "", nil, nil
	}
	file := opencodeMCPFile{}
	file.MCP.Servers = map[string]opencodeMCPServer{}
	for _, name := range mcpNames(servers) {
		server := servers[name]
		typ, err := server.ResolveType()
		if err != nil {
			return "", nil, fmt.Errorf("engines.%s.mcp.%s.type: %w", engineName, name, err)
		}
		switch typ {
		case "remote":
			oauth := false
			codemode := false
			file.MCP.Servers[name] = opencodeMCPServer{
				Type:     "remote",
				URL:      server.URL,
				OAuth:    &oauth,
				Codemode: &codemode,
				Headers:  server.Headers,
			}
		case "local":
			if len(server.Command) == 0 || strings.TrimSpace(server.Command[0]) == "" {
				return "", nil, fmt.Errorf("engines.%s.mcp.%s.command: servidor local exige command não vazio", engineName, name)
			}
			file.MCP.Servers[name] = opencodeMCPServer{
				Type:        "local",
				Command:     server.Command,
				Cwd:         server.Cwd,
				Environment: server.Environment,
			}
		default:
			return "", nil, fmt.Errorf("engines.%s.mcp.%s.type: type inválido (use remote ou local)", engineName, name)
		}
		file.Permissions = append(file.Permissions, opencodePermission{
			Action:   name + "_*",
			Resource: "*",
			Effect:   "allow",
		})
	}
	fileName := engineName + "-opencode.json"
	if restricted {
		fileName = engineName + "-opencode-" + shortHashMCPAllowlist(allow) + ".json"
	}
	path, err := writeMCPFile(dataDir, fileName, file)
	return path, mcpNames(servers), err
}

func writeMCPFile(dataDir, name string, value any) (string, error) {
	dir := filepath.Join(dataDir, "mcp")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return "", err
	}
	data, err := jsonfile.MarshalIndent(value, "", "  ")
	if err != nil {
		return "", err
	}
	tmp, err := os.CreateTemp(dir, ".mcp-*.tmp")
	if err != nil {
		return "", fmt.Errorf("gravando config MCP: %w", err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return "", fmt.Errorf("gravando config MCP: %w", err)
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return "", fmt.Errorf("gravando config MCP: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return "", fmt.Errorf("gravando config MCP: %w", err)
	}
	path := filepath.Join(dir, name)
	if err := os.Rename(tmpName, path); err != nil {
		return "", fmt.Errorf("gravando config MCP: %w", err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		return "", err
	}
	return path, nil
}
