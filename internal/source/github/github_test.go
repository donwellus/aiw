package github

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/source"
)

func setupFakeGH(t *testing.T, listJSON, viewJSON string) (string, *Driver) {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	fixtures := filepath.Join(dir, "fixtures")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(fixtures, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fixtures, "list.json"), []byte(listJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fixtures, "view.json"), []byte(viewJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fixtures, "pr.json"), []byte(prFixture), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fixtures, "review.json"), []byte(reviewFixture), 0o644); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(dir, "gh.log")
	script := `#!/bin/sh
echo "$@" >> "$GH_LOG"
if [ "$2" = "edit" ] && [ "$6" = "--body-file" ]; then
  cp "$7" "$GH_FIXTURES/edited-body.md"
fi
if [ "$1" = "api" ] && [ "$2" = "user" ]; then
  if [ -n "$GH_LOGIN_FAIL" ]; then echo "HTTP 500" >&2; exit 1; fi
  printf '%s\n' "${GH_LOGIN:-ana}"
  exit 0
fi
if [ "$1" = "api" ] && [ "$2" != "graphql" ]; then
  if [ -n "$GH_PERM_FAIL" ]; then echo "HTTP 500" >&2; exit 1; fi
  if [ -n "$GH_PERM_404" ]; then echo "Not Found (HTTP 404)" >&2; exit 1; fi
  printf '%s\n' "${GH_PERMISSION:-push}"
  exit 0
fi
case "$1 $2" in
  "issue list") cat "$GH_FIXTURES/list.json" ;;
  "issue view") cat "$GH_FIXTURES/view.json" ;;
  "issue create") printf 'https://github.com/owner/repo/issues/99\n' ;;
  "pr list") cat "$GH_FIXTURES/pr.json" ;;
  "api graphql") cat "$GH_FIXTURES/review.json" ;;
  "auth status") exit 0 ;;
  "repo view") printf '{"nameWithOwner":"owner/repo"}' ;;
  *) exit 0 ;;
esac
`
	ghPath := filepath.Join(bin, "gh")
	if err := os.WriteFile(ghPath, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	t.Setenv("GH_LOG", logPath)
	t.Setenv("GH_FIXTURES", fixtures)
	driver, err := New("github", dir, config.SourceConfig{
		Driver:        "github",
		Repo:          "owner/repo",
		RepoPath:      "./repo",
		Labels:        []string{"aiw"},
		ExcludeLabels: []string{"aiw:done"},
	})
	if err != nil {
		t.Fatal(err)
	}
	return logPath, driver
}

const listFixture = `[
  {"number":1,"title":"Primeira","body":"Corpo com tarefas:\n- [ ] critério A\n- [x] critério B","state":"OPEN","url":"https://github.com/owner/repo/issues/1","author":{"login":"ana"},"labels":[{"name":"aiw"}],"assignees":[{"login":"ana"}],"createdAt":"2026-01-01T00:00:00Z","updatedAt":"2026-01-02T00:00:00Z"},
  {"number":2,"title":"Concluída","body":"x","state":"OPEN","url":"https://github.com/owner/repo/issues/2","author":{"login":"bia"},"labels":[{"name":"aiw"},{"name":"aiw:done"}],"assignees":[],"createdAt":"2026-01-01T00:00:00Z","updatedAt":"2026-01-02T00:00:00Z"}
]`

const prFixture = `[
  {"number":10,"url":"https://github.com/owner/repo/pull/10","headRefName":"aiw/run-10","body":"Tarefa\n\nCloses #2"},
  {"number":11,"url":"https://github.com/owner/repo/pull/11","headRefName":"aiw/run-11","body":"sem referência"}
]`

