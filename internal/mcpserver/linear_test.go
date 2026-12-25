package mcpserver

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/donwellus/aiw/internal/config"
)

type linearMCPRequest struct {
	Query     string         `json:"query"`
	Variables map[string]any `json:"variables"`
}

type linearMCPRelation struct {
	ID         string
	Type       string
	Identifier string
}

type linearMCPFixture struct {
	mu                   sync.Mutex
	requests             []linearMCPRequest
	states               map[string]string
	stateTypes           map[string]string
	relations            map[string][]linearMCPRelation
	relationID           int
	teamLabels           []map[string]any
	workspaceLabels      []map[string]any
	labelUpdateInputs    []map[string]any
	labelUpdateMutations []string
}

func (f *linearMCPFixture) setState(identifier, name, stateType string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.states == nil {
		f.states = map[string]string{}
	}
	if f.stateTypes == nil {
		f.stateTypes = map[string]string{}
	}
	f.states[identifier] = name
	f.stateTypes[identifier] = stateType
}

type linearMCPIssue struct {
	ID         string
	Identifier string
	State      string
	StateType  string
}

func (f *linearMCPFixture) issueLocked(id string) (map[string]any, bool) {
	want := strings.TrimPrefix(strings.TrimSpace(id), "#")
	known := []linearMCPIssue{
		{ID: "uuid-1", Identifier: "ENG-1", State: "Todo", StateType: "unstarted"},
		{ID: "uuid-mst-70", Identifier: "MST-70", State: "Todo", StateType: "unstarted"},
	}
	for _, issue := range known {
		if !strings.EqualFold(want, issue.ID) && !strings.EqualFold(want, issue.Identifier) {
			continue
		}
		if name, ok := f.states[issue.Identifier]; ok {
			issue.State = name
		}
		if stateType, ok := f.stateTypes[issue.Identifier]; ok {
			issue.StateType = stateType
		}
		relations := make([]any, 0, len(f.relations[issue.Identifier]))
		for _, relation := range f.relations[issue.Identifier] {
			relations = append(relations, map[string]any{
				"id":    relation.ID,
				"type":  relation.Type,
				"issue": map[string]any{"identifier": relation.Identifier},
			})
		}
		return map[string]any{
			"id":          issue.ID,
			"identifier":  issue.Identifier,
			"title":       "Issue " + issue.Identifier,
			"description": "corpo",
			"url":         "https://linear.app/eng/issue/" + issue.Identifier,
			"state":       map[string]any{"name": issue.State, "type": issue.StateType},
			"labels":      map[string]any{"nodes": []any{}},
			"assignee":    nil,
			"comments":    map[string]any{"nodes": []any{}},
			"inverseRelations": map[string]any{
				"nodes": relations,
			},
		}, true
	}
	return nil, false
}

