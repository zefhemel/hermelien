package push

import (
	"encoding/json"
	"regexp"
	"strings"
	"testing"
	"unicode/utf8"
)

type payloadJSON struct {
	WebPush      int `json:"web_push"`
	Notification struct {
		Title    string `json:"title"`
		Body     string `json:"body"`
		Tag      string `json:"tag"`
		Navigate string `json:"navigate"`
		Lang     string `json:"lang"`
		Silent   *bool  `json:"silent"`
		Mutable  bool   `json:"mutable"`
		Renotify bool   `json:"renotify"`
		Data     struct {
			AgentID string `json:"agentId"`
			URL     string `json:"url"`
		} `json:"data"`
	} `json:"notification"`
}

func decodePayload(t *testing.T, b []byte) payloadJSON {
	t.Helper()
	var p payloadJSON
	if err := json.Unmarshal(b, &p); err != nil {
		t.Fatalf("payload %s: %v", b, err)
	}
	return p
}

func TestPayloadShape(t *testing.T) {
	n := Notification{
		AgentID: "default", Title: "Hermes", Body: "Hermes wants to delete a folder",
		Tag: "default/p:1", Path: "/?agent=default&open=p%3A1", Renotify: true,
	}
	p := decodePayload(t, Payload(n, "https://h.ts.net"))
	if p.WebPush != 8030 {
		t.Errorf("web_push = %d, want 8030", p.WebPush)
	}
	nn := p.Notification
	if nn.Navigate != "https://h.ts.net/?agent=default&open=p%3A1" {
		t.Errorf("navigate = %q", nn.Navigate)
	}
	if nn.Data.URL != "/?agent=default&open=p%3A1" || nn.Data.AgentID != "default" {
		t.Errorf("data = %+v", nn.Data)
	}
	if !nn.Mutable || nn.Silent == nil || *nn.Silent || nn.Lang != "en" || !nn.Renotify {
		t.Errorf("flags: mutable=%v silent=%v lang=%q renotify=%v", nn.Mutable, nn.Silent, nn.Lang, nn.Renotify)
	}
	if nn.Title != n.Title || nn.Body != n.Body || nn.Tag != n.Tag {
		t.Errorf("title/body/tag = %q/%q/%q", nn.Title, nn.Body, nn.Tag)
	}
}

func TestPayloadFitsLimit(t *testing.T) {
	for _, r := range []string{"x", "é", "😀", "\x01", " "} {
		n := Notification{AgentID: "default", Title: "Hermes", Body: strings.Repeat(r, 10000), Tag: "default/chat", Path: "/?agent=default"}
		b := Payload(n, "https://h.ts.net")
		if len(b) > MaxPlaintext {
			t.Errorf("%q: payload is %d bytes, max %d", r, len(b), MaxPlaintext)
		}
		p := decodePayload(t, b)
		if !strings.HasSuffix(p.Notification.Body, "…") {
			t.Errorf("%q: body does not end with …", r)
		}
		if len(b) < MaxPlaintext-64 {
			t.Errorf("%q: payload is %d bytes, cut far more than needed", r, len(b))
		}
	}
}

func TestPlainText(t *testing.T) {
	for _, tc := range []struct {
		in   string
		max  int
		want string
	}{
		{"**Done.** See [the report](https://x)", 140, "Done. See the report"},
		{"# Title\n\n- one\n- two", 140, "Title one two"},
		{"Use `ls`", 140, "Use ls"},
		{"a\n```\ncode\n```\nb", 140, "a b"},
		{strings.Repeat("x", 200), 140, strings.Repeat("x", 139) + "…"},
		{"> quoted _words_ and ~~gone~~", 140, "quoted words and gone"},
		{"1. first\n2. second\n* third", 140, "first second third"},
		{"look ![a cat](https://x/c.png) here", 140, "look here"},
		{"keep snake_case_names", 140, "keep snake_case_names"},
		{"  spaced\t\tout  \n", 140, "spaced out"},
		{"exactly", 7, "exactly"},
		{"exactly!", 7, "exactl…"},
		{"", 140, ""},
	} {
		got := PlainText(tc.in, tc.max)
		if got != tc.want {
			t.Errorf("PlainText(%q, %d) = %q, want %q", tc.in, tc.max, got, tc.want)
		}
		if n := utf8.RuneCountInString(got); n > tc.max {
			t.Errorf("PlainText(%q, %d) has %d runes", tc.in, tc.max, n)
		}
	}
}

func TestTopicFor(t *testing.T) {
	a := TopicFor("default/p:1")
	if len(a) != 22 || !regexp.MustCompile(`^[A-Za-z0-9_-]+$`).MatchString(a) {
		t.Errorf("TopicFor = %q, want 22 base64url chars", a)
	}
	if TopicFor("default/p:1") != a {
		t.Error("TopicFor is not stable")
	}
	if TopicFor("default/p:2") == a {
		t.Error("TopicFor collides for different tags")
	}
}
