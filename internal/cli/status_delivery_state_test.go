package cli

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/pipeline"
	"github.com/donwellus/aiw/internal/source"
	"github.com/donwellus/aiw/internal/state"
)

func deliveryStateRun(runID, taskID, status, owner, reason string, active bool) *pipeline.RunState {
	run := &pipeline.RunState{
		ID:           runID,
		Task:         source.Task{Source: "folder", ExternalID: taskID, Title: "Tarefa " + status},
		Source:       "folder",
		Status:       "paused",
		Stage:        "deliver",
		DeliveryMode: pipeline.DeliveryModePR,
		PRURL:        "https://github.com/o/r/pull/1",
		Delivery: &pipeline.DeliveryState{
			Provider:       "github",
			Kind:           "pull_request",
			Status:         status,
			Round:          2,
			ReviewOrigin:   pipeline.ReviewOriginExternal,
			Reason:         reason,
			StartedAt:      time.Now().UTC(),
			WorktreeInUse:  active,
			WorktreeReason: "",
		},
	}
	if active {
		run.Delivery.WorktreeReason = reason
	}
	return run
}

func TestStatusTableShowsDeliveryStateOwnerAndWorktree(t *testing.T) {
	cases := []struct {
		status       string
		reason       string
		wantOwner    string
		wantWorktree bool
	}{
		{pipeline.DeliveryStatusFixing, "corretor corrigindo feedback de review", "aiw (worktree em uso)", true},
		{pipeline.DeliveryStatusAnswering, "publicando respostas do review", "aiw (worktree em uso)", true},
		{pipeline.DeliveryStatusSyncing, "sincronizando base e testando", "aiw (worktree em uso)", true},
		{pipeline.DeliveryStatusResolvingConflict, "resolvendo conflito com a base", "aiw (worktree em uso)", true},
		{pipeline.DeliveryStatusRemediating, "corrigindo check verify", "aiw (worktree em uso)", true},
		{pipeline.DeliveryStatusMerging, "concluindo merge do PR", "aiw (worktree em uso)", true},
		{pipeline.DeliveryStatusAwaitingReview, "aguardando revisão do PR", "reviewer", false},
		{pipeline.DeliveryStatusWaitingCI, "aguardando checks do PR", "ci", false},
		{pipeline.DeliveryStatusNeedsDecision, "review externo retornou CONFLICT", "human", false},
		{pipeline.DeliveryStatusReadyToMerge, "pronto para merge manual", "human", false},
	}
	for _, tc := range cases {
		t.Run(tc.status, func(t *testing.T) {
			run := deliveryStateRun("run-"+tc.status, "task-"+tc.status, tc.status, "", tc.reason, tc.wantWorktree)
			rows := statusRowsFromTasks([]state.TaskRecord{{
				ID:     "task-" + tc.status,
				Source: "folder",
				Status: "paused",
				RunID:  run.ID,
			}}, map[string]*pipeline.RunState{run.ID: run})
			if len(rows) != 1 {
				t.Fatalf("rows = %+v", rows)
			}
			if rows[0].DeliveryState == nil || rows[0].DeliveryState.Status != tc.status {
				t.Fatalf("delivery_state = %+v", rows[0].DeliveryState)
			}
			if rows[0].DeliveryState.WorktreeInUse != tc.wantWorktree {
				t.Fatalf("worktree_in_use = %v, esperado %v", rows[0].DeliveryState.WorktreeInUse, tc.wantWorktree)
			}
			var out bytes.Buffer
			renderStatusTable(&out, rows, 240)
			text := out.String()
			for _, want := range []string{"deliver:" + tc.status, "RESPONSÁVEL", tc.wantOwner, tc.reason} {
				if !strings.Contains(text, want) {
					t.Fatalf("tabela sem %q:\n%s", want, text)
				}
			}
			if tc.wantWorktree && !strings.Contains(text, "~") {
				t.Fatalf("tabela sem indicação de worktree em uso:\n%s", text)
			}
			lower := strings.ToLower(text)
			if strings.Contains(lower, "pausada") || strings.Contains(lower, "aguardando humano") {
				t.Fatalf("tabela não deveria usar motivo genérico:\n%s", text)
			}
		})
	}
}

func TestStatusRowsDistinguishReviewDecisionReady(t *testing.T) {
	runs := map[string]*pipeline.RunState{}
	records := make([]state.TaskRecord, 0, 3)
	for _, tc := range []struct {
		status string
		reason string
	}{
		{pipeline.DeliveryStatusAwaitingReview, "aguardando revisão do PR"},
		{pipeline.DeliveryStatusNeedsDecision, "feedback externo aguardando decisão humana"},
		{pipeline.DeliveryStatusReadyToMerge, "PR aprovado com CI verde; pronto para merge manual"},
	} {
		id := "task-" + tc.status
		run := deliveryStateRun("run-"+tc.status, id, tc.status, "", tc.reason, false)
		runs[run.ID] = run
		records = append(records, state.TaskRecord{ID: id, Source: "folder", Status: "paused", RunID: run.ID})
	}
	rows := statusRowsFromTasks(records, runs)
	owners := map[string]string{}
	statuses := map[string]string{}
	for _, row := range rows {
		if row.DeliveryState == nil {
			t.Fatalf("delivery_state ausente: %+v", row)
		}
		owners[row.DeliveryState.Status] = row.DeliveryState.Owner
		statuses[row.ID] = row.Delivery
	}
	if owners[pipeline.DeliveryStatusAwaitingReview] != pipeline.DeliveryOwnerReviewer ||
		owners[pipeline.DeliveryStatusNeedsDecision] != pipeline.DeliveryOwnerHuman ||
		owners[pipeline.DeliveryStatusReadyToMerge] != pipeline.DeliveryOwnerHuman {
		t.Fatalf("owners = %+v", owners)
	}
	if statuses["task-awaiting_review"] == statuses["task-ready_to_merge"] ||
		statuses["task-needs_decision"] == statuses["task-ready_to_merge"] {
		t.Fatalf("estados deveriam ser distinguíveis: %+v", statuses)
	}
	readyReasons := map[string]string{}
	for _, row := range rows {
		if row.DeliveryState != nil {
			readyReasons[row.DeliveryState.Status] = row.DeliveryState.Reason
		}
	}
	if readyReasons[pipeline.DeliveryStatusNeedsDecision] == "" ||
		!strings.Contains(strings.ToLower(readyReasons[pipeline.DeliveryStatusReadyToMerge]), "merge") {
		t.Fatalf("reasons = %+v", readyReasons)
	}
}

