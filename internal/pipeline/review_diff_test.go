package pipeline

import (
	"fmt"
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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

	again := partitionReviewParts(files, 60)
	reversed := []diffFile{files[4], files[3], files[2], files[1], files[0]}
	shuffled := partitionReviewParts(reversed, 60)
	for _, other := range [][]reviewPart{again, shuffled} {
		if len(other) != len(parts) {
			t.Fatalf("partes = %d, quer %d: %+v", len(other), len(parts), other)
		}
		for i := range parts {
			if other[i].Number != parts[i].Number ||
				strings.Join(other[i].Files, ",") != strings.Join(parts[i].Files, ",") ||
				other[i].Bytes != parts[i].Bytes {
				t.Fatalf("partição não determinística na parte %d: %+v vs %+v", i+1, other[i], parts[i])
			}
		}
	}
}

func assertValidPartition(t *testing.T, files []diffFile, parts []reviewPart) {
	t.Helper()
	if err := validateCoverage(files, parts); err != nil {
		t.Fatalf("cobertura inválida: %v (partes: %+v)", err, parts)
	}
	bytesByPath := make(map[string]int, len(files))
	for _, f := range files {
		bytesByPath[f.Path] = f.Bytes
	}
	seen := map[string]int{}
	for i, part := range parts {
		if part.Number != i+1 {
			t.Fatalf("parte %d Number = %d, quer %d", i+1, part.Number, i+1)
		}
		sum := 0
		for _, p := range part.Files {
			seen[p]++
			sum += bytesByPath[p]
		}
		if part.Bytes != sum {
			t.Fatalf("parte %d Bytes = %d, soma dos arquivos = %d", part.Number, part.Bytes, sum)
		}
	}
	for _, f := range files {
		if seen[f.Path] != 1 {
			t.Fatalf("arquivo %s aparece %d vez(es) nas partes", f.Path, seen[f.Path])
		}
	}
	if len(seen) != len(files) {
		t.Fatalf("partes cobrem %d arquivos, diff tem %d", len(seen), len(files))
	}
}

func TestPartitionReviewPartsMergesSmallConsecutiveDirs(t *testing.T) {
	t.Parallel()
	files := []diffFile{
		{Path: "d03/f.go", Bytes: 40},
		{Path: "d01/f.go", Bytes: 30},
		{Path: "d02/f.go", Bytes: 20},
	}
	parts := partitionReviewParts(files, 100)
	assertValidPartition(t, files, parts)
	if len(parts) != 1 || parts[0].Bytes != 90 ||
		strings.Join(parts[0].Files, ",") != "d01/f.go,d02/f.go,d03/f.go" {
		t.Fatalf("partes = %+v, quer 1 parte de 90 B com todos os arquivos", parts)
	}

	exact := partitionReviewParts(files, 90)
	assertValidPartition(t, files, exact)
	if len(exact) != 1 || exact[0].Bytes != 90 {
		t.Fatalf("limite exato deveria gerar 1 parte: %+v", exact)
	}

	withExtra := append(append([]diffFile{}, files...), diffFile{Path: "d04/f.go", Bytes: 1})
	overflow := partitionReviewParts(withExtra, 90)
	assertValidPartition(t, withExtra, overflow)
	if len(overflow) != 2 || overflow[0].Bytes != 90 || overflow[1].Bytes != 1 {
		t.Fatalf("partes = %+v, quer [90, 1]", overflow)
	}
}

