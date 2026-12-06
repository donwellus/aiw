package report

import (
	"bytes"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/donwellus/aiw/internal/table"
)

func widthFixture() *Report {
	title := strings.Repeat("título longo ", 20)
	return &Report{
		GeneratedAt: time.Date(2026, 12, 6, 21, 50, 29, 0, time.UTC),
		Root:        "/tmp/projeto",
		Summary: Summary{
			Tasks:    1,
			ByStatus: map[string]int{"running": 1},
			Runs:     1,
			CostUSD:  0.0018,
		},
		Tasks: []Task{{
			ID:        "62",
			Status:    "running",
			Title:     title,
			Source:    "github",
			Stage:     "requirements",
			RunID:     "20261206-214748-62-75d7f0",
			CostUSD:   0.0018,
			UpdatedAt: time.Date(2026, 12, 6, 21, 50, 29, 0, time.UTC),
		}},
	}
}

func renderString(t *testing.T, report *Report, format Format, width int) string {
	t.Helper()
	var out bytes.Buffer
	if err := RenderWithOptions(&out, format, report, RenderOptions{Width: width}); err != nil {
		t.Fatal(err)
	}
	return out.String()
}

// taskTableLines returns the header and task lines of the task table, excluding
// the TAREFAS section line itself.
func taskTableLines(t *testing.T, out string) []string {
	t.Helper()
	lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
	start := -1
	for i, line := range lines {
		if line == "TAREFAS" {
			start = i
			break
		}
	}
	if start < 0 {
		t.Fatalf("seção TAREFAS ausente:\n%s", out)
	}
	var tableLines []string
	for _, line := range lines[start+1:] {
		if line == "" || line == "CLAIMS" || line == "ALERTAS" {
			break
		}
		tableLines = append(tableLines, line)
	}
	return tableLines
}

func TestRenderTableWidth(t *testing.T) {
	report := widthFixture()
	for _, width := range []int{80, 120, 200} {
		out := renderString(t, report, FormatTable, width)
		lines := taskTableLines(t, out)
		if len(lines) != 2 {
			t.Fatalf("width %d: esperava header + 1 tarefa, obtive %d:\n%s", width, len(lines), out)
		}
		columns, titleWidth := taskLayout(report.Tasks, width)
		if got := table.ColumnsWidth(columns); got != width {
			t.Fatalf("width %d: largura final %d", width, got)
		}
		for _, line := range lines {
			if got := table.RuneLen(line); got != width {
				t.Fatalf("width %d: linha com %d runas: %q", width, got, line)
			}
		}
		// Header e linhas devem alinhar as colunas não-título.
		headerRunes := []rune(lines[0])
		rowRunes := []rune(lines[1])
		offset := 0
		for i, column := range columns[:len(columns)-1] {
			headerCell := string(headerRunes[offset : offset+column.Width])
			rowCell := string(rowRunes[offset : offset+column.Width])
			if got := strings.TrimRight(rowCell, " "); got != column.Value(report.Tasks[0]) {
				t.Fatalf("width %d coluna %s: célula %q", width, column.Header, got)
			}
			if got := strings.TrimRight(headerCell, " "); got != column.Header {
				t.Fatalf("width %d coluna %d: header %q", width, i, got)
			}
			offset += column.Width + 2
		}
		if !strings.HasSuffix(strings.TrimRight(lines[0], " "), "TÍTULO") {
			t.Fatalf("width %d: título não é a última coluna: %q", width, lines[0])
		}
		if !strings.HasSuffix(lines[1], "…") {
			t.Fatalf("width %d: título longo deveria terminar em elipse: %q", width, lines[1])
		}
		titleCell := string(rowRunes[len(rowRunes)-titleWidth:])
		if got := table.RuneLen(titleCell); got != titleWidth {
			t.Fatalf("width %d: célula do título com %d runas", width, got)
		}
	}
}

func TestRenderTableOptionalColumns(t *testing.T) {
	report := widthFixture()
	cases := []struct {
		width   int
		headers []string
		omits   []string
	}{
		{
			width:   80,
			headers: []string{"ID", "STATUS", "FONTE", "LOCAL", "ESTÁGIO", "CUSTO", "TÍTULO"},
			omits:   []string{"ÚLTIMA RUN", "ATUALIZADO"},
		},
		{
			width:   120,
			headers: []string{"ID", "STATUS", "FONTE", "LOCAL", "ESTÁGIO", "ÚLTIMA RUN", "CUSTO", "TÍTULO"},
			omits:   []string{"ATUALIZADO"},
		},
		{
			width:   200,
			headers: []string{"ID", "STATUS", "FONTE", "LOCAL", "ESTÁGIO", "ÚLTIMA RUN", "CUSTO", "ATUALIZADO", "TÍTULO"},
		},
	}
	for _, tc := range cases {
		columns, _ := taskLayout(report.Tasks, tc.width)
		got := make([]string, len(columns))
		for i, column := range columns {
			got[i] = column.Header
		}
		if strings.Join(got, "|") != strings.Join(tc.headers, "|") {
			t.Fatalf("width %d: colunas %v, esperado %v", tc.width, got, tc.headers)
		}
		line := taskTableLines(t, renderString(t, report, FormatTable, tc.width))[0]
		for _, omit := range tc.omits {
			if strings.Contains(line, omit) {
				t.Fatalf("width %d: coluna %q não deveria aparecer: %q", tc.width, omit, line)
			}
		}
	}
}

