package hermes

import (
	"context"
	"errors"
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

// CancelQueued removes a waiting message of chat ("" is the Bot Chat;
// another chat must be open). It is idempotent, so like Submit it
// retries on a new connection when the current one drops.
func (a *Agent) CancelQueued(ctx context.Context, chat, admissionID string) (QueueResult, error) {
	_, err := sessionCall[noResult](ctx, a, chat, retryNewConn, "prompt.cancel", queueControl(admissionID))
	return queueOutcome(err)
}

// SteerQueued hands a waiting message of chat to its running turn. It is
// sent once: a
// steer whose answer was lost with the connection may or may not have landed,
// so it reports QueueUnavailable rather than risk a second send.
func (a *Agent) SteerQueued(ctx context.Context, chat, admissionID string) (QueueResult, error) {
	_, err := sessionCall[noResult](ctx, a, chat, waitConn, "prompt.steer_queued", queueControl(admissionID))
	if errors.Is(err, ErrClosed) {
		return QueueUnavailable, nil
	}
	return queueOutcome(err)
}

func queueControl(admissionID string) func(sid string) queueControlParams {
	return func(sid string) queueControlParams {
		return queueControlParams{SessionID: sid, AdmissionID: admissionID}
	}
}

// queueOutcome maps a call's error to a QueueResult. Hermes refuses with a
// JSON-RPC error whose data.reason names the refusal.
func queueOutcome(err error) (QueueResult, error) {
	rpc := asRPCError(err)
	switch {
	case err == nil:
		return QueueDone, nil
	case rpc.HasReason("admission_started"):
		return QueueStarted, nil
	case rpc.HasReason("not_found"):
		return QueueGone, nil
	case rpc.HasReason("steer_unavailable", "session_idle", "unsupported_control"):
		return QueueUnavailable, nil
	}
	return "", err
}
