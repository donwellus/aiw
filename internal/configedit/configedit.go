package configedit

import "time"

const (
	// RedactedMarker substitui valores sensíveis em Get.
	RedactedMarker = "<redacted>"
	// PreviewTTL é o tempo de vida de um preview persistido.
	PreviewTTL = 30 * time.Minute

	previewPrefix = "cp-"

	// OriginCLI marca alterações aplicadas pela CLI.
	OriginCLI = "cli"
	// OriginCoordinator marca alterações aplicadas pelo coordinator via MCP.
	OriginCoordinator = "coordinator"
)

// Patch descreve um conjunto de campos a alterar no config.
type Patch struct {
	Set map[string]any `json:"set"`
}

// ActiveRun identifica uma run não terminal afetada por um restart.
type ActiveRun struct {
	RunID  string `json:"run_id"`
	Source string `json:"source,omitempty"`
	TaskID string `json:"task_id,omitempty"`
	Status string `json:"status"`
}

// Preview é o resultado de BuildPreview, persistido antes do apply.
type Preview struct {
	PreviewID        string      `json:"preview_id"`
	ConfigPath       string      `json:"config_path"`
	Root             string      `json:"root"`
	BaseHash         string      `json:"base_hash"`
	NewHash          string      `json:"new_hash"`
	Patch            Patch       `json:"patch"`
	Diff             string      `json:"diff"`
	RestartRequired  bool        `json:"restart_required"`
	DaemonActive     bool        `json:"daemon_active"`
	DaemonConfigHash string      `json:"daemon_config_hash,omitempty"`
	ActiveRuns       []ActiveRun `json:"active_runs"`
	Warnings         []string    `json:"warnings,omitempty"`
	CreatedAt        time.Time   `json:"created_at"`
	ExpiresAt        time.Time   `json:"expires_at"`
}

// ApplyOptions controla a aplicação de um preview.
type ApplyOptions struct {
	PreviewID string
	Confirm   bool
	Reason    string
	Origin    string
}

// ApplyResult descreve o resultado de um apply bem-sucedido.
type ApplyResult struct {
	Applied         bool        `json:"applied"`
	PreviewID       string      `json:"preview_id"`
	ConfigPath      string      `json:"config_path"`
	BaseHash        string      `json:"base_hash"`
	NewHash         string      `json:"new_hash"`
	BackupPath      string      `json:"backup_path,omitempty"`
	AuditPath       string      `json:"audit_path,omitempty"`
	RestartRequired bool        `json:"restart_required"`
	ActiveRuns      []ActiveRun `json:"active_runs,omitempty"`
	Message         string      `json:"message,omitempty"`
}

// Info descreve o config atual redigido.
type Info struct {
	Config           any      `json:"config"`
	Path             string   `json:"path"`
	Root             string   `json:"root"`
	Hash             string   `json:"hash"`
	DaemonActive     bool     `json:"daemon_active"`
	DaemonConfigHash string   `json:"daemon_config_hash,omitempty"`
	RestartRequired  bool     `json:"restart_required"`
	Warnings         []string `json:"warnings,omitempty"`
}

type auditRecord struct {
	Origin     string      `json:"origin"`
	Reason     string      `json:"reason"`
	Patch      Patch       `json:"patch"`
	BaseHash   string      `json:"base_hash"`
	NewHash    string      `json:"new_hash"`
	ConfigPath string      `json:"config_path"`
	ActiveRuns []ActiveRun `json:"active_runs,omitempty"`
	Applied    bool        `json:"applied"`
	Error      string      `json:"error,omitempty"`
	CreatedAt  time.Time   `json:"created_at"`
	FinishedAt time.Time   `json:"finished_at"`
}

type fieldKind int

const (
	kindBool fieldKind = iota
	kindInt
	kindNumber
	kindString
	kindDuration
	kindStringList
	kindGate
	kindReviewers
	kindLoginList
	kindStringMap
	kindStageAgent
	kindStageMCPList
)

type fieldSpec struct {
	path string
	kind fieldKind
}

// appendUniqueWarnings acrescenta avisos não vazios preservando a ordem da
// primeira ocorrência e descartando duplicatas exatas.
func appendUniqueWarnings(base []string, extra ...string) []string {
	seen := make(map[string]bool, len(base)+len(extra))
	result := make([]string, 0, len(base)+len(extra))
	for _, warning := range append(append([]string(nil), base...), extra...) {
		if warning == "" || seen[warning] {
			continue
		}
		seen[warning] = true
		result = append(result, warning)
	}
	return result
}
