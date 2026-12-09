package report

import (
	"bytes"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/rivo/uniseg"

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

// takeDisplayCells consumes complete grapheme clusters from s until width
// display cells are filled, returning the consumed prefix and the remainder.
func takeDisplayCells(s string, width int) (string, string) {
	if width <= 0 {
		return "", s
	}
	rest := s
	state := -1
	used := 0
	for rest != "" && used < width {
		_, next, clusterWidth, newState := uniseg.FirstGraphemeClusterInString(rest, state)
		if used+clusterWidth > width {
			break
		}
		used += clusterWidth
		rest = next
		state = newState
	}
	return s[:len(s)-len(rest)], rest
}

// wholeGraphemePrefix reports whether prefix ends on a grapheme cluster
// boundary of full.
func wholeGraphemePrefix(prefix, full string) bool {
	if !strings.HasPrefix(full, prefix) {
		return false
	}
	rest := full
	state := -1
	used := 0
	for rest != "" {
		_, next, _, newState := uniseg.FirstGraphemeClusterInString(rest, state)
		used += len(rest) - len(next)
		switch {
		case used == len(prefix):
			return true
		case used > len(prefix):
			return false
		}
		rest = next
		state = newState
	}
	return used == len(prefix)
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

// checkColumnAlignment verifies the non-title cells of a header and a row line,
// returning the remaining title cell.
func checkColumnAlignment(t *testing.T, header, row string, columns []table.Column[Task]) string {
	t.Helper()
	headerRest := header
	rowRest := row
	for _, column := range columns[:len(columns)-1] {
		var headerCell, rowCell string
		headerCell, headerRest = takeDisplayCells(headerRest, column.Width)
		rowCell, rowRest = takeDisplayCells(rowRest, column.Width)
		if got := strings.TrimRight(headerCell, " "); got != column.Header {
			t.Fatalf("coluna %s: header %q", column.Header, got)
		}
		if strings.TrimRight(rowCell, " ") == "" {
			t.Fatalf("coluna %s: célula vazia inesperada", column.Header)
		}
		var sep string
		sep, headerRest = takeDisplayCells(headerRest, 2)
		if sep != "  " {
			t.Fatalf("coluna %s: separador %q", column.Header, sep)
		}
		sep, rowRest = takeDisplayCells(rowRest, 2)
		if sep != "  " {
			t.Fatalf("coluna %s: separador da linha %q", column.Header, sep)
		}
	}
	return rowRest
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
			if got := table.DisplayWidth(line); got != width {
				t.Fatalf("width %d: linha com %d células: %q", width, got, line)
			}
		}
		// Header e linhas devem alinhar as colunas não-título.
		headerRest := lines[0]
		rowRest := lines[1]
		for i, column := range columns[:len(columns)-1] {
			headerCell, rest := takeDisplayCells(headerRest, column.Width)
			headerRest = rest
			rowCell, rest := takeDisplayCells(rowRest, column.Width)
			rowRest = rest
			if got := strings.TrimRight(rowCell, " "); got != column.Value(report.Tasks[0]) {
				t.Fatalf("width %d coluna %s: célula %q", width, column.Header, got)
			}
			if got := strings.TrimRight(headerCell, " "); got != column.Header {
				t.Fatalf("width %d coluna %d: header %q", width, i, got)
			}
			var sep string
			sep, headerRest = takeDisplayCells(headerRest, 2)
			if sep != "  " {
				t.Fatalf("width %d coluna %s: separador %q", width, column.Header, sep)
			}
			sep, rowRest = takeDisplayCells(rowRest, 2)
			if sep != "  " {
				t.Fatalf("width %d coluna %s: separador da linha %q", width, column.Header, sep)
			}
		}
		if !strings.HasSuffix(strings.TrimRight(lines[0], " "), "TÍTULO") {
			t.Fatalf("width %d: título não é a última coluna: %q", width, lines[0])
		}
		if !strings.HasSuffix(strings.TrimRight(lines[1], " "), "…") {
			t.Fatalf("width %d: título longo deveria terminar em elipse: %q", width, lines[1])
		}
		titleCell := rowRest
		if got := table.DisplayWidth(titleCell); got != titleWidth {
			t.Fatalf("width %d: célula do título com %d células, esperado %d", width, got, titleWidth)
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
	// Um título mínimo de 20 células deve permitir opcionais menores mesmo que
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
	columns, titleWidth := taskLayout(report.Tasks, 120)
	titleCell := checkColumnAlignment(t, lines[0], lines[1], columns)
	if !utf8.ValidString(titleCell) {
		t.Fatalf("célula do título inválida: %q", titleCell)
	}
	if got := table.DisplayWidth(titleCell); got != titleWidth {
		t.Fatalf("célula do título com %d células, esperado %d", got, titleWidth)
	}
	if !strings.HasSuffix(strings.TrimRight(titleCell, " "), "…") {
		t.Fatalf("título longo deveria terminar em elipse: %q", titleCell)
	}
}

func TestRenderTableEmojiWidth(t *testing.T) {
	const title = "Proposta: aprovação de comentários não confiáveis por reações 👍👇"
	report := widthFixture()
	report.Tasks = []Task{{
		ID:        "140",
		Status:    "running",
		Title:     title,
		Source:    "github",
		Stage:     "requirements",
		RunID:     "20261209-150951-140-b16ff4",
		CostUSD:   0.0018,
		UpdatedAt: time.Date(2026, 12, 9, 15, 9, 51, 0, time.UTC),
	}}
	if got := table.DisplayWidth(title); got != 66 {
		t.Fatalf("título do sintoma com %d células, esperado 66", got)
	}
	for _, width := range []int{80, 120, 200} {
		lines := taskTableLines(t, renderString(t, report, FormatTable, width))
		if len(lines) != 2 {
			t.Fatalf("width %d: esperava header + tarefa, obtive %d", width, len(lines))
		}
		for _, line := range lines {
			if got := table.DisplayWidth(line); got != width {
				t.Fatalf("width %d: linha com %d células: %q", width, got, line)
			}
			if strings.Contains(line, "\n") {
				t.Fatalf("width %d: quebra interna na linha", width)
			}
		}
		if !strings.HasSuffix(strings.TrimRight(lines[0], " "), "TÍTULO") {
			t.Fatalf("width %d: título não é a última coluna: %q", width, lines[0])
		}
		columns, titleWidth := taskLayout(report.Tasks, width)
		titleCell := checkColumnAlignment(t, lines[0], lines[1], columns)
		trimmed := strings.TrimRight(titleCell, " ")
		if table.DisplayWidth(title) > titleWidth {
			if !strings.HasSuffix(trimmed, "…") {
				t.Fatalf("width %d: título truncado deveria terminar em elipse: %q", width, trimmed)
			}
		} else if strings.HasSuffix(trimmed, "…") {
			t.Fatalf("width %d: título que cabe não deveria ter elipse: %q", width, trimmed)
		}
	}
}

func TestRenderTableEmojiTruncationKeepsGraphemes(t *testing.T) {
	titles := []string{
		strings.Repeat("👍", 200),
		strings.Repeat("👨‍👩‍👧", 50),
		strings.Repeat("e\u0301", 200),
	}
	for _, title := range titles {
		report := widthFixture()
		report.Tasks[0].Title = title
		for _, width := range []int{80, 120} {
			lines := taskTableLines(t, renderString(t, report, FormatTable, width))
			if len(lines) != 2 {
				t.Fatalf("width %d: esperava header + tarefa, obtive %d", width, len(lines))
			}
			for _, line := range lines {
				if got := table.DisplayWidth(line); got != width {
					t.Fatalf("width %d: linha com %d células", width, got)
				}
			}
			columns, _ := taskLayout(report.Tasks, width)
			titleCell := strings.TrimRight(checkColumnAlignment(t, lines[0], lines[1], columns), " ")
			if !utf8.ValidString(titleCell) {
				t.Fatalf("width %d: célula inválida %q", width, titleCell)
			}
			if !strings.HasSuffix(titleCell, "…") {
				t.Fatalf("width %d: título deveria ser truncado: %q", width, titleCell)
			}
			content := strings.TrimSuffix(titleCell, "…")
			if !wholeGraphemePrefix(content, title) {
				t.Fatalf("width %d: cluster cortado no título: %q", width, titleCell)
			}
		}
	}
}

func TestRenderTableTitleBoundaries(t *testing.T) {
	for _, width := range []int{120, 200} {
		report := widthFixture()
		_, titleWidth := taskLayout(report.Tasks, width)

		exact := strings.Repeat("x", titleWidth)
		report.Tasks[0].Title = exact
		lines := taskTableLines(t, renderString(t, report, FormatTable, width))
		if strings.Contains(strings.TrimRight(lines[1], " "), "…") {
			t.Fatalf("width %d: título no limite não deveria ter elipse: %q", width, lines[1])
		}
		if got := table.DisplayWidth(lines[1]); got != width {
			t.Fatalf("width %d: linha com %d células", width, got)
		}

		// Título CJK com largura exata de células.
		cjk := strings.Repeat("漢", titleWidth/2)
		if titleWidth%2 == 1 {
			cjk += "x"
		}
		report.Tasks[0].Title = cjk
		lines = taskTableLines(t, renderString(t, report, FormatTable, width))
		if strings.Contains(strings.TrimRight(lines[1], " "), "…") {
			t.Fatalf("width %d: título CJK no limite não deveria ter elipse: %q", width, lines[1])
		}
		if got := table.DisplayWidth(lines[1]); got != width {
			t.Fatalf("width %d: linha CJK com %d células", width, got)
		}

		report.Tasks[0].Title = strings.Repeat("x", titleWidth+1)
		lines = taskTableLines(t, renderString(t, report, FormatTable, width))
		trimmed := strings.TrimRight(lines[1], " ")
		if !strings.HasSuffix(trimmed, "…") {
			t.Fatalf("width %d: título acima do limite deveria ter elipse: %q", width, lines[1])
		}
		if got := table.DisplayWidth(lines[1]); got != width {
			t.Fatalf("width %d: linha com %d células", width, got)
		}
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
		if got := table.DisplayWidth(lines[0]); got != width {
			t.Fatalf("width %d: header com %d células", width, got)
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
	for _, title := range []string{"título comum", "Proposta: aprovação 👍👇 漢字 👨‍👩‍👧"} {
		report := sampleReport()
		report.Tasks = []Task{{ID: "1", Status: "todo", Title: title}}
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
