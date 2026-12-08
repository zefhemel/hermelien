package hermes

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// Prompts: the agent's questions to the owner (docs/hermes-protocol-notes.md,
// "Prompts, server requests and background work").
//
// Two mechanisms reach Hermelien:
//   - controls: approval.request / clarify.request events (in the replay ring,
//     delivered as ordinary Events with their Hermes kind), answered with
//     approval.respond / clarify.respond;
//   - server requests: JSON-RPC requests from the gateway. A batch "clarify"
//     is answered with clarify.lock per question; sudo, secret, vault.* and
//     setup_beat are reported but never answered (secrets are not collected
//     in Hermelien); everything else (window bridges, unknown methods) is
//     dropped silently, because any response, even an error, would settle
//     the request for every client.

const (
	// KindOpenPrompts is a synthetic Event kind emitted after every
	// (re)resume of the Bot Chat. Its Prompts are every prompt open at that
	// moment (session.resume's prompts, open_requests and pending_connection);
	// the list is authoritative: a prompt not in it is no longer open.
	KindOpenPrompts = "hermelien.open_prompts"
	// KindServerRequest is a synthetic Event kind for a server request the
	// translator should show; its Request describes it. The request may also
	// appear in a later KindOpenPrompts list (same ID).
	KindServerRequest = "hermelien.server_request"
)

// PromptKind says how a prompt is answered.
type PromptKind string

const (
	PromptApproval     PromptKind = "approval"      // approval.request control
	PromptClarify      PromptKind = "clarify"       // one clarify.request control (one question)
	PromptClarifyBatch PromptKind = "clarify_batch" // a "clarify" server request (several questions)
	PromptOnComputer   PromptKind = "on_computer"   // sudo, secret, vault.*, setup_beat, connection.request: never answered here
)

// OpenPrompt is one open prompt.
type OpenPrompt struct {
	// ID is the prompt_id (controls), the server request id ("srq-…"), or the
	// connection operation id (connection.request).
	ID         string
	Kind       PromptKind
	Generation int64 // execution_generation (controls only)

	// Approval (Command also for sudo).
	Command, Description string
	Choices              []string // approval choices, or clarify choices as Hermes sent them (" (Recommended)" included)
	TimeoutS             int

	// Clarify (one question).
	Question    string
	MultiSelect bool

	// Clarify batch.
	Questions []BatchQuestion

	// EnvVar is the variable a secret request asks for (secret only).
	EnvVar string

	// Method is the server request method ("clarify" for a batch; sudo,
	// secret, vault.unlock_prompt, setup_beat, …) or "connection.request".
	Method string
}

// BatchQuestion is one question of a batch clarify request.
type BatchQuestion struct {
	QID         string
	Question    string
	Choices     []string
	MultiSelect bool
}

// Answer is the owner's answer to a prompt.
type Answer struct {
	PromptID   string
	Kind       PromptKind
	Generation int64
	Choice     string          // approval: once | always | deny
	Answers    []ClarifyAnswer // clarify: exactly one; clarify_batch: one per question answered, in order
}

// ClarifyAnswer answers one question. Choices are the picked choices as
// offered (a " (Recommended)" suffix is stripped when sending); Other is
// free text.
type ClarifyAnswer struct {
	QID     string // clarify_batch only
	Choices []string
	Other   string
	Skipped bool
}

// AnswerResult is what became of an answer.
type AnswerResult string

const (
	AnswerResolved        AnswerResult = "resolved"         // ours settled the prompt
	AnswerAlreadyResolved AnswerResult = "already_resolved" // someone (or something) settled it first
	AnswerExpired         AnswerResult = "expired"          // the prompt's turn or wait is over
)

// ErrNotConnected is returned by actions that need a live connection to the
// gateway (answers, task actions); they are not queued.
var ErrNotConnected = errors.New("hermes: not connected")

const recommendedSuffix = " (Recommended)"

