package translate

import "hermelien/internal/protocol"

// CopyOpenChatToAnswer is the answer line of a prompt whose chat was closed
// while it waited, and the error copy of an answer to a chat that isn't open
// (the client shows it verbatim).
const CopyOpenChatToAnswer = "Open this chat to answer"

// CloseChat settles what the chat shows when Hermelien stops following it:
// its open prompts are expired with the CopyOpenChatToAnswer line and
// forgotten (a reopen's resume lists the ones still waiting, which then open
// again); its streaming replies are journaled failed with their text so far,
// as a restart fails them, and its turns' checklist tasks fail and are
// forgotten, as Restore ends them; its status line goes idle. Nothing would
// end them while the chat is closed. The turns themselves are kept: a
// reopen's replay goes on with them (the same reply completes, a checklist
// starts again with its next update), or its reconcile settles them. Other
// tasks keep running: a reopen follows them again.
func (t *Translator) CloseChat() []protocol.Event {
	t.mu.Lock()
	defer t.mu.Unlock()
	var events []protocol.Event
	for _, pe := range t.openPrompts() {
		pe.answer = nil
		pe.p.State, pe.p.Answer = protocol.PromptExpired, CopyOpenChatToAnswer
		t.prompts.forget(pe.p.ID)
		events = append(events, protocol.PromptUpserted(pe.p))
		events = append(events, t.syncNeedsYou(pe.p.MessageID)...)
	}
	for _, tr := range t.turns.each {
		if tr.ended() || tr.parked {
			continue
		}
		tr.parked = true
		m := tr.snapshot()
		m.State = protocol.StateFailed
		for i := range m.Activity {
			if m.Activity[i].State == protocol.StepRunning {
				m.Activity[i].State = protocol.StepFailed
			}
		}
		events = append(events, protocol.MessageUpserted(m))
	}
	for id, te := range t.tasks.each {
		if te.t.Kind == protocol.TaskTurn && te.running() {
			events = append(events, t.endTask(te, protocol.TaskFailed, "")...)
			t.tasks.forget(id)
		}
	}
	return t.setStatus(events, StatusIdle)
}
