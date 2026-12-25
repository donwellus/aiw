package configedit

import (
	"strings"
	"testing"
)

func TestConfigeditGuidedRounds(t *testing.T) {
	cfg := newTestConfig(t, "delivery:\n  max_fix_rounds: 3\n  conflict_max_rounds: 2\n")
	patch, err := normalizePatch(cfg, Patch{Set: map[string]any{"delivery.guided_rounds": int64(2)}})
	if err != nil {
		t.Fatalf("patch válido rejeitado: %v", err)
	}
	if _, ok := patch.Set["delivery.guided_rounds"]; !ok {
		t.Fatalf("campo ausente no patch: %+v", patch.Set)
	}
	if _, err := normalizePatch(cfg, Patch{Set: map[string]any{"delivery.guided_rounds": int64(-1)}}); err == nil || !strings.Contains(err.Error(), "delivery.guided_rounds") {
		t.Fatalf("negativo deveria falhar citando path: %v", err)
	}
	if _, err := normalizePatch(cfg, Patch{Set: map[string]any{"delivery.guided_rounds": int64(0)}}); err != nil {
		t.Fatalf("zero deveria ser aceito e normalizado no load: %v", err)
	}
	preview, err := BuildPreview(cfg, nil, Patch{Set: map[string]any{"delivery.guided_rounds": int64(2)}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(preview.Diff, "guided_rounds") {
		t.Fatalf("diff sem guided_rounds: %s", preview.Diff)
	}
}
