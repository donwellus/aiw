package diagnose

import (
	"fmt"
	"strings"

	"github.com/donwellus/aiw/internal/ci"
	"github.com/donwellus/aiw/internal/pipeline"
)

func buildSummary(run *pipeline.RunState, events []Event, opts Options) Summary {
	source := strings.TrimSpace(run.Task.Source)
	if source == "" {
		source = strings.TrimSpace(run.Source)
	}
	summary := Summary{
		RunID: run.ID,
		Task: TaskSummary{
			ID:     run.Task.ExternalID,
			Title:  run.Task.Title,
			Source: source,
		},
		Status: run.Status,
		Stage:  run.Stage,
		Gates:  buildGates(run),
		PRURL:  run.PRURL,
		Usage: UsageSummary{
			CostUSD:                  run.Usage.CostUSD,
			InputTokens:              run.Usage.InputTokens,
			OutputTokens:             run.Usage.OutputTokens,
			CacheCreationInputTokens: run.Usage.CacheCreationInputTokens,
			CacheReadInputTokens:     run.Usage.CacheReadInputTokens,
			ReasoningTokens:          run.Usage.ReasoningTokens,
		},
		StageFilter: opts.Stage,
	}
	if run.Delivery != nil {
		summary.Delivery = &DeliverySummary{
			Provider:   run.Delivery.Provider,
			Kind:       run.Delivery.Kind,
			Status:     pipeline.NormalizeDeliveryStatus(run),
			URL:        run.Delivery.URL,
			ExternalID: run.Delivery.ExternalID,
		}
		if strings.TrimSpace(summary.PRURL) == "" {
			summary.PRURL = run.Delivery.URL
		}
	}
	for _, event := range events {
		switch eventName(event) {
		case "engine.call":
			summary.Usage.PromptBytes += intValue(event["prompt_bytes"])
			summary.Usage.PromptTokensEstimate += intValue(event["prompt_tokens_estimate"])
		case "prompt.selected":
			summary.Usage.InlineDiffBytes += intValue(event["inline_diff_bytes"])
			summary.Usage.InlineTestLogBytes += intValue(event["inline_test_log_bytes"])
			summary.Usage.InlineCILogBytes += intValue(event["inline_ci_log_bytes"])
			summary.Usage.InlineFeedbackBytes += intValue(event["inline_feedback_bytes"])
		}
	}
	summary.Error = sanitizeText(primaryError(run, opts.Stage), 4096)
	summary.NextStep = nextStep(run, events)
	return summary
}

func buildGates(run *pipeline.RunState) map[string]string {
	gates := map[string]string{
		"intake": gateValue(run, "intake"),
		"spec":   gateValue(run, "spec"),
		"plan":   gateValue(run, "plan"),
	}
	if run.Gates["size"] != "" {
		gates["size"] = run.Gates["size"]
	}
	return gates
}

func gateValue(run *pipeline.RunState, name string) string {
	if run.Gates == nil {
		return ""
	}
	return run.Gates[name]
}

func primaryError(run *pipeline.RunState, stageFilter string) string {
	if strings.TrimSpace(run.Error) != "" {
		return run.Error
	}
	if stageFilter != "" {
		if st := findStage(run, stageFilter); st != nil && strings.TrimSpace(st.Error) != "" {
			return st.Error
		}
	}
	if st := findStage(run, run.Stage); st != nil && strings.TrimSpace(st.Error) != "" {
		return st.Error
	}
	for _, stage := range run.Stages {
		if strings.TrimSpace(stage.Error) != "" {
			return stage.Error
		}
	}
	if run.CIFix != nil && strings.TrimSpace(run.CIFix.LastError) != "" {
		return run.CIFix.LastError
	}
	return ""
}

func findStage(run *pipeline.RunState, name string) *pipeline.StageState {
	for i := range run.Stages {
		if run.Stages[i].Name == name {
			return &run.Stages[i]
		}
	}
	return nil
}

func nextStep(run *pipeline.RunState, events []Event) NextStep {
	if run.Status == "needs_input" {
		return NextStep{
			Action: "resume",
			Reason: fmt.Sprintf("responda/edite questions.md e retome com aiw resume %s", run.ID),
		}
	}
	if run.Status != "succeeded" && ciBlocked(run, events) {
		return NextStep{
			Action: "ci_decision",
			Reason: "revise ci-blockers.md/CI e decida com aiw_ci_decision",
		}
	}
	if run.Status != "succeeded" && gateEscalated(run, events) {
		return NextStep{
			Action: "refine",
			Reason: "revise o artefato/revisão do gate e refine com aiw refine " + run.ID,
		}
	}
	if deliveryMergePending(run) {
		return NextStep{
			Action: "merge",
			Reason: fmt.Sprintf("revise e mergeie o PR com aiw merge %s", run.ID),
		}
	}
	if run.Status == "failed" {
		return NextStep{
			Action: "resume",
			Reason: fmt.Sprintf("corrija a causa e retome com aiw resume %s", run.ID),
		}
	}
	reason := fmt.Sprintf("status %q sem ação automática sugerida", statusValue(run.Status))
	if run.Status == "succeeded" {
		reason = "run concluída; nenhuma ação automática sugerida"
	}
	return NextStep{Action: "", Reason: reason}
}

