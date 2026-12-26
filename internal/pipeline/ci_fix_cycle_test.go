package pipeline

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/donwellus/aiw/internal/ci"
	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/netcheck"
)

func newCICycleFixture(t *testing.T, runID, merge, scriptBody string) *deliveryPollFixture {
	t.Helper()
	var f *deliveryPollFixture
	if merge == MergeModeManual {
		f = newManualDeliveryPollFixture(t, runID)
	} else {
		f = newDeliveryPollFixture(t, runID)
	}
	repo := filepath.Join(f.cfg.Root, "demo")
	addGitHubRemoteMappedToBare(t, repo, "origin")
	f.cfg.Codebase.Remote = "origin"
	f.cfg.Codebase.TestCommands = []string{"true"}
	f.cfg.Delivery.CIFix = boolPtr(true)
	f.cfg.Delivery.CIFixChecks = []string{"verify"}
	f.cfg.Delivery.MaxCIFixRounds = 2
	f.cfg.Delivery.RequireCI = boolPtr(true)
	f.cfg.Delivery.RequiredChecks = []string{"verify"}
	f.run.Delivery.Status = DeliveryStatusAwaitingReview
	f.run.Delivery.Reason = "aguardando revisão do PR"
	if scriptBody != "" {
		script := filepath.Join(t.TempDir(), "ci-fixer.sh")
		if err := os.WriteFile(script, []byte(scriptBody), 0o755); err != nil {
			t.Fatal(err)
		}
		f.cfg.Engines["ci-fixer"] = config.EngineConfig{Driver: "exec", Command: []string{script}}
		f.cfg.Stages["correct"] = config.StageConfig{Engine: "ci-fixer"}
	}
	f.stub.StatusFn = func(context.Context, *RunState) (prStatus, error) {
		return prStatus{
			State: "OPEN", Mergeable: "MERGEABLE", ReviewDecision: "APPROVED",
			StatusChecks: []prCheck{{Name: "verify", Status: "COMPLETED", Conclusion: "FAILURE"}},
		}, nil
	}
	f.pipeline.CI = &fakeCIProvider{result: ci.LogResult{
		Log:      "verify falhou\n",
		Metadata: ci.LogMetadata{Provider: "github", Check: "verify", Conclusion: "FAILURE"},
	}}
	if err := SaveRun(f.cfg, f.run); err != nil {
		t.Fatal(err)
	}
	return f
}

func runStateFile(t *testing.T, path string) *RunState {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var run RunState
	if err := json.Unmarshal(data, &run); err != nil {
		t.Fatal(err)
	}
	return &run
}

func TestCIFixCycleRemediatesToWaitingCI(t *testing.T) {
	script := `#!/bin/sh
cp "$AIW_RUN_JSON" "$AIW_MARKER"
printf 'correção ci\n' >> ci-fix.txt
printf 'DECISION: FIX_CODE\nCOMMIT: fix(ci): corrige check\n'
`
	f := newCICycleFixture(t, "run-ci-cycle", MergeModeManual, script)
	runJSON := filepath.Join(f.cfg.RunsDir(), f.run.ID, "run.json")
	marker := filepath.Join(t.TempDir(), "run-during-engine.json")
	t.Setenv("AIW_RUN_JSON", runJSON)
	t.Setenv("AIW_MARKER", marker)

	result, err := f.pipeline.PollDelivery(context.Background(), f.run.ID)
	if err != nil {
		t.Fatalf("PollDelivery: %v", err)
	}
	if result.Result != DeliveryPollChanged {
		t.Fatalf("resultado = %+v", result)
	}
	during := runStateFile(t, marker)
	if during.Delivery == nil {
		t.Fatal("delivery ausente durante engine")
	}
	if during.Delivery.Status != DeliveryStatusRemediating || during.Delivery.Round != 1 ||
		!during.Delivery.WorktreeInUse || strings.TrimSpace(during.Delivery.WorktreeReason) == "" ||
		during.Delivery.StartedAt.IsZero() {
		t.Fatalf("estado persistido antes da correção = %+v", during.Delivery)
	}
	view := DeriveDeliveryStateView(during)
	if view == nil || view.Owner != DeliveryOwnerAIW || !view.WorktreeInUse {
		t.Fatalf("view durante correção = %+v", view)
	}
	loaded := f.reload(t)
	if loaded.Delivery.Status != DeliveryStatusWaitingCI || loaded.Delivery.Round != 0 ||
		loaded.Delivery.WorktreeInUse || loaded.Delivery.WorktreeReason != "" {
		t.Fatalf("delivery final = %+v", loaded.Delivery)
	}
	statuses := deliveryStateStartedStatuses(t, f.cfg, f.run.ID)
	if !containsSubsequence(statuses, []string{DeliveryStatusRemediating, DeliveryStatusWaitingCI}) {
		t.Fatalf("sequência = %v", statuses)
	}
	for _, status := range statuses {
		if status == DeliveryStatusFixing || status == DeliveryStatusAnswering {
			t.Fatalf("correção de CI não deve passar por %s: %v", status, statuses)
		}
	}
}

