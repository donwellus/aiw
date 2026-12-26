package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"strings"
	"time"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/netcheck"
)

type Claude struct {
	name     string
	cfg      config.EngineConfig
	dataDir  string
	mcpPath  string
	mcpNames []string
}

func NewClaude(name string, cfg config.EngineConfig, dataDir string) (*Claude, error) {
	if cfg.Bin == "" {
		cfg.Bin = "claude"
	}
	if _, err := exec.LookPath(cfg.Bin); err != nil {
		return nil, fmt.Errorf("binário %q do engine %s não encontrado: %w", cfg.Bin, name, err)
	}
	mcpPath, mcpNames, err := writeClaudeMCP(dataDir, name, cfg)
	if err != nil {
		return nil, err
	}
	return &Claude{name: name, cfg: cfg, dataDir: dataDir, mcpPath: mcpPath, mcpNames: mcpNames}, nil
}

func (c *Claude) Name() string {
	return c.name
}

func (c *Claude) Run(ctx context.Context, req Request) (Result, error) {
	start := time.Now()
	cctx := ctx
	if req.Timeout > 0 {
		var cancel context.CancelFunc
		cctx, cancel = context.WithTimeout(ctx, req.Timeout)
		defer cancel()
	}

	mcpPath, mcpNames, err := writeClaudeMCPFiltered(c.dataDir, c.name, c.cfg, req.MCPRestricted, req.MCPAllowlist)
	if err != nil {
		return Result{ExitCode: -1, Stderr: err.Error(), ArtifactPaths: []string{}}, err
	}
	args := c.claudeArgsFor(req, mcpPath, mcpNames)

	cmd := exec.CommandContext(cctx, c.cfg.Bin, args...)
	cmd.Dir = req.Workdir
	cmd.Env = commandEnv(req.Env)
	cmd.Stdin = strings.NewReader(req.Prompt)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	runErr := cmd.Run()
	result := Result{
		Raw:           stdout.Bytes(),
		Command:       displayCommand(c.cfg.Bin, args),
		Duration:      time.Since(start),
		ExitCode:      -1,
		ArtifactPaths: []string{},
	}
	parsed, parseErr := parseClaudeOutput(stdout.Bytes())
	if parseErr == nil {
		result.Output = parsed.Result
		result.SessionID = parsed.SessionID
		result.Usage = Usage{
			InputTokens:              parsed.Usage.InputTokens,
			OutputTokens:             parsed.Usage.OutputTokens,
			CostUSD:                  parsed.TotalCostUSD,
			CacheCreationInputTokens: parsed.Usage.CacheCreationInputTokens,
			CacheReadInputTokens:     parsed.Usage.CacheReadInputTokens,
		}
	} else {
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
		classified := netcheck.ClassifyOutput("engine:"+c.name+"/"+req.Stage, msg, exitCode(runErr), runErr)
		if netcheck.IsNetwork(classified) {
			return result, classified
		}
		return result, fmt.Errorf("claude falhou no estágio %s: %w: %s", req.Stage, runErr, truncate(msg, 2000))
	}
	if parsed != nil && parsed.IsError {
		result.Stderr = firstNonEmptyString(stderr.String(), parsed.Result, result.Output)
		classified := netcheck.ClassifyOutput("engine:"+c.name+"/"+req.Stage, parsed.Result, -1, nil)
		if netcheck.IsNetwork(classified) {
			return result, classified
		}
		return result, fmt.Errorf("claude retornou erro no estágio %s: %s", req.Stage, truncate(parsed.Result, 2000))
	}
	result.ExitCode = 0
	return result, nil
}

func firstNonEmptyString(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return value
		}
	}
	return ""
}

// claudeArgs monta o argv do Claude CLI. O prompt NÃO entra no argv: é enviado
// por stdin em Run. Invariante: --allowedTools é variádico no Claude CLI e por
// isso deve ser SEMPRE o último grupo; novos argumentos entram antes dele.
func (c *Claude) claudeArgs(req Request) []string {
	return c.claudeArgsFor(req, c.mcpPath, c.mcpNames)
}

func (c *Claude) claudeArgsFor(req Request, mcpPath string, mcpNames []string) []string {
	model := req.Model
	if model == "" {
		model = c.cfg.Model
	}
	args := []string{"-p", "--output-format", "json"}
	if c.cfg.PermissionMode != "" {
		args = append(args, "--permission-mode", c.cfg.PermissionMode)
	}
	if model != "" {
		args = append(args, "--model", model)
	}
	if req.SessionID != "" {
		args = append(args, "--session-id", req.SessionID)
	}
	if mcpPath != "" {
		args = append(args, "--mcp-config", mcpPath)
	}
	args = append(args, c.cfg.ExtraArgs...)

	allowed := make([]string, 0, len(c.cfg.AllowedTools)+len(mcpNames))
	allowed = append(allowed, c.cfg.AllowedTools...)
	for _, mcpName := range mcpNames {
		allowed = append(allowed, "mcp__"+mcpName)
	}
	if len(allowed) > 0 {
		args = append(args, "--allowedTools")
		args = append(args, allowed...)
	}
	return args
}

type claudeUsage struct {
	InputTokens              int `json:"input_tokens"`
	OutputTokens             int `json:"output_tokens"`
	CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
	CacheReadInputTokens     int `json:"cache_read_input_tokens"`
}

type claudeResult struct {
	Type         string      `json:"type"`
	Subtype      string      `json:"subtype"`
	IsError      bool        `json:"is_error"`
	Result       string      `json:"result"`
	SessionID    string      `json:"session_id"`
	TotalCostUSD float64     `json:"total_cost_usd"`
	Usage        claudeUsage `json:"usage"`
}

func parseClaudeOutput(raw []byte) (*claudeResult, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, fmt.Errorf("saída vazia")
	}
	var parsed claudeResult
	if err := json.Unmarshal(trimmed, &parsed); err != nil {
		return nil, err
	}
	if parsed.Type == "" && parsed.Result == "" && parsed.SessionID == "" {
		return nil, fmt.Errorf("json sem campos esperados")
	}
	return &parsed, nil
}

func displayCommand(bin string, args []string) string {
	parts := make([]string, 0, len(args)+1)
	parts = append(parts, bin)
	parts = append(parts, args...)
	return strings.Join(parts, " ")
}

func truncate(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max] + "...(truncado)"
}
