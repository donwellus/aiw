package daemonstop

import (
	"testing"

	"github.com/donwellus/aiw/internal/pipeline"
)

func TestScaledGateRecognizesSize(t *testing.T) {
	run := &pipeline.RunState{Gates: map[string]string{"size": "escalated"}}
	if got := scaledGate(run); got != "size" {
		t.Fatalf("scaledGate = %q, esperado size", got)
	}
	// Preserva a precedência dos gates existentes.
	run.Gates["spec"] = "escalated"
	if got := scaledGate(run); got != "spec" {
		t.Fatalf("scaledGate = %q, esperado spec", got)
	}
}
