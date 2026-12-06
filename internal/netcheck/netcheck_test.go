package netcheck

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestClassifyText(t *testing.T) {
	tests := []struct {
		name string
		msg  string
		want bool
	}{
		{"intake mensagem real", "gh issue edit 23 --repo owner/app --add-label aiw:doing: exit status 1: error connecting to api.github.com", true},
		{"engine mensagem real", "opencode run ...: exit status 1: error connecting to api.github.com", true},
		{"dns", "could not resolve host: api.github.com", true},
		{"dial timeout", "dial tcp 1.2.3.4:443: i/o timeout", true},
		{"connection timed out", "connection timed out", true},
		{"connection refused", "connection refused", true},
		{"connection reset", "read: connection reset by peer", true},
		{"tls", "TLS handshake timeout", true},
		{"unexpected eof", "unexpected EOF", true},
		{"http 503", "HTTP 503 Service Unavailable", true},
		{"http 429", "HTTP 429", true},
		{"rate limit", "API rate limit exceeded", true},
		{"http 401", "HTTP 401: Bad credentials", false},
		{"http 403", "HTTP 403: Forbidden", false},
		{"http 404", "HTTP 404: Not Found", false},
		{"bad credentials", "bad credentials", false},
		{"unknown flag", "unknown flag: --foo", false},
		{"invalid argument", "invalid argument", false},
		{"no such run", "no such run: 123", false},
		{"could not resolve to a run", "could not resolve to a run", false},
		{"validacao spec", "validação de spec falhou", false},
		{"ambiguo", "algo deu errado", false},
		{"precedencia permanente", "error connecting to api.github.com HTTP 401", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := ClassifyText(tc.msg, 1); got != tc.want {
				t.Fatalf("ClassifyText(%q) = %v, want %v", tc.msg, got, tc.want)
			}
		})
	}
}

