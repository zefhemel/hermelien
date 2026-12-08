// Command hermes-probe attaches to the local Hermes gateway, runs a small
// script of JSON-RPC calls and records every raw frame in both directions.
//
// Recording format: one JSON object per line,
//
//	{"dir":"in"|"out","t_ms":<ms since start>,"conn":<n>,"frame":<raw frame>}
//
// "conn" numbers the WebSocket connection (1-based) for scripts that use
// more than one (replay). Tickets never appear in recordings: they travel in
// the WebSocket subprotocol header, not in frames.
//
// Usage:
//
//	go run ./cmd/hermes-probe -profile default -script chat -out internal/hermes/testdata/recordings/chat.jsonl
package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"sync"
	"time"

	"hermelien/internal/hermes"
)

const botChatTitle = "Bot Chat"

func main() {
	profile := flag.String("profile", "default", "Hermes profile to attach to")
	script := flag.String("script", "describe", "script: describe|chat|markdown|long|tools|history|replay|since|dupe|approval|approval-smart|clarify|clarify-batch|subagent|process|queue|queue-steer")
	lastSeen := flag.Int64("last-seen", 0, "since: replay the event ring after this seq")
	secondAnswer := flag.Bool("second-answer", true, "approval: answer the approval a second time to record already_resolved")
	out := flag.String("out", "", "recording output file (jsonl); empty = stdout")
	hermesBin := flag.String("hermes-bin", "hermes", "hermes CLI binary")
	timeout := flag.Duration("timeout", 5*time.Minute, "overall timeout")
	redactFile := flag.String("redact", "", "re-apply redaction to an existing recording in place, then exit")
	flag.Parse()

	if *redactFile != "" {
		if err := redactRecording(*redactFile); err != nil {
			log.Fatal(err)
		}
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()

	w := os.Stdout
	if *out != "" {
		f, err := os.Create(*out)
		if err != nil {
			log.Fatal(err)
		}
		defer f.Close()
		w = f
	}
	p := &probe{profile: *profile, hermesBin: *hermesBin, rec: &recorder{w: w, start: time.Now()}, secondAnswer: *secondAnswer, lastSeen: *lastSeen}

	var err error
	switch *script {
	case "describe":
		err = p.describe(ctx)
	case "chat":
		err = p.prompt(ctx, "Reply with exactly: pong")
	case "markdown":
		err = p.prompt(ctx, "Reply with a markdown table of 3 fruits and a short python code block")
	case "long":
		err = p.prompt(ctx, "Write about 1500 words about otters with headings")
	case "tools":
		// A turn that uses tools; the long tail catches the post-turn review.summary.
		p.tail = 90 * time.Second
		err = p.prompt(ctx, "Run the shell command `date` and also search the web for one recent news item about sea otters. Then answer in two sentences.")
	case "history":
		err = p.history(ctx)
	case "replay":
		err = p.replay(ctx)
	case "since":
		err = p.since(ctx)
	case "dupe":
		err = p.dupe(ctx)
	case "approval":
		err = p.approval(ctx, true)
	case "approval-smart":
		err = p.approval(ctx, false)
	case "clarify":
		err = p.clarify(ctx, false)
	case "clarify-batch":
		err = p.clarify(ctx, true)
	case "subagent":
		err = p.subagent(ctx)
	case "process":
		err = p.process(ctx)
	case "queue":
		err = p.queue(ctx)
	case "queue-steer":
		err = p.queueSteer(ctx)
	default:
		err = fmt.Errorf("unknown script %q", *script)
	}
	if err != nil {
		log.Fatalf("probe %s: %v", *script, err)
	}
	log.Printf("probe %s: ok", *script)
}

type recorder struct {
	mu    sync.Mutex
	w     *os.File
	start time.Time
}

func (r *recorder) forConn(n int) hermes.Recorder {
	return func(dir string, raw json.RawMessage) {
		r.mu.Lock()
		defer r.mu.Unlock()
		line, _ := json.Marshal(struct {
			Dir   string          `json:"dir"`
			TMs   int64           `json:"t_ms"`
			Conn  int             `json:"conn"`
			Frame json.RawMessage `json:"frame"`
		}{dir, time.Since(r.start).Milliseconds(), n, redact(raw)})
		r.w.Write(append(line, '\n'))
	}
}

// Redaction keeps recordings faithful in shape but out of the owner's private
// data: system prompts, encrypted reasoning and tool-row bodies are replaced, and transcript
// arrays are cut to their last maxRecordedMessages entries.
const maxRecordedMessages = 12

func redact(raw json.RawMessage) json.RawMessage {
	var v any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&v); err != nil {
		s, _ := json.Marshal(string(raw)) // not JSON: keep the line valid
		return s
	}
	out, err := json.Marshal(redactValue(v))
	if err != nil {
		return raw
	}
	return out
}

