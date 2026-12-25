package pipeline

import (
	"fmt"
	"strings"
	"time"

	"github.com/donwellus/aiw/internal/netcheck"
)

const (
	BranchSyncFailureTest      = "test"
	BranchSyncFailureTransient = "transient"
	BranchSyncFailurePermanent = "permanent"
	BranchSyncFailureConflict  = "conflict"
)

const branchSyncResolutionRefPrefix = "refs/aiw/stack-sync/"

func resolutionRefName(runID string) string {
	return branchSyncResolutionRefPrefix + strings.TrimSpace(runID) + "/resolution"
}

// BranchSyncExpectedAction devolve a ação esperada determinística para o
// estado de falha de sync.
func BranchSyncExpectedAction(stage, kind string, exhausted bool, nextRetryAt time.Time) string {
	stage = strings.TrimSpace(stage)
	if kind == BranchSyncFailureTransient {
		if exhausted {
			return "limite de tentativas transitórias esgotado; novo commit na base (branch do pai) ou na branch da run, ou pedido explícito sync_branch/resume"
		}
		if !nextRetryAt.IsZero() {
			return fmt.Sprintf("nova tentativa automática em %s; novo commit na base/branch ou pedido explícito sync_branch/resume também liberam", nextRetryAt.UTC().Format(time.RFC3339))
		}
		return "nova tentativa automática agendada; novo commit na base/branch ou pedido explícito sync_branch/resume"
	}
	if kind == BranchSyncFailureTest || stage == "tests" {
		return "novo commit na base (branch do pai) ou na branch da run, ou pedido explícito sync_branch/resume"
	}
	return "novo commit na base (branch do pai) ou na branch da run, ou pedido explícito sync_branch/resume"
}

// BranchSyncAction devolve a ação esperada persistida ou derivada do estado.
func BranchSyncAction(st *BranchSyncState) string {
	if st == nil {
		return ""
	}
	if action := strings.TrimSpace(st.ExpectedAction); action != "" {
		return action
	}
	status := strings.TrimSpace(st.Status)
	if status != "failed" && status != "conflict" {
		return ""
	}
	kind := strings.TrimSpace(st.FailureKind)
	if kind == "" {
		switch {
		case status == "conflict":
			kind = BranchSyncFailureConflict
		case strings.TrimSpace(st.Stage) == "tests":
			kind = BranchSyncFailureTest
		default:
			kind = BranchSyncFailurePermanent
		}
	}
	exhausted := kind == BranchSyncFailureTransient && st.Attempts > 0 && st.NextRetryAt.IsZero()
	return BranchSyncExpectedAction(st.Stage, kind, exhausted, st.NextRetryAt)
}

// EvaluateBranchSyncGate decide se uma nova tentativa automática pode ocorrer
// para o par (fromHead, toCommit). retry/backoff transitório é tratado aqui.
func EvaluateBranchSyncGate(run *RunState, fromHead, toCommit string, now time.Time, maxRetries int) (allow bool, reason string, terminalSkip bool) {
	if run == nil || run.BranchSync == nil {
		return true, "", false
	}
	st := run.BranchSync
	switch st.Status {
	case "conflict":
		return false, "conflict", false
	case "failed":
	default:
		return true, "", false
	}
	if st.FromHead != fromHead || st.ToCommit != toCommit {
		return true, "", false
	}
	if st.ManualRetryRequested {
		return true, "manual_retry", false
	}
	switch st.FailureKind {
	case BranchSyncFailureTest:
		return false, "same_test_failure", true
	case BranchSyncFailureTransient:
		if !netcheck.ShouldRetry(st.Attempts, maxRetries) {
			return false, "transient_exhausted", true
		}
		if !st.NextRetryAt.IsZero() && now.Before(st.NextRetryAt) {
			return false, "retry_backoff", false
		}
		return true, "transient_retry", false
	case BranchSyncFailurePermanent:
		return false, "same_pair_failure", true
	default:
		if strings.TrimSpace(st.Stage) == "tests" {
			return false, "same_test_failure", true
		}
		return false, "same_pair_failure", true
	}
}

func sameBranchSyncPair(st *BranchSyncState, fromHead, toCommit, baseRef string) bool {
	if st == nil {
		return false
	}
	if st.FromHead != fromHead || st.ToCommit != toCommit {
		return false
	}
	if strings.TrimSpace(st.BaseRef) != "" && strings.TrimSpace(baseRef) != "" && st.BaseRef != baseRef {
		return false
	}
	return true
}
