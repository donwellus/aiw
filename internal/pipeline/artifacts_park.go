package pipeline

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/donwellus/aiw/internal/jsonfile"
)

const (
	// ArtifactsDirName é o diretório de artefatos entregue aos engines dentro
	// da worktree. Os caminhos vistos pelos engines não mudam.
	ArtifactsDirName = ".aiw-run"
	// ParkedArtifactsDirName é o diretório temporário, relativo ao diretório da
	// run, para onde .aiw-run é movido durante test_commands.
	ParkedArtifactsDirName = ".aiw-run.parked"
	// ParkedArtifactsMarkerName é o marcador estável de recuperação, relativo ao
	// diretório da run.
	ParkedArtifactsMarkerName = ".aiw-run.parked.json"

	artifactsParkVersion = 1

	copyTempPrefix = ".aiw-copy-"

	parkStatePlanned   = "planned"
	parkStateCopying   = "copying"
	parkStateParked    = "parked"
	parkStateRestoring = "restoring"
)

type artifactsParkMarker struct {
	Version   int       `json:"version"`
	Worktree  string    `json:"worktree"`
	ParkedDir string    `json:"parked_dir"`
	State     string    `json:"state"`
	UpdatedAt time.Time `json:"updated_at"`
}

// artifactsRename é uma seam de teste para simular EXDEV no fallback
// cross-filesystem.
var artifactsRename = os.Rename

func parkedArtifactsPath(runDir string) string {
	return filepath.Join(runDir, ParkedArtifactsDirName)
}

func parkedArtifactsMarkerPath(runDir string) string {
	return filepath.Join(runDir, ParkedArtifactsMarkerName)
}

func parkedArtifactPath(runDir, name string) string {
	return filepath.Join(runDir, ParkedArtifactsDirName, name)
}

func writeArtifactsParkMarker(runDir string, marker artifactsParkMarker) error {
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		return err
	}
	marker.Version = artifactsParkVersion
	marker.UpdatedAt = time.Now().UTC()
	data, err := jsonfile.MarshalIndent(marker, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(parkedArtifactsMarkerPath(runDir), data, 0o644)
}

func readArtifactsParkMarker(runDir string) (artifactsParkMarker, bool, error) {
	data, err := os.ReadFile(parkedArtifactsMarkerPath(runDir))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return artifactsParkMarker{}, false, nil
		}
		return artifactsParkMarker{}, false, err
	}
	var marker artifactsParkMarker
	if err := json.Unmarshal(data, &marker); err != nil {
		return artifactsParkMarker{}, false, fmt.Errorf("marcador de artefatos estacionados inválido: %w", err)
	}
	return marker, true, nil
}

func (p *Pipeline) parkWorkArtifacts(run *RunState) (func() error, error) {
	runDir := p.runDir(run)
	if err := RestoreParkedArtifacts(runDir, run.Worktree); err != nil {
		return nil, err
	}
	src := filepath.Join(run.Worktree, ArtifactsDirName)
	info, err := os.Stat(src)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return func() error { return nil }, nil
		}
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("%s não é diretório", src)
	}
	parked := parkedArtifactsPath(runDir)
	markerPath := parkedArtifactsMarkerPath(runDir)
	for _, path := range []string{parked, markerPath} {
		if _, statErr := os.Stat(path); statErr == nil {
			return nil, fmt.Errorf("estado residual de estacionamento em %s", path)
		} else if !errors.Is(statErr, os.ErrNotExist) {
			return nil, statErr
		}
	}
	marker := artifactsParkMarker{
		Version:   artifactsParkVersion,
		Worktree:  run.Worktree,
		ParkedDir: parked,
		State:     parkStatePlanned,
	}
	if err := writeArtifactsParkMarker(runDir, marker); err != nil {
		return nil, err
	}
	if err := artifactsRename(src, parked); err == nil {
		marker.State = parkStateParked
		if updateErr := writeArtifactsParkMarker(runDir, marker); updateErr != nil && p.Log != nil {
			p.Log.Warn("falha ao atualizar marcador de artefatos estacionados", "error", updateErr)
		}
		return func() error { return RestoreParkedArtifacts(runDir, run.Worktree) }, nil
	} else if !errors.Is(err, syscall.EXDEV) {
		return nil, fmt.Errorf("estacionando artefatos em %s: %w", parked, err)
	}

	marker.State = parkStateCopying
	if err := writeArtifactsParkMarker(runDir, marker); err != nil {
		return nil, err
	}
	if err := copyTree(src, parked); err != nil {
		return nil, fmt.Errorf("copiando artefatos para %s: %w", parked, err)
	}
	if err := verifyTree(src, parked); err != nil {
		return nil, fmt.Errorf("verificando cópia dos artefatos em %s: %w", parked, err)
	}
	marker.State = parkStateParked
	if err := writeArtifactsParkMarker(runDir, marker); err != nil {
		return nil, err
	}
	if err := os.RemoveAll(src); err != nil {
		return nil, fmt.Errorf("removendo origem dos artefatos estacionados: %w", err)
	}
	return func() error { return RestoreParkedArtifacts(runDir, run.Worktree) }, nil
}

