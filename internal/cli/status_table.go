package cli

import (
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"golang.org/x/term"

	"github.com/donwellus/aiw/internal/pipeline"
	"github.com/donwellus/aiw/internal/source"
	"github.com/donwellus/aiw/internal/state"
	"github.com/donwellus/aiw/internal/table"
)

type statusRow struct {
	ID                       string
	Status                   string
	Stage                    string
	Delivery                 string
	DeliveryState            *pipeline.DeliveryStateView
	ReviewProgress           *pipeline.ReviewProgressState
	DependsOn                string
	RunID                    string
	CostUSD                  float64
	Source                   string
	PR                       string
	Author                   string
	ApprovalReason           string
	BlockedReason            string
	Error                    string
	BaseBranch               string
	StackParent              string
	UpdatedAt                time.Time
	Title                    string
	ControlQueued            bool
	ControlQueuedPosition    int
	ControlQueuedAction      string
	ControlQueuedOperationID string
}

type statusColumn = table.Column[statusRow]

var statusQueueSuperscripts = [...]rune{'¹', '²', '³', '⁴', '⁵', '⁶', '⁷', '⁸', '⁹'}

const statusQueueLegend = "¹²³ = posição na fila de controle; * = enfileirada (posição indisponível)"

// statusQueueSuffix devolve o sufixo visual do CLI: ¹–⁹ para posições 1–9 e
// "*" para posições ≥10 ou sem posição válida (defensivo).
func statusQueueSuffix(position int) string {
	if position >= 1 && position <= len(statusQueueSuperscripts) {
		return string(statusQueueSuperscripts[position-1])
	}
	return "*"
}

// statusCellValue renderiza a célula STATUS sem alterar a semântica de
// row.Status.
func statusCellValue(row statusRow) string {
	if !row.ControlQueued {
		return row.Status
	}
	return row.Status + statusQueueSuffix(row.ControlQueuedPosition)
}

func statusRowsFromTasks(records []state.TaskRecord, runs map[string]*pipeline.RunState) []statusRow {
	rows := make([]statusRow, 0, len(records))
	for _, record := range records {
		dependencies := record.DependsOn
		if len(dependencies) == 0 {
			dependencies = record.BlockedBy
		}
		row := statusRow{
			ID:             record.ID,
			Source:         record.Source,
			Status:         record.Status,
			DependsOn:      formatStatusDependencies(dependencies),
			RunID:          record.RunID,
			Author:         record.Author,
			ApprovalReason: record.ApprovalReason,
			BlockedReason:  record.BlockedReason,
			Title:          record.Title,
			UpdatedAt:      record.UpdatedAt,
		}
		if run := runs[record.RunID]; run != nil {
			row.Status = run.Status
			row.Stage = run.Stage
			row.Error = run.Error
			row.BaseBranch = run.BaseBranch
			row.StackParent = formatStatusStackParent(run.StackParent)
			if run.Delivery != nil {
				row.Delivery = run.Delivery.Status
				if view := pipeline.DeriveDeliveryStateView(run); view != nil {
					row.DeliveryState = view
					if strings.TrimSpace(view.Status) != "" {
						row.Delivery = view.Status
					}
				}
			}
			if run.ReviewProgress != nil {
				progress := *run.ReviewProgress
				progress.Blockers = append([]string(nil), run.ReviewProgress.Blockers...)
				row.ReviewProgress = &progress
			}
			row.CostUSD = run.Usage.CostUSD
			row.Source = run.Source
			row.Title = run.Task.Title
			if row.Author == "" {
				row.Author = run.Task.Author
			}
			row.PR = prLabel(run.PRURL)
			row.UpdatedAt = run.UpdatedAt
			if strings.TrimSpace(row.DependsOn) == "" {
				row.DependsOn = formatStatusDependencies(run.Task.DependsOn)
			}
		}
		if strings.TrimSpace(row.Stage) == "" {
			row.Stage = "-"
		}
		if strings.TrimSpace(row.Delivery) == "" {
			row.Delivery = "-"
		}
		if strings.TrimSpace(row.DependsOn) == "" {
			row.DependsOn = "-"
		}
		if strings.TrimSpace(row.Title) == "" {
			row.Title = "-"
		}
		row.PR = statusCell(row.PR)
		rows = append(rows, row)
	}
	return rows
}

