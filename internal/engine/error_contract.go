package engine

// Limites compartilhados de persistência/sanitização de erro de engine.
// Ficam em internal/engine para evitar ciclos de importação com pipeline e
// diagnose.
const (
	MaxErrorStderrBytes  = 4096
	MaxErrorRawBytes     = 32768
	MaxErrorCommandBytes = 512
	MaxErrorTextBytes    = 2048
)
