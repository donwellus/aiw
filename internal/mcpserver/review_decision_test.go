package mcpserver

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/control"
	"github.com/donwellus/aiw/internal/pipeline"
	"github.com/donwellus/aiw/internal/source"
	"github.com/donwellus/aiw/internal/state"
)

func TestReviewDecisionToolsInCatalog(t *testing.T) {
	readTools := toolDefinitions(false)
	names := map[string]bool{}
	for _, tool := range readTools {
		name, _ := tool["name"].(string)
		names[name] = true
	}
	if !names["review_decision_preview"] {
		t.Fatal("review_decision_preview deveria estar entre tools read-only")
	}
	if names["review_decision"] {
		t.Fatal("review_decision não deveria estar disponível sem write")
	}
	writeNames := map[string]bool{}
	for _, tool := range toolDefinitions(true) {
		name, _ := tool["name"].(string)
		writeNames[name] = true
	}
	if !writeNames["review_decision"] {
		t.Fatal("review_decision ausente com allowWrite")
	}
}

func TestReviewDecisionRequiresConfirm(t *testing.T) {
	server, _, _ := newTestServer(t)
	server.allowWrite = true
	responses := serve(t, server, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"review_decision","arguments":{"run_id":"run-1","preview_id":"rd-0123456789abcdef"}}}`+"\n")
	var payload struct {
		IsError bool `json:"isError"`
	}
	if err := json.Unmarshal(responses[0].Result, &payload); err != nil {
		t.Fatal(err)
	}
	if !payload.IsError {
		t.Fatalf("review_decision sem confirm deveria retornar isError: %s", responses[0].Result)
	}
}

func setupMCPReviewDecisionRun(t *testing.T, server *Server, cfg *config.Config, store *state.Store, runID string, pending []string) (*pipeline.RunState, string) {
	t.Helper()
	cfg.Delivery.ExternalReview = "consume"
	cfg.Delivery.ExternalReply = "never"
	if cfg.Engines == nil {
		cfg.Engines = map[string]config.EngineConfig{}
	}
	worktree := filepath.Join(cfg.WorktreesDir(), runID)
	if err := os.MkdirAll(filepath.Join(worktree, ".aiw-run"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"spec.md":   "# Spec\n\nbase\n",
		"plan.md":   "# Plano\n\nbase\n",
		"intake.md": "# Intake\n",
	} {
		if err := os.WriteFile(filepath.Join(worktree, ".aiw-run", name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	taskID := "task-" + runID
	run := &pipeline.RunState{
		ID:               runID,
		Task:             source.Task{Source: "folder", ExternalID: taskID, Title: "RD " + runID, ClaimKey: "folder:" + taskID},
		Source:           "folder",
		Repo:             cfg.Root,
		Worktree:         worktree,
		Branch:           "aiw/" + runID,
		Status:           "paused",
		Stage:            "deliver",
		CodebaseProvider: "github",
		PRURL:            "https://github.com/owner/repo/pull/1",
		ExternalReview:   &pipeline.ExternalReviewState{PendingDecision: append([]string(nil), pending...)},
		CreatedAt:        time.Now().UTC(),
	}
	if err := pipeline.SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	if err := store.Put(state.TaskRecord{Source: "folder", ID: taskID, Status: "paused", RunID: run.ID, Key: "folder:" + taskID}); err != nil {
		t.Fatal(err)
	}
	nodes := make([]map[string]any, 0, len(pending))
	for _, id := range pending {
		nodeID := strings.TrimPrefix(id, "review:")
		nodes = append(nodes, map[string]any{
			"id":          nodeID,
			"state":       "CHANGES_REQUESTED",
			"body":        "Ajuste " + id,
			"submittedAt": "2026-01-02T00:00:00Z",
			"url":         "https://github.com/owner/repo/pull/1#pullrequestreview-" + nodeID,
			"author":      map[string]any{"login": "bia"},
			"commit":      map[string]any{"oid": "abc"},
		})
	}
	reviewBytes, err := json.Marshal(map[string]any{
		"data": map[string]any{
			"repository": map[string]any{
				"pullRequest": map[string]any{
					"reviewDecision": "CHANGES_REQUESTED",
					"reviews":        map[string]any{"nodes": nodes},
					"reviewThreads":  map[string]any{"nodes": []any{}},
					"comments":       map[string]any{"nodes": []any{}},
				},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(cfg.Root, "fakebin-"+runID)
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	reviewFile := filepath.Join(bin, "review.json")
	if err := os.WriteFile(reviewFile, reviewBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte("#!/bin/sh\ncat '"+reviewFile+"'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	engineDir := filepath.Join(cfg.Root, "engine-"+runID)
	if err := os.MkdirAll(engineDir, 0o755); err != nil {
		t.Fatal(err)
	}
	previewJSON, err := json.Marshal(map[string]any{
		"scope":        "OK",
		"scope_reason": "",
		"spec":         "# Spec\n\nbase\n- emenda mcp\n",
		"plan":         "# Plano\n\nbase\n- emenda mcp\n",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(engineDir, "preview.json"), previewJSON, 0o644); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\ncat '" + filepath.Join(engineDir, "preview.json") + "'\n"
	if err := os.WriteFile(filepath.Join(engineDir, "engine.sh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg.Engines["mcp-rd-engine"] = config.EngineConfig{Driver: "exec", Command: []string{filepath.Join(engineDir, "engine.sh")}}
	cfg.Stages = map[string]config.StageConfig{
		"correct": {Engine: "mcp-rd-engine"},
		"review":  {Engine: "mcp-rd-engine"},
	}
	return run, reviewFile
}

func mcpToolResultErrorText(t *testing.T, response testResponse) string {
	t.Helper()
	if response.Error != nil {
		return response.Error.Message
	}
	var result struct {
		IsError bool `json:"isError"`
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	}
	if err := json.Unmarshal(response.Result, &result); err != nil {
		t.Fatal(err)
	}
	if !result.IsError {
		t.Fatalf("esperado isError, obtido: %s", response.Result)
	}
	var text strings.Builder
	for _, content := range result.Content {
		text.WriteString(content.Text)
	}
	return text.String()
}

func TestMCPReviewDecisionPreviewReadOnlyPersistsPreview(t *testing.T) {
	server, cfg, store := newTestServer(t)
	run, _ := setupMCPReviewDecisionRun(t, server, cfg, store, "run-rd-mcp-preview", []string{"review:R1"})
	if server.allowWrite {
		t.Fatal("servidor deveria iniciar sem allowWrite")
	}
	input := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"review_decision_preview","arguments":{"run_id":"` + run.ID + `","decisions":[{"item_id":"review:R1","decision":"ACCEPT","reason":"manter o critério"}]}}}` + "\n"
	responses := serve(t, server, input)
	preview := toolStructured(t, responses[0])
	previewID, _ := preview["preview_id"].(string)
	if !strings.HasPrefix(previewID, "rd-") {
		t.Fatalf("preview_id = %q", previewID)
	}
	if preview["scope"] != "OK" {
		t.Fatalf("scope = %#v", preview["scope"])
	}
	if diff, _ := preview["spec_diff"].(string); !strings.Contains(diff, "emenda mcp") {
		t.Fatalf("spec_diff = %q", diff)
	}
	if diff, _ := preview["plan_diff"].(string); !strings.Contains(diff, "emenda mcp") {
		t.Fatalf("plan_diff = %q", diff)
	}
	if fp, _ := preview["feedback_fingerprint"].(string); !strings.HasPrefix(fp, "ff-") {
		t.Fatalf("feedback_fingerprint = %q", fp)
	}
	decisions, _ := preview["decisions"].([]any)
	if len(decisions) != 1 || decisions[0].(map[string]any)["decided_by"] != "coordinator" {
		t.Fatalf("decisions = %+v", preview["decisions"])
	}
	path := filepath.Join(cfg.RunsDir(), run.ID, "previews", "review-decision", previewID+".json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("preview não persistido em %s: %v", path, err)
	}
	var persisted pipeline.ReviewDecisionPreview
	if err := json.Unmarshal(data, &persisted); err != nil || persisted.PreviewID != previewID {
		t.Fatalf("preview persistido inválido: %+v err=%v", persisted, err)
	}
	ops, err := control.OpenOperationStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if list, err := ops.List(0); err != nil || len(list) != 0 {
		t.Fatalf("preview não pode enfileirar operação: %+v err=%v", list, err)
	}
}

