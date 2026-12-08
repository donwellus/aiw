package reviewers

import (
	"reflect"
	"testing"
)

func TestDirectories(t *testing.T) {
	cases := []struct {
		name  string
		files []string
		want  []string
	}{
		{name: "vazio", files: nil, want: nil},
		{name: "raiz", files: []string{"README.md"}, want: []string{"."}},
		{name: "mesmo diretório", files: []string{"a/b.go", "a/c.go"}, want: []string{"a"}},
		{name: "aninhado", files: []string{"d/e/f.go"}, want: []string{"d/e"}},
		{name: "ordena e deduplica", files: []string{"b/x.go", "a/y.go", "b/z.go", ""}, want: []string{"a", "b"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := Directories(tc.files)
			if len(got) == 0 && len(tc.want) == 0 {
				return
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("Directories(%v) = %v; want %v", tc.files, got, tc.want)
			}
		})
	}
}

func TestSelectList(t *testing.T) {
	got := SelectList(
		[]string{" alice ", "Alice", "bob", "bob", "", "carol"},
		"ALICE",
	)
	want := []string{"bob", "carol"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("SelectList = %v; want %v", got, want)
	}
	if got := SelectList([]string{"alice"}, "alice"); len(got) != 0 {
		t.Fatalf("autor deveria ser removido: %v", got)
	}
	if got := SelectList([]string{"bot[bot]"}, ""); !reflect.DeepEqual(got, []string{"bot[bot]"}) {
		t.Fatalf("lista fixa deve manter bots: %v", got)
	}
}

func review(login string, bot bool) Review {
	return Review{Author: Author{Login: login, IsBot: bot}}
}

func pr(number int, files []string, reviews ...Review) PR {
	prFiles := make([]File, 0, len(files))
	for _, file := range files {
		prFiles = append(prFiles, File{Path: file})
	}
	return PR{Number: number, Files: prFiles, Reviews: reviews}
}

func TestSelectAutoExactDirectory(t *testing.T) {
	history := []PR{
		pr(1, []string{"a/b.go"}, review("bob", false)),
		pr(2, []string{"a/b/c.go"}, review("carol", false)),
		pr(3, []string{"ab/c.go"}, review("dave", false)),
		pr(4, []string{"b/a.go"}, review("erin", false)),
	}
	got := SelectAuto(history, []string{"a"}, "", 5)
	if !reflect.DeepEqual(got, []string{"bob"}) {
		t.Fatalf("SelectAuto = %v; esperado somente bob", got)
	}
	got = SelectAuto(history, []string{"a/b"}, "", 5)
	if !reflect.DeepEqual(got, []string{"carol"}) {
		t.Fatalf("diretório aninhado = %v; esperado carol", got)
	}
}

func TestSelectAutoCountsOncePerPR(t *testing.T) {
	history := []PR{
		pr(1, []string{"README.md"}, review("bob", false), review("bob", false), review("carol", false)),
		pr(2, []string{"README.md"}, review("carol", false)),
	}
	got := SelectAuto(history, []string{"."}, "", 5)
	want := []string{"carol", "bob"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("SelectAuto = %v; want %v", got, want)
	}
}

func TestSelectAutoExcludesAuthorAndBots(t *testing.T) {
	history := []PR{
		pr(1, []string{"README.md"},
			review("Alice", false),
			review("dependabot[bot]", false),
			review("renovate", true),
			review("bob", false),
		),
		pr(2, []string{"README.md"},
			review("alice", false),
			review("carol", false),
		),
	}
	got := SelectAuto(history, []string{"."}, "ALICE", 10)
	want := []string{"bob", "carol"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("SelectAuto = %v; want %v", got, want)
	}
}

func TestSelectAutoTieBreaksByLogin(t *testing.T) {
	history := []PR{
		pr(1, []string{"README.md"}, review("bob", false), review("alice", false)),
		pr(2, []string{"README.md"}, review("bob", false), review("alice", false)),
	}
	got := SelectAuto(history, []string{"."}, "", 2)
	want := []string{"alice", "bob"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("SelectAuto = %v; want %v", got, want)
	}
}

func TestSelectAutoTruncates(t *testing.T) {
	history := []PR{
		pr(1, []string{"README.md"}, review("alice", false), review("bob", false), review("carol", false)),
	}
	got := SelectAuto(history, []string{"."}, "", 2)
	want := []string{"alice", "bob"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("SelectAuto = %v; want %v", got, want)
	}
	if got := SelectAuto(history, []string{"."}, "", 0); len(got) != 0 {
		t.Fatalf("count=0 deveria retornar vazio: %v", got)
	}
}

func TestSelectAutoEmptyCases(t *testing.T) {
	if got := SelectAuto(nil, []string{"."}, "", 2); len(got) != 0 {
		t.Fatalf("histórico vazio = %v", got)
	}
	history := []PR{pr(1, []string{"a/b.go"}, review("bob", false))}
	if got := SelectAuto(history, []string{"."}, "", 2); len(got) != 0 {
		t.Fatalf("nenhum diretório correspondente = %v", got)
	}
	if got := SelectAuto(history, nil, "", 2); len(got) != 0 {
		t.Fatalf("sem diretórios = %v", got)
	}
}

func TestParseHistory(t *testing.T) {
	if got, err := ParseHistory(nil); err != nil || len(got) != 0 {
		t.Fatalf("vazio = %v, %v", got, err)
	}
	if got, err := ParseHistory([]byte("[]")); err != nil || got == nil || len(got) != 0 {
		t.Fatalf("[] = %v, %v", got, err)
	}
	data := []byte(`[{"number":1,"files":[{"path":"a/b.go"}],"reviews":[{"author":{"login":"bob"}}]}]`)
	got, err := ParseHistory(data)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Files[0].Path != "a/b.go" || got[0].Reviews[0].Author.Login != "bob" {
		t.Fatalf("histórico = %+v", got)
	}
	if _, err := ParseHistory([]byte("{")); err == nil {
		t.Fatal("JSON inválido deveria falhar")
	}
}
