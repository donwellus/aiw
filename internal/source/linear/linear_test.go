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
	ID               string
	Identifier       string
	Title            string
	Description      string
	URL              string
	CreatedAt        time.Time
	UpdatedAt        time.Time
	State            linearNamed
	StateType        string
	Labels           []linearNamed
	Assignee         *linearNamed
	InverseRelations []linearIssueRelation
}

type linearIssueRelation struct {
	ID         string
	Type       string
	Identifier string
}

func (r linearIssueRelation) wire() map[string]any {
	return map[string]any{
		"id":    r.ID,
		"type":  r.Type,
		"issue": map[string]any{"identifier": r.Identifier},
	}
}

func (n linearIssueNode) wire() map[string]any {
	var assignee any
	if n.Assignee != nil {
		assignee = map[string]any{"name": n.Assignee.Name}
	}
	relations := make([]any, 0, len(n.InverseRelations))
	for _, relation := range n.InverseRelations {
		relations = append(relations, relation.wire())
	}
	return map[string]any{
		"id":               n.ID,
		"identifier":       n.Identifier,
		"title":            n.Title,
		"description":      n.Description,
		"url":              n.URL,
		"createdAt":        n.CreatedAt,
		"updatedAt":        n.UpdatedAt,
		"state":            map[string]any{"name": n.State.Name, "type": n.StateType},
		"labels":           map[string]any{"nodes": n.Labels},
		"assignee":         assignee,
		"inverseRelations": map[string]any{"nodes": relations},
	}
}

type linearServer struct {
	mu       sync.Mutex
	requests []gqlRequest

	teams                []linearTeamFixture
	workspaceLabels      []linearNamed
	labelCreateFails     bool
	labelCreateID        string
	labelUpdateFails     bool
	labelUpdateError     string
	labelUpdateInputs    []map[string]any
	labelUpdateMutations []string
	issueCreateFails     bool
	createdIssue         linearIssueNode

	issueNodes            []linearIssueNode
	issuesByID            map[string]linearIssueNode
	requireAssigneeFilter bool
	applyIssueFilter      bool

	issueLookupErrors    map[string]string
	relationCreateFails  bool
	relationCreateFailAt int
	relationCreateCount  int
	relationDeleteFails  bool
	relationCreateInputs []map[string]any
	relationDeleteIDs    []string
}

func (s *linearServer) handler(w http.ResponseWriter, r *http.Request) {
	var request gqlRequest
	_ = json.NewDecoder(r.Body).Decode(&request)
	s.mu.Lock()
	s.requests = append(s.requests, request)
	teams := append([]linearTeamFixture(nil), s.teams...)
	workspaceLabels := append([]linearNamed(nil), s.workspaceLabels...)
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
	case strings.Contains(request.Query, "query IssueDependency"):
		id, _ := request.Variables["id"].(string)
		s.mu.Lock()
		node, ok, errMessage := s.findIssueLocked(id)
		s.mu.Unlock()
		if errMessage != "" {
			writeGraphQLErrors(w, errMessage)
			return
		}
		if !ok {
			_, _ = w.Write([]byte(`{"data":{"issue":null}}`))
			return
		}
		writeGraphQL(w, map[string]any{"issue": node.wire()})
	case strings.Contains(request.Query, "query Issue("):
		if issuesByID == nil && issueNodes == nil {
			_, _ = w.Write([]byte(`{"data":{"issue":{"id":"uuid-1","identifier":"ENG-1","title":"Primeira","description":"Descrição\n- [ ] critério A\n- [x] critério B","url":"https://linear.app/eng/issue/ENG-1","createdAt":"2026-01-01T00:00:00Z","updatedAt":"2026-01-02T00:00:00Z","state":{"name":"Todo","type":"unstarted"},"labels":{"nodes":[{"name":"aiw"}]},"assignee":{"name":"ana"},"comments":{"nodes":[{"body":"comentário","createdAt":"2026-01-03T00:00:00Z","user":{"name":"bia"}}]},"inverseRelations":{"nodes":[]}}}}`))
			return
		}
		id, _ := request.Variables["id"].(string)
		s.mu.Lock()
		node, ok, _ := s.findIssueLocked(id)
		s.mu.Unlock()
		if !ok {
			_, _ = w.Write([]byte(`{"data":{"issue":null}}`))
			return
		}
		writeGraphQL(w, map[string]any{"issue": node.wire()})
	case strings.Contains(request.Query, "query IssueByNumber"):
		_, _ = w.Write([]byte(`{"data":{"issues":{"nodes":[]}}}`))
	case strings.Contains(request.Query, "query States"):
		_, _ = w.Write([]byte(`{"data":{"workflowStates":{"nodes":[{"id":"state-progress","name":"In Progress"},{"id":"state-done","name":"Done"},{"id":"state-todo","name":"Todo"},{"id":"state-canceled","name":"Canceled"}]}}}`))
	case strings.Contains(request.Query, "mutation CreateIssueRelation("):
		s.handleCreateIssueRelation(w, request)
	case strings.Contains(request.Query, "mutation DeleteIssueRelation("):
		s.handleDeleteIssueRelation(w, request)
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
	case strings.Contains(request.Query, "query WorkspaceLabels"):
		nodes := make([]any, 0, len(workspaceLabels))
		for _, label := range workspaceLabels {
			nodes = append(nodes, map[string]any{"id": label.ID, "name": label.Name, "team": nil})
		}
		writeGraphQL(w, map[string]any{"issueLabels": map[string]any{
			"pageInfo": map[string]any{"hasNextPage": false, "endCursor": ""},
			"nodes":    nodes,
		}})
	case strings.Contains(request.Query, "mutation AddIssueLabels") || strings.Contains(request.Query, "mutation RemoveIssueLabels"):
		s.handleIssueLabelUpdate(w, request)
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

func writeGraphQLErrors(w http.ResponseWriter, message string) {
	_ = json.NewEncoder(w).Encode(map[string]any{
		"errors": []map[string]any{{"message": message}},
	})
}

func normalizeFakeIssueID(value string) string {
	return strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(value), "#"))
}

