// Package hermes is the only package that knows the Hermes gateway protocol
// (hermes-gateway-v1 JSON-RPC over WebSocket). See docs/hermes-protocol-notes.md.
package hermes

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
)

// AttachMode selects how `hermes gateway attach` behaves when no gateway is ready.
type AttachMode int

const (
	// AttachDiscover only discovers a running gateway (no flag).
	AttachDiscover AttachMode = iota
	// AttachStart starts the gateway when none serves the profile (--start).
	AttachStart
	// AttachRecover discovers first, and starts or replaces a stale gateway only when not ready (--recover).
	AttachRecover
)

// AttachResult is the parsed output of `hermes -p <profile> gateway attach --json`.
// The ticket is a credential: it is only carried inside Protocols (as the
// hermes-gateway-ticket.<ticket> subprotocol) and never logged.
type AttachResult struct {
	URL           string
	Protocol      string
	Protocols     []string
	ProfileID     string
	InstanceID    string
	CodeSHA       string
	ClientCodeSHA string
}

type attachJSON struct {
	URL       string   `json:"url"`
	Protocol  string   `json:"protocol"`
	Protocols []string `json:"protocols"`
	Endpoint  *struct {
		ProfileID  string `json:"profile_id"`
		InstanceID string `json:"instance_id"`
		CodeSHA    string `json:"code_sha"`
	} `json:"endpoint"`
	ClientCodeSHA string  `json:"client_code_sha"`
	State         string  `json:"state"`
	ReasonCode    *string `json:"reason_code"`
}

// AttachError is returned when attach fails; ReasonCode carries the gateway's
// machine-readable reason (e.g. from a non-zero exit), when present.
type AttachError struct {
	ReasonCode string
	ExitCode   int
	Err        error
}

func (e *AttachError) Error() string {
	msg := "hermes gateway attach failed"
	if e.ReasonCode != "" {
		msg += ": " + e.ReasonCode
	}
	if e.ExitCode != 0 {
		msg += fmt.Sprintf(" (exit %d)", e.ExitCode)
	}
	if e.Err != nil {
		msg += ": " + e.Err.Error()
	}
	return msg
}

func (e *AttachError) Unwrap() error { return e.Err }

func decodeAttach(stdout []byte) (attachJSON, error) {
	var a attachJSON
	// The CLI prints one JSON object; tolerate surrounding whitespace / trailing lines.
	dec := json.NewDecoder(bytes.NewReader(bytes.TrimSpace(stdout)))
	if err := dec.Decode(&a); err != nil {
		return a, fmt.Errorf("parse attach output: %w", err)
	}
	return a, nil
}

// ParseAttach parses the JSON line printed by `hermes gateway attach --json`.
func ParseAttach(stdout []byte) (AttachResult, error) {
	a, err := decodeAttach(stdout)
	if err != nil {
		return AttachResult{}, err
	}
	if a.URL == "" {
		reason := ""
		if a.ReasonCode != nil {
			reason = *a.ReasonCode
		}
		return AttachResult{}, &AttachError{ReasonCode: reason, Err: errors.New("no url in attach result")}
	}
	r := AttachResult{
		URL:           a.URL,
		Protocol:      a.Protocol,
		Protocols:     a.Protocols,
		ClientCodeSHA: a.ClientCodeSHA,
	}
	if a.Endpoint != nil {
		r.ProfileID = a.Endpoint.ProfileID
		r.InstanceID = a.Endpoint.InstanceID
		r.CodeSHA = a.Endpoint.CodeSHA
	}
	return r, nil
}

// Attach runs `hermes -p <profile> gateway attach --json [--start|--recover]`.
// A non-zero exit returns an *AttachError carrying stdout's reason_code.
func Attach(ctx context.Context, hermesBin, profile string, mode AttachMode) (AttachResult, error) {
	if hermesBin == "" {
		hermesBin = "hermes"
	}
	args := []string{"-p", profile, "gateway", "attach", "--json"}
	switch mode {
	case AttachStart:
		args = append(args, "--start")
	case AttachRecover:
		args = append(args, "--recover")
	}
	cmd := exec.CommandContext(ctx, hermesBin, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	runErr := cmd.Run()
	if runErr != nil {
		ae := &AttachError{Err: runErr}
		var ee *exec.ExitError
		if errors.As(runErr, &ee) {
			ae.ExitCode = ee.ExitCode()
		}
		if a, err := decodeAttach(stdout.Bytes()); err == nil && a.ReasonCode != nil {
			ae.ReasonCode = *a.ReasonCode
		}
		return AttachResult{}, ae
	}
	return ParseAttach(stdout.Bytes())
}