func (f *linearMCPFixture) handler(w http.ResponseWriter, r *http.Request) {
	var request linearMCPRequest
	_ = json.NewDecoder(r.Body).Decode(&request)
	f.mu.Lock()
	f.requests = append(f.requests, request)
	f.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	switch {
	case strings.Contains(request.Query, "query IssueDependency"):
		id, _ := request.Variables["id"].(string)
		f.mu.Lock()
		node, ok := f.issueLocked(id)
		f.mu.Unlock()
		if !ok {
			_, _ = w.Write([]byte(`{"data":{"issue":null}}`))
			return
		}
		writeMCPGraphQL(w, map[string]any{"issue": node})
	case strings.Contains(request.Query, "query IssueByNumber"):
		f.mu.Lock()
		node, ok := f.issueLocked("ENG-1")
		f.mu.Unlock()
		if !ok {
			_, _ = w.Write([]byte(`{"data":{"issues":{"nodes":[]}}}`))
			return
		}
		writeMCPGraphQL(w, map[string]any{"issues": map[string]any{"nodes": []any{node}}})
	case strings.Contains(request.Query, "mutation CreateIssueRelation("):
		input, _ := request.Variables["input"].(map[string]any)
		blockerID, _ := input["issueId"].(string)
		targetID, _ := input["relatedIssueId"].(string)
		relationType, _ := input["type"].(string)
		f.mu.Lock()
		f.relationID++
		relation := linearMCPRelation{ID: fmt.Sprintf("rel-%d", f.relationID), Type: relationType}
		if f.relations == nil {
			f.relations = map[string][]linearMCPRelation{}
		}
		if blocker, ok := f.issueLocked(blockerID); ok {
			relation.Identifier, _ = blocker["identifier"].(string)
		}
		if target, ok := f.issueLocked(targetID); ok {
			if identifier, _ := target["identifier"].(string); identifier != "" {
				f.relations[identifier] = append(f.relations[identifier], relation)
			}
		}
		relationID := relation.ID
		f.mu.Unlock()
		writeMCPGraphQL(w, map[string]any{"issueRelationCreate": map[string]any{
			"success":       true,
			"issueRelation": map[string]any{"id": relationID},
		}})
	case strings.Contains(request.Query, "mutation DeleteIssueRelation("):
		relationID, _ := request.Variables["id"].(string)
		f.mu.Lock()
		for identifier, relations := range f.relations {
			kept := make([]linearMCPRelation, 0, len(relations))
			for _, relation := range relations {
				if relation.ID != relationID {
					kept = append(kept, relation)
				}
			}
			f.relations[identifier] = kept
		}
		f.mu.Unlock()
		writeMCPGraphQL(w, map[string]any{"issueRelationDelete": map[string]any{"success": true}})
	case strings.Contains(request.Query, "query TeamCreateMeta"):
		f.mu.Lock()
		labels := append([]map[string]any(nil), f.teamLabels...)
		f.mu.Unlock()
		labelNodes := make([]any, 0, len(labels))
		for _, label := range labels {
			labelNodes = append(labelNodes, label)
		}
		writeMCPGraphQL(w, map[string]any{"teams": map[string]any{"nodes": []any{
			map[string]any{
				"id":       "team-1",
				"key":      "ENG",
				"name":     "Engenharia",
				"projects": map[string]any{"nodes": []any{}},
				"labels":   map[string]any{"nodes": labelNodes},
				"members":  map[string]any{"nodes": []any{}},
			},
		}}})
	case strings.Contains(request.Query, "query WorkspaceLabels"):
		f.mu.Lock()
		labels := append([]map[string]any(nil), f.workspaceLabels...)
		f.mu.Unlock()
		nodes := make([]any, 0, len(labels))
		for _, label := range labels {
			nodes = append(nodes, map[string]any{"id": label["id"], "name": label["name"], "team": nil})
		}
		writeMCPGraphQL(w, map[string]any{"issueLabels": map[string]any{
			"pageInfo": map[string]any{"hasNextPage": false, "endCursor": ""},
			"nodes":    nodes,
		}})
	case strings.Contains(request.Query, "mutation CreateIssueLabel("):
		name, _ := request.Variables["name"].(string)
		writeMCPGraphQL(w, map[string]any{"issueLabelCreate": map[string]any{
			"success":    true,
			"issueLabel": map[string]any{"id": "label-" + strings.ToLower(name), "name": name},
		}})
	case strings.Contains(request.Query, "mutation AddIssueLabels") || strings.Contains(request.Query, "mutation RemoveIssueLabels"):
		mutation := "AddIssueLabels"
		if strings.Contains(request.Query, "mutation RemoveIssueLabels") {
			mutation = "RemoveIssueLabels"
		}
		input, _ := request.Variables["input"].(map[string]any)
		inputCopy := map[string]any{}
		for key, value := range input {
			inputCopy[key] = value
		}
		f.mu.Lock()
		f.labelUpdateMutations = append(f.labelUpdateMutations, mutation)
		f.labelUpdateInputs = append(f.labelUpdateInputs, inputCopy)
		f.mu.Unlock()
		writeMCPGraphQL(w, map[string]any{"issueUpdate": map[string]any{"success": true}})
	case strings.Contains(request.Query, "query States"):
		_, _ = w.Write([]byte(`{"data":{"workflowStates":{"nodes":[{"id":"state-todo","name":"Todo"},{"id":"state-canceled","name":"Canceled"}]}}}`))
	case strings.Contains(request.Query, "mutation UpdateIssue"):
		_, _ = w.Write([]byte(`{"data":{"issueUpdate":{"success":true}}}`))
	case strings.Contains(request.Query, "mutation AddComment"):
		_, _ = w.Write([]byte(`{"data":{"commentCreate":{"success":true}}}`))
	default:
		_, _ = w.Write([]byte(`{"data":{}}`))
	}
}

func writeMCPGraphQL(w http.ResponseWriter, data map[string]any) {
	_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
}

func (f *linearMCPFixture) count(substr string) int {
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

func (f *linearMCPFixture) lastStateID() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	for index := len(f.requests) - 1; index >= 0; index-- {
		if strings.Contains(f.requests[index].Query, "mutation UpdateIssue") {
			stateID, _ := f.requests[index].Variables["stateId"].(string)
			return stateID
		}
	}
	return ""
}

