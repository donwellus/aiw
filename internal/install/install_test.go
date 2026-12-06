package install

import (
	"context"
	"reflect"
	"strings"
	"testing"
)

type fakeTarget struct {
	name         string
	installCalls int
	inspectCalls int
	gotRoot      string
	gotOpts      Options
	result       Result
	status       Status
	err          error
}

func (f *fakeTarget) Name() string { return f.name }

func (f *fakeTarget) Install(_ context.Context, root string, opts Options) (Result, error) {
	f.installCalls++
	f.gotRoot, f.gotOpts = root, opts
	return f.result, f.err
}

func (f *fakeTarget) Inspect(_ context.Context, root string, opts Options) (Status, error) {
	f.inspectCalls++
	f.gotRoot, f.gotOpts = root, opts
	return f.status, f.err
}

func TestRegistryNamesSortedAndCopied(t *testing.T) {
	registry := NewRegistry(&fakeTarget{name: "beta"}, &fakeTarget{name: "alpha"})
	names := registry.Names()
	if !reflect.DeepEqual(names, []string{"alpha", "beta"}) {
		t.Fatalf("Names() = %v", names)
	}
	names[0] = "mutated"
	again := registry.Names()
	if !reflect.DeepEqual(again, []string{"alpha", "beta"}) {
		t.Fatalf("Names() compartilha backing array: %v", again)
	}
}

func TestRegistryDispatchInstall(t *testing.T) {
	target := &fakeTarget{
		name:   "opencode",
		result: Result{Message: "ok", Files: []FileResult{{Kind: FileAgent, Path: "/tmp/agent"}}},
	}
	registry := NewRegistry(target)
	opts := Options{Global: true, Force: true, Binary: "/usr/bin/aiw"}
	got, err := registry.Install(context.Background(), " opencode ", "/tmp/root", opts)
	if err != nil {
		t.Fatal(err)
	}
	if target.installCalls != 1 {
		t.Fatalf("installCalls = %d", target.installCalls)
	}
	if target.inspectCalls != 0 {
		t.Fatalf("inspectCalls = %d", target.inspectCalls)
	}
	if target.gotRoot != "/tmp/root" {
		t.Fatalf("root = %q", target.gotRoot)
	}
	if target.gotOpts != opts {
		t.Fatalf("opts = %+v", target.gotOpts)
	}
	if !reflect.DeepEqual(got, target.result) {
		t.Fatalf("result = %+v", got)
	}
}

func TestRegistryDispatchInspect(t *testing.T) {
	target := &fakeTarget{
		name:   "opencode",
		status: Status{Path: "/tmp/agent", Installed: true, Version: "10", ExpectedVersion: "10", Current: true},
	}
	registry := NewRegistry(target)
	opts := Options{Binary: "aiw"}
	got, err := registry.Inspect(context.Background(), "opencode", "/tmp/root", opts)
	if err != nil {
		t.Fatal(err)
	}
	if target.inspectCalls != 1 {
		t.Fatalf("inspectCalls = %d", target.inspectCalls)
	}
	if target.installCalls != 0 {
		t.Fatalf("installCalls = %d", target.installCalls)
	}
	if target.gotRoot != "/tmp/root" {
		t.Fatalf("root = %q", target.gotRoot)
	}
	if target.gotOpts != opts {
		t.Fatalf("opts = %+v", target.gotOpts)
	}
	if got != target.status {
		t.Fatalf("status = %+v", got)
	}
}

func TestRegistryGetTrimsAndRejects(t *testing.T) {
	target := &fakeTarget{name: "opencode"}
	registry := NewRegistry(target)
	got, err := registry.Get(" opencode ")
	if err != nil {
		t.Fatal(err)
	}
	if got != target {
		t.Fatalf("Get devolveu target errado")
	}
	for _, name := range []string{"", "claude"} {
		_, err := registry.Get(name)
		if err == nil {
			t.Fatalf("Get(%q) deveria falhar", name)
		}
		if !strings.Contains(err.Error(), "disponíveis: opencode") {
			t.Fatalf("erro de Get(%q) sem lista de targets: %v", name, err)
		}
	}
}

func TestRegistryClientErrors(t *testing.T) {
	registry := NewRegistry(&fakeTarget{name: "opencode"})
	tests := []struct {
		name string
		args []string
		want []string
	}{
		{name: "nenhum", args: nil, want: []string{"informe um client", "disponíveis: opencode"}},
		{name: "vários", args: []string{"a", "b"}, want: []string{"informe apenas um client", "disponíveis: opencode"}},
		{name: "desconhecido", args: []string{"claude"}, want: []string{`client "claude" desconhecido`, "disponíveis: opencode"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := registry.ClientError(tt.args)
			if err == nil {
				t.Fatal("ClientError deveria falhar")
			}
			for _, fragment := range tt.want {
				if !strings.Contains(err.Error(), fragment) {
					t.Fatalf("erro %q não contém %q", err.Error(), fragment)
				}
			}
		})
	}
	if err := registry.ClientError([]string{"opencode"}); err != nil {
		t.Fatalf("client válido retornou erro: %v", err)
	}
}

func TestRegistryEmpty(t *testing.T) {
	registry := NewRegistry()
	if names := registry.Names(); len(names) != 0 {
		t.Fatalf("Names() = %v", names)
	}
	if err := registry.ClientError(nil); err == nil || !strings.Contains(err.Error(), "nenhum target disponível") {
		t.Fatalf("erro de registro vazio = %v", err)
	}
}

func TestNewRegistryRejectsInvalidNames(t *testing.T) {
	assertPanics(t, func() { NewRegistry(&fakeTarget{name: ""}) })
	assertPanics(t, func() { NewRegistry(&fakeTarget{name: "opencode"}, &fakeTarget{name: "opencode"}) })
}

func assertPanics(t *testing.T, fn func()) {
	t.Helper()
	defer func() {
		if recover() == nil {
			t.Fatal("esperava panic")
		}
	}()
	fn()
}
