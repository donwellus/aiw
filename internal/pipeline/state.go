package pipeline

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/engine"
	"github.com/donwellus/aiw/internal/jsonfile"
	"github.com/donwellus/aiw/internal/source"
)

type StageState struct {
	Name           string    `json:"name"`
	Status         string    `json:"status"`
	Engine         string    `json:"engine,omitempty"`
	Model          string    `json:"model,omitempty"`
	Agent          string    `json:"agent,omitempty"`
	Profile        string    `json:"profile,omitempty"`
	MCP            []string  `json:"mcp,omitempty"`
	MCPRestricted  bool      `json:"mcp_restricted,omitempty"`
	MCPUnavailable []string  `json:"mcp_unavailable,omitempty"`
	Error          string    `json:"error,omitempty"`
	CostUSD        float64   `json:"cost_usd,omitempty"`
	Rounds         int       `json:"rounds,omitempty"`
	StartedAt      time.Time `json:"started_at,omitempty"`
	EndedAt        time.Time `json:"ended_at,omitempty"`
}

// ExternalReviewDecision registra a decisão humana por item de feedback
// externo. O snapshot do feedback fica em Feedback para que a retomada não
// dependa de um arquivo separado de pendências.
type ExternalReviewDecision struct {
	ItemID           string                      `json:"item_id"`
	Action           string                      `json:"action"`
	Reason           string                      `json:"reason"`
	DecidedBy        string                      `json:"decided_by"`
	DecidedAt        time.Time                   `json:"decided_at"`
	PreviewID        string                      `json:"preview_id"`
	AmendmentID      string                      `json:"amendment_id,omitempty"`
	Status           string                      `json:"status"`
	ReplyPublishedAt time.Time                   `json:"reply_published_at,omitempty"`
	FixedSHA         string                      `json:"fixed_sha,omitempty"`
	Feedback         *source.PullRequestFeedback `json:"feedback,omitempty"`
}

// ExternalReviewAmendment resume uma emenda aplicada de spec/plan.
type ExternalReviewAmendment struct {
	AmendmentID    string    `json:"amendment_id"`
	PreviewID      string    `json:"preview_id"`
	AppliedAt      time.Time `json:"applied_at"`
	DecidedBy      string    `json:"decided_by"`
	ItemIDs        []string  `json:"item_ids,omitempty"`
	Scope          string    `json:"scope"`
	ScopeReason    string    `json:"scope_reason,omitempty"`
	SpecBeforeHash string    `json:"spec_before_hash"`
	SpecAfterHash  string    `json:"spec_after_hash"`
	PlanBeforeHash string    `json:"plan_before_hash"`
	PlanAfterHash  string    `json:"plan_after_hash"`
	HistoryPath    string    `json:"history_path"`
}

// ExternalReviewDecisionResume é o estado persistido da retomada condicional
// após uma decisão humana com ACCEPT.
type ExternalReviewDecisionResume struct {
	AmendmentID          string            `json:"amendment_id"`
	AcceptedItemIDs      []string          `json:"accepted_item_ids,omitempty"`
	Phase                string            `json:"phase"`
	ProportionalAttempts int               `json:"proportional_attempts,omitempty"`
	CorrectionAttempts   int               `json:"correction_attempts,omitempty"`
	LastError            string            `json:"last_error,omitempty"`
	LastVerdict          string            `json:"last_verdict,omitempty"`
	ArtifactPath         string            `json:"artifact_path,omitempty"`
	StartedAt            time.Time         `json:"started_at,omitempty"`
	BaselineHead         string            `json:"baseline_head"`
	CommitSubject        string            `json:"commit_subject,omitempty"`
	ItemReplyTexts       map[string]string `json:"item_reply_texts,omitempty"`
}

