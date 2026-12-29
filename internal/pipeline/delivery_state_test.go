package pipeline

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/source"
)

func TestDeriveDeliveryStateViewOwnersAndLegacy(t *testing.T) {
	t.Parallel()
	cases := []struct {
		status       string
		wantStatus   string
		wantOwner    string
		wantWorktree bool
	}{
		{DeliveryStatusAwaitingReview, DeliveryStatusAwaitingReview, DeliveryOwnerReviewer, false},
		{DeliveryStatusFixing, DeliveryStatusFixing, DeliveryOwnerAIW, true},
		{DeliveryStatusAnswering, DeliveryStatusAnswering, DeliveryOwnerAIW, true},
		{DeliveryStatusWaitingCI, DeliveryStatusWaitingCI, DeliveryOwnerCI, false},
		{DeliveryStatusRemediating, DeliveryStatusRemediating, DeliveryOwnerAIW, true},
		{DeliveryStatusSyncing, DeliveryStatusSyncing, DeliveryOwnerAIW, true},
		{DeliveryStatusResolvingConflict, DeliveryStatusResolvingConflict, DeliveryOwnerAIW, true},
		{DeliveryStatusMerging, DeliveryStatusMerging, DeliveryOwnerAIW, true},
		{DeliveryStatusNeedsDecision, DeliveryStatusNeedsDecision, DeliveryOwnerHuman, false},
		{DeliveryStatusReadyToMerge, DeliveryStatusReadyToMerge, DeliveryOwnerHuman, false},
		{DeliveryStatusManualReview, DeliveryStatusAwaitingReview, DeliveryOwnerReviewer, false},
		{DeliveryStatusPRReview, DeliveryStatusAwaitingReview, DeliveryOwnerReviewer, false},
		{DeliveryStatusAutoMergeEnabled, DeliveryStatusAutoMergeEnabled, DeliveryOwnerCI, false},
		{DeliveryStatusMerged, DeliveryStatusMerged, "", false},
	}
	for _, tc := range cases {
		run := &RunState{
			DeliveryMode: DeliveryModePR,
			PRURL:        "https://github.com/o/r/pull/1",
			Delivery:     &DeliveryState{Kind: "pull_request", Status: tc.status, Round: 2, ReviewOrigin: ReviewOriginExternal},
		}
		view := DeriveDeliveryStateView(run)
		if view == nil {
			t.Fatalf("%s: view nil", tc.status)
		}
		if view.Status != tc.wantStatus || view.Owner != tc.wantOwner {
			t.Fatalf("%s: view=%+v", tc.status, view)
		}
		if view.WorktreeInUse != tc.wantWorktree {
			t.Fatalf("%s: worktree_in_use=%v, esperado %v", tc.status, view.WorktreeInUse, tc.wantWorktree)
		}
		if tc.wantWorktree && (strings.TrimSpace(view.WorktreeReason) == "" || strings.TrimSpace(view.Reason) == "") {
			t.Fatalf("%s: motivo vazio: %+v", tc.status, view)
		}
	}

	legacy := &RunState{
		DeliveryMode:   DeliveryModePR,
		PRURL:          "https://github.com/o/r/pull/1",
		Delivery:       &DeliveryState{Kind: "pull_request", Status: DeliveryStatusManualReview},
		ExternalReview: &ExternalReviewState{Rounds: 2},
	}
	view := DeriveDeliveryStateView(legacy)
	if view.Status != DeliveryStatusAwaitingReview || view.Owner != DeliveryOwnerReviewer || view.ReviewOrigin != ReviewOriginExternal {
		t.Fatalf("legado manual_review PR = %+v", view)
	}
	legacy.ExternalReview.PendingDecision = []string{"c1"}
	view = DeriveDeliveryStateView(legacy)
	if view.Status != DeliveryStatusNeedsDecision || view.Owner != DeliveryOwnerHuman || view.Reason == "" {
		t.Fatalf("legado manual_review com pending = %+v", view)
	}

	legacyPR := &RunState{
		DeliveryMode:   DeliveryModePR,
		PRURL:          "https://github.com/o/r/pull/1",
		Delivery:       &DeliveryState{Kind: "pull_request", Status: DeliveryStatusPRReview},
		ExternalReview: &ExternalReviewState{Rounds: 1},
	}
	view = DeriveDeliveryStateView(legacyPR)
	if view.Status != DeliveryStatusAwaitingReview || view.Owner != DeliveryOwnerReviewer {
		t.Fatalf("legado pr_review PR = %+v", view)
	}
	legacyPR.ExternalReview.PendingDecision = []string{"c1"}
	view = DeriveDeliveryStateView(legacyPR)
	if view.Status != DeliveryStatusNeedsDecision || view.Owner != DeliveryOwnerHuman || view.Reason == "" {
		t.Fatalf("legado pr_review com pending = %+v", view)
	}
	local := &RunState{
		DeliveryMode: DeliveryModeLocal,
		Delivery:     &DeliveryState{Kind: "local", Status: DeliveryStatusManualReview},
	}
	view = DeriveDeliveryStateView(local)
	if view.Status != DeliveryStatusManualReview || view.Owner != DeliveryOwnerHuman {
		t.Fatalf("local manual_review = %+v", view)
	}
}

func TestTransitionDeliveryStatePersistsAndNoOp(t *testing.T) {
	t.Parallel()
	cfg := &config.Config{Root: t.TempDir()}
	run := &RunState{
		ID:           "run-transition",
		DeliveryMode: DeliveryModePR,
		PRURL:        "https://github.com/o/r/pull/1",
		Status:       "paused",
		Delivery:     &DeliveryState{Provider: "github", Kind: "pull_request", Status: DeliveryStatusAwaitingReview, Round: 0},
	}
	if err := SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	p := New(cfg)
	started := time.Now().UTC()
	changed := p.transitionDeliveryState(run, DeliveryTransition{
		Status:         DeliveryStatusFixing,
		Round:          2,
		ReviewOrigin:   ReviewOriginExternal,
		Reason:         "corretor corrigindo feedback de review",
		WorktreeInUse:  true,
		WorktreeReason: "corretor corrigindo feedback de review",
	})
	if !changed {
		t.Fatal("transição deveria ocorrer")
	}
	loaded, err := LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	d := loaded.Delivery
	if d.Status != DeliveryStatusFixing || d.Round != 2 || d.ReviewOrigin != ReviewOriginExternal ||
		!d.WorktreeInUse || d.WorktreeReason == "" || d.Reason == "" || d.StartedAt.IsZero() {
		t.Fatalf("delivery persistido = %+v", d)
	}
	if d.StartedAt.Before(started.Add(-time.Second)) {
		t.Fatalf("started_at deveria ser UTC atual: %v", d.StartedAt)
	}
	firstStartedAt := d.StartedAt
	eventsBefore := readCIFixEvents(t, cfg.Root, run.ID)
	countState := func(events []map[string]any, name string) int {
		n := 0
		for _, ev := range events {
			if ev["name"] == name {
				n++
			}
		}
		return n
	}
	if countState(eventsBefore, "delivery.state.ended") != 1 || countState(eventsBefore, "delivery.state.started") != 1 {
		t.Fatalf("eventos de transição ausentes: %+v", eventsBefore)
	}
	// Mesmo estado é no-op total.
	if p.transitionDeliveryState(run, DeliveryTransition{
		Status: DeliveryStatusFixing, Round: 9, Reason: "outro", WorktreeReason: "outro",
	}) {
		t.Fatal("mesmo estado deveria ser no-op")
	}
	eventsAfter := readCIFixEvents(t, cfg.Root, run.ID)
	if len(eventsAfter) != len(eventsBefore) {
		t.Fatalf("no-op emitiu eventos: antes=%d depois=%d", len(eventsBefore), len(eventsAfter))
	}
	loaded, _ = LoadRun(cfg, run.ID)
	if !loaded.Delivery.StartedAt.Equal(firstStartedAt) || loaded.Delivery.Round != 2 || loaded.Delivery.Reason != "corretor corrigindo feedback de review" {
		t.Fatalf("no-op alterou metadados: %+v", loaded.Delivery)
	}
	// Sair do estado ativo limpa worktree.
	p.transitionDeliveryState(run, DeliveryTransition{Status: DeliveryStatusWaitingCI, Round: 2, Reason: "aguardando CI"})
	loaded, _ = LoadRun(cfg, run.ID)
	if loaded.Delivery.WorktreeInUse || loaded.Delivery.WorktreeReason != "" || loaded.Delivery.ReviewOrigin != ReviewOriginExternal {
		t.Fatalf("saída do estado ativo = %+v", loaded.Delivery)
	}
	if got := validateDeliveryStateTransitions(t, cfg, run.ID); got != 2 {
		t.Fatalf("transições validadas = %d, esperado 2", got)
	}
}