func TestCIFixTransientReturnsWaitingCIWithoutCodeChange(t *testing.T) {
	t.Parallel()
	f := newCICycleFixture(t, "run-ci-transient", MergeModeManual, "")
	f.pipeline.CI = &fakeCIProvider{err: ci.ErrTransient}
	headBefore := strings.TrimSpace(runTestGit(t, f.run.Worktree, "rev-parse", "HEAD"))
	statusBefore := strings.TrimSpace(runTestGit(t, f.run.Worktree, "status", "--porcelain"))

	result, err := f.pipeline.PollDelivery(context.Background(), f.run.ID)
	if err != nil {
		t.Fatalf("PollDelivery: %v", err)
	}
	if result.Result != DeliveryPollChecksPending {
		t.Fatalf("resultado = %+v", result)
	}
	loaded := f.reload(t)
	if loaded.Delivery.Status != DeliveryStatusWaitingCI || loaded.Delivery.WorktreeInUse ||
		loaded.Delivery.WorktreeReason != "" {
		t.Fatalf("delivery = %+v", loaded.Delivery)
	}
	if headAfter := strings.TrimSpace(runTestGit(t, f.run.Worktree, "rev-parse", "HEAD")); headAfter != headBefore {
		t.Fatalf("HEAD mudou em falha transitória: %s -> %s", headBefore, headAfter)
	}
	if statusAfter := strings.TrimSpace(runTestGit(t, f.run.Worktree, "status", "--porcelain")); statusAfter != statusBefore {
		t.Fatalf("worktree mudou em falha transitória: %q -> %q", statusBefore, statusAfter)
	}
	statuses := deliveryStateStartedStatuses(t, f.cfg, f.run.ID)
	if !containsSubsequence(statuses, []string{DeliveryStatusWaitingCI}) {
		t.Fatalf("sequência = %v", statuses)
	}
	for _, active := range []string{DeliveryStatusFixing, DeliveryStatusAnswering, DeliveryStatusRemediating} {
		if containsSubsequence(statuses, []string{active}) {
			t.Fatalf("falha transitória de log não deveria entrar em %s: %v", active, statuses)
		}
	}
}

