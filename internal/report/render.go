package report

import (
	"encoding/json"
	"fmt"
	"html/template"
	"io"
	"strings"
	"text/tabwriter"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/donwellus/aiw/internal/table"
)

type Format string

const (
	FormatTable Format = "table"
	FormatJSON  Format = "json"
	FormatYAML  Format = "yaml"
	FormatMD    Format = "md"
	FormatHTML  Format = "html"
)

// RenderOptions controls optional formatting details of a report render.
type RenderOptions struct {
	// Width is the target table width in display cells. It only applies to the
	// text (table) format; widths <= 0 fall back to 120.
	Width int
}

func Render(w io.Writer, format Format, report *Report) error {
	return RenderWithOptions(w, format, report, RenderOptions{})
}

func RenderWithOptions(w io.Writer, format Format, report *Report, opts RenderOptions) error {
	switch format {
	case FormatTable:
		width := opts.Width
		if width <= 0 {
			width = 120
		}
		return renderTable(w, report, width)
	case FormatJSON:
		encoder := json.NewEncoder(w)
		encoder.SetIndent("", "  ")
		return encoder.Encode(report)
	case FormatYAML:
		encoder := yaml.NewEncoder(w)
		encoder.SetIndent(2)
		if err := encoder.Encode(report); err != nil {
			_ = encoder.Close()
			return err
		}
		return encoder.Close()
	case FormatMD:
		return renderMarkdown(w, report)
	case FormatHTML:
		return reportTemplate.Execute(w, report)
	default:
		return fmt.Errorf("formato de relatório desconhecido: %s", format)
	}
}

func renderTable(w io.Writer, report *Report, width int) error {
	fmt.Fprintf(w, "Relatório aiw — %s\n", timestamp(report.GeneratedAt))
	fmt.Fprintf(w, "Projeto: %s\n", report.Root)
	fmt.Fprintf(w, "Pausa global: %s\n", yesNo(report.Paused))
	if report.Source != "" {
		fmt.Fprintf(w, "Snapshot da fonte: %s\n", report.Source)
	}
	fmt.Fprintln(w, "\nRESUMO")
	fmt.Fprintf(w, "  tarefas: %d\n", report.Summary.Tasks)
	fmt.Fprintf(w, "  status: %s\n", statusSummary(report.Summary))
	fmt.Fprintf(w, "  runs: %d\n", report.Summary.Runs)
	fmt.Fprintf(w, "  custo: US$ %.4f (todas as runs); US$ %.4f (última por tarefa)\n", report.Summary.CostUSD, report.Summary.TaskCostUSD)
	fmt.Fprintf(w, "  tokens: %d in / %d out\n", report.Summary.InputTokens, report.Summary.OutputTokens)
	if report.Summary.CacheReadInputTokens != 0 || report.Summary.CacheCreationInputTokens != 0 || report.Summary.ReasoningTokens != 0 {
		fmt.Fprintf(w, "  cache: %d read / %d write; reasoning: %d\n", report.Summary.CacheReadInputTokens, report.Summary.CacheCreationInputTokens, report.Summary.ReasoningTokens)
	}
	fmt.Fprintf(w, "  claims: %d ativos (%d vencidos)\n", report.Summary.ActiveClaims, report.Summary.StaleClaims)

	fmt.Fprintln(w, "\nTAREFAS")
	renderTaskTable(w, report.Tasks, width)

	if len(report.Claims) > 0 {
		fmt.Fprintln(w, "\nCLAIMS")
		claims := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
		fmt.Fprintln(claims, "TAREFA\tRUN\tPID\tIDADE\tVENCIDO")
		for _, claim := range report.Claims {
			fmt.Fprintf(claims, "%s\t%s\t%d\t%s\t%s\n",
				claim.TaskID,
				firstNonEmpty(claim.RunID, "-"),
				claim.PID,
				formatAge(claim.AgeSeconds),
				yesNo(claim.Stale),
			)
		}
		claims.Flush()
	}

	fmt.Fprintln(w, "\nALERTAS")
	if len(report.Alerts) == 0 {
		fmt.Fprintln(w, "  nenhum alerta")
		return nil
	}
	for _, alert := range report.Alerts {
		context := ""
		if alert.TaskID != "" {
			context = " tarefa=" + alert.TaskID
		}
		if alert.RunID != "" {
			context += " run=" + alert.RunID
		}
		fmt.Fprintf(w, "  [%s] %s%s: %s\n", alert.Level, alert.Kind, context, alert.Message)
	}
	return nil
}