const reviewFixture = `{
  "data": {
    "repository": {
      "pullRequest": {
        "reviewDecision": "CHANGES_REQUESTED",
        "reviews": {
          "nodes": [
            {"id":"R_approved","state":"APPROVED","body":"ok","submittedAt":"2026-01-01T00:00:00Z","url":"https://github.com/owner/repo/pull/10#pullrequestreview-1","author":{"login":"ana"},"commit":{"oid":"abc"}},
            {"id":"R_changes","state":"CHANGES_REQUESTED","body":"Ajuste o erro de parsing.","submittedAt":"2026-01-02T00:00:00Z","url":"https://github.com/owner/repo/pull/10#pullrequestreview-2","author":{"login":"bia"},"commit":{"oid":"abc"}},
            {"id":"R_own","state":"CHANGES_REQUESTED","body":"<!-- aiw:external-reply --> resposta do aiw","submittedAt":"2026-01-02T00:00:00Z","author":{"login":"bot"},"commit":{"oid":"abc"}}
          ]
        },
        "reviewThreads": {
          "nodes": [
            {
              "id":"THREAD_open",
              "isResolved":false,
              "isOutdated":false,
              "comments":{"nodes":[
                {"id":"C_own","body":"<!-- aiw:external-reply --> feito","path":"a.go","line":10,"createdAt":"2026-01-02T00:00:00Z","url":"u1","author":{"login":"bot"}},
                {"id":"C_external","body":"Cubra o caso de timeout.","path":"a.go","line":10,"createdAt":"2026-01-03T00:00:00Z","url":"u2","author":{"login":"ana"}}
              ]}
            },
            {
              "id":"THREAD_resolved",
              "isResolved":true,
              "isOutdated":false,
              "comments":{"nodes":[{"id":"C_resolved","body":"resolvido","path":"b.go","line":1,"createdAt":"2026-01-03T00:00:00Z","url":"u3","author":{"login":"ana"}}]}
            }
          ]
        },
        "comments": {
          "nodes": [
            {"id":"IC_external","body":"Comentário geral externo.","createdAt":"2026-01-04T00:00:00Z","url":"u4","author":{"login":"caio"}},
            {"id":"IC_own","body":"<!-- aiw:external-reply --> resposta","createdAt":"2026-01-04T00:00:00Z","url":"u5","author":{"login":"bot"}}
          ]
        }
      }
    }
  }
}`

const viewFixture = `{"number":1,"title":"Primeira","body":"Corpo com tarefas:\n- [ ] critério A\n- [x] critério B","state":"OPEN","url":"https://github.com/owner/repo/issues/1","author":{"login":"ana"},"labels":[{"name":"aiw"}],"assignees":[{"login":"ana"}],"createdAt":"2026-01-01T00:00:00Z","updatedAt":"2026-01-02T00:00:00Z","comments":[{"author":{"login":"bia"},"body":"detalhe extra","createdAt":"2026-01-03T00:00:00Z"}]}`