func (s *linearServer) findIssueLocked(id string) (linearIssueNode, bool, string) {
	want := normalizeFakeIssueID(id)
	if message, ok := s.issueLookupErrors[want]; ok {
		return linearIssueNode{}, false, message
	}
	if message, ok := s.issueLookupErrors[strings.ToUpper(want)]; ok {
		return linearIssueNode{}, false, message
	}
	matches := func(node linearIssueNode) bool {
		return strings.EqualFold(normalizeFakeIssueID(node.ID), want) ||
			strings.EqualFold(normalizeFakeIssueID(node.Identifier), want)
	}
	if node, ok := s.issuesByID[want]; ok {
		return node, true, ""
	}
	for _, node := range s.issuesByID {
		if matches(node) {
			return node, true, ""
		}
	}
	for _, node := range s.issueNodes {
		if matches(node) {
			return node, true, ""
		}
	}
	return linearIssueNode{}, false, ""
}

func (s *linearServer) storeIssueLocked(node linearIssueNode) {
	if s.issuesByID != nil {
		s.issuesByID[node.ID] = node
		s.issuesByID[node.Identifier] = node
	}
	for index := range s.issueNodes {
		if s.issueNodes[index].ID == node.ID || s.issueNodes[index].Identifier == node.Identifier {
			s.issueNodes[index] = node
		}
	}
}

func (s *linearServer) handleCreateIssueRelation(w http.ResponseWriter, request gqlRequest) {
	s.mu.Lock()
	s.relationCreateCount++
	input, _ := request.Variables["input"].(map[string]any)
	inputCopy := map[string]any{}
	for key, value := range input {
		inputCopy[key] = value
	}
	s.relationCreateInputs = append(s.relationCreateInputs, inputCopy)
	failAt := s.relationCreateFailAt
	fails := s.relationCreateFails
	relationID := "rel-created-" + strconv.Itoa(s.relationCreateCount)
	shouldFail := fails || (failAt > 0 && s.relationCreateCount >= failAt)
	var target linearIssueNode
	targetOK := false
	var blocker linearIssueNode
	blockerOK := false
	if !shouldFail {
		blockerID, _ := input["issueId"].(string)
		targetID, _ := input["relatedIssueId"].(string)
		relationType, _ := input["type"].(string)
		target, targetOK, _ = s.findIssueLocked(targetID)
		blocker, blockerOK, _ = s.findIssueLocked(blockerID)
		if targetOK && blockerOK && strings.EqualFold(relationType, "blocks") {
			target.InverseRelations = append(target.InverseRelations, linearIssueRelation{
				ID:         relationID,
				Type:       relationType,
				Identifier: blocker.Identifier,
			})
			s.storeIssueLocked(target)
		}
	}
	s.mu.Unlock()
	if shouldFail {
		writeGraphQL(w, map[string]any{"issueRelationCreate": map[string]any{
			"success":       false,
			"issueRelation": map[string]any{"id": ""},
		}})
		return
	}
	writeGraphQL(w, map[string]any{"issueRelationCreate": map[string]any{
		"success":       true,
		"issueRelation": map[string]any{"id": relationID},
	}})
}