func TestTransitionDeliveryStateReviewOriginInternal(t *testing.T) {
	t.Parallel()
	cfg := &config.Config{Root: t.TempDir()}
	run := &RunState{
		ID:           "run-origin-internal",
		DeliveryMode: DeliveryModePR,
		PRURL:        "https://github.com/o/r/pull/1",
		Status:       "paused",
		Delivery: &DeliveryState{
			Provider: "github", Kind: "pull_request", Status: DeliveryStatusAwaitingReview,
		},
	}
	if err := SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	p := New(cfg)

	// Rodada 1 com origem external.
	p.transitionDeliveryState(run, DeliveryTransition{
		Status:       DeliveryStatusFixing,
		Round:        1,
		ReviewOrigin: ReviewOriginExternal,
		Reason:       "corretor corrigindo feedback de review",
	})
	loaded, err := LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Delivery.ReviewOrigin != ReviewOriginExternal {
		t.Fatalf("rodada 1 origem = %q", loaded.Delivery.ReviewOrigin)
	}
	view := DeriveDeliveryStateView(loaded)
	if view == nil || view.ReviewOrigin != ReviewOriginExternal || view.Status != DeliveryStatusFixing || view.Round != 1 {
		t.Fatalf("view rodada 1 = %+v", view)
	}
	// A origem nunca cria estado próprio em delivery.status.
	for _, ev := range readCIFixEvents(t, cfg.Root, run.ID) {
		if ev["name"] == "delivery.status" && ev["status"] == ReviewOriginInternal {
			t.Fatalf("origem virou estado: %+v", ev)
		}
	}

	// Rodada 2 troca a origem para internal; deve persistir em run.json e na
	// visão derivada, sem criar estado próprio.
	p.transitionDeliveryState(run, DeliveryTransition{
		Status:       DeliveryStatusWaitingCI,
		Round:        1,
		ReviewOrigin: ReviewOriginExternal,
		Reason:       "aguardando CI",
	})
	p.transitionDeliveryState(run, DeliveryTransition{
		Status:       DeliveryStatusFixing,
		Round:        2,
		ReviewOrigin: ReviewOriginInternal,
		Reason:       "correção interna de review",
	})
	loaded, err = LoadRun(cfg, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Delivery.ReviewOrigin != ReviewOriginInternal || loaded.Delivery.Status != DeliveryStatusFixing || loaded.Delivery.Round != 2 {
		t.Fatalf("rodada 2 run.json = %+v", loaded.Delivery)
	}
	view = DeriveDeliveryStateView(loaded)
	if view == nil || view.ReviewOrigin != ReviewOriginInternal || view.Status != DeliveryStatusFixing ||
		view.Owner != DeliveryOwnerAIW || view.Round != 2 || !view.WorktreeInUse {
		t.Fatalf("view rodada 2 = %+v", view)
	}
	// Origem herdada na transição seguinte da mesma rodada.
	p.transitionDeliveryState(run, DeliveryTransition{
		Status: DeliveryStatusAnswering,
		Round:  2,
		Reason: "publicando respostas do review",
	})
	loaded, _ = LoadRun(cfg, run.ID)
	view = DeriveDeliveryStateView(loaded)
	if loaded.Delivery.ReviewOrigin != ReviewOriginInternal || view.ReviewOrigin != ReviewOriginInternal || view.Status != DeliveryStatusAnswering {
		t.Fatalf("origem herdada = %+v view=%+v", loaded.Delivery, view)
	}
	for _, ev := range readCIFixEvents(t, cfg.Root, run.ID) {
		if ev["name"] == "delivery.state.started" && ev["status"] == DeliveryStatusFixing &&
			ev["round"] == float64(2) && ev["review_origin"] != ReviewOriginInternal {
			t.Fatalf("evento da rodada internal = %+v", ev)
		}
		if (ev["name"] == "delivery.status" || ev["name"] == "delivery.state.started" || ev["name"] == "delivery.state.ended") &&
			(ev["status"] == ReviewOriginInternal || ev["status"] == ReviewOriginExternal) {
			t.Fatalf("origem emitida como estado: %+v", ev)
		}
	}
	validateDeliveryStateTransitions(t, cfg, run.ID)
}

func TestRestoreDeliverySnapshotPreservesDecisionBlockerAndHold(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		blocker string
		setup   func(*deliveryPollFixture)
		status  prStatus
	}{
		{
			name:    "ci",
			blocker: DecisionBlockerCI,
			setup: func(f *deliveryPollFixture) {
				f.cfg.Delivery.RequireCI = boolPtr(true)
				f.cfg.Delivery.RequiredChecks = []string{"verify"}
				f.run.CIFix = &CIFixState{LastError: "check verify falhou sem correção automática"}
			},
			status: prStatus{
				State: "OPEN", Mergeable: "MERGEABLE", ReviewDecision: "APPROVED",
				StatusChecks: []prCheck{{Name: "verify", Status: "COMPLETED", Conclusion: "FAILURE"}},
			},
		},
		{
			name:    "conflict",
			blocker: DecisionBlockerConflict,
			setup: func(f *deliveryPollFixture) {
				f.cfg.Delivery.ResolveConflicts = "off"
				f.run.Conflict = &ConflictState{Status: "paused", LastError: "PR com conflito de merge"}
			},
			status: prStatus{State: "OPEN", Mergeable: "CONFLICTING", ReviewDecision: "APPROVED"},
		},
		{
			name:    "sync",
			blocker: DecisionBlockerSync,
			setup: func(f *deliveryPollFixture) {
				f.run.BranchSync = &BranchSyncState{Status: "failed", LastError: "testes falharam após sincronizar a base"}
			},
			status: prStatus{State: "OPEN", Mergeable: "MERGEABLE", ReviewDecision: "APPROVED"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newManualDeliveryPollFixture(t, "run-restore-blocker-"+tc.name)
			f.cfg.Delivery.RequireCI = boolPtr(false)
			tc.setup(f)
			f.run.Delivery.Status = DeliveryStatusNeedsDecision
			f.run.Delivery.Round = 2
			f.run.Delivery.Reason = "bloqueio " + tc.name
			f.run.Delivery.DecisionBlocker = tc.blocker
			if err := SaveRun(f.cfg, f.run); err != nil {
				t.Fatal(err)
			}
			run := f.reload(t)
			snapshot := snapshotDeliveryState(run)
			if snapshot == nil || snapshot.DecisionBlocker != tc.blocker {
				t.Fatalf("snapshot = %+v", snapshot)
			}
			f.pipeline.transitionDeliveryState(run, DeliveryTransition{
				Status:         DeliveryStatusFixing,
				Round:          2,
				Reason:         "trabalho ativo interrompido",
				WorktreeInUse:  true,
				WorktreeReason: "trabalho ativo interrompido",
			})
			f.pipeline.restoreDeliveryStateIfPaused(run, snapshot, ErrPauseRequested)
			loaded := f.reload(t)
			if loaded.Delivery.Status != DeliveryStatusNeedsDecision ||
				loaded.Delivery.DecisionBlocker != tc.blocker ||
				loaded.Delivery.Round != 2 || loaded.Delivery.WorktreeInUse ||
				loaded.Delivery.WorktreeReason != "" {
				t.Fatalf("snapshot restaurado = %+v", loaded.Delivery)
			}
			f.stub.Status = tc.status
			beforeEvents := len(readCIFixEvents(t, f.cfg.Root, f.run.ID))
			result, err := f.pipeline.PollDelivery(context.Background(), f.run.ID)
			if err != nil {
				t.Fatalf("PollDelivery: %v", err)
			}
			if result.Result != DeliveryPollNeedsDecision || result.Reason == "" {
				t.Fatalf("passagem seguinte = %+v", result)
			}
			after := f.reload(t)
			if after.Delivery.Status != DeliveryStatusNeedsDecision ||
				after.Delivery.DecisionBlocker != tc.blocker ||
				after.Delivery.Round != 2 || !after.Delivery.StartedAt.Equal(loaded.Delivery.StartedAt) ||
				after.Delivery.Reason != loaded.Delivery.Reason || after.Delivery.WorktreeInUse {
				t.Fatalf("hold alterou delivery: %+v", after.Delivery)
			}
			for _, ev := range readCIFixEvents(t, f.cfg.Root, f.run.ID)[beforeEvents:] {
				name, _ := ev["name"].(string)
				if strings.HasPrefix(name, "delivery.state.") || name == "delivery.status" {
					t.Fatalf("hold em needs_decision emitiu evento %s: %+v", name, ev)
				}
			}
			validateDeliveryStateTransitions(t, f.cfg, f.run.ID)
		})
	}
}

