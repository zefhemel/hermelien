package hermes

import (
	"context"
	"fmt"
	"time"
)

// Background work of a chat (the Bot Chat, "", or an open chat): delegated
// subagents, background processes and the running turn
// (docs/hermes-protocol-notes.md, "Background work"). Every method uses the
// current connection and returns ErrNotConnected while there is none, and
// ErrChatNotOpen for a chat that isn't open (so polling a closed chat sends
// nothing); params carry exactly the documented keys.

// Subagent is one live delegated child of a chat. Finished subagents
// leave subagent.list.
type Subagent struct {
	ID, ParentID, Goal, LastTool string
	Status                       SubagentStatus
	Depth, ToolCount             int
	StartedAt                    time.Time
	AcceptingSteer               bool
}

// Process is one background process started by a chat.
type Process struct {
	ID, Command, Status string // Status: running | exited
	ExitCode            *int
	StartedAt, ExitedAt time.Time // ExitedAt is zero while running
	OutputTail          string
}

type sessionOnlyParams struct {
	SessionID string `json:"session_id"`
}

type subagentParams struct {
	SessionID  string `json:"session_id"`
	SubagentID string `json:"subagent_id"`
}

type subagentSteerParams struct {
	SessionID  string `json:"session_id"`
	SubagentID string `json:"subagent_id"`
	Text       string `json:"text"`
}

type processKillParams struct {
	SessionID string `json:"session_id"`
	ProcessID string `json:"process_id"`
}

type sessionInterruptParams struct {
	SessionID           string `json:"session_id"`
	ExecutionGeneration int64  `json:"execution_generation"`
}

type subagentListResult struct {
	Subagents []struct {
		SubagentID     string      `json:"subagent_id"`
		ParentID       string      `json:"parent_id"`
		Depth          int         `json:"depth"`
		Goal           string      `json:"goal"`
		Status         string      `json:"status"`
		ToolCount      int         `json:"tool_count"`
		LastTool       string      `json:"last_tool"`
		StartedAt      unixSeconds `json:"started_at"`
		AcceptingSteer bool        `json:"accepting_steer"`
	} `json:"subagents"`
}

type subagentTailResult struct {
	Text string `json:"text"`
}

type statusResult struct {
	Status string `json:"status"`
}

type processKillResult struct {
	Status string `json:"status"`
	Error  string `json:"error"`
}

type processListResult struct {
	Processes []struct {
		SessionID    string      `json:"session_id"` // the process id
		Command      string      `json:"command"`
		Status       string      `json:"status"`
		ExitCode     *int        `json:"exit_code"`
		StartedEpoch unixSeconds `json:"started_epoch"`
		ExitedAt     unixSeconds `json:"exited_at"`
		OutputTail   string      `json:"output_tail"`
	} `json:"processes"`
}

// Subagents lists chat's live subagents (subagent.list). With no
// live turn the list is empty, not an error.
func (a *Agent) Subagents(ctx context.Context, chat string) ([]Subagent, error) {
	res, err := sessionCall[subagentListResult](ctx, a, chat, noWait, "subagent.list", sessionOnly)
	if noLiveTurn(err) {
		return []Subagent{}, nil
	}
	if err != nil {
		return nil, err
	}
	out := make([]Subagent, 0, len(res.Subagents))
	for _, r := range res.Subagents {
		out = append(out, Subagent{
			ID: r.SubagentID, ParentID: r.ParentID, Goal: r.Goal, Status: subagentStatus(r.Status), LastTool: r.LastTool,
			Depth: r.Depth, ToolCount: r.ToolCount, StartedAt: time.Time(r.StartedAt), AcceptingSteer: r.AcceptingSteer,
		})
	}
	return out, nil
}

// SubagentTail returns the end of a subagent's live transcript (≤16 KB);
// "" when it is not available (yet, or any more).
func (a *Agent) SubagentTail(ctx context.Context, chat, id string) (string, error) {
	res, err := sessionCall[subagentTailResult](ctx, a, chat, noWait, "subagent.tail", subagent(id))
	return res.Text, err
}