type ExternalReviewState struct {
	Processed      []string  `json:"processed,omitempty"`
	Rounds         int       `json:"rounds,omitempty"`
	LastDecision   string    `json:"last_decision,omitempty"`
	LastFeedbackAt time.Time `json:"last_feedback_at,omitempty"`
	ConflictPath   string    `json:"conflict_path,omitempty"`

	// AnalysisSeq numera toda análise do corretor externo (normal ou triagem)
	// nos artefatos external-review(-feedback)-round-N.md e no ExternalRound.
	// Rounds continua contando somente rodadas de correção (max_fix_rounds).
	AnalysisSeq int `json:"analysis_seq,omitempty"`

	// NoProgress conta, por ID de feedback, análises NO_ACTION sem desfecho
	// reconhecido para aquele item. O teto efetivo é max_fix_rounds.
	NoProgress map[string]int `json:"no_progress,omitempty"`

	// PendingDecision lista os itens de feedback que aguardam decisão humana
	// (CONFLICT/NEEDS_CLARIFICATION, limite de rodadas, rodada seguinte sem
	// desfecho ou itens retidos pelo teto de NoProgress). Enquanto só houver
	// itens daqui na fila, a passagem periódica não os reanalisa e a entrega
	// fica pendente. O que já foi tratado continua definido por Processed.
	PendingDecision []string `json:"pending_decision,omitempty"`
	// PendingDecisionReasons registra, por ID em PendingDecision, por que o item
	// está retido: "limit" (limite de rodadas ou freio NoProgress) ou "decision"
	// (CONFLICT/NEEDS_CLARIFICATION). Ausente em runs antigas; nesse caso o motivo
	// é inferido de forma conservadora.
	PendingDecisionReasons map[string]string `json:"pending_decision_reasons,omitempty"`
	// Decisões humanas por item, emendas aplicadas e estado da retomada
	// condicional. Campos aditivos e omitempty mantêm runs antigas compatíveis.
	Decisions      []ExternalReviewDecision      `json:"decisions,omitempty"`
	Amendments     []ExternalReviewAmendment     `json:"amendments,omitempty"`
	DecisionResume *ExternalReviewDecisionResume `json:"decision_resume,omitempty"`

	// PendingRetry libera uma passagem com saldo após orientação humana, mesmo
	// que todos os itens já estejam em pending_decision. É limpo ao iniciar a
	// análise (restaurado pelo rollback de pausa via keepState).
	PendingRetry bool `json:"pending_retry,omitempty"`
}

type CILogState struct {
	Check         string    `json:"check"`
	Provider      string    `json:"provider"`
	ProviderRunID string    `json:"provider_run_id,omitempty"`
	ProviderJobID string    `json:"provider_job_id,omitempty"`
	URL           string    `json:"url,omitempty"`
	Conclusion    string    `json:"conclusion,omitempty"`
	Path          string    `json:"path,omitempty"`
	Truncated     bool      `json:"truncated,omitempty"`
	OriginalBytes int       `json:"original_bytes,omitempty"`
	LastError     string    `json:"last_error,omitempty"`
	CapturedAt    time.Time `json:"captured_at,omitempty"`
}

// CILogWaitState registra a indisponibilidade transitória consecutiva do log
// de um check falho (chave = nome do check em CIFixState.CILogWaits). É o
// estado que dá backoff e limite finito ao loop de remediação sem novo knob de
// configuração; zera no sucesso, na mudança de alvo (URL do check/head) e em
// retomada humana.
type CILogWaitState struct {
	Check          string    `json:"check,omitempty"`
	URL            string    `json:"url,omitempty"`
	Head           string    `json:"head,omitempty"`
	ProviderRunID  string    `json:"provider_run_id,omitempty"`
	ProviderJobID  string    `json:"provider_job_id,omitempty"`
	Attempts       int       `json:"attempts,omitempty"`
	FirstAttemptAt time.Time `json:"first_attempt_at,omitempty"`
	NextAttemptAt  time.Time `json:"next_attempt_at,omitempty"`
	LastError      string    `json:"last_error,omitempty"`
	Paused         bool      `json:"paused,omitempty"`
	PauseReason    string    `json:"pause_reason,omitempty"`
	UpdatedAt      time.Time `json:"updated_at,omitempty"`
}

