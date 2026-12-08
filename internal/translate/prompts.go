package translate

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"hermelien/internal/hermes"
	"hermelien/internal/protocol"
)

// Prompts: approvals, questions and "needs you on the computer" requests
// (docs/hermes-protocol-notes.md, "Prompts, server requests and background
// work"). Hermes's control events and server requests become protocol.Prompt
// entities; answers from Hermelien go through BeginAnswer / FinishAnswer so
// a prompt this server answered never shows as answered elsewhere.

// promptPrefix starts every prompt id: "p:" + Hermes prompt_id or server
// request id (or connection operation id).
const promptPrefix = "p:"

// PromptID is the Hermelien id of the Hermes prompt hermesID.
func PromptID(hermesID string) string { return promptPrefix + hermesID }

// closedPromptMemory bounds how many closed prompts are remembered (so a
// re-delivered request does not reopen one).
const closedPromptMemory = 512

// settleSlack: a control settled this close to (or after) its deadline timed
// out rather than being answered elsewhere. Our deadline is measured from when
// we saw the prompt, a little after Hermes started its wait.
const settleSlack = 5 * time.Second

// Exact on-computer copy (the client shows it verbatim).
const (
	onComputerDetail     = "Do this on the computer running Hermes."
	titleSudo            = "Hermes needs your computer password"
	titleSecret          = "Hermes needs a key or password"
	titleVault           = "Hermes needs your password manager"
	titleSetup           = "Hermes needs you to finish a setup step"
	titleConnection      = "Hermes needs you to connect an account"
	titleQuestion        = "Hermes has a question"
	titleQuestionsFormat = "Hermes has %d questions"
	titleOnComputer      = "Hermes needs you at the computer"
)

// Answer summaries for approvals.
var approvalSummary = map[string]string{
	protocol.ChoiceOnce:   "Allowed once",
	protocol.ChoiceAlways: "Always allowed",
	protocol.ChoiceDeny:   "Not allowed",
}

var (
	// ErrPromptClosed: the prompt is unknown, no longer open, or already
	// being answered. Answer it as already resolved; Hermes is not called.
	ErrPromptClosed = errors.New("translate: prompt is not open")
	// ErrPromptUnavailable: the prompt is open but cannot be answered yet
	// (restored after a restart and not yet confirmed by Hermes). Try again.
	ErrPromptUnavailable = errors.New("translate: prompt cannot be answered yet")
	// ErrInvalidAnswer: the answer does not fit the prompt.
	ErrInvalidAnswer = errors.New("translate: answer does not fit the prompt")
)

type promptEntry struct {
	p      protocol.Prompt
	src    hermes.OpenPrompt // how to answer it
	hasSrc bool              // false for a prompt restored from the journal until Hermes lists it

	answering bool   // an answer from this server is in flight
	summary   string // its human summary
	pending   string // a closing state learned while answering ("" none)
}

func (pe *promptEntry) open() bool { return pe.p.State == protocol.PromptOpen }