// RestoreParkedArtifacts restaura de forma idempotente .aiw-run para a
// worktree a partir do diretório estacionado no diretório da run. Tolerar
// quedas em qualquer fase: marcador sem estacionado apenas é limpo; estacionado
// sem origem é movido de volta; ambos presentes são mesclados sem perda.
func RestoreParkedArtifacts(runDir, worktree string) error {
	if runDir == "" {
		return nil
	}
	markerPath := parkedArtifactsMarkerPath(runDir)
	parked := parkedArtifactsPath(runDir)
	marker, markerExists, err := readArtifactsParkMarker(runDir)
	if err != nil {
		return err
	}
	if worktree == "" && markerExists {
		worktree = marker.Worktree
	}
	_, parkedErr := os.Stat(parked)
	parkedExists := parkedErr == nil
	if parkedErr != nil && !errors.Is(parkedErr, os.ErrNotExist) {
		return parkedErr
	}
	if !parkedExists && !markerExists {
		return nil
	}
	if worktree == "" {
		return errors.New("restaurando artefatos estacionados: worktree desconhecido")
	}
	wtInfo, err := os.Stat(worktree)
	if err != nil || !wtInfo.IsDir() {
		if err == nil {
			err = errors.New("não é diretório")
		}
		return fmt.Errorf("restaurando artefatos estacionados: worktree %s inacessível: %w", worktree, err)
	}
	src := filepath.Join(worktree, ArtifactsDirName)
	srcExists, err := pathExists(src)
	if err != nil {
		return err
	}
	if !parkedExists {
		if err := os.Remove(markerPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	if parkedExists {
		removeStaleCopyTemps(parked)
	}
	if srcExists {
		removeStaleCopyTemps(src)
	}
	if !srcExists {
		marker.Version = artifactsParkVersion
		marker.Worktree = worktree
		marker.ParkedDir = parked
		marker.State = parkStateRestoring
		if err := writeArtifactsParkMarker(runDir, marker); err != nil {
			return err
		}
		if err := artifactsRename(parked, src); err == nil {
			return removeMarkerIfExists(markerPath)
		} else if !errors.Is(err, syscall.EXDEV) {
			return fmt.Errorf("restaurando artefatos de %s: %w", parked, err)
		}
		if err := copyTree(parked, src); err != nil {
			return fmt.Errorf("copiando artefatos restaurados para %s: %w", src, err)
		}
		if err := verifyTree(parked, src); err != nil {
			return fmt.Errorf("verificando artefatos restaurados em %s: %w", src, err)
		}
		if err := os.RemoveAll(parked); err != nil {
			return fmt.Errorf("removendo local estacionado %s: %w", parked, err)
		}
		return removeMarkerIfExists(markerPath)
	}

	// Ambos presentes: mescla sem perder a versão da worktree nem a estacionada.
	if err := mergeTree(parked, src); err != nil {
		return fmt.Errorf("mesclando artefatos estacionados em %s: %w", src, err)
	}
	if err := os.RemoveAll(parked); err != nil {
		return fmt.Errorf("removendo local estacionado %s: %w", parked, err)
	}
	return removeMarkerIfExists(markerPath)
}

func removeStaleCopyTemps(root string) {
	_ = filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry == nil || entry.IsDir() {
			return nil
		}
		if strings.HasPrefix(entry.Name(), copyTempPrefix) {
			_ = os.Remove(path)
		}
		return nil
	})
}

