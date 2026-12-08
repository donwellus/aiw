package mcpserver

import (
	"encoding/json"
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

type linearMCPFixture struct {
	mu       sync.Mutex
	requests []linearMCPRequest
}

func (f *linearMCPFixture) handler(w http.ResponseWriter, r *http.Request) {
	var request linearMCPRequest
	_ = json.NewDecoder(r.Body).Decode(&request)
	f.mu.Lock()
	f.requests = append(f.requests, request)
	f.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	switch {
	case strings.Contains(request.Query, "query IssueByNumber"):
		_, _ = w.Write([]byte(`{"data":{"issues":{"nodes":[{"id":"uuid-1","identifier":"ENG-1","title":"Primeira","description":"corpo","url":"https://linear.app/eng/issue/ENG-1","state":{"name":"Todo"},"labels":{"nodes":[]},"assignee":null,"comments":{"nodes":[]}}]}}}`))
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
