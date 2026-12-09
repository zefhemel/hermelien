package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The committed web/src/protocol.gen.ts is what the Go types generate (run
// go generate ./internal/protocol when this fails), and generating is
// deterministic.
func TestGeneratedFileIsCurrent(t *testing.T) {
	got, err := generate("../../internal/protocol")
	if err != nil {
		t.Fatal(err)
	}
	again, err := generate("../../internal/protocol")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, again) {
		t.Fatal("two runs differ")
	}
	want, err := os.ReadFile("../../web/src/protocol.gen.ts")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Error("web/src/protocol.gen.ts is stale: run go generate ./internal/protocol")
	}
}

func TestEnumConst(t *testing.T) {
	for in, want := range map[string]string{
		"MessageState": "MESSAGE_STATES", "Role": "ROLES", "Status": "STATUSES", "TaskAction": "TASK_ACTIONS",
	} {
		if got := enumConst(in); got != want {
			t.Errorf("enumConst(%s) = %s, want %s", in, got, want)
		}
	}
}

// An Event field without a json tag is an error, not a panic.
func TestUntaggedEventFieldIsAnError(t *testing.T) {
	src := "../../internal/protocol"
	dir := t.TempDir()
	files, err := filepath.Glob(filepath.Join(src, "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		b = bytes.Replace(b, []byte("type Event struct {\n"), []byte("type Event struct {\n\tUntagged string\n"), 1)
		if err := os.WriteFile(filepath.Join(dir, filepath.Base(f)), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := generate(dir); err == nil || !strings.Contains(err.Error(), "Untagged") {
		t.Fatalf("generate = %v, want an error naming the untagged field", err)
	}
}

func TestMarkedRootTypesAreGenerated(t *testing.T) {
	got, err := generate("../../internal/protocol")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"export interface SessionPage {", "export interface SessionSummary {"} {
		if !strings.Contains(string(got), want) {
			t.Errorf("generated file lacks %q", want)
		}
	}
	// A type only: no runtime spec (nothing validates a REST body).
	for _, unwanted := range []string{"SessionPage: {", "SessionSummary: {", "SessionPage: SessionPage;"} {
		if strings.Contains(string(got), unwanted) {
			t.Errorf("generated file has %q", unwanted)
		}
	}
	if strings.Contains(string(got), "protogen:root") {
		t.Error("the marker leaked into the generated file")
	}
}
