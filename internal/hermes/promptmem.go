package hermes

const (
	maxRememberedQuestions = 512
	maxRememberedCancels   = 256
)

// promptMemory is what the Agent remembers of one chat's questions, for
// answering them and for dropping settled ones. It is safe for concurrent use.
type promptMemory struct {
	multi     *boundedMap[string, bool]     // question (prompt id or batchKey) → multi-select
	cancelled *boundedMap[string, struct{}] // settled server request ids
}

func newPromptMemory() promptMemory {
	return promptMemory{
		multi:     newBoundedMap[string, bool](maxRememberedQuestions),
		cancelled: newBoundedMap[string, struct{}](maxRememberedCancels),
	}
}

func batchKey(requestID, qid string) string { return requestID + "\x00" + qid }

// isMulti reports whether the question (a prompt id, or a batchKey) is
// multi-select, as last seen from Hermes. An unknown question with several
// picks is taken to be multi-select.
func (m promptMemory) isMulti(key string, qa ClarifyAnswer) bool {
	if multi, ok := m.multi.Get(key); ok {
		return multi
	}
	return len(qa.Choices) > 1 || (len(qa.Choices) == 1 && qa.Other != "")
}

// remember records whether p's questions are multi-select.
func (m promptMemory) remember(p OpenPrompt) {
	switch p.Kind {
	case PromptClarify:
		m.multi.Put(p.ID, p.MultiSelect)
	case PromptClarifyBatch:
		for _, q := range p.Questions {
			m.multi.Put(batchKey(p.ID, q.QID), q.MultiSelect)
		}
	}
}

// rememberCancel records a settled server request, so the request itself is
// dropped should it arrive after its request.cancel. Hermes writes a request
// before its cancel and Conn.Inbound keeps arrival order, so this guards a
// wire order Hermes does not produce; it no longer patches reordering.
func (m promptMemory) rememberCancel(id string) {
	if id != "" {
		m.cancelled.Put(id, struct{}{})
	}
}

func (m promptMemory) wasCancelled(id string) bool {
	_, ok := m.cancelled.Get(id)
	return ok
}

// note updates the memory from a session event of kind (its Hermes type).
func (m promptMemory) note(kind string, e Event) {
	switch b := e.Body.(type) {
	case PromptOpened:
		if kind == "clarify.request" {
			m.remember(b.Prompt)
		}
	case PromptClosed:
		if kind == "request.cancel" {
			m.rememberCancel(b.ID)
		}
	}
}