type CIFixState struct {
	Rounds          int                       `json:"rounds,omitempty"`
	LastCheck       string                    `json:"last_check,omitempty"`
	LastHead        string                    `json:"last_head,omitempty"`
	LastHeadSource  string                    `json:"last_head_source,omitempty"`
	LastDecision    string                    `json:"last_decision,omitempty"`
	LastError       string                    `json:"last_error,omitempty"`
	BlockersPath    string                    `json:"blockers_path,omitempty"`
	Provider        string                    `json:"provider,omitempty"`
	LastRunID       string                    `json:"last_run_id,omitempty"`
	LastJobID       string                    `json:"last_job_id,omitempty"`
	LastRefreshSHA  string                    `json:"last_refresh_sha,omitempty"`
	LastRefreshAt   time.Time                 `json:"last_refresh_at,omitempty"`
	LastRefreshKind string                    `json:"last_refresh_kind,omitempty"`
	LastRerunSHA    string                    `json:"last_rerun_sha,omitempty"`
	LastRerunAt     time.Time                 `json:"last_rerun_at,omitempty"`
	LastRerunRunID  string                    `json:"last_rerun_run_id,omitempty"`
	CILogs          map[string]CILogState     `json:"ci_logs,omitempty"`
	CILogWaits      map[string]CILogWaitState `json:"ci_log_waits,omitempty"`
	UpdatedAt       time.Time                 `json:"updated_at,omitempty"`
}

// PRJSONRetryState marca que a regeneração única do `.aiw-run/pr.json` já foi
// consumida nesta run. Fica no run.json para que polls/retomadas não repitam a
// chamada ao engine.
type PRJSONRetryState struct {
	Attempted bool `json:"attempted,omitempty"`
}

type ExternalSyncCommit struct {
	SHA     string   `json:"sha"`
	Author  string   `json:"author,omitempty"`
	Email   string   `json:"email,omitempty"`
	Login   string   `json:"login,omitempty"`
	Subject string   `json:"subject,omitempty"`
	Files   []string `json:"files,omitempty"`
	Base    bool     `json:"base,omitempty"`
}

type ExternalSyncState struct {
	Status           string               `json:"status,omitempty"`
	Strategy         string               `json:"strategy,omitempty"`
	OldHead          string               `json:"old_head,omitempty"`
	NewHead          string               `json:"new_head,omitempty"`
	RemoteHead       string               `json:"remote_head,omitempty"`
	ReasonCode       string               `json:"reason_code,omitempty"`
	Reason           string               `json:"reason,omitempty"`
	Decision         string               `json:"decision,omitempty"`
	AnalysisMode     string               `json:"analysis_mode,omitempty"`
	Summary          string               `json:"summary,omitempty"`
	Commits          []ExternalSyncCommit `json:"commits,omitempty"`
	Artifact         string               `json:"artifact,omitempty"`
	Attempts         int                  `json:"attempts,omitempty"`
	Files            []string             `json:"files,omitempty"`
	ConflictFiles    []string             `json:"conflict_files,omitempty"`
	TestsInvalidated bool                 `json:"tests_invalidated,omitempty"`
	UpdatedAt        time.Time            `json:"updated_at,omitempty"`
}

