package mcpserver

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/pipeline"
	"github.com/donwellus/aiw/internal/state"
)

func mcpEvidenceGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func setupMCPEvidenceFixture(t *testing.T) (*Server, *config.Config, *state.Store) {
	t.Helper()
	server, cfg, store := newTestServer(t)
	server.allowWrite = true
	worktree := filepath.Join(cfg.Root, "worktree-evidence")
	if err := os.MkdirAll(worktree, 0o755); err != nil {
		t.Fatal(err)
	}
	mcpEvidenceGit(t, worktree, "init", "-q", "-b", "main")
	mcpEvidenceGit(t, worktree, "config", "user.email", "test@example.com")
	mcpEvidenceGit(t, worktree, "config", "user.name", "Test")
	if err := os.WriteFile(filepath.Join(worktree, "base.txt"), []byte("base\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mcpEvidenceGit(t, worktree, "add", "base.txt")
	mcpEvidenceGit(t, worktree, "commit", "-q", "-m", "base")
	head := mcpEvidenceGit(t, worktree, "rev-parse", "HEAD")
	if err := os.WriteFile(filepath.Join(worktree, "change.txt"), []byte("novo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run, err := pipeline.LoadRun(cfg, "run-1")
	if err != nil {
		t.Fatal(err)
	}
	run.Status = "paused"
	run.Stage = "review"
	run.Repo = cfg.Root
	run.Worktree = worktree
	run.Branch = "main"
	run.BaseCommit = head
	run.ReviewPending = &pipeline.ReviewPendingState{
		Blockers: []pipeline.ReviewPendingBlocker{
			{ID: "b1", Text: "BLOCKING: change.txt: acesso externo necessário", Missing: "rode o setup", SuggestedCommand: "make setup", Parts: []int{1}, Status: pipeline.ReviewBlockerStatusPending},
			{ID: "b2", Text: "BLOCKING: change.txt: outro bloqueio", Missing: "falta outro dado", Status: pipeline.ReviewBlockerStatusPending},
		},
	}
	if err := pipeline.SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	if err := store.Put(state.TaskRecord{
		Source: "folder", ID: "task-1", Title: "Tarefa 1", Status: "paused",
		RunID: run.ID, Key: "folder:task-1",
	}); err != nil {
		t.Fatal(err)
	}
	return server, cfg, store
}

func evidenceCallError(t *testing.T, server *Server, args map[string]any, want string) {
	t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	input := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"evidence","arguments":` + string(raw) + `}}` + "\n"
	resp := serve(t, server, input)[0]
	if resp.Error != nil {
		text := fmt.Sprintf("%s %v", resp.Error.Message, resp.Error.Data)
		if !strings.Contains(text, want) {
			t.Fatalf("erro JSON-RPC %q não contém %q", text, want)
		}
		return
	}
	var result struct {
		IsError bool `json:"isError"`
		Content []struct {
			Text string `json:"text"`
		} `json:"content"`
	}
	if err := json.Unmarshal(resp.Result, &result); err != nil {
		t.Fatalf("resultado inválido: %s: %v", resp.Result, err)
	}
	if !result.IsError {
		t.Fatalf("chamada deveria falhar: %s", resp.Result)
	}
	text := ""
	for _, item := range result.Content {
		text += item.Text
	}
	if !strings.Contains(text, want) {
		t.Fatalf("erro de ferramenta %q não contém %q", text, want)
	}
}

func TestEvidenceToolCatalogRequiresAllowWrite(t *testing.T) {
	server, cfg, _ := setupMCPEvidenceFixture(t)
	runPath := filepath.Join(cfg.RunsDir(), "run-1", "run.json")
	before, err := os.ReadFile(runPath)
	if err != nil {
		t.Fatal(err)
	}

	hasEvidence := func(allowWrite bool) bool {
		for _, tool := range toolDefinitions(allowWrite) {
			if tool["name"] == "evidence" {
				return true
			}
		}
		return false
	}
	if hasEvidence(false) {
		t.Fatal("evidence não pode aparecer no catálogo com allowWrite=false")
	}
	if !hasEvidence(true) {
		t.Fatal("evidence deveria aparecer no catálogo com allowWrite=true")
	}
	if !writeTool("evidence") {
		t.Fatal("writeTool(evidence) deveria ser true")
	}

	// tools/list sem allowWrite não lista evidence.
	server.allowWrite = false
	resp := serve(t, server, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`+"\n")[0]
	var listed struct {
		Tools []struct {
			Name string `json:"name"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(resp.Result, &listed); err != nil {
		t.Fatal(err)
	}
	for _, tool := range listed.Tools {
		if tool.Name == "evidence" {
			t.Fatalf("evidence exposta em tools/list sem allowWrite: %+v", listed.Tools)
		}
	}

	// Chamada sem allowWrite é rejeitada sem mutar run.json.
	args, _ := json.Marshal(map[string]any{
		"run_id": "run-1", "blockers": []string{"b1"}, "text": "dado", "author": "ana", "confirm": true,
	})
	call := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"evidence","arguments":` + string(args) + `}}` + "\n"
	denied := serve(t, server, call)[0]
	if denied.Error == nil || denied.Error.Code != -32602 {
		t.Fatalf("chamada sem allowWrite deveria ser erro -32602: %+v", denied)
	}
	after, err := os.ReadFile(runPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Fatal("chamada negada mutou run.json")
	}

	// Com allowWrite=true, tools/list lista a tool e o schema exige confirmação/autor.
	server.allowWrite = true
	resp = serve(t, server, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`+"\n")[0]
	if err := json.Unmarshal(resp.Result, &listed); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, tool := range listed.Tools {
		if tool.Name == "evidence" {
			found = true
		}
	}
	if !found {
		t.Fatalf("evidence ausente de tools/list com allowWrite=true: %+v", listed.Tools)
	}
}

func TestEvidenceToolValidationRejectsWithoutMutation(t *testing.T) {
	server, cfg, _ := setupMCPEvidenceFixture(t)
	runPath := filepath.Join(cfg.RunsDir(), "run-1", "run.json")
	before, err := os.ReadFile(runPath)
	if err != nil {
		t.Fatal(err)
	}
	filePath := filepath.Join(t.TempDir(), "ev.txt")
	if err := os.WriteFile(filePath, []byte("dado de arquivo"), 0o644); err != nil {
		t.Fatal(err)
	}
	base := func() map[string]any {
		return map[string]any{
			"run_id": "run-1", "blockers": []string{"b1"}, "text": "dado", "author": "ana", "confirm": true,
		}
	}
	cases := []struct {
		name    string
		mutate  func(map[string]any)
		wantErr string
	}{
		{"confirm ausente", func(args map[string]any) { delete(args, "confirm") }, "confirm=true"},
		{"confirm false", func(args map[string]any) { args["confirm"] = false }, "confirm=true"},
		{"author ausente", func(args map[string]any) { delete(args, "author") }, "author obrigatório"},
		{"author vazio", func(args map[string]any) { args["author"] = "   " }, "author obrigatório"},
		{"blockers vazio", func(args map[string]any) { args["blockers"] = []string{} }, "blockers não vazio"},
		{"text e file", func(args map[string]any) { args["file"] = filePath }, "exatamente um entre text e file"},
		{"sem fonte", func(args map[string]any) { delete(args, "text") }, "exatamente um entre text e file"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			args := base()
			tc.mutate(args)
			evidenceCallError(t, server, args, tc.wantErr)
			after, err := os.ReadFile(runPath)
			if err != nil {
				t.Fatal(err)
			}
			if string(before) != string(after) {
				t.Fatalf("erro %s mutou run.json:\nantes=%s\ndepois=%s", tc.name, before, after)
			}
		})
	}
}

func TestEvidenceToolSuccessAndPendingExposure(t *testing.T) {
	server, cfg, _ := setupMCPEvidenceFixture(t)
	args, _ := json.Marshal(map[string]any{
		"run_id": "run-1", "blockers": []string{"b1"}, "text": "dado humano", "author": "ana", "confirm": true,
	})
	result := callToolResponse(t, server, "evidence", string(args))
	if result["run_id"] != "run-1" || result["message"] == nil ||
		!strings.Contains(result["message"].(string), "aiw resume run-1") {
		t.Fatalf("resultado = %+v", result)
	}
	evidence, ok := result["evidence"].(map[string]any)
	if !ok {
		t.Fatalf("evidence ausente: %+v", result)
	}
	if evidence["id"] != "ev-1" || evidence["author"] != "ana" || evidence["content"] != "dado humano" ||
		int(evidence["bytes"].(float64)) != len("dado humano") || evidence["diff_hash"] == "" {
		t.Fatalf("evidence = %+v", evidence)
	}
	blockerIDs, _ := evidence["blocker_ids"].([]any)
	if len(blockerIDs) != 1 || blockerIDs[0] != "b1" {
		t.Fatalf("blocker_ids = %v", evidence["blocker_ids"])
	}
	pending, ok := result["review_pending"].(map[string]any)
	if !ok {
		t.Fatalf("review_pending ausente: %+v", result)
	}
	blockers := pending["blockers"].([]any)
	if len(blockers) != 2 {
		t.Fatalf("review_pending.blockers = %+v", blockers)
	}
	if blockers[0].(map[string]any)["status"] != pipeline.ReviewBlockerStatusEvidenceRecorded ||
		blockers[1].(map[string]any)["status"] != pipeline.ReviewBlockerStatusPending {
		t.Fatalf("status dos bloqueios = %+v", blockers)
	}
	loaded, err := pipeline.LoadRun(cfg, "run-1")
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Status != "paused" || loaded.ReviewPending.Blockers[0].Status != pipeline.ReviewBlockerStatusEvidenceRecorded ||
		loaded.ReviewPending.Blockers[1].Status != pipeline.ReviewBlockerStatusPending ||
		len(loaded.ReviewPending.Evidence) != 1 {
		t.Fatalf("run persistida inesperada: status=%s pending=%+v", loaded.Status, loaded.ReviewPending)
	}
	events, err := os.ReadFile(filepath.Join(cfg.RunsDir(), "run-1", "events.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(events), "review.evidence.recorded") {
		t.Fatalf("evento review.evidence.recorded ausente:\n%s", events)
	}

	// run_show expõe review_pending com metadados dos bloqueios e evidências.
	show := callToolResponse(t, server, "run_show", `{"run_id":"run-1"}`)
	runMap, ok := show["run"].(map[string]any)
	if !ok {
		t.Fatalf("run_show.run = %+v", show)
	}
	shownPending, ok := runMap["review_pending"].(map[string]any)
	if !ok {
		t.Fatalf("run_show sem review_pending: %+v", runMap)
	}
	shownBlockers, _ := shownPending["blockers"].([]any)
	if len(shownBlockers) != 2 {
		t.Fatalf("run_show blockers = %+v", shownPending["blockers"])
	}
	first := shownBlockers[0].(map[string]any)
	if first["id"] != "b1" || first["text"] != "BLOCKING: change.txt: acesso externo necessário" ||
		first["missing"] != "rode o setup" || first["suggested_command"] != "make setup" ||
		first["status"] != pipeline.ReviewBlockerStatusEvidenceRecorded {
		t.Fatalf("run_show blocker[0] = %+v", first)
	}
	parts, _ := first["parts"].([]any)
	if len(parts) != 1 || parts[0] != float64(1) {
		t.Fatalf("run_show parts = %v", first["parts"])
	}
	shownEvidence, _ := shownPending["evidence"].([]any)
	if len(shownEvidence) != 1 {
		t.Fatalf("run_show evidence = %+v", shownPending["evidence"])
	}
	evidenceMap := shownEvidence[0].(map[string]any)
	if evidenceMap["id"] != "ev-1" || evidenceMap["author"] != "ana" ||
		evidenceMap["diff_hash"] != evidence["diff_hash"] || evidenceMap["content"] != "dado humano" {
		t.Fatalf("run_show evidence[0] = %+v", evidenceMap)
	}

	// situation: bucket paused com review_pending estruturado e reason completo.
	assertPausedReason := func(want ...string) map[string]any {
		t.Helper()
		situation := callToolResponse(t, server, "situation", `{}`)
		paused, ok := situation["paused"].([]any)
		if !ok || len(paused) == 0 {
			t.Fatalf("situation.paused = %+v", situation["paused"])
		}
		entry := paused[0].(map[string]any)
		if entry["status"] != "paused" {
			t.Fatalf("bucket paused status = %v", entry["status"])
		}
		reason, _ := entry["reason"].(string)
		for _, wantText := range want {
			if !strings.Contains(reason, wantText) {
				t.Fatalf("reason %q não contém %q", reason, wantText)
			}
		}
		return entry
	}
	entry := assertPausedReason("rode o setup", "make setup", "aiw evidence run-1 --blocker b1")
	taskPending, ok := entry["review_pending"].(map[string]any)
	if !ok {
		t.Fatalf("situation sem review_pending estruturado: %+v", entry)
	}
	if blockers, _ := taskPending["blockers"].([]any); len(blockers) != 2 {
		t.Fatalf("situation review_pending.blockers = %+v", taskPending["blockers"])
	}

	// Pausa manual mantém precedência do motivo e não regride.
	marker := filepath.Join(cfg.DataDir(), "runs", "run-1", pipeline.PauseMarker)
	if err := os.MkdirAll(filepath.Dir(marker), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(marker, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	assertPausedReason("pausa manual solicitada")
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}

	// Gate escalado sem pendência mantém o motivo atual.
	loaded, err = pipeline.LoadRun(cfg, "run-1")
	if err != nil {
		t.Fatal(err)
	}
	loaded.ReviewPending = nil
	if loaded.Gates == nil {
		loaded.Gates = map[string]string{}
	}
	loaded.Gates["spec"] = "escalated"
	if err := pipeline.SaveRun(cfg, loaded); err != nil {
		t.Fatal(err)
	}
	assertPausedReason("gate spec escalado")
}
