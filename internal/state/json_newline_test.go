package state

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func assertJSONFileNewline(t *testing.T, name, path string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("lendo %s: %v", name, err)
	}
	if !bytes.HasSuffix(data, []byte("\n")) || bytes.HasSuffix(data, []byte("\n\n")) {
		t.Fatalf("%s sem exatamente um newline final: %q", name, data)
	}
	if !json.Valid(data) {
		t.Fatalf("%s não é JSON válido: %q", name, data)
	}
}

func TestStateJSONWritersEndWithNewline(t *testing.T) {
	store, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	record := TaskRecord{Key: "folder:t1", Source: "folder", ID: "t1", Title: "Teste", Status: "queued"}
	if err := store.Put(record); err != nil {
		t.Fatal(err)
	}
	assertJSONFileNewline(t, "task record", filepath.Join(store.tasksDir, taskFileName(record.Source, record.ID)))

	claim, acquired, err := store.Claim("folder", "t1", "run-1", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if !acquired {
		t.Fatal("claim deveria ser adquirido")
	}
	assertJSONFileNewline(t, "claim", filepath.Join(store.claimsDir, claimFileNameByKey("folder:t1")))
	if err := claim.Release(); err != nil {
		t.Fatal(err)
	}
}