type ConflictState struct {
	Attempts         int       `json:"attempts,omitempty"`
	LifetimeAttempts int       `json:"lifetime_attempts,omitempty"`
	BaseRef          string    `json:"base_ref,omitempty"`
	BaseCommit       string    `json:"base_commit,omitempty"`
	BaseMergeSHA     string    `json:"base_merge_sha,omitempty"`
	Files            []string  `json:"files,omitempty"`
	Status           string    `json:"status,omitempty"`
	LastError        string    `json:"last_error,omitempty"`
	ResolvedAt       time.Time `json:"resolved_at,omitempty"`
	ConflictPath     string    `json:"conflict_path,omitempty"`

	// RoundSeq numera sequencialmente os artefatos conflict-round-N.md e o
	// ConflictRound do prompt. Attempts é a contagem do ciclo atual (pode ser
	// zerada por reset); LifetimeAttempts é o acumulado usado pelo saldo guiado.
	RoundSeq int `json:"round_seq,omitempty"`

	// CycleBaseCommit é o SHA da base integrada no ciclo de conflito atual,
	// registrado apenas quando MergeNoCommit retorna conflitos (limpo no início
	// de cada ciclo), e usado para detectar commit externo que já contém a base
	// conflitante.
	CycleBaseCommit string `json:"cycle_base_commit,omitempty"`
	// LastResetHead/LastResetBase formam o último par (head, base) que sofreu
	// reset, garantindo idempotência (não reemite nem rezerá o mesmo par).
	LastResetHead string `json:"last_reset_head,omitempty"`
	LastResetBase string `json:"last_reset_base,omitempty"`

	// PendingDecision indica veredito CONFLICT/NEEDS_CLARIFICATION após uma
	// orientação humana. PendingHead/PendingBase registram a evidência observada
	// para que uma mudança de head/base volte a permitir a chamada ao corretor.
	PendingDecision bool   `json:"pending_decision,omitempty"`
	PendingHead     string `json:"pending_head,omitempty"`
	PendingBase     string `json:"pending_base,omitempty"`
}

// CumulativeAttempts devolve o contador cumulativo efetivo de tentativas de
// conflito. Runs legadas (sem LifetimeAttempts) preservam o valor de Attempts.
func (s *ConflictState) CumulativeAttempts() int {
	if s == nil {
		return 0
	}
	if s.Attempts > s.LifetimeAttempts {
		return s.Attempts
	}
	return s.LifetimeAttempts
}

type BaseSyncState struct {
	Status        string    `json:"status,omitempty"`
	BaseRef       string    `json:"base_ref,omitempty"`
	FromCommit    string    `json:"from_commit,omitempty"`
	ToCommit      string    `json:"to_commit,omitempty"`
	Attempts      int       `json:"attempts,omitempty"`
	ConflictFiles []string  `json:"conflict_files,omitempty"`
	LastError     string    `json:"last_error,omitempty"`
	UpdatedAt     time.Time `json:"updated_at,omitempty"`
}

type BranchSyncState struct {
	Status        string    `json:"status,omitempty"`
	Strategy      string    `json:"strategy,omitempty"`
	BaseRef       string    `json:"base_ref,omitempty"`
	FromHead      string    `json:"from_head,omitempty"`
	ToHead        string    `json:"to_head,omitempty"`
	FromCommit    string    `json:"from_commit,omitempty"`
	ToCommit      string    `json:"to_commit,omitempty"`
	ConflictFiles []string  `json:"conflict_files,omitempty"`
	LastError     string    `json:"last_error,omitempty"`
	UpdatedAt     time.Time `json:"updated_at,omitempty"`

	// Registro durável da última tentativa (gate por par de commits e retry).
	Stage                string    `json:"stage,omitempty"`
	FailureKind          string    `json:"failure_kind,omitempty"`
	Attempts             int       `json:"attempts,omitempty"`
	NextRetryAt          time.Time `json:"next_retry_at,omitempty"`
	ExpectedAction       string    `json:"expected_action,omitempty"`
	SkipNotified         bool      `json:"skip_notified,omitempty"`
	ManualRetryRequested bool      `json:"manual_retry_requested,omitempty"`

	// Resolução de merge preservada em ref git dedicada.
	ResolutionCommit   string `json:"resolution_commit,omitempty"`
	ResolutionFromHead string `json:"resolution_from_head,omitempty"`
	ResolutionToCommit string `json:"resolution_to_commit,omitempty"`
	ResolutionStrategy string `json:"resolution_strategy,omitempty"`
	ResolutionBaseRef  string `json:"resolution_base_ref,omitempty"`
}

type BaseUpdateAttempt struct {
	Head string `json:"head"`
	Base string `json:"base"`
}

