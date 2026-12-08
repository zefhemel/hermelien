package hermes

import (
	"encoding/json"
	"reflect"
	"testing"
)

func intp(n int) *int           { return &n }
func boolp(b bool) *bool        { return &b }
func floatp(f float64) *float64 { return &f }

// Payloads are shaped as recorded (internal/hermes/testdata/recordings),
// trimmed to the fields that matter plus a few that do not.
func TestDecodeEvent(t *testing.T) {
	pending := []PendingAdmission{{AdmissionID: "adm2", InputID: "in2", Text: "next", Status: "queued", Controls: []string{"steer"}}}
	cases := []struct {
		name, kind, payload string
		gen                 json.RawMessage // params execution_generation
		want                EventBody
		wantGen             int64
	}{
		{name: "start", kind: "message.start", payload: `{"display_kind":null,"display_text":null,"text":"hi"}`, want: MessageStart{}},
		{name: "start empty", kind: "message.start", payload: `{}`, want: MessageStart{}},
		{name: "start not an object", kind: "message.start", payload: `[]`, want: Unknown{Kind: "message.start"}},
		{
			name: "wake-up process", kind: "message.start",
			payload: `{"display_kind":"process_complete","display_text":"Background Process Finished: sleep 20; echo done","text":"[IMPORTANT: Background process proc_b3c880963dac completed normally (exit code 0).\nCommand: sleep 20; echo done\nOutput:\ndone\n]"}`,
			want:    WakeUp{Process: &ProcEnd{ProcID: "proc_b3c880963dac", Command: "sleep 20; echo done", ExitCode: intp(0)}},
		},
		{
			name: "wake-up process failed, unnamed", kind: "message.start",
			payload: `{"display_kind":"process_complete","display_text":"Background Process Finished: make","text":"Background process exited with exit code 2."}`,
			want:    WakeUp{Process: &ProcEnd{Command: "make", ExitCode: intp(2)}},
		},
		{
			name: "wake-up delegation", kind: "message.start",
			payload: `{"display_kind":"async_delegation_complete","display_text":"Subagent Task Completed: List three prime numbers and report them.","text":"[ASYNC DELEGATION BATCH COMPLETE — deleg_64824acc]\nA background fan-out unit…"}`,
			want:    WakeUp{Delegation: &DelegEnd{ID: "deleg_64824acc", Text: "List three prime numbers and report them."}},
		},
		{
			name: "wake-up delegation interrupted", kind: "message.start",
			payload: `{"display_kind":"async_delegation_complete","display_text":"Subagent Task Interrupted: Count sheep","text":"[ASYNC DELEGATION BATCH COMPLETE — deleg_1]"}`,
			want:    WakeUp{Delegation: &DelegEnd{ID: "deleg_1", Interrupted: true, Text: "Count sheep"}},
		},
		{
			name: "wake-up delegation, other text", kind: "message.start",
			payload: `{"display_kind":"async_delegation_complete","display_text":"Count sheep","text":"done"}`,
			want:    WakeUp{Delegation: &DelegEnd{Text: "Count sheep"}},
		},
		{
			name: "delta", kind: "message.delta", payload: `{"offset":3,"segment":1,"text":"pong","turn_id":"t"}`,
			want: MessageDelta{Text: "pong", Segment: 1, Offset: intp(3)},
		},
		{name: "delta boundary", kind: "message.delta", payload: `{"text":null,"segment":0}`, want: MessageDelta{Boundary: true}},
		{name: "delta malformed", kind: "message.delta", payload: `not json`, want: Unknown{Kind: "message.delta"}},
		{
			name: "complete", kind: "message.complete", payload: `{"admission_id":"a","content":"pong","outcome":"completed","status":"complete","text":"pong","error":null}`,
			want: MessageComplete{Outcome: OutcomeCompleted, Text: "pong"},
		},
		{name: "complete content only", kind: "message.complete", payload: `{"text":"","content":"from content"}`, want: MessageComplete{Text: "from content"}},
		{name: "complete error null", kind: "message.complete", payload: `{"text":"ok","error":null}`, want: MessageComplete{Text: "ok"}},
		{name: "complete error empty", kind: "message.complete", payload: `{"text":"ok","error":""}`, want: MessageComplete{Text: "ok"}},
		{
			name: "complete error", kind: "message.complete", payload: `{"text":"raw error text","partial":"Half a","status":"complete","error":"boom"}`,
			want: MessageComplete{Outcome: OutcomeFailed, Text: "Half a", Failed: true},
		},
		{name: "complete failed status", kind: "message.complete", payload: `{"text":"x","status":"error"}`, want: MessageComplete{Outcome: OutcomeFailed, Failed: true}},
		{
			name: "complete cancelled", kind: "message.complete", payload: `{"admission_id":"Y1","text":"","content":"","outcome":"cancelled"}`,
			want: MessageComplete{Outcome: OutcomeCancelled, Failed: true},
		},
		{name: "complete steered", kind: "message.complete", payload: `{"text":"","content":"","outcome":"steered"}`, want: MessageComplete{Outcome: OutcomeSteered, Failed: true}},
		{name: "complete no payload", kind: "message.complete", payload: `null`, want: MessageComplete{}},
		{name: "complete malformed", kind: "message.complete", payload: `"x"`, want: Unknown{Kind: "message.complete"}},
		{name: "thinking", kind: "thinking.delta", payload: `{"text":"(¬_¬) reasoning..."}`, want: ThinkingDelta{Text: "(¬_¬) reasoning..."}},
		{
			name: "tool start", kind: "tool.start", payload: `{"args":{"command":"ls"},"context":"ls -la","name":"terminal","tool_call_id":"c","tool_id":"t1","tool_name":"terminal"}`,
			want: ToolCall{ID: "t1", Name: "terminal", Context: "ls -la"},
		},
		{
			name: "tool complete", kind: "tool.complete", payload: `{"args":{"command":"ls"},"context":"ls -la","duration_s":0.25,"is_error":true,"name":"terminal","result":"{}","tool_id":"t1"}`,
			want: ToolCall{ID: "t1", Name: "terminal", Context: "ls -la", Done: true, Failed: true, DurationS: floatp(0.25)},
		},
		{name: "tool without id", kind: "tool.start", payload: `{"name":"terminal"}`, want: Unknown{Kind: "tool.start"}},
		{
			name: "background started", kind: "tool.complete",
			payload: `{"name":"terminal","args":{"background":true,"command":"sleep 20; echo done","notify":true},"result":"{\"output\": \"Background process started\", \"session_id\": \"proc_b3c880963dac\", \"pid\": 65923}","tool_id":"call_1","context":"sleep 20 + 1 command","duration_s":0.05,"is_error":false}`,
			want: BackgroundStarted{
				Tool:   ToolCall{ID: "call_1", Name: "terminal", Context: "sleep 20 + 1 command", Done: true, DurationS: floatp(0.05)},
				ProcID: "proc_b3c880963dac", Command: "sleep 20; echo done",
			},
		},
		{
			name: "background result as object", kind: "tool.complete",
			payload: `{"name":"terminal","args":{"background":true,"command":"sleep 9"},"result":{"session_id":"proc_aa"},"tool_id":"c"}`,
			want:    BackgroundStarted{Tool: ToolCall{ID: "c", Name: "terminal", Done: true}, ProcID: "proc_aa", Command: "sleep 9"},
		},
		{
			name: "foreground terminal", kind: "tool.complete",
			payload: `{"name":"terminal","args":{"command":"ls"},"result":"{\"session_id\":\"proc_aa\"}","tool_id":"c"}`,
			want:    ToolCall{ID: "c", Name: "terminal", Done: true},
		},
		{
			name: "session info", kind: "session.info",
			payload: `{"title":"Bot Chat","running":true,"pending":[{"admission_id":"adm2","input_id":"in2","text":"next","status":"queued","steering":false,"controls":["steer"],"automation":false,"display_kind":null}]}`,
			want:    SessionInfo{Running: boolp(true), Pending: &pending},
		},
		{name: "session info partial", kind: "session.info", payload: `{"title":"Bot Chat"}`, want: SessionInfo{}},
		{name: "session info malformed", kind: "session.info", payload: `[]`, want: Unknown{Kind: "session.info"}},
		{
			name: "subagent spawn", kind: "subagent.spawn_requested", payload: `{"depth":0,"goal":"List primes","subagent_id":"sa-0","text":"List primes"}`,
			want: SubagentEvent{Phase: SubagentStarted, ID: "sa-0", Goal: "List primes", Text: "List primes"},
		},
		{
			name: "subagent start", kind: "subagent.start", payload: `{"delegation_id":"deleg_64824acc","goal":"List primes","subagent_id":"sa-0"}`,
			want: SubagentEvent{Phase: SubagentStarted, ID: "sa-0", Goal: "List primes", DelegationID: "deleg_64824acc"},
		},
		{
			name: "subagent tool", kind: "subagent.tool", payload: `{"subagent_id":"sa-0","tool_name":"web","tool_preview":"search primes"}`,
			want: SubagentEvent{Phase: SubagentTool, ID: "sa-0", ToolName: "web", ToolPreview: "search primes"},
		},
		{
			name: "subagent complete", kind: "subagent.complete", payload: `{"delegation_id":"deleg_1","status":"completed","subagent_id":"sa-0","summary":"[2,3,5]","text":"[2,3,5]"}`,
			want: SubagentEvent{Phase: SubagentComplete, ID: "sa-0", DelegationID: "deleg_1", Status: SubagentStatusCompleted, Summary: "[2,3,5]", Text: "[2,3,5]"},
		},
		{name: "subagent without id", kind: "subagent.start", payload: `{"goal":"x"}`, want: Unknown{Kind: "subagent.start"}},
		{name: "subagent thinking", kind: "subagent.thinking", payload: `{"subagent_id":"sa-0"}`, want: Unknown{Kind: "subagent.thinking"}},
		{
			name: "todos", kind: "todo.updated", payload: `{"revision":2,"todos":[{"id":"1","content":"Read","status":"completed"},{"id":"2","content":"Fix","status":"in_progress"}]}`,
			want: TodoList{Todos: []Todo{{ID: "1", Content: "Read", Status: TodoCompleted}, {ID: "2", Content: "Fix", Status: TodoInProgress}}},
		},
		{
			name: "approval", kind: "approval.request", gen: json.RawMessage(`89`),
			payload: `{"choices":["once","deny","session","always"],"command":"rm -rf /tmp/x","description":"delete in root path","execution_generation":89,"kind":"approval","prompt_id":"ap1","timeout_s":300}`,
			want:    PromptOpened{Prompt: OpenPrompt{ID: "ap1", Kind: PromptApproval, Generation: 89, Command: "rm -rf /tmp/x", Description: "delete in root path", Choices: []string{"once", "deny", "session", "always"}, TimeoutS: 300}},
			wantGen: 89,
		},
		{
			name: "clarify, generation from payload", kind: "clarify.request",
			payload: `{"choices":["red","blue"],"execution_generation":12,"kind":"clarify","multi_select":true,"prompt_id":"cl1","question":"Which?","timeout_s":120}`,
			want:    PromptOpened{Prompt: OpenPrompt{ID: "cl1", Kind: PromptClarify, Generation: 12, Question: "Which?", Choices: []string{"red", "blue"}, MultiSelect: true, TimeoutS: 120}},
			wantGen: 12,
		},
		{name: "approval without id", kind: "approval.request", payload: `{"kind":"approval"}`, want: Unknown{Kind: "approval.request"}},
		{
			name: "connection", kind: "connection.request", payload: `{"op_id":"op1","timeout_seconds":90}`,
			want: PromptOpened{Prompt: OpenPrompt{ID: "op1", Kind: PromptOnComputer, Method: "connection.request", TimeoutS: 90}},
		},
		{name: "approval settled", kind: "approval.settled", payload: `{"execution_generation":89,"prompt_id":"ap1"}`, want: PromptClosed{ID: "ap1", Reason: CloseSettled}, wantGen: 89},
		{name: "clarify settled", kind: "clarify.settled", payload: `{"prompt_id":"cl1"}`, want: PromptClosed{ID: "cl1", Reason: CloseSettled}},
		{name: "request cancel", kind: "request.cancel", payload: `{"id":"srq-3bdb3447ebd4","method":"clarify","reason":"resolved"}`, want: PromptClosed{ID: "srq-3bdb3447ebd4", Reason: CloseResolved}},
		{name: "request cancel timeout", kind: "request.cancel", payload: `{"id":"srq-1","reason":"timeout"}`, want: PromptClosed{ID: "srq-1", Reason: CloseTimeout}},
		{name: "request cancel interrupted", kind: "request.cancel", payload: `{"id":"srq-1","reason":"interrupted"}`, want: PromptClosed{ID: "srq-1", Reason: CloseInterrupted}},
		{name: "request cancel shutdown", kind: "request.cancel", payload: `{"id":"srq-1","reason":"shutdown"}`, want: PromptClosed{ID: "srq-1", Reason: CloseCancelled}},
		{name: "connection settled", kind: "connection.update", payload: `{"op_id":"op1","settled":true,"settled_by":"client"}`, want: PromptClosed{ID: "op1", Reason: CloseResolved}},
		{name: "connection deadline", kind: "connection.update", payload: `{"op_id":"op1","settled":true,"settled_by":"deadline"}`, want: PromptClosed{ID: "op1", Reason: CloseTimeout}},
		{name: "connection interrupt", kind: "connection.update", payload: `{"op_id":"op1","settled":true,"settled_by":"interrupt"}`, want: PromptClosed{ID: "op1", Reason: CloseInterrupted}},
		{name: "connection progress", kind: "connection.update", payload: `{"op_id":"op1","settled":false}`, want: Unknown{Kind: "connection.update"}},
		{name: "usage", kind: "session.usage", payload: `{"total_tokens":10}`, want: Unknown{Kind: "session.usage"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := decodeEvent(sessionEvent{
				Type: tc.kind, SessionID: "s", Seq: 1, AdmissionID: "adm",
				Payload: json.RawMessage(tc.payload), ExecutionGeneration: tc.gen,
			})
			if !reflect.DeepEqual(e.Body, tc.want) {
				t.Errorf("body =\n%#v\nwant\n%#v", e.Body, tc.want)
			}
			if e.AdmissionID != "adm" || e.Generation != tc.wantGen {
				t.Errorf("admission %q generation %d, want adm %d", e.AdmissionID, e.Generation, tc.wantGen)
			}
		})
	}
}

