package main

import (
	"bytes"
	"os"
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