func (s *linearServer) handleDeleteIssueRelation(w http.ResponseWriter, request gqlRequest) {
	relationID, _ := request.Variables["id"].(string)
	s.mu.Lock()
	s.relationDeleteIDs = append(s.relationDeleteIDs, relationID)
	shouldFail := s.relationDeleteFails
	if !shouldFail {
		for index := range s.issueNodes {
			node := s.issueNodes[index]
			kept := make([]linearIssueRelation, 0, len(node.InverseRelations))
			for _, relation := range node.InverseRelations {
				if relation.ID != relationID {
					kept = append(kept, relation)
				}
			}
			if len(kept) != len(node.InverseRelations) {
				node.InverseRelations = kept
				s.issueNodes[index] = node
				if s.issuesByID != nil {
					s.issuesByID[node.ID] = node
					s.issuesByID[node.Identifier] = node
				}
			}
		}
		seen := map[string]bool{}
		for _, node := range s.issuesByID {
			if seen[node.ID] {
				continue
			}
			seen[node.ID] = true
			kept := make([]linearIssueRelation, 0, len(node.InverseRelations))
			for _, relation := range node.InverseRelations {
				if relation.ID != relationID {
					kept = append(kept, relation)
				}
			}
			if len(kept) != len(node.InverseRelations) {
				node.InverseRelations = kept
				s.issuesByID[node.ID] = node
				s.issuesByID[node.Identifier] = node
			}
		}
	}
	s.mu.Unlock()
	writeGraphQL(w, map[string]any{"issueRelationDelete": map[string]any{"success": !shouldFail}})
}

func (s *linearServer) handleIssueLabelUpdate(w http.ResponseWriter, request gqlRequest) {
	s.mu.Lock()
	mutation := "AddIssueLabels"
	if strings.Contains(request.Query, "mutation RemoveIssueLabels") {
		mutation = "RemoveIssueLabels"
	}
	s.labelUpdateMutations = append(s.labelUpdateMutations, mutation)
	input, _ := request.Variables["input"].(map[string]any)
	inputCopy := map[string]any{}
	for key, value := range input {
		inputCopy[key] = value
	}
	s.labelUpdateInputs = append(s.labelUpdateInputs, inputCopy)
	fails := s.labelUpdateFails
	errMessage := s.labelUpdateError
	s.mu.Unlock()
	if errMessage != "" {
		writeGraphQLErrors(w, errMessage)
		return
	}
	writeGraphQL(w, map[string]any{"issueUpdate": map[string]any{"success": !fails}})
}

func (s *linearServer) labelUpdateInputsSnapshot() []map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	result := make([]map[string]any, 0, len(s.labelUpdateInputs))
	for _, input := range s.labelUpdateInputs {
		copied := make(map[string]any, len(input))
		for key, value := range input {
			copied[key] = value
		}
		result = append(result, copied)
	}
	return result
}

func (s *linearServer) lastLabelUpdateInput(t *testing.T) map[string]any {
	t.Helper()
	inputs := s.labelUpdateInputsSnapshot()
	if len(inputs) == 0 {
		t.Fatal("nenhuma mutation AddIssueLabels/RemoveIssueLabels registrada")
	}
	return inputs[len(inputs)-1]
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

func (s *linearServer) countRelationCreates() int {
	return s.count("mutation CreateIssueRelation(")
}

func (s *linearServer) countRelationDeletes() int {
	return s.count("mutation DeleteIssueRelation(")
}

func (s *linearServer) relationCreateInputsSnapshot() []map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	result := make([]map[string]any, 0, len(s.relationCreateInputs))
	for _, input := range s.relationCreateInputs {
		copied := make(map[string]any, len(input))
		for key, value := range input {
			copied[key] = value
		}
		result = append(result, copied)
	}
	return result
}