func (f *linearMCPFixture) lastLabelUpdate() (string, map[string]any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.labelUpdateInputs) == 0 {
		return "", nil
	}
	index := len(f.labelUpdateInputs) - 1
	return f.labelUpdateMutations[index], f.labelUpdateInputs[index]
}

func (f *linearMCPFixture) comments() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var bodies []string
	for _, request := range f.requests {
		if strings.Contains(request.Query, "mutation AddComment") {
			body, _ := request.Variables["body"].(string)
			bodies = append(bodies, body)
		}
	}
	return strings.Join(bodies, "\n")
}

func TestHoldAndUnholdToolsLinear(t *testing.T) {
	fixture := &linearMCPFixture{}
	server := httptest.NewServer(http.HandlerFunc(fixture.handler))
	defer server.Close()
	t.Setenv("LINEAR_TEST_KEY", "test-key")

	mcp, cfg, _ := newTestServer(t)
	mcp.allowWrite = true
	cfg.DefaultSource = "linear"
	cfg.Sources = map[string]config.SourceConfig{
		"linear": {
			Driver:       "linear",
			Team:         "ENG",
			APIKeyEnv:    "LINEAR_TEST_KEY",
			Endpoint:     server.URL,
			RunningState: "In Progress",
			DoneState:    "Done",
			FailedState:  "Todo",
			PendingState: "Todo",
		},
	}

	call := func(name string) map[string]any {
		t.Helper()
		input := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"` + name + `","arguments":{"issue_id":"ENG-1"}}}` + "\n"
		responses := serve(t, mcp, input)
		if len(responses) != 1 || responses[0].Error != nil {
			t.Fatalf("respostas = %+v", responses)
		}
		return toolStructured(t, responses[0])
	}

	held := call("hold")
	if held["held"] != true || held["label"] != "aiw:hold" || held["source"] != "linear" {
		t.Fatalf("hold = %+v", held)
	}
	mutation, input := fixture.lastLabelUpdate()
	if mutation != "AddIssueLabels" {
		t.Fatalf("mutation = %q", mutation)
	}
	if len(input) != 1 {
		t.Fatalf("input keys = %+v", input)
	}
	added, _ := input["addedLabelIds"].([]any)
	if len(added) != 1 || added[0] != "label-aiw:hold" {
		t.Fatalf("addedLabelIds = %+v", input)
	}
	if _, ok := input["labelIds"]; ok {
		t.Fatalf("input não deveria conter labelIds: %+v", input)
	}
	if _, ok := input["removedLabelIds"]; ok {
		t.Fatalf("input não deveria conter removedLabelIds: %+v", input)
	}

	fixture.mu.Lock()
	fixture.teamLabels = []map[string]any{{"id": "label-aiw:hold", "name": "aiw:hold"}}
	fixture.mu.Unlock()

	unheld := call("unhold")
	if unheld["held"] != false || unheld["label"] != "aiw:hold" || unheld["source"] != "linear" {
		t.Fatalf("unhold = %+v", unheld)
	}
	mutation, input = fixture.lastLabelUpdate()
	if mutation != "RemoveIssueLabels" {
		t.Fatalf("mutation = %q", mutation)
	}
	if len(input) != 1 {
		t.Fatalf("input keys = %+v", input)
	}
	removed, _ := input["removedLabelIds"].([]any)
	if len(removed) != 1 || removed[0] != "label-aiw:hold" {
		t.Fatalf("removedLabelIds = %+v", input)
	}
	if _, ok := input["labelIds"]; ok {
		t.Fatalf("input não deveria conter labelIds: %+v", input)
	}
	if _, ok := input["addedLabelIds"]; ok {
		t.Fatalf("input não deveria conter addedLabelIds: %+v", input)
	}
}

func TestCloseIssueToolLinear(t *testing.T) {
	fixture := &linearMCPFixture{}
	server := httptest.NewServer(http.HandlerFunc(fixture.handler))
	defer server.Close()
	t.Setenv("LINEAR_TEST_KEY", "test-key")

	mcp, cfg, _ := newTestServer(t)
	mcp.allowWrite = true
	cfg.DefaultSource = "linear"
	cfg.Sources = map[string]config.SourceConfig{
		"linear": {
			Driver:        "linear",
			Team:          "ENG",
			APIKeyEnv:     "LINEAR_TEST_KEY",
			Endpoint:      server.URL,
			RunningState:  "In Progress",
			DoneState:     "Done",
			FailedState:   "Todo",
			PendingState:  "Todo",
			CanceledState: "Canceled",
		},
	}
	responses := serve(t, mcp, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"close_issue","arguments":{"issue_id":"ENG-1","reason":"duplicada"}}}`+"\n")
	result := toolStructured(t, responses[0])
	if result["closed"] != true {
		t.Fatalf("close_issue = %+v", result)
	}
	if got := fixture.lastStateID(); got != "state-canceled" {
		t.Fatalf("stateId = %q", got)
	}
	if got := fixture.count("mutation UpdateIssue"); got == 0 {
		t.Fatalf("UpdateIssue = %d", got)
	}
	if comments := fixture.comments(); !strings.Contains(comments, "aiw: issue fechada: duplicada") {
		t.Fatalf("comentários = %q", comments)
	}
}