// redactRecording rewrites a recording file with redaction re-applied to every frame.
func redactRecording(path string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var out bytes.Buffer
	for _, line := range bytes.Split(data, []byte("\n")) {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		var rec map[string]json.RawMessage
		if err := json.Unmarshal(line, &rec); err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		rec["frame"] = redact(rec["frame"])
		b, err := json.Marshal(struct {
			Dir   json.RawMessage `json:"dir"`
			TMs   json.RawMessage `json:"t_ms"`
			Conn  json.RawMessage `json:"conn,omitempty"`
			Frame json.RawMessage `json:"frame"`
		}{rec["dir"], rec["t_ms"], rec["conn"], rec["frame"]})
		if err != nil {
			return err
		}
		out.Write(append(b, '\n'))
	}
	return os.WriteFile(path, out.Bytes(), 0o644)
}

func redactValue(v any) any {
	switch t := v.(type) {
	case map[string]any:
		if t["role"] == "tool" {
			// Tool rows carry raw commands, file contents and paths from the owner's machine.
			for _, k := range []string{"content", "args", "context"} {
				if _, ok := t[k]; ok {
					t[k] = "[redacted by hermes-probe]"
				}
			}
		}
		for k, val := range t {
			switch k {
			case "system_prompt", "encrypted_content", "codex_reasoning_items", "reasoning_details", "credential_hint":
				t[k] = "[redacted by hermes-probe]"
				continue
			case "messages", "rows":
				if arr, ok := val.([]any); ok && len(arr) > maxRecordedMessages {
					t["_probe_truncated_"+k] = len(arr) - maxRecordedMessages
					val = arr[len(arr)-maxRecordedMessages:]
				}
			}
			t[k] = redactValue(val)
		}
		return t
	case []any:
		for i := range t {
			t[i] = redactValue(t[i])
		}
		return t
	}
	return v
}

type probe struct {
	profile   string
	hermesBin string
	rec       *recorder
	nconn     int
	tail      time.Duration // how long to keep recording after the reply (0: 1.5s)
	// M2 scripts announce themselves like Hermelien does and accept server requests.
	m2           bool
	secondAnswer bool
	lastSeen     int64 // since: watermark
	// unrecorded: connect dials without recording (side connections for
	// probe-only calls that a replaying adapter would never make).
	unrecorded bool
}

// session is the Bot Chat as seen on one connection, opened with the
// Agent's own handshake (hermes.OpenSession). On the session-authority
// /api/ws path the session_id used for every session-scoped call is the
// STORED id; there is no separate runtime id.
type session struct {
	*hermes.Session
	lastSeq int64 // highest event seq seen (or resume's last_sequence)
	running bool  // the last resume reported a running turn
}

// client is how the probe announces itself: like Hermelien for the M2
// scripts, as a plain probe otherwise.
func (p *probe) client() hermes.ClientInfo {
	if p.m2 {
		return hermes.ClientInfo{Name: "hermelien", Version: "0.0.1", Kind: "webapp", ServerRequests: true}
	}
	return hermes.ClientInfo{Name: "hermelien-probe", Version: "0.0.1", Kind: "mobile"}
}

// connect attaches and dials, and waits for gateway.ready.
func (p *probe) connect(ctx context.Context) (*hermes.Conn, error) {
	ar, err := hermes.Attach(ctx, p.hermesBin, p.profile, hermes.AttachRecover)
	if err != nil {
		return nil, err
	}
	var opts []hermes.DialOption
	if !p.unrecorded {
		p.nconn++
		opts = append(opts, hermes.WithRecorder(p.rec.forConn(p.nconn)))
	}
	c, err := hermes.Dial(ctx, ar, opts...)
	if err != nil {
		return nil, err
	}
	select {
	case f := <-c.Inbound():
		if eventOf(f).Type != "gateway.ready" {
			c.Close()
			return nil, fmt.Errorf("first frame was %s/%s, want gateway.ready", f.Method, eventOf(f).Type)
		}
	case <-ctx.Done():
		c.Close()
		return nil, ctx.Err()
	}
	return c, nil
}

