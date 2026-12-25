package pipeline

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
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

func reviewCheckpointsPath(run *RunState) string {
	return filepath.Join(run.Worktree, ".aiw-run", ReviewCheckpointsFile)
}

// loadReviewCheckpoints lê os checkpoints da run. Arquivo ausente ou
// corrompido é tratado como cache vazio (cache miss), nunca como falha da
// revisão.
func (p *Pipeline) loadReviewCheckpoints(run *RunState) reviewCheckpointStore {
	store := reviewCheckpointStore{Version: reviewCheckpointVersion}
	data, err := os.ReadFile(reviewCheckpointsPath(run))
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) && p != nil && p.Log != nil {
			p.Log.Warn("falha ao ler checkpoints de revisão; tratando como cache miss", "error", err)
		}
		return store
	}
	var loaded reviewCheckpointStore
	if err := json.Unmarshal(data, &loaded); err != nil {
		if p != nil && p.Log != nil {
			p.Log.Warn("checkpoints de revisão inválidos; tratando como cache miss", "error", err)
		}
		return store
	}
	if loaded.Version != reviewCheckpointVersion {
		if p != nil && p.Log != nil {
			p.Log.Warn("checkpoints de revisão em versão antiga; tratando como cache miss", "version", loaded.Version)
		}
		return store
	}
	return loaded
}

func (p *Pipeline) saveReviewCheckpoints(run *RunState, store reviewCheckpointStore) error {
	store.Version = reviewCheckpointVersion
	path := reviewCheckpointsPath(run)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(store, "", "  ")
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
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(mode); err != nil {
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

func sortedCopy(values []string) []string {
	out := append([]string(nil), values...)
	sort.Strings(out)
	return out
}
