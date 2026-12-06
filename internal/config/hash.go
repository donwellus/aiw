package config

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
)

// FileHash devolve o SHA-256 hex dos bytes crus do arquivo, antes de qualquer
// expansão de variáveis ou normalização. Arquivo inexistente devolve o hash dos
// bytes vazios para que a criação posterior seja detectada como mudança.
func FileHash(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			sum := sha256.Sum256(nil)
			return hex.EncodeToString(sum[:]), nil
		}
		return "", err
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}
