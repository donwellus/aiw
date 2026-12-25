package ci

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var runURLRe = regexp.MustCompile(`^https?://github\.com/([^/]+)/([^/]+)/actions/runs/([0-9]+)(?:/job/([0-9]+))?/?$`)

type RunRef struct {
	Owner string
	Repo  string
	RunID string
	JobID string
}

func ParseRunRef(raw string) (RunRef, error) {
	raw = strings.TrimSpace(raw)
	match := runURLRe.FindStringSubmatch(raw)
	if match == nil {
		return RunRef{}, fmt.Errorf("%w: URL de check não é uma execução do GitHub Actions: %s", ErrPermanent, raw)
	}
	return RunRef{Owner: match[1], Repo: match[2], RunID: match[3], JobID: match[4]}, nil
}

type GitHubProvider struct{}

func NewGitHubProvider() *GitHubProvider {
	return &GitHubProvider{}
}

// FetchFailureLog busca o log de falha do check no provider GitHub.
// Ordem de captura com JobID: API de logs do job (funciona com outros jobs do
// workflow em andamento) → fallback gh run view --log-failed [--job]. Sem JobID,
// resolve o job e só baixa o log quando o run está completed. Sucesso passa por
// redaction e truncamento; falha dupla prefere ErrPermanent.
func (g *GitHubProvider) FetchFailureLog(ctx context.Context, req LogRequest) (LogResult, error) {
	provider := strings.TrimSpace(req.Provider)
	if provider == "" {
		provider = "github"
	}
	if !strings.EqualFold(provider, "github") {
		return LogResult{}, fmt.Errorf("%w: provider de CI não suportado: %s", ErrPermanent, provider)
	}

	ref, err := ParseRunRef(req.CheckURL)
	owner, repo := splitRepo(req.Repository)
	if err != nil {
		if strings.TrimSpace(req.RunID) == "" {
			return LogResult{}, err
		}
		ref = RunRef{Owner: owner, Repo: repo, RunID: strings.TrimSpace(req.RunID), JobID: strings.TrimSpace(req.JobID)}
	}
	if ref.Owner == "" || ref.Repo == "" {
		ref.Owner, ref.Repo = owner, repo
	}
	if ref.RunID == "" {
		ref.RunID = strings.TrimSpace(req.RunID)
	}
	if ref.JobID == "" {
		ref.JobID = strings.TrimSpace(req.JobID)
	}
	if ref.RunID == "" {
		return LogResult{}, fmt.Errorf("%w: run id do CI não informado", ErrPermanent)
	}

	if ref.JobID == "" && ref.Owner != "" && ref.Repo != "" {
		jobID, err := resolveJobID(ctx, req.Workdir, ref.Owner, ref.Repo, ref.RunID, req.CheckName)
		if err != nil {
			if errors.Is(err, ErrPermanent) {
				return LogResult{Metadata: metadataFor(req, ref, "")}, err
			}
			return LogResult{Metadata: metadataFor(req, ref, ""), Transient: true}, err
		}
		ref.JobID = jobID
	}

	if ref.JobID != "" {
		// Ordem de captura: API de logs do job (funciona com outros jobs do
		// mesmo workflow run ainda em andamento) → fallback `gh run view
		// --log-failed --job`. Só a falha dupla propaga erro; ErrPermanent em
		// qualquer tentativa vence na classificação final.
		var jobErr error
		if ref.Owner != "" && ref.Repo != "" {
			logText, err := jobLog(ctx, req.Workdir, ref.Owner, ref.Repo, ref.JobID)
			if err == nil {
				return buildResult(req, ref, logText, "completed"), nil
			}
			jobErr = err
		}
		logText, fallbackErr := viewLog(ctx, req.Workdir, ref.RunID, ref.JobID)
		if fallbackErr == nil {
			return buildResult(req, ref, logText, "completed"), nil
		}
		err := combineLogErrors(jobErr, fallbackErr)
		return LogResult{Metadata: metadataFor(req, ref, ""), Transient: errors.Is(err, ErrTransient)}, err
	}

	status, err := runStatus(ctx, req.Workdir, ref.RunID)
	if err != nil {
		return LogResult{Metadata: metadataFor(req, ref, ""), Transient: errors.Is(err, ErrTransient)}, err
	}
	if status != "completed" {
		return LogResult{
				Metadata:  metadataFor(req, ref, status),
				Transient: true,
				Status:    status,
			},
			fmt.Errorf("%w: CI ainda em progresso (status=%s)", ErrTransient, status)
	}
	logText, err := viewLog(ctx, req.Workdir, ref.RunID, "")
	if err != nil {
		return LogResult{Metadata: metadataFor(req, ref, "completed"), Transient: errors.Is(err, ErrTransient)}, err
	}
	return buildResult(req, ref, logText, "completed"), nil
}

func buildResult(req LogRequest, ref RunRef, logText, status string) LogResult {
	redacted := RedactSecrets(logText)
	out, truncated, original := TruncateLog(redacted, DefaultMaxLogBytes)
	return LogResult{
		Metadata:      metadataFor(req, ref, status),
		Log:           out,
		Truncated:     truncated,
		OriginalBytes: original,
		Status:        status,
	}
}

