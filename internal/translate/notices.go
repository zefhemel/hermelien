package translate

import (
	"hermelien/internal/hermes"
	"hermelien/internal/protocol"
)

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

// wakeTaskID is the id of the task the wake-up turn adm ends, as
// endProcessByWake / endDelegationByWake find or create it, so a live notice
// always names a real task: the first subagent of the delegation, else the
// running command with that text, else the id workTaskID gives, else the
// "wake:" task made for a wake-up that names nothing.
func (t *Translator) wakeTaskID(adm string, w hermes.WakeUp) string {
	switch {
	case w.Delegation != nil:
		if d := w.Delegation; d.ID != "" {
			for _, te := range t.tasks.each {
				if te.t.Kind == protocol.TaskSubagent && te.delegation == d.ID {
					return te.t.ID
				}
			}
		}
	case w.Process != nil:
		if p := w.Process; p.ProcID == "" {
			for _, te := range t.tasks.each {
				if te.t.Kind == protocol.TaskProcess && te.running() && te.command == p.Command {
					return te.t.ID
				}
			}
		}
	default:
		return ""
	}
	if id := workTaskID(w); id != "" {
		return id
	}
	return taskPrefix + "wake:" + adm
}
