package prompts

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"text/template"
)

func writePrompt(t *testing.T, dir, name, content string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func hashOf(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}

func TestLoadOverrideAndFallback(t *testing.T) {
	dir := t.TempDir()
	const custom = "CUSTOM-IMPLEMENT-MARKER-7f3a\n"
	writePrompt(t, dir, "implement.md", custom)

	set, warnings, err := Load(dir)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(warnings) != 0 {
		t.Fatalf("warnings inesperados: %+v", warnings)
	}
	sel, ok := set.Selected("implement")
	if !ok {
		t.Fatal("implement ausente")
	}
	if sel.Source != SourceCustom {
		t.Fatalf("source = %q", sel.Source)
	}
	if !strings.Contains(sel.Body, "CUSTOM-IMPLEMENT-MARKER-7f3a") {
		t.Fatalf("body sem marcador: %q", sel.Body)
	}

	architect, ok := set.Selected("architect")
	if !ok {
		t.Fatal("architect ausente")
	}
	if architect.Source != SourceEmbedded {
		t.Fatalf("architect source = %q, esperado embedded", architect.Source)
	}
	embedded, _ := Embedded().Selected("architect")
	if architect.Body != embedded.Body {
		t.Fatal("architect deveria usar o body embedded")
	}

	empty, _, err := Load(t.TempDir())
	if err != nil {
		t.Fatalf("Load vazio: %v", err)
	}
	sel, _ = empty.Selected("implement")
	if sel.Source != SourceEmbedded {
		t.Fatalf("sem custom source = %q", sel.Source)
	}
}

func TestLoadRejectsInvalidAndEmpty(t *testing.T) {
	t.Run("campo inexistente", func(t *testing.T) {
		dir := t.TempDir()
		path := writePrompt(t, dir, "implement.md", "{{ .NaoExiste }}\n")
		_, _, err := Load(dir)
		if err == nil {
			t.Fatal("esperava erro")
		}
		message := err.Error()
		if !strings.Contains(message, path) || !strings.Contains(message, "NaoExiste") {
			t.Fatalf("erro sem caminho/motivo: %v", err)
		}
	})

	t.Run("template inválido", func(t *testing.T) {
		dir := t.TempDir()
		path := writePrompt(t, dir, "review.md", "{{ if .Task.Title }}sem fechamento\n")
		_, _, err := Load(dir)
		if err == nil {
			t.Fatal("esperava erro")
		}
		if !strings.Contains(err.Error(), path) {
			t.Fatalf("erro sem caminho: %v", err)
		}
	})

	t.Run("vazio", func(t *testing.T) {
		dir := t.TempDir()
		path := writePrompt(t, dir, "implement.md", "")
		_, _, err := Load(dir)
		if err == nil {
			t.Fatal("esperava erro")
		}
		if !strings.Contains(err.Error(), "vazio") || !strings.Contains(err.Error(), path) {
			t.Fatalf("erro inesperado: %v", err)
		}
	})

	t.Run("somente whitespace", func(t *testing.T) {
		dir := t.TempDir()
		path := writePrompt(t, dir, "implement.md", "   \n\t\n")
		_, _, err := Load(dir)
		if err == nil {
			t.Fatal("esperava erro")
		}
		if !strings.Contains(err.Error(), "vazio") || !strings.Contains(err.Error(), path) {
			t.Fatalf("erro inesperado: %v", err)
		}
	})
}

func TestLoadValidatesEvalJudgeWithJudgeData(t *testing.T) {
	t.Run("campos de JudgeData são válidos", func(t *testing.T) {
		dir := t.TempDir()
		writePrompt(t, dir, "eval-judge.md", "Tarefa: {{.TaskTitle}}\nSpec: {{.Spec}}\nDiff: {{.Diff}}\nScore.\n")
		if _, _, err := Load(dir); err != nil {
			t.Fatalf("eval-judge com JudgeData deveria ser válido: %v", err)
		}
	})

	t.Run("campos de Data não valem para eval-judge", func(t *testing.T) {
		dir := t.TempDir()
		writePrompt(t, dir, "eval-judge.md", "{{.Task.Title}}\n")
		if _, _, err := Load(dir); err == nil {
			t.Fatal("eval-judge com campo de Data deveria falhar")
		}
	})

	t.Run("campos de JudgeData não valem para estágio", func(t *testing.T) {
		dir := t.TempDir()
		writePrompt(t, dir, "implement.md", "{{.TaskTitle}}\n")
		if _, _, err := Load(dir); err == nil {
			t.Fatal("implement com campo de JudgeData deveria falhar")
		}
	})
}

func TestLoadWarnsUnknownNames(t *testing.T) {
	dir := t.TempDir()
	writePrompt(t, dir, "README.md", "# documentação\n")
	fooPath := writePrompt(t, dir, "foo.md", "# qualquer\n")
	writePrompt(t, dir, "notes.txt", "ignorado\n")

	set, warnings, err := Load(dir)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if set == nil {
		t.Fatal("set nil")
	}
	if len(warnings) != 2 {
		t.Fatalf("warnings = %+v", warnings)
	}
	found := map[string]string{}
	for _, warning := range warnings {
		found[warning.Name] = warning.Path
	}
	if found["README"] != filepath.Join(dir, "README.md") {
		t.Fatalf("warning README ausente: %+v", warnings)
	}
	if found["foo"] != fooPath {
		t.Fatalf("warning foo ausente: %+v", warnings)
	}

	// Um conhecido inválido aborta mesmo com warnings coletados.
	writePrompt(t, dir, "implement.md", "{{ .NaoExiste }}\n")
	_, collected, err := Load(dir)
	if err == nil {
		t.Fatal("implement inválido deveria abortar")
	}
	if len(collected) != 2 {
		t.Fatalf("warnings deveriam ser preservados no erro: %+v", collected)
	}
}

func TestLoadRejectsNonRegularKnownFile(t *testing.T) {
	t.Run("diretório", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.Mkdir(filepath.Join(dir, "implement.md"), 0o755); err != nil {
			t.Fatal(err)
		}
		_, _, err := Load(dir)
		if err == nil || !strings.Contains(err.Error(), "não é arquivo regular") {
			t.Fatalf("err = %v", err)
		}
		if !strings.Contains(err.Error(), filepath.Join(dir, "implement.md")) {
			t.Fatalf("erro sem caminho: %v", err)
		}
	})

	t.Run("symlink", func(t *testing.T) {
		dir := t.TempDir()
		target := writePrompt(t, dir, "target.txt", "conteúdo\n")
		if err := os.Symlink(target, filepath.Join(dir, "implement.md")); err != nil {
			t.Skipf("symlink indisponível: %v", err)
		}
		_, _, err := Load(dir)
		if err == nil || !strings.Contains(err.Error(), "não é arquivo regular") {
			t.Fatalf("err = %v", err)
		}
	})
}

