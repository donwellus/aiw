package netcheck

import (
	"context"
	"sync"
	"time"
)

// Probe é uma sonda de conectividade. Deve retornar um erro bruto; a decisão de
// indisponibilidade é feita pelo Monitor via IsNetwork.
type Probe func(ctx context.Context) error

// HealthState descreve o estado observado da conectividade.
type HealthState struct {
	Available   bool
	Attempts    int
	LastError   string
	LastCheckAt time.Time
	NextCheckAt time.Time
}

// Monitor executa um Probe periodicamente e mantém o estado de disponibilidade.
type Monitor struct {
	probe    Probe
	interval time.Duration
	backoff  *Backoff

	mu          sync.Mutex
	available   bool
	attempts    int
	lastError   string
	lastCheckAt time.Time
	nextCheckAt time.Time
}

// NewMonitor cria um monitor. O estado inicial assume conectividade disponível.
func NewMonitor(probe Probe, interval time.Duration, backoff *Backoff) *Monitor {
	if interval <= 0 {
		interval = 30 * time.Second
	}
	if backoff == nil {
		backoff = NewBackoff(5*time.Second, 5*time.Minute, 0.2, time.Now().UnixNano())
	}
	return &Monitor{probe: probe, interval: interval, backoff: backoff, available: true}
}

// Check executa a sonda. Retorna o estado, se houve restauração e se houve
// transição para indisponível.
func (m *Monitor) Check(ctx context.Context) (HealthState, bool, bool) {
	m.mu.Lock()
	probe := m.probe
	m.mu.Unlock()

	var err error
	if probe != nil {
		err = probe(ctx)
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now().UTC()
	m.lastCheckAt = now

	if err == nil || !IsNetwork(err) {
		restored := !m.available
		m.available = true
		m.attempts = 0
		if err != nil {
			m.lastError = err.Error()
		} else {
			m.lastError = ""
		}
		m.nextCheckAt = now.Add(m.interval)
		return m.stateLocked(), restored, false
	}

	unavailable := m.available
	m.available = false
	m.attempts++
	m.lastError = err.Error()
	m.nextCheckAt = now.Add(m.backoff.Delay(m.attempts))
	return m.stateLocked(), false, unavailable
}

func (m *Monitor) stateLocked() HealthState {
	return HealthState{
		Available:   m.available,
		Attempts:    m.attempts,
		LastError:   m.lastError,
		LastCheckAt: m.lastCheckAt,
		NextCheckAt: m.nextCheckAt,
	}
}

// State retorna um snapshot do estado atual.
func (m *Monitor) State() HealthState {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.stateLocked()
}