func TestStatusRowsNormalizeLegacyReviewStatusesForPR(t *testing.T) {
	for _, status := range []string{pipeline.DeliveryStatusManualReview, pipeline.DeliveryStatusPRReview} {
		t.Run(status, func(t *testing.T) {
			run := &pipeline.RunState{
				ID:           "run-legacy-" + status,
				Status:       "paused",
				Stage:        "deliver",
				DeliveryMode: pipeline.DeliveryModePR,
				PRURL:        "https://github.com/o/r/pull/1",
				Delivery:     &pipeline.DeliveryState{Kind: "pull_request", Status: status},
			}
			rows := statusRowsFromTasks([]state.TaskRecord{{ID: "legacy", Status: "paused", RunID: run.ID}}, map[string]*pipeline.RunState{run.ID: run})
			if rows[0].Delivery != pipeline.DeliveryStatusAwaitingReview {
				t.Fatalf("delivery = %q", rows[0].Delivery)
			}
			if rows[0].DeliveryState == nil ||
				rows[0].DeliveryState.Status != pipeline.DeliveryStatusAwaitingReview ||
				rows[0].DeliveryState.Owner != pipeline.DeliveryOwnerReviewer {
				t.Fatalf("delivery_state = %+v", rows[0].DeliveryState)
			}
		})
	}
}

func TestStatusJSONIncludesDeliveryState(t *testing.T) {
	root := writeCLIConfig(t, doctorCodebaseConfig)
	cfg, err := config.Load(root, "")
	if err != nil {
		t.Fatal(err)
	}
	store, err := state.Open(cfg.StateDir())
	if err != nil {
		t.Fatal(err)
	}
	run := deliveryStateRun("run-cli-json", "task-cli-json", pipeline.DeliveryStatusFixing, "", "corretor corrigindo feedback de review", true)
	run.Delivery.Round = 3
	if err := pipeline.SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	if err := store.Put(state.TaskRecord{
		Source: "folder", ID: "task-cli-json", Status: "paused", RunID: run.ID,
		Key: "folder:" + root + ":task-cli-json", Title: run.Task.Title,
	}); err != nil {
		t.Fatal(err)
	}

	out, err := executeRoot(t, "--root", root, "status", "--json")
	if err != nil {
		t.Fatalf("status --json: %v\n%s", err, out)
	}
	var active struct {
		Tasks []map[string]any `json:"tasks"`
	}
	if err := json.Unmarshal([]byte(out), &active); err != nil {
		t.Fatalf("json inválido: %v\n%s", err, out)
	}
	found := false
	for _, item := range active.Tasks {
		if item["task_id"] != "task-cli-json" {
			continue
		}
		found = true
		ds, ok := item["delivery_state"].(map[string]any)
		if !ok {
			t.Fatalf("delivery_state ausente no JSON ativo: %+v", item)
		}
		if ds["status"] != pipeline.DeliveryStatusFixing || ds["owner"] != pipeline.DeliveryOwnerAIW ||
			ds["worktree_in_use"] != true || ds["worktree_reason"] == "" || ds["round"] != float64(3) {
			t.Fatalf("delivery_state ativo = %+v", ds)
		}
		if item["delivery_owner"] != pipeline.DeliveryOwnerAIW || item["worktree_in_use"] != true {
			t.Fatalf("campos derivados = %+v", item)
		}
	}
	if !found {
		t.Fatalf("task ausente do JSON ativo: %s", out)
	}

	singleOut, err := executeRoot(t, "--root", root, "status", run.ID, "--json")
	if err != nil {
		t.Fatalf("status run --json: %v\n%s", err, singleOut)
	}
	var single struct {
		Run           map[string]any `json:"run"`
		DeliveryState map[string]any `json:"delivery_state"`
	}
	if err := json.Unmarshal([]byte(singleOut), &single); err != nil {
		t.Fatalf("json inválido: %v\n%s", err, singleOut)
	}
	if single.DeliveryState["status"] != pipeline.DeliveryStatusFixing ||
		single.DeliveryState["owner"] != pipeline.DeliveryOwnerAIW ||
		single.DeliveryState["worktree_in_use"] != true ||
		single.DeliveryState["worktree_reason"] == "" {
		t.Fatalf("delivery_state run único = %+v", single.DeliveryState)
	}
	if single.Run["id"] != run.ID {
		t.Fatalf("run = %+v", single.Run)
	}
}