// applyPrompt handles the prompt events of Apply (t.mu held).
func (t *Translator) applyPrompt(e hermes.Event) []protocol.Event {
	switch e.Kind {
	case "approval.request", "clarify.request":
		src, ok := controlPrompt(e)
		if !ok {
			return nil
		}
		return t.addPrompt(src, MessageIDForAdmission(e.AdmissionID), e.AdmissionID != "")

	case hermes.KindServerRequest:
		if e.Request.ID == "" {
			return nil
		}
		return t.addPrompt(e.Request, t.activeMessage(), true)

	case "connection.request":
		var pl struct {
			OpID           string      `json:"op_id"`
			TimeoutSeconds json.Number `json:"timeout_seconds"`
		}
		if json.Unmarshal(e.Payload, &pl) != nil || pl.OpID == "" {
			return nil
		}
		timeout, _ := pl.TimeoutSeconds.Float64()
		src := hermes.OpenPrompt{ID: pl.OpID, Kind: hermes.PromptOnComputer, Method: "connection.request", TimeoutS: int(timeout)}
		msg := t.activeMessage()
		if e.AdmissionID != "" {
			msg = MessageIDForAdmission(e.AdmissionID)
		}
		return t.addPrompt(src, msg, true)

	case "approval.settled", "clarify.settled":
		var pl struct {
			PromptID string `json:"prompt_id"`
		}
		if json.Unmarshal(e.Payload, &pl) != nil || pl.PromptID == "" {
			return nil
		}
		pe := t.prompts[PromptID(pl.PromptID)]
		if pe == nil || !pe.open() {
			return nil
		}
		state := protocol.PromptAnsweredElsewhere
		if pe.p.ExpiresAt != nil && !t.now().Before(pe.p.ExpiresAt.Add(-settleSlack)) {
			state = protocol.PromptExpired
		}
		return t.closePrompt(pe, state)

	case "request.cancel":
		var pl struct {
			ID     string `json:"id"`
			Reason string `json:"reason"`
		}
		if json.Unmarshal(e.Payload, &pl) != nil || pl.ID == "" {
			return nil
		}
		pe := t.prompts[PromptID(pl.ID)]
		if pe == nil || !pe.open() {
			return nil
		}
		return t.closePrompt(pe, cancelState(pl.Reason))

	case "connection.update":
		var pl struct {
			OpID      string `json:"op_id"`
			Settled   bool   `json:"settled"`
			SettledBy string `json:"settled_by"`
		}
		if json.Unmarshal(e.Payload, &pl) != nil || pl.OpID == "" || !pl.Settled {
			return nil
		}
		pe := t.prompts[PromptID(pl.OpID)]
		if pe == nil || !pe.open() {
			return nil
		}
		state := protocol.PromptAnsweredElsewhere
		switch pl.SettledBy {
		case "deadline":
			state = protocol.PromptExpired
		case "interrupt":
			state = protocol.PromptCancelled
		}
		return t.closePrompt(pe, state)

	case hermes.KindOpenPrompts:
		// The list is complete: what is open here but not listed has ended
		// while we weren't looking (the wait timed out, or it was answered
		// and its turn moved on). Listed prompts are (re)known, not duplicated.
		listed := map[string]bool{}
		var events []protocol.Event
		for _, src := range e.Prompts {
			if src.ID == "" {
				continue
			}
			listed[PromptID(src.ID)] = true
			events = append(events, t.addPrompt(src, t.activeMessage(), true)...)
		}
		for _, id := range t.openPromptIDs() {
			if !listed[id] {
				events = append(events, t.closePrompt(t.prompts[id], protocol.PromptExpired)...)
			}
		}
		return events
	}
	return nil
}

// cancelState maps a request.cancel reason.
func cancelState(reason string) string {
	switch reason {
	case "resolved":
		return protocol.PromptAnsweredElsewhere
	case "timeout":
		return protocol.PromptExpired
	}
	return protocol.PromptCancelled // interrupted, shutdown, session_closed, anything new
}

// controlPayload is an approval.request / clarify.request payload.
type controlPayload struct {
	Kind        string          `json:"kind"`
	PromptID    string          `json:"prompt_id"`
	Generation  json.Number     `json:"execution_generation"`
	Command     string          `json:"command"`
	Description string          `json:"description"`
	Choices     []string        `json:"choices"`
	TimeoutS    json.Number     `json:"timeout_s"`
	Question    string          `json:"question"`
	MultiSelect bool            `json:"multi_select"`
	Edit        json.RawMessage `json:"edit"`
}

func controlPrompt(e hermes.Event) (hermes.OpenPrompt, bool) {
	var pl controlPayload
	if json.Unmarshal(e.Payload, &pl) != nil || pl.PromptID == "" {
		return hermes.OpenPrompt{}, false
	}
	gen := e.Generation
	if gen == 0 {
		gen, _ = pl.Generation.Int64()
	}
	timeout, _ := pl.TimeoutS.Float64()
	src := hermes.OpenPrompt{ID: pl.PromptID, Generation: gen, TimeoutS: int(timeout), Choices: pl.Choices}
	switch e.Kind {
	case "approval.request":
		src.Kind, src.Command, src.Description = hermes.PromptApproval, pl.Command, pl.Description
	default:
		src.Kind, src.Question, src.MultiSelect = hermes.PromptClarify, pl.Question, pl.MultiSelect
	}
	return src, true
}