func renderStatusTable(out io.Writer, rows []statusRow, width int) {
	if width <= 0 {
		width = 120
	}
	columns, titleWidth := statusLayout(rows, width)
	widths := make([]int, len(columns))
	for i := range columns {
		widths[i] = columns[i].Width
	}
	headers := make([]string, len(columns))
	for i := range columns {
		headers[i] = columns[i].Header
	}
	titleHeader := "TÍTULO"
	if displayWidth(titleHeader) > titleWidth {
		titleHeader = truncateStatusText(titleHeader, titleWidth)
	}
	headers[len(headers)-1] = titleHeader
	printStatusLine(out, headers, widths)
	for _, row := range rows {
		cells := make([]string, len(columns))
		for column := 0; column < len(columns)-1; column++ {
			cells[column] = columns[column].Value(row)
		}
		cells[len(columns)-1] = truncateStatusText(row.Title, titleWidth)
		printStatusLine(out, cells, widths)
	}

}

func statusLayout(rows []statusRow, width int) ([]statusColumn, int) {
	columns := []statusColumn{
		{Header: "TAREFA", Value: func(row statusRow) string { return row.ID }},
		{Header: "STATUS", Value: func(row statusRow) string { return statusCellValue(row) }},
		{Header: "ESTÁGIO", Value: func(row statusRow) string { return formatStatusStage(row) }},
		{Header: "CUSTO", Value: func(row statusRow) string { return fmt.Sprintf("US$ %.4f", row.CostUSD) }},
	}
	table.MeasureColumns(columns, rows)
	optional := make([]statusColumn, 0, 10)
	if statusHasDependencies(rows) {
		optional = append(optional, statusColumn{Header: "DEPS", Optional: "deps", Value: func(row statusRow) string { return row.DependsOn }})
	}
	if statusHasBaseBranch(rows) {
		optional = append(optional, statusColumn{Header: "BASE", Optional: "base", Value: func(row statusRow) string { return statusCell(row.BaseBranch) }})
	}
	if statusHasStackParent(rows) {
		optional = append(optional, statusColumn{Header: "PAI", Optional: "parent", Value: func(row statusRow) string { return statusCell(row.StackParent) }})
	}
	if statusHasAuthor(rows) {
		optional = append(optional, statusColumn{Header: "AUTOR", Optional: "author", Value: func(row statusRow) string { return statusCell(row.Author) }})
	}
	if statusHasDeliveryOwner(rows) {
		optional = append(optional, statusColumn{Header: "RESPONSÁVEL", Optional: "owner", Value: func(row statusRow) string { return truncateStatusText(statusOwnerText(row), 32) }})
	}
	if statusHasApprovalReason(rows) {
		optional = append(optional, statusColumn{Header: "MOTIVO", Optional: "reason", Value: func(row statusRow) string { return truncateStatusText(statusReasonText(row), 48) }})
	}
	if statusHasError(rows) {
		optional = append(optional, statusColumn{Header: "ERRO", Optional: "error", Value: func(row statusRow) string { return truncateStatusText(statusErrorText(row), 48) }})
	}
	optional = append(optional,
		statusColumn{Header: "RUN", Optional: "run", Value: func(row statusRow) string { return row.RunID }},
		statusColumn{Header: "PR", Optional: "pr", Value: func(row statusRow) string { return statusCell(row.PR) }},
		statusColumn{Header: "FONTE", Optional: "source", Value: func(row statusRow) string { return row.Source }},
		statusColumn{Header: "ATUALIZADO", Optional: "updated", Value: func(row statusRow) string {
			if row.UpdatedAt.IsZero() {
				return "-"
			}
			return row.UpdatedAt.Local().Format("2006-01-02 15:04")
		}},
	)
	table.MeasureColumns(optional, rows)
	columns = table.SelectOptional(columns, optional, width, 60)
	titleWidth := width - table.ColumnsWidth(columns) - 2
	if titleWidth < 20 {
		titleWidth = 20
	}
	columns = append(columns, statusColumn{Header: "TÍTULO", Width: titleWidth, Value: func(row statusRow) string { return row.Title }})
	return columns, titleWidth
}

func formatStatusStage(row statusRow) string {
	stage := strings.TrimSpace(row.Stage)
	delivery := strings.TrimSpace(row.Delivery)
	if stage == "" {
		stage = "-"
	}
	if stage == "review" {
		return pipeline.ReviewStageLabel(row.ReviewProgress)
	}
	if delivery == "" || delivery == "-" {
		return stage
	}
	result := ""
	if stage == "-" || stage == "deliver" {
		result = "deliver:" + delivery
	} else {
		result = stage + ":" + delivery
	}
	if row.DeliveryState != nil && row.DeliveryState.WorktreeInUse {
		result += "~"
	}
	return result
}