func TestCIFixFallbackNeedsDecisionFromPoll(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		ciErr     error
		script    string
		wantFrag  string
		engineMay bool
	}{
		{
			name:     "permanent",
			ciErr:    ci.ErrPermanent,
			script:   "#!/bin/sh\necho 'não deveria rodar'\nexit 1\n",
			wantFrag: "permanente",
		},
		{
			name:      "needs_clarification",
			script:    "#!/bin/sh\nprintf 'DECISION: NEEDS_CLARIFICATION\\nDETAILS: ambíguo\\n'\n",
			wantFrag:  "decisão humana",
			engineMay: true,
		},
		{
			name:      "no_change",
			script:    "#!/bin/sh\nprintf 'DECISION: FIX_CODE\\nCOMMIT: fix(ci): nada\\n'\n",
			wantFrag:  "não alterou arquivos",
			engineMay: true,
		},
		{
			name:      "agent_failed",
			script:    "#!/bin/sh\necho 'falha simulada' >&2\nexit 1\n",
			wantFrag:  "falhou",
			engineMay: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newCICycleFixture(t, "run-ci-fallback-"+tc.name, MergeModeManual, tc.script)
			if tc.ciErr != nil {
				f.pipeline.CI = &fakeCIProvider{err: tc.ciErr}
			}
			result, err := f.pipeline.PollDelivery(context.Background(), f.run.ID)
			if err != nil {
				t.Fatalf("PollDelivery: %v", err)
			}
			if result.Result != DeliveryPollNeedsDecision || strings.TrimSpace(result.Reason) == "" {
				t.Fatalf("resultado = %+v", result)
			}
			loaded := f.reload(t)
			view := DeriveDeliveryStateView(loaded)
			if loaded.Delivery.Status != DeliveryStatusNeedsDecision || view == nil || view.Owner != DeliveryOwnerHuman ||
				strings.TrimSpace(view.Reason) == "" || view.WorktreeInUse || view.WorktreeReason != "" {
				t.Fatalf("delivery = %+v view=%+v", loaded.Delivery, view)
			}
			lower := strings.ToLower(view.Reason)
			if !strings.Contains(lower, strings.ToLower(tc.wantFrag)) {
				t.Fatalf("reason = %q; esperado conter %q", view.Reason, tc.wantFrag)
			}
			if strings.Contains(lower, "pausada") || strings.Contains(lower, "aguardando humano") {
				t.Fatalf("reason genérico: %q", view.Reason)
			}
			// Passagem seguinte sem novidade mantém needs_decision, sem engine.
			beforeEvents := len(readCIFixEvents(t, f.cfg.Root, f.run.ID))
			beforeCICalls := len(f.pipeline.CI.(*fakeCIProvider).requests())
			second, err := f.pipeline.PollDelivery(context.Background(), f.run.ID)
			if err != nil {
				t.Fatalf("segunda passagem: %v", err)
			}
			if second.Result != DeliveryPollNeedsDecision {
				t.Fatalf("segunda passagem = %+v", second)
			}
			if len(f.pipeline.CI.(*fakeCIProvider).requests()) != beforeCICalls {
				t.Fatal("passagem sem novidade não pode reler log/engine")
			}
			afterEvents := readCIFixEvents(t, f.cfg.Root, f.run.ID)
			for _, ev := range afterEvents[beforeEvents:] {
				name, _ := ev["name"].(string)
				if strings.HasPrefix(name, "delivery.state.") || name == "delivery.status" || name == "ci.fix." {
					t.Fatalf("passagem sem novidade emitiu evento %s: %+v", name, ev)
				}
			}
			reloaded := f.reload(t)
			if reloaded.Delivery.Status != DeliveryStatusNeedsDecision || reloaded.Delivery.Reason != loaded.Delivery.Reason ||
				!reloaded.Delivery.StartedAt.Equal(loaded.Delivery.StartedAt) {
				t.Fatalf("passagem sem novidade alterou delivery: %+v -> %+v", loaded.Delivery, reloaded.Delivery)
			}
			// Cobre o caminho de erro genérico/pausa sem deixar worktree preso.
			if tc.name == "agent_failed" && !errors.Is(f.pipeline.CI.(*fakeCIProvider).err, ci.ErrPermanent) {
				if reloaded.Delivery.WorktreeInUse {
					t.Fatalf("worktree_in_use preso: %+v", reloaded.Delivery)
				}
			}
		})
	}
}

func TestCIFixFallbackNeedsDecisionRestoresReviewRound(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		ciErr  error
		script string
	}{
		{
			name:  "permanent",
			ciErr: ci.ErrPermanent,
		},
		{
			name:   "needs_clarification",
			script: "#!/bin/sh\nprintf 'DECISION: NEEDS_CLARIFICATION\\nDETAILS: ambíguo\\n'\n",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newCICycleFixture(t, "run-ci-round-"+tc.name, MergeModeManual, tc.script)
			if tc.ciErr != nil {
				f.pipeline.CI = &fakeCIProvider{err: tc.ciErr}
			}
			run := f.reload(t)
			run.Delivery.Status = DeliveryStatusAwaitingReview
			run.Delivery.Round = 2
			run.Delivery.ReviewOrigin = ReviewOriginExternal
			if err := SaveRun(f.cfg, run); err != nil {
				t.Fatal(err)
			}
			result, err := f.pipeline.PollDelivery(context.Background(), f.run.ID)
			if err != nil {
				t.Fatalf("PollDelivery: %v", err)
			}
			if result.Result != DeliveryPollNeedsDecision {
				t.Fatalf("resultado = %+v", result)
			}
			loaded := f.reload(t)
			if loaded.Delivery.Status != DeliveryStatusNeedsDecision || loaded.Delivery.Round != 2 ||
				loaded.Delivery.ReviewOrigin != ReviewOriginExternal || loaded.Delivery.DecisionBlocker != DecisionBlockerCI {
				t.Fatalf("needs_decision = %+v", loaded.Delivery)
			}
			started := deliveryTransitionEvent(t, f.cfg, f.run.ID, "delivery.state.started", DeliveryStatusRemediating, DeliveryStatusNeedsDecision, 2)
			if started["owner"] != DeliveryOwnerHuman || started["review_origin"] != ReviewOriginExternal ||
				started["worktree_in_use"] != false || started["worktree_reason"] != "" {
				t.Fatalf("started needs_decision = %+v", started)
			}
		})
	}
}

