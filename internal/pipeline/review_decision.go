package pipeline

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/donwellus/aiw/internal/engine"
	"github.com/donwellus/aiw/internal/source"
)

const (
	ReviewDecisionAccept = "ACCEPT"
	ReviewDecisionReject = "REJECT"
	ReviewDecisionDefer  = "DEFER"

	ReviewDecisionStatusAcceptedPendingCorrection = "accepted_pending_correction"
	ReviewDecisionStatusFixed                     = "fixed"
	ReviewDecisionStatusRejected                  = "rejected"
	ReviewDecisionStatusDeferred                  = "deferred"

	DecisionResumePhasePendingCorrection   = "pending_correction"
	DecisionResumePhaseValidating          = "validating"
	DecisionResumePhaseProportionalBlocked = "proportional_blocked"
	DecisionResumePhaseCorrectionBlocked   = "correction_blocked"
	DecisionResumePhaseCompleted           = "completed"

	ReviewDecisionScopeOK     = "OK"
	ReviewDecisionScopeChange = "SCOPE_CHANGE"
)

const reviewDecisionPreviewTTL = 30 * time.Minute

type ReviewDecisionInput struct {
	ItemID    string `json:"item_id"`
	Decision  string `json:"decision"`
	Reason    string `json:"reason"`
	DecidedBy string `json:"decided_by,omitempty"`
}

type ReviewDecisionNormalized struct {
	ItemID    string `json:"item_id"`
	Decision  string `json:"decision"`
	Reason    string `json:"reason"`
	DecidedBy string `json:"decided_by"`
}

type ReviewDecisionPreviewInput struct {
	Decisions []ReviewDecisionInput
	Origin    string
	BudgetUSD float64
}

type ReviewDecisionPreview struct {
	PreviewID           string                       `json:"preview_id"`
	RunID               string                       `json:"run_id"`
	Status              string                       `json:"status"`
	Stage               string                       `json:"stage"`
	PendingDecision     []string                     `json:"pending_decision"`
	FeedbackFingerprint string                       `json:"feedback_fingerprint"`
	ItemsSnapshot       []source.PullRequestFeedback `json:"items_snapshot"`
	Decisions           []ReviewDecisionNormalized   `json:"decisions"`
	Scope               string                       `json:"scope"`
	ScopeReason         string                       `json:"scope_reason,omitempty"`
	SpecBeforeHash      string                       `json:"spec_before_hash"`
	SpecAfterHash       string                       `json:"spec_after_hash"`
	PlanBeforeHash      string                       `json:"plan_before_hash"`
	PlanAfterHash       string                       `json:"plan_after_hash"`
	SpecAfter           string                       `json:"spec_after"`
	PlanAfter           string                       `json:"plan_after"`
	SpecDiff            string                       `json:"spec_diff"`
	PlanDiff            string                       `json:"plan_diff"`
	StateFingerprint    string                       `json:"state_fingerprint"`
	Usage               *engine.Usage                `json:"usage,omitempty"`
	CreatedAt           time.Time                    `json:"created_at"`
	ExpiresAt           time.Time                    `json:"expires_at"`
	Warnings            []string                     `json:"warnings,omitempty"`
}

type ReviewDecisionApplyResult struct {
	Applied         bool                     `json:"applied"`
	AlreadyApplied  bool                     `json:"already_applied,omitempty"`
	PreviewID       string                   `json:"preview_id"`
	RunID           string                   `json:"run_id"`
	Decisions       []ExternalReviewDecision `json:"decisions,omitempty"`
	AmendmentID     string                   `json:"amendment_id,omitempty"`
	Scope           string                   `json:"scope,omitempty"`
	ScopeReason     string                   `json:"scope_reason,omitempty"`
	PendingDecision []string                 `json:"pending_decision,omitempty"`
	NeedsResume     bool                     `json:"needs_resume"`
}

func isActiveDecisionResumePhase(phase string) bool {
	switch strings.TrimSpace(phase) {
	case DecisionResumePhasePendingCorrection, DecisionResumePhaseValidating,
		DecisionResumePhaseProportionalBlocked, DecisionResumePhaseCorrectionBlocked:
		return true
	default:
		return false
	}
}

