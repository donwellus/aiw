package engine

import (
	"context"
	"strings"
	"time"
)

type Request struct {
	Stage         string
	Prompt        string
	Workdir       string
	Model         string
	SessionID     string
	Timeout       time.Duration
	Env           []string
	Agent         string
	Profile       string
	MCPAllowlist  []string
	MCPRestricted bool
}

type Usage struct {
	InputTokens  int     `json:"input_tokens"`
	OutputTokens int     `json:"output_tokens"`
	CostUSD      float64 `json:"cost_usd"`
}

func (u Usage) Add(other Usage) Usage {
	return Usage{
		InputTokens:  u.InputTokens + other.InputTokens,
		OutputTokens: u.OutputTokens + other.OutputTokens,
		CostUSD:      u.CostUSD + other.CostUSD,
	}
}

type Result struct {
	Output        string
	SessionID     string
	Usage         Usage
	Model         string
	ModelVariant  string
	Raw           []byte
	Command       string
	Duration      time.Duration
	ExitCode      int
	Stderr        string
	ArtifactPaths []string
}

// SplitModelVariant separa "provider/model#variant" em ("provider/model", "variant").
// Sem "#", devolve (model, "").
func SplitModelVariant(model string) (string, string) {
	trimmed := strings.TrimSpace(model)
	if trimmed == "" {
		return "", ""
	}
	if i := strings.LastIndex(trimmed, "#"); i >= 0 {
		return trimmed[:i], trimmed[i+1:]
	}
	return trimmed, ""
}

type Engine interface {
	Name() string
	Run(ctx context.Context, req Request) (Result, error)
}