func TestRenderTableOptionalNoneFits(t *testing.T) {
	// Um título mínimo de 20 runas deve permitir opcionais menores mesmo que
	// uma opcional grande não caiba.
	type row struct{}
	essential := []table.Column[row]{
		{Header: "ID", Width: 2, Value: func(row) string { return "" }},
	}
	candidates := []table.Column[row]{
		{Header: "GRANDE", Width: 100, Value: func(row) string { return "" }},
		{Header: "PEQUENA", Width: 3, Value: func(row) string { return "" }},
	}
	selected := table.SelectOptional(essential, candidates, 40, 22)
	if len(selected) != 2 || selected[1].Header != "PEQUENA" {
		t.Fatalf("opcional menor deveria entrar: %+v", selected)
	}
}

func TestRenderTableTitle(t *testing.T) {
	task := Task{ID: "1", Status: "todo"}
	report := &Report{Tasks: []Task{task}}
	lines := taskTableLines(t, renderString(t, report, FormatTable, 200))
	if len(lines) != 2 {
		t.Fatalf("esperava header + tarefa: %v", lines)
	}
	// Título vazio vira "-" e é preenchido até a largura da coluna.
	if got := strings.TrimRight(lines[1], " "); !strings.HasSuffix(got, "-") {
		t.Fatalf("título vazio deveria ser '-': %q", lines[1])
	}

	task.Title = "curto"
	report.Tasks = []Task{task}
	lines = taskTableLines(t, renderString(t, report, FormatTable, 200))
	if !strings.Contains(lines[1], "curto") {
		t.Fatalf("título curto ausente: %q", lines[1])
	}

	task.Title = strings.Repeat("🚀ação ", 40)
	report.Tasks = []Task{task}
	out := renderString(t, report, FormatTable, 120)
	lines = taskTableLines(t, out)
	_, titleWidth := taskLayout(report.Tasks, 120)
	lineRunes := []rune(lines[1])
	titleCell := string(lineRunes[len(lineRunes)-titleWidth:])
	if !utf8.ValidString(titleCell) {
		t.Fatalf("célula do título com runa inválida: %q", titleCell)
	}
	if got := table.RuneLen(titleCell); got != titleWidth {
		t.Fatalf("célula do título com %d runas, esperado %d", got, titleWidth)
	}
	if !strings.HasSuffix(strings.TrimRight(titleCell, " "), "…") {
		t.Fatalf("título longo deveria terminar em elipse: %q", titleCell)
	}
}

func TestRenderTableEmptyTasks(t *testing.T) {
	for _, width := range []int{80, 120, 200} {
		report := widthFixture()
		report.Tasks = []Task{}
		lines := taskTableLines(t, renderString(t, report, FormatTable, width))
		if len(lines) != 1 {
			t.Fatalf("width %d: esperava só o header, obtive %d linhas", width, len(lines))
		}
		if got := table.RuneLen(lines[0]); got != width {
			t.Fatalf("width %d: header com %d runas", width, got)
		}
	}
}

func TestRenderWithOptionsZeroWidthUses120(t *testing.T) {
	report := widthFixture()
	var legacy, zero, explicit bytes.Buffer
	if err := Render(&legacy, FormatTable, report); err != nil {
		t.Fatal(err)
	}
	if err := RenderWithOptions(&zero, FormatTable, report, RenderOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := RenderWithOptions(&explicit, FormatTable, report, RenderOptions{Width: 120}); err != nil {
		t.Fatal(err)
	}
	if legacy.String() != explicit.String() || zero.String() != explicit.String() {
		t.Fatal("largura zero/omitida deveria equivaler a 120")
	}
}

func TestRenderNonTextFormatsIgnoreWidth(t *testing.T) {
	report := sampleReport()
	for _, format := range []Format{FormatJSON, FormatYAML, FormatMD, FormatHTML} {
		base := renderString(t, report, format, 0)
		if got := renderString(t, report, format, 80); got != base {
			t.Fatalf("%s mudou com width 80", format)
		}
		if got := renderString(t, report, format, 200); got != base {
			t.Fatalf("%s mudou com width 200", format)
		}
	}
}

func TestRenderClaimsAndAlertsIgnoreWidth(t *testing.T) {
	report := widthFixture()
	report.Claims = []Claim{{TaskID: "62", RunID: "run-1", PID: 10, AgeSeconds: 120, Stale: true}}
	report.Alerts = []Alert{{Level: "warn", Kind: "stale_claim", TaskID: "62", RunID: "run-1", Message: "claim vencido"}}
	var claims, alerts []string
	for _, width := range []int{80, 120, 200} {
		out := renderString(t, report, FormatTable, width)
		claims = append(claims, out[strings.Index(out, "\nCLAIMS"):])
		alerts = append(alerts, out[strings.Index(out, "\nALERTAS"):])
	}
	for i := 1; i < len(claims); i++ {
		if claims[i] != claims[0] {
			t.Fatalf("trecho CLAIMS mudou entre larguras:\n%s\n---\n%s", claims[0], claims[i])
		}
		if alerts[i] != alerts[0] {
			t.Fatalf("trecho ALERTAS mudou entre larguras:\n%s\n---\n%s", alerts[0], alerts[i])
		}
	}
}
