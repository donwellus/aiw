package ci

import (
	"errors"
	"testing"
)

func TestClassifyErrorGoneIsPermanent(t *testing.T) {
	for _, stderr := range []string{"HTTP 410: Gone", "status code 410"} {
		err := classifyError(stderr, 1)
		if !errors.Is(err, ErrPermanent) {
			t.Fatalf("classifyError(%q) = %v, esperado ErrPermanent", stderr, err)
		}
	}
}

func TestClassifyErrorTransientAndPermanentPreserved(t *testing.T) {
	cases := []struct {
		stderr    string
		permanent bool
	}{
		{"HTTP 401: Bad credentials", true},
		{"HTTP 403: Forbidden", true},
		{"HTTP 404: Not Found", true},
		{"invalid argument", true},
		{"unknown flag", true},
		{"no such run", true},
		{"run 1 is still in progress", false},
		{"logs will be available later", false},
		{"logs not yet available", false},
		{"HTTP 429: Too Many Requests", false},
		{"HTTP 500: Internal Server Error", false},
		{"connection reset by peer", false},
		{"", false},
		{"mensagem desconhecida", false},
	}
	for _, tc := range cases {
		err := classifyError(tc.stderr, 1)
		if tc.permanent {
			if !errors.Is(err, ErrPermanent) {
				t.Fatalf("classifyError(%q) = %v, esperado ErrPermanent", tc.stderr, err)
			}
			continue
		}
		if !errors.Is(err, ErrTransient) {
			t.Fatalf("classifyError(%q) = %v, esperado ErrTransient", tc.stderr, err)
		}
	}
}
