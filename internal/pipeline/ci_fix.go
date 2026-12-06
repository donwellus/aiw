package pipeline

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/telemetry"
	"github.com/donwellus/aiw/internal/worktree"
)

var (
	ErrCITransient = errors.New("ci: falha transitória")
	ErrCIPermanent = errors.New("ci: falha permanente")
)

var (
	ciRunURLRe = regexp.MustCompile(`^https?://github\.com/([^/]+)/([^/]+)/actions/runs/([0-9]+)(?:/job/([0-9]+))?/?$`)
	prURLRe    = regexp.MustCompile(`^https?://github\.com/([^/]+)/([^/]+)/pull/[0-9]+`)
)

type ciRunRef struct {
	Owner string
	Repo  string
	RunID string
	JobID string
}

type ciAudit struct {
	Kind      string
	AIRunID   string
	GHRunID   string
	GHJobID   string
	Reason    string
	UpdatedAt time.Time
}

type ciVerdict struct {
	Decision string
	Details  string
}

func (p *Pipeline) ciFixState(run *RunState) *CIFixState {
	if run.CIFix == nil {
		run.CIFix = &CIFixState{}
	}
	return run.CIFix
}

func (p *Pipeline) ciFixCheckAllowed(name string) bool {
	for _, pattern := range p.Cfg.Delivery.CIFixChecks {
		if config.MatchCheckPattern(pattern, name) {
			return true
		}
	}
	return false
}

func (p *Pipeline) failedCIFixChecks(status prStatus) []prCheck {
	if !p.Cfg.Delivery.CIFixEnabled() {
		return nil
	}
	var failed []prCheck
	for _, check := range status.StatusChecks {
		name := checkName(check)
		if p.ciFixCheckAllowed(name) && checkFailed(check) {
			failed = append(failed, check)
		}
	}
	return failed
}

