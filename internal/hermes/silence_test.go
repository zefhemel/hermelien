package hermes_test

import (
	"strings"
	"testing"

	"hermelien/internal/hermes"
)

// The marker set and canonicalisation of Hermes's gateway/response_filters.py.
func TestIsSilence(t *testing.T) {
	for _, s := range []string{
		"[SILENT]", " [ SILENT ] ", "silent", "NO_REPLY", "no reply", "*NO_REPLY*", ".NO_REPLY",
		"[\u200bSILENT]", "[静默]", "审核",
	} {
		if !hermes.IsSilence(s) {
			t.Errorf("IsSilence(%q) = false, want true", s)
		}
	}
	// 65 characters: a marker by its punctuation, but past the length cap.
	long := "NO_REPLY" + strings.Repeat(".", 57)
	for _, s := range []string{"", "NO_REPLY please", "[SILENT", "Nothing to report.", long} {
		if hermes.IsSilence(s) {
			t.Errorf("IsSilence(%q) = true, want false", s)
		}
	}
}

// A marker closing a real reply on its own line goes; a bare marker or one
// inside a line stays.
func TestStripTrailingSilence(t *testing.T) {
	for in, want := range map[string]string{
		"Here it is.\n\nNO_REPLY": "Here it is.",
		"NO_REPLY":                "NO_REPLY",
		"say NO_REPLY now":        "say NO_REPLY now",
	} {
		if got := hermes.StripTrailingSilence(in); got != want {
			t.Errorf("StripTrailingSilence(%q) = %q, want %q", in, got, want)
		}
	}
}