// activeMessage is the message of the turn in progress ("" if none): server
// requests and resume snapshots carry no admission id.
func (t *Translator) activeMessage() string {
	if t.latest != "" && t.turns[t.latest] != nil {
		return MessageIDForAdmission(t.latest)
	}
	return ""
}

// addPrompt shows a prompt Hermes reports as open. A known prompt is not
// shown again (a closed one stays closed); one restored from the journal
// becomes answerable.
func (t *Translator) addPrompt(src hermes.OpenPrompt, messageID string, hasMessage bool) []protocol.Event {
	id := PromptID(src.ID)
	if pe := t.prompts[id]; pe != nil {
		if pe.open() && !pe.hasSrc {
			pe.src, pe.hasSrc = src, true
		}
		return nil
	}
	if !hasMessage {
		messageID = ""
	}
	now := t.now().UTC()
	p := protocol.Prompt{
		ID:        id,
		AgentID:   t.agentID,
		State:     protocol.PromptOpen,
		CreatedAt: now,
		MessageID: messageID,
	}
	if src.TimeoutS > 0 {
		exp := now.Add(time.Duration(src.TimeoutS) * time.Second)
		p.ExpiresAt = &exp
	}
	switch src.Kind {
	case hermes.PromptApproval:
		p.Kind = protocol.PromptApproval
		p.Title = HumanizeCommand(src.Command, src.Description)
		p.Detail = src.Command
		p.Choices, p.Cautious = approvalChoices(src.Choices)
	case hermes.PromptClarify:
		p.Kind = protocol.PromptQuestion
		p.Questions = []protocol.Question{question(src.ID, src.Question, src.Choices, src.MultiSelect)}
	case hermes.PromptClarifyBatch:
		p.Kind = protocol.PromptQuestion
		for _, q := range src.Questions {
			p.Questions = append(p.Questions, question(q.QID, q.Question, q.Choices, q.MultiSelect))
		}
		if len(p.Questions) == 0 {
			return nil
		}
	case hermes.PromptOnComputer:
		p.Kind = protocol.PromptOnComputer
		p.Title = onComputerTitle(src)
		p.Detail = onComputerDetail
	default:
		return nil
	}
	if p.Kind == protocol.PromptQuestion {
		p.Title = titleQuestion
		if n := len(p.Questions); n > 1 {
			p.Title = fmt.Sprintf(titleQuestionsFormat, n)
		}
	}
	t.prompts[id] = &promptEntry{p: p, src: src, hasSrc: true}
	events := []protocol.Event{protocol.PromptUpserted(p)}
	return append(events, t.refreshNeedsYou(messageID)...)
}

// approvalChoices are the buttons offered, in button order; "session" is
// never offered. Cautious: Hermes's safety check advised against it (only
// once/deny).
func approvalChoices(offered []string) (choices []string, cautious bool) {
	if len(offered) == 0 {
		return []string{protocol.ChoiceOnce, protocol.ChoiceDeny}, false
	}
	cautious = true
	for _, c := range offered {
		if c != protocol.ChoiceOnce && c != protocol.ChoiceDeny {
			cautious = false
		}
	}
	for _, c := range []string{protocol.ChoiceOnce, protocol.ChoiceAlways, protocol.ChoiceDeny} {
		if slices.Contains(offered, c) {
			choices = append(choices, c)
		}
	}
	return choices, cautious
}

const recommendedSuffix = " (Recommended)"

// question builds a protocol question; Hermes marks its recommended choice
// with a " (Recommended)" suffix, which becomes an index.
func question(id, text string, choices []string, multi bool) protocol.Question {
	q := protocol.Question{ID: id, Text: text, Recommended: -1, Multi: multi}
	for i, c := range choices {
		if s, ok := strings.CutSuffix(c, recommendedSuffix); ok {
			c = s
			if q.Recommended < 0 {
				q.Recommended = i
			}
		}
		q.Choices = append(q.Choices, c)
	}
	return q
}

func onComputerTitle(src hermes.OpenPrompt) string {
	switch {
	case src.Method == "sudo":
		return titleSudo
	case src.Method == "secret":
		if src.EnvVar != "" {
			return titleSecret + " (" + src.EnvVar + " stays on the computer)"
		}
		return titleSecret
	case strings.HasPrefix(src.Method, "vault."):
		return titleVault
	case src.Method == "setup_beat":
		return titleSetup
	case src.Method == "connection.request":
		return titleConnection
	}
	return titleOnComputer
}

