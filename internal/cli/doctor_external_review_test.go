package cli

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const cliDoctorExternalReviewConfig = `engines:
  fake: {driver: fake}
  claude: {driver: fake}
  opencode: {driver: fake}
defaults:
  engine: fake
telemetry:
  provider: noop
tasks:
  driver: folder
  path: ./tasks
codebase:
  path: .
  remote: %s
delivery:
  mode: %s
  merge: manual
  external_review: %s
`

func initDoctorExternalReviewRepo(t *testing.T, mode, externalReview string) string {
	t.Helper()
	root := writeCLIConfig(t, fmt.Sprintf(cliDoctorExternalReviewConfig, "origin", mode, externalReview))
	initGitRepo(t, root)
	bare := filepath.Join(t.TempDir(), "origin.git")
	cliTestGit(t, "", "init", "--bare", bare)
	cliTestGit(t, root, "config", "url."+bare+".insteadOf", "https://github.com/owner/repo.git")
	cliTestGit(t, root, "remote", "add", "origin", "https://github.com/owner/repo.git")
	cliTestGit(t, root, "push", "-u", "origin", "main")
	cliTestGit(t, root, "fetch", "origin")
	cliTestGit(t, root, "remote", "set-head", "origin", "main")
	return root
}

func installDoctorGHBody(t *testing.T, body string) string {
	t.Helper()
	_, logPath := installDoctorGH(t, body)
	return logPath
}

func TestDoctorExternalReviewShowsReviewer(t *testing.T) {
	root := initDoctorExternalReviewRepo(t, "pr", "consume")
	logPath := installDoctorGHBody(t, `case "$1 $2" in
  "auth status") exit 0 ;;
  "api repos/owner/repo") echo '{"permissions":{"pull":true,"push":true,"maintain":false,"admin":false}}' ;;
  *) exit 0 ;;
esac
`)
	out, err := executeRoot(t, "--root", root, "doctor")
	if err != nil {
		t.Fatalf("doctor: %v\n%s", err, out)
	}
	for _, fragment := range []string{
		"reviewer=codebase github (owner/repo)",
		"mode=consume",
	} {
		if !strings.Contains(out, fragment) {
			t.Fatalf("doctor não imprimiu %q:\n%s", fragment, out)
		}
	}
	if strings.Contains(out, "warn external review:") {
		t.Fatalf("doctor não deveria avisar com permissões ok:\n%s", out)
	}
	if _, statErr := os.Stat(logPath); statErr != nil {
		t.Fatalf("gh fake não foi chamado: %v", statErr)
	}
}

func TestDoctorExternalReviewWarns(t *testing.T) {
	cases := []struct {
		name     string
		body     string
		want     string
		wantNoGH bool
	}{
		{
			name:     "gh ausente",
			want:     "warn external review: gh ausente",
			wantNoGH: true,
		},
		{
			name: "gh não autenticado",
			body: `case "$1 $2" in
  "auth status") echo "not logged in" >&2; exit 1 ;;
  *) exit 0 ;;
esac
`,
			want: "warn external review: gh não autenticado",
		},
		{
			name: "sem leitura",
			body: `case "$1 $2" in
  "auth status") exit 0 ;;
  "api repos/owner/repo") echo '{"permissions":{"pull":false,"push":true}}' ;;
  *) exit 0 ;;
esac
`,
			want: "warn external review: sem permissão de leitura de reviews em owner/repo",
		},
		{
			name: "sem escrita",
			body: `case "$1 $2" in
  "auth status") exit 0 ;;
  "api repos/owner/repo") echo '{"permissions":{"pull":true,"push":false,"maintain":false,"admin":false}}' ;;
  *) exit 0 ;;
esac
`,
			want: "warn external review: sem permissão de escrita para responder threads em owner/repo",
		},
		{
			name: "api inconclusiva",
			body: `case "$1 $2" in
  "auth status") exit 0 ;;
  "api repos/owner/repo") echo "HTTP 502" >&2; exit 1 ;;
  *) exit 0 ;;
esac
`,
			want: "warn external review: diagnóstico de review inconclusivo",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := initDoctorExternalReviewRepo(t, "pr", "require")
			if tc.wantNoGH {
				gitPath, err := exec.LookPath("git")
				if err != nil {
					t.Fatal(err)
				}
				bin := t.TempDir()
				if err := os.Symlink(gitPath, filepath.Join(bin, "git")); err != nil {
					t.Fatal(err)
				}
				for _, name := range []string{"claude", "opencode"} {
					if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
						t.Fatal(err)
					}
				}
				t.Setenv("PATH", bin)
			} else {
				installDoctorGHBody(t, tc.body)
			}
			out, err := executeRoot(t, "--root", root, "doctor")
			if err != nil {
				t.Fatalf("doctor não deveria falhar: %v\n%s", err, out)
			}
			if !strings.Contains(out, "reviewer=codebase github (owner/repo)") || !strings.Contains(out, "mode=require") {
				t.Fatalf("origem do reviewer ausente:\n%s", out)
			}
			if !strings.Contains(out, tc.want) {
				t.Fatalf("doctor não imprimiu %q:\n%s", tc.want, out)
			}
		})
	}
}

func TestDoctorExternalReviewFailsLocalProvider(t *testing.T) {
	root := writeCLIConfig(t, strings.Replace(
		fmt.Sprintf(cliDoctorExternalReviewConfig, "", "local", "consume"),
		"  remote: \n",
		"",
		1,
	))
	initGitRepo(t, root)
	out, err := executeRoot(t, "--root", root, "doctor")
	if err == nil {
		t.Fatalf("doctor deveria falhar para codebase local com consume:\n%s", out)
	}
	for _, fragment := range []string{"fail codebase:", "delivery.external_review", "local"} {
		if !strings.Contains(out, fragment) {
			t.Fatalf("saída sem %q:\n%s", fragment, out)
		}
	}
}

func TestDoctorExternalReviewFailsUnsupportedProvider(t *testing.T) {
	root := writeCLIConfig(t, fmt.Sprintf(cliDoctorExternalReviewConfig, "origin", "local", "require"))
	initGitRepo(t, root)
	cliTestGit(t, root, "remote", "add", "origin", "https://gitlab.com/owner/repo.git")
	out, err := executeRoot(t, "--root", root, "doctor")
	if err == nil {
		t.Fatalf("doctor deveria falhar para provider unsupported:\n%s", out)
	}
	for _, fragment := range []string{"fail codebase:", "delivery.external_review", "unsupported"} {
		if !strings.Contains(out, fragment) {
			t.Fatalf("saída sem %q:\n%s", fragment, out)
		}
	}
}

func TestDoctorExternalReviewIgnoreSkipsGH(t *testing.T) {
	root := initDoctorExternalReviewRepo(t, "pr", "ignore")
	logPath := installDoctorGHBody(t, "exit 0\n")
	out, err := executeRoot(t, "--root", root, "doctor")
	if err != nil {
		t.Fatalf("doctor: %v\n%s", err, out)
	}
	if strings.Contains(out, "external review:") {
		t.Fatalf("modo ignore não deveria diagnosticar review:\n%s", out)
	}
	if _, statErr := os.Stat(logPath); statErr == nil {
		t.Fatalf("gh não deveria ser consultado para review com ignore:\n%s", out)
	}
}