func TestDeliveryStateLegacyJSONLoads(t *testing.T) {
	t.Parallel()
	data := []byte(`{"id":"legacy","status":"paused","stage":"deliver","delivery_mode":"pr","pr_url":"https://github.com/o/r/pull/1","delivery":{"provider":"github","kind":"pull_request","status":"manual_review"}}`)
	var run RunState
	if err := json.Unmarshal(data, &run); err != nil {
		t.Fatalf("run antiga não carregou: %v", err)
	}
	view := DeriveDeliveryStateView(&run)
	if view == nil || view.Status != DeliveryStatusAwaitingReview || view.Owner != DeliveryOwnerReviewer {
		t.Fatalf("alias legado = %+v", view)
	}

	prLegacy := []byte(`{"id":"legacy-pr","status":"paused","stage":"deliver","delivery_mode":"pr","pr_url":"https://github.com/o/r/pull/2","delivery":{"provider":"github","kind":"pull_request","status":"pr_review"}}`)
	var runPR RunState
	if err := json.Unmarshal(prLegacy, &runPR); err != nil {
		t.Fatalf("run antiga pr_review não carregou: %v", err)
	}
	if got := NormalizeDeliveryStatus(&runPR); got != DeliveryStatusAwaitingReview {
		t.Fatalf("normalização pr_review = %q", got)
	}
	view = DeriveDeliveryStateView(&runPR)
	if view == nil || view.Status != DeliveryStatusAwaitingReview || view.Owner != DeliveryOwnerReviewer {
		t.Fatalf("alias legado pr_review = %+v", view)
	}
}

func TestNormalizeDeliveryStatus(t *testing.T) {
	t.Parallel()
	prBase := func(status string) *RunState {
		return &RunState{
			DeliveryMode: DeliveryModePR,
			PRURL:        "https://github.com/o/r/pull/1",
			Delivery:     &DeliveryState{Kind: "pull_request", Status: status},
		}
	}
	local := &RunState{
		DeliveryMode: DeliveryModeLocal,
		Delivery:     &DeliveryState{Kind: "local", Status: DeliveryStatusManualReview},
	}
	cases := []struct {
		name string
		run  *RunState
		want string
	}{
		{name: "pr pr_review", run: prBase(DeliveryStatusPRReview), want: DeliveryStatusAwaitingReview},
		{name: "pr manual_review", run: prBase(DeliveryStatusManualReview), want: DeliveryStatusAwaitingReview},
		{name: "pr awaiting_review", run: prBase(DeliveryStatusAwaitingReview), want: DeliveryStatusAwaitingReview},
		{name: "local manual_review", run: local, want: DeliveryStatusManualReview},
		{name: "nil run", run: nil, want: ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := NormalizeDeliveryStatus(tc.run); got != tc.want {
				t.Fatalf("NormalizeDeliveryStatus = %q, esperado %q", got, tc.want)
			}
		})
	}
	for _, status := range []string{DeliveryStatusPRReview, DeliveryStatusManualReview} {
		t.Run(status+"/pending", func(t *testing.T) {
			run := prBase(status)
			run.ExternalReview = &ExternalReviewState{PendingDecision: []string{"c1"}}
			if got := NormalizeDeliveryStatus(run); got != DeliveryStatusNeedsDecision {
				t.Fatalf("NormalizeDeliveryStatus com pending = %q, esperado needs_decision", got)
			}
		})
	}
	nonPR := &RunState{
		Delivery: &DeliveryState{Kind: "local", Status: DeliveryStatusPRReview},
	}
	if got := NormalizeDeliveryStatus(nonPR); got != DeliveryStatusPRReview {
		t.Fatalf("não-PR pr_review não deveria normalizar: %q", got)
	}
}

func eventIntField(t *testing.T, ev map[string]any, field string) int {
	t.Helper()
	v, ok := ev[field].(float64)
	if !ok {
		t.Fatalf("evento %v sem campo numérico %s: %+v", ev["name"], field, ev)
	}
	return int(v)
}

// validateDeliveryStateTransitions confere, para cada transição emitida, o trio
// delivery.state.ended -> delivery.status -> delivery.state.started e seus
// metadados (status, previous_status/next_status, round, review_origin, owner,
// started_at/ended_at, reason, worktree_in_use/worktree_reason).
func validateDeliveryStateTransitions(t *testing.T, cfg *config.Config, runID string) int {
	t.Helper()
	events := readCIFixEvents(t, cfg.Root, runID)
	transitions := 0
	for i := 0; i < len(events); i++ {
		ev := events[i]
		if ev["name"] != "delivery.state.ended" {
			continue
		}
		if i+2 >= len(events) || events[i+1]["name"] != "delivery.status" || events[i+2]["name"] != "delivery.state.started" {
			t.Fatalf("transição incompleta após ended: %+v", ev)
		}
		statusEv := events[i+1]
		started := events[i+2]
		from, _ := ev["status"].(string)
		to, _ := ev["next_status"].(string)
		if from == "" || to == "" || from == to {
			t.Fatalf("ended inválido: %+v", ev)
		}
		if statusEv["status"] != to || statusEv["previous_status"] != from {
			t.Fatalf("delivery.status inconsistente: %+v (transição %s -> %s)", statusEv, from, to)
		}
		if started["status"] != to || started["previous_status"] != from {
			t.Fatalf("delivery.state.started inconsistente: %+v (transição %s -> %s)", started, from, to)
		}
		if ev["owner"] != DeliveryOwner(from) || started["owner"] != DeliveryOwner(to) {
			t.Fatalf("owner inconsistente: ended=%+v started=%+v", ev, started)
		}
		if eventIntField(t, ev, "round") < 0 || eventIntField(t, started, "round") < 0 {
			t.Fatalf("round inválido: ended=%+v started=%+v", ev, started)
		}
		if ev["worktree_in_use"] != IsActiveDeliveryStatus(from) || started["worktree_in_use"] != IsActiveDeliveryStatus(to) {
			t.Fatalf("worktree_in_use inconsistente: ended=%+v started=%+v", ev, started)
		}
		checkWorktreeReason := func(state map[string]any, status string) {
			t.Helper()
			reason, ok := state["worktree_reason"].(string)
			if !ok {
				t.Fatalf("evento sem worktree_reason: %+v", state)
			}
			if IsActiveDeliveryStatus(status) && strings.TrimSpace(reason) == "" {
				t.Fatalf("estado ativo sem worktree_reason: %+v", state)
			}
			if !IsActiveDeliveryStatus(status) && reason != "" {
				t.Fatalf("estado inativo com worktree_reason: %+v", state)
			}
		}
		checkWorktreeReason(ev, from)
		checkWorktreeReason(started, to)
		if _, ok := ev["reason"].(string); !ok {
			t.Fatalf("ended sem reason: %+v", ev)
		}
		if reason, ok := started["reason"].(string); !ok || strings.TrimSpace(reason) == "" {
			t.Fatalf("started sem reason curto: %+v", started)
		}
		for _, state := range []map[string]any{ev, started} {
			if raw, ok := state["review_origin"]; ok {
				if s, _ := raw.(string); strings.TrimSpace(s) == "" {
					t.Fatalf("review_origin vazio: %+v", state)
				}
			}
		}
		endedAt, _ := ev["ended_at"].(string)
		if _, err := time.Parse(time.RFC3339Nano, endedAt); err != nil {
			t.Fatalf("ended_at inválido em %+v: %v", ev, err)
		}
		startedAt, _ := started["started_at"].(string)
		if _, err := time.Parse(time.RFC3339Nano, startedAt); err != nil {
			t.Fatalf("started_at inválido em %+v: %v", started, err)
		}
		transitions++
	}
	if transitions == 0 {
		t.Fatal("nenhuma transição delivery.state.ended encontrada")
	}
	return transitions
}

