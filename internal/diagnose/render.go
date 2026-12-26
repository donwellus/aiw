package diagnose

import (
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strings"
)

func RenderJSON(w io.Writer, report *Report) error {
	data, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	_, err = w.Write(data)
	return err
}

func RenderText(w io.Writer, report *Report) error {
	if report == nil {
		return nil
	}
	var b strings.Builder
	renderSummaryText(&b, report.Summary)
	b.WriteString("\n== Stages ==\n")
	if len(report.Stages) == 0 {
		b.WriteString("(nenhum estágio)\n")
	} else {
		for _, stage := range report.Stages {
			duration := "-"
			if stage.DurationMS > 0 {
				duration = fmt.Sprintf("%dms", stage.DurationMS)
			}
			usage := fmt.Sprintf("tokens=%d/%d", stage.InputTokens, stage.OutputTokens)
			if stage.CacheReadInputTokens != 0 || stage.CacheCreationInputTokens != 0 || stage.ReasoningTokens != 0 {
				usage += fmt.Sprintf(" cache=%d/%d reasoning=%d", stage.CacheReadInputTokens, stage.CacheCreationInputTokens, stage.ReasoningTokens)
			}
			if stage.PromptBytes != 0 {
				usage += fmt.Sprintf(" prompt_bytes=%d", stage.PromptBytes)
			}
			fmt.Fprintf(&b, "- %s: status=%s duração=%s engine=%s model=%s %s custo=US$ %.4f erro=%s\n",
				stage.Name,
				orDash(stage.Status),
				duration,
				orDash(stage.Engine),
				orDash(stage.Model),
				usage,
				stage.CostUSD,
				orDash(stage.Error),
			)
		}
	}

	b.WriteString("\n== Eventos relevantes ==\n")
	if len(report.Events) == 0 {
		b.WriteString("(nenhum evento relevante)\n")
	} else {
		for _, event := range report.Events {
			b.WriteString(formatEventLine(event))
			b.WriteByte('\n')
		}
	}

	b.WriteString("\n== Artefatos-chave ==\n")
	if len(report.Artifacts) == 0 {
		b.WriteString("(nenhum artefato-chave encontrado)\n")
	} else {
		for _, artifact := range report.Artifacts {
			fmt.Fprintf(&b, "- %s (%s)\n", artifact.Name, artifact.Path)
			lines := make([]string, 0, len(artifact.Preview)+len(artifact.Blocking))
			lines = append(lines, artifact.Preview...)
			lines = append(lines, artifact.Blocking...)
			if len(lines) == 0 {
				b.WriteString("    (sem prévia)\n")
				continue
			}
			for _, line := range lines {
				fmt.Fprintf(&b, "    %s\n", line)
			}
		}
	}

	b.WriteString("\n== CI ==\n")
	if len(report.CI) == 0 {
		b.WriteString("(nenhum dado de CI)\n")
	} else {
		for _, entry := range report.CI {
			fmt.Fprintf(&b, "- check: %s\n", orDash(entry.Check))
			fmt.Fprintf(&b, "  conclusão: %s\n", orDash(entry.Conclusion))
			fmt.Fprintf(&b, "  provider: %s run: %s job: %s\n", orDash(entry.Provider), orDash(entry.ProviderRunID), orDash(entry.ProviderJobID))
			fmt.Fprintf(&b, "  url: %s\n", orDash(entry.URL))
			availability := "ausente"
			if entry.LogAvailable {
				availability = "disponível"
			}
			fmt.Fprintf(&b, "  log: %s (%s)\n", orDash(entry.LogPath), availability)
			if strings.TrimSpace(entry.LastError) != "" {
				fmt.Fprintf(&b, "  last_error: %s\n", oneLine(entry.LastError))
			}
			if strings.TrimSpace(entry.CapturedAt) != "" {
				fmt.Fprintf(&b, "  captured_at: %s\n", entry.CapturedAt)
			}
		}
	}

	if report.EngineDetails != nil {
		b.WriteString("\n== Engine details ==\n")
		if len(*report.EngineDetails) == 0 {
			b.WriteString("(nenhum detalhe de engine)\n")
		} else {
			for _, detail := range *report.EngineDetails {
				if detail.Available {
					fmt.Fprintf(&b, "[%s] disponível via %s\n", detail.Engine, orDash(detail.Source))
				} else {
					reason := strings.Join(detail.Warnings, "; ")
					if strings.TrimSpace(reason) == "" {
						reason = "sem detalhes"
					}
					fmt.Fprintf(&b, "[%s] indisponível: %s\n", detail.Engine, reason)
				}
				for _, warning := range detail.Warnings {
					fmt.Fprintf(&b, "  aviso: %s\n", oneLine(warning))
				}
				for _, item := range detail.Items {
					fmt.Fprintf(&b, "  - %s/%s [%s/%s] session=%s exit_code=%d\n",
						orDash(item.Stage),
						orDash(item.Step),
						orDash(item.Source),
						orDash(item.Kind),
						orDash(item.SessionID),
						item.ExitCode,
					)
					if strings.TrimSpace(item.Summary) != "" {
						fmt.Fprintf(&b, "    summary: %s\n", oneLine(item.Summary))
					}
					if strings.TrimSpace(item.Excerpt) != "" {
						fmt.Fprintf(&b, "    excerpt: %s\n", oneLine(item.Excerpt))
					}
					if len(item.ArtifactPaths) > 0 {
						fmt.Fprintf(&b, "    artifacts: %s\n", strings.Join(item.ArtifactPaths, ", "))
					}
				}
			}
		}
	}

	if report.Raw != nil {
		b.WriteString("\n== Raw ==\n")
		if len(*report.Raw) == 0 {
			b.WriteString("(nenhum dado bruto disponível)\n")
		} else {
			for _, record := range *report.Raw {
				fmt.Fprintf(&b, "- %s/%s engine=%s exit_code=%d\n",
					orDash(record.Stage), orDash(record.Step), orDash(record.Engine), record.ExitCode)
				fmt.Fprintf(&b, "  command: %s\n", oneLine(record.Command))
				fmt.Fprintf(&b, "  stderr: %s\n", oneLine(record.Stderr))
				rawLine := record.Raw
				if record.RawTruncated {
					rawLine = fmt.Sprintf("%s (truncado, original=%d bytes)", rawLine, record.RawOriginalBytes)
				}
				fmt.Fprintf(&b, "  raw: %s\n", rawLine)
				if len(record.ArtifactPaths) > 0 {
					fmt.Fprintf(&b, "  artifacts: %s\n", strings.Join(record.ArtifactPaths, ", "))
				}
			}
		}
	}

	b.WriteString("\n== Avisos ==\n")
	if len(report.Warnings) == 0 {
		b.WriteString("(nenhum aviso)\n")
	} else {
		for _, warning := range report.Warnings {
			fmt.Fprintf(&b, "- %s\n", oneLine(warning))
		}
	}
	_, err := io.WriteString(w, b.String())
	return err
}

