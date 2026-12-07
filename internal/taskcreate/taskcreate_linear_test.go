package taskcreate

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/source"
)

type linearFakeRequest struct {
	Query     string         `json:"query"`
	Variables map[string]any `json:"variables"`
}

type linearFake struct {
	mu          sync.Mutex
	requests    []linearFakeRequest
	teamLabels  []map[string]any
	issueInputs []map[string]any
}

func (f *linearFake) handler(w http.ResponseWriter, r *http.Request) {
	var request linearFakeRequest
	_ = json.NewDecoder(r.Body).Decode(&request)
	f.mu.Lock()
	f.requests = append(f.requests, request)
	f.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	switch {
	case strings.Contains(request.Query, "query TeamCreateMeta"):
		team := map[string]any{
			"id":       "team-1",
			"key":      "ENG",
			"name":     "Engenharia",
			"projects": map[string]any{"nodes": []map[string]any{{"id": "proj-app", "name": "App"}}},
			"labels":   map[string]any{"nodes": f.teamLabels},
			"members": map[string]any{"nodes": []map[string]any{{
				"id": "member-ana", "name": "Ana", "displayName": "Ana", "email": "ana@example.com",
			}}},
		}
		writeFakeGraphQL(w, map[string]any{"teams": map[string]any{"nodes": []any{team}}})
	case strings.Contains(request.Query, "mutation CreateIssueLabel("):
		name, _ := request.Variables["name"].(string)
		writeFakeGraphQL(w, map[string]any{"issueLabelCreate": map[string]any{
			"success":    true,
			"issueLabel": map[string]any{"id": "label-" + strings.ToLower(name), "name": name},
		}})
	case strings.Contains(request.Query, "mutation CreateIssue("):
		input, _ := request.Variables["input"].(map[string]any)
		f.mu.Lock()
		f.issueInputs = append(f.issueInputs, input)
		f.mu.Unlock()
		writeFakeGraphQL(w, map[string]any{"issueCreate": map[string]any{
			"success": true,
			"issue": map[string]any{
				"id":          "uuid-created",
				"identifier":  "ENG-123",
				"title":       "Nova feature",
				"description": "Corpo",
				"url":         "https://linear.app/eng/issue/ENG-123",
				"state":       map[string]any{"name": "Todo"},
				"labels":      map[string]any{"nodes": []any{map[string]any{"name": "aiw"}}},
				"assignee":    nil,
			},
		}})
	default:
		writeFakeGraphQL(w, map[string]any{})
	}
}

func writeFakeGraphQL(w http.ResponseWriter, data map[string]any) {
	_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
}

func (f *linearFake) count(substr string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	total := 0
	for _, request := range f.requests {
		if strings.Contains(request.Query, substr) {
			total++
		}
	}
	return total
}

func (f *linearFake) lastIssueInput() map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.issueInputs) == 0 {
		return nil
	}
	return f.issueInputs[len(f.issueInputs)-1]
}

func linearTestConfig(t *testing.T, serverURL string) *config.Config {
	t.Helper()
	t.Setenv("LINEAR_TEST_KEY", "test-key")
	return &config.Config{
		Root:          t.TempDir(),
		DefaultSource: "linear",
		Sources: map[string]config.SourceConfig{
			"linear": {
				Driver:    "linear",
				Team:      "ENG",
				Project:   "App",
				RepoPath:  "./app",
				Endpoint:  serverURL,
				APIKeyEnv: "LINEAR_TEST_KEY",
				Labels:    []string{"aiw"},
			},
		},
		Workspace: config.WorkspaceConfig{DefaultRepo: "."},
	}
}

