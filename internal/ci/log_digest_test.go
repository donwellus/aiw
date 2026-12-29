package ci

import (
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

var updateLogDigestGolden = flag.Bool("update-log-digest", false, "atualiza golden files de log_digest")

type logDigestGolden struct {
	Strategy      string   `json:"strategy"`
	OriginalBytes int      `json:"original_bytes"`
	ShownBytes    int      `json:"shown_bytes"`
	LinesTotal    int      `json:"lines_total"`
	LinesShown    int      `json:"lines_shown"`
	Truncated     bool     `json:"truncated"`
	Text          string   `json:"text"`
	FailureIndex  []string `json:"failure_index"`
	OmittedRanges []string `json:"omitted_ranges"`
}

func snapshotDigest(d LogDigest) logDigestGolden {
	failureIndex := d.FailureIndex
	if failureIndex == nil {
		failureIndex = []string{}
	}
	omitted := d.OmittedRanges
	if omitted == nil {
		omitted = []string{}
	}
	return logDigestGolden{
		Strategy:      string(d.Strategy),
		OriginalBytes: d.OriginalBytes,
		ShownBytes:    d.ShownBytes,
		LinesTotal:    d.LinesTotal,
		LinesShown:    d.LinesShown,
		Truncated:     d.Truncated,
		Text:          d.Text,
		FailureIndex:  failureIndex,
		OmittedRanges: omitted,
	}
}

func TestLogDigestGolden(t *testing.T) {
	cases := []struct {
		name  string
		limit int
	}{
		{"test_failure_at_end", 600},
		{"go_test_json", 1200},
		{"go_test_json_ansi", 1200},
		{"golangci_lint", 1200},
		{"golangci_lint_index", 200},
		{"golangci_lint_interleaved", 180},
		{"collapsed_failure_window", 200},
		{"panic_stack", 900},
		{"ansi_progress", 4096},
		{"repeated_lines", 4096},
		{"repeated_assertion", 4096},
		{"short_unchanged", 4096},
		{"crlf_utf8", 4096},
		{"redaction", 2000},
		{"unknown_head_tail", 150},
		{"tiny_max", 8},
		{"utf8_cut", 60},
	}
	dir := filepath.Join("testdata", "log_digest")
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			input, err := os.ReadFile(filepath.Join(dir, tc.name+".in"))
			if err != nil {
				t.Fatal(err)
			}
			d := DigestLogForPrompt(string(input), tc.limit)
			if len(d.Text) > tc.limit {
				t.Fatalf("len(Text)=%d excede maxBytes=%d", len(d.Text), tc.limit)
			}
			if !utf8.ValidString(d.Text) {
				t.Fatalf("Text não é UTF-8 válido")
			}
			if d.ShownBytes != len(d.Text) {
				t.Fatalf("ShownBytes=%d, len(Text)=%d", d.ShownBytes, len(d.Text))
			}
			if d.OriginalBytes != len(input) {
				t.Fatalf("OriginalBytes=%d, len(input)=%d", d.OriginalBytes, len(input))
			}
			got, err := json.MarshalIndent(snapshotDigest(d), "", "  ")
			if err != nil {
				t.Fatal(err)
			}
			got = append(got, '\n')
			goldenPath := filepath.Join(dir, tc.name+".golden")
			if *updateLogDigestGolden {
				if err := os.WriteFile(goldenPath, got, 0o644); err != nil {
					t.Fatal(err)
				}
				return
			}
			want, err := os.ReadFile(goldenPath)
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != string(want) {
				t.Fatalf("golden divergente:\n--- got ---\n%s\n--- want ---\n%s", got, want)
			}
		})
	}
}