func (p *Pipeline) remediateCIFailure(ctx context.Context, run *RunState, trace telemetry.Trace, wt *worktree.Worktree, check prCheck, budget float64) (bool, error) {
	state := p.ciFixState(run)
	maxRounds := p.Cfg.Delivery.MaxCIFixRounds
	if maxRounds <= 0 {
		maxRounds = 3
	}
	checkLabel := checkName(check)
	if state.Rounds >= maxRounds {
		reason := fmt.Sprintf("check %s excedeu %d rodada(s) de correção automática", checkLabel, maxRounds)
		return false, p.pauseCIFix(run, checkLabel, reason, "")
	}

	logText, _, err := p.fetchCIFailureLog(ctx, run, check)
	if err != nil {
		if errors.Is(err, ErrCITransient) {
			return false, fmt.Errorf("%w: %w", ErrCITransient, err)
		}
		return false, p.pauseCIFixKind(run, checkLabel, "permanent",
			"não foi possível obter o log do CI (permanente): "+err.Error(), "")
	}
	state.Rounds++
	state.LastCheck = checkLabel
	state.LastError = ""
	state.UpdatedAt = time.Now().UTC()
	p.save(run, p.runDir(run))

	logName := fmt.Sprintf("ci-failure-round-%d.log", state.Rounds)
	p.writeWork(run, logName, logText)
	fixName := fmt.Sprintf("ci-fix-round-%d.md", state.Rounds)
	fixPath := p.workArtifact(run, fixName)

	data := p.promptData(run)
	data.CICheck = checkLabel
	data.CIFailure = truncateForPrompt(logText, 60000)
	data.CIFailurePath = p.workArtifact(run, logName)
	data.CIFixPath = fixPath
	data.CIFixRound = state.Rounds
	prompt, err := p.render("ci-correct", data)
	if err != nil {
		return false, err
	}
	engineName, model := p.engineFor(run, "correct")
	res, err := p.callEngineNamed(ctx, run, trace, "deliver", "ci-correct", engineName, model, prompt, budget)
	if err != nil {
		state.LastError = err.Error()
		state.UpdatedAt = time.Now().UTC()
		p.save(run, p.runDir(run))
		return false, p.pauseCIFix(run, checkLabel, "agente de qualidade falhou: "+err.Error(), logText)
	}
	if _, statErr := os.Stat(fixPath); statErr != nil {
		if !errors.Is(statErr, os.ErrNotExist) {
			return false, statErr
		}
		if strings.TrimSpace(res.Output) == "" {
			return false, p.pauseCIFix(run, checkLabel, "agente de qualidade não gerou resposta", logText)
		}
		p.writeWork(run, fixName, res.Output+"\n")
	}
	verdict := parseCIVerdict(p.readWork(run, fixName))
	state.LastDecision = verdict.Decision
	state.UpdatedAt = time.Now().UTC()
	appendEvent(p.runDir(run), "ci.fix.decision", map[string]any{"round": state.Rounds, "check": checkLabel, "decision": verdict.Decision})
	p.save(run, p.runDir(run))

	switch verdict.Decision {
	case "FIX_CODE", "FIX_TEST":
		files, err := wt.WorkingFiles(ctx)
		if err != nil {
			return false, err
		}
		if len(files) == 0 {
			return false, p.pauseCIFix(run, checkLabel, "agente decidiu "+verdict.Decision+" mas não alterou arquivos", logText)
		}
		allowlisted, err := validateCIFixFiles(verdict.Decision, files, p.Cfg.Delivery.CIFixTestFiles)
		if err != nil {
			return false, p.pauseCIFix(run, checkLabel, err.Error(), logText)
		}
		if verdict.Decision == "FIX_TEST" && len(allowlisted) > 0 {
			appendCIFixTestAllowlistEvent(p.runDir(run), allowlisted, state.Rounds, checkLabel)
		}
		ok, localLog, err := p.runTests(ctx, run, trace)
		if err != nil {
			return false, err
		}
		if !ok {
			return false, p.pauseCIFix(run, checkLabel, "testes locais falharam após a correção:\n"+truncateForPrompt(localLog, 12000), logText)
		}
		if _, err := p.snapshotDiff(run); err != nil {
			return false, err
		}
		committed, err := wt.Commit(ctx, fmt.Sprintf("aiw: fix CI %s (%s)", checkLabel, run.ID))
		if err != nil {
			return false, err
		}
		if !committed {
			return false, p.pauseCIFix(run, checkLabel, "agente não produziu alteração para commit", logText)
		}
		if err := wt.Push(ctx); err != nil {
			return false, p.pauseCIFix(run, checkLabel, "push da correção de CI falhou: "+err.Error(), logText)
		}
		head, _ := wt.RevParse(ctx, "HEAD")
		state.LastHead = strings.TrimSpace(head)
		state.BlockersPath = ""
		state.UpdatedAt = time.Now().UTC()
		p.save(run, p.runDir(run))
		p.mirror(run)
		appendEvent(p.runDir(run), "ci.fix.pushed", map[string]any{"round": state.Rounds, "check": checkLabel, "head": state.LastHead})
		return true, nil
	case "RETRY_CI":
		if err := rerunCIFailure(ctx, run, check); err != nil {
			return false, p.pauseCIFix(run, checkLabel, "não foi possível reexecutar o CI: "+err.Error(), logText)
		}
		state.LastError = ""
		state.UpdatedAt = time.Now().UTC()
		p.save(run, p.runDir(run))
		appendEvent(p.runDir(run), "ci.fix.retry", map[string]any{"round": state.Rounds, "check": checkLabel})
		return true, nil
	case "NEEDS_CLARIFICATION":
		return false, p.pauseCIFix(run, checkLabel, "agente de qualidade precisa de decisão humana:\n"+verdict.Details, logText)
	default:
		return false, p.pauseCIFix(run, checkLabel, "decisão de CI desconhecida: "+verdict.Decision, logText)
	}
}

