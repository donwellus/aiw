package pipeline

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/donwellus/aiw/internal/jsonfile"
)

const ReviewCheckpointsFile = "review-checkpoints.json"

const reviewCheckpointVersion = 2

type reviewCheckpoint struct {
	Round    int      `json:"round"`
	Files    []string `json:"files"`
	Hash     string   `json:"hash"`
	Evidence string   `json:"evidence,omitempty"`
	Content  string   `json:"content"`
}

type reviewCheckpointStore struct {
	Version int                `json:"version"`
	Entries []reviewCheckpoint `json:"entries"`
}

// ReviewCheckpointSummary expõe apenas rodada e arquivos de uma entrada de
// checkpoint, sem o conteúdo revisado.
type ReviewCheckpointSummary struct {
	Round int      `json:"round"`
	Files []string `json:"files,omitempty"`
}

// LoadReviewCheckpointSummaries lê a primeira cópia legível de
// review-checkpoints.json (worktree, estacionada ou espelho da run) sem criar
// nem remover arquivos. Ausência ou conteúdo inválido retorna nil.
func LoadReviewCheckpointSummaries(run *RunState, runDir string) []ReviewCheckpointSummary {
	if run == nil || strings.TrimSpace(run.Worktree) == "" {
		return nil
	}
	paths := []string{reviewCheckpointsPath(run)}
	if strings.TrimSpace(runDir) != "" {
		paths = append(paths, parkedArtifactPath(runDir, ReviewCheckpointsFile), filepath.Join(runDir, ReviewCheckpointsFile))
	}
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		var loaded reviewCheckpointStore
		if err := json.Unmarshal(data, &loaded); err != nil {
			continue
		}
		if loaded.Version != reviewCheckpointVersion && len(loaded.Entries) == 0 {
			continue
		}
		summaries := make([]ReviewCheckpointSummary, 0, len(loaded.Entries))
		for _, entry := range loaded.Entries {
			summaries = append(summaries, ReviewCheckpointSummary{
				Round: entry.Round,
				Files: append([]string(nil), entry.Files...),
			})
		}
		return summaries
	}
	return nil
}

func reviewCheckpointsPath(run *RunState) string {
	return filepath.Join(run.Worktree, ".aiw-run", ReviewCheckpointsFile)
}

// reviewCheckpointCandidates devolve as cópias consideradas, na ordem de
// precedência: caminho legado na worktree, local estacionado e espelho no
// diretório da run.
func (p *Pipeline) reviewCheckpointCandidates(run *RunState) []string {
	paths := []string{reviewCheckpointsPath(run)}
	if runDir := p.reviewRunDir(run); runDir != "" {
		paths = append(paths,
			parkedArtifactPath(runDir, ReviewCheckpointsFile),
			filepath.Join(runDir, ReviewCheckpointsFile),
		)
	}
	return paths
}

// loadReviewCheckpoints lê os checkpoints da run. Arquivo ausente ou
// corrompido é tratado como cache vazio (cache miss), nunca como falha da
// revisão.
func (p *Pipeline) loadReviewCheckpoints(run *RunState) reviewCheckpointStore {
	store := reviewCheckpointStore{Version: reviewCheckpointVersion}
	for _, path := range p.reviewCheckpointCandidates(run) {
		data, err := os.ReadFile(path)
		if err != nil {
			if !errors.Is(err, os.ErrNotExist) && p != nil && p.Log != nil {
				p.Log.Warn("falha ao ler checkpoints de revisão; tentando próximo candidato", "path", path, "error", err)
			}
			continue
		}
		var loaded reviewCheckpointStore
		if err := json.Unmarshal(data, &loaded); err != nil {
			if p != nil && p.Log != nil {
				p.Log.Warn("checkpoints de revisão inválidos; tentando próximo candidato", "path", path, "error", err)
			}
			continue
		}
		if loaded.Version != reviewCheckpointVersion {
			if p != nil && p.Log != nil {
				p.Log.Warn("checkpoints de revisão em versão antiga; tentando próximo candidato", "path", path, "version", loaded.Version)
			}
			continue
		}
		return loaded
	}
	return store
}

func (p *Pipeline) saveReviewCheckpoints(run *RunState, store reviewCheckpointStore) error {
	store.Version = reviewCheckpointVersion
	path := reviewCheckpointsPath(run)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	data, err := jsonfile.MarshalIndent(store, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(path, data, 0o644)
}

func writeFileAtomic(path string, data []byte, mode os.FileMode) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".review-tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, path)
}