func statusOwnerText(row statusRow) string {
	if row.DeliveryState == nil {
		return "-"
	}
	owner := strings.TrimSpace(row.DeliveryState.Owner)
	if owner == "" {
		return "-"
	}
	if row.DeliveryState.WorktreeInUse {
		return owner + " (worktree em uso)"
	}
	return owner
}

func statusHasDeliveryOwner(rows []statusRow) bool {
	for _, row := range rows {
		if row.DeliveryState != nil && strings.TrimSpace(row.DeliveryState.Owner) != "" {
			return true
		}
	}
	return false
}

func statusReasonText(row statusRow) string {
	if strings.TrimSpace(row.ApprovalReason) != "" {
		return row.ApprovalReason
	}
	if row.DeliveryState != nil {
		return firstNonEmptyString(row.DeliveryState.WorktreeReason, row.DeliveryState.Reason)
	}
	return ""
}

func firstNonEmptyString(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return value
		}
	}
	return ""
}

func formatStatusDependencies(deps []string) string {
	return strings.Join(source.NormalizeDependencies(deps), ",")
}

func statusHasDependencies(rows []statusRow) bool {
	for _, row := range rows {
		if strings.TrimSpace(row.DependsOn) != "" && row.DependsOn != "-" {
			return true
		}
	}
	return false
}

func statusHasBaseBranch(rows []statusRow) bool {
	for _, row := range rows {
		if strings.TrimSpace(row.BaseBranch) != "" {
			return true
		}
	}
	return false
}

func statusHasStackParent(rows []statusRow) bool {
	for _, row := range rows {
		if strings.TrimSpace(row.StackParent) != "" {
			return true
		}
	}
	return false
}

func formatStatusStackParent(parent *pipeline.StackParentState) string {
	if parent == nil {
		return ""
	}
	taskID := strings.TrimSpace(parent.TaskID)
	runID := strings.TrimSpace(parent.RunID)
	switch {
	case taskID != "" && runID != "":
		return fmt.Sprintf("%s (run %s)", taskID, runID)
	case taskID != "":
		return taskID
	default:
		return runID
	}
}

func statusErrorText(row statusRow) string {
	if row.Status == "blocked" && strings.TrimSpace(row.BlockedReason) != "" {
		return row.BlockedReason
	}
	if strings.TrimSpace(row.Error) != "" {
		return row.Error
	}
	return row.BlockedReason
}

func statusHasAuthor(rows []statusRow) bool {
	for _, row := range rows {
		if strings.TrimSpace(row.Author) != "" {
			return true
		}
	}
	return false
}

func statusHasApprovalReason(rows []statusRow) bool {
	for _, row := range rows {
		if strings.TrimSpace(statusReasonText(row)) != "" {
			return true
		}
	}
	return false
}

func statusHasError(rows []statusRow) bool {
	for _, row := range rows {
		if strings.TrimSpace(statusErrorText(row)) != "" {
			return true
		}
	}
	return false
}

func statusCell(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return "-"
	}
	return value
}

func printStatusLine(out io.Writer, cells []string, widths []int) {
	table.PrintLine(out, cells, widths, false)
}

func padStatus(value string, width int) string {
	return table.Pad(value, width)
}

func truncateStatusText(text string, width int) string {
	return table.Truncate(text, width)
}

func statusTitle(title string) string {
	title = strings.Join(strings.Fields(title), " ")
	if title == "" {
		return "-"
	}
	return title
}

func prLabel(url string) string {
	url = strings.TrimSpace(url)
	if url == "" {
		return "-"
	}
	index := strings.LastIndex(url, "/")
	if index >= 0 && index+1 < len(url) {
		return "#" + url[index+1:]
	}
	return url
}

func displayWidth(value string) int {
	return table.DisplayWidth(value)
}

func terminalWidth(out io.Writer) int {
	if file, ok := out.(*os.File); ok && term.IsTerminal(int(file.Fd())) {
		if width, _, err := term.GetSize(int(file.Fd())); err == nil && width > 0 {
			return width
		}
	}
	if value, err := strconv.Atoi(strings.TrimSpace(os.Getenv("COLUMNS"))); err == nil && value > 0 {
		return value
	}
	return 120
}