// BaseUpdateState persiste a última avaliação de delivery.base_update na run.
type BaseUpdateState struct {
	Behind            bool                `json:"behind"`
	BaseKind          string              `json:"base_kind,omitempty"`
	Policy            string              `json:"policy,omitempty"`
	Status            string              `json:"status,omitempty"`
	Reason            string              `json:"reason,omitempty"`
	NextCondition     string              `json:"next_condition,omitempty"`
	ApprovalDismissed bool                `json:"approval_dismissed"`
	Head              string              `json:"head,omitempty"`
	Base              string              `json:"base,omitempty"`
	Attempted         []BaseUpdateAttempt `json:"attempted,omitempty"`
	UpdatedAt         time.Time           `json:"updated_at,omitempty"`
}

type DeliveryState struct {
	Provider       string    `json:"provider,omitempty"`
	Kind           string    `json:"kind,omitempty"`
	ExternalID     string    `json:"external_id,omitempty"`
	URL            string    `json:"url,omitempty"`
	Branch         string    `json:"branch,omitempty"`
	Status         string    `json:"status,omitempty"`
	ReviewMain     string    `json:"review_main,omitempty"`
	ReviewDiffHash string    `json:"review_diff_hash,omitempty"`
	MergedAt       time.Time `json:"merged_at,omitempty"`
	Round          int       `json:"round,omitempty"`
	ReviewOrigin   string    `json:"review_origin,omitempty"`
	StartedAt      time.Time `json:"started_at,omitempty"`
	Reason         string    `json:"reason,omitempty"`
	WorktreeInUse  bool      `json:"worktree_in_use,omitempty"`
	WorktreeReason string    `json:"worktree_reason,omitempty"`
	// DecisionBlocker categoriza o bloqueio persistido em needs_decision
	// (ci|conflict|sync|external) para a passagem periódica decidir sem
	// depender de texto livre do motivo.
	DecisionBlocker string `json:"decision_blocker,omitempty"`

	// Auto-merge nativo (delivery.merge: delegated). O host é a fonte de
	// verdade (autoMergeRequest no status do PR); estes campos são histórico e
	// hint para auditoria. omitempty mantém run.json antigos compatíveis.
	AutoMergeEnabled   bool      `json:"auto_merge_enabled,omitempty"`
	AutoMergeMethod    string    `json:"auto_merge_method,omitempty"`
	AutoMergeEnabledAt time.Time `json:"auto_merge_enabled_at,omitempty"`

	// NextPollAt é o hint operacional de quando o daemon pretende executar a
	// próxima passagem periódica de delivery. Não é gate; é sobrescrito no
	// próximo enqueue e limpo na conclusão.
	NextPollAt time.Time `json:"next_poll_at,omitempty"`
}

type NetworkState struct {
	Operation   string    `json:"operation,omitempty"`
	Attempts    int       `json:"attempts,omitempty"`
	LastError   string    `json:"last_error,omitempty"`
	NextRetryAt time.Time `json:"next_retry_at,omitempty"`
	UpdatedAt   time.Time `json:"updated_at,omitempty"`
}

type StackParentState struct {
	TaskID string `json:"task_id"`
	RunID  string `json:"run_id"`
}

const (
	ScopeBounded       = "BOUNDED"
	ScopeArchitectural = "ARCHITECTURAL"

	ScopeModeClassify = "classify"
	ScopeModeShortcut = "shortcut"

	ScopeOriginIntake        = "intake"
	ScopeOriginFallback      = "fallback"
	ScopeOriginLabel         = "label"
	ScopeOriginPlan          = "plan"
	ScopeOriginPlanValidator = "plan-validator"
	ScopeOriginHuman         = "human"
)

// ScopeState registra a classificação de escopo da tarefa no intake e
// eventual promoção única para ARCHITECTURAL. Todos os campos são opcionais
// para manter run.json antigos carregáveis.
type ScopeState struct {
	Class     string `json:"class,omitempty" yaml:"class,omitempty"`
	Reason    string `json:"reason,omitempty" yaml:"reason,omitempty"`
	Origin    string `json:"origin,omitempty" yaml:"origin,omitempty"`
	Mode      string `json:"mode,omitempty" yaml:"mode,omitempty"`
	Escalated bool   `json:"escalated,omitempty" yaml:"escalated,omitempty"`
}

