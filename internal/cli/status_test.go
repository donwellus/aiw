package cli

import (
	"bytes"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/rivo/uniseg"
	"github.com/spf13/cobra"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/pipeline"
	"github.com/donwellus/aiw/internal/source"
	"github.com/donwellus/aiw/internal/state"
)

func TestStatusTitle(t *testing.T) {
	if got := statusTitle("  Uma   tarefa\ncom quebra  "); got != "Uma tarefa com quebra" {
		t.Fatalf("statusTitle = %q", got)
	}
	if got := statusTitle(""); got != "-" {
		t.Fatalf("statusTitle vazio = %q", got)
	}
	long := "12345678901234567890123456789012345678901234567890123456789012345"
	if got := statusTitle(long); got != long {
		t.Fatalf("statusTitle não deveria truncar: %q", got)
	}
}

func TestStatusTableOneLinePerTask(t *testing.T) {
	row := statusRow{
		ID:      "67",
		Status:  "running",
		Stage:   "requirements",
		RunID:   "20261128-163503-67-ba26f3",
		CostUSD: 0.0018,
		Source:  "github",
		PR:      "#62",
		Title:   "Uma tarefa com título longo",
	}
	var out strings.Builder
	renderStatusTable(&out, []statusRow{row}, 200)
	text := out.String()
	lines := strings.Split(strings.TrimSuffix(text, "\n"), "\n")
	if len(lines) != 2 {
		t.Fatalf("esperava header + uma linha por task, obtive %d:\n%s", len(lines), text)
	}
	if !strings.Contains(text, "TÍTULO") || strings.Contains(text, "TÍTULO / DESCRIÇÃO") || strings.Contains(text, "Descrição") {
		t.Fatalf("tabela não deveria mostrar descrição:\n%s", text)
	}
	if !strings.Contains(text, "RUN") || !strings.Contains(text, "ATUALIZADO") || !strings.Contains(text, "PR") {
		t.Fatalf("tabela larga sem colunas opcionais:\n%s", text)
	}
	if strings.Contains(text, "DELIVERY") {
		t.Fatalf("tabela não deveria ter coluna DELIVERY:\n%s", text)
	}
	for _, line := range lines {
		if displayWidth(line) > 200 {
			t.Fatalf("linha excede largura (%d): %q", displayWidth(line), line)
		}
	}

	var narrow strings.Builder
	renderStatusTable(&narrow, []statusRow{row}, 80)
	narrowLines := strings.Split(strings.TrimSuffix(narrow.String(), "\n"), "\n")
	if len(narrowLines) != 2 {
		t.Fatalf("tabela estreita deveria manter uma linha por task:\n%s", narrow.String())
	}
	if strings.Contains(narrow.String(), "ATUALIZADO") {
		t.Fatalf("tabela estreita não deveria ter ATUALIZADO:\n%s", narrow.String())
	}
	if !strings.Contains(narrow.String(), "TÍTULO") || strings.Contains(narrow.String(), "TÍTULO / DESCRIÇÃO") || strings.Contains(narrow.String(), " — ") {
		t.Fatalf("tabela estreita deveria mostrar só título:\n%s", narrow.String())
	}
}

func TestStatusRowsUseRecordTitleWithoutRun(t *testing.T) {
	rows := statusRowsFromTasks([]state.TaskRecord{{
		ID:     "73",
		Source: "github",
		Title:  "Fase 3",
		Status: "blocked",
	}}, nil)
	if len(rows) != 1 || rows[0].Title != "Fase 3" {
		t.Fatalf("rows = %+v", rows)
	}
}

func TestStatusRowsShowAllDependencies(t *testing.T) {
	rows := statusRowsFromTasks([]state.TaskRecord{{
		ID:        "75",
		Source:    "github",
		Title:     "Fase 5",
		Status:    "blocked",
		DependsOn: []string{"#72", "73", "72"},
	}}, nil)
	if len(rows) != 1 || rows[0].DependsOn != "72,73" {
		t.Fatalf("rows = %+v", rows)
	}
	rows = statusRowsFromTasks([]state.TaskRecord{{
		ID:        "legacy",
		Source:    "github",
		Title:     "Bloqueada antiga",
		Status:    "blocked",
		BlockedBy: []string{"72"},
	}}, nil)
	if len(rows) != 1 || rows[0].DependsOn != "72" {
		t.Fatalf("rows = %+v", rows)
	}
	runs := map[string]*pipeline.RunState{
		"run-79": {ID: "run-79", Task: source.Task{DependsOn: []string{"74"}}},
	}
	rows = statusRowsFromTasks([]state.TaskRecord{{
		ID:     "79",
		Source: "github",
		Title:  "Header",
		Status: "running",
		RunID:  "run-79",
	}}, runs)
	if len(rows) != 1 || rows[0].DependsOn != "74" {
		t.Fatalf("rows = %+v", rows)
	}
	rows = statusRowsFromTasks([]state.TaskRecord{{ID: "6", Source: "github", Title: "Sem deps", Status: "paused"}}, nil)
	if len(rows) != 1 || rows[0].DependsOn != "-" {
		t.Fatalf("rows = %+v", rows)
	}
}

