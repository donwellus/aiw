package cli

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/pipeline"
)

func TestRunShowDisplaysReviewDecisionStateTextAndJSON(t *testing.T) {
	root := writeCLIConfig(t, cliConfigBase)
	cfg, err := config.Load(root, "")
	if err != nil {
		t.Fatal(err)
	}
	decidedAt := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	appliedAt := time.Date(2026, 12, 24, 12, 1, 0, 0, time.UTC)
	run := &pipeline.RunState{
		ID:     "run-show-rd",
		Status: "paused",
		Stage:  "deliver",
		Branch: "aiw/run-show-rd",
		PRURL:  "https://github.com/owner/repo/pull/7",
		ExternalReview: &pipeline.ExternalReviewState{
			PendingDecision: []string{"review:R2"},
			Decisions: []pipeline.ExternalReviewDecision{{
				ItemID:      "review:R1",
				Action:      "ACCEPT",
				Reason:      "manter o critério",
				DecidedBy:   "alice",
				DecidedAt:   decidedAt,
				PreviewID:   "rd-0123456789abcdef",
				AmendmentID: "amd-0123456789abcdef",
				Status:      "fixed",
				FixedSHA:    "abcdef123456",
			}},
			Amendments: []pipeline.ExternalReviewAmendment{{
				AmendmentID:    "amd-0123456789abcdef",
				PreviewID:      "rd-0123456789abcdef",
				AppliedAt:      appliedAt,
				DecidedBy:      "alice",
				ItemIDs:        []string{"review:R1"},
				Scope:          "OK",
				ScopeReason:    "dentro do escopo",
				SpecBeforeHash: "before",
				HistoryPath:    "/runs/x/amendments/amd-0123456789abcdef",
			}},
			DecisionResume: &pipeline.ExternalReviewDecisionResume{
				AmendmentID:          "amd-0123456789abcdef",
				AcceptedItemIDs:      []string{"review:R1"},
				Phase:                pipeline.DecisionResumePhaseProportionalBlocked,
				ProportionalAttempts: 2,
				CorrectionAttempts:   1,
				LastError:            "review_blocked",
				ArtifactPath:         "/worktree/.aiw-run/external-review-proportional-blocked.md",
			},
		},
	}
	if err := pipeline.SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	out, err := runCLI(t, "", "--root", root, "run-show", run.ID)
	if err != nil {
		t.Fatalf("run-show: %v\n%s", err, out)
	}
	for _, fragment := range []string{
		"pending_decision: review:R2",
		"item_id=review:R1", "action=ACCEPT", "status=fixed", "decided_by=alice",
		"decided_at=2026-12-24T12:00:00Z", "reason=manter o critério", "fixed_sha=abcdef123456",
		"amendment_id=amd-0123456789abcdef", "applied_at=2026-12-24T12:01:00Z",
		"scope=OK", "items=review:R1", "history_path=/runs/x/amendments/amd-0123456789abcdef",
		"decision_resume: phase=proportional_blocked", "proportional_attempts=2",
		"last_error=review_blocked", "artifact_path=/worktree/.aiw-run/external-review-proportional-blocked.md",
	} {
		if !strings.Contains(out, fragment) {
			t.Fatalf("run-show sem %q:\n%s", fragment, out)
		}
	}
	jsonOut, err := runCLI(t, "", "--root", root, "run-show", run.ID, "--json")
	if err != nil {
		t.Fatalf("run-show --json: %v\n%s", err, jsonOut)
	}
	var payload struct {
		Run struct {
			ExternalReview map[string]any `json:"external_review"`
		} `json:"run"`
	}
	if err := json.Unmarshal([]byte(jsonOut), &payload); err != nil {
		t.Fatalf("json inválido: %v\n%s", err, jsonOut)
	}
	external := payload.Run.ExternalReview
	if external["external_review"] != nil {
		t.Fatal("json inesperado")
	}
	decisions, ok := external["decisions"].([]any)
	if !ok || len(decisions) != 1 {
		t.Fatalf("decisions = %+v", external["decisions"])
	}
	decision := decisions[0].(map[string]any)
	for _, key := range []string{"item_id", "action", "reason", "decided_by", "decided_at", "status", "fixed_sha"} {
		if _, ok := decision[key]; !ok {
			t.Fatalf("decision JSON sem %s: %+v", key, decision)
		}
	}
	amendments, ok := external["amendments"].([]any)
	if !ok || len(amendments) != 1 {
		t.Fatalf("amendments = %+v", external["amendments"])
	}
	amendment := amendments[0].(map[string]any)
	for _, key := range []string{"amendment_id", "decided_by", "applied_at", "item_ids", "scope", "history_path"} {
		if _, ok := amendment[key]; !ok {
			t.Fatalf("amendment JSON sem %s: %+v", key, amendment)
		}
	}
	resume, ok := external["decision_resume"].(map[string]any)
	if !ok {
		t.Fatalf("decision_resume = %+v", external["decision_resume"])
	}
	for _, key := range []string{"phase", "amendment_id", "proportional_attempts", "last_error", "artifact_path"} {
		if _, ok := resume[key]; !ok {
			t.Fatalf("decision_resume JSON sem %s: %+v", key, resume)
		}
	}
}