func deliveryTransitionEvent(t *testing.T, cfg *config.Config, runID, name, from, to string, round int) map[string]any {
	t.Helper()
	for _, ev := range readCIFixEvents(t, cfg.Root, runID) {
		if ev["name"] != name {
			continue
		}
		expectedStatus := from
		if name == "delivery.state.started" {
			expectedStatus = to
		}
		if ev["status"] != expectedStatus {
			continue
		}
		if name == "delivery.state.ended" {
			if ev["next_status"] != to {
				continue
			}
		} else if ev["previous_status"] != from {
			continue
		}
		if round >= 0 && eventIntField(t, ev, "round") != round {
			continue
		}
		return ev
	}
	t.Fatalf("evento %s %s->%s round=%d ausente", name, from, to, round)
	return nil
}

func deliveryStateStartedStatuses(t *testing.T, cfg *config.Config, runID string) []string {
	t.Helper()
	var statuses []string
	for _, ev := range readCIFixEvents(t, cfg.Root, runID) {
		if ev["name"] != "delivery.state.started" {
			continue
		}
		if status, _ := ev["status"].(string); status != "" {
			statuses = append(statuses, status)
		}
	}
	return statuses
}

func TestExternalReviewFixedCycleStatesAndRound(t *testing.T) {
	installReReviewGH(t, 0)
	f := newHoldFixture(t, MergeModeManual, "run-state-fixed-cycle")
	// Estado de repouso novo (não legado manual_review).
	run := f.reload(t)
	run.Delivery.Status = DeliveryStatusAwaitingReview
	if err := SaveRun(f.cfg, run); err != nil {
		t.Fatal(err)
	}
	f.reviewer.review.Decision = "APPROVED"
	f.reviewer.review.Feedback = []source.PullRequestFeedback{reviewItem("review:R1")}
	f.verdict(t, "DECISION: FIXED", "COMMIT: fix: ajuste", "ITEM_REPLY: review:R1 | FIXED | ajustado")
	result := f.poll(t)
	if result.Result != DeliveryPollChanged {
		t.Fatalf("poll = %+v", result)
	}
	loaded := f.reload(t)
	if loaded.Delivery.Status != DeliveryStatusWaitingCI || loaded.Delivery.Round != 1 || loaded.Delivery.ReviewOrigin != ReviewOriginExternal {
		t.Fatalf("delivery = %+v", loaded.Delivery)
	}
	if loaded.Delivery.WorktreeInUse || loaded.Delivery.WorktreeReason != "" {
		t.Fatalf("waiting_ci não deveria usar worktree: %+v", loaded.Delivery)
	}
	statuses := deliveryStateStartedStatuses(t, f.cfg, f.run.ID)
	want := []string{DeliveryStatusFixing, DeliveryStatusAnswering, DeliveryStatusWaitingCI}
	if !containsSubsequence(statuses, want) {
		t.Fatalf("sequência = %v, esperado conter %v", statuses, want)
	}
	validateDeliveryStateTransitions(t, f.cfg, f.run.ID)
	// Mesma rodada N e origem nos eventos de fixing/answering/waiting_ci.
	startedFixing := deliveryTransitionEvent(t, f.cfg, f.run.ID, "delivery.state.started", DeliveryStatusAwaitingReview, DeliveryStatusFixing, 1)
	if startedFixing["owner"] != DeliveryOwnerAIW || startedFixing["review_origin"] != ReviewOriginExternal ||
		startedFixing["worktree_in_use"] != true || strings.TrimSpace(startedFixing["reason"].(string)) == "" {
		t.Fatalf("evento started fixing = %+v", startedFixing)
	}
	endedFixing := deliveryTransitionEvent(t, f.cfg, f.run.ID, "delivery.state.ended", DeliveryStatusFixing, DeliveryStatusAnswering, 1)
	if endedFixing["owner"] != DeliveryOwnerAIW || endedFixing["review_origin"] != ReviewOriginExternal ||
		endedFixing["worktree_in_use"] != true || strings.TrimSpace(endedFixing["worktree_reason"].(string)) == "" ||
		endedFixing["ended_at"] == nil {
		t.Fatalf("evento ended fixing = %+v", endedFixing)
	}
	startedAnswering := deliveryTransitionEvent(t, f.cfg, f.run.ID, "delivery.state.started", DeliveryStatusFixing, DeliveryStatusAnswering, 1)
	if startedAnswering["owner"] != DeliveryOwnerAIW || startedAnswering["review_origin"] != ReviewOriginExternal ||
		startedAnswering["worktree_in_use"] != true || strings.TrimSpace(startedAnswering["worktree_reason"].(string)) == "" {
		t.Fatalf("evento started answering = %+v", startedAnswering)
	}
	endedAnswering := deliveryTransitionEvent(t, f.cfg, f.run.ID, "delivery.state.ended", DeliveryStatusAnswering, DeliveryStatusWaitingCI, 1)
	if endedAnswering["owner"] != DeliveryOwnerAIW || endedAnswering["worktree_in_use"] != true ||
		endedAnswering["next_status"] != DeliveryStatusWaitingCI || endedAnswering["ended_at"] == nil {
		t.Fatalf("evento ended answering = %+v", endedAnswering)
	}
	startedWaiting := deliveryTransitionEvent(t, f.cfg, f.run.ID, "delivery.state.started", DeliveryStatusAnswering, DeliveryStatusWaitingCI, 1)
	if startedWaiting["owner"] != DeliveryOwnerCI || startedWaiting["review_origin"] != ReviewOriginExternal ||
		startedWaiting["worktree_in_use"] != false || startedWaiting["worktree_reason"] != "" {
		t.Fatalf("evento started waiting_ci = %+v", startedWaiting)
	}
	// Eventos de transição carregam round/origem/owner/worktree.
	for _, ev := range readCIFixEvents(t, f.cfg.Root, f.run.ID) {
		if ev["name"] == "delivery.state.started" && ev["status"] == DeliveryStatusFixing {
			if ev["owner"] != DeliveryOwnerAIW || ev["review_origin"] != ReviewOriginExternal || ev["worktree_in_use"] != true {
				t.Fatalf("evento fixing = %+v", ev)
			}
		}
		if ev["name"] == "external_review.round.started" || ev["name"] == "external_review.round.ended" {
			if ev["review_origin"] != ReviewOriginExternal {
				t.Fatalf("evento de rodada = %+v", ev)
			}
		}
		if ev["name"] == "external_review.round.ended" {
			if ev["round"] != float64(1) || ev["verdict"] != "FIXED" || ev["outcome"] != "fixed" {
				t.Fatalf("round.ended do sucesso = %+v", ev)
			}
		}
	}
	// A passagem seguinte, aprovada e verde, vai para ready_to_merge mantendo round 1.
	second := f.poll(t)
	if second.Result != DeliveryPollReadyToMerge {
		t.Fatalf("segunda passagem = %+v", second)
	}
	loaded = f.reload(t)
	if loaded.Delivery.Status != DeliveryStatusReadyToMerge || loaded.Delivery.Round != 1 || loaded.Delivery.WorktreeInUse {
		t.Fatalf("ready_to_merge = %+v", loaded.Delivery)
	}
	validateDeliveryStateTransitions(t, f.cfg, f.run.ID)
	rest := deliveryTransitionEvent(t, f.cfg, f.run.ID, "delivery.state.started", DeliveryStatusWaitingCI, DeliveryStatusReadyToMerge, 1)
	if rest["owner"] != DeliveryOwnerHuman || rest["review_origin"] != ReviewOriginExternal ||
		rest["worktree_in_use"] != false || strings.TrimSpace(rest["reason"].(string)) == "" {
		t.Fatalf("evento started ready_to_merge = %+v", rest)
	}
	endedWaiting := deliveryTransitionEvent(t, f.cfg, f.run.ID, "delivery.state.ended", DeliveryStatusWaitingCI, DeliveryStatusReadyToMerge, 1)
	if endedWaiting["owner"] != DeliveryOwnerCI || endedWaiting["worktree_in_use"] != false ||
		endedWaiting["next_status"] != DeliveryStatusReadyToMerge || endedWaiting["ended_at"] == nil {
		t.Fatalf("evento ended waiting_ci = %+v", endedWaiting)
	}
	// Feedback novo volta ao ciclo com rodada 2.
	f.reviewer.review.Feedback = []source.PullRequestFeedback{reviewItem("review:R2")}
	f.verdict(t, "DECISION: FIXED", "COMMIT: fix: ajuste 2", "ITEM_REPLY: review:R2 | FIXED | ajustado")
	third := f.poll(t)
	if third.Result != DeliveryPollChanged {
		t.Fatalf("terceira passagem = %+v", third)
	}
	loaded = f.reload(t)
	if loaded.Delivery.Status != DeliveryStatusWaitingCI || loaded.Delivery.Round != 2 || loaded.Delivery.ReviewOrigin != ReviewOriginExternal {
		t.Fatalf("rodada 2 = %+v", loaded.Delivery)
	}
	validateDeliveryStateTransitions(t, f.cfg, f.run.ID)
	startedRound2 := deliveryTransitionEvent(t, f.cfg, f.run.ID, "delivery.state.started", DeliveryStatusReadyToMerge, DeliveryStatusFixing, 2)
	if startedRound2["review_origin"] != ReviewOriginExternal || startedRound2["owner"] != DeliveryOwnerAIW {
		t.Fatalf("evento fixing rodada 2 = %+v", startedRound2)
	}
}

