package configedit

import (
	"bytes"
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/donwellus/aiw/internal/config"
)

func TestConfigEditJSONFilesEndWithNewline(t *testing.T) {
	cfg := &config.Config{Root: t.TempDir()}
	preview := &Preview{
		PreviewID:  "cp-0123456789abcdef",
		CreatedAt:  time.Now().UTC(),
		ExpiresAt:  time.Now().UTC().Add(time.Hour),
		ConfigPath: "config.yaml",
	}
	if err := persistPreview(cfg, preview); err != nil {
		t.Fatal(err)
	}
	check := func(name, path string) {
		t.Helper()
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.HasSuffix(data, []byte("\n")) || bytes.HasSuffix(data, []byte("\n\n")) || !json.Valid(data) {
			t.Fatalf("%s inválido/sem newline: %q", name, data)
		}
	}
	check("preview", previewPath(cfg, preview.PreviewID))
	auditPath, err := writeAudit(cfg, preview, ApplyOptions{Origin: "teste", Reason: "motivo"}, false, "")
	if err != nil {
		t.Fatal(err)
	}
	check("audit", auditPath)
}