// renderTaskTable prints the task table using the full width, padding the last
// cell so every line has exactly width display cells.
func renderTaskTable(out io.Writer, tasks []Task, width int) {
	columns, titleWidth := taskLayout(tasks, width)

	widths := make([]int, len(columns))
	headers := make([]string, len(columns))
	for i, column := range columns {
		widths[i] = column.Width
		headers[i] = column.Header
	}
	if table.DisplayWidth(headers[len(headers)-1]) > titleWidth {
		headers[len(headers)-1] = table.Truncate(headers[len(headers)-1], titleWidth)
	}
	table.PrintLine(out, headers, widths, true)

	for _, task := range tasks {
		cells := make([]string, len(columns))
		for i, column := range columns {
			cells[i] = column.Value(task)
		}
		cells[len(cells)-1] = table.Truncate(task.Title, titleWidth)
		table.PrintLine(out, cells, widths, true)
	}
}

// taskLayout selects the columns that fit in width. Essential columns are ID
// and STATUS; optional columns are added in order while at least 20 display
// cells remain for the title. The title is always the last column.
func taskLayout(tasks []Task, width int) ([]table.Column[Task], int) {
	hasScope := false
	for _, task := range tasks {
		if task.Scope != nil {
			hasScope = true
			break
		}
	}
	essential := []table.Column[Task]{
		{Header: "ID", Value: func(task Task) string { return task.ID }},
		{Header: "STATUS", Value: func(task Task) string { return task.Status }},
	}
	table.MeasureColumns(essential, tasks)

	optional := []table.Column[Task]{
		{Header: "FONTE", Optional: "source", Value: func(task Task) string {
			return firstNonEmpty(task.Source, "-")
		}},
		{Header: "LOCAL", Optional: "location", Value: func(task Task) string {
			return firstNonEmpty(task.Location, "-")
		}},
		{Header: "ESTÁGIO", Optional: "stage", Value: func(task Task) string {
			return firstNonEmpty(task.Stage, "-")
		}},
	}
	if hasScope {
		optional = append(optional, table.Column[Task]{
			Header:   "ESCOPO",
			Optional: "scope",
			Value: func(task Task) string {
				return table.Truncate(taskScopeText(task), 40)
			},
		})
	}
	optional = append(optional,
		table.Column[Task]{Header: "ÚLTIMA RUN", Optional: "run", Value: func(task Task) string {
			return firstNonEmpty(task.RunID, "-")
		}},
		table.Column[Task]{Header: "CUSTO", Optional: "cost", Value: func(task Task) string {
			return fmt.Sprintf("US$ %.4f", task.CostUSD)
		}},
		table.Column[Task]{Header: "ATUALIZADO", Optional: "updated", Value: func(task Task) string {
			return timestamp(task.UpdatedAt)
		}},
	)
	table.MeasureColumns(optional, tasks)

	columns := table.SelectOptional(essential, optional, width, 22)
	titleWidth := width - table.ColumnsWidth(columns) - 2
	if titleWidth < 20 {
		titleWidth = 20
	}
	columns = append(columns, table.Column[Task]{
		Header: "TÍTULO",
		Width:  titleWidth,
		Value:  func(task Task) string { return task.Title },
	})
	return columns, titleWidth
}