func metadataFor(req LogRequest, ref RunRef, status string) LogMetadata {
	provider := strings.TrimSpace(req.Provider)
	if provider == "" {
		provider = "github"
	}
	return LogMetadata{
		Provider:      provider,
		ProviderRunID: ref.RunID,
		ProviderJobID: ref.JobID,
		Check:         req.CheckName,
		URL:           strings.TrimSpace(req.CheckURL),
		Conclusion:    strings.TrimSpace(req.Conclusion),
		CapturedAt:    time.Now().UTC(),
	}
}

func splitRepo(repository string) (string, string) {
	parts := strings.SplitN(strings.TrimSpace(repository), "/", 2)
	if len(parts) != 2 {
		return "", ""
	}
	return strings.TrimSpace(parts[0]), strings.TrimSpace(parts[1])
}

type ghJob struct {
	ID         int64  `json:"id"`
	Name       string `json:"name"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
}

type ghJobsResponse struct {
	Jobs []ghJob `json:"jobs"`
}

func resolveJobID(ctx context.Context, workdir, owner, repo, runID, checkName string) (string, error) {
	cmd := exec.CommandContext(ctx, "gh", "api", fmt.Sprintf("repos/%s/%s/actions/runs/%s/jobs", owner, repo, runID))
	cmd.Dir = workdir
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		classified := classifyError(stderr.String(), exitCodeOf(err))
		if errors.Is(classified, ErrPermanent) {
			return "", classified
		}
		return "", nil
	}
	var resp ghJobsResponse
	if err := json.Unmarshal(stdout.Bytes(), &resp); err != nil {
		return "", nil
	}
	want := strings.TrimSpace(checkName)
	var matches []ghJob
	for _, job := range resp.Jobs {
		if !strings.EqualFold(strings.TrimSpace(job.Conclusion), "failure") {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(job.Name), want) {
			matches = append(matches, job)
		}
	}
	if len(matches) != 1 {
		return "", nil
	}
	return strconv.FormatInt(matches[0].ID, 10), nil
}

func runStatus(ctx context.Context, workdir, runID string) (string, error) {
	cmd := exec.CommandContext(ctx, "gh", "run", "view", runID, "--json", "status,conclusion")
	cmd.Dir = workdir
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return "", classifyError(stderr.String(), exitCodeOf(err))
	}
	var payload struct {
		Status     string `json:"status"`
		Conclusion string `json:"conclusion"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &payload); err != nil {
		return "", fmt.Errorf("%w: resposta inválida de gh run view: %v", ErrTransient, err)
	}
	return strings.ToLower(strings.TrimSpace(payload.Status)), nil
}

// jobLog baixa o log de um job específico pela API de logs do GitHub
// (repos/<owner>/<repo>/actions/jobs/<jobID>/logs). Diferente de
// `gh run view --log-failed`, a API devolve o log de um job concluído mesmo
// enquanto outros jobs do mesmo workflow run ainda estão em andamento.
func jobLog(ctx context.Context, workdir, owner, repo, jobID string) (string, error) {
	cmd := exec.CommandContext(ctx, "gh", "api",
		fmt.Sprintf("repos/%s/%s/actions/jobs/%s/logs", owner, repo, jobID))
	cmd.Dir = workdir
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return "", classifyError(stderr.String(), exitCodeOf(err))
	}
	logText := strings.TrimSpace(stdout.String())
	if logText == "" {
		return "", fmt.Errorf("%w: log do job vazio", ErrTransient)
	}
	return logText, nil
}

// combineLogErrors aplica a regra determinística quando a API do job e o
// fallback falham: ErrPermanent em qualquer uma das tentativas torna o erro
// final permanente; senão o erro é transitório. A mensagem mantém o stderr
// classificado da tentativa escolhida e menciona a outra tentativa.
func combineLogErrors(jobErr, fallbackErr error) error {
	if jobErr == nil {
		return fallbackErr
	}
	jobPerm := errors.Is(jobErr, ErrPermanent)
	fbPerm := errors.Is(fallbackErr, ErrPermanent)
	var base, other error
	switch {
	case jobPerm && !fbPerm:
		base, other = jobErr, fallbackErr
	case fbPerm && !jobPerm:
		base, other = fallbackErr, jobErr
	default:
		base, other = fallbackErr, jobErr
	}
	return fmt.Errorf("%w (outra tentativa: %v)", base, other)
}

func viewLog(ctx context.Context, workdir, runID, jobID string) (string, error) {
	args := []string{"run", "view", runID, "--log-failed"}
	if jobID != "" {
		args = append(args, "--job", jobID)
	}
	cmd := exec.CommandContext(ctx, "gh", args...)
	cmd.Dir = workdir
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return "", classifyError(stderr.String(), exitCodeOf(err))
	}
	logText := strings.TrimSpace(stdout.String())
	if logText == "" {
		return "", fmt.Errorf("%w: log do check vazio", ErrTransient)
	}
	return logText, nil
}

func exitCodeOf(err error) int {
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return exitErr.ExitCode()
	}
	return -1
}
