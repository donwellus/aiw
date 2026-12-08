package github

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/source"
)

const reviewerFixture = `{
  "data": {
    "repository": {
      "pullRequest": {
        "reviewDecision": "changes_requested",
        "reviews": {
          "nodes": [
            {"id":"R_approved","state":"APPROVED","body":"ok","submittedAt":"2026-01-01T00:00:00Z","url":"https://github.com/owner/repo/pull/10#pullrequestreview-1","author":{"login":"ana"},"commit":{"oid":"abc"}},
            {"id":"R_changes","state":"CHANGES_REQUESTED","body":"Ajuste o erro de parsing.","submittedAt":"2026-01-02T00:00:00Z","url":"https://github.com/owner/repo/pull/10#pullrequestreview-2","author":{"login":"bia"},"commit":{"oid":"abc"}},
            {"id":"R_dismissed","state":"DISMISSED","body":"descartado","submittedAt":"2026-01-02T00:00:00Z","author":{"login":"bia"},"commit":{"oid":"abc"}},
            {"id":"R_own","state":"CHANGES_REQUESTED","body":"` + source.ExternalReplyMarker + ` resposta do aiw","submittedAt":"2026-01-02T00:00:00Z","author":{"login":"bot"},"commit":{"oid":"abc"}}
          ]
        },
        "reviewThreads": {
          "nodes": [
            {
              "id":"THREAD_open",
              "isResolved":false,
              "isOutdated":false,
              "comments":{"nodes":[
                {"id":"C_own","body":"` + source.ExternalReplyMarker + ` feito","path":"a.go","line":10,"createdAt":"2026-01-02T00:00:00Z","url":"u1","author":{"login":"bot"}},
                {"id":"C_external","body":"Cubra o caso de timeout.","path":"a.go","line":10,"createdAt":"2026-01-03T00:00:00Z","url":"u2","author":{"login":"ana"}}
              ]}
            },
            {
              "id":"THREAD_resolved",
              "isResolved":true,
              "isOutdated":false,
              "comments":{"nodes":[{"id":"C_resolved","body":"resolvido","path":"b.go","line":1,"createdAt":"2026-01-03T00:00:00Z","url":"u3","author":{"login":"ana"}}]}
            },
            {
              "id":"THREAD_outdated",
              "isResolved":false,
              "isOutdated":true,
              "comments":{"nodes":[{"id":"C_outdated","body":"linha antiga","path":"c.go","line":2,"createdAt":"2026-01-03T00:00:00Z","url":"u4","author":{"login":"ana"}}]}
            }
          ]
        },
        "comments": {
          "nodes": [
            {"id":"IC_external","body":"Comentário geral externo.","createdAt":"2026-01-04T00:00:00Z","url":"u4","author":{"login":"caio"}},
            {"id":"IC_own","body":"` + source.ExternalReplyMarker + ` resposta","createdAt":"2026-01-04T00:00:00Z","url":"u5","author":{"login":"bot"}}
          ]
        }
      }
    }
  }
}`

const reviewerBotFixture = `{
  "data": {
    "repository": {
      "pullRequest": {
        "reviewDecision": "CHANGES_REQUESTED",
        "reviews": {
          "nodes": [
            {"id":"R_app","state":"CHANGES_REQUESTED","body":"Ajuste do app de review.","submittedAt":"2026-01-02T00:00:00Z","url":"u1","author":{"login":"review-app","__typename":"Bot"},"commit":{"oid":"abc"}},
            {"id":"R_suffix","state":"CHANGES_REQUESTED","body":"Ajuste do dependabot.","submittedAt":"2026-01-02T00:00:00Z","url":"u2","author":{"login":"dependabot[bot]","__typename":"User"},"commit":{"oid":"abc"}},
            {"id":"R_human","state":"CHANGES_REQUESTED","body":"Ajuste humano.","submittedAt":"2026-01-02T00:00:00Z","url":"u3","author":{"login":"ana","__typename":"User"},"commit":{"oid":"abc"}}
          ]
        },
        "reviewThreads": {
          "nodes": [
            {
              "id":"THREAD_bot",
              "isResolved":false,
              "isOutdated":false,
              "comments":{"nodes":[
                {"id":"C_bot","body":"Comentário de bot.","path":"a.go","line":1,"createdAt":"2026-01-02T00:00:00Z","url":"u4","author":{"login":"review-app","__typename":"Bot"}}
              ]}
            }
          ]
        },
        "comments": {
          "nodes": [
            {"id":"IC_bot","body":"Aviso automático.","createdAt":"2026-01-02T00:00:00Z","url":"u5","author":{"login":"ci[bot]","__typename":"User"}}
          ]
        }
      }
    }
  }
}`

