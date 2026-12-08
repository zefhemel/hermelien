package hermes

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// Background work of the Bot Chat: delegated subagents, background
// processes and the running turn (docs/hermes-protocol-notes.md,
// "Background work"). Every method uses the current connection and returns
// ErrNotConnected while there is none; params carry exactly the documented
// keys.

// Subagent is one live delegated child of the Bot Chat. Finished subagents
// leave subagent.list.
type Subagent struct {
	ID, ParentID, Goal, Status, LastTool string
	Depth, ToolCount                     int
	StartedAt                            time.Time
	AcceptingSteer                       bool
}

// Process is one background process started by the Bot Chat.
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
		SubagentID     string  `json:"subagent_id"`
		ParentID       string  `json:"parent_id"`
		Depth          int     `json:"depth"`
		Goal           string  `json:"goal"`
		Status         string  `json:"status"`
		ToolCount      int     `json:"tool_count"`
		LastTool       string  `json:"last_tool"`
		StartedAt      float64 `json:"started_at"`
		AcceptingSteer bool    `json:"accepting_steer"`
	} `json:"subagents"`
}

type processListResult struct {
	Processes []struct {
		SessionID    string  `json:"session_id"` // the process id
		Command      string  `json:"command"`
		Status       string  `json:"status"`
		ExitCode     *int    `json:"exit_code"`
		StartedEpoch float64 `json:"started_epoch"`
		ExitedAt     float64 `json:"exited_at"`
		OutputTail   string  `json:"output_tail"`
	} `json:"processes"`
}

// Subagents lists the Bot Chat's live subagents (subagent.list). With no
// live turn the list is empty, not an error.
func (a *Agent) Subagents(ctx context.Context) ([]Subagent, error) {
	c, sid, err := a.current()
	if err != nil {
		return nil, err
	}
	var res subagentListResult
	if err := c.Call(ctx, "subagent.list", sessionOnlyParams{SessionID: sid}, &res); err != nil {
		if noLiveTurn(err) {
			return []Subagent{}, nil
		}
		return nil, fmt.Errorf("subagent.list: %w", err)
	}
	out := make([]Subagent, 0, len(res.Subagents))
	for _, r := range res.Subagents {
		out = append(out, Subagent{
			ID: r.SubagentID, ParentID: r.ParentID, Goal: r.Goal, Status: r.Status, LastTool: r.LastTool,
			Depth: r.Depth, ToolCount: r.ToolCount, StartedAt: epochTime(r.StartedAt), AcceptingSteer: r.AcceptingSteer,
		})
	}
	return out, nil
}

// SubagentTail returns the end of a subagent's live transcript (≤16 KB);
// "" when it is not available (yet, or any more).
func (a *Agent) SubagentTail(ctx context.Context, id string) (string, error) {
	c, sid, err := a.current()
	if err != nil {
		return "", err
	}
	var res struct {
		Text string `json:"text"`
	}
	if err := c.Call(ctx, "subagent.tail", subagentParams{SessionID: sid, SubagentID: id}, &res); err != nil {
		return "", fmt.Errorf("subagent.tail: %w", err)
	}
	return res.Text, nil
}

// StopSubagent interrupts a subagent (subagent.interrupt). A subagent that
// is already gone is not an error.
func (a *Agent) StopSubagent(ctx context.Context, id string) error {
	c, sid, err := a.current()
	if err != nil {
		return err
	}
	if err := c.Call(ctx, "subagent.interrupt", subagentParams{SessionID: sid, SubagentID: id}, nil); err != nil {
		if noLiveTurn(err) {
			return nil
		}
		return fmt.Errorf("subagent.interrupt: %w", err)
	}
	return nil
}