func (s *linearServer) relationDeleteIDsSnapshot() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string{}, s.relationDeleteIDs...)
}

func (s *linearServer) lastRelationCreateInput(t *testing.T) map[string]any {
	t.Helper()
	inputs := s.relationCreateInputsSnapshot()
	if len(inputs) == 0 {
		t.Fatal("nenhuma mutation CreateIssueRelation registrada")
	}
	return inputs[len(inputs)-1]
}

func (s *linearServer) lastRelationDeleteID(t *testing.T) string {
	t.Helper()
	ids := s.relationDeleteIDsSnapshot()
	if len(ids) == 0 {
		t.Fatal("nenhuma mutation DeleteIssueRelation registrada")
	}
	return ids[len(ids)-1]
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

func dependencyNode(id, identifier, stateName, stateType string, relations ...linearIssueRelation) linearIssueNode {
	return linearIssueNode{
		ID:               id,
		Identifier:       identifier,
		Title:            "Issue " + identifier,
		State:            linearNamed{Name: stateName},
		StateType:        stateType,
		InverseRelations: relations,
	}
}

func newDependencyServer(t *testing.T, nodes ...linearIssueNode) (*linearServer, *httptest.Server) {
	t.Helper()
	collector := &linearServer{issuesByID: map[string]linearIssueNode{}}
	for _, node := range nodes {
		collector.issuesByID[node.ID] = node
		collector.issuesByID[node.Identifier] = node
	}
	server := httptest.NewServer(http.HandlerFunc(collector.handler))
	t.Cleanup(server.Close)
	return collector, server
}

func TestFetchReadsInverseBlocks(t *testing.T) {
	target := dependencyNode("uuid-eng-1", "ENG-1", "Todo", "unstarted",
		linearIssueRelation{ID: "rel-1", Type: "blocks", Identifier: "MST-70"},
		linearIssueRelation{ID: "rel-2", Type: "related", Identifier: "MST-50"},
		linearIssueRelation{ID: "rel-3", Type: "duplicate", Identifier: "MST-51"},
		linearIssueRelation{ID: "rel-4", Type: "similar", Identifier: "MST-52"},
		linearIssueRelation{ID: "rel-5", Type: "blocks", Identifier: "#MST-71"},
		linearIssueRelation{ID: "rel-6", Type: "blocks", Identifier: "mst-70"},
		linearIssueRelation{ID: "rel-7", Type: "blocks", Identifier: ""},
	)
	_, server := newDependencyServer(t, target)
	driver := newTestDriver(t, server)

	task, err := driver.Fetch(context.Background(), source.Ref{Source: "linear", ID: "ENG-1", ProviderID: "uuid-eng-1"})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"MST-70", "MST-71"}; !slices.Equal(task.DependsOn, want) {
		t.Fatalf("DependsOn = %v, esperado %v", task.DependsOn, want)
	}

	empty := dependencyNode("uuid-eng-2", "ENG-2", "Todo", "unstarted")
	emptyServer := &linearServer{issuesByID: map[string]linearIssueNode{"uuid-eng-2": empty, "ENG-2": empty}}
	server2 := httptest.NewServer(http.HandlerFunc(emptyServer.handler))
	defer server2.Close()
	driver2 := newTestDriver(t, server2)
	task, err = driver2.Fetch(context.Background(), source.Ref{Source: "linear", ID: "ENG-2", ProviderID: "uuid-eng-2"})
	if err != nil {
		t.Fatal(err)
	}
	if task.DependsOn != nil {
		t.Fatalf("DependsOn deveria ser nil sem relações: %v", task.DependsOn)
	}
}