func TestStatusTableDependencyColumn(t *testing.T) {
	row := statusRow{
		ID:        "75",
		Status:    "blocked",
		Stage:     "-",
		DependsOn: "72,73,74",
		Title:     "Fase 5",
	}
	var wide strings.Builder
	renderStatusTable(&wide, []statusRow{row}, 200)
	if !strings.Contains(wide.String(), "DEPS") || !strings.Contains(wide.String(), "72,73,74") {
		t.Fatalf("tabela larga sem DEPS:\n%s", wide.String())
	}

	var narrow strings.Builder
	renderStatusTable(&narrow, []statusRow{row}, 80)
	if strings.Contains(narrow.String(), "DEPS") {
		t.Fatalf("tabela estreita não deveria ter DEPS:\n%s", narrow.String())
	}

	var withoutDeps strings.Builder
	renderStatusTable(&withoutDeps, []statusRow{{ID: "6", Status: "paused", Stage: "-", DependsOn: "-", Title: "Sem deps"}}, 200)
	if strings.Contains(withoutDeps.String(), "DEPS") {
		t.Fatalf("sem dependências não deveria ter DEPS:\n%s", withoutDeps.String())
	}
}

func TestFormatStatusStage(t *testing.T) {
	cases := []struct {
		stage    string
		delivery string
		want     string
	}{
		{"deliver", "waiting_ci", "deliver:waiting_ci"},
		{"deliver", "paused", "deliver:paused"},
		{"deliver", "resolving_conflict", "deliver:resolving_conflict"},
		{"deliver", "-", "deliver"},
		{"requirements", "-", "requirements"},
		{"-", "waiting_ci", "deliver:waiting_ci"},
		{"test", "remediating", "test:remediating"},
	}
	for _, tc := range cases {
		got := formatStatusStage(statusRow{Stage: tc.stage, Delivery: tc.delivery})
		if got != tc.want {
			t.Fatalf("formatStatusStage(%q, %q) = %q, esperado %q", tc.stage, tc.delivery, got, tc.want)
		}
	}
}

func TestStatusTableShowsCompactDelivery(t *testing.T) {
	row := statusRow{
		ID:       "95",
		Status:   "running",
		Stage:    "deliver",
		Delivery: "waiting_ci",
		Title:    "Provider",
	}
	var out strings.Builder
	renderStatusTable(&out, []statusRow{row}, 200)
	text := out.String()
	if !strings.Contains(text, "deliver:waiting_ci") {
		t.Fatalf("delivery não foi concatenado:\n%s", text)
	}
	if strings.Contains(text, "DELIVERY") {
		t.Fatalf("coluna DELIVERY ainda presente:\n%s", text)
	}
}

func TestStatusTableTruncatesLongText(t *testing.T) {
	row := statusRow{ID: "1", Status: "running", Stage: "test", Title: strings.Repeat("x", 200)}
	var out strings.Builder
	renderStatusTable(&out, []statusRow{row}, 80)
	lines := strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
	if len(lines) != 2 {
		t.Fatalf("linha não deveria quebrar:\n%s", out.String())
	}
	if !strings.HasSuffix(strings.TrimRight(lines[1], " "), "…") {
		t.Fatalf("texto longo deveria terminar em elipse: %q", lines[1])
	}
	if got := displayWidth(lines[1]); got != 80 {
		t.Fatalf("linha truncada deveria preencher exatamente 80 células, tem %d: %q", got, lines[1])
	}
}

// takeDisplayCells consome graphemes de s até completar width células.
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

// wholeGraphemePrefix informa se prefix termina numa fronteira de grapheme de full.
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

