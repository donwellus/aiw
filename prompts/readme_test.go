package prompts

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestReadmeMatchesDocs(t *testing.T) {
	path := filepath.Join("..", "docs", "prompts", "README.md")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("lendo %s: %v", path, err)
	}
	if string(data) != ReadmeMarkdown {
		t.Fatal("docs/prompts/README.md difere de prompts.ReadmeMarkdown")
	}
}

func TestReadmeDocumentsDataFields(t *testing.T) {
	for _, typ := range []reflect.Type{reflect.TypeOf(Data{}), reflect.TypeOf(JudgeData{})} {
		prefix := "prompts." + typ.Name() + "."
		for i := 0; i < typ.NumField(); i++ {
			field := typ.Field(i).Name
			if !strings.Contains(ReadmeMarkdown, prefix+field) {
				t.Fatalf("campo %s%s não documentado no README", prefix, field)
			}
		}
	}
	for _, name := range allowlist {
		if !strings.Contains(ReadmeMarkdown, name+".md") {
			t.Fatalf("prompt %q não documentado no README", name)
		}
	}
}