// ActiveDecisionResume informa se a run tem retomada de decisão ativa, fase em
// que qualquer novo preview/apply de review-decision é recusado.
func ActiveDecisionResume(run *RunState) bool {
	if run == nil || run.ExternalReview == nil || run.ExternalReview.DecisionResume == nil {
		return false
	}
	return isActiveDecisionResumePhase(run.ExternalReview.DecisionResume.Phase)
}

func activeDecisionResumeError(run *RunState) error {
	if !ActiveDecisionResume(run) {
		return nil
	}
	dr := run.ExternalReview.DecisionResume
	hint := "aguarde a conclusão da retomada"
	if dr.Phase == DecisionResumePhaseProportionalBlocked || dr.Phase == DecisionResumePhaseCorrectionBlocked {
		hint = "use aiw resume para continuar a retomada"
	}
	return fmt.Errorf("review-decision recusado: decision_resume ativo (amendment_id=%s, phase=%s); %s", dr.AmendmentID, dr.Phase, hint)
}

func decisionEditsFromInput(decisions []ReviewDecisionInput, origin string) ([]ReviewDecisionNormalized, error) {
	origin = strings.ToLower(strings.TrimSpace(origin))
	if origin != "cli" && origin != "coordinator" {
		return nil, fmt.Errorf("origem inválida %q (use cli ou coordinator)", origin)
	}
	if len(decisions) == 0 {
		return nil, fmt.Errorf("informe ao menos uma decisão")
	}
	seen := make(map[string]bool, len(decisions))
	out := make([]ReviewDecisionNormalized, 0, len(decisions))
	for _, raw := range decisions {
		itemID := strings.TrimSpace(raw.ItemID)
		if itemID == "" {
			return nil, fmt.Errorf("item_id obrigatório")
		}
		if seen[itemID] {
			return nil, fmt.Errorf("item %s repetido no lote", itemID)
		}
		seen[itemID] = true
		action := strings.ToUpper(strings.TrimSpace(raw.Decision))
		switch action {
		case ReviewDecisionAccept, ReviewDecisionReject, ReviewDecisionDefer:
		default:
			return nil, fmt.Errorf("decisão inválida para %s: %q (use ACCEPT, REJECT ou DEFER)", itemID, raw.Decision)
		}
		reason := strings.TrimSpace(raw.Reason)
		if reason == "" {
			return nil, fmt.Errorf("justificativa obrigatória para %s", itemID)
		}
		decidedBy := strings.TrimSpace(raw.DecidedBy)
		if decidedBy == "" {
			decidedBy = origin
		}
		out = append(out, ReviewDecisionNormalized{
			ItemID:    itemID,
			Decision:  action,
			Reason:    reason,
			DecidedBy: decidedBy,
		})
	}
	return out, nil
}

