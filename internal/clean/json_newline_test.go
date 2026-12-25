package clean

import (
	"bytes"
	"encoding/json"
	"os"
	"testing"

	"github.com/donwellus/aiw/internal/config"
)

func TestCleanupRecordEndsWithNewline(t *testing.T) {
	cfg := &config.Config{Root: t.TempDir()}
	if err := persistRecord(cfg, "manual", "run-1", &Result{
		Summary: Summary{Errors: 0},
		Actions: []Action{},
	}, ""); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(RecordPath(cfg))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasSuffix(data, []byte("\n")) || bytes.HasSuffix(data, []byte("\n\n")) || !json.Valid(data) {
		t.Fatalf("cleanup.json inválido/sem newline: %q", data)
	}
}
