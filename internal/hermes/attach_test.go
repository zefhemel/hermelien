package hermes

import (
	"reflect"
	"testing"
)

func TestParseAttach(t *testing.T) {
	line := []byte(`{"url":"ws://127.0.0.1:1234/api/ws","protocol":"hermes-gateway-v1","protocols":["hermes-gateway-v1","hermes-gateway-ticket.abc"],"ticket":"abc","endpoint":{"profile_id":"default","instance_id":"i1","code_sha":"x"},"client_code_sha":"x"}`)
	got, err := ParseAttach(line)
	if err != nil {
		t.Fatalf("ParseAttach: %v", err)
	}
	want := AttachResult{
		URL:           "ws://127.0.0.1:1234/api/ws",
		Protocol:      "hermes-gateway-v1",
		Protocols:     []string{"hermes-gateway-v1", "hermes-gateway-ticket.abc"},
		ProfileID:     "default",
		InstanceID:    "i1",
		CodeSHA:       "x",
		ClientCodeSHA: "x",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v\nwant %+v", got, want)
	}

	if _, err := ParseAttach([]byte("not json at all")); err == nil {
		t.Fatal("expected error for non-JSON input")
	}
}

func TestParseAttachRealShape(t *testing.T) {
	// Shape observed from the local install (v0.23.6): extra fields, profile_id is the profile home path.
	line := []byte(`{"client_code_sha":"a6d6","detail":null,"endpoint":{"api_origin":"http://127.0.0.1:52224","authority_epoch":1,"capabilities":["event-replay-v1"],"code_sha":"a6d6","instance_id":"5540","profile_id":"/Users/zef/.hermes","runtime_protocol":1,"supervisor":"launchd"},"protocol":"hermes-gateway-v1","protocols":["hermes-gateway-v1","hermes-gateway-ticket.T"],"reason_code":null,"state":"ready","ticket":"T","url":"ws://127.0.0.1:52224/api/ws"}` + "\n")
	got, err := ParseAttach(line)
	if err != nil {
		t.Fatalf("ParseAttach: %v", err)
	}
	if got.URL != "ws://127.0.0.1:52224/api/ws" || got.ProfileID != "/Users/zef/.hermes" || got.InstanceID != "5540" {
		t.Fatalf("unexpected %+v", got)
	}
}

func TestParseAttachMissingURL(t *testing.T) {
	if _, err := ParseAttach([]byte(`{"state":"not_ready","reason_code":"gateway_down"}`)); err == nil {
		t.Fatal("expected error when url is missing")
	}
}