func renderMarkdown(w io.Writer, report *Report) error {
	fmt.Fprintln(w, "# Relatório aiw")
	fmt.Fprintln(w)
	fmt.Fprintf(w, "- **Gerado em:** %s\n", timestamp(report.GeneratedAt))
	fmt.Fprintf(w, "- **Projeto:** `%s`\n", mdEscape(report.Root))
	fmt.Fprintf(w, "- **Pausa global:** %s\n", yesNo(report.Paused))
	if report.Source != "" {
		fmt.Fprintf(w, "- **Snapshot da fonte:** `%s`\n", mdEscape(report.Source))
	}

	fmt.Fprintln(w, "\n## Resumo")
	fmt.Fprintln(w)
	fmt.Fprintln(w, "| Métrica | Valor |")
	fmt.Fprintln(w, "|---|---|")
	fmt.Fprintf(w, "| Tarefas | %d |\n", report.Summary.Tasks)
	fmt.Fprintf(w, "| Status | %s |\n", mdEscape(statusSummary(report.Summary)))
	fmt.Fprintf(w, "| Runs | %d |\n", report.Summary.Runs)
	fmt.Fprintf(w, "| Custo acumulado | US$ %.4f |\n", report.Summary.CostUSD)
	fmt.Fprintf(w, "| Custo da última run por tarefa | US$ %.4f |\n", report.Summary.TaskCostUSD)
	fmt.Fprintf(w, "| Tokens | %d in / %d out |\n", report.Summary.InputTokens, report.Summary.OutputTokens)
	if report.Summary.CacheReadInputTokens != 0 || report.Summary.CacheCreationInputTokens != 0 || report.Summary.ReasoningTokens != 0 {
		fmt.Fprintf(w, "| Tokens em cache | %d read / %d write; reasoning %d |\n", report.Summary.CacheReadInputTokens, report.Summary.CacheCreationInputTokens, report.Summary.ReasoningTokens)
	}
	fmt.Fprintf(w, "| Claims | %d ativos, %d vencidos |\n", report.Summary.ActiveClaims, report.Summary.StaleClaims)

	fmt.Fprintln(w, "\n## Tarefas")
	fmt.Fprintln(w)
	hasScope := reportHasScope(report.Tasks)
	if hasScope {
		fmt.Fprintln(w, "| ID | Fonte | Status | Local | Estágio | Escopo | Última run | Custo | Atualizado | Título |")
		fmt.Fprintln(w, "|---|---|---|---|---|---|---|---|---|---|")
	} else {
		fmt.Fprintln(w, "| ID | Fonte | Status | Local | Estágio | Última run | Custo | Atualizado | Título |")
		fmt.Fprintln(w, "|---|---|---|---|---|---|---|---|---|")
	}
	for _, task := range report.Tasks {
		if hasScope {
			fmt.Fprintf(w, "| %s | %s | %s | %s | %s | %s | %s | US$ %.4f | %s | %s |\n",
				mdEscape(task.ID),
				mdEscape(firstNonEmpty(task.Source, "-")),
				mdEscape(task.Status),
				mdEscape(firstNonEmpty(task.Location, "-")),
				mdEscape(firstNonEmpty(task.Stage, "-")),
				mdEscape(taskScopeText(task)),
				mdEscape(firstNonEmpty(task.RunID, "-")),
				task.CostUSD,
				timestamp(task.UpdatedAt),
				mdEscape(task.Title),
			)
			continue
		}
		fmt.Fprintf(w, "| %s | %s | %s | %s | %s | %s | US$ %.4f | %s | %s |\n",
			mdEscape(task.ID),
			mdEscape(firstNonEmpty(task.Source, "-")),
			mdEscape(task.Status),
			mdEscape(firstNonEmpty(task.Location, "-")),
			mdEscape(firstNonEmpty(task.Stage, "-")),
			mdEscape(firstNonEmpty(task.RunID, "-")),
			task.CostUSD,
			timestamp(task.UpdatedAt),
			mdEscape(task.Title),
		)
	}
	if len(report.Tasks) == 0 {
		fmt.Fprintln(w, "| - | - | - | - | - | - | - | - | Nenhuma tarefa |")
	}

	if len(report.Claims) > 0 {
		fmt.Fprintln(w, "\n## Claims")
		fmt.Fprintln(w)
		fmt.Fprintln(w, "| Tarefa | Run | PID | Idade | Vencido |")
		fmt.Fprintln(w, "|---|---|---|---|---|")
		for _, claim := range report.Claims {
			fmt.Fprintf(w, "| %s | %s | %d | %s | %s |\n",
				mdEscape(claim.TaskID),
				mdEscape(firstNonEmpty(claim.RunID, "-")),
				claim.PID,
				formatAge(claim.AgeSeconds),
				yesNo(claim.Stale),
			)
		}
	}

	fmt.Fprintln(w, "\n## Alertas")
	fmt.Fprintln(w)
	if len(report.Alerts) == 0 {
		fmt.Fprintln(w, "Nenhum alerta.")
		return nil
	}
	for _, alert := range report.Alerts {
		context := ""
		if alert.TaskID != "" {
			context = fmt.Sprintf(" `%s`", mdEscape(alert.TaskID))
		}
		if alert.RunID != "" {
			context += fmt.Sprintf(" `%s`", mdEscape(alert.RunID))
		}
		fmt.Fprintf(w, "- **[%s]** `%s`%s: %s\n", alert.Level, alert.Kind, context, mdEscape(alert.Message))
	}
	return nil
}