func statusValue(status string) string {
	if strings.TrimSpace(status) == "" {
		return "-"
	}
	return status
}

func ciBlocked(run *pipeline.RunState, events []Event) bool {
	if run.CIFix != nil {
		if strings.TrimSpace(run.CIFix.LastError) != "" {
			return true
		}
		for _, entry := range run.CIFix.CILogs {
			conclusion := strings.ToLower(strings.TrimSpace(entry.Conclusion))
			switch conclusion {
			case "", "success", "neutral", "skipped":
			default:
				return true
			}
		}
	}
	for _, event := range events {
		name := eventName(event)
		switch name {
		case "ci.fix.blocked":
			return true
		case "ci.fix.decision":
			decision := strings.ToUpper(strings.TrimSpace(stringValue(event["decision"])))
			if decision != "" && decision != "FIX_CODE" && decision != "FIX_TEST" && decision != "RETRY_CI" {
				return true
			}
		}
	}
	return false
}

func gateEscalated(run *pipeline.RunState, events []Event) bool {
	if gateValue(run, "spec") == "escalated" || gateValue(run, "plan") == "escalated" {
		return true
	}
	for _, event := range events {
		if eventName(event) != "gate.escalated" {
			continue
		}
		gate := firstString(event["gate"], event["gateName"])
		if gate == "spec" || gate == "plan" {
			return true
		}
	}
	return false
}

func deliveryMergePending(run *pipeline.RunState) bool {
	if run == nil || run.Delivery == nil {
		return false
	}
	status := pipeline.NormalizeDeliveryStatus(run)
	if status != pipeline.DeliveryStatusAwaitingReview &&
		status != pipeline.DeliveryStatusManualReview {
		return false
	}
	if run.PRMerged || !run.MergedAt.IsZero() || !run.Delivery.MergedAt.IsZero() {
		return false
	}
	return true
}

func buildStages(run *pipeline.RunState, events []Event, opts Options) []StageDiagnostic {
	out := make([]StageDiagnostic, 0, len(run.Stages))
	for _, stage := range run.Stages {
		if opts.Stage != "" && stage.Name != opts.Stage {
			continue
		}
		diag := StageDiagnostic{
			Name:    stage.Name,
			Status:  stage.Status,
			Engine:  stage.Engine,
			Model:   stage.Model,
			CostUSD: stage.CostUSD,
			Error:   sanitizeText(stage.Error, 4096),
		}
		if !stage.StartedAt.IsZero() && !stage.EndedAt.IsZero() && !stage.EndedAt.Before(stage.StartedAt) {
			diag.DurationMS = stage.EndedAt.Sub(stage.StartedAt).Milliseconds()
		}
		var lastEngine, lastModel string
		for _, event := range events {
			if eventName(event) != "engine.call" {
				continue
			}
			if stringValue(event["stage"]) != stage.Name {
				continue
			}
			diag.InputTokens += intValue(event["input_tokens"])
			diag.OutputTokens += intValue(event["output_tokens"])
			diag.CacheCreationInputTokens += intValue(event["cache_creation_input_tokens"])
			diag.CacheReadInputTokens += intValue(event["cache_read_input_tokens"])
			diag.ReasoningTokens += intValue(event["reasoning_tokens"])
			diag.PromptBytes += intValue(event["prompt_bytes"])
			diag.PromptTokensEstimate += intValue(event["prompt_tokens_estimate"])
			if engineName := strings.TrimSpace(stringValue(event["engine"])); engineName != "" {
				lastEngine = engineName
			}
			if model := strings.TrimSpace(stringValue(event["model"])); model != "" {
				lastModel = model
			}
		}
		if diag.Engine == "" {
			diag.Engine = lastEngine
		}
		if diag.Model == "" {
			diag.Model = lastModel
		}
		out = append(out, diag)
	}
	return out
}

func sanitizeText(text string, limit int) string {
	if text == "" {
		return ""
	}
	text = ci.RedactSecrets(text)
	out, _, _ := ci.TruncateLog(text, limit)
	return out
}
