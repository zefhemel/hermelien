package translate

import "hermelien/internal/protocol"

// CopyOpenChatToAnswer is the answer line of a prompt whose chat was closed
// while it waited, and the error copy of an answer to a chat that isn't open
// (the client shows it verbatim).
const CopyOpenChatToAnswer = "Open this chat to answer"

// CloseChat settles what the chat shows when Hermelien stops following it:
// its open prompts are expired with the CopyOpenChatToAnswer line and
// forgotten (a reopen's resume lists the ones still waiting, which then open
// again), and its status line goes idle. Turns and tasks are kept: a reopen
// replays what they missed.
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
	return t.setStatus(events, StatusIdle)
}