// DecodeEvent takes the params of an "event" notification.
func TestDecodeEventParams(t *testing.T) {
	e := DecodeEvent(json.RawMessage(`{"type":"message.delta","session_id":"s","seq":7,"admission_id":"a1","execution_generation":4,"payload":{"text":"hi","segment":0,"offset":0}}`))
	want := Event{AdmissionID: "a1", Generation: 4, Body: MessageDelta{Text: "hi", Offset: intp(0)}}
	if !reflect.DeepEqual(e, want) {
		t.Errorf("got %#v, want %#v", e, want)
	}
	if e := DecodeEvent(json.RawMessage(`not json`)); !reflect.DeepEqual(e.Body, Unknown{}) {
		t.Errorf("malformed params: %#v", e)
	}
}

func TestStatusStrings(t *testing.T) {
	if CloseReason(0).String() != "unset" || CloseCancelled.String() != "cancelled" || CloseSettled.String() != "settled" ||
		SubagentStatusFailed.String() != "failed" || SubagentStatusOther.String() != "other" ||
		TodoInProgress.String() != "in_progress" || TodoOther.String() != "other" {
		t.Error("String() names a status wrongly")
	}
}

func TestStatusWords(t *testing.T) {
	for word, want := range map[string]SubagentStatus{
		"running": SubagentStatusRunning, "completed": SubagentStatusCompleted, "interrupted": SubagentStatusInterrupted,
		"failed": SubagentStatusFailed, "error": SubagentStatusFailed, "timeout": SubagentStatusFailed, "": SubagentStatusOther, "new": SubagentStatusOther,
	} {
		if got := subagentStatus(word); got != want {
			t.Errorf("subagentStatus(%q) = %v, want %v", word, got, want)
		}
	}
	for word, want := range map[string]TodoStatus{
		"pending": TodoPending, "in_progress": TodoInProgress, "completed": TodoCompleted, "cancelled": TodoOther, "": TodoOther,
	} {
		if got := todoStatus(word); got != want {
			t.Errorf("todoStatus(%q) = %v, want %v", word, got, want)
		}
	}
}
