package protocol

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"
)

// Limits of client frames.
const (
	MaxClientIDLen = 128      // bytes of a clientId
	MaxSendBytes   = 64 << 10 // bytes of a sent message (web: MAX_SEND_BYTES)
	MaxSteerBytes  = 8 << 10  // bytes of a task steer's text
)

// ClientFrame is a client → server frame. Validate reports what makes it
// malformed (nil if nothing does); DecodeClientFrame calls it, so a frame
// the server handles has passed it.
type ClientFrame interface {
	Validate() error
}

// Every client frame DecodeClientFrame returns is a ClientFrame.
var (
	_ ClientFrame = HelloFrame{}
	_ ClientFrame = SendFrame{}
	_ ClientFrame = AnswerFrame{}
	_ ClientFrame = TaskActionFrame{}
	_ ClientFrame = QueueActionFrame{}
	_ ClientFrame = PingFrame{}
	_ ClientFrame = VisibilityFrame{}
	_ ClientFrame = ViewFrame{}
)

// InvalidFrameError is the error of a client frame that decoded but broke
// its rules. Frame is the decoded frame, so its sender can be answered.
type InvalidFrameError struct {
	Frame ClientFrame
	Err   error
}

func (e *InvalidFrameError) Error() string {
	return fmt.Sprintf("protocol: invalid %T: %v", e.Frame, e.Err)
}

func (e *InvalidFrameError) Unwrap() error { return e.Err }

func checkClientID(id string) error {
	if id == "" || len(id) > MaxClientIDLen {
		return errors.New("clientId missing or too long")
	}
	return nil
}

// checkText reports text that is blank, longer than max bytes or not UTF-8.
func checkText(text string, max int) error {
	if strings.TrimSpace(text) == "" || len(text) > max || !utf8.ValidString(text) {
		return errors.New("text blank, too long or not UTF-8")
	}
	return nil
}

// Validate: a hello has nothing beyond its fields' types to check.
func (f HelloFrame) Validate() error { return nil }

// Validate: a ping has no fields.
func (f PingFrame) Validate() error { return nil }

// Validate: a visibility frame's one field is a bool.
func (f VisibilityFrame) Validate() error { return nil }

// Validate: a view names its agent (an unknown one is the server's to refuse).
func (f ViewFrame) Validate() error {
	if f.AgentID == "" {
		return errors.New("agentId missing")
	}
	return nil
}

// Validate checks the clientId and that the text is not blank, at most
// MaxSendBytes and UTF-8. (An unknown agentId is the server's to refuse.)
func (f SendFrame) Validate() error {
	if err := checkClientID(f.ClientID); err != nil {
		return err
	}
	return checkText(f.Text, MaxSendBytes)
}

// Validate checks the clientId, the promptId, and that the frame carries
// exactly one of Choice (one of the ApprovalChoice constants) and Answers.
func (f AnswerFrame) Validate() error {
	if err := checkClientID(f.ClientID); err != nil {
		return err
	}
	switch {
	case f.PromptID == "":
		return errors.New("promptId missing")
	case (f.Choice != "") == (len(f.Answers) > 0):
		return errors.New("want exactly one of choice and answers")
	case f.Choice != "" && !slices.Contains([]ApprovalChoice{ChoiceOnce, ChoiceAlways, ChoiceDeny}, f.Choice):
		return fmt.Errorf("unknown choice %q", f.Choice)
	}
	return nil
}

// Validate checks the clientId, the taskId and the action; a steer needs
// text (not blank, at most MaxSteerBytes once trimmed, UTF-8).
func (f TaskActionFrame) Validate() error {
	if err := checkClientID(f.ClientID); err != nil {
		return err
	}
	if f.TaskID == "" {
		return errors.New("taskId missing")
	}
	switch f.Action {
	case TaskActionStop:
		return nil
	case TaskActionSteer:
		return checkText(strings.TrimSpace(f.Text), MaxSteerBytes) // the text steered with
	}
	return fmt.Errorf("unknown task action %q", f.Action)
}

// Validate checks the clientId, the messageId and the action.
func (f QueueActionFrame) Validate() error {
	if err := checkClientID(f.ClientID); err != nil {
		return err
	}
	if f.MessageID == "" {
		return errors.New("messageId missing")
	}
	if f.Action != QueueActionSteer && f.Action != QueueActionCancel {
		return fmt.Errorf("unknown queue action %q", f.Action)
	}
	return nil
}
