package linear

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/source"
)

type gqlRequest struct {
	Query     string         `json:"query"`
	Variables map[string]any `json:"variables"`
}

type linearNamed struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type linearMember struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	DisplayName string `json:"displayName"`
	Email       string `json:"email"`
}

// linearTeamFixture guarda os metadados do time em formato "plano"; o handler
// converte para o wrapper GraphQL ({"nodes": ...}) com wire().
type linearTeamFixture struct {
	ID       string
	Key      string
	Name     string
	Projects []linearNamed
	Labels   []linearNamed
	Members  []linearMember
}

func (t linearTeamFixture) wire() map[string]any {
	return map[string]any{
		"id":       t.ID,
		"key":      t.Key,
		"name":     t.Name,
		"projects": map[string]any{"nodes": t.Projects},
		"labels":   map[string]any{"nodes": t.Labels},
		"members":  map[string]any{"nodes": t.Members},
	}
}

type linearIssueNode struct {
	ID          string
	Identifier  string
	Title       string
	Description string
	URL         string
	CreatedAt   time.Time
	UpdatedAt   time.Time
	State       linearNamed
	Labels      []linearNamed
	Assignee    *linearNamed
}

func (n linearIssueNode) wire() map[string]any {
	var assignee any
	if n.Assignee != nil {
		assignee = map[string]any{"name": n.Assignee.Name}
	}
	return map[string]any{
		"id":          n.ID,
		"identifier":  n.Identifier,
		"title":       n.Title,
		"description": n.Description,
		"url":         n.URL,
		"createdAt":   n.CreatedAt,
		"updatedAt":   n.UpdatedAt,
		"state":       map[string]any{"name": n.State.Name},
		"labels":      map[string]any{"nodes": n.Labels},
		"assignee":    assignee,
	}
}

type linearServer struct {
	mu       sync.Mutex
	requests []gqlRequest

	teams            []linearTeamFixture
	labelCreateFails bool
	labelCreateID    string
	issueCreateFails bool
	createdIssue     linearIssueNode
}

func (s *linearServer) handler(w http.ResponseWriter, r *http.Request) {
	var request gqlRequest
	_ = json.NewDecoder(r.Body).Decode(&request)
	s.mu.Lock()
	s.requests = append(s.requests, request)
	teams := append([]linearTeamFixture(nil), s.teams...)
	labelCreateFails := s.labelCreateFails
	labelCreateID := s.labelCreateID
	issueCreateFails := s.issueCreateFails
	createdIssue := s.createdIssue
	s.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	switch {
	case strings.Contains(request.Query, "query Issues"):
		_, _ = w.Write([]byte(`{"data":{"issues":{"nodes":[
			{"id":"uuid-1","identifier":"ENG-1","title":"Primeira","description":"Descrição\n- [ ] critério A\n- [x] critério B","url":"https://linear.app/eng/issue/ENG-1","createdAt":"2026-01-01T00:00:00Z","updatedAt":"2026-01-02T00:00:00Z","state":{"name":"Todo"},"labels":{"nodes":[{"name":"aiw"}]},"assignee":{"name":"ana"},"comments":{"nodes":[{"body":"comentário","createdAt":"2026-01-03T00:00:00Z","user":{"name":"bia"}}]}},
			{"id":"uuid-2","identifier":"ENG-2","title":"Concluída","description":"x","url":"https://linear.app/eng/issue/ENG-2","createdAt":"2026-01-01T00:00:00Z","updatedAt":"2026-01-02T00:00:00Z","state":{"name":"Done"},"labels":{"nodes":[{"name":"aiw"}]},"assignee":null,"comments":{"nodes":[]}}
		]}}}`))
	case strings.Contains(request.Query, "query Issue("):
		_, _ = w.Write([]byte(`{"data":{"issue":{"id":"uuid-1","identifier":"ENG-1","title":"Primeira","description":"Descrição\n- [ ] critério A\n- [x] critério B","url":"https://linear.app/eng/issue/ENG-1","createdAt":"2026-01-01T00:00:00Z","updatedAt":"2026-01-02T00:00:00Z","state":{"name":"Todo"},"labels":{"nodes":[{"name":"aiw"}]},"assignee":{"name":"ana"},"comments":{"nodes":[{"body":"comentário","createdAt":"2026-01-03T00:00:00Z","user":{"name":"bia"}}]}}}}`))
	case strings.Contains(request.Query, "query IssueByNumber"):
		_, _ = w.Write([]byte(`{"data":{"issues":{"nodes":[]}}}`))
	case strings.Contains(request.Query, "query States"):
		_, _ = w.Write([]byte(`{"data":{"workflowStates":{"nodes":[{"id":"state-progress","name":"In Progress"},{"id":"state-done","name":"Done"},{"id":"state-todo","name":"Todo"},{"id":"state-canceled","name":"Canceled"}]}}}`))
	case strings.Contains(request.Query, "mutation UpdateIssue"):
		_, _ = w.Write([]byte(`{"data":{"issueUpdate":{"success":true}}}`))
	case strings.Contains(request.Query, "mutation AddComment"):
		_, _ = w.Write([]byte(`{"data":{"commentCreate":{"success":true}}}`))
	case strings.Contains(request.Query, "query Check"):
		_, _ = w.Write([]byte(`{"data":{"viewer":{"id":"user-1","name":"Tester"},"teams":{"nodes":[{"id":"team-1","key":"ENG"}]}}}`))
	case strings.Contains(request.Query, "query TeamCreateMeta"):
		nodes := make([]any, 0, len(teams))
		for _, team := range teams {
			nodes = append(nodes, team.wire())
		}
		writeGraphQL(w, map[string]any{"teams": map[string]any{"nodes": nodes}})
	case strings.Contains(request.Query, "mutation CreateIssueLabel("):
		name, _ := request.Variables["name"].(string)
		id := labelCreateID
		if id == "" {
			id = "label-" + strings.ToLower(name)
		}
		writeGraphQL(w, map[string]any{"issueLabelCreate": map[string]any{
			"success":    !labelCreateFails,
			"issueLabel": map[string]any{"id": id, "name": name},
		}})
	case strings.Contains(request.Query, "mutation CreateIssue("):
		writeGraphQL(w, map[string]any{"issueCreate": map[string]any{
			"success": !issueCreateFails,
			"issue":   createdIssue.wire(),
		}})
	default:
		_, _ = w.Write([]byte(`{"data":{}}`))
	}
}

