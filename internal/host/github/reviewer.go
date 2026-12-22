package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/donwellus/aiw/internal/source"
)

// Reviewer lê reviews e responde feedback de PRs no host GitHub.
type Reviewer struct {
	repo string
	run  Runner
}

// NewReviewer cria um reviewer para owner/repo. repo vazio permite resolver o
// slug pela URL do PR. run nil usa ExecRunner("gh").
func NewReviewer(repo string, run Runner) *Reviewer {
	if run == nil {
		run = ExecRunner("gh")
	}
	return &Reviewer{repo: strings.TrimSpace(repo), run: run}
}

const pullRequestReviewQuery = `
query($owner: String!, $repo: String!, $number: Int!) {
  repository(owner: $owner, name: $repo) {
    pullRequest(number: $number) {
      reviewDecision
      reviews(first: 100) {
        nodes {
          id state body submittedAt url
          author { login __typename }
          commit { oid }
        }
      }
      reviewThreads(first: 100) {
        nodes {
          id
          isResolved
          isOutdated
          comments(first: 100) {
            nodes {
              id body path line createdAt url
              author { login __typename }
            }
          }
        }
      }
      comments(first: 100) {
        nodes {
          id body createdAt url
          author { login __typename }
        }
      }
    }
  }
}`

const addPullRequestReviewThreadReply = `
mutation($thread: ID!, $body: String!) {
  addPullRequestReviewThreadReply(input: {pullRequestReviewThreadId: $thread, body: $body}) {
    comment { id }
  }
}`

type gqlActor struct {
	Login    string `json:"login"`
	TypeName string `json:"__typename"`
}

type gqlReview struct {
	ID          string   `json:"id"`
	State       string   `json:"state"`
	Body        string   `json:"body"`
	SubmittedAt string   `json:"submittedAt"`
	URL         string   `json:"url"`
	Author      gqlActor `json:"author"`
	Commit      struct {
		OID string `json:"oid"`
	} `json:"commit"`
}

type gqlComment struct {
	ID        string   `json:"id"`
	Body      string   `json:"body"`
	Path      string   `json:"path"`
	Line      int      `json:"line"`
	CreatedAt string   `json:"createdAt"`
	URL       string   `json:"url"`
	Author    gqlActor `json:"author"`
}

type gqlReviewThread struct {
	ID         string `json:"id"`
	IsResolved bool   `json:"isResolved"`
	IsOutdated bool   `json:"isOutdated"`
	Comments   struct {
		Nodes []gqlComment `json:"nodes"`
	} `json:"comments"`
}

type gqlPullRequest struct {
	ReviewDecision string `json:"reviewDecision"`
	Reviews        struct {
		Nodes []gqlReview `json:"nodes"`
	} `json:"reviews"`
	ReviewThreads struct {
		Nodes []gqlReviewThread `json:"nodes"`
	} `json:"reviewThreads"`
	Comments struct {
		Nodes []gqlComment `json:"nodes"`
	} `json:"comments"`
}

type gqlReviewResponse struct {
	Data struct {
		Repository struct {
			PullRequest *gqlPullRequest `json:"pullRequest"`
		} `json:"repository"`
	} `json:"data"`
	Errors []struct {
		Message string `json:"message"`
	} `json:"errors"`
}