// ScopeAmendmentOriginHuman identifica emendas de escopo autorizadas por humano.
const ScopeAmendmentOriginHuman = "human"

// ScopeAmendment registra uma emenda aditiva de escopo autorizada no review.
type ScopeAmendment struct {
	Paths     []string  `json:"paths" yaml:"paths"`
	Feedback  string    `json:"feedback" yaml:"feedback"`
	Round     int       `json:"round" yaml:"round"`
	Origin    string    `json:"origin" yaml:"origin"`
	CreatedAt time.Time `json:"created_at" yaml:"created_at"`
}

// ScopeShortcutActive indica se o caminho curto da BOUNDED está ativo no
// estado persistido. Runs legadas (Scope nil), ARCHITECTURAL, classify ou já
// escaladas seguem o caminho completo.
func ScopeShortcutActive(run *RunState) bool {
	return run != nil &&
		run.Scope != nil &&
		run.Scope.Mode == ScopeModeShortcut &&
		run.Scope.Class == ScopeBounded &&
		!run.Scope.Escalated
}

const (
	ReviewStepReview  = "review"
	ReviewStepCorrect = "correct"
	ReviewStepTests   = "tests"
)

// ReviewProgressState persiste a máquina de estados do estágio review para
// que uma retomada continue da rodada e do passo em que parou.
type ReviewProgressState struct {
	Round            int      `json:"round"`
	Step             string   `json:"step"`
	Part             int      `json:"part,omitempty"`
	Total            int      `json:"total,omitempty"`
	Blockers         []string `json:"blockers,omitempty"`
	PostEvidence     bool     `json:"post_evidence,omitempty"`
	AwaitingEvidence bool     `json:"awaiting_evidence,omitempty"`
	// CorrectionInputs guarda exatamente a lista de bloqueios enviada ao
	// corretor na rodada corrente, para associar correction-round-N.md sem
	// reconstruir a partir da revisão completa (que pode incluir pendências
	// humanas não enviadas).
	CorrectionInputs []string `json:"correction_inputs,omitempty"`
}

type RunState struct {
	ID                  string               `json:"id"`
	Task                source.Task          `json:"task"`
	Source              string               `json:"source"`
	Ref                 source.Ref           `json:"ref"`
	Repo                string               `json:"repo"`
	Worktree            string               `json:"worktree"`
	Branch              string               `json:"branch"`
	BaseCommit          string               `json:"base_commit"`
	BaseBranch          string               `json:"base_branch,omitempty"`
	CodebaseRemote      string               `json:"codebase_remote,omitempty"`
	CodebaseProvider    string               `json:"codebase_provider,omitempty"`
	CodebaseWarnings    []string             `json:"codebase_warnings,omitempty"`
	DeliveryMode        string               `json:"delivery_mode,omitempty"`
	Status              string               `json:"status"`
	Stage               string               `json:"stage"`
	EngineOverride      string               `json:"engine_override,omitempty"`
	CreatePR            bool                 `json:"create_pr,omitempty"`
	Stages              []StageState         `json:"stages"`
	Gates               map[string]string    `json:"gates"`
	Usage               engine.Usage         `json:"usage"`
	Artifacts           map[string]string    `json:"artifacts"`
	PRURL               string               `json:"pr_url,omitempty"`
	PRMerged            bool                 `json:"pr_merged,omitempty"`
	MergedAt            time.Time            `json:"merged_at,omitempty"`
	PRJSONRetry         *PRJSONRetryState    `json:"pr_json_retry,omitempty"`
	BaseSync            *BaseSyncState       `json:"base_sync,omitempty"`
	BranchSync          *BranchSyncState     `json:"branch_sync,omitempty"`
	BaseUpdate          *BaseUpdateState     `json:"base_update,omitempty"`
	Delivery            *DeliveryState       `json:"delivery,omitempty"`
	DeliverySize        *DeliverySizeState   `json:"delivery_size,omitempty"`
	ExternalReview      *ExternalReviewState `json:"external_review,omitempty"`
	ExternalSync        *ExternalSyncState   `json:"external_sync,omitempty"`
	CIFix               *CIFixState          `json:"ci_fix,omitempty"`
	ReviewProgress      *ReviewProgressState `json:"review_progress,omitempty"`
	ReviewPending       *ReviewPendingState  `json:"review_pending,omitempty"`
	Conflict            *ConflictState       `json:"conflict,omitempty"`
	Guidance            *GuidanceState       `json:"guidance,omitempty"`
	Network             *NetworkState        `json:"network,omitempty"`
	Scope               *ScopeState          `json:"scope,omitempty"`
	ScopeAmendments     []ScopeAmendment     `json:"scope_amendments,omitempty"`
	StackParent         *StackParentState    `json:"stack_parent,omitempty"`
	Stacked             bool                 `json:"stacked,omitempty"`
	StackRetargetBase   string               `json:"stack_retarget_base,omitempty"`
	StackSyncPending    bool                 `json:"stack_sync_pending,omitempty"`
	StackResumePending  bool                 `json:"stack_resume_pending,omitempty"`
	StackMismerged      bool                 `json:"stack_mismerged,omitempty"`
	DrainPauseRequestID string               `json:"drain_pause_request_id,omitempty"`
	Error               string               `json:"error,omitempty"`
	CreatedAt           time.Time            `json:"created_at"`
	UpdatedAt           time.Time            `json:"updated_at"`
}