func TestStatusTableEmojiWidth(t *testing.T) {
	titles := []string{
		strings.Repeat("👨‍👩‍👧", 60),
		strings.Repeat("漢字", 80),
		strings.Repeat("👨‍👩‍👧漢", 40),
	}
	for _, title := range titles {
		row := statusRow{ID: "140", Status: "running", Stage: "implement", CostUSD: 0.0018, Title: title}
		for _, width := range []int{120, 200} {
			var out strings.Builder
			renderStatusTable(&out, []statusRow{row}, width)
			lines := strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
			if len(lines) != 2 {
				t.Fatalf("width %d: esperava header + uma linha por task, obtive %d:\n%s", width, len(lines), out.String())
			}
			for _, line := range lines {
				if got := displayWidth(line); got > width {
					t.Fatalf("width %d: linha com %d células (wrap): %q", width, got, line)
				}
			}
			columns, titleWidth := statusLayout([]statusRow{row}, width)
			headerRest := lines[0]
			rowRest := lines[1]
			for _, column := range columns[:len(columns)-1] {
				headerCell, rest := takeDisplayCells(headerRest, column.Width)
				headerRest = rest
				rowCell, rest := takeDisplayCells(rowRest, column.Width)
				rowRest = rest
				if got := strings.TrimRight(headerCell, " "); got != column.Header {
					t.Fatalf("width %d coluna %s: header %q", width, column.Header, got)
				}
				if got := strings.TrimRight(rowCell, " "); got != column.Value(row) {
					t.Fatalf("width %d coluna %s: célula %q", width, column.Header, got)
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
			if got := strings.TrimRight(headerRest, " "); got != "TÍTULO" {
				t.Fatalf("width %d: header do título %q", width, got)
			}
			if !utf8.ValidString(rowRest) {
				t.Fatalf("width %d: célula do título inválida %q", width, rowRest)
			}
			if got := displayWidth(rowRest); got > titleWidth {
				t.Fatalf("width %d: célula do título com %d células, máximo %d", width, got, titleWidth)
			}
			trimmed := strings.TrimRight(rowRest, " ")
			if !strings.HasSuffix(trimmed, "…") {
				t.Fatalf("width %d: título longo deveria ser truncado: %q", width, trimmed)
			}
			if !wholeGraphemePrefix(strings.TrimSuffix(trimmed, "…"), statusTitle(title)) {
				t.Fatalf("width %d: cluster cortado no título: %q", width, trimmed)
			}
			if displayWidth(rowRest) == titleWidth {
				if got := displayWidth(lines[1]); got != width {
					t.Fatalf("width %d: linha que preenche o título deveria ter %d células, tem %d", width, width, got)
				}
			}
		}
	}
}

func TestTruncateStatusText(t *testing.T) {
	if got := truncateStatusText("uma descrição longa", 10); displayWidth(got) != 10 || !strings.HasSuffix(got, "…") {
		t.Fatalf("truncate = %q", got)
	}
	if got := truncateStatusText("curta", 10); got != "curta" {
		t.Fatalf("texto curto alterado: %q", got)
	}
	cases := []struct {
		value string
		width int
		want  string
	}{
		{"👍👍👍", 5, "👍👍…"},
		{"漢字漢字", 5, "漢字…"},
		{strings.Repeat("👨‍👩‍👧", 3), 5, strings.Repeat("👨‍👩‍👧", 2) + "…"},
		{"e\u0301e\u0301e\u0301", 2, "e\u0301…"},
		{"👍", 1, "…"},
	}
	for _, tc := range cases {
		got := truncateStatusText(tc.value, tc.width)
		if got != tc.want {
			t.Fatalf("truncateStatusText(%q, %d) = %q, esperado %q", tc.value, tc.width, got, tc.want)
		}
		if !utf8.ValidString(got) {
			t.Fatalf("truncateStatusText(%q, %d) inválido = %q", tc.value, tc.width, got)
		}
		if width := displayWidth(got); width > tc.width {
			t.Fatalf("truncateStatusText(%q, %d) = %q com %d células", tc.value, tc.width, got, width)
		}
	}
}

func TestPadStatus(t *testing.T) {
	cases := []struct {
		value string
		width int
		want  string
	}{
		{"ab", 5, "ab   "},
		{"ação", 6, "ação  "},
		{"abcdef", 5, "abcdef"},
		{"👍", 4, "👍  "},
		{"漢字", 6, "漢字  "},
		{"👨‍👩‍👧", 4, "👨‍👩‍👧  "},
		{"e\u0301", 2, "e\u0301 "},
		{"👍", 1, "👍"},
	}
	for _, tc := range cases {
		got := padStatus(tc.value, tc.width)
		if got != tc.want {
			t.Fatalf("padStatus(%q, %d) = %q, esperado %q", tc.value, tc.width, got, tc.want)
		}
		if displayWidth(tc.value) < tc.width && displayWidth(got) != tc.width {
			t.Fatalf("padStatus(%q, %d) tem %d células", tc.value, tc.width, displayWidth(got))
		}
	}
}

func TestTerminalWidthFromColumns(t *testing.T) {
	t.Setenv("COLUMNS", "137")
	var out bytes.Buffer
	if got := terminalWidth(&out); got != 137 {
		t.Fatalf("terminalWidth = %d", got)
	}
}

func TestShowActiveIncludesNeedsApproval(t *testing.T) {
	cfg := &config.Config{Root: t.TempDir()}
	store, err := state.Open(cfg.StateDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Put(state.TaskRecord{Source: "github", ID: "88", Title: "Externa", Status: "needs_approval", Author: "externo", ApprovalReason: "exige aprovação"}); err != nil {
		t.Fatal(err)
	}
	cmd := &cobra.Command{}
	var out bytes.Buffer
	cmd.SetOut(&out)
	if err := showActive(cmd, cfg, store, 300); err != nil {
		t.Fatal(err)
	}
	text := out.String()
	if !strings.Contains(text, "needs_approval") || !strings.Contains(text, "externo") {
		t.Fatalf("status não exibiu needs_approval/autor:\n%s", text)
	}
}

func TestStatusRowsIncludeAuthorAndReason(t *testing.T) {
	rows := statusRowsFromTasks([]state.TaskRecord{{
		ID:             "88",
		Source:         "github",
		Title:          "Externa",
		Status:         "needs_approval",
		Author:         "externo",
		ApprovalReason: "exige aprovação",
	}}, nil)
	if len(rows) != 1 || rows[0].Author != "externo" || rows[0].ApprovalReason != "exige aprovação" {
		t.Fatalf("rows = %+v", rows)
	}
}

func TestShowActiveIncludesWaitingNetwork(t *testing.T) {
	cfg := &config.Config{Root: t.TempDir()}
	store, err := state.Open(cfg.StateDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Put(state.TaskRecord{Source: "folder", ID: "1", Status: "waiting_network", RunID: "run-1", Title: "Rede"}); err != nil {
		t.Fatal(err)
	}
	cmd := &cobra.Command{}
	var out bytes.Buffer
	cmd.SetOut(&out)
	if err := showActive(cmd, cfg, store, 120); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "waiting_network") {
		t.Fatalf("saída sem waiting_network:\n%s", out.String())
	}
}

func TestShowActiveIncludesFailed(t *testing.T) {
	cfg := &config.Config{Root: t.TempDir()}
	store, err := state.Open(cfg.StateDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := pipeline.SaveRun(cfg, &pipeline.RunState{
		ID:     "run-failed",
		Status: "failed",
		Stage:  "implement",
		Error:  "falha simulada",
		Task:   source.Task{Source: "folder", ExternalID: "101", Title: "Falhou"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.Put(state.TaskRecord{Source: "folder", ID: "101", Status: "failed", RunID: "run-failed", Title: "Falhou"}); err != nil {
		t.Fatal(err)
	}
	cmd := &cobra.Command{}
	var out bytes.Buffer
	cmd.SetOut(&out)
	if err := showActive(cmd, cfg, store, 300); err != nil {
		t.Fatal(err)
	}
	text := out.String()
	for _, want := range []string{"101", "failed", "implement", "falha simulada", "run-failed", "ERRO"} {
		if !strings.Contains(text, want) {
			t.Fatalf("status não exibiu %q:\n%s", want, text)
		}
	}
}

func TestStatusRowsShowRunError(t *testing.T) {
	rows := statusRowsFromTasks([]state.TaskRecord{{
		ID:     "101",
		Source: "folder",
		Status: "failed",
		RunID:  "run-failed",
	}}, map[string]*pipeline.RunState{
		"run-failed": {ID: "run-failed", Status: "failed", Stage: "implement", Error: "falha simulada"},
	})
	if len(rows) != 1 || rows[0].Error != "falha simulada" {
		t.Fatalf("rows = %+v", rows)
	}
	var out strings.Builder
	renderStatusTable(&out, rows, 300)
	if !strings.Contains(out.String(), "ERRO") || !strings.Contains(out.String(), "falha simulada") {
		t.Fatalf("tabela sem coluna/erro:\n%s", out.String())
	}

	withoutError := statusRowsFromTasks([]state.TaskRecord{{
		ID:     "102",
		Source: "folder",
		Status: "failed",
		RunID:  "run-failed",
	}}, map[string]*pipeline.RunState{
		"run-failed": {ID: "run-failed", Status: "failed", Stage: "implement"},
	})
	var control strings.Builder
	renderStatusTable(&control, withoutError, 300)
	if strings.Contains(control.String(), "ERRO") {
		t.Fatalf("coluna ERRO apareceu sem erro:\n%s", control.String())
	}
}

func TestShowActiveIncludesBlocked(t *testing.T) {
	cfg := &config.Config{Root: t.TempDir()}
	store, err := state.Open(cfg.StateDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Put(state.TaskRecord{Source: "folder", ID: "102", Status: "blocked", DependsOn: []string{"101"}, Title: "Bloqueada"}); err != nil {
		t.Fatal(err)
	}
	cmd := &cobra.Command{}
	var out bytes.Buffer
	cmd.SetOut(&out)
	if err := showActive(cmd, cfg, store, 300); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "blocked") {
		t.Fatalf("saída sem blocked:\n%s", out.String())
	}
}

func TestShowActiveFailedDisappearsAfterTerminal(t *testing.T) {
	cases := []struct {
		name   string
		status string
	}{
		{name: "succeeded", status: "succeeded"},
		{name: "canceled", status: "canceled"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &config.Config{Root: t.TempDir()}
			store, err := state.Open(cfg.StateDir())
			if err != nil {
				t.Fatal(err)
			}
			if err := store.Put(state.TaskRecord{Source: "folder", ID: "103", Status: "failed", Title: "Falhou"}); err != nil {
				t.Fatal(err)
			}
			cmd := &cobra.Command{}
			var out bytes.Buffer
			cmd.SetOut(&out)
			if err := showActive(cmd, cfg, store, 300); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(out.String(), "103") {
				t.Fatalf("failed ausente da lista ativa:\n%s", out.String())
			}

			if err := store.Put(state.TaskRecord{Source: "folder", ID: "103", Status: tc.status, Title: "Falhou"}); err != nil {
				t.Fatal(err)
			}
			out.Reset()
			if err := showActive(cmd, cfg, store, 300); err != nil {
				t.Fatal(err)
			}
			if strings.Contains(out.String(), "103") {
				t.Fatalf("%s ainda aparece na lista ativa:\n%s", tc.status, out.String())
			}
			if !strings.Contains(out.String(), "nenhuma tarefa em andamento") {
				t.Fatalf("mensagem de lista vazia ausente:\n%s", out.String())
			}
		})
	}
}

func TestStatusDetailNextPoll(t *testing.T) {
	for _, deliveryStatus := range []string{pipeline.DeliveryStatusPRReview, pipeline.DeliveryStatusManualReview} {
		t.Run(deliveryStatus, func(t *testing.T) {
			root := writeCLIConfig(t, doctorCodebaseConfig)
			cfg, err := config.Load(root, "")
			if err != nil {
				t.Fatal(err)
			}
			next := time.Date(2026, 12, 8, 16, 30, 0, 0, time.UTC)
			run := &pipeline.RunState{
				ID:           "run-next-poll-" + deliveryStatus,
				Task:         source.Task{Source: "folder", ExternalID: "poll-" + deliveryStatus, Title: "Poll"},
				Source:       "folder",
				Status:       "paused",
				Stage:        "deliver",
				DeliveryMode: pipeline.DeliveryModePR,
				PRURL:        "https://github.com/owner/repo/pull/1",
				Delivery:     &pipeline.DeliveryState{Status: deliveryStatus, NextPollAt: next},
				Gates:        map[string]string{},
			}
			if err := pipeline.SaveRun(cfg, run); err != nil {
				t.Fatal(err)
			}
			out, err := executeRoot(t, "--root", root, "status", run.ID)
			if err != nil {
				t.Fatalf("status: %v\n%s", err, out)
			}
			if !strings.Contains(out, "próxima passagem: 2026-12-08T16:30:00Z") {
				t.Fatalf("status sem próxima passagem:\n%s", out)
			}
		})
	}
}
