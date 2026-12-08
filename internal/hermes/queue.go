package hermes

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
)

// PendingAdmission is one row of Hermes's prompt queue (a session.info or
// session.resume "pending" entry). The list is in run order and includes the
// running turn's own admission (Status "started").
type PendingAdmission struct {
	AdmissionID string `json:"admission_id"`
	// InputID is the submission_id the message was sent with.
	InputID string `json:"input_id"`
	Text    string `json:"text"`
	// Status is "queued" or "started".
	Status string `json:"status"`
	// Steering marks a queued message handed to the running turn.
	Steering bool `json:"steering"`
	// Controls lists what the row accepts, e.g. "steer".
	Controls   []string `json:"controls"`
	Automation bool     `json:"automation"`
	// DisplayKind marks a row that is not a typed prompt (e.g.
	// "process_complete"); "" for one.
	DisplayKind string `json:"display_kind"`
}

// QueueResult is the outcome of cancelling or steering a waiting message.
type QueueResult string

const (
	// QueueDone: Hermes did it.
	QueueDone QueueResult = "done"
	// QueueStarted: the message already started running (admission_started).
	QueueStarted QueueResult = "started"
	// QueueGone: Hermes does not know the message (not_found).
	QueueGone QueueResult = "gone"
	// QueueUnavailable: Hermes cannot do it now (steer_unavailable,
	// session_idle, unsupported_control), or the connection dropped before a
	// steer was acknowledged.
	QueueUnavailable QueueResult = "unavailable"
)

// CancelQueued removes a waiting message. It is idempotent, so like Submit it
// retries on a new connection when the current one drops.
func (a *Agent) CancelQueued(ctx context.Context, admissionID string) (QueueResult, error) {
	var prev *Conn
	for {
		c, sid, err := a.conn(ctx, prev)
		if err != nil {
			return "", fmt.Errorf("hermes cancel: %w", err)
		}
		err = c.Call(ctx, "prompt.cancel", queueControlParams{SessionID: sid, AdmissionID: admissionID}, nil)
		if errors.Is(err, ErrClosed) && ctx.Err() == nil {
			prev = c
			continue
		}
		return queueOutcome("prompt.cancel", err)
	}
}

// SteerQueued hands a waiting message to the running turn. It is sent once: a
// steer whose answer was lost with the connection may or may not have landed,
// so it reports QueueUnavailable rather than risk a second send.
func (a *Agent) SteerQueued(ctx context.Context, admissionID string) (QueueResult, error) {
	c, sid, err := a.conn(ctx, nil)
	if err != nil {
		return "", fmt.Errorf("hermes steer: %w", err)
	}
	err = c.Call(ctx, "prompt.steer_queued", queueControlParams{SessionID: sid, AdmissionID: admissionID}, nil)
	if errors.Is(err, ErrClosed) {
		return QueueUnavailable, nil
	}
	return queueOutcome("prompt.steer_queued", err)
}

// queueOutcome maps a call's error to a QueueResult. Hermes refuses with a
// JSON-RPC error whose data.reason names the refusal.
func queueOutcome(method string, err error) (QueueResult, error) {
	if err == nil {
		return QueueDone, nil
	}
	var rpc *RPCError
	if errors.As(err, &rpc) {
		var d struct {
			Reason string `json:"reason"`
		}
		_ = json.Unmarshal(rpc.Data, &d)
		switch d.Reason {
		case "admission_started":
			return QueueStarted, nil
		case "not_found":
			return QueueGone, nil
		case "steer_unavailable", "session_idle", "unsupported_control":
			return QueueUnavailable, nil
		}
	}
	return "", fmt.Errorf("%s: %w", method, err)
}