// open connects and opens the Bot Chat the way the Agent does (it is
// created when there is none). opts run between finding and resuming it.
func (p *probe) open(ctx context.Context, opts ...hermes.SessionOption) (*session, error) {
	c, err := p.connect(ctx)
	if err != nil {
		return nil, err
	}
	s, snap, err := hermes.OpenSession(ctx, c, p.client(), opts...)
	if err != nil {
		c.Close()
		return nil, err
	}
	if s.CapabilitiesRefused != nil {
		log.Printf("%v (continuing)", s.CapabilitiesRefused)
	}
	return &session{Session: s, lastSeq: s.LastSeq, running: snap.Running}, nil
}

func (s *session) close() { s.Conn().Close() }

// call makes a probe-only call (one the library does not make) and returns
// its raw result.
func (p *probe) call(ctx context.Context, c *hermes.Conn, method string, params any) (json.RawMessage, error) {
	var out json.RawMessage
	err := c.Call(ctx, method, params, &out)
	return out, err
}

// Params of probe-only calls.
type (
	sessionParams struct {
		SessionID string `json:"session_id"`
	}
	transcriptParams struct {
		SessionID string `json:"session_id"`
		Order     string `json:"order"`
		Limit     int    `json:"limit"`
	}
	sessionListParams struct {
		Limit         int    `json:"limit,omitempty"`
		Title         string `json:"title,omitempty"`
		IncludeHidden bool   `json:"include_hidden,omitempty"`
	}
)

func (p *probe) describe(ctx context.Context) error {
	c, err := p.connect(ctx)
	if err != nil {
		return err
	}
	defer c.Close()
	if err := hermes.Announce(ctx, c, p.client()); err != nil {
		log.Printf("%v (continuing)", err)
	}
	// runtime.describe is named in the plan; record whatever the gateway answers (error or result).
	for _, m := range []struct {
		method string
		params any
	}{
		{"runtime.describe", nil},
		{"gateway.capabilities", nil},
		{"profiles.list", nil},
		{"session.list", sessionListParams{Limit: 20}},
		{"session.list", sessionListParams{Title: botChatTitle, IncludeHidden: true}},
	} {
		if _, err := p.call(ctx, c, m.method, m.params); err != nil {
			log.Printf("%s: %v", m.method, err)
		}
	}
	return nil
}

// see takes f into account when it is an event of s's session: it tracks
// the highest seq and returns the decoded event.
func (s *session) see(f hermes.Frame) (hermes.Event, bool) {
	fe := eventOf(f)
	if fe.SessionID != s.ID {
		return hermes.Event{}, false
	}
	if fe.Seq > s.lastSeq {
		s.lastSeq = fe.Seq
	}
	return hermes.DecodeEvent(f.Params), true
}

// completeOf reports whether f (decoded as e) is a message.complete, even
// one whose payload does not decode, and its text.
func completeOf(f hermes.Frame, e hermes.Event) (string, bool) {
	if eventOf(f).Type != "message.complete" {
		return "", false
	}
	c, _ := e.Body.(hermes.MessageComplete)
	return c.Text, true
}

// submitAndWait submits text and drains notifications until message.complete for the session.
func (p *probe) submitAndWait(ctx context.Context, s *session, text string) (string, error) {
	// submission_id is REQUIRED on the session-authority /api/ws path; it is the idempotency key.
	if _, err := s.Submit(ctx, hermes.Submission{Text: text, SubmissionID: newID()}); err != nil {
		return "", err
	}
	return s.waitComplete(ctx)
}