func sha256HexBytes(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func sha256HexString(value string) string {
	return sha256HexBytes([]byte(value))
}

func reviewDecisionPreviewID(preview *ReviewDecisionPreview) string {
	type canonical struct {
		RunID               string                       `json:"run_id"`
		Status              string                       `json:"status"`
		Stage               string                       `json:"stage"`
		PendingDecision     []string                     `json:"pending_decision"`
		FeedbackFingerprint string                       `json:"feedback_fingerprint"`
		ItemsSnapshot       []source.PullRequestFeedback `json:"items_snapshot"`
		Decisions           []ReviewDecisionNormalized   `json:"decisions"`
		Scope               string                       `json:"scope"`
		ScopeReason         string                       `json:"scope_reason,omitempty"`
		SpecBeforeHash      string                       `json:"spec_before_hash"`
		SpecAfterHash       string                       `json:"spec_after_hash"`
		PlanBeforeHash      string                       `json:"plan_before_hash"`
		PlanAfterHash       string                       `json:"plan_after_hash"`
		SpecAfter           string                       `json:"spec_after"`
		PlanAfter           string                       `json:"plan_after"`
		SpecDiff            string                       `json:"spec_diff"`
		PlanDiff            string                       `json:"plan_diff"`
		StateFingerprint    string                       `json:"state_fingerprint"`
		Usage               *engine.Usage                `json:"usage,omitempty"`
		Warnings            []string                     `json:"warnings,omitempty"`
	}
	payload := canonical{
		RunID:               preview.RunID,
		Status:              preview.Status,
		Stage:               preview.Stage,
		PendingDecision:     preview.PendingDecision,
		FeedbackFingerprint: preview.FeedbackFingerprint,
		ItemsSnapshot:       preview.ItemsSnapshot,
		Decisions:           preview.Decisions,
		Scope:               preview.Scope,
		ScopeReason:         preview.ScopeReason,
		SpecBeforeHash:      preview.SpecBeforeHash,
		SpecAfterHash:       preview.SpecAfterHash,
		PlanBeforeHash:      preview.PlanBeforeHash,
		PlanAfterHash:       preview.PlanAfterHash,
		SpecAfter:           preview.SpecAfter,
		PlanAfter:           preview.PlanAfter,
		SpecDiff:            preview.SpecDiff,
		PlanDiff:            preview.PlanDiff,
		StateFingerprint:    preview.StateFingerprint,
		Usage:               preview.Usage,
		Warnings:            preview.Warnings,
	}
	data, _ := json.Marshal(payload)
	return "rd-" + sha256HexBytes(data)[:16]
}

func amendmentIDFromPreview(previewID string) string {
	sum := sha256HexString("aiw-review-amendment:" + previewID)
	return "amd-" + sum[:16]
}

type feedbackFingerprintItem struct {
	ID       string `json:"id"`
	ThreadID string `json:"thread_id,omitempty"`
	Kind     string `json:"kind"`
	Author   string `json:"author,omitempty"`
	IsBot    bool   `json:"is_bot,omitempty"`
	Body     string `json:"body"`
	Path     string `json:"path,omitempty"`
	Line     int    `json:"line,omitempty"`
	URL      string `json:"url,omitempty"`
	State    string `json:"state,omitempty"`
}

type feedbackFingerprintComment struct {
	ID     string `json:"id"`
	Author string `json:"author,omitempty"`
	IsBot  bool   `json:"is_bot,omitempty"`
}

type feedbackFingerprintThread struct {
	ID           string                       `json:"id"`
	Conversation string                       `json:"conversation"`
	Path         string                       `json:"path,omitempty"`
	Line         int                          `json:"line,omitempty"`
	Comments     []feedbackFingerprintComment `json:"comments,omitempty"`
}

// FeedbackFingerprint calcula o fingerprint ff-<sha256> de toda a leitura viva
// do review no host, ordenada de forma canônica por ID.
func FeedbackFingerprint(review *source.PullRequestReview) string {
	if review == nil {
		return "ff-" + sha256HexString("")
	}
	feedback := make([]feedbackFingerprintItem, 0, len(review.Feedback))
	for _, item := range review.Feedback {
		feedback = append(feedback, feedbackFingerprintItem{
			ID:       item.ID,
			ThreadID: item.ThreadID,
			Kind:     item.Kind,
			Author:   item.Author,
			IsBot:    item.IsBot,
			Body:     item.Body,
			Path:     item.Path,
			Line:     item.Line,
			URL:      item.URL,
			State:    item.State,
		})
	}
	sort.SliceStable(feedback, func(i, j int) bool {
		return canonicalOrder(feedback[i].ID, feedback[i], feedback[j].ID, feedback[j])
	})
	threads := make([]feedbackFingerprintThread, 0, len(review.Threads))
	for _, thread := range review.Threads {
		comments := make([]feedbackFingerprintComment, 0, len(thread.Comments))
		for _, comment := range thread.Comments {
			comments = append(comments, feedbackFingerprintComment{
				ID:     comment.ID,
				Author: comment.Author,
				IsBot:  comment.IsBot,
			})
		}
		sort.SliceStable(comments, func(i, j int) bool {
			return canonicalOrder(comments[i].ID, comments[i], comments[j].ID, comments[j])
		})
		threads = append(threads, feedbackFingerprintThread{
			ID:           thread.ID,
			Conversation: thread.Conversation,
			Path:         thread.Path,
			Line:         thread.Line,
			Comments:     comments,
		})
	}
	sort.SliceStable(threads, func(i, j int) bool {
		return canonicalOrder(threads[i].ID, threads[i], threads[j].ID, threads[j])
	})
	payload, _ := json.Marshal(struct {
		Feedback []feedbackFingerprintItem   `json:"feedback"`
		Threads  []feedbackFingerprintThread `json:"threads"`
	}{Feedback: feedback, Threads: threads})
	return "ff-" + sha256HexBytes(payload)
}

func canonicalOrder(leftID string, left any, rightID string, right any) bool {
	if leftID != rightID {
		return leftID < rightID
	}
	leftJSON, _ := json.Marshal(left)
	rightJSON, _ := json.Marshal(right)
	return string(leftJSON) < string(rightJSON)
}

// DecisionStateFingerprint resume o estado da run relevante para o apply.
func DecisionStateFingerprint(run *RunState, specHash, planHash string) string {
	if run == nil {
		return ""
	}
	state := run.ExternalReview
	payload := struct {
		Status          string                        `json:"status"`
		Stage           string                        `json:"stage"`
		PendingDecision []string                      `json:"pending_decision"`
		Decisions       []ExternalReviewDecision      `json:"decisions"`
		DecisionResume  *ExternalReviewDecisionResume `json:"decision_resume"`
		Rounds          int                           `json:"rounds"`
		Processed       []string                      `json:"processed"`
		SpecHash        string                        `json:"spec_hash"`
		PlanHash        string                        `json:"plan_hash"`
	}{
		Status:   run.Status,
		Stage:    run.Stage,
		SpecHash: specHash,
		PlanHash: planHash,
	}
	if state != nil {
		payload.PendingDecision = append([]string(nil), state.PendingDecision...)
		payload.Decisions = append([]ExternalReviewDecision(nil), state.Decisions...)
		payload.DecisionResume = state.DecisionResume
		payload.Rounds = state.Rounds
		payload.Processed = append([]string(nil), state.Processed...)
	}
	data, _ := json.Marshal(payload)
	return sha256HexBytes(data)
}

func decisionRecordIndex(state *ExternalReviewState, itemID string) int {
	if state == nil {
		return -1
	}
	for i := range state.Decisions {
		if state.Decisions[i].ItemID == itemID {
			return i
		}
	}
	return -1
}

func removePendingDecisionIDs(state *ExternalReviewState, ids map[string]bool) bool {
	if state == nil || len(state.PendingDecision) == 0 || len(ids) == 0 {
		return false
	}
	kept := make([]string, 0, len(state.PendingDecision))
	for _, id := range state.PendingDecision {
		if ids[id] {
			continue
		}
		kept = append(kept, id)
	}
	if len(kept) == len(state.PendingDecision) {
		return false
	}
	if len(kept) == 0 {
		state.PendingDecision = nil
		state.PendingDecisionReasons = nil
		return true
	}
	state.PendingDecision = kept
	if len(state.PendingDecisionReasons) > 0 {
		keptSet := make(map[string]bool, len(kept))
		for _, id := range kept {
			keptSet[id] = true
		}
		nextReasons := make(map[string]string, len(keptSet))
		for _, id := range kept {
			if reason := state.PendingDecisionReasons[id]; reason == PendingDecisionReasonLimit || reason == PendingDecisionReasonDecision {
				nextReasons[id] = reason
			}
		}
		if len(nextReasons) == 0 {
			state.PendingDecisionReasons = nil
		} else {
			state.PendingDecisionReasons = nextReasons
		}
	}
	return true
}

func markProcessedIDs(run *RunState, ids []string) {
	if run == nil {
		return
	}
	state := run.ExternalReview
	if state == nil {
		state = &ExternalReviewState{}
		run.ExternalReview = state
	}
	existing := make(map[string]bool, len(state.Processed))
	for _, id := range state.Processed {
		existing[id] = true
	}
	for _, id := range ids {
		if strings.TrimSpace(id) == "" || existing[id] {
			continue
		}
		state.Processed = append(state.Processed, id)
		existing[id] = true
	}
}

func amendmentByID(state *ExternalReviewState, amendmentID string) (*ExternalReviewAmendment, bool) {
	if state == nil {
		return nil, false
	}
	for i := range state.Amendments {
		if state.Amendments[i].AmendmentID == amendmentID {
			return &state.Amendments[i], true
		}
	}
	return nil, false
}
