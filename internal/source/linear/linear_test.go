package linear

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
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

	issueNodes            []linearIssueNode
	issuesByID            map[string]linearIssueNode
	requireAssigneeFilter bool
	applyIssueFilter      bool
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
	var issueNodes []linearIssueNode
	if s.issueNodes != nil {
		issueNodes = append([]linearIssueNode{}, s.issueNodes...)
	}
	var issuesByID map[string]linearIssueNode
	if s.issuesByID != nil {
		issuesByID = make(map[string]linearIssueNode, len(s.issuesByID))
		for id, node := range s.issuesByID {
			issuesByID[id] = node
		}
	}
	requireAssigneeFilter := s.requireAssigneeFilter
	applyIssueFilter := s.applyIssueFilter
	s.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	switch {
	case strings.Contains(request.Query, "query Issues"):
		if issueNodes != nil {
			if requireAssigneeFilter && !hasAssigneeFilter(request.Variables) {
				issueNodes = []linearIssueNode{}
			}
			// applyIssueFilter simula apenas state/labels.some/labels.every;
			// team, project e assignee não são aplicados pelo fake.
			if applyIssueFilter {
				filter, _ := request.Variables["filter"].(map[string]any)
				issueNodes = filterIssueNodes(issueNodes, filter)
			}

			offset := 0
			if after, _ := request.Variables["after"].(string); after != "" {
				if parsed, err := strconv.Atoi(after); err == nil && parsed >= 0 && parsed <= len(issueNodes) {
					offset = parsed
				}
			}
			if offset > len(issueNodes) {
				offset = len(issueNodes)
			}
			first := intVariable(request.Variables["first"])
			if first <= 0 || first > len(issueNodes)-offset {
				first = len(issueNodes) - offset
			}
			end := offset + first

			nodes := make([]any, 0, end-offset)
			for _, node := range issueNodes[offset:end] {
				nodes = append(nodes, node.wire())
			}
			writeGraphQL(w, map[string]any{"issues": map[string]any{
				"pageInfo": map[string]any{
					"hasNextPage": end < len(issueNodes),
					"endCursor":   strconv.Itoa(end),
				},
				"nodes": nodes,
			}})
			return
		}
		_, _ = w.Write([]byte(`{"data":{"issues":{"nodes":[
			{"id":"uuid-1","identifier":"ENG-1","title":"Primeira","description":"Descrição\n- [ ] critério A\n- [x] critério B","url":"https://linear.app/eng/issue/ENG-1","createdAt":"2026-01-01T00:00:00Z","updatedAt":"2026-01-02T00:00:00Z","state":{"name":"Todo"},"labels":{"nodes":[{"name":"aiw"}]},"assignee":{"name":"ana"},"comments":{"nodes":[{"body":"comentário","createdAt":"2026-01-03T00:00:00Z","user":{"name":"bia"}}]}},
			{"id":"uuid-2","identifier":"ENG-2","title":"Concluída","description":"x","url":"https://linear.app/eng/issue/ENG-2","createdAt":"2026-01-01T00:00:00Z","updatedAt":"2026-01-02T00:00:00Z","state":{"name":"Done"},"labels":{"nodes":[{"name":"aiw"}]},"assignee":null,"comments":{"nodes":[]}}
		]}}}`))
	case strings.Contains(request.Query, "query Issue("):
		if issuesByID != nil {
			id, _ := request.Variables["id"].(string)
			node, ok := issuesByID[id]
			if !ok {
				_, _ = w.Write([]byte(`{"data":{"issue":null}}`))
				return
			}
			writeGraphQL(w, map[string]any{"issue": node.wire()})
			return
		}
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

func hasAssigneeFilter(variables map[string]any) bool {
	filter, ok := variables["filter"].(map[string]any)
	if !ok {
		return false
	}
	return filter["assignee"] != nil
}

func intVariable(value any) int {
	if number, ok := value.(float64); ok {
		return int(number)
	}
	return 0
}

func lookupString(value any, keys ...string) (string, bool) {
	for _, key := range keys {
		node, ok := value.(map[string]any)
		if !ok {
			return "", false
		}
		value, ok = node[key]
		if !ok {
			return "", false
		}
	}
	text, ok := value.(string)
	return text, ok
}

func issueFilterConditions(filter map[string]any) []map[string]any {
	raw, _ := filter["and"].([]any)
	conditions := make([]map[string]any, 0, len(raw))
	for _, item := range raw {
		if condition, ok := item.(map[string]any); ok {
			conditions = append(conditions, condition)
		}
	}
	return conditions
}

func issueFilterStateNames(filter map[string]any) []string {
	state, _ := filter["state"].(map[string]any)
	raw, _ := state["or"].([]any)
	names := make([]string, 0, len(raw))
	for _, item := range raw {
		if name, ok := lookupString(item, "name", "eqIgnoreCase"); ok {
			names = append(names, name)
		}
	}
	return names
}

func issueFilterRequiredLabels(filter map[string]any) []string {
	labels := make([]string, 0)
	for _, condition := range issueFilterConditions(filter) {
		if name, ok := lookupString(condition, "labels", "some", "name", "eqIgnoreCase"); ok {
			labels = append(labels, name)
		}
	}
	return labels
}

func issueFilterExcludedLabels(filter map[string]any) []string {
	labels := make([]string, 0)
	for _, condition := range issueFilterConditions(filter) {
		// O driver emite um every por label excluído; não há forma
		// alternativa a suportar no fake.
		if name, ok := lookupString(condition, "labels", "every", "name", "neqIgnoreCase"); ok {
			labels = append(labels, name)
		}
	}
	return labels
}

func issueFilterSingularState(filter map[string]any) (string, bool) {
	for _, condition := range issueFilterConditions(filter) {
		if name, ok := lookupString(condition, "state", "name", "eqIgnoreCase"); ok {
			return name, true
		}
	}
	return "", false
}

func issueMatchesFilter(node linearIssueNode, filter map[string]any) bool {
	states := issueFilterStateNames(filter)
	if len(states) > 0 && !containsFold(states, node.State.Name) {
		return false
	}
	if state, ok := issueFilterSingularState(filter); ok && !containsFold([]string{state}, node.State.Name) {
		return false
	}
	for _, label := range issueFilterRequiredLabels(filter) {
		if !nodeHasLabel(node, label) {
			return false
		}
	}
	for _, label := range issueFilterExcludedLabels(filter) {
		if nodeHasLabel(node, label) {
			return false
		}
	}
	return true
}

func filterIssueNodes(nodes []linearIssueNode, filter map[string]any) []linearIssueNode {
	if filter == nil {
		return nodes
	}
	filtered := make([]linearIssueNode, 0, len(nodes))
	for _, node := range nodes {
		if issueMatchesFilter(node, filter) {
			filtered = append(filtered, node)
		}
	}
	return filtered
}

func containsFold(values []string, want string) bool {
	for _, value := range values {
		if strings.EqualFold(strings.TrimSpace(value), strings.TrimSpace(want)) {
			return true
		}
	}
	return false
}

func nodeHasLabel(node linearIssueNode, want string) bool {
	for _, label := range node.Labels {
		if strings.EqualFold(strings.TrimSpace(label.Name), strings.TrimSpace(want)) {
			return true
		}
	}
	return false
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

func issueFilterFrom(t *testing.T, request gqlRequest) map[string]any {
	t.Helper()
	raw, ok := request.Variables["filter"]
	if !ok {
		t.Fatalf("requisição sem variables.filter: %+v", request.Variables)
	}
	filter, ok := raw.(map[string]any)
	if !ok {
		t.Fatalf("variables.filter em formato inesperado: %T", raw)
	}
	return filter
}

func filterValue(t *testing.T, filter map[string]any, keys ...string) any {
	t.Helper()
	var current any = filter
	for _, key := range keys {
		node, ok := current.(map[string]any)
		if !ok {
			t.Fatalf("caminho %v: %q não é objeto (%T)", keys, key, current)
		}
		value, ok := node[key]
		if !ok {
			t.Fatalf("caminho %v: chave %q ausente", keys, key)
		}
		current = value
	}
	return current
}

func assertFilterKeysAbsent(t *testing.T, filter map[string]any, keys ...string) {
	t.Helper()
	for _, key := range keys {
		if _, ok := filter[key]; ok {
			t.Fatalf("filter não deveria conter %q: %+v", key, filter)
		}
	}
}

func andConditions(t *testing.T, filter map[string]any) []map[string]any {
	t.Helper()
	raw, ok := filter["and"].([]any)
	if !ok {
		t.Fatalf("filter.and ausente ou inválido: %+v", filter)
	}
	conditions := make([]map[string]any, 0, len(raw))
	for _, item := range raw {
		condition, ok := item.(map[string]any)
		if !ok {
			t.Fatalf("condição and inválida: %T", item)
		}
		conditions = append(conditions, condition)
	}
	return conditions
}

func andHas(t *testing.T, filter map[string]any, want string, keys ...string) bool {
	t.Helper()
	for _, condition := range andConditions(t, filter) {
		if got, ok := lookupString(condition, keys...); ok && got == want {
			return true
		}
	}
	return false
}

func stateOrNames(t *testing.T, filter map[string]any) []string {
	t.Helper()
	state, ok := filter["state"].(map[string]any)
	if !ok {
		t.Fatalf("filter.state ausente: %+v", filter)
	}
	raw, ok := state["or"].([]any)
	if !ok {
		t.Fatalf("filter.state.or ausente: %+v", state)
	}
	names := make([]string, 0, len(raw))
	for _, item := range raw {
		condition, ok := item.(map[string]any)
		if !ok {
			t.Fatalf("condição state.or inválida: %T", item)
		}
		name, ok := lookupString(condition, "name", "eqIgnoreCase")
		if !ok {
			t.Fatalf("state.or sem name.eqIgnoreCase: %+v", condition)
		}
		names = append(names, name)
	}
	return names
}

func issueNodeFixture(identifier, state string, labels ...string) linearIssueNode {
	named := make([]linearNamed, 0, len(labels))
	for _, label := range labels {
		named = append(named, linearNamed{ID: "label-" + strings.ToLower(label), Name: label})
	}
	return linearIssueNode{
		ID:         "uuid-" + strings.ToLower(identifier),
		Identifier: identifier,
		Title:      "Issue " + identifier,
		URL:        "https://linear.app/eng/issue/" + identifier,
		UpdatedAt:  time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
		State:      linearNamed{Name: state},
		Labels:     named,
	}
}

func TestListAssigneeFilter(t *testing.T) {
	const email = "ana@example.com"
	const userID = "7b1c2d3e-4f5a-6b7c-8d9e-0f1a2b3c4d5e"

	tests := []struct {
		name      string
		assignee  string
		wantIsMe  bool
		wantEmail string
		wantID    string
	}{
		{name: "me", assignee: "me", wantIsMe: true},
		{name: "me com caixa e espaços", assignee: " ME ", wantIsMe: true},
		{name: "Me", assignee: "Me", wantIsMe: true},
		{name: "e-mail", assignee: email, wantEmail: email},
		{name: "ID", assignee: userID, wantID: userID},
		{name: "ausente", assignee: ""},
		{name: "em branco", assignee: "   "},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			collector := &linearServer{}
			server := httptest.NewServer(http.HandlerFunc(collector.handler))
			defer server.Close()
			driver := newTestDriverWithConfig(t, server, func(sc *config.SourceConfig) {
				sc.Assignee = test.assignee
			})

			refs, err := driver.List(context.Background(), source.Filter{})
			if err != nil {
				t.Fatal(err)
			}
			if len(refs) != 1 || refs[0].ID != "ENG-1" || refs[0].ProviderID != "uuid-1" {
				t.Fatalf("refs inesperados: %+v", refs)
			}
			request, ok := collector.lastRequest("query Issues")
			if !ok {
				t.Fatal("nenhuma query Issues registrada")
			}
			filter := issueFilterFrom(t, request)
			if got := filterValue(t, filter, "team", "key", "eq"); got != "ENG" {
				t.Fatalf("team.key.eq = %v", got)
			}
			assignee, ok := filter["assignee"].(map[string]any)
			switch {
			case test.wantIsMe:
				if !ok {
					t.Fatalf("filter.assignee ausente: %+v", filter)
				}
				if got := filterValue(t, assignee, "isMe", "eq"); got != true {
					t.Fatalf("assignee.isMe.eq = %v", got)
				}
				assertFilterKeysAbsent(t, assignee, "email", "id")
			case test.wantEmail != "":
				if !ok {
					t.Fatalf("filter.assignee ausente: %+v", filter)
				}
				if got := filterValue(t, assignee, "email", "eq"); got != test.wantEmail {
					t.Fatalf("assignee.email.eq = %v", got)
				}
				assertFilterKeysAbsent(t, assignee, "isMe", "id")
				if strings.Contains(request.Query, test.wantEmail) {
					t.Fatalf("e-mail interpolado na query: %s", request.Query)
				}
			case test.wantID != "":
				if !ok {
					t.Fatalf("filter.assignee ausente: %+v", filter)
				}
				if got := filterValue(t, assignee, "id", "eq"); got != test.wantID {
					t.Fatalf("assignee.id.eq = %v", got)
				}
				assertFilterKeysAbsent(t, assignee, "isMe", "email")
				if strings.Contains(request.Query, test.wantID) {
					t.Fatalf("ID interpolado na query: %s", request.Query)
				}
			default:
				if ok {
					t.Fatalf("filter.assignee deveria estar ausente: %+v", assignee)
				}
			}
			if got := collector.count("viewer"); got != 0 {
				t.Fatalf("List não deveria consultar viewer, encontrou %d", got)
			}
		})
	}
}

