package pipeline

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/source"
)

func TestRequirementsAttachmentWaiver(t *testing.T) {
	cfg := &config.Config{Root: t.TempDir()}
	worktree := t.TempDir()
	p := New(cfg)
	run := &RunState{
		ID:       "run-waiver",
		Worktree: worktree,
		Task: source.Task{
			Description: "Siga o wireframe da tela.\n\n" + source.VisualReferenceWaiverMarker,
		},
	}
	if err := os.MkdirAll(p.runDir(run), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := p.prepareRequirementsAttachments(context.Background(), run); err != nil {
		t.Fatalf("waiver deveria liberar o gate: %v", err)
	}
	if _, err := os.Stat(filepath.Join(p.runDir(run), "events.jsonl")); err != nil {
		t.Fatalf("evento de waiver ausente: %v", err)
	}

	blocked := &RunState{
		ID:       "run-blocked",
		Worktree: t.TempDir(),
		Task:     source.Task{Description: "Siga o wireframe da tela."},
	}
	if err := os.MkdirAll(p.runDir(blocked), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := p.prepareRequirementsAttachments(context.Background(), blocked); !errors.Is(err, ErrNeedsInput) {
		t.Fatalf("wireframe sem waiver deveria bloquear: %v", err)
	}
}
