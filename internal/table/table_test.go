package table

import (
	"bytes"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestDisplayWidth(t *testing.T) {
	cases := []struct {
		value string
		want  int
	}{
		{"", 0},
		{"abc", 3},
		{"ação", 4},
		{"👍", 2},
		{"👇", 2},
		{"👨‍👩‍👧", 2},
		{"漢字", 4},
		{"e\u0301", 1},
		{"🚀ok", 4},
		{"Proposta: aprovação de comentários não confiáveis por reações 👍👇", 66},
	}
	for _, tc := range cases {
		if got := DisplayWidth(tc.value); got != tc.want {
			t.Fatalf("DisplayWidth(%q) = %d, esperado %d", tc.value, got, tc.want)
		}
	}
}

func TestPad(t *testing.T) {
	cases := []struct {
		value string
		width int
		want  string
	}{
		{"ab", 5, "ab   "},
		{"abcde", 5, "abcde"},
		{"abcdef", 5, "abcdef"},
		{"ação", 6, "ação  "},
		{"👍", 4, "👍  "},
		{"漢字", 6, "漢字  "},
		{"👨‍👩‍👧", 4, "👨‍👩‍👧  "},
		{"e\u0301", 2, "e\u0301 "},
		{"👍", 1, "👍"},
	}
	for _, tc := range cases {
		got := Pad(tc.value, tc.width)
		if got != tc.want {
			t.Fatalf("Pad(%q, %d) = %q, esperado %q", tc.value, tc.width, got, tc.want)
		}
		if DisplayWidth(tc.value) < tc.width && DisplayWidth(got) != tc.width {
			t.Fatalf("Pad(%q, %d) tem %d células, esperado %d", tc.value, tc.width, DisplayWidth(got), tc.width)
		}
	}
}

func TestTruncate(t *testing.T) {
	if got := Truncate("  uma   tarefa\ncom quebra  ", 40); got != "uma tarefa com quebra" {
		t.Fatalf("normalização = %q", got)
	}
	if got := Truncate("   ", 10); got != "-" {
		t.Fatalf("vazio = %q", got)
	}
	if got := Truncate("curta", 10); got != "curta" {
		t.Fatalf("curto = %q", got)
	}
	if got := Truncate("a", 1); got != "a" {
		t.Fatalf("valor que cabe não deveria ser truncado = %q", got)
	}
	if got := Truncate("longo", 1); got != "…" {
		t.Fatalf("width 1 = %q", got)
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
		{"👍👍👍", 4, "👍…"},
		{"👍", 1, "…"},
	}
	for _, tc := range cases {
		got := Truncate(tc.value, tc.width)
		if got != tc.want {
			t.Fatalf("Truncate(%q, %d) = %q, esperado %q", tc.value, tc.width, got, tc.want)
		}
		if !utf8.ValidString(got) {
			t.Fatalf("Truncate(%q, %d) inválido = %q", tc.value, tc.width, got)
		}
		if width := DisplayWidth(got); width > tc.width {
			t.Fatalf("Truncate(%q, %d) = %q com %d células", tc.value, tc.width, got, width)
		}
	}

	got := Truncate(strings.Repeat("🚀ação ", 20), 7)
	if !utf8.ValidString(got) || DisplayWidth(got) != 7 {
		t.Fatalf("truncado multi-byte inválido = %q (%d células)", got, DisplayWidth(got))
	}
}

func TestMeasureColumns(t *testing.T) {
	type row struct{ v string }
	columns := []Column[row]{
		{Header: "ID", Value: func(r row) string { return r.v }},
		{Header: "TÍTULO", Width: 3, Value: func(r row) string { return "abc" }},
	}
	MeasureColumns(columns, []row{{v: "123"}, {v: "12345"}})
	if columns[0].Width != 5 {
		t.Fatalf("ID width = %d", columns[0].Width)
	}
	if columns[1].Width != 6 {
		t.Fatalf("TÍTULO width = %d", columns[1].Width)
	}

	display := []Column[row]{
		{Header: "漢", Value: func(r row) string { return r.v }},
	}
	MeasureColumns(display, []row{{v: "👍"}, {v: "漢字"}})
	if display[0].Width != 4 {
		t.Fatalf("coluna em células = %d, esperado 4", display[0].Width)
	}
}

func TestSelectOptional(t *testing.T) {
	type row struct{}
	essential := []Column[row]{
		{Header: "A", Width: 4, Value: func(row) string { return "" }},
		{Header: "B", Width: 4, Value: func(row) string { return "" }},
	}
	candidates := []Column[row]{
		{Header: "GRANDE", Width: 40, Value: func(row) string { return "" }},
		{Header: "MEDIA", Width: 10, Value: func(row) string { return "" }},
		{Header: "PEQUENA", Width: 3, Value: func(row) string { return "" }},
	}
	// ColumnsWidth(essential) = 4 + 2 + 4 = 10, sempre em células.
	// 60: 10 + 2 + 40 = 52 <= 60-10? -> width 60, min 6 => 60-52=8 >= 6 include GRANDE,
	// then MEDIA 52+2+10=64 -> 60-64=-4 omit, PEQUENA 52+2+3=57 -> 3 < 6 omit.
	selected := SelectOptional(essential, candidates, 60, 6)
	if len(selected) != 3 {
		t.Fatalf("esperava GRANDE incluída, obtive %d colunas", len(selected))
	}
	// width 70: GRANDE 52 (18 remaining), MEDIA 64 (6 remaining) inclui,
	// PEQUENA 67+... = 64+2+3=69 (1 remaining) omite com min 6.
	selected = SelectOptional(essential, candidates, 70, 6)
	if len(selected) != 4 || selected[3].Header != "MEDIA" {
		t.Fatalf("seleção inesperada: %+v", selected)
	}
	// width 80 with min 10: GRANDE 52 -> 28>=10 include; MEDIA 64 -> 16>=10 include;
	// PEQUENA 69 -> 11>=10 include.
	selected = SelectOptional(essential, candidates, 80, 10)
	if len(selected) != 5 || selected[4].Header != "PEQUENA" {
		t.Fatalf("seleção inesperada: %+v", selected)
	}
	// Uma candidata que não cabe não impede a seguinte menor de entrar.
	candidates = []Column[row]{
		{Header: "GRANDE", Width: 100, Value: func(row) string { return "" }},
		{Header: "MIN", Width: 3, Value: func(row) string { return "" }},
	}
	selected = SelectOptional(essential, candidates, 60, 6)
	if len(selected) != 3 || selected[2].Header != "MIN" {
		t.Fatalf("candidata menor deveria entrar: %+v", selected)
	}
	// Separadores continuam custando 2 células ASCII cada.
	if got := ColumnsWidth(selected); got != 4+2+4+2+3 {
		t.Fatalf("ColumnsWidth = %d", got)
	}
}

func TestPrintLine(t *testing.T) {
	var out bytes.Buffer
	PrintLine(&out, []string{"ab", "cd"}, []int{4, 3}, false)
	if got := out.String(); got != "ab    cd\n" {
		t.Fatalf("padLast=false = %q", got)
	}

	out.Reset()
	PrintLine(&out, []string{"ab", "cd"}, []int{4, 3}, true)
	if got := out.String(); got != "ab    cd \n" {
		t.Fatalf("padLast=true = %q", got)
	}
	if DisplayWidth(strings.TrimSuffix(out.String(), "\n")) != 9 {
		t.Fatalf("linha deveria ter 9 células: %q", out.String())
	}

	out.Reset()
	PrintLine(&out, []string{"👍", "漢"}, []int{4, 4}, true)
	if got := out.String(); got != "👍    漢  \n" {
		t.Fatalf("padLast=true emoji = %q", got)
	}
	if width := DisplayWidth(strings.TrimSuffix(out.String(), "\n")); width != 10 {
		t.Fatalf("linha emoji deveria ter 10 células, tem %d: %q", width, out.String())
	}

	out.Reset()
	PrintLine(&out, []string{"👍", "漢"}, []int{4, 4}, false)
	if got := out.String(); got != "👍    漢\n" {
		t.Fatalf("padLast=false emoji = %q", got)
	}
	if width := DisplayWidth(strings.TrimSuffix(out.String(), "\n")); width != 8 {
		t.Fatalf("linha emoji sem pad deveria ter 8 células, tem %d: %q", width, out.String())
	}
}