type capturedCall struct {
	args []string
}

type fakeRunner struct {
	calls   []capturedCall
	outputs [][]byte
	errs    []error
}

func (f *fakeRunner) run(_ context.Context, args ...string) ([]byte, error) {
	index := len(f.calls)
	f.calls = append(f.calls, capturedCall{args: append([]string(nil), args...)})
	var out []byte
	var err error
	if index < len(f.outputs) {
		out = f.outputs[index]
	}
	if index < len(f.errs) {
		err = f.errs[index]
	}
	return out, err
}

func joined(call capturedCall) string {
	return strings.Join(call.args, " ")
}

func TestReviewerReadFiltersIDsAndDecision(t *testing.T) {
	runner := &fakeRunner{outputs: [][]byte{[]byte(reviewerFixture)}}
	reviewer := NewReviewer("owner/repo", runner.run)
	pr := source.PullRequest{ExternalID: "10", URL: "https://github.com/owner/repo/pull/10"}
	review, err := reviewer.ReadPullRequestReview(context.Background(), pr)
	if err != nil {
		t.Fatal(err)
	}
	if review.Decision != "CHANGES_REQUESTED" {
		t.Fatalf("decision = %q", review.Decision)
	}
	if len(review.Feedback) != 3 {
		t.Fatalf("feedback = %+v", review.Feedback)
	}
	if review.Feedback[0].ID != "review:R_changes" || review.Feedback[0].State != "CHANGES_REQUESTED" || review.Feedback[0].CommitID != "abc" {
		t.Fatalf("review inesperado: %+v", review.Feedback[0])
	}
	if review.Feedback[1].ID != "thread-comment:C_external" || review.Feedback[1].ThreadID != "THREAD_open" || review.Feedback[1].Path != "a.go" || review.Feedback[1].Line != 10 {
		t.Fatalf("thread inesperada: %+v", review.Feedback[1])
	}
	if review.Feedback[2].ID != "pr-comment:IC_external" || review.Feedback[2].Author != "caio" {
		t.Fatalf("comentário geral inesperado: %+v", review.Feedback[2])
	}
	if review.Feedback[0].CreatedAt.IsZero() || review.Feedback[0].CreatedAt.Year() != 2026 {
		t.Fatalf("CreatedAt = %v", review.Feedback[0].CreatedAt)
	}
	for _, item := range review.Feedback {
		if strings.Contains(item.ID, "approved") || strings.Contains(item.ID, "own") ||
			strings.Contains(item.ID, "resolved") || strings.Contains(item.ID, "outdated") {
			t.Fatalf("feedback filtrado apareceu: %+v", item)
		}
	}
	if len(runner.calls) != 1 {
		t.Fatalf("calls = %+v", runner.calls)
	}
	got := joined(runner.calls[0])
	for _, want := range []string{"api graphql", "owner=owner", "repo=repo", "number=10", "query="} {
		if !strings.Contains(got, want) {
			t.Fatalf("chamada sem %q: %s", want, got)
		}
	}
}