func TestListAndFetchQueriesIncludeDependencyFields(t *testing.T) {
	collector := &linearServer{issueNodes: []linearIssueNode{{
		ID:         "uuid-1",
		Identifier: "ENG-1",
		Title:      "Primeira",
		State:      linearNamed{Name: "Todo"},
		StateType:  "unstarted",
		Labels:     []linearNamed{{Name: "aiw"}},
	}}}
	server := httptest.NewServer(http.HandlerFunc(collector.handler))
	defer server.Close()
	driver := newTestDriver(t, server)

	if _, err := driver.List(context.Background(), source.Filter{}); err != nil {
		t.Fatal(err)
	}
	if _, err := driver.Fetch(context.Background(), source.Ref{Source: "linear", ID: "ENG-1", ProviderID: "uuid-1"}); err != nil {
		t.Fatal(err)
	}
	for _, substr := range []string{"query Issues", "query Issue("} {
		request, ok := collector.lastRequest(substr)
		if !ok {
			t.Fatalf("nenhuma %q registrada", substr)
		}
		for _, want := range []string{"state { name type }", "inverseRelations(first: 250)"} {
			if !strings.Contains(request.Query, want) {
				t.Fatalf("%q sem %q: %s", substr, want, request.Query)
			}
		}
	}
}

func TestLocateDependency(t *testing.T) {
	cases := []struct {
		name       string
		node       linearIssueNode
		mutate     func(*config.SourceConfig)
		lookupID   string
		wantExists bool
		want       string
		wantErr    string
		lookupErr  string
	}{
		{
			name:       "done_state",
			node:       dependencyNode("uuid-eng-1", "ENG-1", "Done", ""),
			lookupID:   "ENG-1",
			wantExists: true,
			want:       "done",
		},
		{
			name:       "completed_com_nome_customizado",
			node:       dependencyNode("uuid-eng-1", "ENG-1", "Finished", "completed"),
			lookupID:   "ENG-1",
			wantExists: true,
			want:       "done",
		},
		{
			name:       "todo_unstarted",
			node:       dependencyNode("uuid-eng-1", "ENG-1", "Todo", "unstarted"),
			lookupID:   "ENG-1",
			wantExists: true,
			want:       "blocked",
		},
		{
			name:       "in_progress_started",
			node:       dependencyNode("uuid-eng-1", "ENG-1", "In Progress", "started"),
			lookupID:   "ENG-1",
			wantExists: true,
			want:       "blocked",
		},
		{
			name:       "backlog",
			node:       dependencyNode("uuid-eng-1", "ENG-1", "Backlog", "backlog"),
			lookupID:   "ENG-1",
			wantExists: true,
			want:       "blocked",
		},
		{
			name:     "canceled_mesmo_igual_done_state",
			node:     dependencyNode("uuid-eng-1", "ENG-1", "Canceled", "canceled"),
			mutate:   func(sc *config.SourceConfig) { sc.DoneState = "Canceled" },
			lookupID: "ENG-1", wantExists: true, want: "blocked",
		},
		{
			name:       "outro_time",
			node:       dependencyNode("uuid-mst-9", "MST-9", "Done", "completed"),
			lookupID:   "MST-9",
			wantExists: true,
			want:       "done",
		},
		{
			name:     "inexistente",
			lookupID: "ENG-404",
		},
		{
			name:      "erro_graphql",
			node:      dependencyNode("uuid-eng-1", "ENG-1", "Todo", "unstarted"),
			lookupID:  "ENG-1",
			lookupErr: "permissão negada",
			wantErr:   "permissão negada",
		},
		{
			name:       "normaliza_hash",
			node:       dependencyNode("uuid-eng-1", "ENG-1", "Done", "completed"),
			lookupID:   "#ENG-1",
			wantExists: true,
			want:       "done",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			collector := &linearServer{issuesByID: map[string]linearIssueNode{}}
			if tc.node.ID != "" {
				collector.issuesByID[tc.node.ID] = tc.node
				collector.issuesByID[tc.node.Identifier] = tc.node
			}
			if tc.lookupErr != "" {
				collector.issueLookupErrors = map[string]string{normalizeFakeIssueID(tc.lookupID): tc.lookupErr}
			}
			server := httptest.NewServer(http.HandlerFunc(collector.handler))
			defer server.Close()
			driver := newTestDriverWithConfig(t, server, tc.mutate)

			location, err := driver.LocateDependency(context.Background(), tc.lookupID)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("erro = %v, esperado conter %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if location.Exists != tc.wantExists || location.Location != tc.want {
				t.Fatalf("location = %+v, esperado exists=%v location=%q", location, tc.wantExists, tc.want)
			}
			request, ok := collector.lastRequest("query IssueDependency")
			if !ok {
				t.Fatal("nenhuma query IssueDependency registrada")
			}
			if request.Variables["id"] != normalizeFakeIssueID(tc.lookupID) {
				t.Fatalf("variables.id = %v", request.Variables["id"])
			}
			if strings.Contains(request.Query, "team:") || strings.Contains(request.Query, "project:") {
				t.Fatalf("query de dependência não deveria filtrar team/project: %s", request.Query)
			}
		})
	}

	t.Run("id vazio", func(t *testing.T) {
		collector := &linearServer{}
		server := httptest.NewServer(http.HandlerFunc(collector.handler))
		defer server.Close()
		driver := newTestDriver(t, server)
		location, err := driver.LocateDependency(context.Background(), "  #  ")
		if err != nil {
			t.Fatal(err)
		}
		if location.Exists || location.Location != "" {
			t.Fatalf("location = %+v", location)
		}
		if requests := collector.snapshot(); len(requests) != 0 {
			t.Fatalf("requisições inesperadas: %+v", requests)
		}
	})
}