func TestIsNetwork(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"deadline puro", context.DeadlineExceeded, false},
		{"deadline wrapped", fmt.Errorf("x: %w", context.DeadlineExceeded), false},
		{"canceled", context.Canceled, false},
		{"op error", &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("boom")}, true},
		{"dns", &net.DNSError{Err: "no such host", Name: "api.github.com"}, true},
		{"url deadline", &url.Error{Op: "Get", URL: "https://x", Err: context.DeadlineExceeded}, true},
		{"texto dial", errors.New("dial tcp 1.2.3.4:443: i/o timeout"), true},
		{"texto conexao", errors.New("error connecting to api.github.com"), true},
		{"econnrefused", fmt.Errorf("dial: %w", syscall.ECONNREFUSED), true},
		{"permanente", errors.New("HTTP 401: Bad credentials"), false},
		{"permanente com rede", errors.New("error connecting to api.github.com: HTTP 404"), false},
		{"transient error", &TransientError{Op: "x", Err: errors.New("boom")}, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := IsNetwork(tc.err); got != tc.want {
				t.Fatalf("IsNetwork(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}

func TestClassifyOutputPreservesCause(t *testing.T) {
	cause := errors.New("exit status 1")
	out := ClassifyOutput("gh", "error connecting to api.github.com", 1, cause)
	if !IsNetwork(out) {
		t.Fatalf("esperava erro de rede: %v", out)
	}
	if !errors.Is(out, cause) {
		t.Fatalf("erro original não preservado: %v", out)
	}
	var transient *TransientError
	if !errors.As(out, &transient) {
		t.Fatalf("esperava *TransientError: %T", out)
	}

	permanent := ClassifyOutput("gh", "HTTP 401: Bad credentials", 1, cause)
	if IsNetwork(permanent) {
		t.Fatalf("não deveria ser rede: %v", permanent)
	}
	if !errors.Is(permanent, cause) {
		t.Fatalf("cause deveria ser devolvida inalterada: %v", permanent)
	}
}

func TestWrapNetwork(t *testing.T) {
	if WrapNetwork("op", errors.New("algo")) != nil {
		t.Fatal("erro não-rede deveria devolver nil")
	}
	wrapped := WrapNetwork("op", errors.New("dial tcp: i/o timeout"))
	if !IsNetwork(wrapped) {
		t.Fatalf("esperava rede: %v", wrapped)
	}
	if !strings.Contains(wrapped.Error(), "dial tcp") {
		t.Fatalf("detalhe preservado: %v", wrapped)
	}
}

func TestBackoff(t *testing.T) {
	b := NewBackoff(5*time.Second, 5*time.Minute, 0, 1)
	want := []time.Duration{5 * time.Second, 10 * time.Second, 20 * time.Second, 40 * time.Second}
	for i, expected := range want {
		if got := b.Delay(i + 1); got != expected {
			t.Fatalf("Delay(%d) = %s, want %s", i+1, got, expected)
		}
	}
	if got := b.Delay(100); got != 5*time.Minute {
		t.Fatalf("Delay limitado a max = %s", got)
	}
}

func TestBackoffJitterBounded(t *testing.T) {
	b := NewBackoff(10*time.Second, time.Minute, 0.2, 42)
	for attempt := 1; attempt <= 10; attempt++ {
		base := 10 * time.Second
		for i := 1; i < attempt; i++ {
			if base >= time.Minute {
				base = time.Minute
				break
			}
			base *= 2
		}
		if base > time.Minute {
			base = time.Minute
		}
		got := b.Delay(attempt)
		min := time.Duration(float64(base) * 0.8)
		max := time.Duration(float64(base) * 1.2)
		if max > time.Minute {
			max = time.Minute
		}
		if got < min || got > max {
			t.Fatalf("Delay(%d) = %s fora de [%s,%s]", attempt, got, min, max)
		}
	}
}

func TestShouldRetry(t *testing.T) {
	cases := []struct {
		attempts, max int
		want          bool
	}{
		{0, 5, true},
		{4, 5, true},
		{5, 5, false},
		{6, 5, false},
	}
	for _, tc := range cases {
		if got := ShouldRetry(tc.attempts, tc.max); got != tc.want {
			t.Fatalf("ShouldRetry(%d,%d) = %v, want %v", tc.attempts, tc.max, got, tc.want)
		}
	}
}

func TestMonitorTransitions(t *testing.T) {
	failing := true
	probe := func(ctx context.Context) error {
		if failing {
			return errors.New("dial tcp: i/o timeout")
		}
		return nil
	}
	b := NewBackoff(time.Second, time.Minute, 0, 1)
	monitor := NewMonitor(probe, 10*time.Second, b)

	state, restored, unavailable := monitor.Check(context.Background())
	if state.Available || !unavailable || restored {
		t.Fatalf("esperava indisponível: state=%+v restored=%v unavailable=%v", state, restored, unavailable)
	}
	if state.Attempts != 1 || state.LastError == "" {
		t.Fatalf("estado inesperado: %+v", state)
	}

	failing = false
	state, restored, unavailable = monitor.Check(context.Background())
	if !state.Available || !restored || unavailable {
		t.Fatalf("esperava restaurado: state=%+v restored=%v unavailable=%v", state, restored, unavailable)
	}
}

func TestMonitorPermanentErrorStaysAvailable(t *testing.T) {
	probe := func(ctx context.Context) error { return errors.New("HTTP 401: Bad credentials") }
	monitor := NewMonitor(probe, time.Second, NewBackoff(time.Second, time.Minute, 0, 1))
	state, _, unavailable := monitor.Check(context.Background())
	if !state.Available || unavailable {
		t.Fatalf("erro permanente não deve marcar rede indisponível: %+v", state)
	}
}

func TestProbeForTarget(t *testing.T) {
	if ProbeForTarget("", time.Second) != nil {
		t.Fatal("alvo vazio deveria devolver nil")
	}
	if ProbeForTarget("tcp://127.0.0.1:1", time.Second) == nil {
		t.Fatal("esperava probe TCP")
	}
	if ProbeForTarget("https://example.com", time.Second) == nil {
		t.Fatal("esperava probe HTTP")
	}
}
