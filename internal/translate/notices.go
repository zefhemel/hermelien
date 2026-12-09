package translate

import "hermelien/internal/hermes"

// noticePrefix: a notice seen live, "n:" + admission id.
const noticePrefix = "n:"

// NoticeMessageID is the id of the notice shown before the reply of the
// Hermes admission admissionID (a wake-up after background work).
func NoticeMessageID(admissionID string) string { return noticePrefix + admissionID }

// Notice copy. The client shows a notice's text verbatim, so these strings
// are exact.
const (
	// noticeWorkDone: Hermes woke the agent after background work finished
	// (a legacy untyped wake-up row says no more than that).
	noticeWorkDone = "Background task finished"
	// noticeWorkStopped: a background delegation was interrupted.
	noticeWorkStopped = "Background task stopped"
	// noticeCompacted: Hermes summarized the conversation before this point
	// for the model (the summary itself is never shown).
	noticeCompacted = "Earlier conversation summarized"
	// noticeSep joins a notice and the work's goal.
	noticeSep = " · "
)

// workNotice is the notice for finished background work w, live and from
// history: a process never shows its command; a delegation names its goal
// (plain, cut to maxTitle) when it has one.
func workNotice(w hermes.WakeUp) string {
	d := w.Delegation
	if d == nil {
		return noticeWorkDone
	}
	line := noticeWorkDone
	if d.Interrupted {
		line = noticeWorkStopped
	}
	if goal := plainTitle(d.Text, maxTitle); goal != "" {
		line += noticeSep + goal
	}
	return line
}

// workTaskID is the id of the task finished work w ended (the Task.ID the
// translator gives it), "" when the wake-up does not name it.
func workTaskID(w hermes.WakeUp) string {
	switch {
	case w.Process != nil && w.Process.ProcID != "":
		return taskPrefix + w.Process.ProcID
	case w.Delegation != nil && w.Delegation.ID != "":
		return taskPrefix + w.Delegation.ID
	}
	return ""
}