var stageOrder = []string{"intake", "requirements", "architect", "implement", "test", "review", "deliver"}

func IsPreImplementationStage(stage string) bool {
	switch stage {
	case "intake", "requirements", "architect":
		return true
	default:
		return false
	}
}

func newRunState(id string, task *source.Task, ref source.Ref, sourceName, repo string) *RunState {
	now := time.Now().UTC()
	stages := make([]StageState, 0, len(stageOrder))
	for _, name := range stageOrder {
		stages = append(stages, StageState{Name: name, Status: "pending"})
	}
	return &RunState{
		ID:        id,
		Task:      *task,
		Source:    sourceName,
		Ref:       ref,
		Repo:      repo,
		Status:    "running",
		Stages:    stages,
		Gates:     map[string]string{"spec": "pending", "plan": "pending"},
		Artifacts: map[string]string{},
		CreatedAt: now,
		UpdatedAt: now,
	}
}

func normalizeReviewProgressState(progress *ReviewProgressState) ReviewProgressState {
	if progress == nil {
		return ReviewProgressState{Round: 0, Step: ReviewStepReview}
	}
	normalized := ReviewProgressState{
		Round:            progress.Round,
		Step:             progress.Step,
		Part:             progress.Part,
		Total:            progress.Total,
		Blockers:         append([]string(nil), progress.Blockers...),
		PostEvidence:     progress.PostEvidence,
		AwaitingEvidence: progress.AwaitingEvidence,
		CorrectionInputs: append([]string(nil), progress.CorrectionInputs...),
	}
	if normalized.Round < 0 {
		normalized.Round = 0
	}
	switch normalized.Step {
	case ReviewStepReview, ReviewStepCorrect, ReviewStepTests:
	default:
		normalized.Step = ReviewStepReview
	}
	if normalized.Step != ReviewStepReview {
		normalized.Part = 0
		normalized.Total = 0
	}
	if normalized.Part < 1 || normalized.Total < 1 {
		normalized.Part = 0
		normalized.Total = 0
	}
	if normalized.Step != ReviewStepReview && normalized.Round < 1 {
		return ReviewProgressState{
			Round:            0,
			Step:             ReviewStepReview,
			PostEvidence:     normalized.PostEvidence,
			AwaitingEvidence: normalized.AwaitingEvidence,
			CorrectionInputs: normalized.CorrectionInputs,
		}
	}
	if len(normalized.Blockers) == 0 {
		normalized.Blockers = nil
	}
	if len(normalized.CorrectionInputs) == 0 {
		normalized.CorrectionInputs = nil
	}
	return normalized
}

func normalizedReviewProgress(run *RunState) ReviewProgressState {
	if run == nil {
		return normalizeReviewProgressState(nil)
	}
	return normalizeReviewProgressState(run.ReviewProgress)
}

