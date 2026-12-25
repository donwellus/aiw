package engine

import (
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/donwellus/aiw/internal/config"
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

func writeClaudeMCP(dataDir, engineName string, ec config.EngineConfig) (string, []string, error) {
	servers, err := activeMCPServers(engineName, ec)
	if err != nil {
		return "", nil, err
	}
	if len(servers) == 0 {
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
	path, err := writeMCPFile(dataDir, engineName+"-claude.json", file)
	return path, mcpNames(servers), err
}

func writeOpencodeMCP(dataDir, engineName string, ec config.EngineConfig) (string, error) {
	servers, err := activeMCPServers(engineName, ec)
	if err != nil {
		return "", err
	}
	if len(servers) == 0 {
		return "", nil
	}
	file := opencodeMCPFile{}
	file.MCP.Servers = map[string]opencodeMCPServer{}
	for _, name := range mcpNames(servers) {
		server := servers[name]
		typ, err := server.ResolveType()
		if err != nil {
			return "", fmt.Errorf("engines.%s.mcp.%s.type: %w", engineName, name, err)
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
				return "", fmt.Errorf("engines.%s.mcp.%s.command: servidor local exige command não vazio", engineName, name)
			}
			file.MCP.Servers[name] = opencodeMCPServer{
				Type:        "local",
				Command:     server.Command,
				Cwd:         server.Cwd,
				Environment: server.Environment,
			}
		default:
			return "", fmt.Errorf("engines.%s.mcp.%s.type: type inválido (use remote ou local)", engineName, name)
		}
		file.Permissions = append(file.Permissions, opencodePermission{
			Action:   name + "_*",
			Resource: "*",
			Effect:   "allow",
		})
	}
	return writeMCPFile(dataDir, engineName+"-opencode.json", file)
}

func writeMCPFile(dataDir, name string, value any) (string, error) {
	dir := filepath.Join(dataDir, "mcp")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return "", err
	}
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, append(data, '\n'), 0o600); err != nil {
		return "", fmt.Errorf("gravando config MCP: %w", err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		return "", err
	}
	return path, nil
}