func parseCIRunRef(raw string) (ciRunRef, error) {
	raw = strings.TrimSpace(raw)
	match := ciRunURLRe.FindStringSubmatch(raw)
	if match == nil {
		return ciRunRef{}, fmt.Errorf("%w: URL de check não é uma execução do GitHub Actions: %s", ErrCIPermanent, raw)
	}
	return ciRunRef{Owner: match[1], Repo: match[2], RunID: match[3], JobID: match[4]}, nil
}

func ciCheckURL(check prCheck) string {
	if url := strings.TrimSpace(check.DetailsURL); url != "" {
		return url
	}
	return strings.TrimSpace(check.TargetURL)
}

func parsePRRepo(prURL string) (string, string) {
	match := prURLRe.FindStringSubmatch(strings.TrimSpace(prURL))
	if match == nil {
		return "", ""
	}
	return match[1], match[2]
}

func exitCodeOf(err error) int {
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return exitErr.ExitCode()
	}
	return -1
}

func classifyCILogError(stderr string, exitCode int) error {
	msg := strings.TrimSpace(stderr)
	lower := strings.ToLower(msg)
	permanent := []string{
		"bad credentials",
		"authentication",
		"gh auth login",
		"http 401",
		"http 403",
		"status code 401",
		"status code 403",
		"not found",
		"http 404",
		"status code 404",
		"invalid argument",
		"unknown flag",
		"no such run",
		"could not resolve to a run",
	}
	for _, pattern := range permanent {
		if strings.Contains(lower, pattern) {
			return fmt.Errorf("%w: %s", ErrCIPermanent, msg)
		}
	}
	transient := []string{
		"still in progress",
		"still running",
		"has not completed",
		"logs will be available",
		"not yet available",
		"i/o timeout",
		"connection reset",
		"connection refused",
		"no such host",
		"tls handshake",
		"unexpected eof",
		"http 429",
		"http 500",
		"http 502",
		"http 503",
		"http 504",
		"rate limit",
		"timeout",
	}
	for _, pattern := range transient {
		if strings.Contains(lower, pattern) {
			return fmt.Errorf("%w: %s", ErrCITransient, msg)
		}
	}
	if msg == "" {
		return fmt.Errorf("%w: erro desconhecido (exit %d)", ErrCITransient, exitCode)
	}
	return fmt.Errorf("%w: %s", ErrCITransient, msg)
}

func (p *Pipeline) pauseCIFixKind(run *RunState, check, kind, reason, logText string) error {
	state := p.ciFixState(run)
	audit := ciAudit{
		Kind:      kind,
		AIRunID:   run.ID,
		GHRunID:   state.LastRunID,
		GHJobID:   state.LastJobID,
		Reason:    reason,
		UpdatedAt: time.Now().UTC(),
	}
	var builder strings.Builder
	builder.WriteString("# Correção de CI bloqueada\n\n")
	fmt.Fprintf(&builder, "Check: %s\n\n", check)
	if state.Rounds > 0 {
		fmt.Fprintf(&builder, "Rodada: %d\n\n", state.Rounds)
	}
	builder.WriteString(reason)
	builder.WriteString("\n")
	if audit.AIRunID != "" {
		fmt.Fprintf(&builder, "\nRun AIW: %s\n", audit.AIRunID)
	}
	if audit.GHRunID != "" {
		fmt.Fprintf(&builder, "Run GitHub: %s\n", audit.GHRunID)
	}
	if audit.GHJobID != "" {
		fmt.Fprintf(&builder, "Job GitHub: %s\n", audit.GHJobID)
	}
	builder.WriteString("\n")
	if strings.TrimSpace(logText) != "" {
		builder.WriteString("## Log do CI\n\n```\n")
		builder.WriteString(truncateForPrompt(logText, 20000))
		builder.WriteString("\n```\n")
	}
	p.writeWork(run, "ci-blockers.md", builder.String())
	state.BlockersPath = p.workArtifact(run, "ci-blockers.md")
	state.LastError = reason
	state.UpdatedAt = audit.UpdatedAt
	p.save(run, p.runDir(run))
	p.mirror(run)
	appendEvent(p.runDir(run), "ci.fix.blocked", map[string]any{
		"check":      check,
		"reason":     reason,
		"kind":       audit.Kind,
		"aiw_run_id": audit.AIRunID,
		"gh_run_id":  audit.GHRunID,
		"gh_job_id":  audit.GHJobID,
	})
	return fmt.Errorf("%w: %s", ErrDeliveryPending, reason)
}