func removeMarkerIfExists(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func (p *Pipeline) withWorkArtifactsParked(run *RunState, fn func() error) (err error) {
	restore, err := p.parkWorkArtifacts(run)
	if err != nil {
		return err
	}
	defer func() {
		if restoreErr := restore(); restoreErr != nil {
			err = errors.Join(err, restoreErr)
		}
	}()
	return fn()
}

func pathExists(path string) (bool, error) {
	_, err := os.Lstat(path)
	if err == nil {
		return true, nil
	}
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return false, err
}

func copyTree(src, dst string) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	var dirModes []struct {
		path string
		mode os.FileMode
	}
	err := filepath.WalkDir(src, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := dst
		if rel != "." {
			target = filepath.Join(dst, rel)
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if entry.IsDir() {
			mode := info.Mode().Perm()
			if rel == "." {
				// Herda o diretório pai do destino.
				return os.MkdirAll(dst, 0o755)
			}
			if err := os.MkdirAll(target, mode|0o700); err != nil {
				return err
			}
			dirModes = append(dirModes, struct {
				path string
				mode os.FileMode
			}{path: target, mode: mode})
			return nil
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		switch {
		case info.Mode()&os.ModeSymlink != 0:
			link, err := os.Readlink(path)
			if err != nil {
				return err
			}
			return os.Symlink(link, target)
		case info.Mode().IsRegular():
			return copyFileAtomic(path, target, info.Mode().Perm())
		default:
			return fmt.Errorf("tipo de artefato não suportado em %s: %s", path, info.Mode())
		}
	})
	if err != nil {
		return err
	}
	for i := len(dirModes) - 1; i >= 0; i-- {
		if err := os.Chmod(dirModes[i].path, dirModes[i].mode); err != nil {
			return err
		}
	}
	return nil
}

func copyFileAtomic(src, dst string, mode os.FileMode) error {
	dir := filepath.Dir(dst)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	tmp, err := os.CreateTemp(dir, copyTempPrefix+"*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := io.Copy(tmp, in); err != nil {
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
	return os.Rename(tmpName, dst)
}

func verifyTree(src, dst string) error {
	return filepath.WalkDir(src, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := dst
		if rel != "." {
			target = filepath.Join(dst, rel)
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		dstInfo, err := os.Lstat(target)
		if err != nil {
			return err
		}
		switch {
		case entry.IsDir():
			if !dstInfo.IsDir() {
				return fmt.Errorf("%s deveria ser diretório", target)
			}
		case info.Mode()&os.ModeSymlink != 0:
			if dstInfo.Mode()&os.ModeSymlink == 0 {
				return fmt.Errorf("%s deveria ser symlink", target)
			}
			srcLink, err := os.Readlink(path)
			if err != nil {
				return err
			}
			dstLink, err := os.Readlink(target)
			if err != nil {
				return err
			}
			if srcLink != dstLink {
				return fmt.Errorf("symlink divergente em %s", target)
			}
		case info.Mode().IsRegular():
			if !dstInfo.Mode().IsRegular() {
				return fmt.Errorf("%s deveria ser arquivo", target)
			}
			if info.Size() != dstInfo.Size() {
				return fmt.Errorf("tamanho divergente em %s: %d != %d", target, info.Size(), dstInfo.Size())
			}
			srcHash, err := fileSHA256(path)
			if err != nil {
				return err
			}
			dstHash, err := fileSHA256(target)
			if err != nil {
				return err
			}
			if srcHash != dstHash {
				return fmt.Errorf("conteúdo divergente em %s", target)
			}
		}
		return nil
	})
}

func fileSHA256(path string) ([sha256.Size]byte, error) {
	var zero [sha256.Size]byte
	file, err := os.Open(path)
	if err != nil {
		return zero, err
	}
	defer file.Close()
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return zero, err
	}
	var sum [sha256.Size]byte
	copy(sum[:], hash.Sum(nil))
	return sum, nil
}

func filesEqual(a, b string) (bool, error) {
	aInfo, err := os.Stat(a)
	if err != nil {
		return false, err
	}
	bInfo, err := os.Stat(b)
	if err != nil {
		return false, err
	}
	if aInfo.Size() != bInfo.Size() {
		return false, nil
	}
	aHash, err := fileSHA256(a)
	if err != nil {
		return false, err
	}
	bHash, err := fileSHA256(b)
	if err != nil {
		return false, err
	}
	return aHash == bHash, nil
}

func mergeTree(parked, dest string) error {
	return filepath.WalkDir(parked, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(parked, path)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		if strings.HasPrefix(entry.Name(), copyTempPrefix) {
			return nil
		}
		target := filepath.Join(dest, rel)
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if entry.IsDir() {
			targetInfo, statErr := os.Lstat(target)
			if errors.Is(statErr, os.ErrNotExist) {
				return os.MkdirAll(target, info.Mode().Perm())
			}
			if statErr != nil {
				return statErr
			}
			if !targetInfo.IsDir() {
				return fmt.Errorf("conflito de tipo em %s: destino não é diretório", target)
			}
			return nil
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		targetInfo, statErr := os.Lstat(target)
		if errors.Is(statErr, os.ErrNotExist) {
			return copyArtifactEntry(path, target, info)
		}
		if statErr != nil {
			return statErr
		}
		if info.Mode().IsRegular() && targetInfo.Mode().IsRegular() {
			equal, err := filesEqual(path, target)
			if err != nil {
				return err
			}
			if equal {
				return nil
			}
		}
		if info.Mode().IsRegular() && targetInfo.Mode()&os.ModeSymlink != 0 {
			// Conteúdos diferentes: preserva ambos com sufixo estável.
		} else if info.Mode()&os.ModeSymlink != 0 && targetInfo.Mode()&os.ModeSymlink != 0 {
			srcLink, err := os.Readlink(path)
			if err != nil {
				return err
			}
			dstLink, err := os.Readlink(target)
			if err != nil {
				return err
			}
			if srcLink == dstLink {
				return nil
			}
		}
		recovered := nextRecoveredPath(target)
		return copyArtifactEntry(path, recovered, info)
	})
}

func copyArtifactEntry(src, dst string, info os.FileInfo) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	switch {
	case info.Mode()&os.ModeSymlink != 0:
		link, err := os.Readlink(src)
		if err != nil {
			return err
		}
		return os.Symlink(link, dst)
	case info.Mode().IsRegular():
		return copyFileAtomic(src, dst, info.Mode().Perm())
	default:
		return fmt.Errorf("tipo de artefato não suportado em %s: %s", src, info.Mode())
	}
}

func nextRecoveredPath(path string) string {
	candidate := path + ".recovered"
	if _, err := os.Lstat(candidate); errors.Is(err, os.ErrNotExist) {
		return candidate
	}
	for i := 2; ; i++ {
		candidate = fmt.Sprintf("%s.recovered-%d", path, i)
		if _, err := os.Lstat(candidate); errors.Is(err, os.ErrNotExist) {
			return candidate
		}
	}
}
