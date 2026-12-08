package reviewers

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// installFakeGH instala um gh falso que registra "$PWD|$*" em um log e executa
// o corpo informado.
func installFakeGH(t *testing.T, body string) (logPath string, dir string) {
	t.Helper()
	dir = t.TempDir()
	logPath = filepath.Join(dir, "gh.log")
	script := "#!/bin/sh\nprintf '%s|%s\\n' \"$PWD\" \"$*\" >> \"$GH_LOG\"\n" + body
	if err := os.WriteFile(filepath.Join(dir, "gh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GH_LOG", logPath)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return logPath, dir
}

func readGHLog(t *testing.T, path string) []string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		t.Fatal(err)
	}
	var lines []string
	for _, line := range strings.Split(string(data), "\n") {
		if strings.TrimSpace(line) != "" {
			lines = append(lines, line)
		}
	}
	return lines
}

func TestGHLogin(t *testing.T) {
	logPath, dir := installFakeGH(t, "echo 'alice'\n")
	login, err := Login(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	if login != "alice" {
		t.Fatalf("login = %q", login)
	}
	lines := readGHLog(t, logPath)
	if len(lines) != 1 || !strings.Contains(lines[0], "|api user --jq .login") {
		t.Fatalf("chamadas = %v", lines)
	}
	if !strings.HasPrefix(lines[0], dir+"|") {
		t.Fatalf("cwd = %q; esperado %q", lines[0], dir)
	}
}

func TestGHHistoryArgs(t *testing.T) {
	logPath, dir := installFakeGH(t, `echo '[{"number":7,"files":[{"path":"a/b.go"}],"reviews":[{"author":{"login":"bob"}}]}]'`+"\n")
	history, err := History(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(history) != 1 || history[0].Number != 7 {
		t.Fatalf("history = %+v", history)
	}
	lines := readGHLog(t, logPath)
	if len(lines) != 1 {
		t.Fatalf("chamadas = %v", lines)
	}
	for _, fragment := range []string{
		"pr list --state merged --limit 100 --json number,author,files,reviews",
	} {
		if !strings.Contains(lines[0], fragment) {
			t.Fatalf("chamada %q não contém %q", lines[0], fragment)
		}
	}
}

func TestGHRequestArgs(t *testing.T) {
	logPath, dir := installFakeGH(t, "exit 0\n")
	if err := Request(context.Background(), dir, "https://github.com/owner/repo/pull/1", []string{"alice", "bob"}); err != nil {
		t.Fatal(err)
	}
	lines := readGHLog(t, logPath)
	if len(lines) != 1 {
		t.Fatalf("chamadas = %v", lines)
	}
	want := "pr edit https://github.com/owner/repo/pull/1 --add-reviewer alice --add-reviewer bob"
	if !strings.Contains(lines[0], "|"+want) {
		t.Fatalf("chamada = %q; esperado %q", lines[0], want)
	}
	if err := Request(context.Background(), dir, "https://github.com/owner/repo/pull/1", nil); err != nil {
		t.Fatal(err)
	}
	if lines := readGHLog(t, logPath); len(lines) != 1 {
		t.Fatalf("lista vazia não deveria chamar gh: %v", lines)
	}
}

func TestGHCommandError(t *testing.T) {
	_, dir := installFakeGH(t, "echo 'sem permissão' >&2\nexit 3\n")
	err := Request(context.Background(), dir, "https://github.com/owner/repo/pull/1", []string{"alice"})
	if err == nil {
		t.Fatal("erro esperado")
	}
	for _, fragment := range []string{"gh pr edit", "sem permissão"} {
		if !strings.Contains(err.Error(), fragment) {
			t.Fatalf("erro %q não contém %q", err, fragment)
		}
	}
}

func TestGHLoginEmpty(t *testing.T) {
	_, dir := installFakeGH(t, "exit 0\n")
	if _, err := Login(context.Background(), dir); err == nil {
		t.Fatal("login vazio deveria falhar")
	}
}