func TestNeedsDecisionNoNoveltyNoOpAndLimitEvents(t *testing.T) {
	f := newHoldFixture(t, MergeModeManual, "run-state-needs-decision")
	run := f.reload(t)
	run.Delivery.Status = DeliveryStatusAwaitingReview
	if err := SaveRun(f.cfg, run); err != nil {
		t.Fatal(err)
	}
	f.reviewer.review.Decision = "CHANGES_REQUESTED"
	f.reviewer.review.Feedback = []source.PullRequestFeedback{reviewItem("review:R1")}
	f.verdict(t, "DECISION: CONFLICT", "DETAILS: muda a spec")
	first := f.poll(t)
	if first.Result != DeliveryPollNeedsDecision {
		t.Fatalf("conflict poll = %+v", first)
	}
	loaded := f.reload(t)
	if loaded.Delivery.Status != DeliveryStatusNeedsDecision {
		t.Fatalf("delivery = %+v", loaded.Delivery)
	}
	view := DeriveDeliveryStateView(loaded)
	if view.Status != DeliveryStatusNeedsDecision || view.Owner != DeliveryOwnerHuman || view.Reason == "" {
		t.Fatalf("view = %+v", view)
	}
	startedAt := loaded.Delivery.StartedAt
	countStateEvents := func() int {
		n := 0
		for _, ev := range readCIFixEvents(t, f.cfg.Root, f.run.ID) {
			name, _ := ev["name"].(string)
			if strings.HasPrefix(name, "delivery.state.") || name == "delivery.status" ||
				strings.HasPrefix(name, "external_review.round.") {
				n++
			}
		}
		return n
	}
	eventsBefore := countStateEvents()
	statusBefore := loaded.Delivery.Status
	roundBefore := loaded.Delivery.Round
	reasonBefore := loaded.Delivery.Reason

	callsBefore := f.calls(t)
	second := f.poll(t)
	if second.Result != DeliveryPollNeedsDecision || second.Reason == "" {
		t.Fatalf("segunda passagem = %+v", second)
	}
	if f.calls(t) != callsBefore {
		t.Fatalf("passagem sem novidade chamou engine: %d -> %d", callsBefore, f.calls(t))
	}
	loaded = f.reload(t)
	if loaded.Delivery.Status != statusBefore || loaded.Delivery.Round != roundBefore ||
		!loaded.Delivery.StartedAt.Equal(startedAt) || loaded.Delivery.Reason != reasonBefore ||
		loaded.Delivery.WorktreeInUse {
		t.Fatalf("passagem sem novidade alterou estado: %+v", loaded.Delivery)
	}
	if countStateEvents() != eventsBefore {
		t.Fatal("passagem sem novidade emitiu eventos de transição/rodada novos")
	}

	// Limite: limite detectado antes do engine, sem fixing e sem incrementar rodada.
	limitF := newHoldFixture(t, MergeModeManual, "run-state-limit")
	limitRun := limitF.reload(t)
	limitRun.Delivery.Status = DeliveryStatusAwaitingReview
	limitRun.ExternalReview = &ExternalReviewState{Rounds: 1}
	if err := SaveRun(limitF.cfg, limitRun); err != nil {
		t.Fatal(err)
	}
	limitF.cfg.Delivery.MaxFixRounds = 1
	limitF.reviewer.review.Decision = "CHANGES_REQUESTED"
	limitF.reviewer.review.Feedback = []source.PullRequestFeedback{reviewItem("review:L1")}
	limitF.verdict(t, "DECISION: FIXED", "COMMIT: fix: x", "ITEM_REPLY: review:L1 | FIXED | x")
	limitResult := limitF.poll(t)
	if limitResult.Result != DeliveryPollNeedsDecision {
		t.Fatalf("limite result = %+v", limitResult)
	}
	limitLoaded := limitF.reload(t)
	if limitLoaded.Delivery.Status != DeliveryStatusNeedsDecision || limitLoaded.Delivery.Round != 1 {
		t.Fatalf("limite delivery = %+v", limitLoaded.Delivery)
	}
	if limitF.calls(t) != 1 {
		t.Fatalf("limite com feedback novo faz triagem no corretor: chamadas=%d", limitF.calls(t))
	}
	if !containsSubsequence(deliveryStateStartedStatuses(t, limitF.cfg, limitF.run.ID), []string{DeliveryStatusFixing, DeliveryStatusNeedsDecision}) {
		t.Fatalf("triagem no limite deveria passar por fixing até needs_decision: %v", deliveryStateStartedStatuses(t, limitF.cfg, limitF.run.ID))
	}
	validateDeliveryStateTransitions(t, limitF.cfg, limitF.run.ID)
	limitEnded := deliveryTransitionEvent(t, limitF.cfg, limitF.run.ID, "delivery.state.ended", DeliveryStatusFixing, DeliveryStatusNeedsDecision, 2)
	if _, ok := limitEnded["reason"].(string); !ok {
		t.Fatalf("ended do limite sem reason = %+v", limitEnded)
	}
	if limitEnded["status"] != DeliveryStatusFixing || limitEnded["next_status"] != DeliveryStatusNeedsDecision ||
		limitEnded["owner"] != DeliveryOwnerAIW || limitEnded["worktree_in_use"] != true ||
		strings.TrimSpace(limitEnded["worktree_reason"].(string)) == "" || limitEnded["ended_at"] == nil {
		t.Fatalf("ended do limite = %+v", limitEnded)
	}
	limitStarted := deliveryTransitionEvent(t, limitF.cfg, limitF.run.ID, "delivery.state.started", DeliveryStatusFixing, DeliveryStatusNeedsDecision, 1)
	if limitStarted["status"] != DeliveryStatusNeedsDecision || limitStarted["owner"] != DeliveryOwnerHuman ||
		limitStarted["review_origin"] != ReviewOriginExternal || limitStarted["worktree_in_use"] != false ||
		limitStarted["worktree_reason"] != "" || limitStarted["started_at"] == nil ||
		strings.TrimSpace(limitStarted["reason"].(string)) == "" {
		t.Fatalf("started do limite = %+v", limitStarted)
	}
	var roundStarted, roundEnded bool
	for _, ev := range readCIFixEvents(t, limitF.cfg.Root, limitF.run.ID) {
		if ev["name"] == "external_review.round.started" {
			roundStarted = true
		}
		if ev["name"] == "external_review.round.ended" && ev["outcome"] == "limit" {
			roundEnded = true
		}
	}
	if !roundStarted || !roundEnded {
		t.Fatalf("eventos de rodada do limite ausentes: started=%v ended=%v", roundStarted, roundEnded)
	}
}

