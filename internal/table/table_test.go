package table

import (
	"bytes"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestRuneLen(t *testing.T) {
	cases := []struct {
		value string
		want  int
	}{
		{"", 0},
		{"abc", 3},
		{"ação", 4},
		{"🚀ok", 3},
	}
	for _, tc := range cases {
		if got := RuneLen(tc.value); got != tc.want {
			t.Fatalf("RuneLen(%q) = %d, esperado %d", tc.value, got, tc.want)
		}
	}
}

func TestPad(t *testing.T) {
	if got := Pad("ab", 5); got != "ab   " {
		t.Fatalf("Pad curto = %q", got)
	}
	if got := Pad("abcde", 5); got != "abcde" {
		t.Fatalf("Pad igual = %q", got)
	}
	if got := Pad("abcdef", 5); got != "abcdef" {
		t.Fatalf("Pad não deveria cortar: %q", got)
	}
	if got := Pad("ação", 6); got != "ação  " {
		t.Fatalf("Pad runas = %q", got)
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
	got := Truncate("uma descrição longa", 10)
	if RuneLen(got) != 10 || !strings.HasSuffix(got, "…") {
		t.Fatalf("truncado = %q (%d runas)", got, RuneLen(got))
	}
	if got := Truncate("longo", 1); got != "…" {
		t.Fatalf("width 1 = %q", got)
	}
	got = Truncate(strings.Repeat("🚀ação ", 20), 7)
	if !utf8.ValidString(got) || RuneLen(got) != 7 {
		t.Fatalf("truncado multi-byte inválido = %q", got)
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
	// ColumnsWidth(essential) = 4 + 2 + 4 = 10.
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
	if RuneLen(strings.TrimSuffix(out.String(), "\n")) != 9 {
		t.Fatalf("linha deveria ter 9 runas: %q", out.String())
	}
}
