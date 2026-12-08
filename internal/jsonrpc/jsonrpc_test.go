package jsonrpc

import (
	"encoding/json"
	"testing"
)

func TestIDKey(t *testing.T) {
	for raw, want := range map[string]string{`7`: "7", `"srq-1"`: "srq-1", `"7"`: "7", `{}`: "{}"} {
		if got := IDKey(json.RawMessage(raw)); got != want {
			t.Errorf("IDKey(%s) = %q, want %q", raw, got, want)
		}
	}
}

func TestWithID(t *testing.T) {
	got := WithID(json.RawMessage(`{"id":3,"result":{"ok":true}}`), json.RawMessage(`9`))
	var e Envelope
	if err := json.Unmarshal(got, &e); err != nil || string(e.ID) != "9" || string(e.Result) != `{"ok":true}` {
		t.Errorf("WithID = %s", got)
	}
	if got := WithID(json.RawMessage(`{"id":3}`), nil); string(got) != `{"id":null}` {
		t.Errorf("WithID(nil id) = %s", got)
	}
	if got := WithID(json.RawMessage(`not json`), json.RawMessage(`1`)); string(got) != "not json" {
		t.Errorf("WithID(non-object) = %s", got)
	}
}

func TestEnvelopeKinds(t *testing.T) {
	for raw, want := range map[string][2]bool{ // HasID, IsResponse
		`{"id":1,"result":{}}`:              {true, true},
		`{"id":null,"result":{}}`:           {false, false},
		`{"method":"event","params":{}}`:    {false, false},
		`{"id":"srq-1","method":"clarify"}`: {true, false},
		`{"id":2,"error":{"code":1}}`:       {true, true},
	} {
		var e Envelope
		if err := json.Unmarshal([]byte(raw), &e); err != nil {
			t.Fatal(err)
		}
		if got := [2]bool{e.HasID(), e.IsResponse()}; got != want {
			t.Errorf("%s: HasID, IsResponse = %v, want %v", raw, got, want)
		}
	}
}
