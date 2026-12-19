package pipeline

import (
	"strings"
	"testing"
)

const sampleReviewDiff = `diff --git a/README.md b/README.md
index 1111111..2222222 100644
--- a/README.md
+++ b/README.md
@@ -1,2 +1,5 @@
 context
-old
+new
++++plus
+extra
--minus
diff --git a/old.txt b/old.txt
deleted file mode 100644
--- a/old.txt
+++ /dev/null
@@ -1 +0,0 @@
-gone
diff --git a/img.png b/img.png
new file mode 100644
index 0000000..1111111
Binary files /dev/null and b/img.png differ
diff --git "a/old name.txt" "b/new name.txt"
similarity index 100%
rename from old name.txt
rename to new name.txt
diff --git a/z/data.bin b/z/data.bin
GIT binary patch
literal 0
HcmV?d00001
diff --git a/dir with spaces/file.txt b/dir with spaces/file.txt
--- a/dir with spaces/file.txt
+++ b/dir with spaces/file.txt
@@ -1 +1 @@
-a
+b
`

func TestParseDiffFiles(t *testing.T) {
	files := parseDiffFiles(sampleReviewDiff)
	if len(files) != 6 {
		t.Fatalf("arquivos = %d, quer 6: %+v", len(files), files)
	}
	byPath := map[string]diffFile{}
	totalBytes := 0
	for _, f := range files {
		byPath[f.Path] = f
		totalBytes += f.Bytes
		if f.Bytes <= 0 {
			t.Fatalf("Bytes de %s = %d", f.Path, f.Bytes)
		}
	}
	if totalBytes != len(sampleReviewDiff) {
		t.Fatalf("soma de Bytes = %d, len(patch) = %d", totalBytes, len(sampleReviewDiff))
	}

	readme, ok := byPath["README.md"]
	if !ok {
		t.Fatalf("README.md ausente: %+v", files)
	}
	if readme.Added != 3 || readme.Removed != 2 || readme.Binary {
		t.Fatalf("README.md = %+v", readme)
	}
	old, ok := byPath["old.txt"]
	if !ok {
		t.Fatalf("old.txt ausente: %+v", files)
	}
	if old.Added != 0 || old.Removed != 1 {
		t.Fatalf("old.txt = %+v", old)
	}
	img, ok := byPath["img.png"]
	if !ok || !img.Binary || img.Added != 0 || img.Removed != 0 {
		t.Fatalf("img.png = %+v", img)
	}
	renamed, ok := byPath["new name.txt"]
	if !ok || renamed.Added != 0 || renamed.Removed != 0 {
		t.Fatalf("new name.txt = %+v", renamed)
	}
	bin, ok := byPath["z/data.bin"]
	if !ok || !bin.Binary || bin.Added != 0 || bin.Removed != 0 {
		t.Fatalf("z/data.bin = %+v", bin)
	}
	spaces, ok := byPath["dir with spaces/file.txt"]
	if !ok || spaces.Added != 1 || spaces.Removed != 1 {
		t.Fatalf("dir with spaces/file.txt = %+v", spaces)
	}
}

func TestParseDiffFilesUnifiedFallback(t *testing.T) {
	patch := `--- a/one.txt
+++ b/one.txt
@@ -1 +1 @@
-x
+y
--- a/deleted.txt
+++ /dev/null
@@ -1 +0,0 @@
-z
`
	files := parseDiffFiles(patch)
	if len(files) != 2 {
		t.Fatalf("arquivos = %d: %+v", len(files), files)
	}
	byPath := map[string]diffFile{}
	for _, f := range files {
		byPath[f.Path] = f
	}
	if byPath["one.txt"].Added != 1 || byPath["one.txt"].Removed != 1 {
		t.Fatalf("one.txt = %+v", byPath["one.txt"])
	}
	if byPath["deleted.txt"].Added != 0 || byPath["deleted.txt"].Removed != 1 {
		t.Fatalf("deleted.txt = %+v", byPath["deleted.txt"])
	}
}

func TestParseDiffFilesAggregatesDuplicatePath(t *testing.T) {
	patch := `diff --git a/dup.txt b/dup.txt
--- a/dup.txt
+++ b/dup.txt
@@ -1 +1 @@
-a
+b
diff --git a/dup.txt b/dup.txt
--- a/dup.txt
+++ b/dup.txt
@@ -1 +1 @@
-c
+d
`
	files := parseDiffFiles(patch)
	if len(files) != 1 {
		t.Fatalf("arquivos = %d: %+v", len(files), files)
	}
	if files[0].Added != 2 || files[0].Removed != 2 || files[0].Bytes != len(patch) {
		t.Fatalf("dup.txt = %+v", files[0])
	}
}

func TestFormatDiffIndexOrdersByPath(t *testing.T) {
	files := []diffFile{
		{Path: "z.go", Added: 2, Removed: 1},
		{Path: "a/p.png", Binary: true, Bytes: 10},
		{Path: "m|x.go", Added: 1, Removed: 3},
	}
	index := formatDiffIndex(files)
	lines := strings.Split(strings.TrimSpace(index), "\n")
	if len(lines) != 5 {
		t.Fatalf("linhas do índice = %d:\n%s", len(lines), index)
	}
	wantOrder := []string{
		"| a/p.png | 0 | 0 | sim |",
		"| m\\|x.go | 1 | 3 | não |",
		"| z.go | 2 | 1 | não |",
	}
	for i, want := range wantOrder {
		if lines[i+2] != want {
			t.Fatalf("linha %d = %q, quer %q\n%s", i+2, lines[i+2], want, index)
		}
	}
}