var reportTemplate = template.Must(template.New("report").Funcs(template.FuncMap{
	"cost":        func(value float64) string { return fmt.Sprintf("US$ %.4f", value) },
	"time":        timestamp,
	"age":         formatAge,
	"yesno":       yesNo,
	"statusClass": statusClass,
	"orDash":      func(value string) string { return firstNonEmpty(value, "-") },
	"hasScope":    reportHasScope,
	"scopeText":   taskScopeText,
}).Parse(htmlReportTemplate))

const htmlReportTemplate = `<!doctype html>
<html lang="pt-BR">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>Relatório aiw</title>
<style>
body { font-family: -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, sans-serif; margin: 2rem auto; max-width: 1200px; padding: 0 1rem; color: #1f2933; background: #fafbfc; }
h1, h2 { margin-bottom: .4rem; }
h2 { margin-top: 2rem; border-bottom: 1px solid #d9e2ec; padding-bottom: .3rem; }
table { border-collapse: collapse; width: 100%; margin: .8rem 0; background: #fff; }
th, td { padding: .5rem .65rem; border-bottom: 1px solid #e4ebf2; text-align: left; vertical-align: top; }
th { background: #eef2f7; font-size: .8rem; text-transform: uppercase; letter-spacing: .03em; }
tr:hover td { background: #f8fafc; }
.muted { color: #6b7280; }
.status { display: inline-block; padding: .1rem .5rem; border-radius: 999px; font-size: .8rem; font-weight: 600; }
.status.succeeded { background: #d3f9d8; color: #1b5e20; }
.status.failed { background: #ffe3e3; color: #a30000; }
.status.running { background: #d0ebff; color: #0b4f91; }
.status.paused, .status.needs_input { background: #fff3bf; color: #7a4d00; }
.status.needs_approval { background: #ffe8cc; color: #8a4b00; }
.status.todo { background: #e9ecef; color: #343a40; }
.status.canceled, .status.denied { background: #e9ecef; color: #495057; }
.alert { padding: .55rem .8rem; margin: .4rem 0; border-left: 4px solid #f59f00; background: #fff9db; }
.alert.error { border-color: #e03131; background: #fff5f5; }
.empty { color: #6b7280; font-style: italic; }
</style>
</head>
<body>
<h1>Relatório aiw</h1>
<p class="muted">Gerado em {{time .GeneratedAt}} · {{.Root}}</p>
<p>Pausa global: <strong>{{yesno .Paused}}</strong>{{if .Source}} · Snapshot da fonte: <strong>{{.Source}}</strong>{{end}}</p>

<h2>Resumo</h2>
<table>
<tr><th>Métrica</th><th>Valor</th></tr>
<tr><td>Tarefas</td><td>{{.Summary.Tasks}}</td></tr>
<tr><td>Status</td><td>{{range $index, $status := .Summary.OrderedStatuses}}{{if $index}}, {{end}}{{$status.Status}} {{$status.Count}}{{end}}</td></tr>
<tr><td>Runs</td><td>{{.Summary.Runs}}</td></tr>
<tr><td>Custo acumulado</td><td>{{cost .Summary.CostUSD}}</td></tr>
<tr><td>Custo da última run por tarefa</td><td>{{cost .Summary.TaskCostUSD}}</td></tr>
<tr><td>Tokens</td><td>{{.Summary.InputTokens}} in / {{.Summary.OutputTokens}} out</td></tr>
{{if or .Summary.CacheReadInputTokens .Summary.CacheCreationInputTokens .Summary.ReasoningTokens}}<tr><td>Tokens em cache</td><td>{{.Summary.CacheReadInputTokens}} read / {{.Summary.CacheCreationInputTokens}} write; reasoning {{.Summary.ReasoningTokens}}</td></tr>
{{end}}<tr><td>Claims</td><td>{{.Summary.ActiveClaims}} ativos, {{.Summary.StaleClaims}} vencidos</td></tr>
</table>

<h2>Tarefas</h2>
{{if .Tasks}}
<table>
<tr><th>ID</th><th>Fonte</th><th>Status</th><th>Local</th><th>Estágio</th>{{if hasScope .Tasks}}<th>Escopo</th>{{end}}<th>Última run</th><th>Custo</th><th>Atualizado</th><th>Título</th></tr>
{{range .Tasks}}
<tr>
<td>{{.ID}}</td>
<td>{{orDash .Source}}</td>
<td><span class="status {{statusClass .Status}}">{{.Status}}</span></td>
<td>{{orDash .Location}}</td>
<td>{{orDash .Stage}}</td>{{if hasScope $.Tasks}}<td>{{scopeText .}}</td>{{end}}
<td>{{orDash .RunID}}</td>
<td>{{cost .CostUSD}}</td>
<td>{{time .UpdatedAt}}</td>
<td>{{.Title}}</td>
</tr>
{{end}}
</table>
{{else}}
<p class="empty">Nenhuma tarefa registrada.</p>
{{end}}

{{if .Claims}}
<h2>Claims</h2>
<table>
<tr><th>Tarefa</th><th>Run</th><th>PID</th><th>Idade</th><th>Vencido</th></tr>
{{range .Claims}}
<tr><td>{{.TaskID}}</td><td>{{orDash .RunID}}</td><td>{{.PID}}</td><td>{{age .AgeSeconds}}</td><td>{{yesno .Stale}}</td></tr>
{{end}}
</table>
{{end}}

<h2>Alertas</h2>
{{if .Alerts}}
{{range .Alerts}}
<div class="alert {{.Level}}"><strong>[{{.Level}}] {{.Kind}}</strong>{{if .TaskID}} · tarefa {{.TaskID}}{{end}}{{if .RunID}} · run {{.RunID}}{{end}}: {{.Message}}</div>
{{end}}
{{else}}
<p class="empty">Nenhum alerta.</p>
{{end}}
</body>
</html>
`

