package netcheck

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"os/exec"
	"strings"
	"time"
)

// TCPProbe verifica se é possível abrir uma conexão TCP com addr.
func TCPProbe(addr string, timeout time.Duration) Probe {
	addr = strings.TrimSpace(addr)
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	return func(ctx context.Context) error {
		dialer := net.Dialer{Timeout: timeout}
		conn, err := dialer.DialContext(ctx, "tcp", addr)
		if err != nil {
			return err
		}
		_ = conn.Close()
		return nil
	}
}

// HTTPProbe faz uma requisição HTTP leve. Respostas 5xx e 429 são tratadas como
// falha transitória; 4xx de autenticação/permissão são permanentes (disponível).
func HTTPProbe(rawURL string, timeout time.Duration) Probe {
	rawURL = strings.TrimSpace(rawURL)
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	return func(ctx context.Context) error {
		reqCtx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, rawURL, nil)
		if err != nil {
			return err
		}
		client := &http.Client{Timeout: timeout}
		resp, err := client.Do(req)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		switch {
		case resp.StatusCode >= 500:
			return fmt.Errorf("http %d", resp.StatusCode)
		case resp.StatusCode == http.StatusTooManyRequests:
			return fmt.Errorf("http 429 rate limit")
		default:
			return nil
		}
	}
}

// CommandProbe executa um comando e retorna o erro bruto, preservando a saída
// no texto do erro para classificação textual.
func CommandProbe(timeout time.Duration, name string, args ...string) Probe {
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	return func(ctx context.Context) error {
		probeCtx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		cmd := exec.CommandContext(probeCtx, name, args...)
		output, err := cmd.CombinedOutput()
		if err != nil {
			return fmt.Errorf("%s: %w: %s", name, err, strings.TrimSpace(string(output)))
		}
		return nil
	}
}

// ProbeForTarget constrói um probe a partir de um alvo explícito.
// Aceita http(s)://, tcp://host:port e host:port (TCP).
func ProbeForTarget(target string, timeout time.Duration) Probe {
	target = strings.TrimSpace(target)
	if target == "" {
		return nil
	}
	lower := strings.ToLower(target)
	switch {
	case strings.HasPrefix(lower, "http://"), strings.HasPrefix(lower, "https://"):
		return HTTPProbe(target, timeout)
	case strings.HasPrefix(lower, "tcp://"):
		return TCPProbe(strings.TrimPrefix(target, "tcp://"), timeout)
	case strings.Contains(target, ":"):
		return TCPProbe(target, timeout)
	default:
		return TCPProbe(target+":443", timeout)
	}
}