// ReadPullRequestReview lê o review do PR no GitHub e converte em feedback
// acionável, com os mesmos filtros e IDs usados pelo driver de source.
func (r *Reviewer) ReadPullRequestReview(ctx context.Context, pr source.PullRequest) (*source.PullRequestReview, error) {
	number, err := pullRequestNumber(pr)
	if err != nil {
		return nil, err
	}
	owner, repo, err := r.ownerRepo(pr)
	if err != nil {
		return nil, err
	}
	output, err := r.run(ctx, "api", "graphql",
		"-f", "query="+pullRequestReviewQuery,
		"-f", "owner="+owner,
		"-f", "repo="+repo,
		"-F", fmt.Sprintf("number=%d", number),
	)
	if err != nil {
		return nil, err
	}
	var response gqlReviewResponse
	if err := json.Unmarshal(output, &response); err != nil {
		return nil, fmt.Errorf("parseando review do PR #%d: %w", number, err)
	}
	if len(response.Errors) > 0 {
		return nil, fmt.Errorf("graphql do PR #%d: %s", number, response.Errors[0].Message)
	}
	item := response.Data.Repository.PullRequest
	if item == nil {
		return nil, fmt.Errorf("PR #%d não encontrado", number)
	}
	review := &source.PullRequestReview{Decision: strings.ToUpper(strings.TrimSpace(item.ReviewDecision))}
	for _, entry := range item.Reviews.Nodes {
		state := strings.ToUpper(strings.TrimSpace(entry.State))
		if state == "APPROVED" || state == "DISMISSED" || state == "PENDING" {
			continue
		}
		if !actionableBody(entry.Body) {
			continue
		}
		review.Feedback = append(review.Feedback, source.PullRequestFeedback{
			ID:        "review:" + entry.ID,
			Kind:      "review",
			Author:    entry.Author.Login,
			IsBot:     isBotActor(entry.Author),
			Body:      strings.TrimSpace(entry.Body),
			State:     state,
			URL:       entry.URL,
			CommitID:  entry.Commit.OID,
			CreatedAt: parseGitHubTime(entry.SubmittedAt),
		})
	}
	for _, thread := range item.ReviewThreads.Nodes {
		if thread.IsResolved || thread.IsOutdated {
			continue
		}
		comments := append([]gqlComment(nil), thread.Comments.Nodes...)
		sort.SliceStable(comments, func(i, j int) bool {
			return parseGitHubTime(comments[i].CreatedAt).Before(parseGitHubTime(comments[j].CreatedAt))
		})
		if len(comments) == 0 {
			continue
		}
		review.Threads = append(review.Threads, openReviewThread(thread.ID, comments))
		last := comments[len(comments)-1]
		if !actionableBody(last.Body) {
			continue
		}
		path, line := threadPathLine(comments, last)
		review.Feedback = append(review.Feedback, source.PullRequestFeedback{
			ID:        threadCommentID(last.ID),
			ThreadID:  thread.ID,
			Kind:      "review_thread",
			Author:    last.Author.Login,
			IsBot:     isBotActor(last.Author),
			Body:      threadConversation(comments),
			Path:      path,
			Line:      line,
			URL:       last.URL,
			CreatedAt: parseGitHubTime(last.CreatedAt),
		})
	}
	for _, entry := range item.Comments.Nodes {
		if !actionableBody(entry.Body) {
			continue
		}
		review.Feedback = append(review.Feedback, source.PullRequestFeedback{
			ID:        "pr-comment:" + entry.ID,
			Kind:      "comment",
			Author:    entry.Author.Login,
			IsBot:     isBotActor(entry.Author),
			Body:      strings.TrimSpace(entry.Body),
			URL:       entry.URL,
			CreatedAt: parseGitHubTime(entry.CreatedAt),
		})
	}
	return review, nil
}

// ReplyPullRequestFeedback responde o feedback com o marcador de resposta do
// aiw, preferindo a thread quando disponível.
func (r *Reviewer) ReplyPullRequestFeedback(ctx context.Context, pr source.PullRequest, feedback source.PullRequestFeedback, body string) error {
	body = source.ExternalReplyMarker + "\n\n" + strings.TrimSpace(body)
	if strings.TrimSpace(feedback.ThreadID) != "" {
		_, err := r.run(ctx, "api", "graphql",
			"-f", "query="+addPullRequestReviewThreadReply,
			"-f", "thread="+feedback.ThreadID,
			"-f", "body="+body,
		)
		return err
	}
	target := strings.TrimSpace(pr.URL)
	if target == "" {
		target = strings.TrimSpace(pr.ExternalID)
	}
	if target == "" {
		return errors.New("PR sem URL/id para responder")
	}
	_, err := r.run(ctx, "pr", "comment", target, "--body", body)
	return err
}

