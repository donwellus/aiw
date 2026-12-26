package diagnose

const (
	DefaultTail = 20

	MaxArtifactReadBytes       = 65536
	MaxArtifactPreviewBytes    = 4096
	MaxPreviewLineBytes        = 512
	MaxEngineDetailTextBytes   = 4096
	MaxRawOutputBytes          = 32768
	MaxEngineDetailsTotalBytes = 16384
	MaxEngineDetailItems       = 20
	MaxArtifacts               = 50
	MaxRawRecords              = 20
	MaxPreviewLines            = 12
)

type Options struct {
	Stage         string
	Tail          int
	EngineDetails bool
	Raw           bool
}

type Report struct {
	Summary       Summary           `json:"summary"`
	Stages        []StageDiagnostic `json:"stages"`
	Events        []Event           `json:"events"`
	Tail          int               `json:"tail"`
	Artifacts     []Artifact        `json:"artifacts"`
	CI            []CIEntry         `json:"ci"`
	Warnings      []string          `json:"warnings"`
	EngineDetails *[]EngineDetails  `json:"engine_details,omitempty"`
	Raw           *[]RawRecord      `json:"raw,omitempty"`
}

type Summary struct {
	RunID       string            `json:"run_id"`
	Task        TaskSummary       `json:"task"`
	Status      string            `json:"status"`
	Stage       string            `json:"stage"`
	Gates       map[string]string `json:"gates"`
	Delivery    *DeliverySummary  `json:"delivery"`
	PRURL       string            `json:"pr_url"`
	Error       string            `json:"error"`
	NextStep    NextStep          `json:"next_step"`
	Usage       UsageSummary      `json:"usage"`
	StageFilter string            `json:"stage_filter,omitempty"`
}

type TaskSummary struct {
	ID     string `json:"id"`
	Title  string `json:"title"`
	Source string `json:"source"`
}

type DeliverySummary struct {
	Provider   string `json:"provider"`
	Kind       string `json:"kind"`
	Status     string `json:"status"`
	URL        string `json:"url"`
	ExternalID string `json:"external_id"`
}

type NextStep struct {
	Action string `json:"action"`
	Reason string `json:"reason"`
}

type UsageSummary struct {
	CostUSD                  float64 `json:"cost_usd"`
	InputTokens              int     `json:"input_tokens"`
	OutputTokens             int     `json:"output_tokens"`
	CacheCreationInputTokens int     `json:"cache_creation_input_tokens,omitempty"`
	CacheReadInputTokens     int     `json:"cache_read_input_tokens,omitempty"`
	ReasoningTokens          int     `json:"reasoning_tokens,omitempty"`
	// PromptBytes/PromptTokensEstimate somam o prompt inicial das chamadas de
	// engine (não incluem o contexto acumulado de ferramentas/rodadas).
	PromptBytes          int `json:"prompt_bytes,omitempty"`
	PromptTokensEstimate int `json:"prompt_tokens_estimate,omitempty"`
	// Inline* somam os blocos colados inline no prompt (evento prompt.selected).
	InlineDiffBytes     int `json:"inline_diff_bytes,omitempty"`
	InlineTestLogBytes  int `json:"inline_test_log_bytes,omitempty"`
	InlineCILogBytes    int `json:"inline_ci_log_bytes,omitempty"`
	InlineFeedbackBytes int `json:"inline_feedback_bytes,omitempty"`
}

type StageDiagnostic struct {
	Name                     string  `json:"name"`
	Status                   string  `json:"status"`
	DurationMS               int64   `json:"duration_ms"`
	Engine                   string  `json:"engine"`
	Model                    string  `json:"model"`
	InputTokens              int     `json:"input_tokens"`
	OutputTokens             int     `json:"output_tokens"`
	CacheCreationInputTokens int     `json:"cache_creation_input_tokens,omitempty"`
	CacheReadInputTokens     int     `json:"cache_read_input_tokens,omitempty"`
	ReasoningTokens          int     `json:"reasoning_tokens,omitempty"`
	PromptBytes              int     `json:"prompt_bytes,omitempty"`
	PromptTokensEstimate     int     `json:"prompt_tokens_estimate,omitempty"`
	CostUSD                  float64 `json:"cost_usd"`
	Error                    string  `json:"error"`
}

type Event map[string]any

type Artifact struct {
	Name          string   `json:"name"`
	Path          string   `json:"path"`
	Preview       []string `json:"preview"`
	Blocking      []string `json:"blocking"`
	Truncated     bool     `json:"truncated"`
	OriginalBytes int64    `json:"original_bytes"`
}

type CIEntry struct {
	Check         string `json:"check"`
	Provider      string `json:"provider"`
	ProviderRunID string `json:"provider_run_id"`
	ProviderJobID string `json:"provider_job_id"`
	Conclusion    string `json:"conclusion"`
	URL           string `json:"url"`
	LogPath       string `json:"log_path"`
	LogAvailable  bool   `json:"log_available"`
	Truncated     bool   `json:"truncated"`
	OriginalBytes int    `json:"original_bytes"`
	LastError     string `json:"last_error"`
	CapturedAt    string `json:"captured_at,omitempty"`
}

type EngineDetails struct {
	Engine    string             `json:"engine"`
	Driver    string             `json:"driver"`
	Available bool               `json:"available"`
	Source    string             `json:"source"`
	Warnings  []string           `json:"warnings"`
	Items     []EngineDetailItem `json:"items"`
}

type EngineDetailItem struct {
	Stage         string   `json:"stage"`
	Step          string   `json:"step"`
	SessionID     string   `json:"session_id"`
	Source        string   `json:"source"`
	Kind          string   `json:"kind"`
	Summary       string   `json:"summary"`
	Excerpt       string   `json:"excerpt"`
	ExitCode      int      `json:"exit_code"`
	ArtifactPaths []string `json:"artifact_paths"`
}

type RawRecord struct {
	Stage            string   `json:"stage"`
	Step             string   `json:"step"`
	Engine           string   `json:"engine"`
	Command          string   `json:"command"`
	ExitCode         int      `json:"exit_code"`
	Stderr           string   `json:"stderr"`
	Raw              string   `json:"raw"`
	RawTruncated     bool     `json:"raw_truncated"`
	RawOriginalBytes int      `json:"raw_original_bytes"`
	ArtifactPaths    []string `json:"artifact_paths"`
}
