package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/state"
)

func TestReportWidthFlag(t *testing.T) {
	cmd := newReportCommand(&rootOptions{})
	flag := cmd.Flags().Lookup("width")
	if flag == nil {
		t.Fatal("flag --width não registrada")
	}
	if flag.DefValue != "0" {
		t.Fatalf("default de --width = %q", flag.DefValue)
	}
	if !strings.Contains(flag.Usage, "largura") {
		t.Fatalf("ajuda de --width = %q", flag.Usage)
	}
}

func TestReportWidthResolution(t *testing.T) {
	var out bytes.Buffer
	t.Setenv("COLUMNS", "137")
	if got := resolveReportWidth(&out, 80); got != 80 {
		t.Fatalf("width explícito = %d", got)
	}
	if got := resolveReportWidth(&out, 0); got != 137 {
		t.Fatalf("width 0 deveria usar COLUMNS = %d", got)
	}
	if got := resolveReportWidth(&out, -1); got != 137 {
		t.Fatalf("width negativo deveria usar COLUMNS = %d", got)
	}
	t.Setenv("COLUMNS", "")
	if got := resolveReportWidth(&out, 0); got != 120 {
		t.Fatalf("fallback deveria ser 120 = %d", got)
	}
}

// reportTaskLines extrai o header e as linhas de tarefa da tabela do report.
func reportTaskLines(t *testing.T, out string) []string {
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
	var taskLines []string
	for _, line := range lines[start+1:] {
		if line == "" || line == "CLAIMS" || line == "ALERTAS" {
			break
		}
		taskLines = append(taskLines, line)
	}
	return taskLines
}

func seedReportRoot(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	store, err := state.Open(filepath.Join(root, ".aiw", "state"))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Put(state.TaskRecord{
		ID:        "62",
		Source:    "github",
		Title:     strings.Repeat("título longo ", 20),
		Status:    "running",
		UpdatedAt: time.Date(2026, 12, 6, 21, 50, 29, 0, time.UTC),
	}); err != nil {
		t.Fatal(err)
	}
	return root
}

func TestReportCommandWidth(t *testing.T) {
	root := seedReportRoot(t)
	// Sem TTY, COLUMNS não deve afetar --width explícito.
	t.Setenv("COLUMNS", "137")
	for _, width := range []int{80, 120, 200} {
		out, err := executeRoot(t, "--root", root, "report", "--width", strconv.Itoa(width))
		if err != nil {
			t.Fatalf("report --width %d falhou: %v\n%s", width, err, out)
		}
		lines := reportTaskLines(t, out)
		if len(lines) != 2 {
			t.Fatalf("width %d: esperava header + tarefa, obtive %d:\n%s", width, len(lines), out)
		}
		for _, line := range lines {
			if got := displayWidth(line); got != width {
				t.Fatalf("width %d: linha com %d células: %q", width, got, line)
			}
		}
	}
}

func TestReportCommandEmojiWidth(t *testing.T) {
	root := seedReportRoot(t)
	store, err := state.Open(filepath.Join(root, ".aiw", "state"))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Put(state.TaskRecord{
		ID:        "140",
		Source:    "github",
		Title:     "Proposta: aprovação de comentários não confiáveis por reações 👍👇 👨‍👩‍👧 漢字",
		Status:    "running",
		UpdatedAt: time.Date(2026, 12, 9, 15, 9, 51, 0, time.UTC),
	}); err != nil {
		t.Fatal(err)
	}
	for _, width := range []int{80, 120} {
		out, err := executeRoot(t, "--root", root, "report", "--width", strconv.Itoa(width))
		if err != nil {
			t.Fatalf("report --width %d falhou: %v\n%s", width, err, out)
		}
		for _, line := range reportTaskLines(t, out) {
			if got := displayWidth(line); got != width {
				t.Fatalf("width %d: linha com %d células: %q", width, got, line)
			}
		}
	}
}