// SteerSubagent queues text for a live subagent (subagent.steer). queued is
// false when Hermes rejected it (the subagent no longer accepts steering).
func (a *Agent) SteerSubagent(ctx context.Context, id, text string) (queued bool, err error) {
	c, sid, err := a.current()
	if err != nil {
		return false, err
	}
	var res struct {
		Status string `json:"status"`
	}
	if err := c.Call(ctx, "subagent.steer", subagentSteerParams{SessionID: sid, SubagentID: id, Text: text}, &res); err != nil {
		return false, fmt.Errorf("subagent.steer: %w", err)
	}
	switch res.Status {
	case "queued":
		return true, nil
	case "rejected":
		return false, nil
	}
	return false, fmt.Errorf("subagent.steer: unexpected status %q", res.Status)
}

// Processes lists the Bot Chat's background processes (process.list),
// running and recently exited.
func (a *Agent) Processes(ctx context.Context) ([]Process, error) {
	c, sid, err := a.current()
	if err != nil {
		return nil, err
	}
	var res processListResult
	if err := c.Call(ctx, "process.list", sessionOnlyParams{SessionID: sid}, &res); err != nil {
		return nil, fmt.Errorf("process.list: %w", err)
	}
	out := make([]Process, 0, len(res.Processes))
	for _, r := range res.Processes {
		out = append(out, Process{
			ID: r.SessionID, Command: r.Command, Status: r.Status, ExitCode: r.ExitCode,
			StartedAt: epochTime(r.StartedEpoch), ExitedAt: epochTime(r.ExitedAt), OutputTail: r.OutputTail,
		})
	}
	return out, nil
}

// StopProcess kills a background process (process.kill). A process that
// has already exited or is unknown is not an error.
func (a *Agent) StopProcess(ctx context.Context, id string) error {
	c, sid, err := a.current()
	if err != nil {
		return err
	}
	var res struct {
		Status string `json:"status"`
		Error  string `json:"error"`
	}
	if err := c.Call(ctx, "process.kill", processKillParams{SessionID: sid, ProcessID: id}, &res); err != nil {
		if processGone(err) {
			return nil
		}
		return fmt.Errorf("process.kill: %w", err)
	}
	switch res.Status {
	case "killed", "already_exited", "not_found":
		return nil
	}
	return fmt.Errorf("process.kill: status %q: %s", res.Status, res.Error)
}

// StopTurn interrupts the Bot Chat's running turn of the given generation
// (session.interrupt). A turn that has already ended is not an error.
func (a *Agent) StopTurn(ctx context.Context, generation int64) error {
	c, sid, err := a.current()
	if err != nil {
		return err
	}
	if err := c.Call(ctx, "session.interrupt", sessionInterruptParams{SessionID: sid, ExecutionGeneration: generation}, nil); err != nil {
		if rpcReason(err) == "stale_generation" {
			return nil
		}
		return fmt.Errorf("session.interrupt: %w", err)
	}
	return nil
}

// noLiveTurn reports whether err says the session has no live turn (or
// subagent registry) for us: reason not_found / stale_generation, or the
// legacy path's bare 4001 "session not found".
func noLiveTurn(err error) bool {
	var rpcErr *RPCError
	if !errors.As(err, &rpcErr) {
		return false
	}
	switch rpcReason(err) {
	case "not_found", "stale_generation":
		return true
	case "":
		return rpcErr.Code == 4001
	}
	return false
}

// processGone reports whether a process.kill error says the session no
// longer owns the process: the authority path refuses with reason
// process_not_found (never a not_found status), the legacy path answers
// code 4044.
func processGone(err error) bool {
	var rpcErr *RPCError
	if !errors.As(err, &rpcErr) {
		return false
	}
	return rpcReason(err) == "process_not_found" || (rpcReason(err) == "" && rpcErr.Code == 4044)
}

// epochTime converts Unix seconds (with fraction) to UTC; 0 is the zero time.
func epochTime(f float64) time.Time {
	if f <= 0 {
		return time.Time{}
	}
	sec := int64(f)
	return time.Unix(sec, int64((f-float64(sec))*1e9)).UTC()
}
