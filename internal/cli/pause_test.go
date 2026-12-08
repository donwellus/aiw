package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/donwellus/aiw/internal/pause"
)

func executeRoot(t *testing.T, args ...string) (string, error) {
	t.Helper()
	stdout, _, err := executeRootStreams(t, args...)
	return stdout, err
}

func executeRootStreams(t *testing.T, args ...string) (string, string, error) {
	t.Helper()
	root := NewRoot()
	var stdout, stderr bytes.Buffer
	root.SetOut(&stdout)
	root.SetErr(&stderr)
	root.SetArgs(args)
	err := root.Execute()
	return stdout.String(), stderr.String(), err
}

func TestDaemonPauseCriaMarcadorGlobal(t *testing.T) {
	tmp := t.TempDir()
	out, err := executeRoot(t, "--root", tmp, "daemon", "pause")
	if err != nil {
		t.Fatalf("daemon pause falhou: %v\n%s", err, out)
	}
	if !pause.Active(filepath.Join(tmp, ".aiw")) {
		t.Fatal(".aiw/PAUSE deveria existir após daemon pause")
	}
	if !strings.Contains(out, "pausa global solicitada") {
		t.Fatalf("saída sem mensagem de pausa: %s", out)
	}
	if !strings.Contains(out, "aiw daemon unpause") {
		t.Fatalf("saída deveria indicar aiw daemon unpause: %s", out)
	}
}

func TestDaemonPauseIdempotente(t *testing.T) {
	tmp := t.TempDir()
	if _, err := executeRoot(t, "--root", tmp, "daemon", "pause"); err != nil {
		t.Fatalf("primeira pausa falhou: %v", err)
	}
	out, err := executeRoot(t, "--root", tmp, "daemon", "pause")
	if err != nil {
		t.Fatalf("segunda pausa falhou: %v", err)
	}
	if !strings.Contains(out, "pausa global já está ativa") {
		t.Fatalf("saída sem aviso de idempotência: %s", out)
	}
}

func TestDaemonUnpauseRemoveMarcador(t *testing.T) {
	tmp := t.TempDir()
	if _, err := executeRoot(t, "--root", tmp, "daemon", "pause"); err != nil {
		t.Fatalf("daemon pause falhou: %v", err)
	}
	out, err := executeRoot(t, "--root", tmp, "daemon", "unpause")
	if err != nil {
		t.Fatalf("daemon unpause falhou: %v\n%s", err, out)
	}
	if pause.Active(filepath.Join(tmp, ".aiw")) {
		t.Fatal(".aiw/PAUSE deveria ter sido removido")
	}
	if !strings.Contains(out, "pausa global removida; runs pausadas continuam pausadas") {
		t.Fatalf("saída inesperada: %s", out)
	}
}

func TestDaemonUnpauseIdempotente(t *testing.T) {
	tmp := t.TempDir()
	out, err := executeRoot(t, "--root", tmp, "daemon", "unpause")
	if err != nil {
		t.Fatalf("daemon unpause sem marcador falhou: %v\n%s", err, out)
	}
	if !strings.Contains(out, "pausa global já está inativa") {
		t.Fatalf("saída sem aviso de idempotência: %s", out)
	}
}

func TestPauseSemRunIDFalhaSemEfeitoColateral(t *testing.T) {
	tmp := t.TempDir()
	_, err := executeRoot(t, "--root", tmp, "pause")
	if err == nil {
		t.Fatal("pause sem run-id deveria retornar erro")
	}
	if !strings.Contains(err.Error(), "aiw daemon pause") {
		t.Fatalf("erro deveria orientar aiw daemon pause: %v", err)
	}
	if pause.Active(filepath.Join(tmp, ".aiw")) {
		t.Fatal(".aiw/PAUSE não deveria ser criado")
	}
}

func TestPauseComRunIDMantemComportamento(t *testing.T) {
	tmp := t.TempDir()
	runDir := filepath.Join(tmp, ".aiw", "runs", "run-1")
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(runDir, "run.json"), []byte(`{"id":"run-1","status":"running"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := executeRoot(t, "--root", tmp, "pause", "run-1")
	if err != nil {
		t.Fatalf("pause run-1 falhou: %v\n%s", err, out)
	}
	if _, statErr := os.Stat(filepath.Join(runDir, "PAUSE")); statErr != nil {
		t.Fatalf("marcador da run deveria existir: %v", statErr)
	}
	if pause.Active(filepath.Join(tmp, ".aiw")) {
		t.Fatal("pausa por run não deveria criar .aiw/PAUSE global")
	}
	if !strings.Contains(out, "pausa solicitada para run-1") {
		t.Fatalf("saída inesperada: %s", out)
	}
}

func TestUnpauseNaoExisteMais(t *testing.T) {
	root := NewRoot()
	if _, _, err := root.Find([]string{"unpause"}); err == nil {
		t.Fatal("comando unpause não deveria existir")
	}
	tmp := t.TempDir()
	_, err := executeRoot(t, "--root", tmp, "unpause")
	if err == nil || !strings.Contains(err.Error(), "unknown command") {
		t.Fatalf("unpause deveria falhar como comando desconhecido: %v", err)
	}
	if pause.Active(filepath.Join(tmp, ".aiw")) {
		t.Fatal(".aiw/PAUSE não deveria ser criado")
	}
}

func TestPauseRunPausedGravaMarker(t *testing.T) {
	tmp := t.TempDir()
	runDir := filepath.Join(tmp, ".aiw", "runs", "run-paused")
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(runDir, "run.json"), []byte(`{"id":"run-paused","status":"paused"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := executeRoot(t, "--root", tmp, "pause", "run-paused")
	if err != nil {
		t.Fatalf("pause run-paused: %v\n%s", err, out)
	}
	if _, statErr := os.Stat(filepath.Join(runDir, "PAUSE")); statErr != nil {
		t.Fatalf("PAUSE deveria existir em run já pausada: %v", statErr)
	}
	if !strings.Contains(out, "bloqueada até aiw resume") {
		t.Fatalf("saída sem bloqueio do poll: %s", out)
	}
	if strings.Contains(out, "SIGINT") {
		t.Fatalf("run paused não deveria sugerir SIGINT: %s", out)
	}

	out, err = executeRoot(t, "--root", tmp, "pause", "run-paused")
	if err != nil {
		t.Fatalf("segunda pausa: %v\n%s", err, out)
	}
	if !strings.Contains(out, "run já está pausada") || !strings.Contains(out, "bloqueada até aiw resume") {
		t.Fatalf("saída idempotente inesperada: %s", out)
	}
	if _, statErr := os.Stat(filepath.Join(runDir, "PAUSE")); statErr != nil {
		t.Fatalf("PAUSE deveria permanecer: %v", statErr)
	}
}