// ReviewStageLabel formata o rótulo exibido para runs no estágio review.
// O chamador deve consultá-lo apenas quando o estágio for review.
func ReviewStageLabel(progress *ReviewProgressState) string {
	normalized := normalizeReviewProgressState(progress)
	switch normalized.Step {
	case ReviewStepCorrect:
		return fmt.Sprintf("review#%d:fixing", normalized.Round)
	case ReviewStepTests:
		return fmt.Sprintf("review#%d:testing", normalized.Round)
	default:
		label := fmt.Sprintf("review#%d", normalized.Round+1)
		if normalized.Part >= 1 && normalized.Total >= 1 {
			label += fmt.Sprintf(":%d/%d", normalized.Part, normalized.Total)
		}
		return label
	}
}

func (p *Pipeline) persistReviewProgressState(run *RunState, st *StageState, progress ReviewProgressState) {
	normalized := normalizeReviewProgressState(&progress)
	run.ReviewProgress = &normalized
	if st != nil {
		st.Rounds = normalized.Round
	}
	p.save(run, p.runDir(run))
}

func (p *Pipeline) persistReviewProgress(run *RunState, st *StageState, round int, step string, part, total int, blockers []string) {
	flags := normalizedReviewProgress(run)
	p.persistReviewProgressState(run, st, ReviewProgressState{
		Round:            round,
		Step:             step,
		Part:             part,
		Total:            total,
		Blockers:         blockers,
		PostEvidence:     flags.PostEvidence,
		AwaitingEvidence: flags.AwaitingEvidence,
		CorrectionInputs: append([]string(nil), flags.CorrectionInputs...),
	})
}

func (r *RunState) stage(name string) *StageState {
	for i := range r.Stages {
		if r.Stages[i].Name == name {
			return &r.Stages[i]
		}
	}
	return nil
}

func LoadRun(cfg *config.Config, runID string) (*RunState, error) {
	return loadRun(filepath.Join(cfg.RunsDir(), runID, "run.json"))
}

func SaveRun(cfg *config.Config, run *RunState) error {
	return saveRun(run, filepath.Join(cfg.RunsDir(), run.ID))
}

func loadRun(path string) (*RunState, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var run RunState
	if err := json.Unmarshal(data, &run); err != nil {
		return nil, err
	}
	if run.ID == "" {
		return nil, errors.New("run.json sem id")
	}
	return &run, nil
}

func saveRun(run *RunState, dir string) error {
	run.UpdatedAt = time.Now().UTC()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	data, err := jsonfile.MarshalIndent(run, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "run-*.json")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, filepath.Join(dir, "run.json"))
}

func appendEvent(dir, name string, meta map[string]any) {
	entry := map[string]any{
		"time": time.Now().UTC().Format(time.RFC3339Nano),
		"name": name,
	}
	for k, v := range meta {
		entry[k] = v
	}
	data, err := json.Marshal(entry)
	if err != nil {
		return
	}
	file, err := os.OpenFile(filepath.Join(dir, "events.jsonl"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	defer file.Close()
	_, _ = file.Write(append(data, '\n'))
}

// AppendEventDir grava um evento em <dir>/events.jsonl. É o mesmo formato de
// appendEvent, exposto para componentes externos ao pipeline (ex.: eval-judge)
// auditarem eventos sem depender de detalhes internos. Diretório vazio é
// ignorado.
func AppendEventDir(dir, name string, meta map[string]any) {
	if strings.TrimSpace(dir) == "" {
		return
	}
	appendEvent(dir, name, meta)
}

// AppendRunEvent grava um evento no events.jsonl da run informada. É usado por
// componentes externos ao pipeline (ex.: daemon/control) para registrar eventos
// como network.restored.
func AppendRunEvent(cfg *config.Config, runID, name string, meta map[string]any) {
	if cfg == nil || strings.TrimSpace(runID) == "" {
		return
	}
	appendEvent(filepath.Join(cfg.RunsDir(), runID), name, meta)
}
