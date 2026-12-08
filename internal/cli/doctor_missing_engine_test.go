package cli

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
)

// doctorMissingEngineConfig replica a base de doctorCodebaseConfig e adiciona o
// engine "broken" com driver de produção (claude) e binário absoluto
// inexistente. O doctor deve falhar no exec.LookPath do construtor do engine,
// independentemente do PATH do host.
const doctorMissingEngineConfig = `engines:
  fake: {driver: fake}
  claude: {driver: fake}
  opencode: {driver: fake}
  broken: {driver: claude, bin: %q}
defaults:
  engine: fake
telemetry:
  provider: noop
tasks:
  driver: folder
  path: ./tasks
codebase:
  path: .
delivery:
  mode: local
`

func TestDoctorFailsForMissingEngine(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing-claude")
	root := writeCLIConfig(t, fmt.Sprintf(doctorMissingEngineConfig, missing))
	initGitRepo(t, root)

	out, err := executeRoot(t, "--root", root, "doctor")
	if err == nil {
		t.Fatalf("doctor deveria falhar para engine com binário ausente:\n%s", out)
	}
	for _, fragment := range []string{
		"fail engine broken",
		"não encontrado",
		"ok   engine claude",
		"ok   engine opencode",
	} {
		if !strings.Contains(out, fragment) {
			t.Fatalf("doctor não imprimiu %q:\n%s", fragment, out)
		}
	}
}