func TestCINeedsDecisionHoldsPollAndGreenReclassifies(t *testing.T) {
	t.Parallel()
	f := newManualDeliveryPollFixture(t, "run-state-ci-decision")
	f.cfg.Delivery.RequireCI = boolPtr(true)
	f.cfg.Delivery.RequiredChecks = []string{"verify"}
	f.cfg.Delivery.CIFix = boolPtr(true)
	f.cfg.Delivery.CIFixChecks = []string{"verify"}
	f.cfg.Delivery.MaxCIFixRounds = 1
	run := f.reload(t)
	run.Delivery.Status = DeliveryStatusAwaitingReview
	run.CIFix = &CIFixState{Rounds: 1, LastHead: "head"}
	if err := SaveRun(f.cfg, run); err != nil {
		t.Fatal(err)
	}
	f.stub.Status = prStatus{
		State: "OPEN", Mergeable: "MERGEABLE", ReviewDecision: "APPROVED", HeadRefOid: "head",
		StatusChecks: []prCheck{{Name: "verify", Status: "COMPLETED", Conclusion: "FAILURE"}},
	}
	poll := func() *DeliveryPollResult {
		t.Helper()
		result, err := f.pipeline.PollDelivery(context.Background(), f.run.ID)
		if err != nil {
			t.Fatalf("PollDelivery: %v", err)
		}
		return result
	}
	first := poll()
	if first.Result != DeliveryPollNeedsDecision {
		t.Fatalf("primeira passagem = %+v", first)
	}
	loaded := f.reload(t)
	if loaded.Delivery.Status != DeliveryStatusNeedsDecision || loaded.Delivery.WorktreeInUse {
		t.Fatalf("delivery = %+v", loaded.Delivery)
	}
	// Ainda falhando sem decisão humana: mantém needs_decision, sem eventos de
	// transição e com result=needs_decision.
	countTransitions := func() int {
		n := 0
		for _, ev := range readCIFixEvents(t, f.cfg.Root, f.run.ID) {
			name, _ := ev["name"].(string)
			if strings.HasPrefix(name, "delivery.state.") || name == "delivery.status" || name == "delivery.recovery.interrupted" {
				n++
			}
		}
		return n
	}
	eventsBefore := countTransitions()
	second := poll()
	if second.Result != DeliveryPollNeedsDecision {
		t.Fatalf("segunda passagem = %+v", second)
	}
	if countTransitions() != eventsBefore {
		t.Fatal("passagem sem novidade emitiu eventos de transição")
	}
	// Check verde permite reclassificar sem engine.
	f.stub.Status = prStatus{
		State: "OPEN", Mergeable: "MERGEABLE", ReviewDecision: "APPROVED", HeadRefOid: "head",
		StatusChecks: []prCheck{{Name: "verify", Status: "COMPLETED", Conclusion: "SUCCESS"}},
	}
	third := poll()
	if third.Result != DeliveryPollReadyToMerge {
		t.Fatalf("terceira passagem = %+v", third)
	}
	loaded = f.reload(t)
	if loaded.Delivery.Status != DeliveryStatusReadyToMerge {
		t.Fatalf("delivery = %+v", loaded.Delivery)
	}
}