func TestSetDependenciesToolLinear(t *testing.T) {
	fixture := &linearMCPFixture{}
	server := httptest.NewServer(http.HandlerFunc(fixture.handler))
	defer server.Close()
	t.Setenv("LINEAR_TEST_KEY", "test-key")

	mcp, cfg, store := newTestServer(t)
	mcp.allowWrite = true
	cfg.DefaultSource = "linear"
	cfg.Sources = map[string]config.SourceConfig{
		"linear": {
			Driver:       "linear",
			Team:         "ENG",
			APIKeyEnv:    "LINEAR_TEST_KEY",
			Endpoint:     server.URL,
			RunningState: "In Progress",
			DoneState:    "Done",
			FailedState:  "Todo",
			PendingState: "Todo",
		},
	}
	call := func(deps []string) map[string]any {
		t.Helper()
		encoded, err := json.Marshal(deps)
		if err != nil {
			t.Fatal(err)
		}
		input := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"set_dependencies","arguments":{"issue_id":"ENG-1","depends_on":` + string(encoded) + `}}}` + "\n"
		responses := serve(t, mcp, input)
		if len(responses) != 1 || responses[0].Error != nil {
			t.Fatalf("respostas = %+v", responses)
		}
		return toolStructured(t, responses[0])
	}
	situation := func() map[string]any {
		t.Helper()
		responses := serve(t, mcp, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"situation","arguments":{}}}`+"\n")
		return toolStructured(t, responses[0])
	}

	result := call([]string{"MST-70"})
	if result["blocked"] != true {
		t.Fatalf("primeira chamada = %+v", result)
	}
	if blockedBy := stringSlice(t, result["blocked_by"]); len(blockedBy) != 1 || blockedBy[0] != "MST-70" {
		t.Fatalf("blocked_by = %+v", result["blocked_by"])
	}
	if reason, _ := result["reason"].(string); !strings.Contains(reason, "MST-70") {
		t.Fatalf("reason = %q", reason)
	}
	record, found := store.Get("linear", "ENG-1")
	if !found || record.Status != "blocked" {
		t.Fatalf("record = %+v, found=%v", record, found)
	}
	blocked, _ := situation()["blocked"].([]any)
	if len(blocked) != 1 {
		t.Fatalf("situation.blocked = %#v", blocked)
	}
	entry, _ := blocked[0].(map[string]any)
	if entry["id"] != "ENG-1" || entry["blocked_reason"] == "" {
		t.Fatalf("blocked[0] = %#v", entry)
	}
	if got := fixture.count("mutation CreateIssueRelation("); got != 1 {
		t.Fatalf("CreateIssueRelation = %d, esperado 1", got)
	}

	fixture.setState("MST-70", "Done", "completed")
	result = call([]string{"MST-70"})
	if result["blocked"] != false {
		t.Fatalf("dependência concluída = %+v", result)
	}
	record, _ = store.Get("linear", "ENG-1")
	if record.Status != "todo" {
		t.Fatalf("record = %+v", record)
	}
	if blocked, _ := situation()["blocked"].([]any); len(blocked) != 0 {
		t.Fatalf("situation.blocked = %#v", blocked)
	}
	if got := fixture.count("mutation CreateIssueRelation("); got != 1 {
		t.Fatalf("chamada idêntica duplicou relação: %d", got)
	}

	fixture.setState("MST-70", "Canceled", "canceled")
	result = call([]string{"MST-70"})
	if result["blocked"] != true {
		t.Fatalf("dependência cancelada = %+v", result)
	}
	record, _ = store.Get("linear", "ENG-1")
	if record.Status != "blocked" {
		t.Fatalf("record = %+v", record)
	}
	blocked, _ = situation()["blocked"].([]any)
	if len(blocked) != 1 {
		t.Fatalf("situation.blocked = %#v", blocked)
	}
	if got := fixture.count("mutation CreateIssueRelation("); got != 1 {
		t.Fatalf("relações = %d, esperado 1", got)
	}
}