func TestReviewerReadMarksBotAuthors(t *testing.T) {
	runner := &fakeRunner{outputs: [][]byte{[]byte(reviewerBotFixture)}}
	reviewer := NewReviewer("owner/repo", runner.run)
	review, err := reviewer.ReadPullRequestReview(context.Background(), source.PullRequest{ExternalID: "10"})
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]source.PullRequestFeedback{}
	for _, item := range review.Feedback {
		byID[item.ID] = item
	}
	if len(byID) != 5 {
		t.Fatalf("feedback = %+v", review.Feedback)
	}
	for id, want := range map[string]bool{
		"review:R_app":         true,
		"review:R_suffix":      true,
		"review:R_human":       false,
		"thread-comment:C_bot": true,
		"pr-comment:IC_bot":    true,
	} {
		item, ok := byID[id]
		if !ok {
			t.Fatalf("feedback %q ausente: %+v", id, review.Feedback)
		}
		if item.IsBot != want {
			t.Fatalf("%s IsBot = %v; esperado %v", id, item.IsBot, want)
		}
	}
}

func TestReviewerReadQueryRequestsAuthorTypeName(t *testing.T) {
	runner := &fakeRunner{outputs: [][]byte{[]byte(reviewerFixture)}}
	reviewer := NewReviewer("owner/repo", runner.run)
	if _, err := reviewer.ReadPullRequestReview(context.Background(), source.PullRequest{ExternalID: "10"}); err != nil {
		t.Fatal(err)
	}
	got := joined(runner.calls[0])
	if count := strings.Count(got, "__typename"); count != 3 {
		t.Fatalf("__typename aparece %d vez(es); esperado 3:\n%s", count, got)
	}
	if count := strings.Count(got, "author { login __typename }"); count != 3 {
		t.Fatalf("seleção de author com __typename aparece %d vez(es); esperado 3:\n%s", count, got)
	}
}

func TestReviewerReadResolvesSlugFromURL(t *testing.T) {
	runner := &fakeRunner{outputs: [][]byte{[]byte(`{"data":{"repository":{"pullRequest":{"reviewDecision":"APPROVED"}}}}`)}}
	reviewer := NewReviewer("", runner.run)
	pr := source.PullRequest{URL: "https://github.com/owner/repo/pull/10"}
	review, err := reviewer.ReadPullRequestReview(context.Background(), pr)
	if err != nil {
		t.Fatal(err)
	}
	if review.Decision != "APPROVED" || len(review.Feedback) != 0 {
		t.Fatalf("review = %+v", review)
	}
	got := joined(runner.calls[0])
	if !strings.Contains(got, "owner=owner") || !strings.Contains(got, "repo=repo") {
		t.Fatalf("slug não resolvido: %s", got)
	}
}

func TestReviewerReadRejectsInvalidRepoAndPR(t *testing.T) {
	runner := &fakeRunner{}
	reviewer := NewReviewer("owner", runner.run)
	if _, err := reviewer.ReadPullRequestReview(context.Background(), source.PullRequest{ExternalID: "1"}); err == nil || !strings.Contains(err.Error(), "repo inválido") {
		t.Fatalf("err = %v", err)
	}

	reviewer = NewReviewer("", runner.run)
	if _, err := reviewer.ReadPullRequestReview(context.Background(), source.PullRequest{ExternalID: "1", URL: "https://gitlab.com/owner/repo/pull/1"}); err == nil || !strings.Contains(err.Error(), "owner/repo") {
		t.Fatalf("err = %v", err)
	}

	reviewer = NewReviewer("owner/repo", runner.run)
	if _, err := reviewer.ReadPullRequestReview(context.Background(), source.PullRequest{}); err == nil || !strings.Contains(err.Error(), "PR sem número") {
		t.Fatalf("err = %v", err)
	}
	if len(runner.calls) != 0 {
		t.Fatalf("runner chamado em erro de validação: %+v", runner.calls)
	}
}

func TestReviewerReadGraphQLErrors(t *testing.T) {
	runner := &fakeRunner{outputs: [][]byte{[]byte(`{"errors":[{"message":"boom"}]}`)}}
	reviewer := NewReviewer("owner/repo", runner.run)
	_, err := reviewer.ReadPullRequestReview(context.Background(), source.PullRequest{ExternalID: "10"})
	if err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("err = %v", err)
	}
}