func installExternalRunJSONCaptureEngine(t *testing.T, f *holdFixture, verdictLines ...string) string {
	t.Helper()
	dir := t.TempDir()
	marker := filepath.Join(dir, "run-during-engine.json")
	verdictFile := filepath.Join(dir, "verdict.txt")
	if err := os.WriteFile(verdictFile, []byte(strings.Join(verdictLines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runJSON := filepath.Join(f.cfg.RunsDir(), f.run.ID, "run.json")
	script := filepath.Join(dir, "fixer.sh")
	body := "#!/bin/sh\ncp \"" + runJSON + "\" \"" + marker + "\"\ncat \"" + verdictFile + "\"\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	f.cfg.Engines["hold-fixer"] = config.EngineConfig{Driver: "exec", Command: []string{script}}
	return marker
}

func TestExternalReviewFixedCycleWithoutApprovalReturnsAwaitingReview(t *testing.T) {
	f := newHoldFixture(t, MergeModeManual, "run-state-fixed-no-approval")
	run := f.reload(t)
	run.Delivery.Status = DeliveryStatusAwaitingReview
	if err := SaveRun(f.cfg, run); err != nil {
		t.Fatal(err)
	}
	f.stub.StatusFn = func(context.Context, *RunState) (prStatus, error) {
		return prStatus{
			State: "OPEN", Mergeable: "MERGEABLE", ReviewDecision: "CHANGES_REQUESTED",
			StatusChecks: []prCheck{{Name: "verify", Status: "COMPLETED", Conclusion: "SUCCESS"}},
		}, nil
	}
	f.reviewer.review.Feedback = []source.PullRequestFeedback{reviewItem("review:R1")}
	f.reviewer.review.Decision = "CHANGES_REQUESTED"
	f.verdict(t, "DECISION: FIXED", "COMMIT: fix: ajuste", "ITEM_REPLY: review:R1 | FIXED | ajustado")
	first := f.poll(t)
	if first.Result != DeliveryPollChanged {
		t.Fatalf("primeira passagem = %+v", first)
	}
	loaded := f.reload(t)
	if loaded.Delivery.Status != DeliveryStatusWaitingCI || loaded.Delivery.Round != 1 {
		t.Fatalf("waiting_ci = %+v", loaded.Delivery)
	}
	second := f.poll(t)
	if second.Result != DeliveryPollWaitingApproval {
		t.Fatalf("segunda passagem = %+v", second)
	}
	loaded = f.reload(t)
	view := DeriveDeliveryStateView(loaded)
	if loaded.Delivery.Status != DeliveryStatusAwaitingReview || view == nil ||
		view.Owner != DeliveryOwnerReviewer || view.WorktreeInUse || loaded.Delivery.Round != 1 {
		t.Fatalf("awaiting_review após CI = %+v view=%+v", loaded.Delivery, view)
	}
	statuses := deliveryStateStartedStatuses(t, f.cfg, f.run.ID)
	if !containsSubsequence(statuses, []string{DeliveryStatusFixing, DeliveryStatusAnswering, DeliveryStatusWaitingCI, DeliveryStatusAwaitingReview}) {
		t.Fatalf("sequência = %v", statuses)
	}
	validateDeliveryStateTransitions(t, f.cfg, f.run.ID)
	answering := deliveryTransitionEvent(t, f.cfg, f.run.ID, "delivery.state.started", DeliveryStatusFixing, DeliveryStatusAnswering, 1)
	if answering["review_origin"] != ReviewOriginExternal || answering["owner"] != DeliveryOwnerAIW || answering["worktree_in_use"] != true {
		t.Fatalf("started answering = %+v", answering)
	}
	waiting := deliveryTransitionEvent(t, f.cfg, f.run.ID, "delivery.state.started", DeliveryStatusAnswering, DeliveryStatusWaitingCI, 1)
	if waiting["review_origin"] != ReviewOriginExternal || waiting["owner"] != DeliveryOwnerCI || waiting["worktree_in_use"] != false {
		t.Fatalf("started waiting_ci = %+v", waiting)
	}
	rest := deliveryTransitionEvent(t, f.cfg, f.run.ID, "delivery.state.started", DeliveryStatusWaitingCI, DeliveryStatusAwaitingReview, 1)
	if rest["owner"] != DeliveryOwnerReviewer || rest["worktree_in_use"] != false ||
		rest["worktree_reason"] != "" || strings.TrimSpace(rest["reason"].(string)) == "" {
		t.Fatalf("started awaiting_review = %+v", rest)
	}
	endedRest := deliveryTransitionEvent(t, f.cfg, f.run.ID, "delivery.state.ended", DeliveryStatusWaitingCI, DeliveryStatusAwaitingReview, 1)
	if endedRest["owner"] != DeliveryOwnerCI || endedRest["next_status"] != DeliveryStatusAwaitingReview ||
		endedRest["worktree_in_use"] != false || endedRest["ended_at"] == nil {
		t.Fatalf("ended waiting_ci = %+v", endedRest)
	}
	for _, ev := range readCIFixEvents(t, f.cfg.Root, f.run.ID) {
		if ev["name"] == "external_review.round.ended" {
			if ev["round"] != float64(1) || ev["verdict"] != "FIXED" || ev["outcome"] != "fixed" {
				t.Fatalf("round.ended = %+v", ev)
			}
		}
	}
}

func TestExternalReviewNoActionCyclePersistsBeforeEngineAndPublishesOnly(t *testing.T) {
	f := newHoldFixture(t, MergeModeManual, "run-state-no-action")
	run := f.reload(t)
	run.Delivery.Status = DeliveryStatusAwaitingReview
	if err := SaveRun(f.cfg, run); err != nil {
		t.Fatal(err)
	}
	f.stub.StatusFn = func(context.Context, *RunState) (prStatus, error) {
		return prStatus{
			State: "OPEN", Mergeable: "MERGEABLE", ReviewDecision: "APPROVED",
			StatusChecks: []prCheck{{Name: "verify", Status: "IN_PROGRESS"}},
		}, nil
	}
	f.reviewer.review.Feedback = []source.PullRequestFeedback{reviewItem("review:R1")}
	marker := installExternalRunJSONCaptureEngine(t, f,
		"DECISION: NO_ACTION", "ITEM_REPLY: review:R1 | DEFENDED | já atendido")
	headBefore := strings.TrimSpace(runTestGit(t, run.Worktree, "rev-parse", "HEAD"))
	commitsBefore := strings.TrimSpace(runTestGit(t, run.Worktree, "rev-list", "--count", "HEAD"))
	statusBefore := strings.TrimSpace(runTestGit(t, run.Worktree, "status", "--porcelain"))

	result := f.poll(t)
	if result.Result != DeliveryPollChecksPending {
		t.Fatalf("resultado = %+v", result)
	}
	during := runStateFile(t, marker)
	if during.Delivery == nil || during.Delivery.Status != DeliveryStatusFixing ||
		during.Delivery.Round != 1 || during.Delivery.ReviewOrigin != ReviewOriginExternal ||
		!during.Delivery.WorktreeInUse || during.Delivery.WorktreeReason == "" ||
		during.Delivery.StartedAt.IsZero() {
		t.Fatalf("estado no início do corretor = %+v", during.Delivery)
	}
	view := DeriveDeliveryStateView(during)
	if view == nil || view.Owner != DeliveryOwnerAIW || !view.WorktreeInUse {
		t.Fatalf("view no corretor = %+v", view)
	}
	loaded := f.reload(t)
	if loaded.Delivery.Status != DeliveryStatusWaitingCI || loaded.Delivery.Round != 1 ||
		loaded.Delivery.WorktreeInUse || loaded.Delivery.WorktreeReason != "" {
		t.Fatalf("delivery final NO_ACTION = %+v", loaded.Delivery)
	}
	if headAfter := strings.TrimSpace(runTestGit(t, run.Worktree, "rev-parse", "HEAD")); headAfter != headBefore {
		t.Fatalf("NO_ACTION mudou HEAD: %s -> %s", headBefore, headAfter)
	}
	if commitsAfter := strings.TrimSpace(runTestGit(t, run.Worktree, "rev-list", "--count", "HEAD")); commitsAfter != commitsBefore {
		t.Fatalf("NO_ACTION criou commit: %s -> %s", commitsBefore, commitsAfter)
	}
	if statusAfter := strings.TrimSpace(runTestGit(t, run.Worktree, "status", "--porcelain")); statusAfter != statusBefore {
		t.Fatalf("NO_ACTION alterou worktree: %q -> %q", statusBefore, statusAfter)
	}
	if len(f.reviewer.calls) == 0 {
		t.Fatal("answering deveria publicar respostas do review")
	}
	statuses := deliveryStateStartedStatuses(t, f.cfg, f.run.ID)
	if !containsSubsequence(statuses, []string{DeliveryStatusFixing, DeliveryStatusAnswering, DeliveryStatusWaitingCI}) {
		t.Fatalf("sequência = %v", statuses)
	}
	validateDeliveryStateTransitions(t, f.cfg, f.run.ID)
	noActionAnswering := deliveryTransitionEvent(t, f.cfg, f.run.ID, "delivery.state.started", DeliveryStatusFixing, DeliveryStatusAnswering, 1)
	if noActionAnswering["owner"] != DeliveryOwnerAIW || noActionAnswering["review_origin"] != ReviewOriginExternal ||
		noActionAnswering["worktree_in_use"] != true || strings.TrimSpace(noActionAnswering["worktree_reason"].(string)) == "" ||
		strings.TrimSpace(noActionAnswering["reason"].(string)) == "" {
		t.Fatalf("started answering NO_ACTION = %+v", noActionAnswering)
	}
	noActionWaiting := deliveryTransitionEvent(t, f.cfg, f.run.ID, "delivery.state.started", DeliveryStatusAnswering, DeliveryStatusWaitingCI, 1)
	if noActionWaiting["owner"] != DeliveryOwnerCI || noActionWaiting["review_origin"] != ReviewOriginExternal ||
		noActionWaiting["worktree_in_use"] != false || noActionWaiting["worktree_reason"] != "" {
		t.Fatalf("started waiting_ci NO_ACTION = %+v", noActionWaiting)
	}
	noActionEnded := deliveryTransitionEvent(t, f.cfg, f.run.ID, "delivery.state.ended", DeliveryStatusAnswering, DeliveryStatusWaitingCI, 1)
	if noActionEnded["owner"] != DeliveryOwnerAIW || noActionEnded["next_status"] != DeliveryStatusWaitingCI ||
		noActionEnded["worktree_in_use"] != true || noActionEnded["ended_at"] == nil ||
		strings.TrimSpace(noActionEnded["reason"].(string)) == "" {
		t.Fatalf("ended answering NO_ACTION = %+v", noActionEnded)
	}
	var started, ended map[string]any
	for _, ev := range readCIFixEvents(t, f.cfg.Root, f.run.ID) {
		switch ev["name"] {
		case "external_review.round.started":
			started = ev
		case "external_review.round.ended":
			ended = ev
		}
	}
	if started == nil || started["round"] != float64(1) || started["review_origin"] != ReviewOriginExternal {
		t.Fatalf("round.started = %+v", started)
	}
	if ended == nil || ended["round"] != float64(1) || ended["verdict"] != "NO_ACTION" || ended["outcome"] != "no_action" {
		t.Fatalf("round.ended = %+v", ended)
	}
}

func TestExternalReviewDecisionVerdictsGoThroughFixingToNeedsDecision(t *testing.T) {
	for _, decision := range []string{"CONFLICT", "NEEDS_CLARIFICATION"} {
		t.Run(decision, func(t *testing.T) {
			f := newHoldFixture(t, MergeModeManual, "run-state-decision-"+decision)
			run := f.reload(t)
			run.Delivery.Status = DeliveryStatusAwaitingReview
			if err := SaveRun(f.cfg, run); err != nil {
				t.Fatal(err)
			}
			f.reviewer.review.Feedback = []source.PullRequestFeedback{reviewItem("review:R1")}
			marker := installExternalRunJSONCaptureEngine(t, f,
				"DECISION: "+decision, "DETAILS: exige decisão humana")
			result := f.poll(t)
			if result.Result != DeliveryPollNeedsDecision {
				t.Fatalf("resultado = %+v", result)
			}
			during := runStateFile(t, marker)
			if during.Delivery == nil || during.Delivery.Status != DeliveryStatusFixing ||
				during.Delivery.Round != 1 || !during.Delivery.WorktreeInUse ||
				during.Delivery.WorktreeReason == "" || during.Delivery.StartedAt.IsZero() {
				t.Fatalf("estado persistido antes do corretor = %+v", during.Delivery)
			}
			loaded := f.reload(t)
			view := DeriveDeliveryStateView(loaded)
			if loaded.Delivery.Status != DeliveryStatusNeedsDecision || view == nil ||
				view.Owner != DeliveryOwnerHuman || view.WorktreeInUse || view.WorktreeReason != "" ||
				strings.TrimSpace(view.Reason) == "" {
				t.Fatalf("needs_decision = %+v view=%+v", loaded.Delivery, view)
			}
			statuses := deliveryStateStartedStatuses(t, f.cfg, f.run.ID)
			if !containsSubsequence(statuses, []string{DeliveryStatusFixing, DeliveryStatusNeedsDecision}) {
				t.Fatalf("sequência = %v", statuses)
			}
			for _, status := range statuses {
				if status == DeliveryStatusAnswering {
					t.Fatalf("%s não deveria passar por answering: %v", decision, statuses)
				}
			}
			validateDeliveryStateTransitions(t, f.cfg, f.run.ID)
			endedDecision := deliveryTransitionEvent(t, f.cfg, f.run.ID, "delivery.state.ended", DeliveryStatusFixing, DeliveryStatusNeedsDecision, 1)
			if endedDecision["owner"] != DeliveryOwnerAIW || endedDecision["next_status"] != DeliveryStatusNeedsDecision ||
				endedDecision["worktree_in_use"] != true || strings.TrimSpace(endedDecision["worktree_reason"].(string)) == "" ||
				endedDecision["ended_at"] == nil || strings.TrimSpace(endedDecision["reason"].(string)) == "" {
				t.Fatalf("ended fixing %s = %+v", decision, endedDecision)
			}
			startedDecision := deliveryTransitionEvent(t, f.cfg, f.run.ID, "delivery.state.started", DeliveryStatusFixing, DeliveryStatusNeedsDecision, 1)
			if startedDecision["owner"] != DeliveryOwnerHuman || startedDecision["review_origin"] != ReviewOriginExternal ||
				startedDecision["worktree_in_use"] != false || startedDecision["worktree_reason"] != "" ||
				startedDecision["started_at"] == nil || strings.TrimSpace(startedDecision["reason"].(string)) == "" {
				t.Fatalf("started %s = %+v", decision, startedDecision)
			}
			var started, ended map[string]any
			for _, ev := range readCIFixEvents(t, f.cfg.Root, f.run.ID) {
				switch ev["name"] {
				case "external_review.round.started":
					started = ev
				case "external_review.round.ended":
					ended = ev
				}
			}
			if started == nil || started["review_origin"] != ReviewOriginExternal {
				t.Fatalf("round.started = %+v", started)
			}
			if ended == nil || ended["round"] != float64(1) || ended["verdict"] != decision || ended["outcome"] != "conflict" {
				t.Fatalf("round.ended = %+v", ended)
			}
		})
	}
}

func TestExternalReviewSeamQueryDuringCorrector(t *testing.T) {
	f := newHoldFixture(t, MergeModeManual, "run-state-seam-block")
	run := f.reload(t)
	run.Delivery.Status = DeliveryStatusAwaitingReview
	if err := SaveRun(f.cfg, run); err != nil {
		t.Fatal(err)
	}
	f.stub.StatusFn = func(context.Context, *RunState) (prStatus, error) {
		return prStatus{
			State: "OPEN", Mergeable: "MERGEABLE", ReviewDecision: "APPROVED",
			StatusChecks: []prCheck{{Name: "verify", Status: "COMPLETED", Conclusion: "SUCCESS"}},
		}, nil
	}
	f.reviewer.review.Feedback = []source.PullRequestFeedback{reviewItem("review:R1")}
	dir := t.TempDir()
	marker := filepath.Join(dir, "started")
	release := filepath.Join(dir, "release")
	runJSON := filepath.Join(f.cfg.RunsDir(), f.run.ID, "run.json")
	script := filepath.Join(dir, "blocking-fixer.sh")
	body := "#!/bin/sh\n" +
		"cp \"" + runJSON + "\" \"" + marker + "\"\n" +
		"while [ ! -f \"" + release + "\" ]; do sleep 0.02; done\n" +
		"printf 'correção\\n' >> external-block.txt\n" +
		"printf 'DECISION: FIXED\\nCOMMIT: fix: bloqueado\\nITEM_REPLY: review:R1 | FIXED | ok\\n'\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	f.cfg.Engines["hold-fixer"] = config.EngineConfig{Driver: "exec", Command: []string{script}}

	done := make(chan error, 1)
	go func() {
		_, err := f.pipeline.PollDelivery(context.Background(), f.run.ID)
		done <- err
	}()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(marker); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("engine não iniciou a tempo")
		}
		time.Sleep(10 * time.Millisecond)
	}
	loaded, err := LoadRun(f.cfg, f.run.ID)
	if err != nil {
		t.Fatal(err)
	}
	view := DeriveDeliveryStateView(loaded)
	if loaded.Status != "paused" {
		t.Fatalf("run.Status durante corretor = %q", loaded.Status)
	}
	if loaded.Delivery == nil || loaded.Delivery.Status != DeliveryStatusFixing ||
		loaded.Delivery.Round != 1 || loaded.Delivery.ReviewOrigin != ReviewOriginExternal ||
		!loaded.Delivery.WorktreeInUse || loaded.Delivery.WorktreeReason == "" ||
		loaded.Delivery.StartedAt.IsZero() {
		t.Fatalf("delivery durante corretor = %+v", loaded.Delivery)
	}
	if view == nil || view.Status != DeliveryStatusFixing || view.Owner != DeliveryOwnerAIW ||
		view.Round != 1 || view.ReviewOrigin != ReviewOriginExternal || !view.WorktreeInUse ||
		view.WorktreeReason == "" {
		t.Fatalf("delivery_state durante corretor = %+v", view)
	}
	if err := os.WriteFile(release, []byte("go\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("PollDelivery: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("PollDelivery não terminou")
	}
	final, err := LoadRun(f.cfg, f.run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if final.Delivery.Status != DeliveryStatusWaitingCI || final.Delivery.WorktreeInUse {
		t.Fatalf("estado final = %+v", final.Delivery)
	}
}

func TestTransitionExternalRestAfterFailureByMergeMode(t *testing.T) {
	t.Parallel()
	cases := []struct {
		merge     string
		want      string
		wantOwner string
	}{
		{MergeModeManual, DeliveryStatusAwaitingReview, DeliveryOwnerReviewer},
		{MergeModeDelegated, DeliveryStatusAwaitingReview, DeliveryOwnerReviewer},
		{MergeModeAuto, DeliveryStatusWaitingCI, DeliveryOwnerCI},
	}
	for _, tc := range cases {
		t.Run(tc.merge, func(t *testing.T) {
			cfg := &config.Config{Root: t.TempDir(), Delivery: config.DeliveryConfig{Merge: tc.merge}}
			run := &RunState{
				ID:           "run-rest-" + tc.merge,
				DeliveryMode: DeliveryModePR,
				PRURL:        "https://github.com/o/r/pull/1",
				Status:       "paused",
				Delivery: &DeliveryState{
					Provider:       "github",
					Kind:           "pull_request",
					Status:         DeliveryStatusAnswering,
					Round:          1,
					ReviewOrigin:   ReviewOriginExternal,
					WorktreeInUse:  true,
					WorktreeReason: "commit, push e respostas do review",
				},
			}
			if err := SaveRun(cfg, run); err != nil {
				t.Fatal(err)
			}
			p := New(cfg)
			p.transitionExternalRestAfterFailure(run, "falha na correção externa")
			loaded, err := LoadRun(cfg, run.ID)
			if err != nil {
				t.Fatal(err)
			}
			view := DeriveDeliveryStateView(loaded)
			if loaded.Delivery.Status != tc.want || view == nil || view.Owner != tc.wantOwner ||
				view.WorktreeInUse || view.WorktreeReason != "" ||
				!strings.Contains(view.Reason, "falha na correção externa") {
				t.Fatalf("rest mode %s = %+v view=%+v", tc.merge, loaded.Delivery, view)
			}
		})
	}
}

func TestExternalReviewRoundErrorDoesNotReusePreviousVerdict(t *testing.T) {
	f := newHoldFixture(t, MergeModeManual, "run-state-round-verdict")
	run := f.reload(t)
	run.Delivery.Status = DeliveryStatusAwaitingReview
	if err := SaveRun(f.cfg, run); err != nil {
		t.Fatal(err)
	}
	f.reviewer.review.Feedback = []source.PullRequestFeedback{reviewItem("review:R1")}
	f.verdict(t, "DECISION: FIXED", "COMMIT: fix: ajuste", "ITEM_REPLY: review:R1 | FIXED | ajustado")
	f.poll(t)
	loaded := f.reload(t)
	if loaded.ExternalReview == nil || loaded.ExternalReview.LastDecision != "FIXED" {
		t.Fatalf("rodada 1 deveria ter LastDecision FIXED: %+v", loaded.ExternalReview)
	}
	// Rodada 2 falha antes de parsear o veredito; o evento não pode reutilizar
	// o veredito FIXED da rodada anterior.
	f.reviewer.review.Feedback = []source.PullRequestFeedback{reviewItem("review:R1"), reviewItem("review:R2")}
	writeTestFile(t, filepath.Join(f.dir, "fail"), "1")
	if _, err := f.pipeline.PollDelivery(context.Background(), f.run.ID); err == nil {
		t.Fatal("esperava erro da engine na rodada 2")
	}
	var ended map[string]any
	for _, ev := range readCIFixEvents(t, f.cfg.Root, f.run.ID) {
		if ev["name"] == "external_review.round.ended" && ev["round"] == float64(2) {
			ended = ev
		}
	}
	if ended == nil {
		t.Fatal("external_review.round.ended da rodada 2 ausente")
	}
	if ended["verdict"] == "FIXED" || ended["verdict"] != "UNKNOWN" {
		t.Fatalf("verdict da rodada 2 = %v; esperado UNKNOWN (sem reaproveitar LastDecision)", ended["verdict"])
	}
	if ended["outcome"] != "error" || ended["error"] == nil {
		t.Fatalf("outcome/erro da rodada 2 = %+v", ended)
	}
}

func containsSubsequence(haystack, needle []string) bool {
	if len(needle) == 0 {
		return true
	}
	j := 0
	for _, item := range haystack {
		if item == needle[j] {
			j++
			if j == len(needle) {
				return true
			}
		}
	}
	return false
}
