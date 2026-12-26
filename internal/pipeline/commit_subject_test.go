package pipeline

import (
	"strings"
	"testing"
)

func TestNormalizeCommitSubject(t *testing.T) {
	t.Parallel()
	valid := []struct {
		name string
		raw  string
		want string
	}{
		{name: "simples", raw: "fix(review): ajuste", want: "fix(review): ajuste"},
		{name: "trim", raw: "  feat: algo  ", want: "feat: algo"},
		{name: "72 runas", raw: strings.Repeat("á", 72), want: strings.Repeat("á", 72)},
		{name: "unicode", raw: "fix(ç): ação", want: "fix(ç): ação"},
	}
	for _, tc := range valid {
		t.Run(tc.name, func(t *testing.T) {
			got, failure := normalizeCommitSubject(tc.raw)
			if !failure.ok() {
				t.Fatalf("failure = %+v", failure)
			}
			if got != tc.want {
				t.Fatalf("assunto = %q; esperado %q", got, tc.want)
			}
		})
	}

	invalid := []struct {
		name   string
		raw    string
		reason string
	}{
		{name: "vazio", raw: "", reason: "empty"},
		{name: "apenas espaços", raw: "   ", reason: "empty"},
		{name: "73 runas", raw: strings.Repeat("á", 73), reason: "too_long"},
		{name: "aiw", raw: "aiw: feat: x", reason: "aiw_prefix"},
		{name: "AIW", raw: "AIW: feat: x", reason: "aiw_prefix"},
		{name: "Aiw", raw: "Aiw: feat: x", reason: "aiw_prefix"},
		{name: "nova linha", raw: "a\nb", reason: "multiline"},
		{name: "CR", raw: "a\rb", reason: "multiline"},
		{name: "NUL", raw: "a\x00b", reason: "multiline"},
	}
	for _, tc := range invalid {
		t.Run(tc.name, func(t *testing.T) {
			got, failure := normalizeCommitSubject(tc.raw)
			if failure.ok() || failure.Reason != tc.reason {
				t.Fatalf("failure = %+v; esperado %q (assunto %q)", failure, tc.reason, got)
			}
		})
	}
}

func TestHasAIWPrefix(t *testing.T) {
	t.Parallel()
	for _, value := range []string{"aiw: x", "AIW: x", "  Aiw: x  "} {
		if !hasAIWPrefix(value) {
			t.Fatalf("%q deveria ter prefixo aiw:", value)
		}
	}
	for _, value := range []string{"", "feat: x", "x aiw: y", "aiw"} {
		if hasAIWPrefix(value) {
			t.Fatalf("%q não deveria ter prefixo aiw:", value)
		}
	}
}
