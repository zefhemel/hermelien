package translate

import (
	"strings"

	"hermelien/internal/hermes"
	"hermelien/internal/protocol"
)

// Upgrade is a message journaled before rich message types, read the way
// it is read now; ok is false when it reads the same. Only kind-less
// messages change: a user row read from history ("r:") that is a scheduled
// job's report becomes a KindReport (its body, titled with the job name)
// and a legacy wake-up row the generic finished-work notice; a complete
// agent reply with nothing to say becomes silent, and a silence marker
// closing one is dropped (see finalText).
func Upgrade(m protocol.Message) (protocol.Message, bool) {
	if m.Kind != "" {
		return m, false
	}
	switch m.Role {
	case protocol.RoleUser:
		if !strings.HasPrefix(m.ID, historyPrefix) {
			return m, false
		}
		if title, body, ok := hermes.ParseScheduledReport(m.Text); ok {
			m.Kind, m.Title, m.Text = protocol.KindReport, title, body
			return m, true
		}
		if hermes.LegacyWorkNotice(m.Text) {
			m.Kind, m.Text = protocol.KindNotice, noticeWorkDone
			return m, true
		}
	case protocol.RoleAgent:
		if m.State != protocol.StateComplete {
			return m, false
		}
		text, state := finalText(m.Text)
		if text != m.Text || state != m.State {
			m.Text, m.State = text, state
			return m, true
		}
	}
	return m, false
}