func TestReviewerReplyUsesThreadMutation(t *testing.T) {
	runner := &fakeRunner{outputs: [][]byte{[]byte(`{"data":{}}`)}}
	reviewer := NewReviewer("owner/repo", runner.run)
	pr := source.PullRequest{URL: "https://github.com/owner/repo/pull/10"}
	feedback := source.PullRequestFeedback{ID: "thread-comment:C_external", ThreadID: "THREAD_open"}
	if err := reviewer.ReplyPullRequestFeedback(context.Background(), pr, feedback, "corrigido"); err != nil {
		t.Fatal(err)
	}
	if len(runner.calls) != 1 {
		t.Fatalf("calls = %+v", runner.calls)
	}
	got := joined(runner.calls[0])
	for _, want := range []string{"api graphql", "addPullRequestReviewThreadReply", "thread=THREAD_open", source.ExternalReplyMarker, "corrigido"} {
		if !strings.Contains(got, want) {
			t.Fatalf("resposta sem %q: %s", want, got)
		}
	}
	if strings.Contains(got, "pr comment") {
		t.Fatalf("thread não deveria cair em pr comment: %s", got)
	}
}

func TestReviewerReplyFallsBackToPRComment(t *testing.T) {
	runner := &fakeRunner{outputs: [][]byte{[]byte(``)}}
	reviewer := NewReviewer("owner/repo", runner.run)
	pr := source.PullRequest{URL: "https://github.com/owner/repo/pull/10"}
	feedback := source.PullRequestFeedback{ID: "pr-comment:IC_external"}
	if err := reviewer.ReplyPullRequestFeedback(context.Background(), pr, feedback, "corrigido"); err != nil {
		t.Fatal(err)
	}
	got := joined(runner.calls[0])
	if !strings.Contains(got, "pr comment https://github.com/owner/repo/pull/10") || !strings.Contains(got, source.ExternalReplyMarker) {
		t.Fatalf("comentário geral inesperado: %s", got)
	}

	runner = &fakeRunner{outputs: [][]byte{[]byte(``)}}
	reviewer = NewReviewer("owner/repo", runner.run)
	pr = source.PullRequest{ExternalID: "10"}
	if err := reviewer.ReplyPullRequestFeedback(context.Background(), pr, feedback, "corrigido"); err != nil {
		t.Fatal(err)
	}
	if got := joined(runner.calls[0]); !strings.Contains(got, "pr comment 10") {
		t.Fatalf("fallback para ExternalID ausente: %s", got)
	}
}

func TestReviewerErrorsWithoutPRReference(t *testing.T) {
	runner := &fakeRunner{}
	reviewer := NewReviewer("owner/repo", runner.run)
	err := reviewer.ReplyPullRequestFeedback(context.Background(), source.PullRequest{}, source.PullRequestFeedback{ID: "pr-comment:1"}, "corrigido")
	if err == nil || !strings.Contains(err.Error(), "PR sem URL/id") {
		t.Fatalf("err = %v", err)
	}
	if len(runner.calls) != 0 {
		t.Fatalf("runner chamado sem referência: %+v", runner.calls)
	}
}

func TestReviewerPropagatesRunnerError(t *testing.T) {
	runner := &fakeRunner{errs: []error{errors.New("api fora")}}
	reviewer := NewReviewer("owner/repo", runner.run)
	_, err := reviewer.ReadPullRequestReview(context.Background(), source.PullRequest{ExternalID: "10"})
	if err == nil || !strings.Contains(err.Error(), "api fora") {
		t.Fatalf("err = %v", err)
	}
}

func TestReviewerCreatedAtParsesRFC3339(t *testing.T) {
	got := parseGitHubTime("2026-01-02T03:04:05Z")
	want := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	if !got.Equal(want) {
		t.Fatalf("parseGitHubTime = %v", got)
	}
	if !parseGitHubTime("invalido").IsZero() {
		t.Fatal("data inválida deveria ser zero")
	}
}