func findReviewCheckpoint(store reviewCheckpointStore, round int, files []string, hash string, evidenceDigest ...string) (string, bool) {
	wantEvidence := ""
	if len(evidenceDigest) > 0 {
		wantEvidence = evidenceDigest[0]
	}
	wantFiles := sortedCopy(files)
	for _, entry := range store.Entries {
		if entry.Round != round || entry.Hash != hash || entry.Evidence != wantEvidence {
			continue
		}
		if slices.Equal(sortedCopy(entry.Files), wantFiles) {
			return entry.Content, true
		}
	}
	return "", false
}

// putReviewCheckpoint grava ou substitui a entrada da chave lógica e descarta
// entradas de outras rodadas (somente a rodada corrente é útil). A assinatura
// aceita tanto (hash, content) legado quanto (hash, evidenceDigest, content).
func putReviewCheckpoint(store *reviewCheckpointStore, round int, files []string, hash string, rest ...string) {
	if store == nil {
		return
	}
	var evidence, content string
	switch len(rest) {
	case 1:
		content = rest[0]
	case 2:
		evidence, content = rest[0], rest[1]
	default:
		return
	}
	canonicalFiles := sortedCopy(files)
	entries := make([]reviewCheckpoint, 0, len(store.Entries)+1)
	for _, entry := range store.Entries {
		if entry.Round != round {
			continue
		}
		entryFiles := sortedCopy(entry.Files)
		if entry.Hash == hash && entry.Evidence == evidence && slices.Equal(entryFiles, canonicalFiles) {
			continue
		}
		entries = append(entries, entry)
	}
	entries = append(entries, reviewCheckpoint{
		Round:    round,
		Files:    canonicalFiles,
		Hash:     hash,
		Evidence: evidence,
		Content:  content,
	})
	store.Entries = entries
}

// reviewPartDigest calcula um hash estável do conjunto de arquivos, dos trechos
// crus correspondentes no diff e do contexto opcional (modo/árvore de
// referência). A codificação usa prefixos de tamanho para evitar ambiguidades e
// não depende da numeração das partes.
func reviewPartDigest(rawByPath map[string]string, files []string, context ...string) string {
	sortedFiles := sortedCopy(files)
	h := sha256.New()
	h.Write([]byte("aiw-review-part-v2\x00"))
	for _, item := range context {
		fmt.Fprintf(h, "ctx:%d:%s\n", len(item), item)
	}
	for _, file := range sortedFiles {
		raw := rawByPath[file]
		fmt.Fprintf(h, "%d:%s%d:%s\n", len(file), file, len(raw), raw)
	}
	return hex.EncodeToString(h.Sum(nil))
}

func normalizeCheckpointPath(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return ""
	}
	return path.Clean(filepath.ToSlash(value))
}

func checkpointFilesIntersect(entryFiles, changed []string) bool {
	set := make(map[string]bool, len(changed))
	for _, f := range changed {
		if normalized := normalizeCheckpointPath(f); normalized != "" && normalized != "." {
			set[normalized] = true
		}
	}
	if len(set) == 0 {
		return false
	}
	for _, f := range entryFiles {
		if normalized := normalizeCheckpointPath(f); normalized != "" && set[normalized] {
			return true
		}
	}
	return false
}

// invalidateReviewCheckpointsAfterAbsorption remove entradas cujos arquivos
// intersectam changed, mantendo as demais. Não altera ReviewProgress.
func (p *Pipeline) invalidateReviewCheckpointsAfterAbsorption(run *RunState, changed []string) (int, int, error) {
	store := p.loadReviewCheckpoints(run)
	keptEntries := make([]reviewCheckpoint, 0, len(store.Entries))
	removed := 0
	for _, entry := range store.Entries {
		if checkpointFilesIntersect(entry.Files, changed) {
			removed++
			continue
		}
		keptEntries = append(keptEntries, entry)
	}
	kept := len(keptEntries)
	store.Entries = keptEntries
	if kept > 0 {
		if err := p.saveReviewCheckpoints(run, store); err != nil {
			return removed, kept, err
		}
		return removed, kept, nil
	}
	if err := os.Remove(reviewCheckpointsPath(run)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return removed, kept, err
	}
	mirrorPath := filepath.Join(p.runDir(run), ReviewCheckpointsFile)
	if err := os.Remove(mirrorPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return removed, kept, err
	}
	delete(run.Artifacts, ReviewCheckpointsFile)
	return removed, kept, nil
}

func sortedCopy(values []string) []string {
	out := append([]string(nil), values...)
	sort.Strings(out)
	return out
}
