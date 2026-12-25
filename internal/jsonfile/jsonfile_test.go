package jsonfile

import (
	"bytes"
	"encoding/json"
	"testing"
)

func TestEnsureTrailingNewline(t *testing.T) {
	cases := []struct {
		name string
		in   []byte
		want []byte
	}{
		{name: "vazio", in: nil, want: []byte("\n")},
		{name: "sem quebra", in: []byte(`{"a":1}`), want: []byte("{\"a\":1}\n")},
		{name: "com quebra", in: []byte("{\"a\":1}\n"), want: []byte("{\"a\":1}\n")},
		{name: "duas quebras preservadas", in: []byte("{\"a\":1}\n\n"), want: []byte("{\"a\":1}\n\n")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := EnsureTrailingNewline(append([]byte(nil), tc.in...)); !bytes.Equal(got, tc.want) {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestMarshalAndMarshalIndentEndWithSingleNewline(t *testing.T) {
	value := map[string]any{"title": "fix(scope): descrição", "labels": []string{"bug"}}

	compact, err := Marshal(value)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	if !bytes.HasSuffix(compact, []byte("\n")) || bytes.HasSuffix(compact, []byte("\n\n")) {
		t.Fatalf("Marshal sem exatamente uma quebra final: %q", compact)
	}
	var compactRoundTrip map[string]any
	if err := json.Unmarshal(compact, &compactRoundTrip); err != nil {
		t.Fatalf("JSON compacto inválido: %v", err)
	}
	if compactRoundTrip["title"] != value["title"] {
		t.Fatalf("conteúdo alterado: %+v", compactRoundTrip)
	}

	indented, err := MarshalIndent(value, "", "  ")
	if err != nil {
		t.Fatalf("MarshalIndent: %v", err)
	}
	if !bytes.HasSuffix(indented, []byte("\n")) || bytes.HasSuffix(indented, []byte("\n\n")) {
		t.Fatalf("MarshalIndent sem exatamente uma quebra final: %q", indented)
	}
	withoutNewline := bytes.TrimSuffix(indented, []byte("\n"))
	var canonical, raw map[string]any
	if err := json.Unmarshal(withoutNewline, &canonical); err != nil {
		t.Fatalf("JSON indentado inválido: %v", err)
	}
	if err := json.Unmarshal(compact, &raw); err != nil {
		t.Fatalf("JSON compacto inválido: %v", err)
	}
	if len(canonical) != len(raw) || canonical["title"] != raw["title"] {
		t.Fatalf("conteúdo divergente entre compacto e indentado: %+v vs %+v", canonical, raw)
	}
}