func TestPartitionReviewPartsReferenceThirteenDirs(t *testing.T) {
	t.Parallel()
	sizes := []int{13323, 765, 1402, 534, 25960, 19537, 724, 1141, 3998, 2778, 52578, 5560, 2327}
	var files []diffFile
	for i, size := range sizes {
		files = append(files, diffFile{Path: fmt.Sprintf("d%02d/f.go", i+1), Bytes: size})
	}
	parts := partitionReviewParts(files, 60000)
	assertValidPartition(t, files, parts)
	if len(parts) != 4 {
		t.Fatalf("partes = %d, quer 4: %+v", len(parts), parts)
	}
	wantBytes := []int{41984, 28178, 58138, 2327}
	wantDirs := []int{5, 5, 2, 1}
	total := 0
	idx := 0
	for i, part := range parts {
		if part.Bytes != wantBytes[i] {
			t.Fatalf("parte %d Bytes = %d, quer %d", i+1, part.Bytes, wantBytes[i])
		}
		if part.Bytes > 60000 {
			t.Fatalf("parte %d excede o limite: %d", i+1, part.Bytes)
		}
		if len(part.Files) != wantDirs[i] {
			t.Fatalf("parte %d arquivos = %d, quer %d", i+1, len(part.Files), wantDirs[i])
		}
		for j := 0; j < wantDirs[i]; j++ {
			wantPath := files[idx].Path
			if part.Files[j] != wantPath {
				t.Fatalf("parte %d arquivo %d = %s, quer %s", i+1, j, part.Files[j], wantPath)
			}
			idx++
		}
		total += part.Bytes
	}
	if total != 130627 {
		t.Fatalf("soma dos Bytes = %d, quer 130627", total)
	}
	table, err := renderCoverageTable(files, parts)
	if err != nil {
		t.Fatalf("renderCoverageTable: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(table), "\n")
	if len(lines) != 4+len(files) {
		t.Fatalf("linhas da tabela = %d, quer %d:\n%s", len(lines), 4+len(files), table)
	}
	for _, want := range []string{
		"| d01/f.go | 1 |",
		"| d05/f.go | 1 |",
		"| d06/f.go | 2 |",
		"| d10/f.go | 2 |",
		"| d11/f.go | 3 |",
		"| d12/f.go | 3 |",
		"| d13/f.go | 4 |",
	} {
		if !strings.Contains(table, want) {
			t.Fatalf("tabela sem %q:\n%s", want, table)
		}
	}
}

func TestPartitionReviewPartsSplitsLargeDirAndIsolatesNeighbors(t *testing.T) {
	t.Parallel()
	files := []diffFile{
		{Path: "small.txt", Bytes: 30},
		{Path: "aa/small.txt", Bytes: 25},
		{Path: "b/1", Bytes: 60},
		{Path: "b/2", Bytes: 40},
		{Path: "b/3", Bytes: 20},
		{Path: "c/small.txt", Bytes: 35},
		{Path: "d/small.txt", Bytes: 40},
	}
	parts := partitionReviewParts(files, 100)
	assertValidPartition(t, files, parts)
	wantBytes := []int{55, 100, 20, 75}
	wantFiles := [][]string{
		{"small.txt", "aa/small.txt"},
		{"b/1", "b/2"},
		{"b/3"},
		{"c/small.txt", "d/small.txt"},
	}
	if len(parts) != len(wantBytes) {
		t.Fatalf("partes = %d, quer %d: %+v", len(parts), len(wantBytes), parts)
	}
	for i, part := range parts {
		if part.Bytes != wantBytes[i] {
			t.Fatalf("parte %d Bytes = %d, quer %d", i+1, part.Bytes, wantBytes[i])
		}
		if strings.Join(part.Files, ",") != strings.Join(wantFiles[i], ",") {
			t.Fatalf("parte %d Files = %v, quer %v", i+1, part.Files, wantFiles[i])
		}
	}
}

func TestPartitionReviewPartsSingleFileOverLimit(t *testing.T) {
	t.Parallel()
	files := []diffFile{
		{Path: "small.txt", Bytes: 10},
		{Path: "a/grande.go", Bytes: 150},
		{Path: "b/small.txt", Bytes: 20},
	}
	parts := partitionReviewParts(files, 100)
	assertValidPartition(t, files, parts)
	if len(parts) != 3 || parts[0].Bytes != 10 || parts[1].Bytes != 150 || parts[2].Bytes != 20 {
		t.Fatalf("partes = %+v, quer [10, 150, 20]", parts)
	}
	if strings.Join(parts[1].Files, ",") != "a/grande.go" {
		t.Fatalf("parte do arquivo grande = %v", parts[1].Files)
	}
	for _, part := range parts {
		if part.Bytes > 100 && strings.Join(part.Files, ",") != "a/grande.go" {
			t.Fatalf("parte acima do limite inesperada: %+v", part)
		}
	}

	isolated := []diffFile{{Path: "a/grande.go", Bytes: 150}}
	isolatedParts := partitionReviewParts(isolated, 100)
	assertValidPartition(t, isolated, isolatedParts)
	if len(isolatedParts) != 1 || isolatedParts[0].Bytes != 150 ||
		strings.Join(isolatedParts[0].Files, ",") != "a/grande.go" {
		t.Fatalf("partes isoladas = %+v", isolatedParts)
	}
}

func TestPartitionReviewPartsGroupFitsSinglePart(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