// StopSubagent interrupts a subagent (subagent.interrupt). A subagent that
// is already gone is not an error.
func (a *Agent) StopSubagent(ctx context.Context, chat, id string) error {
	_, err := sessionCall[noResult](ctx, a, chat, noWait, "subagent.interrupt", subagent(id))
	if noLiveTurn(err) {
		return nil
	}
	return err
}

// SteerSubagent queues text for a live subagent (subagent.steer). queued is
// false when Hermes rejected it (the subagent no longer accepts steering).
func (a *Agent) SteerSubagent(ctx context.Context, chat, id, text string) (queued bool, err error) {
	res, err := sessionCall[statusResult](ctx, a, chat, noWait, "subagent.steer", func(sid string) subagentSteerParams {
		return subagentSteerParams{SessionID: sid, SubagentID: id, Text: text}
	})
	if err != nil {
		return false, err
	}
	switch res.Status {
	case "queued":
		return true, nil
	case "rejected":
		return false, nil
	}
	return false, fmt.Errorf("subagent.steer: unexpected status %q", res.Status)
}

// Processes lists chat's background processes (process.list),
// running and recently exited.
func (a *Agent) Processes(ctx context.Context, chat string) ([]Process, error) {
	res, err := sessionCall[processListResult](ctx, a, chat, noWait, "process.list", sessionOnly)
	if err != nil {
		return nil, err
	}
	out := make([]Process, 0, len(res.Processes))
	for _, r := range res.Processes {
		out = append(out, Process{
			ID: r.SessionID, Command: r.Command, Status: r.Status, ExitCode: r.ExitCode,
			StartedAt: time.Time(r.StartedEpoch), ExitedAt: time.Time(r.ExitedAt), OutputTail: r.OutputTail,
		})
	}
	return out, nil
}

// StopProcess kills a background process (process.kill). A process that
// has already exited or is unknown is not an error.
func (a *Agent) StopProcess(ctx context.Context, chat, id string) error {
	res, err := sessionCall[processKillResult](ctx, a, chat, noWait, "process.kill", func(sid string) processKillParams {
		return processKillParams{SessionID: sid, ProcessID: id}
	})
	if processGone(err) {
		return nil
	}
	if err != nil {
		return err
	}
	switch res.Status {
	case "killed", "already_exited", "not_found":
		return nil
	}
	return fmt.Errorf("process.kill: status %q: %s", res.Status, res.Error)
}

// StopTurn interrupts chat's running turn of the given generation
// (session.interrupt). A turn that has already ended is not an error.
func (a *Agent) StopTurn(ctx context.Context, chat string, generation int64) error {
	_, err := sessionCall[noResult](ctx, a, chat, noWait, "session.interrupt", func(sid string) sessionInterruptParams {
		return sessionInterruptParams{SessionID: sid, ExecutionGeneration: generation}
	})
	if asRPCError(err).HasReason("stale_generation") {
		return nil
	}
	return err
}

func sessionOnly(sid string) sessionOnlyParams { return sessionOnlyParams{SessionID: sid} }

func subagent(id string) func(sid string) subagentParams {
	return func(sid string) subagentParams { return subagentParams{SessionID: sid, SubagentID: id} }
}

// noLiveTurn reports whether err says the session has no live turn (or
// subagent registry) for us: reason not_found / stale_generation, or the
// legacy path's bare 4001 "session not found".
func noLiveTurn(err error) bool {
	e := asRPCError(err)
	return e.HasReason("not_found", "stale_generation") || e.legacyCode(4001)
}

// processGone reports whether a process.kill error says the session no
// longer owns the process: the authority path refuses with reason
// process_not_found (never a not_found status), the legacy path answers
// code 4044.
func processGone(err error) bool {
	e := asRPCError(err)
	return e.HasReason("process_not_found") || e.legacyCode(4044)
}
