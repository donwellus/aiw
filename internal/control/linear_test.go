package control

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/pipeline"
	"github.com/donwellus/aiw/internal/source"
	"github.com/donwellus/aiw/internal/state"
)

type linearRequest struct {
	Query     string         `json:"query"`
	Variables map[string]any `json:"variables"`
}

// linearControlServer é uma fixture GraphQL mínima para exercitar o driver
// Linear pelo pacote control.
type linearControlServer struct {
	mu       sync.Mutex
	requests []linearRequest
}

func (s *linearControlServer) handler(w http.ResponseWriter, r *http.Request) {
	var request linearRequest
	_ = json.NewDecoder(r.Body).Decode(&request)
	s.mu.Lock()
	s.requests = append(s.requests, request)
	s.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	switch {
	case strings.Contains(request.Query, "query IssueByNumber"):
		writeLinearData(w, map[string]any{"issues": map[string]any{"nodes": []any{
			map[string]any{
				"id":          "uuid-1",
				"identifier":  "ENG-1",
				"title":       "Primeira",
				"description": "corpo",
				"url":         "https://linear.app/eng/issue/ENG-1",
				"state":       map[string]any{"name": "Todo"},
				"labels":      map[string]any{"nodes": []any{}},
				"assignee":    nil,
				"comments":    map[string]any{"nodes": []any{}},
			},
		}}})
	case strings.Contains(request.Query, "query States"):
		writeLinearData(w, map[string]any{"workflowStates": map[string]any{"nodes": []any{
			map[string]any{"id": "state-progress", "name": "In Progress"},
			map[string]any{"id": "state-done", "name": "Done"},
			map[string]any{"id": "state-todo", "name": "Todo"},
			map[string]any{"id": "state-canceled", "name": "Canceled"},
		}}})
	case strings.Contains(request.Query, "mutation UpdateIssue"):
		writeLinearData(w, map[string]any{"issueUpdate": map[string]any{"success": true}})
	case strings.Contains(request.Query, "mutation AddComment"):
		writeLinearData(w, map[string]any{"commentCreate": map[string]any{"success": true}})
	case strings.Contains(request.Query, "query Check"):
		writeLinearData(w, map[string]any{
			"viewer": map[string]any{"id": "user-1", "name": "Tester"},
			"teams":  map[string]any{"nodes": []any{map[string]any{"id": "team-1", "key": "ENG"}}},
		})
	default:
		writeLinearData(w, map[string]any{})
	}
}

func writeLinearData(w http.ResponseWriter, data map[string]any) {
	_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
}

func (s *linearControlServer) snapshot() []linearRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]linearRequest{}, s.requests...)
}

func (s *linearControlServer) count(substr string) int {
	total := 0
	for _, request := range s.snapshot() {
		if strings.Contains(request.Query, substr) {
			total++
		}
	}
	return total
}

func (s *linearControlServer) lastStateID() string {
	requests := s.snapshot()
	for index := len(requests) - 1; index >= 0; index-- {
		if strings.Contains(requests[index].Query, "mutation UpdateIssue") {
			stateID, _ := requests[index].Variables["stateId"].(string)
			return stateID
		}
	}
	return ""
}

func (s *linearControlServer) comments() []string {
	requests := s.snapshot()
	var bodies []string
	for _, request := range requests {
		if !strings.Contains(request.Query, "mutation AddComment") {
			continue
		}
		body, _ := request.Variables["body"].(string)
		bodies = append(bodies, body)
	}
	return bodies
}

func newLinearControlConfig(t *testing.T, serverURL string, mutate func(*config.SourceConfig)) *config.Config {
	t.Helper()
	sc := config.SourceConfig{
		Driver:        "linear",
		Team:          "ENG",
		APIKeyEnv:     "LINEAR_TEST_KEY",
		Endpoint:      serverURL,
		RunningState:  "In Progress",
		DoneState:     "Done",
		FailedState:   "Todo",
		PendingState:  "Todo",
		CanceledState: "Canceled",
	}
	if mutate != nil {
		mutate(&sc)
	}
	t.Setenv("LINEAR_TEST_KEY", "test-key")
	return &config.Config{
		Root:          t.TempDir(),
		DefaultSource: "linear",
		Sources:       map[string]config.SourceConfig{"linear": sc},
	}
}