func renderSummaryText(b *strings.Builder, summary Summary) {
	b.WriteString("== Resumo ==\n")
	fmt.Fprintf(b, "task: %s (%s)\n", orDash(summary.Task.Title), orDash(summary.Task.ID))
	fmt.Fprintf(b, "run: %s\n", orDash(summary.RunID))
	fmt.Fprintf(b, "status: %s\n", orDash(summary.Status))
	fmt.Fprintf(b, "stage: %s\n", orDash(summary.Stage))
	gates := fmt.Sprintf("intake=%s spec=%s plan=%s",
		orDash(summary.Gates["intake"]),
		orDash(summary.Gates["spec"]),
		orDash(summary.Gates["plan"]),
	)
	if size, ok := summary.Gates["size"]; ok && strings.TrimSpace(size) != "" {
		gates += " size=" + size
	}
	fmt.Fprintf(b, "gates: %s\n", gates)
	if summary.Delivery == nil {
		b.WriteString("delivery: -\n")
	} else {
		fmt.Fprintf(b, "delivery: provider=%s kind=%s status=%s url=%s external_id=%s\n",
			orDash(summary.Delivery.Provider),
			orDash(summary.Delivery.Kind),
			orDash(summary.Delivery.Status),
			orDash(summary.Delivery.URL),
			orDash(summary.Delivery.ExternalID),
		)
	}
	fmt.Fprintf(b, "pr: %s\n", orDash(summary.PRURL))
	usageLine := fmt.Sprintf("uso: US$ %.4f (%d in / %d out tokens", summary.Usage.CostUSD, summary.Usage.InputTokens, summary.Usage.OutputTokens)
	if summary.Usage.CacheReadInputTokens != 0 || summary.Usage.CacheCreationInputTokens != 0 || summary.Usage.ReasoningTokens != 0 {
		usageLine += fmt.Sprintf("; cache read %d / write %d; reasoning %d", summary.Usage.CacheReadInputTokens, summary.Usage.CacheCreationInputTokens, summary.Usage.ReasoningTokens)
	}
	usageLine += ")"
	fmt.Fprintf(b, "%s\n", usageLine)
	if summary.Usage.PromptBytes != 0 || summary.Usage.InlineDiffBytes != 0 || summary.Usage.InlineTestLogBytes != 0 || summary.Usage.InlineCILogBytes != 0 || summary.Usage.InlineFeedbackBytes != 0 {
		fmt.Fprintf(b, "prompt: %d bytes (~%d tokens estimados); inline: diff=%d test_log=%d ci_log=%d feedback=%d\n",
			summary.Usage.PromptBytes,
			summary.Usage.PromptTokensEstimate,
			summary.Usage.InlineDiffBytes,
			summary.Usage.InlineTestLogBytes,
			summary.Usage.InlineCILogBytes,
			summary.Usage.InlineFeedbackBytes,
		)
	}
	fmt.Fprintf(b, "erro: %s\n", orDash(summary.Error))
	nextAction := summary.NextStep.Action
	if strings.TrimSpace(nextAction) == "" {
		nextAction = "-"
	}
	fmt.Fprintf(b, "próximo passo: %s (%s)\n", nextAction, oneLine(summary.NextStep.Reason))
	if strings.TrimSpace(summary.StageFilter) != "" {
		fmt.Fprintf(b, "filtro: stage=%s\n", summary.StageFilter)
	}
}

func formatEventLine(event Event) string {
	time := stringValue(event["time"])
	name := eventName(event)
	var parts []string
	if time != "" {
		parts = append(parts, time)
	}
	if name != "" {
		parts = append(parts, name)
	}
	keys := make([]string, 0, len(event))
	for key := range event {
		if key == "time" || key == "name" {
			continue
		}
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		value := event[key]
		parts = append(parts, key+"="+formatEventValue(value))
	}
	return oneLine(strings.Join(parts, " "))
}

func formatEventValue(value any) string {
	switch typed := value.(type) {
	case string:
		return typed
	case nil:
		return ""
	default:
		data, err := json.Marshal(typed)
		if err != nil {
			return fmt.Sprint(typed)
		}
		return string(data)
	}
}

func oneLine(value string) string {
	value = strings.ReplaceAll(value, "\r\n", " ")
	value = strings.ReplaceAll(value, "\n", " ")
	value = strings.ReplaceAll(value, "\r", " ")
	return value
}

func orDash(value string) string {
	if strings.TrimSpace(value) == "" {
		return "-"
	}
	return value
}
