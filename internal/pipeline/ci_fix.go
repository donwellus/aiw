package pipeline

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/donwellus/aiw/internal/ci"
	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/netcheck"
	"github.com/donwellus/aiw/internal/telemetry"
	"github.com/donwellus/aiw/internal/worktree"
)

var (
	ErrCITransient = ci.ErrTransient
	ErrCIPermanent = ci.ErrPermanent
)

func isCITransientError(err error) bool {
	if err == nil {
		return false
	}
	return errors.Is(err, ErrCITransient) || netcheck.IsNetwork(err)
}

func (p *Pipeline) clearCIFixTransientError(run *RunState) {
	if run == nil || run.CIFix == nil {
		return
	}
	run.CIFix.LastError = ""
	run.CIFix.UpdatedAt = time.Now().UTC()
	p.save(run, p.runDir(run))
}

var prURLRe = regexp.MustCompile(`^https?://github\.com/([^/]+)/([^/]+)/pull/[0-9]+`)

type ciAudit struct {
	Kind          string
	AIRunID       string
	Provider      string
	ProviderRunID string
	ProviderJobID string
	// GHRunID/GHJobID são aliases legados/depreciados de ProviderRunID/
	// ProviderJobID mantidos apenas durante a janela de compatibilidade.
	GHRunID    string
	GHJobID    string
	CheckURL   string
	Conclusion string
	LogPath    string
	Reason     string
	UpdatedAt  time.Time
}

