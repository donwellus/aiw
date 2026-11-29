package source

import (
	"strings"
	"testing"
)

func TestDependencyBlockRoundTrip(t *testing.T) {
	bodies := []string{
		"corpo sem newline",
		"corpo com newline\n",
		"corpo com linhas\n\n",
		"## Seção\n\nconteúdo\n",
	}
	for _, body := range bodies {
		updated := UpsertDependencyBlock(body, []string{"#70", "72", "70"})
		if !strings.Contains(updated, "<!-- aiw:depends-on 70, 72 -->") {
			t.Fatalf("marcador ausente:\n%s", updated)
		}
		got := ParseDependencyMarker(updated)
		if len(got) != 2 || got[0] != "70" || got[1] != "72" {
			t.Fatalf("ParseDependencyMarker = %v", got)
		}
		if stripped := StripManagedDependencyBlock(updated); stripped != body {
			t.Fatalf("strip = %q, esperado %q\n%s", stripped, body, updated)
		}
		replaced := UpsertDependencyBlock(updated, []string{"42"})
		if strings.Count(replaced, dependencyStartMarker) != 1 || ParseDependencyMarker(replaced)[0] != "42" {
			t.Fatalf("bloco não foi substituído:\n%s", replaced)
		}
		cleared := UpsertDependencyBlock(updated, nil)
		if cleared != body {
			t.Fatalf("clear = %q, esperado %q", cleared, body)
		}
	}
}

func TestNormalizeDependencies(t *testing.T) {
	got := NormalizeDependencies([]string{"#70, #72", "72", " folder-1 ", ""})
	want := []string{"70", "72", "folder-1"}
	if len(got) != len(want) {
		t.Fatalf("got = %v", got)
	}
	for index := range want {
		if got[index] != want[index] {
			t.Fatalf("got = %v, esperado %v", got, want)
		}
	}
}
