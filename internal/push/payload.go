package push

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"regexp"
	"strings"
	"unicode/utf8"
)

// Notification is what one push shows.
type Notification struct {
	AgentID  string
	Title    string
	Body     string
	Tag      string
	Path     string // the deep link, origin-relative ("/?agent=…")
	Renotify bool   // alert again when it replaces a shown notification
}

type payloadData struct {
	AgentID string `json:"agentId"`
	URL     string `json:"url"`
}

type payloadNotification struct {
	Title    string      `json:"title"`
	Body     string      `json:"body"`
	Tag      string      `json:"tag"`
	Navigate string      `json:"navigate"`
	Lang     string      `json:"lang"`
	Silent   bool        `json:"silent"`
	Mutable  bool        `json:"mutable"`
	Renotify bool        `json:"renotify"`
	Data     payloadData `json:"data"`
}

type payload struct {
	WebPush      int                 `json:"web_push"`
	Notification payloadNotification `json:"notification"`
}

// Payload is n as Declarative Web Push JSON ("web_push": 8030, mutable, so a
// service worker may show it itself), linking to origin+n.Path. The body is
// shortened with "…" until the JSON fits in MaxPlaintext.
func Payload(n Notification, origin string) []byte {
	p := payload{WebPush: 8030, Notification: payloadNotification{
		Title: n.Title, Body: n.Body, Tag: n.Tag, Navigate: origin + n.Path,
		Lang: "en", Mutable: true, Renotify: n.Renotify,
		Data: payloadData{AgentID: n.AgentID, URL: n.Path},
	}}
	b := marshal(p)
	body := []rune(n.Body)
	for len(b) > MaxPlaintext && len(body) > 0 {
		// A rune takes at most 6 bytes in the JSON (a \uXXXX escape), so
		// dropping excess/6 runes never cuts more than needed.
		drop := max(1, (len(b)-MaxPlaintext+5)/6)
		body = body[:max(0, len(body)-drop)]
		p.Notification.Body = strings.TrimRight(string(body), " ") + "…"
		b = marshal(p)
	}
	return b
}

func marshal(p payload) []byte {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(p); err != nil {
		panic(err) // unreachable: only strings, bools and ints
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
}

// TopicFor is the Topic header for a notification tag: 22 base64url
// characters (a hash, as topics are at most 32 such characters), so a newer
// push with the same tag replaces an undelivered one at the push service.
func TopicFor(tag string) string {
	sum := sha256.Sum256([]byte(tag))
	return base64.RawURLEncoding.EncodeToString(sum[:16])
}

var (
	fenceRe    = regexp.MustCompile("^\\s*(```|~~~)")
	blockRe    = regexp.MustCompile(`^\s*(?:(?:#{1,6}|>|[-*+]|\d+[.)])\s+)+`)
	imageRe    = regexp.MustCompile(`!\[[^\]]*\]\([^)]*\)`)
	linkRe     = regexp.MustCompile(`\[([^\]]*)\]\([^)]*\)`)
	emphasisRe = regexp.MustCompile(`(^|[^\pL\pN])[*_~]+|[*_~]+([^\pL\pN]|$)`)
	spaceRe    = regexp.MustCompile(`\s+`)
)

// PlainText turns markdown into one line of plain text of at most maxRunes
// runes: code blocks and images are dropped, links become their text, inline
// code and emphasis lose their markers, headings, quotes and list items their
// leading markers. Longer text is cut and ends with "…".
func PlainText(markdown string, maxRunes int) string {
	var lines []string
	inFence := false
	for _, line := range strings.Split(markdown, "\n") {
		if fenceRe.MatchString(line) {
			inFence = !inFence
			continue
		}
		if inFence {
			continue
		}
		lines = append(lines, blockRe.ReplaceAllString(line, ""))
	}
	s := strings.Join(lines, "\n")
	s = imageRe.ReplaceAllString(s, "")
	s = linkRe.ReplaceAllString(s, "$1")
	s = strings.ReplaceAll(s, "`", "")
	// Twice: a marker run's match consumes the character a neighbouring run
	// needs as its boundary ("**a**." → "a**." on the first pass).
	for range 2 {
		s = emphasisRe.ReplaceAllString(s, "$1$2")
	}
	s = strings.TrimSpace(spaceRe.ReplaceAllString(s, " "))
	if utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	if maxRunes <= 0 {
		return ""
	}
	r := []rune(s)
	return strings.TrimRight(string(r[:maxRunes-1]), " ") + "…"
}