// EncodeClarifyAnswer renders a's answer the way clarify.respond and
// clarify.lock expect it: "" when skipped; for a multi-select question a JSON
// array string of the picks (and the free text, if any); otherwise the free
// text if any, else the single pick.
func EncodeClarifyAnswer(a ClarifyAnswer, multi bool) string {
	if a.Skipped {
		return ""
	}
	if multi {
		picks := make([]string, 0, len(a.Choices)+1)
		for _, c := range a.Choices {
			picks = append(picks, strings.TrimSuffix(c, recommendedSuffix))
		}
		if a.Other != "" {
			picks = append(picks, a.Other)
		}
		var b bytes.Buffer
		enc := json.NewEncoder(&b)
		enc.SetEscapeHTML(false)
		_ = enc.Encode(picks) // []string always encodes
		return strings.TrimSuffix(b.String(), "\n")
	}
	if a.Other != "" {
		return a.Other
	}
	if len(a.Choices) > 0 {
		return strings.TrimSuffix(a.Choices[0], recommendedSuffix)
	}
	return ""
}

// Answer sends the owner's answer to an open prompt on the current
// connection. It does not wait for a connection: while disconnected it
// returns ErrNotConnected. A prompt settled elsewhere is not an error
// (AnswerAlreadyResolved); one whose turn or wait ended is AnswerExpired.
// On-computer prompts are never answered from Hermelien.
func (a *Agent) Answer(ctx context.Context, ans Answer) (AnswerResult, error) {
	if ans.PromptID == "" {
		return "", errors.New("hermes answer: prompt id required")
	}
	switch ans.Kind {
	case PromptApproval:
		switch ans.Choice {
		case "once", "always", "deny":
		default:
			return "", fmt.Errorf("hermes answer: approval choice %q not allowed", ans.Choice)
		}
	case PromptClarify:
		if len(ans.Answers) != 1 {
			return "", fmt.Errorf("hermes answer: a question takes one answer, got %d", len(ans.Answers))
		}
	case PromptClarifyBatch:
		if len(ans.Answers) == 0 {
			return "", errors.New("hermes answer: no answers")
		}
		for _, qa := range ans.Answers {
			if qa.QID == "" {
				return "", errors.New("hermes answer: batch answer without question id")
			}
		}
	case PromptOnComputer:
		return "", errors.New("hermes answer: this request is answered on the computer")
	default:
		return "", fmt.Errorf("hermes answer: unknown prompt kind %q", ans.Kind)
	}

	c, sid, err := a.current()
	if err != nil {
		return "", err
	}
	switch ans.Kind {
	case PromptApproval:
		var res promptResponseResult
		err := c.Call(ctx, "approval.respond", approvalRespondParams{
			SessionID: sid, ExecutionGeneration: ans.Generation, PromptID: ans.PromptID, Choice: ans.Choice,
		}, &res)
		return controlResult("approval.respond", res, err)
	case PromptClarify:
		qa := ans.Answers[0]
		var res promptResponseResult
		err := c.Call(ctx, "clarify.respond", clarifyRespondParams{
			SessionID: sid, ExecutionGeneration: ans.Generation, PromptID: ans.PromptID,
			Answer: EncodeClarifyAnswer(qa, a.isMulti(ans.PromptID, qa)),
		}, &res)
		return controlResult("clarify.respond", res, err)
	default: // PromptClarifyBatch
		for _, qa := range ans.Answers {
			var res clarifyLockResult
			if err := c.Call(ctx, "clarify.lock", clarifyLockParams{
				RequestID: ans.PromptID, QuestionID: qa.QID,
				Answer: EncodeClarifyAnswer(qa, a.isMulti(batchKey(ans.PromptID, qa.QID), qa)),
			}, &res); err != nil {
				return "", fmt.Errorf("clarify.lock: %w", err)
			}
			switch res.Status {
			case "ok":
			case "expired":
				return AnswerExpired, nil
			default:
				return "", fmt.Errorf("clarify.lock: unexpected status %q", res.Status)
			}
		}
		return AnswerResolved, nil
	}
}

func controlResult(method string, res promptResponseResult, err error) (AnswerResult, error) {
	if err != nil {
		switch rpcReason(err) {
		case "stale_generation":
			// The turn has ended (the prompt was settled at completion).
			return AnswerExpired, nil
		}
		return "", fmt.Errorf("%s: %w", method, err)
	}
	switch res.Status {
	case "resolved":
		return AnswerResolved, nil
	case "already_resolved":
		return AnswerAlreadyResolved, nil
	}
	return "", fmt.Errorf("%s: unexpected status %q", method, res.Status)
}