func writeGraphQL(w http.ResponseWriter, data map[string]any) {
	_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
}

func (s *linearServer) snapshot() []gqlRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]gqlRequest{}, s.requests...)
}

func (s *linearServer) count(substr string) int {
	total := 0
	for _, request := range s.snapshot() {
		if strings.Contains(request.Query, substr) {
			total++
		}
	}
	return total
}

func (s *linearServer) countIssueCreates() int {
	return s.count("mutation CreateIssue(")
}

func (s *linearServer) countLabelCreates() int {
	return s.count("mutation CreateIssueLabel(")
}

func (s *linearServer) lastRequest(substr string) (gqlRequest, bool) {
	requests := s.snapshot()
	for index := len(requests) - 1; index >= 0; index-- {
		if strings.Contains(requests[index].Query, substr) {
			return requests[index], true
		}
	}
	return gqlRequest{}, false
}

func (s *linearServer) issueInput(t *testing.T) map[string]any {
	t.Helper()
	request, ok := s.lastRequest("mutation CreateIssue(")
	if !ok {
		t.Fatal("nenhuma mutation CreateIssue registrada")
	}
	raw, ok := request.Variables["input"]
	if !ok {
		t.Fatalf("CreateIssue sem input: %+v", request.Variables)
	}
	input, ok := raw.(map[string]any)
	if !ok {
		t.Fatalf("input em formato inesperado: %T", raw)
	}
	return input
}

func newTestDriver(t *testing.T, server *httptest.Server) *Driver {
	return newTestDriverWithConfig(t, server, nil)
}

func newTestDriverWithConfig(t *testing.T, server *httptest.Server, mutate func(*config.SourceConfig)) *Driver {
	t.Helper()
	t.Setenv("LINEAR_TEST_KEY", "test-key")
	sc := config.SourceConfig{
		Driver:       "linear",
		Team:         "ENG",
		RepoPath:     "./app",
		APIKeyEnv:    "LINEAR_TEST_KEY",
		Endpoint:     server.URL,
		Labels:       []string{"aiw"},
		States:       []string{"Todo", "In Progress"},
		RunningState: "In Progress",
		DoneState:    "Done",
		FailedState:  "Todo",
		PendingState: "Todo",
	}
	if mutate != nil {
		mutate(&sc)
	}
	driver, err := New("linear", t.TempDir(), sc)
	if err != nil {
		t.Fatal(err)
	}
	return driver
}