func TestLogDigestContractAssertions(t *testing.T) {
	t.Run("log curto inalterado", func(t *testing.T) {
		input := "ok\nshort log\n"
		d := DigestLogForPrompt(input, 4096)
		if d.Strategy != LogDigestFull || d.Truncated {
			t.Fatalf("strategy=%s truncated=%v", d.Strategy, d.Truncated)
		}
		if d.Text != input {
			t.Fatalf("Text=%q, quer %q", d.Text, input)
		}
		if strings.Contains(d.Text, "[L") {
			t.Fatalf("full não deveria ter prefixos [L: %q", d.Text)
		}
	})

	t.Run("falha no fim preservada", func(t *testing.T) {
		var b strings.Builder
		for i := 0; i < 200; i++ {
			b.WriteString("linha neutra de saída\n")
		}
		b.WriteString("--- FAIL: TestFim (0.00s)\n")
		b.WriteString("    fim_test.go:12: expected 1 got 2\n")
		b.WriteString("FAIL\n")
		d := DigestLogForPrompt(b.String(), 500)
		if d.Strategy != LogDigestFailureWindow {
			t.Fatalf("strategy=%s", d.Strategy)
		}
		for _, want := range []string{"--- FAIL: TestFim", "[L"} {
			if !strings.Contains(d.Text, want) {
				t.Fatalf("Text sem %q:\n%s", want, d.Text)
			}
		}
		if len(d.FailureIndex) == 0 || !strings.Contains(strings.Join(d.FailureIndex, "\n"), "FAIL") {
			t.Fatalf("FailureIndex=%v", d.FailureIndex)
		}
		if len(d.OmittedRanges) == 0 {
			t.Fatal("sem faixas omitidas")
		}
	})

	t.Run("stack não colapsa", func(t *testing.T) {
		frame := "\tpkg/file.go:10 +0x1"
		input := "panic: boom\ngoroutine 1 [running]:\n" + frame + "\n" + frame + "\n" + frame + "\n"
		d := DigestLogForPrompt(input, 4096)
		if strings.Contains(d.Text, "linhas repetidas") {
			t.Fatalf("stack foi colapsado:\n%s", d.Text)
		}
		if strings.Count(d.Text, frame) != 3 {
			t.Fatalf("frames perdidos:\n%s", d.Text)
		}
	})

	t.Run("repetidas colapsam em full com marcador", func(t *testing.T) {
		input := "same\nsame\nsame\nsame\n"
		d := DigestLogForPrompt(input, 4096)
		if d.Strategy != LogDigestFull || !d.Truncated {
			t.Fatalf("strategy=%s truncated=%v", d.Strategy, d.Truncated)
		}
		if !strings.Contains(d.Text, "[L1-L4] (4 linhas repetidas) same") {
			t.Fatalf("marcador de colapso ausente: %q", d.Text)
		}
	})

	t.Run("redaction antes do digest", func(t *testing.T) {
		input := "token ghp_abcdefghijklmnop\npassword=hunter2\nFAIL\n"
		d := DigestLogForPrompt(input, 2000)
		combined := d.Text + "\n" + strings.Join(d.FailureIndex, "\n") + "\n" + strings.Join(d.OmittedRanges, "\n")
		for _, secret := range []string{"ghp_abcdefghijklmnop", "hunter2"} {
			if strings.Contains(combined, secret) {
				t.Fatalf("segredo %q vazou no digest", secret)
			}
		}
	})

	t.Run("golangci faixas omitidas excluem linhas exibidas", func(t *testing.T) {
		input, err := os.ReadFile(filepath.Join("testdata", "log_digest", "golangci_lint_interleaved.in"))
		if err != nil {
			t.Fatal(err)
		}
		d := DigestLogForPrompt(string(input), 180)
		if d.Strategy != LogDigestIndex {
			t.Fatalf("strategy=%s, quer index", d.Strategy)
		}
		if got := strings.Join(d.OmittedRanges, ","); got != "L2,L4-L5" {
			t.Fatalf("OmittedRanges=%q, quer %q", got, "L2,L4-L5")
		}
		for _, shown := range []string{"[L1]", "[L3]"} {
			if !strings.Contains(d.Text, shown) {
				t.Fatalf("Text sem linha exibida %q:\n%s", shown, d.Text)
			}
		}
		for _, omitted := range []string{"[L2]", "[L4]", "[L5]"} {
			if strings.Contains(d.Text, omitted) {
				t.Fatalf("Text contém linha omitida %q:\n%s", omitted, d.Text)
			}
		}
	})

	t.Run("maxBytes muito pequeno", func(t *testing.T) {
		input := "FAIL\nmore\n"
		for limit := 1; limit <= 16; limit++ {
			d := DigestLogForPrompt(input, limit)
			if len(d.Text) > limit {
				t.Fatalf("limit=%d len(Text)=%d", limit, len(d.Text))
			}
			if !utf8.ValidString(d.Text) {
				t.Fatalf("limit=%d Text inválido", limit)
			}
		}
	})

	t.Run("maxBytes zero usa default", func(t *testing.T) {
		d := DigestLogForPrompt("abc\n", 0)
		if d.Text != "abc\n" || d.Strategy != LogDigestFull {
			t.Fatalf("digest=%+v", d)
		}
	})
}

func TestTruncateCaptureLog(t *testing.T) {
	t.Run("acima do teto preserva falha e cauda", func(t *testing.T) {
		secret := "ghp_abcdefghijklmnop"
		payload := "token " + secret + "\n" + strings.Repeat("linha de log comum\n", 200) + "--- FAIL: TestCapture\n"
		out, truncated, original := TruncateCaptureLog(payload, 600)
		if !truncated || original != len(payload) {
			t.Fatalf("truncated=%v original=%d quer=%d", truncated, original, len(payload))
		}
		if len(out) > 600 || !utf8.ValidString(out) {
			t.Fatalf("saída inválida: len=%d", len(out))
		}
		if strings.Contains(out, secret) {
			t.Fatal("segredo vazou")
		}
		for _, want := range []string{"--- FAIL: TestCapture", "omitid"} {
			if !strings.Contains(out, want) {
				t.Fatalf("saída sem %q:\n%s", want, out)
			}
		}
	})

	t.Run("abaixo do teto inalterado", func(t *testing.T) {
		payload := "token ghp_abcdefghijklmnop\nok\n"
		out, truncated, original := TruncateCaptureLog(payload, 1024)
		if truncated || original != len(payload) {
			t.Fatalf("truncated=%v original=%d", truncated, original)
		}
		if out != RedactSecrets(payload) {
			t.Fatalf("saída alterada: %q", out)
		}
	})
}