func statusSummary(summary Summary) string {
	statuses := summary.OrderedStatuses()
	if len(statuses) == 0 {
		return "-"
	}
	parts := make([]string, 0, len(statuses))
	for _, status := range statuses {
		parts = append(parts, fmt.Sprintf("%s %d", status.Status, status.Count))
	}
	return strings.Join(parts, ", ")
}

func statusClass(status string) string {
	switch status {
	case "succeeded", "failed", "running", "waiting_network", "paused", "needs_input", "needs_approval", "todo", "canceled", "denied":
		return status
	default:
		return "todo"
	}
}

func timestamp(value time.Time) string {
	if value.IsZero() {
		return "-"
	}
	return value.Format("2006-01-02 15:04:05")
}

func yesNo(value bool) string {
	if value {
		return "sim"
	}
	return "não"
}

func mdEscape(value string) string {
	value = strings.ReplaceAll(value, "&", "&amp;")
	value = strings.ReplaceAll(value, "<", "&lt;")
	value = strings.ReplaceAll(value, ">", "&gt;")
	value = strings.ReplaceAll(value, "|", "\\|")
	value = strings.ReplaceAll(value, "\r", "")
	value = strings.ReplaceAll(value, "\n", " ")
	return value
}

func reportHasScope(tasks []Task) bool {
	for _, task := range tasks {
		if task.Scope != nil {
			return true
		}
	}
	return false
}

func taskScopeText(task Task) string {
	if task.Scope == nil {
		return "-"
	}
	class := strings.TrimSpace(task.Scope.Class)
	if class == "" {
		class = "-"
	}
	reason := strings.TrimSpace(task.Scope.Reason)
	if reason == "" {
		return class
	}
	return class + " — " + reason
}