func (r *Reviewer) ownerRepo(pr source.PullRequest) (string, string, error) {
	slug := r.repo
	if slug == "" {
		fromURL, ok := SlugFromPullRequestURL(pr.URL)
		if !ok {
			return "", "", fmt.Errorf("PR sem owner/repo resolvível: %q", pr.URL)
		}
		slug = fromURL
	}
	parts := strings.SplitN(slug, "/", 2)
	if len(parts) != 2 || strings.TrimSpace(parts[0]) == "" || strings.TrimSpace(parts[1]) == "" {
		return "", "", fmt.Errorf("repo inválido: %q", slug)
	}
	return parts[0], parts[1], nil
}

func actionableBody(body string) bool {
	body = strings.TrimSpace(body)
	return body != "" && !strings.Contains(body, source.ExternalReplyMarker)
}

// threadCommentID é o ID estável de um comentário de thread, igual em Feedback e
// em Threads.
func threadCommentID(id string) string {
	return "thread-comment:" + id
}

// openReviewThread descreve uma thread aberta com a conversa inteira e os
// comentários externos. Respostas do aiw aparecem só na conversa.
func openReviewThread(id string, comments []gqlComment) source.PullRequestThread {
	path, line := threadPathLine(comments, comments[len(comments)-1])
	thread := source.PullRequestThread{
		ID:           id,
		Conversation: threadConversation(comments),
		Path:         path,
		Line:         line,
	}
	for _, comment := range comments {
		if !actionableBody(comment.Body) {
			continue
		}
		thread.Comments = append(thread.Comments, source.PullRequestThreadComment{
			ID:     threadCommentID(comment.ID),
			Author: comment.Author.Login,
			IsBot:  isBotActor(comment.Author),
		})
	}
	return thread
}

// threadConversation formata a conversa inteira da thread, em ordem
// cronológica, com o login do autor e um rótulo explícito para respostas do
// aiw. O marcador HTML de resposta não aparece no texto entregue ao corretor.
func threadConversation(comments []gqlComment) string {
	entries := make([]string, 0, len(comments))
	for _, comment := range comments {
		body := strings.TrimSpace(strings.ReplaceAll(comment.Body, source.ExternalReplyMarker, ""))
		if body == "" {
			continue
		}
		login := strings.TrimSpace(comment.Author.Login)
		if login == "" {
			login = "desconhecido"
		}
		prefix := login + ":"
		if strings.Contains(comment.Body, source.ExternalReplyMarker) {
			prefix = "[resposta do aiw] " + login + ":"
		}
		entries = append(entries, prefix+"\n"+body)
	}
	return strings.Join(entries, "\n\n")
}

// threadPathLine usa o path/line do comentário que dispara a pendência e, se
// ele não os tiver, herda do primeiro comentário da thread que tenha ambos.
func threadPathLine(comments []gqlComment, last gqlComment) (string, int) {
	if last.Path != "" && last.Line > 0 {
		return last.Path, last.Line
	}
	for _, comment := range comments {
		if comment.Path != "" && comment.Line > 0 {
			return comment.Path, comment.Line
		}
	}
	return last.Path, last.Line
}

// isBotActor identifica autores bot pelo tipo GraphQL ou pelo sufixo `[bot]`,
// que aparece no login de Apps do GitHub. Fixtures antigas sem `__typename`
// continuam válidas: TypeName vazio só é bot pelo sufixo.
func isBotActor(author gqlActor) bool {
	return strings.EqualFold(strings.TrimSpace(author.TypeName), "Bot") ||
		isBotLogin(author.Login)
}

func isBotLogin(login string) bool {
	login = strings.ToLower(strings.TrimSpace(login))
	return strings.HasSuffix(login, "[bot]")
}

func pullRequestNumber(pr source.PullRequest) (int, error) {
	if n, err := strconv.Atoi(strings.TrimSpace(pr.ExternalID)); err == nil && n > 0 {
		return n, nil
	}
	parts := strings.Split(strings.TrimRight(pr.URL, "/"), "/")
	if len(parts) > 0 {
		if n, err := strconv.Atoi(parts[len(parts)-1]); err == nil && n > 0 {
			return n, nil
		}
	}
	return 0, fmt.Errorf("PR sem número: %q", pr.ExternalID)
}

func parseGitHubTime(value string) time.Time {
	t, _ := time.Parse(time.RFC3339, value)
	return t
}
