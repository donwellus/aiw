package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/control"
	"github.com/donwellus/aiw/internal/pipeline"
	"github.com/donwellus/aiw/internal/selfupdate"
	"github.com/donwellus/aiw/internal/source"
	"github.com/donwellus/aiw/internal/state"
)

func runScopeMCPGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func newScopeMCPServer(t *testing.T, runID string) (*Server, *config.Config, *pipeline.RunState) {
	t.Helper()
	cfg := &config.Config{
		Root:     t.TempDir(),
		Defaults: config.Defaults{ClaimTTL: config.Duration(time.Hour)},
	}
	store, err := state.Open(cfg.StateDir())
	if err != nil {
		t.Fatal(err)
	}
	worktree := filepath.Join(cfg.Root, "worktree")
	if err := os.MkdirAll(worktree, 0o755); err != nil {
		t.Fatal(err)
	}
	runScopeMCPGit(t, worktree, "init", "-b", "main")
	runScopeMCPGit(t, worktree, "config", "user.email", "test@example.com")
	runScopeMCPGit(t, worktree, "config", "user.name", "Test")
	if err := os.WriteFile(filepath.Join(worktree, "README.md"), []byte("# demo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runScopeMCPGit(t, worktree, "add", "-A")
	runScopeMCPGit(t, worktree, "commit", "-m", "base")
	base := runScopeMCPGit(t, worktree, "rev-parse", "HEAD")

	write := func(rel, content string) {
		t.Helper()
		path := filepath.Join(worktree, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("internal/source/attachments.go", "package source\n")
	write("internal/worktree/snapshot_test.go", "package worktree\n")
	write(".aiw-run/spec.md", "# Spec\n\n`internal/source/attachments.go`\n")
	write(".aiw-run/plan.md", "# Plano\n\n`internal/source/attachments.go`\n")

	run := &pipeline.RunState{
		ID:         runID,
		Task:       source.Task{Source: "folder", ExternalID: "scope-task", Title: "Scope"},
		Source:     "folder",
		Repo:       worktree,
		Worktree:   worktree,
		Branch:     "main",
		BaseCommit: base,
		Status:     "paused",
		Stage:      "review",
		Gates:      map[string]string{"spec": "approved", "plan": "approved"},
		CreatedAt:  time.Now().UTC(),
	}
	for _, name := range []string{"intake", "requirements", "architect", "implement", "test", "review", "deliver"} {
		status := "done"
		if name == "review" {
			status = "gated"
		}
		run.Stages = append(run.Stages, pipeline.StageState{Name: name, Status: status})
	}
	run.ReviewProgress = &pipeline.ReviewProgressState{
		Round:    1,
		Step:     pipeline.ReviewStepReview,
		Blockers: []string{"BLOCKING: internal/worktree/snapshot_test.go:1: fora de escopo"},
	}
	if err := pipeline.SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	server := New(cfg, store, "test", false, strings.NewReader(""), &bytes.Buffer{})
	server.updateProbe = func(_ context.Context, _ selfupdate.Input) selfupdate.Status {
		return selfupdate.Status{FetchState: "skipped"}
	}
	return server, cfg, run
}

func assertScopeToolError(t *testing.T, response testResponse, want string) {
	t.Helper()
	if response.Error != nil {
		t.Fatalf("erro de protocolo inesperado: %+v", response.Error)
	}
	var result struct {
		IsError bool `json:"isError"`
		Content []struct {
			Text string `json:"text"`
		} `json:"content"`
	}
	if err := json.Unmarshal(response.Result, &result); err != nil {
		t.Fatal(err)
	}
	if !result.IsError {
		t.Fatalf("esperava erro de ferramenta: %s", response.Result)
	}
	text := ""
	for _, content := range result.Content {
		text += content.Text
	}
	if !strings.Contains(text, want) {
		t.Fatalf("mensagem = %q, esperado conter %q", text, want)
	}
}

func TestScopeToolsCatalogSchemaAndAnnotations(t *testing.T) {
	server, _, _ := newScopeMCPServer(t, "run-scope-catalog")
	readTools := toolDefinitions(false)
	find := func(tools []map[string]any, name string) map[string]any {
		for _, tool := range tools {
			if tool["name"] == name {
				return tool
			}
		}
		return nil
	}
	if find(readTools, "scope_preview") == nil {
		t.Fatal("scope_preview ausente no catálogo read-only")
	}
	if find(readTools, "scope_apply") != nil {
		t.Fatal("scope_apply não deveria aparecer sem allowWrite")
	}
	if writeTool("scope_apply") != true {
		t.Fatal("writeTool(scope_apply) = false")
	}
	writeTools := toolDefinitions(true)
	preview := find(writeTools, "scope_preview")
	apply := find(writeTools, "scope_apply")
	if preview == nil || apply == nil {
		t.Fatalf("tools ausentes: preview=%v apply=%v", preview, apply)
	}
	previewAnnotations := preview["annotations"].(map[string]any)
	if previewAnnotations["readOnlyHint"] != true {
		t.Fatalf("scope_preview readOnlyHint = %v", previewAnnotations["readOnlyHint"])
	}
	applyAnnotations := apply["annotations"].(map[string]any)
	if applyAnnotations["readOnlyHint"] != false {
		t.Fatalf("scope_apply readOnlyHint = %v", applyAnnotations["readOnlyHint"])
	}
	assertSchema := func(tool map[string]any, wantRequired []string, wantPathsArray bool) {
		t.Helper()
		schema := tool["inputSchema"].(map[string]any)
		requiredSet := map[string]bool{}
		for _, raw := range schema["required"].([]string) {
			requiredSet[raw] = true
		}
		for _, name := range wantRequired {
			if !requiredSet[name] {
				t.Fatalf("%s required sem %q: %v", tool["name"], name, schema["required"])
			}
		}
		if wantPathsArray {
			properties := schema["properties"].(map[string]any)
			paths := properties["paths"].(map[string]any)
			if paths["type"] != "array" || paths["minItems"] != 1 {
				t.Fatalf("%s paths schema = %+v", tool["name"], paths)
			}
		}
	}
	assertSchema(preview, []string{"run_id", "feedback", "paths"}, true)
	assertSchema(apply, []string{"run_id", "preview_id", "feedback", "paths", "confirm"}, true)
	_ = server
}

func TestScopePreviewReadOnlyWithoutDaemonOrAllowWrite(t *testing.T) {
	server, cfg, run := newScopeMCPServer(t, "run-scope-preview")
	server.allowWrite = false
	runPath := filepath.Join(cfg.RunsDir(), run.ID, "run.json")
	before, err := os.ReadFile(runPath)
	if err != nil {
		t.Fatal(err)
	}
	response := callToolResponseRaw(t, server, "scope_preview", `{"run_id":"`+run.ID+`","feedback":"autorizar umask","paths":["./internal//worktree/snapshot_test.go"]}`)
	preview := toolStructured(t, response)
	if preview["preview_id"] == "" || preview["stage"] != "review" || preview["status"] != "paused" {
		t.Fatalf("preview = %+v", preview)
	}
	paths, _ := preview["paths"].([]any)
	if len(paths) != 1 || paths[0] != "internal/worktree/snapshot_test.go" {
		t.Fatalf("paths = %+v", preview["paths"])
	}
	outOfScope, _ := preview["out_of_scope_paths"].([]any)
	if len(outOfScope) != 1 || outOfScope[0] != "internal/worktree/snapshot_test.go" {
		t.Fatalf("out_of_scope_paths = %+v", preview["out_of_scope_paths"])
	}
	stagesReset, _ := preview["stages_reset"].([]any)
	if len(stagesReset) != 1 || stagesReset[0] != "review" {
		t.Fatalf("stages_reset = %+v", preview["stages_reset"])
	}
	after, err := os.ReadFile(runPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Fatal("scope_preview alterou run.json")
	}
	ops, err := control.OpenOperationStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if operations, err := ops.List(0); err != nil || len(operations) != 0 {
		t.Fatalf("preview enfileirou operação: %+v err=%v", operations, err)
	}
}

func TestScopeApplyConfirmationPreviewDaemonBusyAndDispatch(t *testing.T) {
	server, cfg, run := newScopeMCPServer(t, "run-scope-apply")
	server.allowWrite = true
	previewResponse := callToolResponseRaw(t, server, "scope_preview", `{"run_id":"`+run.ID+`","feedback":"autorizar umask","paths":["internal/worktree/snapshot_test.go"]}`)
	preview := toolStructured(t, previewResponse)
	previewID, _ := preview["preview_id"].(string)
	if previewID == "" {
		t.Fatal("preview sem preview_id")
	}
	args := func(fields string) string {
		return `{"run_id":"` + run.ID + `",` + fields + `}`
	}
	assertScopeToolError(t, callToolResponseRaw(t, server, "scope_apply", args(`"preview_id":"`+previewID+`","feedback":"autorizar umask","paths":["internal/worktree/snapshot_test.go"]`)), "scope_apply exige confirm=true")
	assertScopeToolError(t, callToolResponseRaw(t, server, "scope_apply", args(`"preview_id":"","feedback":"autorizar umask","paths":["internal/worktree/snapshot_test.go"],"confirm":true`)), "preview_id obrigatório")
	assertScopeToolError(t, callToolResponseRaw(t, server, "scope_apply", args(`"preview_id":"sp-0000000000000000","feedback":"autorizar umask","paths":["internal/worktree/snapshot_test.go"],"confirm":true`)), "preview expirado ou inválido")
	assertScopeToolError(t, callToolResponseRaw(t, server, "scope_apply", args(`"preview_id":"`+previewID+`","feedback":"autorizar umask","paths":["internal/worktree/snapshot_test.go"],"confirm":true`)), "daemon não está ativo")

	if err := control.WriteDaemonInfo(cfg, control.DaemonInfo{PID: os.Getpid(), Workers: 1, Interval: "1m", StartedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	// Run ocupada retorna busy.
	ops, err := control.OpenOperationStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	busyOp, err := ops.Enqueue(control.ActionResume, run.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	assertScopeToolError(t, callToolResponseRaw(t, server, "scope_apply", args(`"preview_id":"`+previewID+`","feedback":"autorizar umask","paths":["internal/worktree/snapshot_test.go"],"confirm":true`)), "busy:")
	if err := ops.Finish(busyOp.ID, control.StatusSucceeded, map[string]any{"run_id": run.ID}, ""); err != nil {
		t.Fatal(err)
	}

	result := toolStructured(t, callToolResponseRaw(t, server, "scope_apply", args(`"preview_id":"`+previewID+`","feedback":"autorizar umask","paths":["internal/worktree/snapshot_test.go"],"confirm":true`)))
	operation, ok := result["operation"].(map[string]any)
	if !ok {
		t.Fatalf("resultado sem operation: %+v", result)
	}
	if operation["action"] != control.ActionScopeAmend {
		t.Fatalf("action = %v", operation["action"])
	}
	opArgs, _ := operation["args"].(map[string]any)
	if opArgs["preview_id"] != previewID || opArgs["feedback"] != "autorizar umask" {
		t.Fatalf("args = %+v", opArgs)
	}
	paths, _ := opArgs["paths"].([]any)
	if len(paths) != 1 || paths[0] != "internal/worktree/snapshot_test.go" {
		t.Fatalf("args.paths = %+v", opArgs["paths"])
	}
}

func TestRunShowExposesScopeAmendments(t *testing.T) {
	server, cfg, run := newScopeMCPServer(t, "run-scope-show")
	preview, err := control.PreviewScopeAmend(cfg, run.ID, "autorizar umask", []string{"internal/worktree/snapshot_test.go"})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := control.ApplyScopeAmend(cfg, run.ID, "autorizar umask", []string{"internal/worktree/snapshot_test.go"}, preview.PreviewID); err != nil {
		t.Fatal(err)
	}
	result := callToolResponse(t, server, "run_show", `{"run_id":"`+run.ID+`"}`)
	loaded, _ := result["run"].(map[string]any)
	amendments, ok := loaded["scope_amendments"].([]any)
	if !ok || len(amendments) != 1 {
		t.Fatalf("run.scope_amendments = %#v", loaded["scope_amendments"])
	}
	amendment := amendments[0].(map[string]any)
	if amendment["feedback"] != "autorizar umask" || amendment["origin"] != pipeline.ScopeAmendmentOriginHuman {
		t.Fatalf("amendment = %+v", amendment)
	}

	legacy, _, legacyRun := newScopeMCPServer(t, "run-scope-show-legacy")
	result = callToolResponse(t, legacy, "run_show", `{"run_id":"`+legacyRun.ID+`"}`)
	loaded, _ = result["run"].(map[string]any)
	if _, ok := loaded["scope_amendments"]; ok {
		t.Fatalf("run sem emendas não deveria expor scope_amendments: %#v", loaded["scope_amendments"])
	}
}
