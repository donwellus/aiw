package cli

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	hostgithub "github.com/donwellus/aiw/internal/host/github"
)

const cliDoctorDelegatedConfig = `engines:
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
  remote: origin
delivery:
  mode: pr
  merge: %s
`

func cliTestGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	if dir != "" {
		cmd.Dir = dir
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
}

func initDoctorGitHubRepo(t *testing.T, merge string) string {
	t.Helper()
	root := writeCLIConfig(t, fmt.Sprintf(cliDoctorDelegatedConfig, merge))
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

func installDoctorGH(t *testing.T, body string) (string, string) {
	t.Helper()
	dir := t.TempDir()
	logPath := filepath.Join(dir, "gh.log")
	script := "#!/bin/sh\necho \"$*\" >> " + fmt.Sprintf("%q", logPath) + "\n" + body
	if err := os.WriteFile(filepath.Join(dir, "gh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return dir, logPath
}

func TestDoctorDelegatedWarnsMissingAutoMergeAndProtection(t *testing.T) {
	root := initDoctorGitHubRepo(t, "delegated")
	installDoctorGH(t, `case "$*" in
  "api repos/owner/repo") echo '{"allow_auto_merge":false}' ;;
  "api repos/owner/repo/branches/main/protection") echo '{"message":"Not Found"}' >&2; exit 1 ;;
  "api repos/owner/repo/rulesets?includes_parents=true") echo '[]' ;;
  *) echo '{}' ;;
esac
`)
	out, err := executeRoot(t, "--root", root, "doctor")
	if err != nil {
		t.Fatalf("doctor não deveria falhar: %v\n%s", err, out)
	}
	for _, fragment := range []string{
		"warn delivery delegated: auto-merge não permitido em owner/repo",
		"warn delivery delegated: branch main sem required reviews",
	} {
		if !strings.Contains(out, fragment) {
			t.Fatalf("doctor não imprimiu %q:\n%s", fragment, out)
		}
	}
	if strings.Contains(out, "fail delivery delegated") {
		t.Fatalf("diagnóstico delegated não pode falhar:\n%s", out)
	}
}

func TestDoctorDelegatedOK(t *testing.T) {
	root := initDoctorGitHubRepo(t, "delegated")
	installDoctorGH(t, `case "$*" in
  "api repos/owner/repo") echo '{"allow_auto_merge":true}' ;;
  "api repos/owner/repo/branches/main/protection") echo '{"required_pull_request_reviews":{"required_approving_review_count":1}}' ;;
  *) echo '{}' ;;
esac
`)
	out, err := executeRoot(t, "--root", root, "doctor")
	if err != nil {
		t.Fatalf("doctor: %v\n%s", err, out)
	}
	if !strings.Contains(out, "ok   delivery delegated: auto-merge e required reviews configurados") {
		t.Fatalf("doctor sem ok delegated:\n%s", out)
	}
	if strings.Contains(out, "warn delivery delegated:") {
		t.Fatalf("doctor não deveria avisar:\n%s", out)
	}
}

func TestDoctorDelegatedRulesetWithRequiredReviews(t *testing.T) {
	root := initDoctorGitHubRepo(t, "delegated")
	installDoctorGH(t, `case "$*" in
  "api repos/owner/repo") echo '{"allow_auto_merge":true}' ;;
  "api repos/owner/repo/branches/main/protection") exit 1 ;;
  "api repos/owner/repo/rulesets?includes_parents=true") echo '[{"id":7,"target":"branch","enforcement":"active","conditions":{"ref_name":{"include":["~DEFAULT_BRANCH"],"exclude":[]}}}]' ;;
  "api repos/owner/repo/rulesets/7") echo '{"rules":[{"type":"pull_request","parameters":{"required_approving_review_count":1}}]}' ;;
  *) echo '{}' ;;
esac
`)
	out, err := executeRoot(t, "--root", root, "doctor")
	if err != nil {
		t.Fatalf("doctor: %v\n%s", err, out)
	}
	if !strings.Contains(out, "ok   delivery delegated: auto-merge e required reviews configurados") {
		t.Fatalf("ruleset não foi reconhecido:\n%s", out)
	}
}

func TestDoctorDelegatedInconclusiveOnGhError(t *testing.T) {
	root := initDoctorGitHubRepo(t, "delegated")
	installDoctorGH(t, "exit 1\n")
	out, err := executeRoot(t, "--root", root, "doctor")
	if err != nil {
		t.Fatalf("doctor não deveria falhar: %v\n%s", err, out)
	}
	for _, fragment := range []string{
		"warn delivery delegated: não foi possível consultar auto-merge em owner/repo",
		"warn delivery delegated: branch main sem required reviews",
	} {
		if !strings.Contains(out, fragment) {
			t.Fatalf("doctor não imprimiu %q:\n%s", fragment, out)
		}
	}
}

func TestDoctorSkipsDelegatedForManualAutoLocal(t *testing.T) {
	for _, merge := range []string{"manual", "auto"} {
		t.Run(merge, func(t *testing.T) {
			root := initDoctorGitHubRepo(t, merge)
			_, logPath := installDoctorGH(t, "echo '{}'\n")
			out, err := executeRoot(t, "--root", root, "doctor")
			if err != nil {
				t.Fatalf("doctor: %v\n%s", err, out)
			}
			if _, err := os.Stat(logPath); err == nil {
				t.Fatalf("gh não deveria ser consultado para merge=%s:\n%s", merge, out)
			}
			if strings.Contains(out, "delivery delegated") {
				t.Fatalf("doctor não deveria diagnosticar delegated para merge=%s:\n%s", merge, out)
			}
		})
	}
}

func TestDoctorSkipsDelegatedForLocalMode(t *testing.T) {
	config := strings.Replace(
		fmt.Sprintf(cliDoctorDelegatedConfig, "delegated"),
		"  mode: pr\n",
		"  mode: local\n",
		1,
	)
	root := writeCLIConfig(t, config)
	initGitRepo(t, root)
	_, logPath := installDoctorGH(t, "echo '{}'\n")
	out, err := executeRoot(t, "--root", root, "doctor")
	if err != nil {
		t.Fatalf("doctor: %v\n%s", err, out)
	}
	if _, err := os.Stat(logPath); err == nil {
		t.Fatalf("gh não deveria ser consultado em delivery local:\n%s", out)
	}
}

func TestGitHubSlugFromRemote(t *testing.T) {
	cases := map[string]string{
		"https://github.com/owner/repo.git":    "owner/repo",
		"https://github.com/owner/repo":        "owner/repo",
		"git@github.com:owner/repo.git":        "owner/repo",
		"ssh://git@github.com/owner/repo.git":  "owner/repo",
		"ssh://git@github.com/owner/repo":      "owner/repo",
		"https://gitlab.com/owner/repo.git":    "",
		"git@gitlab.com:owner/repo.git":        "",
		"https://github.com/owner/repo/tree/x": "",
		"":                                     "",
	}
	for raw, want := range cases {
		got, ok := hostgithub.SlugFromRemote(raw)
		if want == "" {
			if ok {
				t.Fatalf("SlugFromRemote(%q) = %q; esperado inválido", raw, got)
			}
			continue
		}
		if !ok || got != want {
			t.Fatalf("SlugFromRemote(%q) = %q, %v; esperado %q", raw, got, ok, want)
		}
	}
}

func TestRulesetAppliesToBranch(t *testing.T) {
	summary := rulesetSummary{Target: "branch", Enforcement: "active"}
	summary.Conditions.RefName.Include = []string{"refs/heads/main"}
	if !rulesetAppliesToBranch(summary, "main") {
		t.Fatal("refs/heads/main deveria aplicar")
	}
	summary.Conditions.RefName.Include = []string{"~ALL"}
	if !rulesetAppliesToBranch(summary, "main") {
		t.Fatal("~ALL deveria aplicar")
	}
	summary.Conditions.RefName.Include = []string{"refs/heads/release/*"}
	if rulesetAppliesToBranch(summary, "main") {
		t.Fatal("glob de release não deveria aplicar à main")
	}
	summary.Conditions.RefName.Include = []string{"~ALL"}
	summary.Conditions.RefName.Exclude = []string{"refs/heads/main"}
	if rulesetAppliesToBranch(summary, "main") {
		t.Fatal("exclude deveria remover a branch")
	}
}