// waitComplete reads until the session's next message.complete and returns
// its text. Server requests are logged, never answered.
func (s *session) waitComplete(ctx context.Context) (string, error) {
	for {
		select {
		case f, ok := <-s.Conn().Inbound():
			if !ok {
				return "", errors.New("connection closed before message.complete")
			}
			if f.IsRequest() {
				logRequest(f)
				continue
			}
			if e, ok := s.see(f); ok {
				if text, ok := completeOf(f, e); ok {
					return text, nil
				}
			}
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
}

func (p *probe) prompt(ctx context.Context, text string) error {
	s, err := p.open(ctx)
	if err != nil {
		return err
	}
	defer s.close()
	reply, err := p.submitAndWait(ctx, s, text)
	if err != nil {
		return err
	}
	log.Printf("reply (%d chars): %.120q", len(reply), reply)
	// Let trailing notifications (session.info, usage, title) land in the recording.
	tail := 1500 * time.Millisecond
	if p.tail > 0 {
		tail = p.tail
	}
	s.drain(ctx, tail)
	return nil
}

func (p *probe) history(ctx context.Context) error {
	s, err := p.open(ctx)
	if err != nil {
		return err
	}
	defer s.close()
	if _, err := p.call(ctx, s.Conn(), "session.history", sessionParams{SessionID: s.ID}); err != nil {
		log.Printf("session.history: %v", err)
	}
	// session.transcript reads a stored conversation without attaching; it pages with
	// {limit, cursor, order: "oldest"|"latest"} and answers next_cursor.
	if _, err := s.Transcript(ctx, hermes.TranscriptQuery{}); err != nil {
		log.Printf("%v", err)
	}
	page, err := s.Transcript(ctx, hermes.TranscriptQuery{Order: "latest", Limit: 10})
	if err != nil {
		log.Printf("latest: %v", err)
	} else if page.Next != "" {
		if _, err := s.Transcript(ctx, hermes.TranscriptQuery{Order: "latest", Limit: 10, Cursor: page.Next}); err != nil {
			log.Printf("latest page 2: %v", err)
		}
	}
	return nil
}

// dupe: submit a prompt, then re-submit the SAME submission_id on a fresh
// connection after it completed, to observe admission idempotency.
func (p *probe) dupe(ctx context.Context) error {
	sub := hermes.Submission{Text: "Reply with exactly: once", SubmissionID: newID()}
	for i := 0; i < 2; i++ {
		s, err := p.open(ctx)
		if err != nil {
			return err
		}
		res, err := s.Submit(ctx, sub)
		log.Printf("submit #%d: admission=%s status=%s err=%v", i+1, res.AdmissionID, res.Status, err)
		if i == 0 && err == nil {
			if _, err := s.waitComplete(ctx); err != nil {
				s.close()
				return err
			}
		}
		s.drain(ctx, 3*time.Second)
		s.close()
	}
	return nil
}

// since: resume the Bot Chat and replay its event ring from -last-seen (default 0; inspection only, no prompt).
func (p *probe) since(ctx context.Context) error {
	s, err := p.open(ctx)
	if err != nil {
		return err
	}
	defer s.close()
	_, err = s.EventsSince(ctx, s.Epoch, p.lastSeen)
	s.drain(ctx, 1000*time.Millisecond)
	return err
}

// replay: conn 1 resumes the Bot Chat and notes (replay_epoch, last_sequence),
// then disconnects; conn 2 prompts; conn 3 asks session.events.since from the
// noted watermark before resuming (the reconnect order the Agent uses).
func (p *probe) replay(ctx context.Context) error {
	s1, err := p.open(ctx)
	if err != nil {
		return err
	}
	s1.drain(ctx, 300*time.Millisecond) // pick up any seq that arrived after resume
	lastSeen, epoch := s1.lastSeq, s1.Epoch
	s1.close()

	s2, err := p.open(ctx)
	if err != nil {
		return err
	}
	if _, err := p.submitAndWait(ctx, s2, "Reply with exactly: replay"); err != nil {
		s2.close()
		return err
	}
	s2.drain(ctx, 500*time.Millisecond)
	s2.close()

	s3, err := p.open(ctx, hermes.BeforeResume(func(ctx context.Context, s *hermes.Session) error {
		page, err := s.EventsSince(ctx, epoch, lastSeen)
		if err != nil {
			return err
		}
		log.Printf("events.since(%d): count=%d latest=%d truncated=%v snapshot_required=%v",
			lastSeen, len(page.Events()), page.Latest, page.Truncated, page.SnapshotRequired)
		return nil
	}))
	if err != nil {
		return err
	}
	defer s3.close()
	s3.drain(ctx, 500*time.Millisecond)
	return nil
}

func newID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// logRequest notes a server→client request the probe does not answer.
func logRequest(f hermes.Frame) {
	log.Printf("server request %s %s: not answered", f.Method, f.ID)
}

// drain consumes notifications for d, tracking the session's highest seq.
// Server requests are logged, never answered.
func (s *session) drain(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	for {
		select {
		case f, ok := <-s.Conn().Inbound():
			if !ok {
				return
			}
			if f.IsRequest() {
				logRequest(f)
				continue
			}
			s.see(f)
		case <-t.C:
			return
		case <-ctx.Done():
			return
		}
	}
}