func newSetDependenciesFixture(t *testing.T) (*linearServer, *httptest.Server) {
	t.Helper()
	target := dependencyNode("uuid-eng-1", "ENG-1", "Todo", "unstarted",
		linearIssueRelation{ID: "rel-1", Type: "blocks", Identifier: "MST-70"},
		linearIssueRelation{ID: "rel-related", Type: "related", Identifier: "MST-50"},
		linearIssueRelation{ID: "rel-dup", Type: "duplicate", Identifier: "MST-51"},
		linearIssueRelation{ID: "rel-sim", Type: "similar", Identifier: "MST-52"},
		linearIssueRelation{ID: "rel-5", Type: "blocks", Identifier: "MST-69"},
	)
	return newDependencyServer(t, target,
		dependencyNode("uuid-mst-70", "MST-70", "Todo", "unstarted"),
		dependencyNode("uuid-mst-71", "MST-71", "Todo", "unstarted"),
		dependencyNode("uuid-mst-69", "MST-69", "Todo", "unstarted"),
		dependencyNode("uuid-mst-50", "MST-50", "Todo", "unstarted"),
	)
}

func TestSetDependenciesReconciles(t *testing.T) {
	collector, server := newSetDependenciesFixture(t)
	driver := newTestDriver(t, server)
	ref := source.Ref{Source: "linear", ID: "ENG-1", ProviderID: "uuid-eng-1"}
	ctx := context.Background()

	if err := driver.SetDependencies(ctx, ref, []string{"MST-70", "#MST-71"}); err != nil {
		t.Fatal(err)
	}
	if got := collector.countRelationCreates(); got != 1 {
		t.Fatalf("CreateIssueRelation = %d, esperado 1", got)
	}
	input := collector.lastRelationCreateInput(t)
	if input["issueId"] != "uuid-mst-71" || input["relatedIssueId"] != "uuid-eng-1" || input["type"] != "blocks" {
		t.Fatalf("input da relação = %+v", input)
	}
	if got := collector.countRelationDeletes(); got != 1 {
		t.Fatalf("DeleteIssueRelation = %d, esperado 1", got)
	}
	if got := collector.lastRelationDeleteID(t); got != "rel-5" {
		t.Fatalf("relação removida = %q, esperado rel-5", got)
	}
	for _, untouched := range []string{"rel-related", "rel-dup", "rel-sim"} {
		for _, id := range collector.relationDeleteIDsSnapshot() {
			if id == untouched {
				t.Fatalf("relação %q não deveria ser removida: %v", untouched, collector.relationDeleteIDsSnapshot())
			}
		}
	}

	task, err := driver.Fetch(ctx, ref)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"MST-70", "MST-71"}; !slices.Equal(task.DependsOn, want) {
		t.Fatalf("DependsOn = %v, esperado %v", task.DependsOn, want)
	}

	if err := driver.SetDependencies(ctx, ref, []string{"MST-70", "#MST-71"}); err != nil {
		t.Fatal(err)
	}
	if got := collector.countRelationCreates(); got != 1 {
		t.Fatalf("chamada idêntica criou relação extra: %d", got)
	}
	if got := collector.countRelationDeletes(); got != 1 {
		t.Fatalf("chamada idêntica removeu relação extra: %d", got)
	}
}