func TestCancelPausedLinearUsesCanceledState(t *testing.T) {
	fixture := &linearControlServer{}
	server := httptest.NewServer(http.HandlerFunc(fixture.handler))
	defer server.Close()
	cfg := newLinearControlConfig(t, server.URL, nil)
	store, err := state.Open(cfg.StateDir())
	if err != nil {
		t.Fatal(err)
	}
	run := &pipeline.RunState{
		ID:     "run-linear-cancel",
		Task:   source.Task{Source: "linear", ExternalID: "ENG-1", Title: "Tarefa"},
		Source: "linear",
		Ref:    source.Ref{Source: "linear", ID: "ENG-1", ProviderID: "uuid-1"},
		Status: "paused",
	}
	if err := pipeline.SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	if err := store.Put(state.TaskRecord{Source: "linear", ID: "ENG-1", Status: "paused", RunID: run.ID}); err != nil {
		t.Fatal(err)
	}
	result, err := Cancel(context.Background(), cfg, store, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !result.Canceled || result.Status != "canceled" {
		t.Fatalf("cancel = %+v", result)
	}
	if got := fixture.lastStateID(); got != "state-canceled" {
		t.Fatalf("stateId = %q", got)
	}
	comments := strings.Join(fixture.comments(), "\n")
	if !strings.Contains(comments, "aiw: run cancelada.") {
		t.Fatalf("comentários = %q", comments)
	}
}

func TestCloseIssueLinearMovesToCanceledState(t *testing.T) {
	fixture := &linearControlServer{}
	server := httptest.NewServer(http.HandlerFunc(fixture.handler))
	defer server.Close()
	cfg := newLinearControlConfig(t, server.URL, nil)
	store, err := state.Open(cfg.StateDir())
	if err != nil {
		t.Fatal(err)
	}
	result, err := CloseIssue(context.Background(), cfg, store, "ENG-1", "duplicada", false)
	if err != nil {
		t.Fatal(err)
	}
	if !result.Closed {
		t.Fatalf("result = %+v", result)
	}
	if got := fixture.lastStateID(); got != "state-canceled" {
		t.Fatalf("stateId = %q", got)
	}
	comments := strings.Join(fixture.comments(), "\n")
	if !strings.Contains(comments, "aiw: issue fechada: duplicada") {
		t.Fatalf("comentários = %q", comments)
	}
}

func TestCloseIssueLinearWithoutCanceledState(t *testing.T) {
	fixture := &linearControlServer{}
	server := httptest.NewServer(http.HandlerFunc(fixture.handler))
	defer server.Close()
	cfg := newLinearControlConfig(t, server.URL, func(sc *config.SourceConfig) {
		sc.CanceledState = ""
	})
	store, err := state.Open(cfg.StateDir())
	if err != nil {
		t.Fatal(err)
	}
	_, err = CloseIssue(context.Background(), cfg, store, "ENG-1", "duplicada", false)
	if err == nil || !strings.Contains(err.Error(), "canceled_state") || !strings.Contains(err.Error(), "tasks.canceled_state") {
		t.Fatalf("erro = %v", err)
	}
	if got := fixture.count("mutation UpdateIssue"); got != 0 {
		t.Fatalf("UpdateIssue = %d, esperado 0", got)
	}
	if got := fixture.count("mutation AddComment"); got != 0 {
		t.Fatalf("AddComment = %d, esperado 0", got)
	}
}

func TestCloseIssueLinearMissingState(t *testing.T) {
	fixture := &linearControlServer{}
	server := httptest.NewServer(http.HandlerFunc(fixture.handler))
	defer server.Close()
	cfg := newLinearControlConfig(t, server.URL, func(sc *config.SourceConfig) {
		sc.CanceledState = "Nope"
	})
	store, err := state.Open(cfg.StateDir())
	if err != nil {
		t.Fatal(err)
	}
	_, err = CloseIssue(context.Background(), cfg, store, "ENG-1", "duplicada", false)
	if err == nil || !strings.Contains(err.Error(), `estado "Nope" não encontrado no time ENG`) {
		t.Fatalf("erro = %v", err)
	}
	if got := fixture.count("mutation UpdateIssue"); got != 0 {
		t.Fatalf("UpdateIssue = %d, esperado 0", got)
	}
	if got := fixture.count("mutation AddComment"); got != 0 {
		t.Fatalf("AddComment = %d, esperado 0", got)
	}
}

func TestCloseIssueLinearCommentsWhenCommentDisabled(t *testing.T) {
	fixture := &linearControlServer{}
	server := httptest.NewServer(http.HandlerFunc(fixture.handler))
	defer server.Close()
	disabled := false
	cfg := newLinearControlConfig(t, server.URL, func(sc *config.SourceConfig) {
		sc.Comment = &disabled
	})
	store, err := state.Open(cfg.StateDir())
	if err != nil {
		t.Fatal(err)
	}
	result, err := CloseIssue(context.Background(), cfg, store, "ENG-1", "fora de escopo", false)
	if err != nil {
		t.Fatal(err)
	}
	if !result.Closed {
		t.Fatalf("result = %+v", result)
	}
	if got := fixture.lastStateID(); got != "state-canceled" {
		t.Fatalf("stateId = %q", got)
	}
	comments := strings.Join(fixture.comments(), "\n")
	if !strings.Contains(comments, "aiw: issue fechada: fora de escopo") {
		t.Fatalf("comentários = %q", comments)
	}
}

func TestCloseIssueLinearCancelRun(t *testing.T) {
	fixture := &linearControlServer{}
	server := httptest.NewServer(http.HandlerFunc(fixture.handler))
	defer server.Close()
	cfg := newLinearControlConfig(t, server.URL, nil)
	store, err := state.Open(cfg.StateDir())
	if err != nil {
		t.Fatal(err)
	}
	run := &pipeline.RunState{
		ID:     "run-linear-close",
		Task:   source.Task{Source: "linear", ExternalID: "ENG-1", Title: "Tarefa"},
		Source: "linear",
		Ref:    source.Ref{Source: "linear", ID: "ENG-1", ProviderID: "uuid-1"},
		Status: "paused",
	}
	if err := pipeline.SaveRun(cfg, run); err != nil {
		t.Fatal(err)
	}
	if err := store.Put(state.TaskRecord{Source: "linear", ID: "ENG-1", Status: "paused", RunID: run.ID}); err != nil {
		t.Fatal(err)
	}
	result, err := CloseIssue(context.Background(), cfg, store, "ENG-1", "substituída", true)
	if err != nil {
		t.Fatal(err)
	}
	if !result.Closed || !result.Canceled {
		t.Fatalf("result = %+v", result)
	}
	if got := fixture.lastStateID(); got != "state-canceled" {
		t.Fatalf("stateId final = %q", got)
	}
	comments := strings.Join(fixture.comments(), "\n")
	if !strings.Contains(comments, "aiw: issue fechada: substituída") {
		t.Fatalf("comentários = %q", comments)
	}
}
