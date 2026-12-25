package draining

import (
	"bytes"
	"encoding/json"
	"os"
	"testing"
)

func TestDrainingStateEndsWithNewline(t *testing.T) {
	dir := t.TempDir()
	if err := Write(dir, State{RequestID: "teste"}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(Path(dir))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasSuffix(data, []byte("\n")) || bytes.HasSuffix(data, []byte("\n\n")) || !json.Valid(data) {
		t.Fatalf("draining.json inválido/sem newline: %q", data)
	}
}