// rpcReason is the data.reason of a JSON-RPC error answer ("" otherwise).
func rpcReason(err error) string {
	var rpcErr *RPCError
	if !errors.As(err, &rpcErr) || len(rpcErr.Data) == 0 {
		return ""
	}
	var d struct {
		Reason string `json:"reason"`
	}
	_ = json.Unmarshal(rpcErr.Data, &d)
	return d.Reason
}

// current is the ready connection and Bot Chat, without waiting.
func (a *Agent) current() (*Conn, string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.cur == nil {
		return nil, "", ErrNotConnected
	}
	return a.cur, a.botChat, nil
}

// --- remembering what Hermes asked -----------------------------------------

const (
	maxRememberedQuestions = 512
	maxRememberedCancels   = 256
)

func batchKey(requestID, qid string) string { return requestID + "\x00" + qid }

// isMulti reports whether the question (a prompt id, or a batchKey) is
// multi-select, as last seen from Hermes. An unknown question with several
// picks is taken to be multi-select.
func (a *Agent) isMulti(key string, qa ClarifyAnswer) bool {
	a.mu.Lock()
	multi, ok := a.multi[key]
	a.mu.Unlock()
	if ok {
		return multi
	}
	return len(qa.Choices) > 1 || (len(qa.Choices) == 1 && qa.Other != "")
}

func (a *Agent) rememberQuestions(p OpenPrompt) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.multi) >= maxRememberedQuestions {
		a.multi = map[string]bool{}
	}
	switch p.Kind {
	case PromptClarify:
		a.multi[p.ID] = p.MultiSelect
	case PromptClarifyBatch:
		for _, q := range p.Questions {
			a.multi[batchKey(p.ID, q.QID)] = q.MultiSelect
		}
	}
}

