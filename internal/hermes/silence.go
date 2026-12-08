package hermes

import (
	"regexp"
	"strings"
	"unicode"
)

// The silence rules of Hermes's gateway (gateway/response_filters.py): a
// reply that is only a silence marker means the agent chose not to reply.

// silentMarkers is LIVE_GATEWAY_SILENT_MARKERS.
var silentMarkers = map[string]bool{
	"[SILENT]": true, "SILENT": true, "NO_REPLY": true, "NO REPLY": true,
	"[静默]": true, "静默": true, "[沉默]": true, "沉默": true,
	"[审核]": true, "审核": true,
}

// markerLengthCap is _MARKER_LENGTH_CAP, in characters (runes).
const markerLengthCap = 64

var (
	bracketOpenPad  = regexp.MustCompile(`\[\s+`)
	bracketClosePad = regexp.MustCompile(`\s+\]`)
)

// IsSilence ports is_intentional_silence_response: text is exactly a silence
// marker, after dropping format characters, case, runs of whitespace,
// whitespace inside brackets and stray edge punctuation. "" is not silence.
func IsSilence(text string) bool {
	stripped := strings.TrimSpace(text)
	if n := len([]rune(stripped)); n == 0 || n > markerLengthCap {
		return false
	}
	if silentMarkers[canonicalSilence(stripped)] {
		return true
	}
	depunctuated := stripEdgePunctuation(stripped)
	return depunctuated != stripped && silentMarkers[canonicalSilence(depunctuated)]
}

// canonicalSilence ports _canonical_silence_candidate.
func canonicalSilence(text string) string {
	s := strings.Join(strings.Fields(strings.ToUpper(strings.TrimSpace(stripFormat(text)))), " ")
	return bracketClosePad.ReplaceAllString(bracketOpenPad.ReplaceAllString(s, "["), "]")
}

// stripFormat ports _strip_format_characters: drops Unicode format
// characters (category Cf: zero-width spaces and joiners, BOM, bidi marks).
func stripFormat(text string) string {
	return strings.Map(func(r rune) rune {
		if unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, text)
}

// stripEdgePunctuation ports _strip_edge_silence_punctuation: punctuation
// at either end goes, except square brackets (a malformed "[SILENT" must
// not become "SILENT").
func stripEdgePunctuation(text string) string {
	edge := func(r rune) bool { return r != '[' && r != ']' && unicode.IsPunct(r) }
	return strings.TrimSpace(strings.TrimRightFunc(strings.TrimLeftFunc(text, edge), edge))
}

// StripTrailingSilence ports strip_trailing_silence_marker: a silence marker
// on its own last line, closing a real reply, is dropped
// ("Here it is.\n\nNO_REPLY" is "Here it is."). A bare marker, or one inside
// a line, is returned unchanged.
func StripTrailingSilence(text string) string {
	body := strings.TrimRightFunc(text, unicode.IsSpace)
	i := strings.LastIndexByte(body, '\n')
	if i < 0 {
		return text
	}
	head := strings.TrimRightFunc(body[:i], unicode.IsSpace)
	if strings.TrimSpace(head) != "" && IsSilence(body[i+1:]) {
		return head
	}
	return text
}