func TestPartitionReviewPartsDeterministic(t *testing.T) {
	files := []diffFile{
		{Path: "b/c.txt", Bytes: 100},
		{Path: "a/z.go", Bytes: 25},
		{Path: "root.txt", Bytes: 40},
		{Path: "a/x.go", Bytes: 30},
		{Path: "a/y.go", Bytes: 20},
	}
	parts := partitionReviewParts(files, 60)
	if len(parts) != 4 {
		t.Fatalf("partes = %d, quer 4: %+v", len(parts), parts)
	}
	wantFiles := [][]string{
		{"root.txt"},
		{"a/x.go", "a/y.go"},
		{"a/z.go"},
		{"b/c.txt"},
	}
	wantBytes := []int{40, 50, 25, 100}
	for i, part := range parts {
		if part.Number != i+1 {
			t.Fatalf("parte %d Number = %d", i, part.Number)
		}
		if strings.Join(part.Files, ",") != strings.Join(wantFiles[i], ",") {
			t.Fatalf("parte %d Files = %v, quer %v", i+1, part.Files, wantFiles[i])
		}
		if part.Bytes != wantBytes[i] {
			t.Fatalf("parte %d Bytes = %d, quer %d", i+1, part.Bytes, wantBytes[i])
		}
	}
}

func TestPartitionReviewPartsGroupFitsSinglePart(t *testing.T) {
	files := []diffFile{
		{Path: "a/2.go", Bytes: 20},
		{Path: "a/1.go", Bytes: 20},
	}
	parts := partitionReviewParts(files, 60)
	if len(parts) != 1 || strings.Join(parts[0].Files, ",") != "a/1.go,a/2.go" {
		t.Fatalf("partes = %+v", parts)
	}
}

func TestPartitionReviewPartsIgnoresDiffSectionOrder(t *testing.T) {
	head := "diff --git a/a/x.go b/a/x.go\n--- a/a/x.go\n+++ b/a/x.go\n@@ -1 +1 @@\n-a\n+" + strings.Repeat("x", 120) + "\n"
	tail := "diff --git a/a/y.go b/a/y.go\n--- a/a/y.go\n+++ b/a/y.go\n@@ -1 +1 @@\n-b\n+" + strings.Repeat("y", 120) + "\n"
	first := parseDiffFiles(head + tail)
	second := parseDiffFiles(tail + head)
	pa := partitionReviewParts(first, 200)
	pb := partitionReviewParts(second, 200)
	if len(pa) != 2 || len(pb) != 2 {
		t.Fatalf("partes = %d/%d, quer 2/2: %+v / %+v", len(pa), len(pb), pa, pb)
	}
	for i := range pa {
		if strings.Join(pa[i].Files, ",") != strings.Join(pb[i].Files, ",") {
			t.Fatalf("partição diverge na ordem invertida: %+v vs %+v", pa, pb)
		}
	}
	if strings.Join(pa[0].Files, ",") != "a/x.go" || strings.Join(pa[1].Files, ",") != "a/y.go" {
		t.Fatalf("partição inesperada: %+v", pa)
	}
}

func TestRenderCoverageTableValid(t *testing.T) {
	files := []diffFile{{Path: "a/1.go"}, {Path: "a/2.go"}, {Path: "b/3.go"}}
	parts := []reviewPart{
		{Number: 1, Files: []string{"a/1.go", "a/2.go"}},
		{Number: 2, Files: []string{"b/3.go"}},
	}
	table, err := renderCoverageTable(files, parts)
	if err != nil {
		t.Fatal(err)
	}
	want := "## Cobertura\n\n| Arquivo | Parte |\n|---|---|\n| a/1.go | 1 |\n| a/2.go | 1 |\n| b/3.go | 2 |\n"
	if table != want {
		t.Fatalf("tabela = %q, quer %q", table, want)
	}
}

func TestValidateCoverageRejectsInvalid(t *testing.T) {
	files := []diffFile{{Path: "a.go"}, {Path: "b.go"}}
	cases := []struct {
		name  string
		parts []reviewPart
	}{
		{name: "arquivo faltando", parts: []reviewPart{{Number: 1, Files: []string{"a.go"}}}},
		{name: "arquivo duplicado", parts: []reviewPart{{Number: 1, Files: []string{"a.go"}}, {Number: 2, Files: []string{"a.go", "b.go"}}}},
		{name: "parte vazia", parts: []reviewPart{{Number: 1, Files: []string{"a.go", "b.go"}}, {Number: 2}}},
		{name: "numeracao", parts: []reviewPart{{Number: 2, Files: []string{"a.go", "b.go"}}}},
		{name: "arquivo desconhecido", parts: []reviewPart{{Number: 1, Files: []string{"a.go", "b.go", "c.go"}}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := renderCoverageTable(files, tc.parts); err == nil {
				t.Fatal("deveria falhar")
			}
		})
	}
}

func TestRenderCoverageTableEmptyDiff(t *testing.T) {
	want := "## Cobertura\n\n| Arquivo | Parte |\n|---|---|\n"
	for _, files := range [][]diffFile{nil, {}} {
		got, err := renderCoverageTable(files, nil)
		if err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Fatalf("tabela vazia = %q, quer %q", got, want)
		}
	}
	if _, err := renderCoverageTable(nil, []reviewPart{{Number: 1}}); err == nil {
		t.Fatal("parte vazia com diff vazio deveria falhar")
	}
	if _, err := renderCoverageTable(nil, []reviewPart{{Number: 1, Files: []string{"x"}}}); err == nil {
		t.Fatal("parte com arquivo em diff vazio deveria falhar")
	}
}