func TestLoadMetadataAndHash(t *testing.T) {
	dir := t.TempDir()
	const custom = "CUSTOM-REVIEW-MARKER\n{{.Task.Title}}\n"
	path := writePrompt(t, dir, "review.md", custom)

	set, _, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	customSel, _ := set.Selected("review")
	if customSel.Source != SourceCustom {
		t.Fatalf("source = %q", customSel.Source)
	}
	if customSel.Path != path {
		t.Fatalf("path = %q, esperado %q", customSel.Path, path)
	}
	if customSel.SHA256 != hashOf(custom) {
		t.Fatalf("sha256 = %q, esperado %q", customSel.SHA256, hashOf(custom))
	}

	embeddedSel, _ := set.Selected("implement")
	raw, err := FS.ReadFile("implement.md")
	if err != nil {
		t.Fatal(err)
	}
	if embeddedSel.Source != SourceEmbedded {
		t.Fatalf("source = %q", embeddedSel.Source)
	}
	if embeddedSel.Path != "embedded:implement.md" {
		t.Fatalf("path = %q", embeddedSel.Path)
	}
	if embeddedSel.SHA256 != hashOf(string(raw)) {
		t.Fatalf("sha256 embedded = %q", embeddedSel.SHA256)
	}
	if embeddedSel.Body != string(raw) {
		t.Fatal("body embedded divergente")
	}
}

func TestSetImmutableAfterLoad(t *testing.T) {
	dir := t.TempDir()
	path := writePrompt(t, dir, "implement.md", "VERSÃO-ANTIGA-MARKER\n")
	set, _, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	before, _ := set.Selected("implement")
	if err := os.WriteFile(path, []byte("VERSÃO-NOVA-MARKER\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	after, _ := set.Selected("implement")
	if after.Body != before.Body {
		t.Fatalf("body mudou: %q -> %q", before.Body, after.Body)
	}
	if after.SHA256 != before.SHA256 {
		t.Fatalf("hash mudou: %q -> %q", before.SHA256, after.SHA256)
	}
	if !strings.Contains(after.Body, "VERSÃO-ANTIGA-MARKER") {
		t.Fatalf("body não preservou o conteúdo do load: %q", after.Body)
	}
}

func TestLoadRejectsNonDirectory(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "not-a-dir")
	if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, _, err := Load(path)
	if err == nil || !strings.Contains(err.Error(), path) || !strings.Contains(err.Error(), "não é um diretório") {
		t.Fatalf("err = %v", err)
	}
}

func TestLoadRejectsUnreadableDir(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignora permissões de diretório")
	}
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
	_, _, err := Load(dir)
	if err == nil {
		t.Fatal("diretório sem leitura deveria falhar")
	}
	if !strings.Contains(err.Error(), dir) {
		t.Fatalf("erro sem caminho: %v", err)
	}
}

func TestCustomReviewPromptWithoutNewFieldsRendersZero(t *testing.T) {
	dir := t.TempDir()
	const custom = "REVIEW {{.Task.Title}} {{.Diff}} {{.ReviewRound}} {{range .Attachments}}{{.}}{{end}}\n"
	writePrompt(t, dir, "review.md", custom)
	set, _, err := Load(dir)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	sel, ok := set.Selected("review")
	if !ok || sel.Source != SourceCustom {
		t.Fatalf("seleção custom inesperada: %+v, %v", sel, ok)
	}
	tmpl, err := template.New("review").Option("missingkey=zero").Parse(sel.Body)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	var rendered strings.Builder
	if err := tmpl.Execute(&rendered, Data{}); err != nil {
		t.Fatalf("Execute com dado zero: %v", err)
	}
	if !strings.HasPrefix(rendered.String(), "REVIEW ") {
		t.Fatalf("renderização inesperada: %q", rendered.String())
	}
}