func TestListAssigneeFilterCombinesWithTeamAndProject(t *testing.T) {
	collector := &linearServer{}
	server := httptest.NewServer(http.HandlerFunc(collector.handler))
	defer server.Close()
	driver := newTestDriverWithConfig(t, server, func(sc *config.SourceConfig) {
		sc.Project = "App"
		sc.Assignee = "me"
	})

	if _, err := driver.List(context.Background(), source.Filter{}); err != nil {
		t.Fatal(err)
	}
	request, ok := collector.lastRequest("query Issues")
	if !ok {
		t.Fatal("nenhuma query Issues registrada")
	}
	filter := issueFilterFrom(t, request)
	if got := filterValue(t, filter, "team", "key", "eq"); got != "ENG" {
		t.Fatalf("team.key.eq = %v", got)
	}
	if got := filterValue(t, filter, "project", "name", "eq"); got != "App" {
		t.Fatalf("project.name.eq = %v", got)
	}
	if got := filterValue(t, filter, "assignee", "isMe", "eq"); got != true {
		t.Fatalf("assignee.isMe.eq = %v", got)
	}
	states := stateOrNames(t, filter)
	slices.Sort(states)
	if !slices.Equal(states, []string{"In Progress", "Todo"}) {
		t.Fatalf("state.or = %v, esperado [In Progress Todo]", states)
	}
	if got := len(andConditions(t, filter)); got != 1 {
		t.Fatalf("and tem %d condições, esperado 1: %+v", got, filter["and"])
	}
	if !andHas(t, filter, "aiw", "labels", "some", "name", "eqIgnoreCase") {
		t.Fatalf("and sem condição de label aiw: %+v", filter["and"])
	}
	if andHas(t, filter, "Todo", "state", "name", "eqIgnoreCase") {
		t.Fatalf("and não deveria ter condição de estado com source.Filter.State vazio: %+v", filter["and"])
	}
}

