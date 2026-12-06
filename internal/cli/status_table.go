package cli

import (
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/term"

	"github.com/donwellus/aiw/internal/pipeline"
	"github.com/donwellus/aiw/internal/source"
	"github.com/donwellus/aiw/internal/state"
)

type statusRow struct {
	ID             string
	Status         string
	Stage          string
	Delivery       string
	DependsOn      string
	RunID          string
	CostUSD        float64
	Source         string
	PR             string
	Author         string
	ApprovalReason string
	Error          string
	UpdatedAt      time.Time
	Title          string
}

type statusColumn struct {
	header   string
	width    int
	optional string
	value    func(statusRow) string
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
			Title:          record.Title,
			UpdatedAt:      record.UpdatedAt,
		}
		if run := runs[record.RunID]; run != nil {
			row.Status = run.Status
			row.Stage = run.Stage
			row.Error = run.Error
			if run.Delivery != nil {
				row.Delivery = run.Delivery.Status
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
		widths[i] = columns[i].width
	}
	headers := make([]string, len(columns))
	for i := range columns {
		headers[i] = columns[i].header
	}
	titleHeader := "TÍTULO"
	if runeLen(titleHeader) > titleWidth {
		titleHeader = truncateStatusText(titleHeader, titleWidth)
	}
	headers[len(headers)-1] = titleHeader
	printStatusLine(out, headers, widths)
	for _, row := range rows {
		cells := make([]string, len(columns))
		for column := 0; column < len(columns)-1; column++ {
			cells[column] = columns[column].value(row)
		}
		cells[len(columns)-1] = truncateStatusText(row.Title, titleWidth)
		printStatusLine(out, cells, widths)
	}

}

func statusLayout(rows []statusRow, width int) ([]statusColumn, int) {
	columns := []statusColumn{
		{header: "TAREFA", width: 6, value: func(row statusRow) string { return row.ID }},
		{header: "STATUS", width: 8, value: func(row statusRow) string { return row.Status }},
		{header: "ESTÁGIO", width: 9, value: func(row statusRow) string { return formatStatusStage(row) }},
		{header: "CUSTO", width: 10, value: func(row statusRow) string { return fmt.Sprintf("US$ %.4f", row.CostUSD) }},
	}
	for i := range columns {
		columns[i].width = max(columns[i].width, runeLen(columns[i].header))
		for _, row := range rows {
			columns[i].width = max(columns[i].width, runeLen(columns[i].value(row)))
		}
	}
	optional := make([]statusColumn, 0, 8)
	if statusHasDependencies(rows) {
		optional = append(optional, statusColumn{header: "DEPS", optional: "deps", width: 4, value: func(row statusRow) string { return row.DependsOn }})
	}
	if statusHasAuthor(rows) {
		optional = append(optional, statusColumn{header: "AUTOR", optional: "author", width: 6, value: func(row statusRow) string { return statusCell(row.Author) }})
	}
	if statusHasApprovalReason(rows) {
		optional = append(optional, statusColumn{header: "MOTIVO", optional: "reason", width: 8, value: func(row statusRow) string { return truncateStatusText(row.ApprovalReason, 48) }})
	}
	if statusHasError(rows) {
		optional = append(optional, statusColumn{header: "ERRO", optional: "error", width: 8, value: func(row statusRow) string { return truncateStatusText(row.Error, 48) }})
	}
	optional = append(optional,
		statusColumn{header: "RUN", optional: "run", width: 34, value: func(row statusRow) string { return row.RunID }},
		statusColumn{header: "FONTE", optional: "source", width: 8, value: func(row statusRow) string { return row.Source }},
		statusColumn{header: "ATUALIZADO", optional: "updated", width: 16, value: func(row statusRow) string {
			if row.UpdatedAt.IsZero() {
				return "-"
			}
			return row.UpdatedAt.Local().Format("2006-01-02 15:04")
		}},
		statusColumn{header: "PR", optional: "pr", width: 6, value: func(row statusRow) string { return row.PR }},
	)
	for i := range optional {
		optional[i].width = max(optional[i].width, runeLen(optional[i].header))
		for _, row := range rows {
			optional[i].width = max(optional[i].width, runeLen(optional[i].value(row)))
		}
	}
	baseWidth := statusColumnsWidth(columns)
	for _, column := range optional {
		candidateWidth := baseWidth + column.width + 2
		if width-candidateWidth >= 60 {
			columns = append(columns, column)
			baseWidth = candidateWidth
		}
	}
	titleWidth := width - baseWidth - 2
	if titleWidth < 20 {
		titleWidth = 20
	}
	columns = append(columns, statusColumn{header: "TÍTULO", width: titleWidth, value: func(row statusRow) string { return row.Title }})
	return columns, titleWidth
}

func formatStatusStage(row statusRow) string {
	stage := strings.TrimSpace(row.Stage)
	delivery := strings.TrimSpace(row.Delivery)
	if stage == "" {
		stage = "-"
	}
	if delivery == "" || delivery == "-" {
		return stage
	}
	if stage == "-" || stage == "deliver" {
		return "deliver:" + delivery
	}
	return stage + ":" + delivery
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
		if strings.TrimSpace(row.ApprovalReason) != "" {
			return true
		}
	}
	return false
}

func statusHasError(rows []statusRow) bool {
	for _, row := range rows {
		if strings.TrimSpace(row.Error) != "" {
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

func statusColumnsWidth(columns []statusColumn) int {
	total := 0
	for i, column := range columns {
		if i > 0 {
			total += 2
		}
		total += column.width
	}
	return total
}

func printStatusLine(out io.Writer, cells []string, widths []int) {
	for i, cell := range cells {
		if i > 0 {
			fmt.Fprint(out, "  ")
		}
		if i == len(cells)-1 {
			fmt.Fprintln(out, cell)
			continue
		}
		fmt.Fprint(out, padStatus(cell, widths[i]))
	}
}

func padStatus(value string, width int) string {
	if runeLen(value) >= width {
		return value
	}
	return value + strings.Repeat(" ", width-runeLen(value))
}

func truncateStatusText(text string, width int) string {
	text = strings.Join(strings.Fields(text), " ")
	if text == "" {
		return "-"
	}
	if width <= 0 || runeLen(text) <= width {
		return text
	}
	if width <= 1 {
		return "…"
	}
	return string([]rune(text)[:width-1]) + "…"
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

func runeLen(value string) int {
	return utf8.RuneCountInString(value)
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