func TestListFetchAndCheck(t *testing.T) {
	collector := &linearServer{}
	server := httptest.NewServer(http.HandlerFunc(collector.handler))
	defer server.Close()
	driver := newTestDriver(t, server)

	refs, err := driver.List(context.Background(), source.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(refs) != 1 || refs[0].ID != "ENG-1" || refs[0].ProviderID != "uuid-1" {
		t.Fatalf("refs inesperados: %+v", refs)
	}
	task, err := driver.Fetch(context.Background(), refs[0])
	if err != nil {
		t.Fatal(err)
	}
	if task.Title != "Primeira" || task.Assignee != "ana" || task.Status != "Todo" {
		t.Fatalf("task inesperada: %+v", task)
	}
	if len(task.Acceptance) != 2 || len(task.Comments) != 1 {
		t.Fatalf("acceptance/comments inesperados: %+v", task)
	}
	if !strings.HasSuffix(task.RepoHint, "app") || task.ContentHash == "" {
		t.Fatalf("repo/hash inesperados: %+v", task)
	}
	if err := driver.Check(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestWriteBack(t *testing.T) {
	collector := &linearServer{}
	server := httptest.NewServer(http.HandlerFunc(collector.handler))
	defer server.Close()
	driver := newTestDriver(t, server)
	ctx := context.Background()
	ref := source.Ref{Source: "linear", ID: "ENG-1", ProviderID: "uuid-1"}

	if err := driver.MarkRunning(ctx, ref, "run-1"); err != nil {
		t.Fatal(err)
	}
	if err := driver.MarkDone(ctx, ref, source.RunResult{RunID: "run-1", Branch: "aiw/run-1", PRURL: "https://github.com/owner/repo/pull/1", CostUSD: 0.01}); err != nil {
		t.Fatal(err)
	}
	if err := driver.MarkFailed(ctx, ref, context.DeadlineExceeded); err != nil {
		t.Fatal(err)
	}
	if err := driver.MarkPending(ctx, ref); err != nil {
		t.Fatal(err)
	}
	if err := driver.Comment(ctx, ref, "comentário extra"); err != nil {
		t.Fatal(err)
	}

	collector.mu.Lock()
	requests := append([]gqlRequest{}, collector.requests...)
	collector.mu.Unlock()
	var states []string
	var comments int
	for _, request := range requests {
		if strings.Contains(request.Query, "mutation UpdateIssue") {
			states = append(states, request.Variables["stateId"].(string))
		}
		if strings.Contains(request.Query, "mutation AddComment") {
			comments++
		}
	}
	wantStates := []string{"state-progress", "state-done", "state-todo", "state-todo"}
	if len(states) != len(wantStates) {
		t.Fatalf("estados = %v", states)
	}
	for i := range wantStates {
		if states[i] != wantStates[i] {
			t.Fatalf("estados = %v, esperado %v", states, wantStates)
		}
	}
	if comments != 3 {
		t.Fatalf("comentários = %d, esperado 3", comments)
	}
}

func testLinearRef() source.Ref {
	return source.Ref{Source: "linear", ID: "ENG-1", ProviderID: "uuid-1"}
}

func lastCommentBody(t *testing.T, collector *linearServer) string {
	t.Helper()
	request, ok := collector.lastRequest("mutation AddComment")
	if !ok {
		t.Fatal("nenhum comentário registrado")
	}
	body, _ := request.Variables["body"].(string)
	return body
}

func lastStateID(t *testing.T, collector *linearServer) string {
	t.Helper()
	request, ok := collector.lastRequest("mutation UpdateIssue")
	if !ok {
		t.Fatal("nenhuma mutation UpdateIssue registrada")
	}
	stateID, _ := request.Variables["stateId"].(string)
	return stateID
}

func TestMarkFailedNonePreservesState(t *testing.T) {
	collector := &linearServer{}
	server := httptest.NewServer(http.HandlerFunc(collector.handler))
	defer server.Close()
	driver := newTestDriverWithConfig(t, server, func(sc *config.SourceConfig) {
		sc.FailedState = "none"
	})
	err := driver.MarkFailed(context.Background(), testLinearRef(), errors.New("falha X"))
	if err != nil {
		t.Fatal(err)
	}
	if got := collector.count("mutation UpdateIssue"); got != 0 {
		t.Fatalf("UpdateIssue = %d, esperado 0", got)
	}
	if got := collector.count("mutation AddComment"); got != 1 {
		t.Fatalf("AddComment = %d, esperado 1", got)
	}
	body := lastCommentBody(t, collector)
	if !strings.Contains(body, "aiw: run falhou.") || !strings.Contains(body, "falha X") {
		t.Fatalf("comentário = %q", body)
	}
}

func TestMarkFailedNamedState(t *testing.T) {
	collector := &linearServer{}
	server := httptest.NewServer(http.HandlerFunc(collector.handler))
	defer server.Close()
	driver := newTestDriverWithConfig(t, server, func(sc *config.SourceConfig) {
		sc.FailedState = "Done"
	})
	if err := driver.MarkFailed(context.Background(), testLinearRef(), errors.New("falha Y")); err != nil {
		t.Fatal(err)
	}
	if got := collector.count("mutation UpdateIssue"); got != 1 {
		t.Fatalf("UpdateIssue = %d, esperado 1", got)
	}
	if got := lastStateID(t, collector); got != "state-done" {
		t.Fatalf("stateId = %q", got)
	}
	if body := lastCommentBody(t, collector); !strings.Contains(body, "falha Y") {
		t.Fatalf("comentário = %q", body)
	}
}

func TestMarkCanceledState(t *testing.T) {
	collector := &linearServer{}
	server := httptest.NewServer(http.HandlerFunc(collector.handler))
	defer server.Close()
	driver := newTestDriverWithConfig(t, server, func(sc *config.SourceConfig) {
		sc.CanceledState = "Canceled"
	})
	if err := driver.MarkCanceled(context.Background(), testLinearRef()); err != nil {
		t.Fatal(err)
	}
	if got := lastStateID(t, collector); got != "state-canceled" {
		t.Fatalf("stateId = %q", got)
	}
	if body := lastCommentBody(t, collector); body != "aiw: run cancelada." {
		t.Fatalf("comentário = %q", body)
	}
	if err := driver.MarkPending(context.Background(), testLinearRef()); err != nil {
		t.Fatal(err)
	}
	if got := lastStateID(t, collector); got != "state-todo" {
		t.Fatalf("stateId pending = %q", got)
	}
}

func TestMarkCanceledWithoutStateFallsBackToPending(t *testing.T) {
	collector := &linearServer{}
	server := httptest.NewServer(http.HandlerFunc(collector.handler))
	defer server.Close()
	driver := newTestDriver(t, server)
	if err := driver.MarkCanceled(context.Background(), testLinearRef()); err != nil {
		t.Fatal(err)
	}
	if got := lastStateID(t, collector); got != "state-todo" {
		t.Fatalf("stateId = %q", got)
	}
	if got := collector.count("mutation AddComment"); got != 0 {
		t.Fatalf("AddComment = %d, esperado 0", got)
	}
}

func TestMarkCanceledMissingState(t *testing.T) {
	collector := &linearServer{}
	server := httptest.NewServer(http.HandlerFunc(collector.handler))
	defer server.Close()
	driver := newTestDriverWithConfig(t, server, func(sc *config.SourceConfig) {
		sc.CanceledState = "Nope"
	})
	err := driver.MarkCanceled(context.Background(), testLinearRef())
	if err == nil || !strings.Contains(err.Error(), `estado "Nope" não encontrado no time ENG`) {
		t.Fatalf("erro = %v", err)
	}
	if got := collector.count("mutation UpdateIssue"); got != 0 {
		t.Fatalf("UpdateIssue = %d, esperado 0", got)
	}
	if got := collector.count("mutation AddComment"); got != 0 {
		t.Fatalf("AddComment = %d, esperado 0", got)
	}
}

func TestCloseIssueMovesToCanceledState(t *testing.T) {
	collector := &linearServer{}
	server := httptest.NewServer(http.HandlerFunc(collector.handler))
	defer server.Close()
	driver := newTestDriverWithConfig(t, server, func(sc *config.SourceConfig) {
		sc.CanceledState = "Canceled"
	})
	if err := driver.CloseIssue(context.Background(), testLinearRef(), "duplicada"); err != nil {
		t.Fatal(err)
	}
	if got := lastStateID(t, collector); got != "state-canceled" {
		t.Fatalf("stateId = %q", got)
	}
	if body := lastCommentBody(t, collector); !strings.Contains(body, "aiw: issue fechada: duplicada") {
		t.Fatalf("comentário = %q", body)
	}
}

func TestCloseIssueCommentsWhenCommentDisabled(t *testing.T) {
	collector := &linearServer{}
	server := httptest.NewServer(http.HandlerFunc(collector.handler))
	defer server.Close()
	disabled := false
	driver := newTestDriverWithConfig(t, server, func(sc *config.SourceConfig) {
		sc.CanceledState = "Canceled"
		sc.Comment = &disabled
	})
	if err := driver.CloseIssue(context.Background(), testLinearRef(), "fora de escopo"); err != nil {
		t.Fatal(err)
	}
	if got := lastStateID(t, collector); got != "state-canceled" {
		t.Fatalf("stateId = %q", got)
	}
	if body := lastCommentBody(t, collector); !strings.Contains(body, "aiw: issue fechada: fora de escopo") {
		t.Fatalf("comentário = %q", body)
	}
}

func TestCloseIssueRequiresCanceledState(t *testing.T) {
	collector := &linearServer{}
	server := httptest.NewServer(http.HandlerFunc(collector.handler))
	defer server.Close()
	driver := newTestDriver(t, server)
	err := driver.CloseIssue(context.Background(), testLinearRef(), "duplicada")
	if err == nil || !strings.Contains(err.Error(), "canceled_state") || !strings.Contains(err.Error(), "tasks.canceled_state") {
		t.Fatalf("erro = %v", err)
	}
	if got := len(collector.snapshot()); got != 0 {
		t.Fatalf("requests = %d, esperado 0", got)
	}
}

func TestCloseIssueLinearMissingState(t *testing.T) {
	collector := &linearServer{}
	server := httptest.NewServer(http.HandlerFunc(collector.handler))
	defer server.Close()
	driver := newTestDriverWithConfig(t, server, func(sc *config.SourceConfig) {
		sc.CanceledState = "Nope"
	})
	err := driver.CloseIssue(context.Background(), testLinearRef(), "duplicada")
	if err == nil || !strings.Contains(err.Error(), `estado "Nope" não encontrado no time ENG`) {
		t.Fatalf("erro = %v", err)
	}
	if got := collector.count("mutation UpdateIssue"); got != 0 {
		t.Fatalf("UpdateIssue = %d, esperado 0", got)
	}
	if got := collector.count("mutation AddComment"); got != 0 {
		t.Fatalf("AddComment = %d, esperado 0", got)
	}
}

func TestCloseIssueWriteBackDisabled(t *testing.T) {
	collector := &linearServer{}
	server := httptest.NewServer(http.HandlerFunc(collector.handler))
	defer server.Close()
	disabled := false
	driver := newTestDriverWithConfig(t, server, func(sc *config.SourceConfig) {
		sc.WriteBack = &disabled
		sc.CanceledState = "Canceled"
	})
	err := driver.CloseIssue(context.Background(), testLinearRef(), "duplicada")
	if err == nil || err.Error() != "write-back desabilitado na fonte linear" {
		t.Fatalf("erro = %v", err)
	}
	if got := len(collector.snapshot()); got != 0 {
		t.Fatalf("requests = %d, esperado 0", got)
	}
}

func TestStateMappingDefaults(t *testing.T) {
	collector := &linearServer{}
	server := httptest.NewServer(http.HandlerFunc(collector.handler))
	defer server.Close()
	driver := newTestDriverWithConfig(t, server, func(sc *config.SourceConfig) {
		sc.RunningState = ""
		sc.DoneState = ""
		sc.FailedState = ""
		sc.PendingState = ""
		sc.CanceledState = ""
	})
	mapping := driver.StateMapping()
	if mapping.Running != "In Progress" || mapping.Done != "Done" || mapping.Failed != "Todo" || mapping.Pending != "Todo" || mapping.Canceled != "" {
		t.Fatalf("mapping = %+v", mapping)
	}

	custom := newTestDriverWithConfig(t, server, func(sc *config.SourceConfig) {
		sc.RunningState = "Doing"
		sc.DoneState = "Shipped"
		sc.FailedState = "none"
		sc.PendingState = "Backlog"
		sc.CanceledState = "Canceled"
	})
	mapping = custom.StateMapping()
	if mapping.Running != "Doing" || mapping.Done != "Shipped" || mapping.Failed != "none" || mapping.Pending != "Backlog" || mapping.Canceled != "Canceled" {
		t.Fatalf("mapping custom = %+v", mapping)
	}
}
