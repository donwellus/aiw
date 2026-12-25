package claude

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/donwellus/aiw/internal/jsonfile"
)

// jsonFile descreve um arquivo JSON lido do disco.
type jsonFile struct {
	path   string
	raw    []byte
	exists bool
	mode   os.FileMode
	value  map[string]any
}

// readJSONObject lê um arquivo JSON cujo topo deve ser um objeto. Ausência do
// arquivo não é erro: exists=false e value vazio.
func readJSONObject(path string) (jsonFile, error) {
	file := jsonFile{path: path, exists: false, mode: 0o644, value: map[string]any{}}
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return file, nil
		}
		return jsonFile{}, err
	}
	file.raw = data
	file.exists = true
	if info, statErr := os.Stat(path); statErr == nil {
		file.mode = info.Mode().Perm()
	}
	var value map[string]any
	if err := json.Unmarshal(data, &value); err != nil {
		return jsonFile{}, fmt.Errorf("%s: JSON inválido: %v; conteúdo não foi alterado", path, err)
	}
	if value == nil {
		return jsonFile{}, fmt.Errorf("%s: JSON deve ser um objeto; conteúdo não foi alterado", path)
	}
	file.value = value
	return file, nil
}

// writeJSONObject grava um objeto JSON com identação de 2 espaços e newline
// final. Arquivos novos usam 0644; existentes preservam o modo atual (os.WriteFile
// não altera o modo de um arquivo existente).
func writeJSONObject(path string, value map[string]any, mode os.FileMode) error {
	data, err := jsonfile.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	if mode == 0 {
		mode = 0o644
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, data, mode)
}

// deepCopyObject copia um objeto JSON para permitir comparação semântica sem
// mutar o original e sem depender da ordem das chaves.
func deepCopyObject(value map[string]any) (map[string]any, error) {
	if value == nil {
		return map[string]any{}, nil
	}
	data, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	var copied map[string]any
	if err := json.Unmarshal(data, &copied); err != nil {
		return nil, err
	}
	if copied == nil {
		return map[string]any{}, nil
	}
	return copied, nil
}

// backupFile copia o conteúdo para <path>.bak preservando o modo informado.
func backupFile(path string, data []byte, mode os.FileMode) error {
	if mode == 0 {
		mode = 0o644
	}
	backupPath := path + ".bak"
	if err := os.WriteFile(backupPath, data, mode); err != nil {
		return err
	}
	return os.Chmod(backupPath, mode)
}