func (p *Pipeline) pauseCIFix(run *RunState, check, reason, logText string) error {
	return p.pauseCIFixKind(run, check, "blocked", reason, logText)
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

func (p *Pipeline) resolveCIJobID(ctx context.Context, run *RunState, ref ciRunRef, check prCheck) (string, error) {
	if ref.JobID != "" {
		return ref.JobID, nil
	}
	owner, repo := ref.Owner, ref.Repo
	if owner == "" || repo == "" {
		owner, repo = parsePRRepo(run.PRURL)
	}
	if owner == "" || repo == "" {
		return "", nil
	}
	cmd := exec.CommandContext(ctx, "gh", "api", fmt.Sprintf("repos/%s/%s/actions/runs/%s/jobs", owner, repo, ref.RunID))
	cmd.Dir = run.Worktree
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if runErr := cmd.Run(); runErr != nil {
		classified := classifyCILogError(stderr.String(), exitCodeOf(runErr))
		if errors.Is(classified, ErrCIPermanent) {
			return "", classified
		}
		return "", nil
	}
	var resp ghJobsResponse
	if err := json.Unmarshal(stdout.Bytes(), &resp); err != nil {
		return "", nil
	}
	want := strings.TrimSpace(checkName(check))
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

func (p *Pipeline) fetchCIFailureLog(ctx context.Context, run *RunState, check prCheck) (string, ciRunRef, error) {
	ref, err := parseCIRunRef(ciCheckURL(check))
	if err != nil {
		return "", ref, err
	}
	state := p.ciFixState(run)
	state.LastRunID = ref.RunID
	state.UpdatedAt = time.Now().UTC()
	p.save(run, p.runDir(run))

	jobID, err := p.resolveCIJobID(ctx, run, ref, check)
	if err != nil {
		return "", ref, err
	}
	ref.JobID = jobID
	if jobID != "" {
		state.LastJobID = jobID
		state.UpdatedAt = time.Now().UTC()
		p.save(run, p.runDir(run))
	}

	if ref.JobID != "" {
		logText, err := p.viewCILog(ctx, run, ref.RunID, ref.JobID)
		return logText, ref, err
	}

	status, err := p.ciRunStatus(ctx, run, ref.RunID)
	if err != nil {
		return "", ref, err
	}
	if status != "completed" {
		return "", ref, fmt.Errorf("%w: CI ainda em progresso (status=%s)", ErrCITransient, status)
	}
	logText, err := p.viewCILog(ctx, run, ref.RunID, "")
	return logText, ref, err
}

func (p *Pipeline) ciRunStatus(ctx context.Context, run *RunState, runID string) (string, error) {
	cmd := exec.CommandContext(ctx, "gh", "run", "view", runID, "--json", "status,conclusion")
	cmd.Dir = run.Worktree
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return "", classifyCILogError(stderr.String(), exitCodeOf(err))
	}
	var payload struct {
		Status     string `json:"status"`
		Conclusion string `json:"conclusion"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &payload); err != nil {
		return "", fmt.Errorf("%w: resposta inválida de gh run view: %v", ErrCITransient, err)
	}
	return strings.ToLower(strings.TrimSpace(payload.Status)), nil
}

func (p *Pipeline) viewCILog(ctx context.Context, run *RunState, runID, jobID string) (string, error) {
	args := []string{"run", "view", runID, "--log-failed"}
	if jobID != "" {
		args = append(args, "--job", jobID)
	}
	cmd := exec.CommandContext(ctx, "gh", args...)
	cmd.Dir = run.Worktree
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return "", classifyCILogError(stderr.String(), exitCodeOf(err))
	}
	logText := strings.TrimSpace(stdout.String())
	if logText == "" {
		return "", fmt.Errorf("%w: log do check vazio", ErrCITransient)
	}
	return logText, nil
}

func rerunCIFailure(ctx context.Context, run *RunState, check prCheck) error {
	ref, err := parseCIRunRef(ciCheckURL(check))
	if err != nil {
		return err
	}
	args := []string{"run", "rerun", ref.RunID, "--failed"}
	if ref.JobID != "" {
		args = append(args, "--job", ref.JobID)
	}
	cmd := exec.CommandContext(ctx, "gh", args...)
	cmd.Dir = run.Worktree
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("gh run rerun: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return nil
}

func (p *Pipeline) ciTimeoutReason(run *RunState, check prCheck) string {
	state := p.ciFixState(run)
	runID := strings.TrimSpace(state.LastRunID)
	if runID == "" {
		runID = "desconhecido"
	}
	reason := fmt.Sprintf("timeout aguardando conclusão/log do CI: run %s check %s", runID, checkName(check))
	if jobID := strings.TrimSpace(state.LastJobID); jobID != "" {
		reason += " job " + jobID
	}
	return reason
}

func parseCIVerdict(text string) ciVerdict {
	var verdict ciVerdict
	var details []string
	inDetails := false
	for _, line := range strings.Split(text, "\n") {
		trimmed := strings.TrimSpace(line)
		upper := strings.ToUpper(trimmed)
		if strings.HasPrefix(upper, "DECISION:") {
			verdict.Decision = strings.ToUpper(strings.TrimSpace(trimmed[len("DECISION:"):]))
			continue
		}
		if strings.HasPrefix(upper, "DETAILS:") {
			inDetails = true
			if rest := strings.TrimSpace(trimmed[len("DETAILS:"):]); rest != "" {
				details = append(details, rest)
			}
			continue
		}
		if inDetails {
			details = append(details, line)
		}
	}
	verdict.Details = strings.TrimSpace(strings.Join(details, "\n"))
	return verdict
}

func validateCIFixFiles(decision string, files, allowlist []string) ([]string, error) {
	var allowlisted []string
	for _, file := range files {
		clean := filepath.ToSlash(strings.TrimSpace(file))
		if clean == "" {
			continue
		}
		if strings.HasPrefix(clean, ".github/workflows/") || strings.HasPrefix(clean, ".aiw-run/") {
			return nil, fmt.Errorf("correção de CI não pode alterar %s", clean)
		}
		if decision != "FIX_TEST" {
			continue
		}
		if isTestFile(clean) {
			continue
		}
		matched := false
		for _, pattern := range allowlist {
			if config.MatchCIFixTestFile(pattern, clean) {
				matched = true
				break
			}
		}
		if !matched {
			return nil, fmt.Errorf("FIX_TEST só pode alterar testes/fixtures; arquivo rejeitado: %s", clean)
		}
		allowlisted = append(allowlisted, clean)
	}
	return allowlisted, nil
}

func appendCIFixTestAllowlistEvent(dir string, files []string, round int, check string) {
	appendEvent(dir, "ci.fix.test_allowlist", map[string]any{
		"files": files,
		"round": round,
		"check": check,
	})
}

func isTestFile(file string) bool {
	file = strings.ToLower(file)
	if strings.Contains(file, "/test/") || strings.Contains(file, "/tests/") ||
		strings.Contains(file, "/e2e/") || strings.Contains(file, "/__tests__/") ||
		strings.Contains(file, "/fixtures/") || strings.Contains(file, "testdata/") {
		return true
	}
	base := filepath.Base(file)
	return strings.Contains(base, ".test.") || strings.Contains(base, ".spec.")
}
