package hermes

import (
	"regexp"
	"strings"
)

// RowKind is what a transcript bubble is, beyond ordinary chat.
type RowKind string

const (
	RowChat       RowKind = ""                 // chat (the owner's or the agent's)
	RowReport     RowKind = "scheduled_report" // a scheduled job's output; Text is its body, Title its job name
	RowWorkDone   RowKind = "work_done"        // Hermes's wake-up after background work finished
	RowCompaction RowKind = "compaction"       // earlier conversation summarized for the model
)

// reportHeader is the header Hermes's cron delivery puts before a job's
// output in the user row it writes (typed internal_notification, or untyped
// in older transcripts). The job name is taken as matched, unescaped.
var reportHeader = regexp.MustCompile(`(?s)^\[Cronjob "(.*?)" output — scheduled job, not the user\.[^\]]*\]\n\n(.*)$`)

// ParseScheduledReport splits a scheduled job's report row into its job name
// and its markdown body; ok is false for any other text.
func ParseScheduledReport(text string) (title, body string, ok bool) {
	m := reportHeader.FindStringSubmatch(text)
	if m == nil {
		return "", "", false
	}
	return m[1], m[2], true
}

// LegacyWorkNotice reports whether text is the user row older Hermes wrote,
// untyped, to wake the agent after background work finished.
func LegacyWorkNotice(text string) bool {
	return strings.HasPrefix(text, "[ASYNC DELEGATION") || strings.HasPrefix(text, "[IMPORTANT: Background process")
}

// userKind classifies a user row by its display_kind and text: a report
// (typed or untyped), a legacy untyped wake-up, or chat. ok is false for
// the other machine rows, which are not bubbles.
func userKind(displayKind, text string) (kind RowKind, title, body string, ok bool) {
	if displayKind == "" || displayKind == "internal_notification" {
		if title, body, ok := ParseScheduledReport(text); ok {
			return RowReport, title, body, true
		}
	}
	switch {
	case displayKind != "":
		return "", "", "", false
	case LegacyWorkNotice(text):
		return RowWorkDone, "", text, true
	}
	return RowChat, "", text, true
}
