package configedit

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/control"
)

// BytesHash devolve o SHA-256 hexadecimal do conteúdo bruto.
func BytesHash(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// FileHash devolve o SHA-256 hexadecimal do arquivo, lendo os bytes crus.
func FileHash(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("config não encontrado em %s", path)
		}
		return "", err
	}
	return BytesHash(data), nil
}

type daemonHashState struct {
	Active     bool
	ConfigHash string
	StartedAt  time.Time
}

func readDaemonState(cfg *config.Config) daemonHashState {
	info, active := control.DaemonActive(cfg, 15*time.Second)
	if !active {
		return daemonHashState{}
	}
	return daemonHashState{Active: true, ConfigHash: info.ConfigHash, StartedAt: info.StartedAt}
}

// restartRequired decide se o daemon ativo difere do config resultante.
func restartRequired(state daemonHashState, hash, baseHash string, fileMTime time.Time, preview bool) bool {
	if !state.Active {
		return false
	}
	if state.ConfigHash != "" {
		return state.ConfigHash != hash
	}
	if preview && hash != baseHash {
		return true
	}
	return fileMTime.After(state.StartedAt.Add(time.Second))
}