func TestListAndFetch(t *testing.T) {
	logPath, driver := setupFakeGH(t, listFixture, viewFixture)
	refs, err := driver.List(context.Background(), source.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(refs) != 1 || refs[0].ID != "1" {
		t.Fatalf("refs inesperados: %+v", refs)
	}
	task, err := driver.Fetch(context.Background(), refs[0])
	if err != nil {
		t.Fatal(err)
	}
	if task.Title != "Primeira" || task.Assignee != "ana" {
		t.Fatalf("task inesperada: %+v", task)
	}
	if task.Author != "ana" {
		t.Fatalf("Author = %q", task.Author)
	}
	data, err := json.Marshal(task)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"author":"ana"`) {
		t.Fatalf("serialização sem author: %s", data)
	}
	if len(task.Acceptance) != 2 || len(task.Comments) != 1 {
		t.Fatalf("acceptance/comments inesperados: %+v", task)
	}
	if task.RepoHint != filepath.Join(driver.cfg.RepoPath) && !strings.HasSuffix(task.RepoHint, "repo") {
		t.Fatalf("RepoHint = %q", task.RepoHint)
	}
	if task.ContentHash == "" {
		t.Fatal("ContentHash vazio")
	}
	log := readFile(t, logPath)
	if !strings.Contains(log, "issue list --repo owner/repo") {
		t.Fatalf("comando de list ausente: %s", log)
	}
}

func TestListPullRequests(t *testing.T) {
	_, driver := setupFakeGH(t, listFixture, viewFixture)
	prs, err := driver.ListPullRequests(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(prs) != 2 {
		t.Fatalf("prs = %+v", prs)
	}
	if prs[0].ExternalID != "10" || prs[0].TaskID != "2" || prs[0].Branch != "aiw/run-10" {
		t.Fatalf("pr 10 = %+v", prs[0])
	}
	if prs[1].TaskID != "" {
		t.Fatalf("pr sem closing não deveria ter task: %+v", prs[1])
	}
}

func TestReadAndReplyPullRequestReview(t *testing.T) {
	logPath, driver := setupFakeGH(t, listFixture, viewFixture)
	ctx := context.Background()
	pr := source.PullRequest{ExternalID: "10", URL: "https://github.com/owner/repo/pull/10", Branch: "aiw/run-10"}
	review, err := driver.ReadPullRequestReview(ctx, pr)
	if err != nil {
		t.Fatal(err)
	}
	if review.Decision != "CHANGES_REQUESTED" {
		t.Fatalf("decision = %q", review.Decision)
	}
	if len(review.Feedback) != 3 {
		t.Fatalf("feedback = %+v", review.Feedback)
	}
	if review.Feedback[0].ID != "review:R_changes" || review.Feedback[1].ID != "thread-comment:C_external" || review.Feedback[1].ThreadID != "THREAD_open" || review.Feedback[2].ID != "pr-comment:IC_external" {
		t.Fatalf("feedback inesperado: %+v", review.Feedback)
	}
	if body := review.Feedback[1].Body; !strings.Contains(body, "[resposta do aiw] bot:") ||
		!strings.Contains(body, "ana:") || strings.Contains(body, source.ExternalReplyMarker) {
		t.Fatalf("conversa da thread inesperada:\n%s", body)
	}
	if err := driver.ReplyPullRequestFeedback(ctx, pr, review.Feedback[1], "corrigido"); err != nil {
		t.Fatal(err)
	}
	if err := driver.ReplyPullRequestFeedback(ctx, pr, review.Feedback[2], "corrigido"); err != nil {
		t.Fatal(err)
	}
	log := readFile(t, logPath)
	if !strings.Contains(log, "api graphql") || !strings.Contains(log, "thread=THREAD_open") {
		t.Fatalf("resposta de thread ausente: %s", log)
	}
	if !strings.Contains(log, "pr comment https://github.com/owner/repo/pull/10") {
		t.Fatalf("comentário geral ausente: %s", log)
	}
	if !strings.Contains(log, source.ExternalReplyMarker) {
		t.Fatalf("marcador de resposta ausente: %s", log)
	}
}

func TestWriteBack(t *testing.T) {
	logPath, driver := setupFakeGH(t, listFixture, viewFixture)
	ctx := context.Background()
	ref := source.Ref{Source: "github", ID: "1"}
	if err := driver.MarkRunning(ctx, ref, "run-1"); err != nil {
		t.Fatal(err)
	}
	if err := driver.MarkDone(ctx, ref, source.RunResult{RunID: "run-1", PRURL: "https://github.com/owner/repo/pull/9", Branch: "aiw/run-1", CostUSD: 0.01}); err != nil {
		t.Fatal(err)
	}
	if err := driver.MarkFailed(ctx, ref, os.ErrDeadlineExceeded); err != nil {
		t.Fatal(err)
	}
	if err := driver.MarkPending(ctx, ref); err != nil {
		t.Fatal(err)
	}
	if err := driver.Comment(ctx, ref, "comentário de teste"); err != nil {
		t.Fatal(err)
	}
	if err := driver.Check(ctx); err != nil {
		t.Fatal(err)
	}
	log := readFile(t, logPath)
	for _, want := range []string{
		"--add-label aiw:running",
		"--add-label aiw:done",
		"--add-label aiw:failed",
		"--remove-label aiw:running",
		"issue comment 1 --repo owner/repo",
		"issue close 1 --repo owner/repo",
		source.WritebackMarker,
		"auth status",
		"repo view owner/repo",
	} {
		if !strings.Contains(log, want) {
			t.Fatalf("log sem %q:\n%s", want, log)
		}
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestCreateTask(t *testing.T) {
	logPath, driver := setupFakeGH(t, listFixture, viewFixture)
	image := filepath.Join(t.TempDir(), "wireframe.png")
	if err := os.WriteFile(image, []byte("png"), 0o644); err != nil {
		t.Fatal(err)
	}
	task, err := driver.CreateTask(context.Background(), source.TaskDraft{
		Title:                 "Nova issue",
		Description:           "Contexto da issue.",
		Acceptance:            []string{"O fluxo funciona."},
		Labels:                []string{"aiw", "backend"},
		DependsOn:             []string{"#70", "72"},
		Assignee:              "ana",
		Attachments:           []string{image},
		AttachmentsAuthorized: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if task.ExternalID != "99" || task.URLs[0] != "https://github.com/owner/repo/issues/99" {
		t.Fatalf("task = %+v", task)
	}
	if len(task.Acceptance) != 1 || !strings.Contains(task.Description, "## Critérios de aceite") {
		t.Fatalf("conteúdo = %+v", task)
	}
	if len(task.DependsOn) != 2 || task.DependsOn[0] != "70" || task.DependsOn[1] != "72" {
		t.Fatalf("depends_on = %v", task.DependsOn)
	}
	if !strings.Contains(task.Description, "<!-- aiw:depends-on 70, 72 -->") {
		t.Fatalf("marcador de dependência ausente:\n%s", task.Description)
	}
	log := readFile(t, logPath)
	for _, want := range []string{"label create aiw", "label create backend", "issue create --repo owner/repo", "--title Nova issue", "--attach " + image, "--label aiw", "--label backend", "--assignee ana", "aiw:depends-on 70, 72"} {
		if !strings.Contains(log, want) {
			t.Fatalf("log sem %q: %s", want, log)
		}
	}
	for _, forbidden := range []string{"Referências visuais", "![Imagem"} {
		if strings.Contains(log, forbidden) {
			t.Fatalf("body não deveria conter %q: %s", forbidden, log)
		}
	}
}

func TestTaskHashIgnoresDependencyBlock(t *testing.T) {
	base := issue{
		Number: 1,
		Title:  "Tarefa",
		Body:   "Corpo\n\n- [ ] critério",
		State:  "OPEN",
	}
	withDeps := base
	withDeps.Body = source.UpsertDependencyBlock(base.Body, []string{"70", "72"})
	plainTask := (&Driver{}).taskFromIssue(base, "github")
	dependencyTask := (&Driver{}).taskFromIssue(withDeps, "github")
	if plainTask.ContentHash != dependencyTask.ContentHash {
		t.Fatalf("hash mudou ao adicionar dependências: %q != %q", plainTask.ContentHash, dependencyTask.ContentHash)
	}
	if len(dependencyTask.DependsOn) != 2 || dependencyTask.DependsOn[0] != "70" {
		t.Fatalf("DependsOn = %v", dependencyTask.DependsOn)
	}
}

func TestSetDependenciesUpdatesBody(t *testing.T) {
	logPath, driver := setupFakeGH(t, listFixture, viewFixture)
	if err := driver.SetDependencies(context.Background(), source.Ref{Source: "github", ID: "1"}, []string{"#70", "72"}); err != nil {
		t.Fatal(err)
	}
	body := readFile(t, filepath.Join(filepath.Dir(logPath), "fixtures", "edited-body.md"))
	if !strings.Contains(body, "## Dependências") || !strings.Contains(body, "<!-- aiw:depends-on 70, 72 -->") {
		t.Fatalf("body sem dependências:\n%s", body)
	}
	if !strings.Contains(body, "Corpo com tarefas") {
		t.Fatalf("body original perdido:\n%s", body)
	}
	if log := readFile(t, logPath); !strings.Contains(log, "issue edit 1 --repo owner/repo --body-file") {
		t.Fatalf("comando de edição ausente:\n%s", log)
	}
}

func TestDownloadableAttachmentRefs(t *testing.T) {
	urls, skipped := downloadableAttachmentRefs([]string{
		"/home/donwellus/image.png",
		"https://github.com/user-attachments/assets/abc",
		"https://raw.githubusercontent.com/owner/repo/main/a.jpg",
	})
	if len(urls) != 2 || len(skipped) != 1 || skipped[0] != "/home/donwellus/image.png" {
		t.Fatalf("urls=%+v skipped=%+v", urls, skipped)
	}
}

func TestFetchAttachmentsRejectsOnlyLocalPaths(t *testing.T) {
	_, driver := setupFakeGH(t, listFixture, viewFixture)
	task := &source.Task{Description: "![wireframe](/home/donwellus/wireframe.png)"}
	if _, err := driver.FetchAttachments(context.Background(), task, t.TempDir()); err == nil {
		t.Fatal("paths locais sem URL deveriam falhar")
	}
}

func TestCloseIssue(t *testing.T) {
	logPath, driver := setupFakeGH(t, listFixture, viewFixture)
	if err := driver.CloseIssue(context.Background(), source.Ref{Source: "github", ID: "1"}, "duplicada"); err != nil {
		t.Fatal(err)
	}
	log := readFile(t, logPath)
	if !strings.Contains(log, "issue close 1 --repo owner/repo --comment duplicada") {
		t.Fatalf("fechamento ausente: %s", log)
	}
}

func TestCloseIssueSkipsAlreadyClosedIssue(t *testing.T) {
	closedFixture := strings.Replace(viewFixture, `"state":"OPEN"`, `"state":"CLOSED"`, 1)
	logPath, driver := setupFakeGH(t, listFixture, closedFixture)
	if err := driver.CloseIssue(context.Background(), source.Ref{Source: "github", ID: "1"}, "duplicada"); err != nil {
		t.Fatal(err)
	}
	if log := readFile(t, logPath); strings.Contains(log, "issue close") {
		t.Fatalf("issue já fechada não deveria executar close: %s", log)
	}
}

func TestAllowedAttachmentHost(t *testing.T) {
	for _, host := range []string{
		"github.com",
		"raw.githubusercontent.com",
		"github-production-user-asset-6210df.s3.amazonaws.com",
		"github-production-release-asset-6210df.s3.amazonaws.com",
	} {
		if !allowedAttachmentHost(host) {
			t.Fatalf("host deveria ser permitido: %s", host)
		}
	}
	for _, host := range []string{
		"evil.example.com",
		"s3.amazonaws.com",
		"github-production-user-asset.evil.s3.amazonaws.com",
	} {
		if allowedAttachmentHost(host) {
			t.Fatalf("host não deveria ser permitido: %s", host)
		}
	}
	if !s3AttachmentHost("github-production-user-asset-6210df.s3.amazonaws.com") {
		t.Fatal("host de user asset deveria ser identificado como S3")
	}
}

func TestTaskHashIgnoresAIGeneratedComments(t *testing.T) {
	item := issue{
		Number: 1,
		Title:  "Tarefa",
		Body:   "- [ ] critério",
		State:  "OPEN",
		Comments: []comment{
			{Body: "comentário humano"},
			{Body: source.WritebackMarker + "\naiw: run `run-1` concluída."},
			{Body: "aiw: run `run-old` concluída."},
			{Body: source.ExternalReplyMarker + "\nresposta"},
		},
	}
	task := (&Driver{}).taskFromIssue(item, "github")
	want := source.HashContent(item.Title, item.Body+"\ncomentário humano\n", task.Acceptance)
	if task.ContentHash != want {
		t.Fatalf("hash = %q, esperado %q", task.ContentHash, want)
	}
	if !source.IsAIGeneratedComment("aiw: run `run-old` falhou.") {
		t.Fatal("comentário legado de falha deveria ser reconhecido")
	}
}

func TestMarkDoneClosedIssueIsIdempotent(t *testing.T) {
	closedFixture := strings.Replace(viewFixture, `"state":"OPEN"`, `"state":"CLOSED"`, 1)
	logPath, driver := setupFakeGH(t, listFixture, closedFixture)
	if err := driver.MarkDone(context.Background(), source.Ref{Source: "github", ID: "1"}, source.RunResult{RunID: "run-1", Branch: "aiw/run-1"}); err != nil {
		t.Fatal(err)
	}
	if log := readFile(t, logPath); strings.Contains(log, "issue close") {
		t.Fatalf("issue já fechada não deveria executar close: %s", log)
	}
}

func collectionDriver(t *testing.T, logJSON, viewJSON string, collection *config.CollectionConfig) (string, *Driver) {
	t.Helper()
	logPath, driver := setupFakeGH(t, logJSON, viewJSON)
	driver.cfg.Collection = collection
	return logPath, driver
}

func TestAuthorizeOwner(t *testing.T) {
	for _, decision := range []string{"auto", "manual", "deny"} {
		t.Run(decision, func(t *testing.T) {
			_, driver := collectionDriver(t, listFixture, viewFixture, &config.CollectionConfig{Owner: decision, Groups: "auto", Others: "auto", ApprovalLabel: "aiw:approved", CacheTTL: config.Duration(time.Minute)})
			task := &source.Task{Source: "github", ExternalID: "1", Author: "ana"}
			got, err := driver.Authorize(context.Background(), task)
			if err != nil {
				t.Fatal(err)
			}
			if got.Level != "owner" || got.Decision != decision || got.Permission != "owner" {
				t.Fatalf("decision = %+v", got)
			}
			if task.ProviderMeta[source.MetaCollectionDecision] != decision || task.ProviderMeta[source.MetaCollectionLevel] != "owner" {
				t.Fatalf("meta = %+v", task.ProviderMeta)
			}
		})
	}
}

func TestAuthorizePermissionTable(t *testing.T) {
	for permission, wantLevel := range map[string]string{
		"push": "groups", "maintain": "groups", "admin": "groups",
		"triage": "others", "pull": "others", "read": "others", "none": "others",
	} {
		t.Run(permission, func(t *testing.T) {
			t.Setenv("GH_PERMISSION", permission)
			_, driver := collectionDriver(t, listFixture, viewFixture, &config.CollectionConfig{Owner: "auto", Groups: "auto", Others: "auto", ApprovalLabel: "aiw:approved"})
			got, err := driver.Authorize(context.Background(), &source.Task{Source: "github", ExternalID: "1", Author: "bia"})
			if err != nil {
				t.Fatal(err)
			}
			if got.Level != wantLevel || got.Permission != permission || got.Decision != "auto" {
				t.Fatalf("decision = %+v", got)
			}
		})
	}
}

func TestAuthorize404IsOthers(t *testing.T) {
	t.Setenv("GH_PERM_404", "1")
	_, driver := collectionDriver(t, listFixture, viewFixture, &config.CollectionConfig{Owner: "auto", Groups: "auto", Others: "manual", ApprovalLabel: "aiw:approved"})
	got, err := driver.Authorize(context.Background(), &source.Task{Source: "github", ExternalID: "1", Author: "externo"})
	if err != nil {
		t.Fatalf("404 não deveria ser erro: %v", err)
	}
	if got.Level != "others" || got.Permission != "none" || got.Decision != "manual" {
		t.Fatalf("decision = %+v", got)
	}
}

func TestAuthorizeFailClosed(t *testing.T) {
	for name, env := range map[string]string{"login": "GH_LOGIN_FAIL", "permission": "GH_PERM_FAIL"} {
		t.Run(name, func(t *testing.T) {
			t.Setenv(env, "1")
			_, driver := collectionDriver(t, listFixture, viewFixture, &config.CollectionConfig{Owner: "auto", Groups: "auto", Others: "auto", ApprovalLabel: "aiw:approved"})
			got, err := driver.Authorize(context.Background(), &source.Task{Source: "github", ExternalID: "1", Author: "bia"})
			if err == nil {
				t.Fatal("falha de API deveria retornar erro")
			}
			if got.Decision != "manual" || got.Reason == "" {
				t.Fatalf("decision = %+v", got)
			}
		})
	}
}

func TestAuthorizeCachesLoginAndPermission(t *testing.T) {
	logPath, driver := collectionDriver(t, listFixture, viewFixture, &config.CollectionConfig{Owner: "auto", Groups: "auto", Others: "auto", ApprovalLabel: "aiw:approved", CacheTTL: config.Duration(5 * time.Minute)})
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	driver.now = func() time.Time { return now }
	ctx := context.Background()
	if _, err := driver.Authorize(ctx, &source.Task{Source: "github", ExternalID: "1", Author: "ana"}); err != nil {
		t.Fatal(err)
	}
	if _, err := driver.Authorize(ctx, &source.Task{Source: "github", ExternalID: "1", Author: "ana"}); err != nil {
		t.Fatal(err)
	}
	if count := strings.Count(readFile(t, logPath), "api user --jq .login"); count != 1 {
		t.Fatalf("login chamado %d vez(es)", count)
	}
	if _, err := driver.Authorize(ctx, &source.Task{Source: "github", ExternalID: "2", Author: "bia"}); err != nil {
		t.Fatal(err)
	}
	if _, err := driver.Authorize(ctx, &source.Task{Source: "github", ExternalID: "2", Author: "bia"}); err != nil {
		t.Fatal(err)
	}
	if count := strings.Count(readFile(t, logPath), "collaborators/bia/permission"); count != 1 {
		t.Fatalf("permissão de bia chamada %d vez(es)", count)
	}
	if _, err := driver.Authorize(ctx, &source.Task{Source: "github", ExternalID: "3", Author: "caio"}); err != nil {
		t.Fatal(err)
	}
	if count := strings.Count(readFile(t, logPath), "collaborators/"); count != 2 {
		t.Fatalf("permissões chamadas %d vez(es)", count)
	}
	now = now.Add(6 * time.Minute)
	if _, err := driver.Authorize(ctx, &source.Task{Source: "github", ExternalID: "1", Author: "ana"}); err != nil {
		t.Fatal(err)
	}
	if count := strings.Count(readFile(t, logPath), "api user --jq .login"); count != 2 {
		t.Fatalf("login após TTL chamado %d vez(es)", count)
	}
}

func TestAuthorizeApprovalLabelReleasesManualOnly(t *testing.T) {
	t.Setenv("GH_PERMISSION", "none")
	_, driver := collectionDriver(t, listFixture, viewFixture, &config.CollectionConfig{Owner: "auto", Groups: "auto", Others: "manual", ApprovalLabel: "aiw:approved"})
	got, err := driver.Authorize(context.Background(), &source.Task{Source: "github", ExternalID: "1", Author: "externo", Labels: []string{"aiw", "aiw:approved"}})
	if err != nil {
		t.Fatal(err)
	}
	if got.Decision != "auto" || got.Level != "others" {
		t.Fatalf("decision = %+v", got)
	}

	_, driver = collectionDriver(t, listFixture, viewFixture, &config.CollectionConfig{Owner: "auto", Groups: "auto", Others: "deny", ApprovalLabel: "aiw:approved"})
	got, err = driver.Authorize(context.Background(), &source.Task{Source: "github", ExternalID: "1", Author: "externo", Labels: []string{"aiw", "aiw:approved"}})
	if err != nil {
		t.Fatal(err)
	}
	if got.Decision != "deny" {
		t.Fatalf("label não deveria sobrescrever deny: %+v", got)
	}
}

func TestAuthorizeMissingAuthorIsOthers(t *testing.T) {
	_, driver := collectionDriver(t, listFixture, viewFixture, &config.CollectionConfig{Owner: "auto", Groups: "auto", Others: "manual", ApprovalLabel: "aiw:approved"})
	got, err := driver.Authorize(context.Background(), &source.Task{Source: "github", ExternalID: "1"})
	if err != nil {
		t.Fatal(err)
	}
	if got.Level != "others" || got.Permission != "none" || got.Decision != "manual" {
		t.Fatalf("decision = %+v", got)
	}
}