// closePrompt moves an open prompt to a closed state. While this server's
// answer is in flight the state is held until the answer's result.
func (t *Translator) closePrompt(pe *promptEntry, state string) []protocol.Event {
	if pe.answering {
		if pe.pending == "" {
			pe.pending = state
		}
		return nil
	}
	pe.p.State = state
	t.rememberClosed(pe.p.ID)
	events := []protocol.Event{protocol.PromptUpserted(pe.p)}
	return append(events, t.refreshNeedsYou(pe.p.MessageID)...)
}

func (t *Translator) rememberClosed(id string) {
	t.promptOrder = append(t.promptOrder, id)
	for len(t.promptOrder) > closedPromptMemory {
		old := t.promptOrder[0]
		t.promptOrder = t.promptOrder[1:]
		if pe := t.prompts[old]; pe != nil && !pe.open() {
			delete(t.prompts, old)
		}
	}
}

// openPromptIDs lists the open prompts in a stable order.
func (t *Translator) openPromptIDs() []string {
	var ids []string
	for id, pe := range t.prompts {
		if pe.open() {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	return ids
}

// openPromptFor reports whether a prompt of the agent message messageID is open.
func (t *Translator) openPromptFor(messageID string) bool {
	if messageID == "" {
		return false
	}
	for _, pe := range t.prompts {
		if pe.open() && pe.p.MessageID == messageID {
			return true
		}
	}
	return false
}

// Restore makes the translator aware of prompts and tasks journaled before a
// restart: open prompts are closed (expired) if the next resume does not list
// them, and become answerable once it does; running subagent and process
// tasks keep receiving updates. Running turn (checklist) tasks are ended as
// failed, like the restart fails their turns' messages: the translator no
// longer knows the turn, so nothing else would end them (a turn still running
// starts its task again with its next todo.updated). The returned events
// journal that. Closed prompts and ended tasks are ignored.
func (t *Translator) Restore(prompts []protocol.Prompt, tasks []protocol.Task) []protocol.Event {
	t.mu.Lock()
	defer t.mu.Unlock()
	var events []protocol.Event
	for _, p := range prompts {
		if p.State != protocol.PromptOpen || p.AgentID != t.agentID || t.prompts[p.ID] != nil {
			continue
		}
		t.prompts[p.ID] = &promptEntry{p: p}
	}
	for _, tk := range tasks {
		if tk.AgentID != t.agentID || t.tasks[tk.ID] != nil {
			continue
		}
		if tk.State != protocol.TaskRunning && tk.State != protocol.TaskNeedsYou {
			continue
		}
		te := restoredTask(tk)
		if tk.Kind == protocol.TaskTurn {
			// Not tracked: a later todo.updated of the same turn starts it anew.
			te.t.State = protocol.TaskRunning
			ended := t.endTask(te, protocol.TaskFailed, "")
			events = append(events, ended...)
			continue
		}
		t.addTask(te)
	}
	return events
}

// BeginAnswer checks the owner's answer to a prompt and turns it into the
// answer Hermes takes. The prompt is then "being answered": other answers
// get ErrPromptClosed, and Hermes's own closing events for it are held until
// FinishAnswer (Hermes answered) or AbortAnswer (the call failed).
// choice answers an approval; answers answer a question prompt (one per
// question).
func (t *Translator) BeginAnswer(promptID, choice string, answers []protocol.QuestionAnswer) (hermes.Answer, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	pe := t.prompts[promptID]
	if pe == nil || !pe.open() || pe.answering {
		return hermes.Answer{}, ErrPromptClosed
	}
	if pe.p.Kind == protocol.PromptOnComputer {
		return hermes.Answer{}, fmt.Errorf("%w: answered on the computer", ErrInvalidAnswer)
	}
	if !pe.hasSrc {
		return hermes.Answer{}, ErrPromptUnavailable
	}
	ans := hermes.Answer{PromptID: pe.src.ID, Kind: pe.src.Kind, Generation: pe.src.Generation}
	var summary string
	switch pe.p.Kind {
	case protocol.PromptApproval:
		if len(answers) > 0 || !slices.Contains(pe.p.Choices, choice) {
			return hermes.Answer{}, fmt.Errorf("%w: choice %q not offered", ErrInvalidAnswer, choice)
		}
		ans.Choice, summary = choice, approvalSummary[choice]
	case protocol.PromptQuestion:
		if choice != "" {
			return hermes.Answer{}, fmt.Errorf("%w: a question takes answers, not a choice", ErrInvalidAnswer)
		}
		cas, s, err := questionAnswers(pe.p.Questions, answers)
		if err != nil {
			return hermes.Answer{}, err
		}
		if pe.src.Kind == hermes.PromptClarify {
			cas[0].QID = ""
		}
		ans.Answers, summary = cas, s
	default:
		return hermes.Answer{}, fmt.Errorf("%w: unknown prompt kind", ErrInvalidAnswer)
	}
	pe.answering, pe.summary, pe.pending = true, summary, ""
	return ans, nil
}

// questionAnswers checks one answer per question and returns them in
// question order, with the human summary ("red; apple, plum; skipped").
func questionAnswers(qs []protocol.Question, answers []protocol.QuestionAnswer) ([]hermes.ClarifyAnswer, string, error) {
	byID := map[string]protocol.QuestionAnswer{}
	for _, a := range answers {
		if _, dup := byID[a.QuestionID]; dup {
			return nil, "", fmt.Errorf("%w: question %q answered twice", ErrInvalidAnswer, a.QuestionID)
		}
		byID[a.QuestionID] = a
	}
	if len(byID) != len(qs) {
		return nil, "", fmt.Errorf("%w: %d answers for %d questions", ErrInvalidAnswer, len(byID), len(qs))
	}
	out := make([]hermes.ClarifyAnswer, 0, len(qs))
	parts := make([]string, 0, len(qs))
	for _, q := range qs {
		a, ok := byID[q.ID]
		if !ok {
			return nil, "", fmt.Errorf("%w: question %q not answered", ErrInvalidAnswer, q.ID)
		}
		if a.Skipped {
			out = append(out, hermes.ClarifyAnswer{QID: q.ID, Skipped: true})
			parts = append(parts, "skipped")
			continue
		}
		other := strings.TrimSpace(a.Other)
		if len(a.Choices) == 0 && other == "" {
			return nil, "", fmt.Errorf("%w: question %q has an empty answer", ErrInvalidAnswer, q.ID)
		}
		if !q.Multi && len(a.Choices) > 1 {
			return nil, "", fmt.Errorf("%w: question %q takes one choice", ErrInvalidAnswer, q.ID)
		}
		for i, c := range a.Choices {
			if !slices.Contains(q.Choices, c) || slices.Contains(a.Choices[:i], c) {
				return nil, "", fmt.Errorf("%w: choice %q not offered", ErrInvalidAnswer, c)
			}
		}
		out = append(out, hermes.ClarifyAnswer{QID: q.ID, Choices: a.Choices, Other: other})
		// Read like what Hermes gets: a single-choice question with free
		// text sends the free text.
		switch {
		case !q.Multi && other != "":
			parts = append(parts, other)
		case other != "":
			parts = append(parts, strings.Join(append(slices.Clone(a.Choices), other), ", "))
		default:
			parts = append(parts, strings.Join(a.Choices, ", "))
		}
	}
	return out, strings.Join(parts, "; "), nil
}

// FinishAnswer records what Hermes said to this server's answer and returns
// the prompt's new state to journal: resolved → answered (with the answer's
// summary); already resolved → answered elsewhere; expired → expired. For the
// last two a closing reason Hermes sent meanwhile wins (a batch question
// answered on another device also reports expired).
func (t *Translator) FinishAnswer(promptID string, res hermes.AnswerResult) []protocol.Event {
	t.mu.Lock()
	defer t.mu.Unlock()
	pe := t.prompts[promptID]
	if pe == nil || !pe.answering {
		return nil
	}
	pe.answering = false
	state := pe.pending
	switch res {
	case hermes.AnswerResolved:
		state = protocol.PromptAnswered
		pe.p.Answer = pe.summary
	case hermes.AnswerAlreadyResolved:
		if state == "" {
			state = protocol.PromptAnsweredElsewhere
		}
	default:
		if state == "" {
			state = protocol.PromptExpired
		}
	}
	pe.pending = ""
	return t.closePrompt(pe, state)
}

// AbortAnswer ends an answer that did not reach Hermes (an error): the
// prompt stays open, unless Hermes closed it meanwhile.
func (t *Translator) AbortAnswer(promptID string) []protocol.Event {
	t.mu.Lock()
	defer t.mu.Unlock()
	pe := t.prompts[promptID]
	if pe == nil || !pe.answering {
		return nil
	}
	pe.answering = false
	state := pe.pending
	pe.pending = ""
	if state == "" {
		return nil
	}
	return t.closePrompt(pe, state)
}

// HumanizeCommand is an approval's title: what the agent wants to do, from
// Hermes's description of the dangerous pattern the command matched
// (approval/detection/patterns.py), e.g. "recursive delete" → "Hermes wants
// to delete files or folders". The command itself is shown separately (the
// prompt's Detail); unknown descriptions get a generic sentence.
func HumanizeCommand(cmd, description string) string {
	_ = cmd // shown as the detail; the sentence comes from the description
	d := strings.ToLower(description)
	for _, r := range commandPhrases {
		for _, k := range r.keys {
			if strings.Contains(d, k) {
				return "Hermes wants to " + r.phrase
			}
		}
	}
	return "Hermes wants to run a command that needs your OK"
}

// commandPhrases maps words of Hermes's pattern descriptions to verb
// phrases. The first rule with a matching key wins, so specific rules come
// before general ones.
var commandPhrases = []struct {
	keys   []string
	phrase string
}{
	{[]string{"self-termination", "hermes gateway", "hermes launchd", "hermes update", "start gateway"}, "stop or restart Hermes itself"},
	{[]string{"hermes home", "hermes session", "hermes config"}, "change Hermes's own files"},
	{[]string{"credential", "ssh", "secrets"}, "change files that hold your keys or passwords"},
	{[]string{"root filesystem", "drive root"}, "delete everything on the computer"},
	{[]string{"home directory"}, "delete your home folder"},
	{[]string{"system directory"}, "delete system folders"},
	{[]string{"git reset"}, "throw away unsaved code changes"},
	{[]string{"git clean"}, "delete files that aren't saved in git"},
	{[]string{"force push"}, "overwrite code history on the server"},
	{[]string{"git branch"}, "delete a code branch"},
	{[]string{"backups", "shadow copies"}, "delete backups"},
	{[]string{"volume"}, "delete container data"},
	{[]string{"container destruction", "prune"}, "remove containers"},
	{[]string{"container lifecycle"}, "stop or restart containers"},
	{[]string{"daemon", "remote mode"}, "control containers on another machine"},
	{[]string{"format", "wipe", "block device", "disk", "dd to"}, "erase a disk"},
	{[]string{"sql drop"}, "delete a database table"},
	{[]string{"sql truncate"}, "empty a database table"},
	{[]string{"shutdown", "reboot", "poweroff"}, "shut down or restart the computer"},
	{[]string{"fork bomb"}, "run a command that could freeze the computer"},
	{[]string{"kill"}, "stop running programs"},
	{[]string{"service"}, "stop or restart a system service"},
	{[]string{"permission", "writable", "chown", "acl", "everyone access"}, "change who can access files"},
	{[]string{"boot configuration"}, "change how the computer starts"},
	{[]string{"registry"}, "change Windows settings"},
	{[]string{"remote content", "remote script"}, "run a script from the internet"},
	{[]string{"obfuscation", "encoded command"}, "run a disguised command"},
	{[]string{"reverse shell"}, "open remote access to this computer"},
	{[]string{"uninstall"}, "uninstall software"},
	{[]string{"sudo"}, "run a command as administrator"},
	{[]string{"system config", "system file"}, "change system settings files"},
	{[]string{"project env/config"}, "overwrite a project's settings file"},
	{[]string{"chmod +x", "heredoc"}, "run a script it just wrote"},
	{[]string{"delete", " rm"}, "delete files or folders"},
}