func TestListAssigneeFilterIndependentOfLimit(t *testing.T) {
	collector := &linearServer{
		requireAssigneeFilter: true,
		issueNodes: []linearIssueNode{{
			ID:         "uuid-1",
			Identifier: "ENG-1",
			Title:      "Primeira",
			State:      linearNamed{Name: "Todo"},
			Labels:     []linearNamed{{Name: "aiw"}},
			Assignee:   &linearNamed{Name: "ana"},
		}},
	}
	server := httptest.NewServer(http.HandlerFunc(collector.handler))
	defer server.Close()

	// sc.Limit é o config.SourceConfig.Limit, não source.Filter.Limit.
	driver := newTestDriverWithConfig(t, server, func(sc *config.SourceConfig) {
		sc.Limit = 1
		sc.Assignee = "me"
	})
	refs, err := driver.List(context.Background(), source.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(refs) != 1 || refs[0].ID != "ENG-1" {
		t.Fatalf("refs inesperados: %+v", refs)
	}

	withoutFilter := newTestDriverWithConfig(t, server, func(sc *config.SourceConfig) {
		sc.Limit = 1
		sc.Assignee = ""
	})
	refs, err = withoutFilter.List(context.Background(), source.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(refs) != 0 {
		t.Fatalf("sem filtro no servidor, refs deveriam ser vazias: %+v", refs)
	}

	issuesRequests := make([]gqlRequest, 0, 2)
	for _, request := range collector.snapshot() {
		if strings.Contains(request.Query, "query Issues") {
			issuesRequests = append(issuesRequests, request)
		}
	}
	if len(issuesRequests) != 2 {
		t.Fatalf("queries Issues = %d, esperado 2", len(issuesRequests))
	}
	if got := issuesRequests[0].Variables["first"]; got != float64(1) {
		t.Fatalf("variables.first = %v, esperado 1", got)
	}
	if !hasAssigneeFilter(issuesRequests[0].Variables) {
		t.Fatalf("primeira query deveria ter filtro de assignee: %+v", issuesRequests[0].Variables)
	}
	if hasAssigneeFilter(issuesRequests[1].Variables) {
		t.Fatalf("segunda query não deveria ter filtro de assignee: %+v", issuesRequests[1].Variables)
	}
}

func TestListAssigneeFilterIsServerSide(t *testing.T) {
	collector := &linearServer{
		issueNodes: []linearIssueNode{{
			ID:         "uuid-1",
			Identifier: "ENG-1",
			Title:      "Primeira",
			State:      linearNamed{Name: "Todo"},
			Labels:     []linearNamed{{Name: "aiw"}},
			Assignee:   &linearNamed{Name: "Ana"},
		}},
	}
	server := httptest.NewServer(http.HandlerFunc(collector.handler))
	defer server.Close()
	driver := newTestDriverWithConfig(t, server, func(sc *config.SourceConfig) {
		sc.Assignee = "outra@example.com"
	})

	refs, err := driver.List(context.Background(), source.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(refs) != 1 || refs[0].ID != "ENG-1" {
		t.Fatalf("assignee não deveria ser comparado no cliente: %+v", refs)
	}
}

func TestFetchIgnoresAssigneeFilter(t *testing.T) {
	collector := &linearServer{
		issuesByID: map[string]linearIssueNode{
			"uuid-2": {
				ID:         "uuid-2",
				Identifier: "ENG-2",
				Title:      "Concluída",
				State:      linearNamed{Name: "Done"},
				Assignee:   &linearNamed{Name: "bia"},
			},
		},
	}
	server := httptest.NewServer(http.HandlerFunc(collector.handler))
	defer server.Close()
	driver := newTestDriverWithConfig(t, server, func(sc *config.SourceConfig) {
		sc.Assignee = "me"
	})

	task, err := driver.Fetch(context.Background(), source.Ref{Source: "linear", ID: "ENG-2", ProviderID: "uuid-2"})
	if err != nil {
		t.Fatal(err)
	}
	if task.ExternalID != "ENG-2" || task.Assignee != "bia" {
		t.Fatalf("task inesperada: %+v", task)
	}
	request, ok := collector.lastRequest("query Issue(")
	if !ok {
		t.Fatal("nenhuma query Issue( registrada")
	}
	if len(request.Variables) != 1 {
		t.Fatalf("variables = %+v, esperado apenas id", request.Variables)
	}
	if got := request.Variables["id"]; got != "uuid-2" {
		t.Fatalf("variables.id = %v", got)
	}
	if strings.Contains(request.Query, "filter") || strings.Contains(request.Query, "IssueFilter") {
		t.Fatalf("Fetch não deveria enviar filtro: %s", request.Query)
	}
}

func issueRequests(collector *linearServer) []gqlRequest {
	requests := make([]gqlRequest, 0)
	for _, request := range collector.snapshot() {
		if strings.Contains(request.Query, "query Issues") {
			requests = append(requests, request)
		}
	}
	return requests
}

func refIDs(refs []source.Ref) []string {
	ids := make([]string, 0, len(refs))
	for _, ref := range refs {
		ids = append(ids, ref.ID)
	}
	return ids
}

func TestListSendsStatesAndLabelsInGraphQLFilter(t *testing.T) {
	collector := &linearServer{}
	server := httptest.NewServer(http.HandlerFunc(collector.handler))
	defer server.Close()
	driver := newTestDriverWithConfig(t, server, func(sc *config.SourceConfig) {
		sc.Project = "App"
		sc.Assignee = "me"
		sc.States = []string{"Todo", " In Progress ", ""}
		sc.Labels = []string{"aiw"}
		sc.ExcludeLabels = []string{"aiw:done"}
	})

	_, err := driver.List(context.Background(), source.Filter{
		State:         "Todo",
		Labels:        []string{"extra"},
		ExcludeLabels: []string{"skip"},
	})
	if err != nil {
		t.Fatal(err)
	}
	request, ok := collector.lastRequest("query Issues")
	if !ok {
		t.Fatal("nenhuma query Issues registrada")
	}
	filter := issueFilterFrom(t, request)
	if got := filterValue(t, filter, "team", "key", "eq"); got != "ENG" {
		t.Fatalf("team.key.eq = %v", got)
	}
	if got := filterValue(t, filter, "project", "name", "eq"); got != "App" {
		t.Fatalf("project.name.eq = %v", got)
	}
	if got := filterValue(t, filter, "assignee", "isMe", "eq"); got != true {
		t.Fatalf("assignee.isMe.eq = %v", got)
	}
	states := stateOrNames(t, filter)
	slices.Sort(states)
	if !slices.Equal(states, []string{"In Progress", "Todo"}) {
		t.Fatalf("state.or = %v, esperado [In Progress Todo]", states)
	}
	conditions := andConditions(t, filter)
	if len(conditions) != 5 {
		t.Fatalf("and tem %d condições, esperado 5: %+v", len(conditions), conditions)
	}
	for _, test := range []struct {
		value string
		keys  []string
	}{
		{"Todo", []string{"state", "name", "eqIgnoreCase"}},
		{"aiw", []string{"labels", "some", "name", "eqIgnoreCase"}},
		{"extra", []string{"labels", "some", "name", "eqIgnoreCase"}},
		{"aiw:done", []string{"labels", "every", "name", "neqIgnoreCase"}},
		{"skip", []string{"labels", "every", "name", "neqIgnoreCase"}},
	} {
		if !andHas(t, filter, test.value, test.keys...) {
			t.Fatalf("and sem condição %q em %v: %+v", test.value, test.keys, conditions)
		}
	}
	for _, want := range []string{
		"$after: String",
		"$filter: IssueFilter!",
		"filter: $filter",
		"orderBy: updatedAt",
		"pageInfo { hasNextPage endCursor }",
	} {
		if !strings.Contains(request.Query, want) {
			t.Fatalf("query sem %q: %s", want, request.Query)
		}
	}
	for _, forbidden := range []string{"aiw", "extra", "skip", "Todo", "In Progress", "ENG", "App"} {
		if strings.Contains(request.Query, forbidden) {
			t.Fatalf("valor %q interpolado na query: %s", forbidden, request.Query)
		}
	}
}

func TestListPaginatesUntilLimit(t *testing.T) {
	collector := &linearServer{
		applyIssueFilter: true,
		issueNodes: []linearIssueNode{
			issueNodeFixture("ENG-1", "Todo", "aiw"),
			issueNodeFixture("ENG-2", "Done", "aiw"),
			issueNodeFixture("ENG-3", "Todo", "aiw"),
			issueNodeFixture("ENG-4", "In Progress", "aiw"),
			issueNodeFixture("ENG-5", "Backlog", "aiw"),
		},
	}
	server := httptest.NewServer(http.HandlerFunc(collector.handler))
	defer server.Close()
	driver := newTestDriverWithConfig(t, server, func(sc *config.SourceConfig) {
		sc.Limit = 3
	})
	driver.pageSize = 2

	refs, err := driver.List(context.Background(), source.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"ENG-1", "ENG-3", "ENG-4"}
	if got := refIDs(refs); !slices.Equal(got, want) {
		t.Fatalf("refs = %v, esperado %v", got, want)
	}

	requests := issueRequests(collector)
	if len(requests) != 2 {
		t.Fatalf("queries Issues = %d, esperado 2", len(requests))
	}
	if _, ok := requests[0].Variables["after"]; ok {
		t.Fatalf("primeira requisição não deveria ter after: %+v", requests[0].Variables)
	}
	if got := requests[0].Variables["first"]; got != float64(2) {
		t.Fatalf("first da primeira requisição = %v, esperado 2", got)
	}
	if got := requests[1].Variables["after"]; got != "2" {
		t.Fatalf("after da segunda requisição = %v, esperado \"2\"", got)
	}
	if got := requests[1].Variables["first"]; got != float64(1) {
		t.Fatalf("first da segunda requisição = %v, esperado 1", got)
	}
}

func TestListLimitCountsEligibleIssues(t *testing.T) {
	t.Run("atinge limite", func(t *testing.T) {
		collector := &linearServer{issueNodes: []linearIssueNode{
			issueNodeFixture("ENG-1", "Todo", "aiw"),
			issueNodeFixture("ENG-2", "Done", "aiw"),
			issueNodeFixture("ENG-3", "Todo"),
			issueNodeFixture("ENG-4", "Todo", "aiw"),
			issueNodeFixture("ENG-5", "Todo", "aiw"),
		}}
		server := httptest.NewServer(http.HandlerFunc(collector.handler))
		defer server.Close()
		driver := newTestDriverWithConfig(t, server, func(sc *config.SourceConfig) {
			sc.Limit = 3
		})
		driver.pageSize = 2

		refs, err := driver.List(context.Background(), source.Filter{})
		if err != nil {
			t.Fatal(err)
		}
		want := []string{"ENG-1", "ENG-4", "ENG-5"}
		if got := refIDs(refs); !slices.Equal(got, want) {
			t.Fatalf("refs = %v, esperado %v", got, want)
		}
		requests := issueRequests(collector)
		if len(requests) != 3 {
			t.Fatalf("queries Issues = %d, esperado 3", len(requests))
		}
		wantFirsts := []float64{2, 2, 1}
		for index, request := range requests {
			if got := request.Variables["first"]; got != wantFirsts[index] {
				t.Fatalf("first da requisição %d = %v, esperado %v", index, got, wantFirsts[index])
			}
		}
	})

	t.Run("esgota páginas", func(t *testing.T) {
		collector := &linearServer{issueNodes: []linearIssueNode{
			issueNodeFixture("ENG-1", "Todo", "aiw"),
			issueNodeFixture("ENG-2", "Done", "aiw"),
			issueNodeFixture("ENG-3", "Todo"),
			issueNodeFixture("ENG-4", "Todo", "aiw"),
		}}
		server := httptest.NewServer(http.HandlerFunc(collector.handler))
		defer server.Close()
		driver := newTestDriverWithConfig(t, server, func(sc *config.SourceConfig) {
			sc.Limit = 5
		})
		driver.pageSize = 2

		refs, err := driver.List(context.Background(), source.Filter{})
		if err != nil {
			t.Fatal(err)
		}
		want := []string{"ENG-1", "ENG-4"}
		if got := refIDs(refs); !slices.Equal(got, want) {
			t.Fatalf("refs = %v, esperado %v", got, want)
		}
		if got := len(issueRequests(collector)); got != 2 {
			t.Fatalf("queries Issues = %d, esperado 2", got)
		}
	})
}

func TestListWithoutStatesAndLabels(t *testing.T) {
	collector := &linearServer{}
	server := httptest.NewServer(http.HandlerFunc(collector.handler))
	defer server.Close()
	driver := newTestDriverWithConfig(t, server, func(sc *config.SourceConfig) {
		sc.States = nil
		sc.Labels = nil
		sc.ExcludeLabels = nil
	})

	refs, err := driver.List(context.Background(), source.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"ENG-1", "ENG-2"}
	if got := refIDs(refs); !slices.Equal(got, want) {
		t.Fatalf("refs = %v, esperado %v", got, want)
	}
	request, ok := collector.lastRequest("query Issues")
	if !ok {
		t.Fatal("nenhuma query Issues registrada")
	}
	filter := issueFilterFrom(t, request)
	if len(filter) != 1 {
		t.Fatalf("filter = %+v, esperado apenas team", filter)
	}
	if got := filterValue(t, filter, "team", "key", "eq"); got != "ENG" {
		t.Fatalf("team.key.eq = %v", got)
	}
	assertFilterKeysAbsent(t, filter, "state", "labels", "and")
}

func TestListPreservesPageOrder(t *testing.T) {
	collector := &linearServer{
		applyIssueFilter: true,
		issueNodes: []linearIssueNode{
			issueNodeFixture("ENG-3", "Todo", "aiw"),
			issueNodeFixture("ENG-1", "Todo", "aiw"),
			issueNodeFixture("ENG-5", "Todo", "aiw"),
			issueNodeFixture("ENG-2", "Todo", "aiw"),
		},
	}
	server := httptest.NewServer(http.HandlerFunc(collector.handler))
	defer server.Close()
	driver := newTestDriverWithConfig(t, server, func(sc *config.SourceConfig) {
		sc.Limit = 4
	})
	driver.pageSize = 2

	refs, err := driver.List(context.Background(), source.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"ENG-3", "ENG-1", "ENG-5", "ENG-2"}
	if got := refIDs(refs); !slices.Equal(got, want) {
		t.Fatalf("refs = %v, esperado %v", got, want)
	}
	requests := issueRequests(collector)
	if len(requests) != 2 {
		t.Fatalf("queries Issues = %d, esperado 2", len(requests))
	}
	if !strings.Contains(requests[0].Query, "orderBy: updatedAt") {
		t.Fatalf("query sem orderBy: updatedAt: %s", requests[0].Query)
	}
}

func TestListClientFilterDefense(t *testing.T) {
	collector := &linearServer{issueNodes: []linearIssueNode{
		issueNodeFixture("ENG-1", "Done", "aiw"),
		issueNodeFixture("ENG-2", "Todo"),
		issueNodeFixture("ENG-3", "Todo", "aiw"),
	}}
	server := httptest.NewServer(http.HandlerFunc(collector.handler))
	defer server.Close()
	driver := newTestDriver(t, server)

	refs, err := driver.List(context.Background(), source.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"ENG-3"}
	if got := refIDs(refs); !slices.Equal(got, want) {
		t.Fatalf("refs = %v, esperado %v", got, want)
	}
}