type ciVerdict struct {
	Decision      string
	Commit        string
	CommitPresent bool
	Details       string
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

// failedCIFixChecks retorna apenas as falhas reais acionáveis allowlisted,
// preservando todos os candidatos na ordem do status. Checks CANCELLED,
// SKIPPED, NEUTRAL e pendentes/em andamento não são falhas acionáveis.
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

// remediateCIFailures percorre todos os candidatos na ordem recebida. Um erro
// transitório de captura de log não interrompe os demais candidatos; erros
// definitivos (permanente, blocker, rede) são propagados.
func (p *Pipeline) remediateCIFailures(
	ctx context.Context, run *RunState, trace telemetry.Trace,
	wt *worktree.Worktree, checks []prCheck, budget float64, reviewRound ...int,
) (fixed bool, transient *prCheck, err error) {
	for i := range checks {
		check := checks[i]
		fixed, err := p.remediateCIFailure(ctx, run, trace, wt, check, budget, reviewRound...)
		if err == nil {
			if fixed {
				return true, nil, nil
			}
			continue
		}
		if errors.Is(err, ErrCITransient) && !netcheck.IsNetwork(err) {
			if transient == nil {
				c := check
				transient = &c
			}
			continue
		}
		return false, transient, err
	}
	return false, transient, nil
}

func (p *Pipeline) requiredCheckNames(status prStatus) []string {
	required := p.Cfg.Delivery.RequiredChecks
	if len(required) == 0 {
		for _, check := range status.StatusChecks {
			required = append(required, checkName(check))
		}
	}
	return required
}

func (p *Pipeline) cancelledRequiredChecks(status prStatus) []string {
	if !p.Cfg.Delivery.RequireCIEnabled() {
		return nil
	}
	var names []string
	seen := map[string]bool{}
	for _, name := range p.requiredCheckNames(status) {
		if seen[name] {
			continue
		}
		for _, check := range status.StatusChecks {
			if checkName(check) != name {
				continue
			}
			if checkCancelled(check) {
				seen[name] = true
				names = append(names, name)
				break
			}
		}
	}
	return names
}

func (p *Pipeline) requiredChecksInProgress(status prStatus) bool {
	if !p.Cfg.Delivery.RequireCIEnabled() {
		return false
	}
	for _, name := range p.requiredCheckNames(status) {
		found := false
		for _, check := range status.StatusChecks {
			if checkName(check) != name {
				continue
			}
			found = true
			if checkInProgress(check) {
				return true
			}
		}
		if !found {
			return true
		}
	}
	return false
}

// pauseCancelledCIFix aciona o humano quando restam apenas checks CANCELLED
// relevantes no conjunto obrigatório, sem falhas reais nem pendências.
func (p *Pipeline) pauseCancelledCIFix(run *RunState, status prStatus) error {
	if !p.Cfg.Delivery.RequireCIEnabled() {
		return nil
	}
	names := p.cancelledRequiredChecks(status)
	if len(names) == 0 {
		return nil
	}
	if len(p.failedCIFixChecks(status)) > 0 {
		return nil
	}
	if _, failed := p.requiredCheckFailed(status); failed {
		return nil
	}
	if p.requiredChecksInProgress(status) {
		return nil
	}
	label := strings.Join(names, ", ")
	reason := fmt.Sprintf("checks de CI cancelled: %s. Resolva/rerode o check no provedor (ex.: GitHub Actions) e retome o fluxo do AIW.", label)
	return p.pauseCIFixKind(run, label, "cancelled", reason, "")
}

func (p *Pipeline) remediateCIFailure(ctx context.Context, run *RunState, trace telemetry.Trace, wt *worktree.Worktree, check prCheck, budget float64, reviewRound ...int) (bool, error) {
	state := p.ciFixState(run)
	maxRounds := p.Cfg.Delivery.MaxCIFixRounds
	if maxRounds <= 0 {
		maxRounds = 3
	}
	checkLabel := checkName(check)
	if state.Rounds >= maxRounds {
		reason := fmt.Sprintf("check %s excedeu %d rodada(s) de correção automática", checkLabel, maxRounds)
		logResult, _ := p.captureCIFailureLog(ctx, run, check)
		return false, p.pauseCIFix(run, checkLabel, reason, logResult.Log, reviewRound...)
	}

	logResult, err := p.captureCIFailureLog(ctx, run, check)
	if err != nil {
		if netErr := netcheck.WrapNetwork("ci.log", err); netErr != nil {
			return false, fmt.Errorf("%w: %w", ErrCITransient, netErr)
		}
		if errors.Is(err, ci.ErrTransient) {
			return false, fmt.Errorf("%w: %w", ErrCITransient, err)
		}
		return false, p.pauseCIFixKind(run, checkLabel, "permanent",
			"não foi possível obter o log do CI (permanente): "+err.Error(), "", reviewRound...)
	}
	next := state.Rounds + 1
	round, err := p.beginDeliveryRound(ctx, run, wt, keepState(&run.CIFix),
		fmt.Sprintf("ci-failure-round-%d.log", next), fmt.Sprintf("ci-fix-round-%d.md", next), "test.log")
	if err != nil {
		return false, err
	}
	fixed, err := p.runCIFixRound(ctx, run, trace, wt, check, logResult.Log, budget, reviewRound...)
	return fixed, round.settle(ctx, err)
}

func (p *Pipeline) runCIFixRound(ctx context.Context, run *RunState, trace telemetry.Trace, wt *worktree.Worktree, check prCheck, logText string, budget float64, reviewRound ...int) (bool, error) {
	state := p.ciFixState(run)
	checkLabel := checkName(check)
	state.Rounds++
	state.LastCheck = checkLabel
	state.LastError = ""
	state.UpdatedAt = time.Now().UTC()
	p.save(run, p.runDir(run))

	logName := fmt.Sprintf("ci-failure-round-%d.log", state.Rounds)
	p.writeWork(run, logName, logText)
	fixName := fmt.Sprintf("ci-fix-round-%d.md", state.Rounds)
	fixPath := p.workArtifact(run, fixName)

	// O feedback humano de aiw_ci_decision fica em feedback/delivery.md e chega
	// ao prompt via HumanFeedback, pois a remediação de CI roda no estágio deliver.
	data := p.promptData(run)
	data.CICheck = checkLabel
	data.CIFailure = truncateForPrompt(logText, 60000)
	data.CIFailurePath = p.workArtifact(run, logName)
	data.CIFixPath = fixPath
	data.CIFixRound = state.Rounds
	prompt, err := p.renderPrompt(run, "ci-correct", data)
	if err != nil {
		return false, err
	}
	engineName, model := p.engineFor(run, "correct")
	res, err := p.callEngineNamed(ctx, run, trace, "deliver", "ci-correct", engineName, model, prompt, budget)
	if errors.Is(err, ErrPauseRequested) {
		return false, err
	}
	if err != nil {
		state.LastError = err.Error()
		state.UpdatedAt = time.Now().UTC()
		p.save(run, p.runDir(run))
		return false, p.pauseCIFix(run, checkLabel, "agente de qualidade falhou: "+err.Error(), logText, reviewRound...)
	}
	if _, statErr := os.Stat(fixPath); statErr != nil {
		if !errors.Is(statErr, os.ErrNotExist) {
			return false, statErr
		}
		if strings.TrimSpace(res.Output) == "" {
			return false, p.pauseCIFix(run, checkLabel, "agente de qualidade não gerou resposta", logText, reviewRound...)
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
		firstText := p.readWork(run, fixName)
		subject, failure := ciCommitSubject(verdict)
		if !failure.ok() {
			appendEvent(p.runDir(run), "ci.fix.commit_invalid", map[string]any{
				"round":   state.Rounds,
				"attempt": 1,
				"check":   checkLabel,
				"reason":  failure.Reason,
				"detail":  failure.Detail,
				"blocked": false,
			})
			finalVerdict, retrySubject, retryFailure, retryErr := p.retryCIFixCommit(
				ctx, run, trace, state.Rounds, checkLabel, engineName, model, prompt, fixName, firstText, verdict, failure, budget,
			)
			if errors.Is(retryErr, ErrPauseRequested) {
				return false, retryErr
			}
			if retryErr != nil {
				state.LastError = retryErr.Error()
				state.UpdatedAt = time.Now().UTC()
				p.save(run, p.runDir(run))
				return false, p.pauseCIFix(run, checkLabel, "nova tentativa do agente de qualidade falhou: "+retryErr.Error(), logText, reviewRound...)
			}
			state.LastDecision = finalVerdict.Decision
			state.UpdatedAt = time.Now().UTC()
			p.save(run, p.runDir(run))
			if !retryFailure.ok() {
				appendEvent(p.runDir(run), "ci.fix.commit_invalid", map[string]any{
					"round":   state.Rounds,
					"attempt": 2,
					"check":   checkLabel,
					"reason":  retryFailure.Reason,
					"detail":  retryFailure.Detail,
					"blocked": true,
				})
				return false, p.pauseCIFix(run, checkLabel,
					"COMMIT: ausente/inválido ("+retryFailure.Reason+"): "+retryFailure.Detail, logText, reviewRound...)
			}
			verdict = finalVerdict
			subject = retrySubject
		}
		files, err := wt.WorkingFiles(ctx)
		if err != nil {
			return false, err
		}
		if len(files) == 0 {
			return false, p.pauseCIFix(run, checkLabel, "agente decidiu "+verdict.Decision+" mas não alterou arquivos", logText, reviewRound...)
		}
		allowlisted, err := validateCIFixFiles(verdict.Decision, files, p.Cfg.Delivery.CIFixTestFiles)
		if err != nil {
			return false, p.pauseCIFix(run, checkLabel, err.Error(), logText, reviewRound...)
		}
		if verdict.Decision == "FIX_TEST" && len(allowlisted) > 0 {
			appendCIFixTestAllowlistEvent(p.runDir(run), allowlisted, state.Rounds, checkLabel)
		}
		ok, localLog, err := p.runTests(ctx, run, trace)
		if err != nil {
			return false, err
		}
		if !ok {
			return false, p.pauseCIFix(run, checkLabel, "testes locais falharam após a correção:\n"+truncateForPrompt(localLog, 12000), logText, reviewRound...)
		}
		if _, err := p.snapshotDiff(run); err != nil {
			return false, err
		}
		if err := p.stopRequested(ctx, p.runDir(run)); err != nil {
			return false, err
		}
		committed, err := wt.Commit(ctx, subject)
		if err != nil {
			return false, err
		}
		if !committed {
			return false, p.pauseCIFix(run, checkLabel, "agente não produziu alteração para commit", logText, reviewRound...)
		}
		if worktree.NormalizeRemote(wt.Remote) == "" {
			return false, p.pauseCIFix(run, checkLabel, "codebase local sem remote; correção de CI exige remote", logText, reviewRound...)
		}
		if err := p.checkPushPins(ctx, run, wt, ""); err != nil {
			return false, p.pauseCIFix(run, checkLabel, "push da correção de CI bloqueado: "+err.Error(), logText, reviewRound...)
		}
		if err := p.stopRequested(ctx, p.runDir(run)); err != nil {
			return false, err
		}
		if err := wt.Push(ctx); err != nil {
			return false, p.pauseCIFix(run, checkLabel, "push da correção de CI falhou: "+err.Error(), logText, reviewRound...)
		}
		head, _ := wt.RevParse(ctx, "HEAD")
		state.LastHead = strings.TrimSpace(head)
		state.LastHeadSource = "pushed"
		state.BlockersPath = ""
		state.UpdatedAt = time.Now().UTC()
		p.save(run, p.runDir(run))
		p.mirror(run)
		appendEvent(p.runDir(run), "ci.fix.pushed", map[string]any{"round": state.Rounds, "check": checkLabel, "head": state.LastHead})
		p.emitCIAudit(run, "ci.head.pushed", map[string]any{"head": state.LastHead, "provider": "github"})
		return true, nil
	case "RETRY_CI":
		sha := strings.TrimSpace(state.LastHead)
		action, err := p.checkProvider().Rerun(ctx, run, check, sha)
		if err != nil {
			return false, p.pauseCIFix(run, checkLabel, "não foi possível reexecutar o CI: "+err.Error(), logText, reviewRound...)
		}
		if action.Kind == "skip" {
			return false, p.pauseCIFix(run, checkLabel, "CI já reexecutado para o SHA atual; aguardando nova execução", logText, reviewRound...)
		}
		state.LastError = ""
		state.UpdatedAt = time.Now().UTC()
		p.save(run, p.runDir(run))
		appendEvent(p.runDir(run), "ci.fix.retry", map[string]any{"round": state.Rounds, "check": checkLabel})
		return true, nil
	case "NEEDS_CLARIFICATION":
		return false, p.pauseCIFix(run, checkLabel, "agente de qualidade precisa de decisão humana:\n"+verdict.Details, logText, reviewRound...)
	default:
		return false, p.pauseCIFix(run, checkLabel, "decisão de CI desconhecida: "+verdict.Decision, logText, reviewRound...)
	}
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

func RepositoryFromPRURL(prURL string) string {
	owner, repo := parsePRRepo(prURL)
	if owner == "" || repo == "" {
		return ""
	}
	return owner + "/" + repo
}

func SanitizeCheckName(name string) string {
	name = strings.ToLower(strings.TrimSpace(name))
	var builder strings.Builder
	lastDash := false
	for _, r := range name {
		valid := (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '.' || r == '_' || r == '-'
		if valid {
			builder.WriteRune(r)
			lastDash = r == '-'
			continue
		}
		if !lastDash {
			builder.WriteByte('-')
			lastDash = true
		}
	}
	out := strings.Trim(builder.String(), "-")
	if out == "" {
		return "check"
	}
	return out
}

func checkConclusion(check prCheck) string {
	if check.TypeName == "StatusContext" {
		return strings.TrimSpace(check.State)
	}
	return strings.TrimSpace(check.Conclusion)
}

func (p *Pipeline) ciLogFileName(run *RunState, label string) string {
	base := "ci-failure-" + SanitizeCheckName(label)
	name := base + ".log"
	state := p.ciFixState(run)
	if len(state.CILogs) == 0 {
		return name
	}
	used := map[string]bool{}
	for key, entry := range state.CILogs {
		if key == label {
			continue
		}
		used[filepath.Base(entry.Path)] = true
	}
	if !used[name] {
		return name
	}
	for i := 2; ; i++ {
		candidate := fmt.Sprintf("%s-%d.log", base, i)
		if !used[candidate] {
			return candidate
		}
	}
}

func buildCILogRequest(run *RunState, check prCheck) ci.LogRequest {
	req := ci.LogRequest{
		Provider:   "github",
		Workdir:    run.Worktree,
		CheckName:  checkName(check),
		CheckURL:   ciCheckURL(check),
		Conclusion: checkConclusion(check),
	}
	if owner, repo := parsePRRepo(run.PRURL); owner != "" && repo != "" {
		req.Repository = owner + "/" + repo
	}
	if run.CIFix != nil {
		req.RunID = strings.TrimSpace(run.CIFix.LastRunID)
		req.JobID = strings.TrimSpace(run.CIFix.LastJobID)
	}
	if req.Repository == "" {
		if ref, err := ci.ParseRunRef(req.CheckURL); err == nil && ref.Owner != "" && ref.Repo != "" {
			req.Repository = ref.Owner + "/" + ref.Repo
		}
	}
	return req
}

func (p *Pipeline) captureCIFailureLog(ctx context.Context, run *RunState, check prCheck) (ci.LogResult, error) {
	req := buildCILogRequest(run, check)
	label := checkName(check)
	state := p.ciFixState(run)
	if state.CILogs == nil {
		state.CILogs = map[string]CILogState{}
	}

	res, err := p.ciProvider().FetchFailureLog(ctx, req)
	if err != nil {
		entry := state.CILogs[label]
		entry.Check = label
		entry.Provider = firstNonEmpty(entry.Provider, res.Metadata.Provider, req.Provider, "github")
		entry.ProviderRunID = firstNonEmpty(entry.ProviderRunID, res.Metadata.ProviderRunID, req.RunID)
		entry.ProviderJobID = firstNonEmpty(entry.ProviderJobID, res.Metadata.ProviderJobID, req.JobID)
		entry.URL = firstNonEmpty(entry.URL, res.Metadata.URL, req.CheckURL)
		entry.Conclusion = firstNonEmpty(entry.Conclusion, res.Metadata.Conclusion, req.Conclusion)
		entry.LastError = err.Error()
		state.CILogs[label] = entry
		p.updateCILogHints(state, req, entry)
		p.save(run, p.runDir(run))
		return res, err
	}

	name := p.ciLogFileName(run, label)
	content := res.Log
	if content != "" && !strings.HasSuffix(content, "\n") {
		content += "\n"
	}
	p.writeWork(run, name, content)

	entry := CILogState{
		Check:         label,
		Provider:      firstNonEmpty(res.Metadata.Provider, req.Provider, "github"),
		ProviderRunID: firstNonEmpty(res.Metadata.ProviderRunID, req.RunID),
		ProviderJobID: firstNonEmpty(res.Metadata.ProviderJobID, req.JobID),
		URL:           firstNonEmpty(res.Metadata.URL, req.CheckURL),
		Conclusion:    firstNonEmpty(res.Metadata.Conclusion, req.Conclusion),
		Path:          filepath.Join(p.runDir(run), name),
		Truncated:     res.Truncated,
		OriginalBytes: res.OriginalBytes,
		CapturedAt:    res.Metadata.CapturedAt,
	}
	if entry.CapturedAt.IsZero() {
		entry.CapturedAt = time.Now().UTC()
	}
	state.CILogs[label] = entry
	p.updateCILogHints(state, req, entry)
	p.save(run, p.runDir(run))
	return res, nil
}

func (p *Pipeline) updateCILogHints(state *CIFixState, req ci.LogRequest, entry CILogState) {
	state.LastCheck = entry.Check
	state.LastRunID = firstNonEmpty(entry.ProviderRunID, req.RunID)
	state.LastJobID = firstNonEmpty(entry.ProviderJobID, req.JobID)
	state.LastError = entry.LastError
	state.UpdatedAt = time.Now().UTC()
}

func findStatusCheck(status prStatus, name string) (prCheck, bool) {
	for _, check := range status.StatusChecks {
		if checkName(check) == name {
			return check, true
		}
	}
	return prCheck{}, false
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

func (p *Pipeline) pauseCIFixKind(run *RunState, check, kind, reason, logText string, reviewRound ...int) error {
	state := p.ciFixState(run)
	logState := state.CILogs[check]
	audit := ciAudit{
		Kind:          kind,
		AIRunID:       run.ID,
		Provider:      firstNonEmpty(logState.Provider, "github"),
		ProviderRunID: firstNonEmpty(logState.ProviderRunID, state.LastRunID),
		ProviderJobID: firstNonEmpty(logState.ProviderJobID, state.LastJobID),
		CheckURL:      firstNonEmpty(logState.URL),
		Conclusion:    firstNonEmpty(logState.Conclusion),
		LogPath:       firstNonEmpty(logState.Path),
		Reason:        reason,
		UpdatedAt:     time.Now().UTC(),
	}
	audit.GHRunID = audit.ProviderRunID
	audit.GHJobID = audit.ProviderJobID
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
	fmt.Fprintf(&builder, "Provider: %s\n", audit.Provider)
	if audit.ProviderRunID != "" {
		fmt.Fprintf(&builder, "Run: %s\n", audit.ProviderRunID)
	}
	if audit.ProviderJobID != "" {
		fmt.Fprintf(&builder, "Job: %s\n", audit.ProviderJobID)
	}
	if audit.CheckURL != "" {
		fmt.Fprintf(&builder, "Check URL: %s\n", audit.CheckURL)
	}
	if audit.Conclusion != "" {
		fmt.Fprintf(&builder, "Conclusão: %s\n", audit.Conclusion)
	}
	if audit.LogPath != "" {
		fmt.Fprintf(&builder, "Arquivo do log: %s\n", audit.LogPath)
	}
	builder.WriteString("\n")
	if strings.TrimSpace(logText) != "" {
		builder.WriteString("## Log do CI\n\n")
		builder.WriteString("```\n")
		builder.WriteString(truncateForPrompt(logText, 20000))
		builder.WriteString("\n```\n")
	}
	p.writeWork(run, "ci-blockers.md", builder.String())
	state.BlockersPath = p.workArtifact(run, "ci-blockers.md")
	state.LastError = reason
	state.UpdatedAt = audit.UpdatedAt
	if run.Delivery != nil {
		tr := DeliveryTransition{
			Status:          DeliveryStatusNeedsDecision,
			Reason:          ciNeedsDecisionReason(check, kind, reason),
			DecisionBlocker: DecisionBlockerCI,
		}
		// A partir de remediating, o round corrente é o da correção de CI;
		// needs_decision deve voltar ao round da revisão (spec §2).
		if len(reviewRound) > 0 {
			tr.Round = reviewRound[0]
			tr.RoundExplicit = true
		}
		p.transitionDeliveryState(run, tr)
	}
	p.save(run, p.runDir(run))
	p.mirror(run)
	meta := map[string]any{
		"check":      check,
		"reason":     reason,
		"kind":       audit.Kind,
		"aiw_run_id": audit.AIRunID,
		"provider":   audit.Provider,
	}
	if audit.ProviderRunID != "" {
		meta["provider_run_id"] = audit.ProviderRunID
		meta["gh_run_id"] = audit.ProviderRunID
	}
	if audit.ProviderJobID != "" {
		meta["provider_job_id"] = audit.ProviderJobID
		meta["gh_job_id"] = audit.ProviderJobID
	}
	if audit.CheckURL != "" {
		meta["check_url"] = audit.CheckURL
	}
	if audit.Conclusion != "" {
		meta["conclusion"] = audit.Conclusion
	}
	if audit.LogPath != "" {
		meta["log_path"] = audit.LogPath
	}
	appendEvent(p.runDir(run), "ci.fix.blocked", meta)
	return fmt.Errorf("%w: %s", ErrDeliveryPending, reason)
}

func (p *Pipeline) pauseCIFix(run *RunState, check, reason, logText string, reviewRound ...int) error {
	return p.pauseCIFixKind(run, check, "blocked", reason, logText, reviewRound...)
}

// ciNeedsDecisionReason produz o motivo curto observável do estado
// needs_decision para bloqueios de CI.
func ciNeedsDecisionReason(check, kind, reason string) string {
	summary := strings.TrimSpace(reason)
	switch kind {
	case "timeout":
		summary = "timeout aguardando CI"
	case "permanent":
		summary = "log de CI indisponível permanentemente"
	case "blocked":
		if summary == "" {
			summary = "correção automática bloqueada"
		}
	}
	if summary == "" {
		summary = "sem correção automática"
	}
	summary = strings.Join(strings.Fields(summary), " ")
	return truncateReason(fmt.Sprintf("check %s: %s", check, summary), 120)
}

func rerunCIFailure(ctx context.Context, run *RunState, check prCheck) error {
	ref, err := ci.ParseRunRef(ciCheckURL(check))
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

func ciCommitSubject(verdict ciVerdict) (string, commitSubjectFailure) {
	if !verdict.CommitPresent {
		return "", commitSubjectFailure{Reason: "missing", Detail: "COMMIT: ausente"}
	}
	return normalizeCommitSubject(verdict.Commit)
}

// retryCIFixCommit faz a única nova chamada ao corretor de CI na mesma rodada,
// sem incrementar Rounds, e exige que a decisão permaneça a mesma.
func (p *Pipeline) retryCIFixCommit(
	ctx context.Context,
	run *RunState,
	trace telemetry.Trace,
	round int,
	checkLabel, engineName, model, prompt, fixName, firstText string,
	first ciVerdict,
	failure commitSubjectFailure,
	budget float64,
) (ciVerdict, string, commitSubjectFailure, error) {
	retryPrompt := prompt + commitSubjectRetryInstruction(failure)
	res, err := p.callEngineNamed(ctx, run, trace, "deliver", "ci-correct", engineName, model, retryPrompt, budget)
	if err != nil {
		return first, "", failure, err
	}
	combined := firstText + "\n" + p.readWork(run, fixName) + "\n" + res.Output
	verdict := parseCIVerdict(combined)
	if verdict.Decision != first.Decision {
		return verdict, "", commitSubjectFailure{
			Reason: "decision_changed",
			Detail: fmt.Sprintf("decisão mudou de %s para %s", first.Decision, verdict.Decision),
		}, nil
	}
	subject, subjectFailure := ciCommitSubject(verdict)
	return verdict, subject, subjectFailure, nil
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
		if strings.HasPrefix(upper, "COMMIT:") {
			verdict.Commit = strings.TrimSpace(trimmed[len("COMMIT:"):])
			verdict.CommitPresent = true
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
