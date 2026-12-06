package netcheck

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"strings"
	"syscall"
)

// TransientError marca um erro transitório de rede. O erro original é
// preservado via Unwrap, de modo que errors.Is/errors.As continuam funcionando.
type TransientError struct {
	Op      string
	Attempt int
	Detail  string
	Err     error
}

func (e *TransientError) Error() string {
	switch {
	case e.Detail != "":
		return fmt.Sprintf("erro de rede transitório em %s: %s", e.Op, e.Detail)
	case e.Err != nil:
		return fmt.Sprintf("erro de rede transitório em %s: %v", e.Op, e.Err)
	default:
		return "erro de rede transitório em " + e.Op
	}
}

func (e *TransientError) Unwrap() error { return e.Err }

// permanentPatterns invalidam a classificação transitória. Qualquer um deles
// torna o erro permanente, mesmo que também contenha um marcador de rede.
var permanentPatterns = []string{
	"bad credentials",
	"http 401",
	"http 403",
	"http 404",
	"status code 401",
	"status code 403",
	"status code 404",
	"401 unauthorized",
	"403 forbidden",
	"(401)",
	"(403)",
	"(404)",
	"unknown flag",
	"invalid argument",
	"no such run",
	"could not resolve to a run",
	"not found",
	"validation failed",
	"validação de spec",
	"validação de plano",
	"spec inválida",
	"plano inválido",
	"plan validation",
	"spec validation",
}

// transientPatterns são evidências textuais de conectividade/TLS/DNS/timeout.
var transientPatterns = []string{
	"error connecting to ",
	"error connecting to",
	"could not resolve host",
	"connection timed out",
	"connection refused",
	"connection reset",
	"i/o timeout",
	"no such host",
	"temporary failure in name resolution",
	"tls handshake timeout",
	"tls handshake",
	"unexpected eof",
	"unexpected end of file",
	"dial tcp",
	"http 429",
	"http 500",
	"http 502",
	"http 503",
	"http 504",
	"rate limit",
	"network is unreachable",
	"host is unreachable",
}

func matchesAny(text string, patterns []string) bool {
	for _, pattern := range patterns {
		if strings.Contains(text, pattern) {
			return true
		}
	}
	return false
}

// ClassifyText informa se a mensagem é uma falha transitória de rede.
// A precedência é permanente > transitório. exitCode é apenas diagnóstico e
// nunca suficiente sozinho para classificar como rede.
func ClassifyText(msg string, exitCode int) bool {
	_ = exitCode
	text := strings.ToLower(strings.TrimSpace(msg))
	if text == "" {
		return false
	}
	if matchesAny(text, permanentPatterns) {
		return false
	}
	return matchesAny(text, transientPatterns)
}

// IsNetwork informa se err é um erro transitório de rede.
func IsNetwork(err error) bool {
	if err == nil {
		return false
	}
	var transient *TransientError
	if errors.As(err, &transient) {
		return true
	}
	if errors.Is(err, context.Canceled) {
		return false
	}
	text := strings.ToLower(err.Error())
	if matchesAny(text, permanentPatterns) {
		return false
	}
	if hasTypedNetworkEvidence(err) {
		return true
	}
	return matchesAny(text, transientPatterns)
}

func hasTypedNetworkEvidence(err error) bool {
	var opErr *net.OpError
	if errors.As(err, &opErr) {
		return true
	}
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		return true
	}
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		return true
	}
	for _, target := range []error{syscall.ECONNREFUSED, syscall.ECONNRESET, syscall.EHOSTUNREACH, syscall.ENETUNREACH} {
		if errors.Is(err, target) {
			return true
		}
	}
	if errors.Is(err, io.ErrUnexpectedEOF) {
		return true
	}
	// DeadlineExceeded isolado não é rede: pode ser timeout de estágio,
	// orçamento ou CI. Só conta quando há evidência tipada acima.
	if errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	var netErr net.Error
	if errors.As(err, &netErr) {
		if netErr.Timeout() || netErr.Temporary() {
			return true
		}
	}
	return false
}

// ClassifyOutput classifica a saída de um comando (gh/engine). Sempre devolve um
// erro quando há evidência (msg ou cause); se for rede, devolve um
// *TransientError preservando o erro original; caso contrário devolve cause
// inalterado (ou um novo erro a partir de msg quando cause é nil).
func ClassifyOutput(op, msg string, exitCode int, cause error) error {
	trimmed := strings.TrimSpace(msg)
	if cause == nil && trimmed == "" {
		return nil
	}
	network := false
	if trimmed != "" && ClassifyText(trimmed, exitCode) {
		network = true
	}
	if !network && cause != nil && IsNetwork(cause) {
		if !matchesAny(strings.ToLower(trimmed), permanentPatterns) {
			network = true
		}
	}
	if network {
		base := cause
		if base == nil {
			base = errors.New(trimmed)
		}
		return &TransientError{Op: op, Detail: trimmed, Err: base}
	}
	if cause != nil {
		return cause
	}
	return errors.New(trimmed)
}

// AsTransient extrai um *TransientError da cadeia.
func AsTransient(err error) (*TransientError, bool) {
	var transient *TransientError
	if errors.As(err, &transient) {
		return transient, true
	}
	return nil, false
}

// WrapNetwork envolve err em um *TransientError quando ele é de rede.
// Retorna nil quando err não é de rede (ou é nil).
func WrapNetwork(op string, err error) error {
	if err == nil || !IsNetwork(err) {
		return nil
	}
	if _, ok := AsTransient(err); ok {
		return err
	}
	return &TransientError{Op: op, Detail: err.Error(), Err: err}
}