func TestSetDependenciesEmptyRemovesOnlyManagedBlocks(t *testing.T) {
	collector, server := newSetDependenciesFixture(t)
	driver := newTestDriver(t, server)
	ref := source.Ref{Source: "linear", ID: "ENG-1", ProviderID: "uuid-eng-1"}
	ctx := context.Background()

	if err := driver.SetDependencies(ctx, ref, []string{"MST-70", "MST-71"}); err != nil {
		t.Fatal(err)
	}
	if err := driver.SetDependencies(ctx, ref, nil); err != nil {
		t.Fatal(err)
	}
	ids := collector.relationDeleteIDsSnapshot()
	if len(ids) != 3 {
		t.Fatalf("relações removidas = %v, esperado 3", ids)
	}
	want := map[string]bool{"rel-5": true, "rel-1": true, "rel-created-1": true}
	for _, id := range ids {
		if !want[id] {
			t.Fatalf("relação removida inesperada %q: %v", id, ids)
		}
	}
	for _, untouched := range []string{"rel-related", "rel-dup", "rel-sim"} {
		for _, id := range ids {
			if id == untouched {
				t.Fatalf("relação %q não deveria ser removida: %v", untouched, ids)
			}
		}
	}

	task, err := driver.Fetch(ctx, ref)
	if err != nil {
		t.Fatal(err)
	}
	if task.DependsOn != nil {
		t.Fatalf("DependsOn deveria ser nil depois de remover todas: %v", task.DependsOn)
	}
}

func TestSetDependenciesValidationErrors(t *testing.T) {
	ref := source.Ref{Source: "linear", ID: "ENG-1", ProviderID: "uuid-eng-1"}
	cases := []struct {
		name    string
		mutate  func(*linearServer)
		ref     source.Ref
		deps    []string
		wantErr []string
	}{
		{
			name:    "issue alvo inexistente",
			ref:     source.Ref{Source: "linear", ID: "ENG-404"},
			deps:    []string{"MST-70"},
			wantErr: []string{"ENG-404", "não encontrada"},
		},
		{
			name:    "dependência inexistente",
			deps:    []string{"MST-70", "MST-404"},
			wantErr: []string{"MST-404", "não encontrada ou sem acesso"},
		},
		{
			name: "erro de permissão no lookup da dependência",
			mutate: func(s *linearServer) {
				s.issueLookupErrors = map[string]string{"MST-500": "permissão negada"}
			},
			deps:    []string{"MST-500"},
			wantErr: []string{"MST-500", "não encontrada ou sem acesso", "permissão negada"},
		},
		{
			name: "erro no lookup do alvo",
			mutate: func(s *linearServer) {
				s.issueLookupErrors = map[string]string{"uuid-eng-1": "workspace inacessível"}
			},
			deps:    []string{"MST-70"},
			wantErr: []string{"ENG-1", "workspace inacessível"},
		},
		{
			name:    "auto-dependência por identifier",
			deps:    []string{"ENG-1"},
			wantErr: []string{"não pode depender de si mesma"},
		},
		{
			name:    "auto-dependência por UUID",
			deps:    []string{"uuid-eng-1"},
			wantErr: []string{"não pode depender de si mesma"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			collector, server := newSetDependenciesFixture(t)
			if tc.mutate != nil {
				collector.mu.Lock()
				tc.mutate(collector)
				collector.mu.Unlock()
			}
			driver := newTestDriver(t, server)
			target := ref
			if tc.ref.ID != "" {
				target = tc.ref
			}
			err := driver.SetDependencies(context.Background(), target, tc.deps)
			if err == nil {
				t.Fatal("esperava erro")
			}
			for _, want := range tc.wantErr {
				if !strings.Contains(err.Error(), want) {
					t.Fatalf("erro = %q, esperado conter %q", err.Error(), want)
				}
			}
			if got := collector.countRelationCreates(); got != 0 {
				t.Fatalf("CreateIssueRelation = %d, esperado 0", got)
			}
			if got := collector.countRelationDeletes(); got != 0 {
				t.Fatalf("DeleteIssueRelation = %d, esperado 0", got)
			}
			if got := collector.countIssueCreates(); got != 0 {
				t.Fatalf("CreateIssue = %d, esperado 0", got)
			}
		})
	}
}