func TestMCPReviewDecisionBlockedWithoutWriteAndApplyEnqueues(t *testing.T) {
	server, cfg, store := newTestServer(t)
	run, _ := setupMCPReviewDecisionRun(t, server, cfg, store, "run-rd-mcp-apply", []string{"review:R1"})
	previewInput := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"review_decision_preview","arguments":{"run_id":"` + run.ID + `","decisions":[{"item_id":"review:R1","decision":"REJECT","reason":"fora do escopo"}]}}}` + "\n"
	preview := toolStructured(t, serve(t, server, previewInput)[0])
	previewID := preview["preview_id"].(string)

	// Sem allowWrite o callTool recusa a tool de escrita.
	call := func(id, tool, args string) string {
		return `{"jsonrpc":"2.0","id":` + id + `,"method":"tools/call","params":{"name":"` + tool + `","arguments":` + args + `}}` + "\n"
	}
	responses := serve(t, server, call("2", "review_decision", `{"run_id":"`+run.ID+`","preview_id":"`+previewID+`","confirm":true}`))
	if responses[0].Error == nil || !strings.Contains(responses[0].Error.Message, "escrita desabilitada") {
		t.Fatalf("review_decision sem allowWrite deveria ser bloqueada: %+v", responses[0])
	}
	server.allowWrite = true
	if err := control.WriteDaemonInfo(cfg, control.DaemonInfo{PID: os.Getpid(), Workers: 1, Interval: "1m", StartedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	applied := toolStructured(t, serve(t, server, call("3", "review_decision", `{"run_id":"`+run.ID+`","preview_id":"`+previewID+`","confirm":true}`))[0])
	operation, _ := applied["operation"].(map[string]any)
	if operation == nil || operation["action"] != control.ActionReviewDecision || operation["run_id"] != run.ID {
		t.Fatalf("operation = %+v", applied)
	}
	args, _ := operation["args"].(map[string]any)
	if args["preview_id"] != previewID {
		t.Fatalf("args = %+v", args)
	}
	ops, err := control.OpenOperationStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	list, err := ops.List(0)
	if err != nil || len(list) != 1 || list[0].Action != control.ActionReviewDecision {
		t.Fatalf("operações = %+v err=%v", list, err)
	}
}

func TestMCPReviewDecisionInvalidOrExpiredPreviewIsError(t *testing.T) {
	server, cfg, store := newTestServer(t)
	run, _ := setupMCPReviewDecisionRun(t, server, cfg, store, "run-rd-mcp-invalid", []string{"review:R1"})
	server.allowWrite = true
	if err := control.WriteDaemonInfo(cfg, control.DaemonInfo{PID: os.Getpid(), Workers: 1, Interval: "1m", StartedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	preview := toolStructured(t, serve(t, server, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"review_decision_preview","arguments":{"run_id":"`+run.ID+`","decisions":[{"item_id":"review:R1","decision":"REJECT","reason":"fora"}]}}}`+"\n")[0])
	previewID := preview["preview_id"].(string)
	path := filepath.Join(cfg.RunsDir(), run.ID, "previews", "review-decision", previewID+".json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var persisted pipeline.ReviewDecisionPreview
	if err := json.Unmarshal(data, &persisted); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	persisted.CreatedAt = now.Add(-2 * time.Hour)
	persisted.ExpiresAt = persisted.CreatedAt.Add(30 * time.Minute)
	expired, _ := json.MarshalIndent(persisted, "", "  ")
	if err := os.WriteFile(path, append(expired, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	response := serve(t, server, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"review_decision","arguments":{"run_id":"`+run.ID+`","preview_id":"`+previewID+`","confirm":true}}}`+"\n")[0]
	if text := mcpToolResultErrorText(t, response); !strings.Contains(text, "preview expirado ou inválido") {
		t.Fatalf("erro = %q", text)
	}
	// Preview sobre run sem pending_decision também retorna isError.
	run.ExternalReview.PendingDecision = nil
	if err := pipeline.SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	response = serve(t, server, `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"review_decision_preview","arguments":{"run_id":"`+run.ID+`","decisions":[{"item_id":"review:R1","decision":"REJECT","reason":"fora"}]}}}`+"\n")[0]
	if text := mcpToolResultErrorText(t, response); !strings.Contains(text, "pending_decision") {
		t.Fatalf("erro = %q", text)
	}
}

func TestSituationExposesReviewDecisionObservabilityWithoutHost(t *testing.T) {
	server, cfg, store := newTestServer(t)
	cfg.Delivery.ExternalReview = "consume"
	marker := filepath.Join(cfg.Root, "gh-called")
	bin := filepath.Join(cfg.Root, "failbin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\ntouch '" + marker + "'\nexit 1\n"
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	runID := "run-rd-situation"
	taskID := "task-rd-situation"
	decidedAt := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	appliedAt := time.Date(2026, 12, 24, 12, 1, 0, 0, time.UTC)
	run := &pipeline.RunState{
		ID:     runID,
		Task:   source.Task{Source: "folder", ExternalID: taskID, Title: "RD Situation"},
		Source: "folder",
		Status: "paused",
		Stage:  "deliver",
		ExternalReview: &pipeline.ExternalReviewState{
			PendingDecision: []string{"review:R2"},
			Decisions: []pipeline.ExternalReviewDecision{{
				ItemID:      "review:R1",
				Action:      "ACCEPT",
				Reason:      "manter critério",
				DecidedBy:   "alice",
				DecidedAt:   decidedAt,
				PreviewID:   "rd-0123456789abcdef",
				AmendmentID: "amd-0123456789abcdef",
				Status:      "fixed",
				FixedSHA:    "deadbeef123456",
			}},
			Amendments: []pipeline.ExternalReviewAmendment{{
				AmendmentID: "amd-0123456789abcdef",
				PreviewID:   "rd-0123456789abcdef",
				AppliedAt:   appliedAt,
				DecidedBy:   "alice",
				ItemIDs:     []string{"review:R1"},
				Scope:       "OK",
				ScopeReason: "dentro do escopo",
				HistoryPath: "/runs/x/amendments/amd-0123456789abcdef",
			}},
			DecisionResume: &pipeline.ExternalReviewDecisionResume{
				AmendmentID:          "amd-0123456789abcdef",
				AcceptedItemIDs:      []string{"review:R1"},
				Phase:                pipeline.DecisionResumePhaseProportionalBlocked,
				ProportionalAttempts: 2,
				LastError:            "review_blocked",
				ArtifactPath:         "/worktree/.aiw-run/external-review-proportional-blocked.md",
			},
		},
	}
	if err := pipeline.SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	if err := store.Put(state.TaskRecord{Source: "folder", ID: taskID, Status: "paused", RunID: run.ID, Key: "folder:" + taskID}); err != nil {
		t.Fatal(err)
	}
	result := callToolResponse(t, server, "situation", "{}")
	paused, _ := result["paused"].([]any)
	for _, raw := range paused {
		entry, _ := raw.(map[string]any)
		if entry["id"] != taskID {
			continue
		}
		pending, _ := entry["external_review_pending"].([]any)
		if len(pending) != 1 || pending[0] != "review:R2" {
			t.Fatalf("external_review_pending = %+v", entry["external_review_pending"])
		}
		decisions, _ := entry["external_review_decisions"].([]any)
		if len(decisions) != 1 {
			t.Fatalf("external_review_decisions = %+v", entry["external_review_decisions"])
		}
		decision, _ := decisions[0].(map[string]any)
		for key, want := range map[string]any{
			"action": "ACCEPT", "reason": "manter critério", "decided_by": "alice",
			"decided_at": "2026-12-24T12:00:00Z", "status": "fixed", "fixed_sha": "deadbeef123456",
		} {
			if decision[key] != want {
				t.Fatalf("decision[%s] = %#v; esperado %#v (%+v)", key, decision[key], want, decision)
			}
		}
		amendments, _ := entry["external_review_amendments"].([]any)
		if len(amendments) != 1 {
			t.Fatalf("external_review_amendments = %+v", entry["external_review_amendments"])
		}
		amendment, _ := amendments[0].(map[string]any)
		for key, want := range map[string]any{
			"decided_by": "alice", "applied_at": "2026-12-24T12:01:00Z",
			"scope": "OK", "history_path": "/runs/x/amendments/amd-0123456789abcdef",
		} {
			if amendment[key] != want {
				t.Fatalf("amendment[%s] = %#v; esperado %#v (%+v)", key, amendment[key], want, amendment)
			}
		}
		items, _ := amendment["item_ids"].([]any)
		if len(items) != 1 || items[0] != "review:R1" {
			t.Fatalf("amendment.item_ids = %+v", amendment["item_ids"])
		}
		resume, _ := entry["decision_resume"].(map[string]any)
		if resume == nil {
			t.Fatalf("decision_resume ausente: %+v", entry)
		}
		for key, want := range map[string]any{
			"phase": "proportional_blocked", "amendment_id": "amd-0123456789abcdef",
			"proportional_attempts": float64(2), "last_error": "review_blocked",
			"artifact_path": "/worktree/.aiw-run/external-review-proportional-blocked.md",
		} {
			if resume[key] != want {
				t.Fatalf("decision_resume[%s] = %#v; esperado %#v (%+v)", key, resume[key], want, resume)
			}
		}
		if _, err := os.Stat(marker); !os.IsNotExist(err) {
			t.Fatalf("situation não pode consultar o host (gh chamado): %v", err)
		}
		return
	}
	t.Fatalf("task %s ausente de situation.paused: %+v", taskID, paused)
}