// rememberCancel records a settled server request, so the request itself is
// dropped if it is drained after its request.cancel event (separate queues).
func (a *Agent) rememberCancel(id string) {
	if id == "" {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.cancelled[id] {
		return
	}
	a.cancelled[id] = true
	a.cancelOrder = append(a.cancelOrder, id)
	if len(a.cancelOrder) > maxRememberedCancels {
		delete(a.cancelled, a.cancelOrder[0])
		a.cancelOrder = a.cancelOrder[1:]
	}
}

func (a *Agent) wasCancelled(id string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.cancelled[id]
}

// noteControl updates what the agent remembers from a session event.
func (a *Agent) noteControl(ev sessionEvent) {
	switch ev.Type {
	case "clarify.request":
		if p, ok := promptFromControl(ev.Payload); ok {
			a.rememberQuestions(p)
		}
	case "request.cancel":
		var pl struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal(ev.Payload, &pl)
		a.rememberCancel(pl.ID)
	}
}

// --- decoding --------------------------------------------------------------

// controlPayload is an approval.request / clarify.request payload, and an
// entry of session.resume's prompts.
type controlPayload struct {
	Kind                string          `json:"kind"`
	PromptID            string          `json:"prompt_id"`
	ExecutionGeneration json.RawMessage `json:"execution_generation"`
	Command             string          `json:"command"`
	Description         string          `json:"description"`
	Choices             []string        `json:"choices"`
	TimeoutS            json.RawMessage `json:"timeout_s"`
	Question            string          `json:"question"`
	MultiSelect         bool            `json:"multi_select"`
}

func promptFromControl(raw json.RawMessage) (OpenPrompt, bool) {
	var pl controlPayload
	if json.Unmarshal(raw, &pl) != nil || pl.PromptID == "" {
		return OpenPrompt{}, false
	}
	return pl.prompt(0)
}

// prompt is the control as an open prompt, of the generation gen (0: the
// payload's own). ok is false for a kind other than approval or clarify.
func (pl controlPayload) prompt(gen int64) (OpenPrompt, bool) {
	if gen == 0 {
		gen = jsonInt(pl.ExecutionGeneration)
	}
	p := OpenPrompt{ID: pl.PromptID, Generation: gen, TimeoutS: int(jsonInt(pl.TimeoutS))}
	switch pl.Kind {
	case "approval":
		p.Kind, p.Command, p.Description, p.Choices = PromptApproval, pl.Command, pl.Description, pl.Choices
	case "clarify":
		p.Kind, p.Question, p.Choices, p.MultiSelect = PromptClarify, pl.Question, pl.Choices, pl.MultiSelect
	default:
		return OpenPrompt{}, false
	}
	return p, true
}

// openRequest is an entry of open_requests (session.resume,
// session.events.since): a server request still waiting for its answer.
type openRequest struct {
	ID     string          `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
}

// promptFromRequest maps a server request to a prompt. ok is false for
// requests Hermelien ignores (window bridges, unknown methods).
func promptFromRequest(id, method string, params json.RawMessage) (OpenPrompt, bool) {
	if id == "" {
		return OpenPrompt{}, false
	}
	switch {
	case method == "clarify":
		var pl struct {
			Questions []struct {
				QID         string   `json:"qid"`
				Question    string   `json:"question"`
				Choices     []string `json:"choices"`
				MultiSelect bool     `json:"multi_select"`
			} `json:"questions"`
		}
		if json.Unmarshal(params, &pl) != nil || len(pl.Questions) == 0 {
			return OpenPrompt{}, false
		}
		p := OpenPrompt{ID: id, Kind: PromptClarifyBatch, Method: method}
		for _, q := range pl.Questions {
			p.Questions = append(p.Questions, BatchQuestion{QID: q.QID, Question: q.Question, Choices: q.Choices, MultiSelect: q.MultiSelect})
		}
		return p, true
	case method == "sudo", method == "secret", method == "setup_beat", strings.HasPrefix(method, "vault."):
		var pl struct {
			Command string `json:"command"`
			EnvVar  string `json:"env_var"`
		}
		_ = json.Unmarshal(params, &pl)
		return OpenPrompt{ID: id, Kind: PromptOnComputer, Method: method, Command: pl.Command, EnvVar: pl.EnvVar}, true
	}
	return OpenPrompt{}, false
}

// promptFromConnection maps session.resume's pending_connection snapshot.
func promptFromConnection(raw json.RawMessage) (OpenPrompt, bool) {
	if len(raw) == 0 || string(raw) == "null" {
		return OpenPrompt{}, false
	}
	var pl struct {
		OpID           string          `json:"op_id"`
		TimeoutSeconds json.RawMessage `json:"timeout_seconds"`
	}
	if json.Unmarshal(raw, &pl) != nil || pl.OpID == "" {
		return OpenPrompt{}, false
	}
	return OpenPrompt{ID: pl.OpID, Kind: PromptOnComputer, Method: "connection.request", TimeoutS: int(jsonInt(pl.TimeoutSeconds))}, true
}

// openPrompts lists the prompts open according to a session.resume result.
func (r sessionResumeResult) openPrompts(botChat string) []OpenPrompt {
	out := []OpenPrompt{}
	for _, raw := range r.Prompts {
		if p, ok := promptFromControl(raw); ok {
			out = append(out, p)
		}
	}
	for _, or := range r.OpenRequests {
		if s := sessionIDOf(or.Params); s != "" && s != botChat {
			continue
		}
		if p, ok := promptFromRequest(or.ID, or.Method, or.Params); ok {
			out = append(out, p)
		}
	}
	if p, ok := promptFromConnection(r.PendingConnection); ok {
		out = append(out, p)
	}
	return out
}

// serverRequest handles one drained server→client request: it never
// answers, and reports only the requests the translator shows.
func (a *Agent) serverRequest(ctx context.Context, f Frame) {
	if f.SessionID != a.BotChatID() {
		return
	}
	var id string
	if json.Unmarshal(f.ID, &id) != nil || a.wasCancelled(id) {
		return
	}
	p, ok := promptFromRequest(id, f.Method, f.Params)
	if !ok {
		return
	}
	a.rememberQuestions(p)
	a.emit(ctx, Event{AgentID: a.id, Kind: KindServerRequest, Request: p, Body: PromptOpened{Prompt: p}})
}

// jsonInt reads a JSON number (or numeric string); 0 for null or anything else.
func jsonInt(raw json.RawMessage) int64 {
	if len(raw) == 0 {
		return 0
	}
	var n json.Number
	if json.Unmarshal(raw, &n) != nil {
		var s string
		if json.Unmarshal(raw, &s) != nil {
			return 0
		}
		n = json.Number(s)
	}
	if i, err := n.Int64(); err == nil {
		return i
	}
	if f, err := n.Float64(); err == nil {
		return int64(f)
	}
	return 0
}
