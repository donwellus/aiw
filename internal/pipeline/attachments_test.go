package pipeline

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/netcheck"
	"github.com/donwellus/aiw/internal/source"
)

func TestRequirementsAttachmentWaiver(t *testing.T) {
	t.Parallel()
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

type netTestSource struct {
	fetchErr error
}

func (s netTestSource) Name() string      { return "net" }
func (s netTestSource) Caps() source.Caps { return source.Caps{} }
func (s netTestSource) List(ctx context.Context, f source.Filter) ([]source.Ref, error) {
	return nil, nil
}
func (s netTestSource) Fetch(ctx context.Context, ref source.Ref) (*source.Task, error) {
	return nil, nil
}
func (s netTestSource) FetchAttachments(ctx context.Context, task *source.Task, dir string) ([]source.Attachment, error) {
	return nil, s.fetchErr
}

type netTestOpener struct {
	src source.Source
	err error
}

func (o netTestOpener) Open(name string) (source.Source, error) { return o.src, o.err }

func TestAttachmentsNetworkOpenIsTransient(t *testing.T) {
	t.Parallel()
	cfg := &config.Config{Root: t.TempDir()}
	p := New(cfg)
	p.Sources = netTestOpener{err: errors.New("error connecting to api.github.com")}
	run := &RunState{
		ID:       "run-net-open",
		Worktree: t.TempDir(),
		Task:     source.Task{Description: "Veja o wireframe ![tela](https://example.com/tela.png)."},
	}
	err := p.prepareRequirementsAttachments(context.Background(), run)
	if !netcheck.IsNetwork(err) {
		t.Fatalf("esperava transitório de rede, obtive %v", err)
	}
	if errors.Is(err, ErrNeedsInput) {
		t.Fatalf("rede não deveria virar ErrNeedsInput: %v", err)
	}
}

func TestAttachmentsFetchNetworkIsTransient(t *testing.T) {
	t.Parallel()
	cfg := &config.Config{Root: t.TempDir()}
	p := New(cfg)
	p.Sources = netTestOpener{src: netTestSource{fetchErr: errors.New("dial tcp 1.2.3.4:443: i/o timeout")}}
	run := &RunState{
		ID:       "run-net-fetch",
		Worktree: t.TempDir(),
		Task:     source.Task{Description: "Veja o wireframe ![tela](https://example.com/tela.png)."},
	}
	err := p.prepareRequirementsAttachments(context.Background(), run)
	if !netcheck.IsNetwork(err) {
		t.Fatalf("esperava transitório de rede, obtive %v", err)
	}
	if errors.Is(err, ErrNeedsInput) {
		t.Fatalf("rede não deveria virar ErrNeedsInput: %v", err)
	}
}
