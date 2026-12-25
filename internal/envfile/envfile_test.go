package envfile

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestNormalizePath(t *testing.T) {
	okCases := map[string]string{
		"":           "",
		"   ":        "",
		".aiw/env":   ".aiw/env",
		"./.aiw/env": ".aiw/env",
		"a/../env":   "env",
		"sub/./file": "sub/file",
	}
	for input, want := range okCases {
		got, err := NormalizePath(input)
		if err != nil {
			t.Fatalf("NormalizePath(%q): %v", input, err)
		}
		if got != want {
			t.Fatalf("NormalizePath(%q) = %q, esperado %q", input, got, want)
		}
	}
	for _, input := range []string{"/etc/env", "../fora", "a/../../fora", "."} {
		if _, err := NormalizePath(input); err == nil {
			t.Fatalf("NormalizePath(%q) deveria falhar", input)
		} else if !errors.Is(err, ErrEnvFile) {
			t.Fatalf("erro de %q deveria ser ErrEnvFile: %v", input, err)
		}
	}
}

func TestParseFormatAndLiteralValues(t *testing.T) {
	content := "\n   \n# comentário\n  # comentário com espaço\nA=1\r\n" +
		"B=valor com = sinal, 'aspas' e \"duplas\" $HOME # meio  \r\n" +
		"  C  =  mantém espaços  \n" +
		"D=\n" +
		"E=primeira\nE=segunda\n" +
		"F=sem newline"
	snap, err := Parse(".aiw/env", []byte(content))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	wants := map[string]string{
		"A": "1",
		"B": `valor com = sinal, 'aspas' e "duplas" $HOME # meio  `,
		"C": "  mantém espaços  ",
		"D": "",
		"E": "segunda",
		"F": "sem newline",
	}
	for key, want := range wants {
		got, ok := snap.Lookup(key)
		if !ok || got != want {
			t.Fatalf("Lookup(%q) = %q, %v; esperado %q", key, got, ok, want)
		}
	}
	if got := snap.Names(); !reflect.DeepEqual(got, []string{"A", "B", "C", "D", "E", "F"}) {
		t.Fatalf("Names = %v", got)
	}
	// Cópia: mutar o resultado de Names não afeta o snapshot.
	names := snap.Names()
	names[0] = "ALTERADO"
	if snap.Names()[0] != "A" {
		t.Fatal("Names deveria devolver cópia")
	}
	if snap.Len() != 6 || snap.RelPath != ".aiw/env" {
		t.Fatalf("snapshot = %+v len=%d", snap, snap.Len())
	}
}

func TestParseErrorsNeverLeakValue(t *testing.T) {
	const secret = "SEGREDO_SENTINELA_123"
	cases := []struct {
		name    string
		content string
		line    int
		key     string
	}{
		{name: "linha sem igual", content: "OK=1\n" + secret + "\n", line: 2},
		{name: "chave inválida", content: "OK=1\nBAD KEY=" + secret + "\n", line: 2, key: "BAD KEY"},
		{name: "chave vazia", content: "=" + secret + "\n", line: 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Parse(".aiw/env", []byte(tc.content))
			if err == nil {
				t.Fatal("esperava erro de sintaxe")
			}
			if !errors.Is(err, ErrEnvFile) {
				t.Fatalf("erro deveria ser ErrEnvFile: %v", err)
			}
			var envErr *Error
			if !errors.As(err, &envErr) || envErr.Kind != KindSyntax {
				t.Fatalf("erro = %#v", err)
			}
			if envErr.Line != tc.line || envErr.Key != tc.key {
				t.Fatalf("Line=%d Key=%q; esperado %d/%q", envErr.Line, envErr.Key, tc.line, tc.key)
			}
			msg := err.Error()
			if strings.Contains(msg, secret) {
				t.Fatalf("mensagem vazou valor: %q", msg)
			}
			if !strings.Contains(msg, ".aiw/env") || !strings.Contains(msg, "linha") && !strings.Contains(msg, ":") {
				t.Fatalf("mensagem sem caminho/linha: %q", msg)
			}
		})
	}
}

func TestLoadMissingAndReadError(t *testing.T) {
	root := t.TempDir()
	_, err := Load(root, ".aiw/env")
	if err == nil || !errors.Is(err, ErrEnvFile) {
		t.Fatalf("erro = %v", err)
	}
	var envErr *Error
	if !errors.As(err, &envErr) || envErr.Kind != KindNotFound || envErr.Path != ".aiw/env" {
		t.Fatalf("erro = %#v", envErr)
	}
	if !strings.Contains(err.Error(), ".aiw/env") || !strings.Contains(err.Error(), "não encontrado") {
		t.Fatalf("mensagem = %q", err.Error())
	}

	// Diretório no lugar de arquivo produz erro de leitura sem conteúdo.
	if err := os.MkdirAll(filepath.Join(root, ".aiw", "env"), 0o755); err != nil {
		t.Fatal(err)
	}
	_, err = Load(root, ".aiw/env")
	if err == nil {
		t.Fatal("esperava erro de leitura")
	}
	if errors.As(err, &envErr) && envErr.Kind != KindRead {
		t.Fatalf("Kind = %s, esperado read", envErr.Kind)
	}
}

func TestMergeEnvPrecedenceAndDedupe(t *testing.T) {
	snap, err := Parse(".aiw/env", []byte("CHAVE=arquivo\nNOVA=1\nOUTRA=2\n"))
	if err != nil {
		t.Fatal(err)
	}
	base := []string{
		"CHAVE=herdado",
		"HERDADA=mantida",
		"SEMIGUAL",
		"CHAVE=duplicada",
	}
	got := MergeEnv(base, snap)
	if base[0] != "CHAVE=herdado" {
		t.Fatal("MergeEnv mutou base")
	}
	counts := map[string]int{}
	values := map[string]string{}
	for _, item := range got {
		key := item
		value := ""
		if idx := strings.Index(item, "="); idx >= 0 {
			key = item[:idx]
			value = item[idx+1:]
		}
		counts[key]++
		values[key] = value
	}
	for key, count := range counts {
		if count != 1 {
			t.Fatalf("chave %q duplicada: %v", key, got)
		}
	}
	if values["CHAVE"] != "arquivo" {
		t.Fatalf("CHAVE = %q, esperado arquivo", values["CHAVE"])
	}
	if values["HERDADA"] != "mantida" || values["SEMIGUAL"] != "" {
		t.Fatalf("herdadas perdidas: %v", got)
	}
	if values["NOVA"] != "1" || values["OUTRA"] != "2" {
		t.Fatalf("variáveis do arquivo ausentes: %v", got)
	}
	// Primeira posição preservada para CHAVE.
	if !strings.HasPrefix(got[0], "CHAVE=arquivo") {
		t.Fatalf("posição de CHAVE mudou: %v", got)
	}
}

func TestSnapshotIsImmutableAfterFileEdit(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, ".aiw", "env")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("VALOR=antigo\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	snap, err := Load(root, ".aiw/env")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("VALOR=novo\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, _ := snap.Lookup("VALOR"); got != "antigo" {
		t.Fatalf("snapshot mudou após edição: %q", got)
	}
}

func TestMergeNilSnapshotCopiesBase(t *testing.T) {
	base := []string{"A=1"}
	got := MergeEnv(base, nil)
	got[0] = "A=2"
	if base[0] != "A=1" {
		t.Fatal("MergeEnv nil deveria devolver cópia")
	}
}