func TestReportCommandWidthFromColumns(t *testing.T) {
	root := seedReportRoot(t)
	t.Setenv("COLUMNS", "137")
	out, err := executeRoot(t, "--root", root, "report")
	if err != nil {
		t.Fatalf("report falhou: %v\n%s", err, out)
	}
	for _, line := range reportTaskLines(t, out) {
		if got := displayWidth(line); got != 137 {
			t.Fatalf("COLUMNS=137: linha com %d células: %q", got, line)
		}
	}

	t.Setenv("COLUMNS", "")
	out, err = executeRoot(t, "--root", root, "report")
	if err != nil {
		t.Fatalf("report falhou: %v\n%s", err, out)
	}
	for _, line := range reportTaskLines(t, out) {
		if got := displayWidth(line); got != 120 {
			t.Fatalf("fallback: linha com %d células: %q", got, line)
		}
	}
}

func TestReportCommandNonTextIgnoresWidth(t *testing.T) {
	root := seedReportRoot(t)
	for _, args := range [][]string{{"report", "--json"}, {"report", "--md"}} {
		base, err := executeRoot(t, append([]string{"--root", root}, args...)...)
		if err != nil {
			t.Fatalf("%v falhou: %v\n%s", args, err, base)
		}
		withWidth, err := executeRoot(t, append(append([]string{"--root", root}, args...), "--width", "80")...)
		if err != nil {
			t.Fatalf("%v --width falhou: %v\n%s", args, err, withWidth)
		}
		// O relatório inclui o horário de geração; ignore essa linha na comparação.
		if stripGeneratedAt(base) != stripGeneratedAt(withWidth) {
			t.Fatalf("%v mudou com --width 80:\nbase:\n%s\ncom width:\n%s", args, base, withWidth)
		}
	}
}

func stripGeneratedAt(out string) string {
	lines := strings.Split(out, "\n")
	var kept []string
	for _, line := range lines {
		if strings.Contains(line, "generated_at") || strings.Contains(line, "Gerado em:") {
			continue
		}
		kept = append(kept, line)
	}
	return strings.Join(kept, "\n")
}

func TestReportRejectsInvalidSource(t *testing.T) {
	root := newFolderProject(t)
	if _, err := executeRoot(t, "--root", root, "report", "--source", "nope", "--json"); err == nil {
		t.Fatal("report --source nope deveria falhar")
	} else if !strings.Contains(err.Error(), `fonte "nope" não existe; o tasks deste root é "folder"`) {
		t.Fatalf("erro = %v", err)
	}
}

func TestReportSourceOptIn(t *testing.T) {
	root := writeCLIConfig(t, `engines:
  fake: {driver: fake}
defaults:
  engine: fake
telemetry:
  provider: noop
tasks:
  driver: folder
  path: ./missing-tasks
codebase:
  path: .
`)
	out, err := executeRoot(t, "--root", root, "report", "--json")
	if err != nil {
		t.Fatalf("report sem --source deveria funcionar offline: %v\n%s", err, out)
	}
	if !strings.Contains(out, `"root"`) {
		t.Fatalf("saída inesperada:\n%s", out)
	}
	if _, err := executeRoot(t, "--root", root, "report", "--source", "folder", "--json"); err == nil {
		t.Fatal("report --source folder deveria falhar com pasta ausente")
	}
	if _, err := executeRoot(t, "--root", root, "report", "--source", "nope", "--json"); err == nil {
		t.Fatal("report --source nope deveria falhar pelo alias")
	} else if !strings.Contains(err.Error(), `fonte "nope" não existe; o tasks deste root é "folder"`) {
		t.Fatalf("erro = %v", err)
	}
}

func TestReportSourceIncludesSnapshot(t *testing.T) {
	root := newFolderProject(t)
	if err := os.WriteFile(filepath.Join(root, "tasks", "001.md"), []byte(sampleTaskMarkdown), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := executeRoot(t, "--root", root, "report", "--source", "folder", "--json")
	if err != nil {
		t.Fatalf("report --source folder: %v\n%s", err, out)
	}
	if !strings.Contains(out, "Tarefa do snapshot") {
		t.Fatalf("snapshot ausente no report:\n%s", out)
	}
	if !strings.Contains(out, `"source": "folder"`) {
		t.Fatalf("fonte do snapshot ausente:\n%s", out)
	}
}