func TestCIFixHumanDecisionRetakesRemediation(t *testing.T) {
	t.Parallel()
	script := `#!/bin/sh
printf 'correção ci\n' >> ci-fix.txt
printf 'DECISION: FIX_CODE\nCOMMIT: fix(ci): corrige check\n'
`
	f := newCICycleFixture(t, "run-ci-human-decision", MergeModeManual, script)
	f.cfg.Delivery.MaxCIFixRounds = 1
	run := f.reload(t)
	run.CIFix = &CIFixState{Rounds: 1}
	if err := SaveRun(f.cfg, run); err != nil {
		t.Fatal(err)
	}
	first, err := f.pipeline.PollDelivery(context.Background(), f.run.ID)
	if err != nil {
		t.Fatalf("primeira PollDelivery: %v", err)
	}
	if first.Result != DeliveryPollNeedsDecision {
		t.Fatalf("primeira passagem = %+v", first)
	}
	loaded := f.reload(t)
	if loaded.Delivery.Status != DeliveryStatusNeedsDecision || loaded.CIFix == nil || loaded.CIFix.LastError == "" {
		t.Fatalf("delivery = %+v cifix=%+v", loaded.Delivery, loaded.CIFix)
	}
	// Decisão humana de CI limpa Rounds/LastError; passagem retoma remediation.
	loaded.CIFix.Rounds = 0
	loaded.CIFix.LastError = ""
	if err := SaveRun(f.cfg, loaded); err != nil {
		t.Fatal(err)
	}
	second, err := f.pipeline.PollDelivery(context.Background(), f.run.ID)
	if err != nil {
		t.Fatalf("segunda PollDelivery: %v", err)
	}
	if second.Result != DeliveryPollChanged {
		t.Fatalf("segunda passagem = %+v", second)
	}
	loaded = f.reload(t)
	if loaded.Delivery.Status != DeliveryStatusWaitingCI || loaded.Delivery.WorktreeInUse || loaded.CIFix.Rounds != 1 {
		t.Fatalf("estado após decisão humana = %+v cifix=%+v", loaded.Delivery, loaded.CIFix)
	}
	statuses := deliveryStateStartedStatuses(t, f.cfg, f.run.ID)
	if !containsSubsequence(statuses, []string{DeliveryStatusNeedsDecision, DeliveryStatusRemediating, DeliveryStatusWaitingCI}) {
		t.Fatalf("sequência = %v", statuses)
	}
}