func TestPrepareAndCreateLinear(t *testing.T) {
	fake := &linearFake{}
	server := httptest.NewServer(http.HandlerFunc(fake.handler))
	defer server.Close()
	cfg := linearTestConfig(t, server.URL)
	service := New(cfg)
	ctx := context.Background()
	draft := source.TaskDraft{
		Title:       "Nova feature",
		Description: "Contexto suficiente.",
		Acceptance:  []string{"Funciona."},
	}
	preview, err := service.Prepare(ctx, draft)
	if err != nil {
		t.Fatal(err)
	}
	if preview.PreviewID == "" {
		t.Fatal("preview_id vazio")
	}
	if preview.Source != "linear" {
		t.Fatalf("source = %q", preview.Source)
	}
	if len(preview.Draft.Labels) != 1 || preview.Draft.Labels[0] != "aiw" {
		t.Fatalf("labels = %v", preview.Draft.Labels)
	}
	if !strings.Contains(preview.Body, "- [ ] Funciona.") {
		t.Fatalf("body sem checklist:\n%s", preview.Body)
	}
	if strings.Contains(preview.Body, "aiw:depends-on") {
		t.Fatalf("body com bloco de dependências:\n%s", preview.Body)
	}
	result, err := service.Create(ctx, Request{Draft: draft, PreviewID: preview.PreviewID})
	if err != nil {
		t.Fatal(err)
	}
	if result.Source != "linear" || result.ExternalID != "ENG-123" {
		t.Fatalf("result = %+v", result)
	}
	if result.URL != "https://linear.app/eng/issue/ENG-123" {
		t.Fatalf("URL = %q", result.URL)
	}
	if got := fake.count("query TeamCreateMeta"); got != 1 {
		t.Fatalf("TeamCreateMeta = %d, esperado 1", got)
	}
	if got := fake.count("mutation CreateIssueLabel("); got != 1 {
		t.Fatalf("CreateIssueLabel = %d, esperado 1", got)
	}
	if got := fake.count("mutation CreateIssue("); got != 1 {
		t.Fatalf("CreateIssue = %d, esperado 1", got)
	}
	input := fake.lastIssueInput()
	if input["projectId"] != "proj-app" {
		t.Fatalf("projectId = %v", input["projectId"])
	}
	labelIDs, _ := input["labelIds"].([]any)
	if len(labelIDs) != 1 || labelIDs[0] != "label-aiw" {
		t.Fatalf("labelIds = %v", input["labelIds"])
	}
}

func TestPrepareLinearRejectsAttachments(t *testing.T) {
	fake := &linearFake{}
	server := httptest.NewServer(http.HandlerFunc(fake.handler))
	defer server.Close()
	cfg := linearTestConfig(t, server.URL)
	service := New(cfg)
	image := filepath.Join(t.TempDir(), "wireframe.png")
	if err := os.WriteFile(image, []byte("png"), 0o644); err != nil {
		t.Fatal(err)
	}
	draft := source.TaskDraft{
		Title:                 "Com anexo",
		Description:           "Compare com a imagem.",
		Acceptance:            []string{"Layout confere."},
		Attachments:           []string{image},
		AttachmentsAuthorized: true,
	}
	_, err := service.Prepare(context.Background(), draft)
	if err == nil || !strings.Contains(err.Error(), "não suporta anexos") {
		t.Fatalf("erro = %v", err)
	}
	if fake.count("") != 0 {
		t.Fatal("requisições inesperadas ao fake")
	}
}

func TestPrepareLinearRejectsDependencies(t *testing.T) {
	fake := &linearFake{}
	server := httptest.NewServer(http.HandlerFunc(fake.handler))
	defer server.Close()
	cfg := linearTestConfig(t, server.URL)
	service := New(cfg)
	draft := source.TaskDraft{
		Title:       "Depende",
		Description: "Contexto suficiente.",
		Acceptance:  []string{"Funciona."},
		DependsOn:   []string{"72"},
	}
	_, err := service.Prepare(context.Background(), draft)
	if err == nil || !strings.Contains(err.Error(), "não suporta dependências") {
		t.Fatalf("erro = %v", err)
	}
	if fake.count("") != 0 {
		t.Fatal("requisições inesperadas ao fake")
	}
}

func TestPrepareGitHubAllowsAuthorizedAttachment(t *testing.T) {
	binDir := t.TempDir()
	gh := filepath.Join(binDir, "gh")
	if err := os.WriteFile(gh, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	cfg := &config.Config{
		Root:          t.TempDir(),
		DefaultSource: "github",
		Sources: map[string]config.SourceConfig{
			"github": {Driver: "github", Repo: "owner/repo", RepoPath: "."},
		},
		Workspace: config.WorkspaceConfig{DefaultRepo: "."},
	}
	service := New(cfg)
	image := filepath.Join(t.TempDir(), "wireframe.png")
	if err := os.WriteFile(image, []byte("png"), 0o644); err != nil {
		t.Fatal(err)
	}
	draft := source.TaskDraft{
		Title:                 "Com anexo",
		Description:           "Compare com a imagem.",
		Acceptance:            []string{"Layout confere."},
		Attachments:           []string{image},
		AttachmentsAuthorized: true,
	}
	preview, err := service.Prepare(context.Background(), draft)
	if err != nil {
		t.Fatal(err)
	}
	if len(preview.Attachments) != 1 || preview.Attachments[0] != image {
		t.Fatalf("attachments = %v", preview.Attachments)
	}
	if strings.Contains(preview.Body, "aiw:depends-on") {
		t.Fatalf("body com bloco de dependências:\n%s", preview.Body)
	}
}
