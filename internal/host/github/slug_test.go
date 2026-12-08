package github

import "testing"

func TestSlugFromRemote(t *testing.T) {
	cases := map[string]string{
		"https://github.com/owner/repo.git":    "owner/repo",
		"https://github.com/owner/repo":        "owner/repo",
		"https://github.com/owner/repo/":       "owner/repo",
		"git@github.com:owner/repo.git":        "owner/repo",
		"ssh://git@github.com/owner/repo.git":  "owner/repo",
		"ssh://git@github.com/owner/repo":      "owner/repo",
		"https://gitlab.com/owner/repo.git":    "",
		"git@gitlab.com:owner/repo.git":        "",
		"https://github.com/owner/repo/tree/x": "",
		"github.com:owner/repo.git":            "",
		"":                                     "",
	}
	for raw, want := range cases {
		got, ok := SlugFromRemote(raw)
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

func TestSlugFromPullRequestURL(t *testing.T) {
	cases := map[string]string{
		"https://github.com/owner/repo/pull/10":       "owner/repo",
		"https://github.com/owner/repo/pull/10/":      "owner/repo",
		"https://github.com/owner/repo/pull/10/files": "",
		"https://github.com/owner/repo":               "",
		"https://gitlab.com/owner/repo/pull/10":       "",
		"https://github.com/owner/repo/issues/10":     "",
		"": "",
	}
	for raw, want := range cases {
		got, ok := SlugFromPullRequestURL(raw)
		if want == "" {
			if ok {
				t.Fatalf("SlugFromPullRequestURL(%q) = %q; esperado inválido", raw, got)
			}
			continue
		}
		if !ok || got != want {
			t.Fatalf("SlugFromPullRequestURL(%q) = %q, %v; esperado %q", raw, got, ok, want)
		}
	}
}