func TestCIFixPauseDuringRemediationRestoresPreviousState(t *testing.T) {
	t.Parallel()
	script := `#!/bin/sh
printf 'correção ci\n' >> ci-fix.txt
printf 'DECISION: FIX_CODE\nCOMMIT: fix(ci): corrige check\n'
`
	f := newCICycleFixture(t, "run-ci-pause", MergeModeManual, script)
	runDir := filepath.Join(f.cfg.RunsDir(), f.run.ID)
	f.stub.StatusFn = func(context.Context, *RunState) (prStatus, error) {
		if err := os.WriteFile(filepath.Join(runDir, PauseMarker), []byte("pause\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		return prStatus{
			State: "OPEN", Mergeable: "MERGEABLE", ReviewDecision: "APPROVED",
			StatusChecks: []prCheck{{Name: "verify", Status: "COMPLETED", Conclusion: "FAILURE"}},
		}, nil
	}
	result, err := f.pipeline.PollDelivery(context.Background(), f.run.ID)
	if err != nil {
		t.Fatalf("PollDelivery: %v", err)
	}
	if !result.Skipped {
		t.Fatalf("resultado = %+v; esperado skipped por pausa", result)
	}
	loaded := f.reload(t)
	if loaded.Delivery.Status != DeliveryStatusAwaitingReview || loaded.Delivery.WorktreeInUse ||
		loaded.Delivery.WorktreeReason != "" {
		t.Fatalf("pausa deixou delivery preso: %+v", loaded.Delivery)
	}
}

func TestCIFixPreservesReviewRoundOnExit(t *testing.T) {
	t.Parallel()
	script := `#!/bin/sh
printf 'correção ci\n' >> ci-fix.txt
printf 'DECISION: FIX_CODE\nCOMMIT: fix(ci): corrige check\n'
`
	cases := []struct {
		name       string
		round      int
		ciErr      error
		wantStatus string
		wantResult string
	}{
		{"waiting_ci round 0", 0, nil, DeliveryStatusWaitingCI, DeliveryPollChanged},
		{"waiting_ci round 2", 2, nil, DeliveryStatusWaitingCI, DeliveryPollChanged},
		{"needs_decision round 0", 0, ci.ErrPermanent, DeliveryStatusNeedsDecision, DeliveryPollNeedsDecision},
		{"needs_decision round 2", 2, ci.ErrPermanent, DeliveryStatusNeedsDecision, DeliveryPollNeedsDecision},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			runID := "run-ci-round-" + strings.ReplaceAll(tc.name, " ", "-")
			f := newCICycleFixture(t, runID, MergeModeManual, script)
			if tc.ciErr != nil {
				f.pipeline.CI = &fakeCIProvider{err: tc.ciErr}
			}
			run := f.reload(t)
			run.Delivery.Round = tc.round
			if err := SaveRun(f.cfg, run); err != nil {
				t.Fatal(err)
			}
			result, err := f.pipeline.PollDelivery(context.Background(), f.run.ID)
			if err != nil {
				t.Fatalf("PollDelivery: %v", err)
			}
			if result.Result != tc.wantResult {
				t.Fatalf("resultado = %+v; esperado %s", result, tc.wantResult)
			}
			loaded := f.reload(t)
			if loaded.Delivery.Status != tc.wantStatus || loaded.Delivery.Round != tc.round {
				t.Fatalf("delivery = %+v; esperado status=%s round=%d", loaded.Delivery, tc.wantStatus, tc.round)
			}
			if tc.wantStatus == DeliveryStatusNeedsDecision && loaded.Delivery.DecisionBlocker != DecisionBlockerCI {
				t.Fatalf("DecisionBlocker = %q; esperado %q", loaded.Delivery.DecisionBlocker, DecisionBlockerCI)
			}
		})
	}
}

func TestCIFixNetworkTransientReturnsWaitingCIAndRetries(t *testing.T) {
	t.Parallel()
	script := `#!/bin/sh
printf 'correção ci
' >> ci-fix.txt
printf 'DECISION: FIX_CODE
COMMIT: fix(ci): corrige check
'
`
	f := newCICycleFixture(t, "run-ci-network-transient", MergeModeManual, script)
	f.pipeline.CI = &fakeCIProvider{err: &netcheck.TransientError{
		Op:     "ci.log",
		Detail: "connection reset",
		Err:    errors.New("connection reset"),
	}}

	first, err := f.pipeline.PollDelivery(context.Background(), f.run.ID)
	if err != nil {
		t.Fatalf("primeira passagem: %v", err)
	}
	if first.Result != DeliveryPollChecksPending {
		t.Fatalf("primeira passagem = %+v, esperado checks_pending", first)
	}
	loaded := f.reload(t)
	if loaded.Delivery.Status != DeliveryStatusWaitingCI || loaded.Delivery.WorktreeInUse {
		t.Fatalf("delivery após erro de rede = %+v", loaded.Delivery)
	}
	if loaded.CIFix == nil || strings.TrimSpace(loaded.CIFix.LastError) != "" {
		t.Fatalf("CIFix.LastError deveria estar limpo: %+v", loaded.CIFix)
	}
	if containsSubsequence(deliveryStateStartedStatuses(t, f.cfg, f.run.ID), []string{DeliveryStatusNeedsDecision}) {
		t.Fatal("erro de rede não deveria levar a needs_decision")
	}

	provider := f.pipeline.CI.(*fakeCIProvider)
	provider.err = nil
	provider.result = ci.LogResult{
		Log:      "verify falhou\n",
		Metadata: ci.LogMetadata{Provider: "github", Check: "verify", Conclusion: "FAILURE"},
	}
	second, err := f.pipeline.PollDelivery(context.Background(), f.run.ID)
	if err != nil {
		t.Fatalf("segunda passagem: %v", err)
	}
	if second.Result != DeliveryPollChanged {
		t.Fatalf("segunda passagem = %+v, esperado changed", second)
	}
	loaded = f.reload(t)
	if loaded.CIFix == nil || loaded.CIFix.Rounds != 1 {
		t.Fatalf("remediação não retomou: %+v", loaded.CIFix)
	}
	if loaded.Delivery.Status != DeliveryStatusWaitingCI {
		t.Fatalf("delivery final = %+v", loaded.Delivery)
	}
}
