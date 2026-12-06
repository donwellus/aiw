package netcheck

import (
	"math/rand"
	"sync"
	"time"
)

// Backoff calcula atrasos exponenciais com jitter multiplicativo. A fonte de
// aleatoriedade é injetável (seed) para testes determinísticos.
type Backoff struct {
	Initial time.Duration
	Max     time.Duration
	Jitter  float64

	mu  sync.Mutex
	rnd *rand.Rand
}

// NewBackoff cria um Backoff. initial/max são normalizados para valores
// positivos; jitter é limitado a [0,1].
func NewBackoff(initial, max time.Duration, jitter float64, seed int64) *Backoff {
	if initial <= 0 {
		initial = 5 * time.Second
	}
	if max <= 0 {
		max = 5 * time.Minute
	}
	if max < initial {
		max = initial
	}
	if jitter < 0 {
		jitter = 0
	}
	if jitter > 1 {
		jitter = 1
	}
	return &Backoff{
		Initial: initial,
		Max:     max,
		Jitter:  jitter,
		rnd:     rand.New(rand.NewSource(seed)),
	}
}

// Seed substitui a fonte de aleatoriedade por uma determinística.
func (b *Backoff) Seed(seed int64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.rnd = rand.New(rand.NewSource(seed))
}

// Delay retorna o atraso para a tentativa informada (>= 1).
func (b *Backoff) Delay(attempt int) time.Duration {
	if attempt < 1 {
		attempt = 1
	}
	base := b.Initial
	max := b.Max
	if base <= 0 {
		base = 5 * time.Second
	}
	if max <= 0 {
		max = base
	}
	for i := 1; i < attempt; i++ {
		if base >= max {
			base = max
			break
		}
		if base > max/2 {
			base = max
			break
		}
		base *= 2
	}
	if base > max {
		base = max
	}

	jitter := b.Jitter
	if jitter <= 0 {
		return base
	}
	b.mu.Lock()
	if b.rnd == nil {
		b.rnd = rand.New(rand.NewSource(time.Now().UnixNano()))
	}
	// rand.Float64() ∈ [0,1) => fator ∈ [1-jitter, 1+jitter).
	factor := 1 + jitter*(2*b.rnd.Float64()-1)
	b.mu.Unlock()
	if factor < 0 {
		factor = 0
	}
	delay := time.Duration(float64(base) * factor)
	if delay < 0 {
		delay = 0
	}
	if delay > max {
		delay = max
	}
	return delay
}

// ShouldRetry informa se ainda há tentativas disponíveis. maxRetries é o total
// de tentativas; attempts < maxRetries significa que pode tentar de novo.
func ShouldRetry(attempts, maxRetries int) bool {
	if maxRetries < 1 {
		maxRetries = 1
	}
	return attempts < maxRetries
}
