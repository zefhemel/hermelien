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

// session is the Bot Chat as seen on one connection. On the session-authority
// /api/ws path the session_id used for every session-scoped call is the
// STORED id; there is no separate runtime id.
type session struct {
	c           *hermes.Conn
	id          string
	lastSeq     int64  // highest event seq seen (or resume's last_sequence)
	replayEpoch string // per-session replay epoch (from resume / events)
	running     bool   // session.resume reported a running turn
}

// connect attaches and dials, waits for gateway.ready, and announces the client.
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
	case f := <-c.Notifications():
		if eventOf(f).Type != "gateway.ready" {
			return nil, fmt.Errorf("first frame was %s/%s, want gateway.ready", f.Method, eventOf(f).Type)
		}
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	caps := map[string]any{
		"server_requests": false,
		"client":          map[string]any{"name": "hermelien-probe", "version": "0.0.1", "kind": "mobile"},
	}
	if p.m2 {
		caps = map[string]any{
			"server_requests": true,
			"client":          map[string]any{"name": "hermelien", "version": "0.0.1", "kind": "webapp"},
		}
	}
	if err := c.Call(ctx, "client.capabilities", caps, nil); err != nil {
		log.Printf("client.capabilities: %v (continuing)", err)
	}
	return c, nil
}

func (p *probe) call(ctx context.Context, c *hermes.Conn, method string, params any) (json.RawMessage, error) {
	var out json.RawMessage
	err := c.Call(ctx, method, params, &out)
	return out, err
}

func (p *probe) describe(ctx context.Context) error {
	c, err := p.connect(ctx)
	if err != nil {
		return err
	}
	defer c.Close()
	// runtime.describe is named in the plan; record whatever the gateway answers (error or result).
	for _, m := range []struct {
		method string
		params any
	}{
		{"runtime.describe", nil},
		{"gateway.capabilities", nil},
		{"profiles.list", nil},
		{"session.list", map[string]any{"limit": 20}},
		{"session.list", map[string]any{"title": botChatTitle, "include_hidden": true}},
	} {
		if _, err := p.call(ctx, c, m.method, m.params); err != nil {
			log.Printf("%s: %v", m.method, err)
		}
	}
	return nil
}

// ensureBotChat finds the session titled exactly "Bot Chat" (session.list
// {title, include_hidden}) and resumes it. When there is none it creates it the
// way Hermes Desktop does, except that session.title is not served on the
// authority path: session.create takes the title itself. source "gui" is the
// creation label that maps to the "desktop" platform hint (rich output).
func (p *probe) ensureBotChat(ctx context.Context, c *hermes.Conn) (*session, error) {
	id, err := findBotChat(ctx, c)
	if err != nil {
		return nil, err
	}
	if id == "" {
		var res struct {
			SessionID       string `json:"session_id"`
			StoredSessionID string `json:"stored_session_id"`
		}
		if err := c.Call(ctx, "session.create", map[string]any{
			"title": botChatTitle, "hidden": true, "follow_profile_config": true, "source": "gui",
		}, &res); err != nil {
			return nil, fmt.Errorf("session.create: %w", err)
		}
		id = res.StoredSessionID
		if id == "" {
			id = res.SessionID
		}
	}
	return resume(ctx, c, id)
}

func findBotChat(ctx context.Context, c *hermes.Conn) (string, error) {
	var list struct {
		Sessions []struct {
			ID         string `json:"id"`
			ResolvedID string `json:"resolved_id"`
			Title      string `json:"title"`
		} `json:"sessions"`
	}
	if err := c.Call(ctx, "session.list", map[string]any{"title": botChatTitle, "include_hidden": true}, &list); err != nil {
		return "", fmt.Errorf("session.list: %w", err)
	}
	for _, row := range list.Sessions {
		if row.Title != botChatTitle {
			continue
		}
		if row.ResolvedID != "" {
			return row.ResolvedID, nil // compression-lineage tip
		}
		return row.ID, nil
	}
	return "", nil
}

func resume(ctx context.Context, c *hermes.Conn, id string) (*session, error) {
	var res struct {
		SessionID    string `json:"session_id"`
		LastSequence int64  `json:"last_sequence"`
		ReplayEpoch  string `json:"replay_epoch"`
		Running      bool   `json:"running"`
	}
	if err := c.Call(ctx, "session.resume", map[string]any{"session_id": id, "omit_messages": true}, &res); err != nil {
		return nil, fmt.Errorf("session.resume: %w", err)
	}
	if res.SessionID != "" {
		id = res.SessionID
	}
	return &session{c: c, id: id, lastSeq: res.LastSequence, replayEpoch: res.ReplayEpoch, running: res.Running}, nil
}

// submitAndWait submits text and drains notifications until message.complete for the session.
func (p *probe) submitAndWait(ctx context.Context, s *session, text string) (string, error) {
	// submission_id is REQUIRED on the session-authority /api/ws path; it is the idempotency key.
	if _, err := p.call(ctx, s.c, "prompt.submit", map[string]any{"session_id": s.id, "text": text, "submission_id": newID()}); err != nil {
		return "", fmt.Errorf("prompt.submit: %w", err)
	}
	return p.waitComplete(ctx, s)
}

func (p *probe) waitComplete(ctx context.Context, s *session) (string, error) {
	for {
		select {
		case f, ok := <-s.c.Notifications():
			if !ok {
				return "", errors.New("connection closed before message.complete")
			}
			if eventOf(f).SessionID == s.id && eventOf(f).Seq > s.lastSeq {
				s.lastSeq = eventOf(f).Seq
			}
			if eventOf(f).Type == "message.complete" && eventOf(f).SessionID == s.id {
				var pl struct {
					Text any `json:"text"`
				}
				_ = json.Unmarshal(eventOf(f).Payload, &pl)
				return fmt.Sprint(pl.Text), nil
			}
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
}

func (p *probe) prompt(ctx context.Context, text string) error {
	c, err := p.connect(ctx)
	if err != nil {
		return err
	}
	defer c.Close()
	s, err := p.ensureBotChat(ctx, c)
	if err != nil {
		return err
	}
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
	drain(ctx, c, tail, nil)
	return nil
}

func (p *probe) history(ctx context.Context) error {
	c, err := p.connect(ctx)
	if err != nil {
		return err
	}
	defer c.Close()
	s, err := p.ensureBotChat(ctx, c)
	if err != nil {
		return err
	}
	if _, err := p.call(ctx, c, "session.history", map[string]any{"session_id": s.id}); err != nil {
		log.Printf("session.history: %v", err)
	}
	// session.transcript reads a stored conversation without attaching; it pages with
	// {limit, cursor, order: "oldest"|"latest"} and answers next_cursor.
	if _, err := p.call(ctx, c, "session.transcript", map[string]any{"session_id": s.id}); err != nil {
		log.Printf("session.transcript: %v", err)
	}
	var page struct {
		NextCursor string `json:"next_cursor"`
	}
	if err := c.Call(ctx, "session.transcript", map[string]any{"session_id": s.id, "order": "latest", "limit": 10}, &page); err != nil {
		log.Printf("session.transcript latest: %v", err)
	} else if page.NextCursor != "" {
		if _, err := p.call(ctx, c, "session.transcript", map[string]any{"session_id": s.id, "order": "latest", "limit": 10, "cursor": page.NextCursor}); err != nil {
			log.Printf("session.transcript latest page 2: %v", err)
		}
	}
	return nil
}

// dupe: submit a prompt, then re-submit the SAME submission_id on a fresh
// connection after it completed, to observe admission idempotency.
func (p *probe) dupe(ctx context.Context) error {
	id := newID()
	text := "Reply with exactly: once"
	for i := 0; i < 2; i++ {
		c, err := p.connect(ctx)
		if err != nil {
			return err
		}
		s, err := p.ensureBotChat(ctx, c)
		if err != nil {
			return err
		}
		var res struct {
			AdmissionID string `json:"admission_id"`
			Status      string `json:"status"`
		}
		err = c.Call(ctx, "prompt.submit", map[string]any{"session_id": s.id, "text": text, "submission_id": id}, &res)
		log.Printf("submit #%d: admission=%s status=%s err=%v", i+1, res.AdmissionID, res.Status, err)
		if i == 0 && err == nil {
			if _, err := p.waitComplete(ctx, s); err != nil {
				return err
			}
		}
		drain(ctx, c, 3*time.Second, nil)
		c.Close()
	}
	return nil
}

// since: resume the Bot Chat and replay its event ring from -last-seen (default 0; inspection only, no prompt).
func (p *probe) since(ctx context.Context) error {
	c, err := p.connect(ctx)
	if err != nil {
		return err
	}
	defer c.Close()
	s, err := p.ensureBotChat(ctx, c)
	if err != nil {
		return err
	}
	_, err = p.call(ctx, c, "session.events.since", map[string]any{"session_id": s.id, "last_seen": p.lastSeen, "replay_epoch": s.replayEpoch})
	drain(ctx, c, 1000*time.Millisecond, nil)
	return err
}

// replay: conn 1 resumes the Bot Chat and notes (replay_epoch, last_sequence),
// then disconnects; conn 2 prompts; conn 3 asks session.events.since from the
// noted watermark before resuming (the reconnect order Hermes expects).
func (p *probe) replay(ctx context.Context) error {
	c1, err := p.connect(ctx)
	if err != nil {
		return err
	}
	s1, err := p.ensureBotChat(ctx, c1)
	if err != nil {
		return err
	}
	drain(ctx, c1, 300*time.Millisecond, s1) // pick up any seq that arrived after resume
	lastSeen, epoch := s1.lastSeq, s1.replayEpoch
	c1.Close()

	c2, err := p.connect(ctx)
	if err != nil {
		return err
	}
	s2, err := p.ensureBotChat(ctx, c2)
	if err != nil {
		return err
	}
	if _, err := p.submitAndWait(ctx, s2, "Reply with exactly: replay"); err != nil {
		return err
	}
	drain(ctx, c2, 500*time.Millisecond, nil)
	c2.Close()

	c3, err := p.connect(ctx)
	if err != nil {
		return err
	}
	defer c3.Close()
	id, err := findBotChat(ctx, c3)
	if err != nil {
		return err
	}
	var res struct {
		Count            int   `json:"count"`
		LatestSeq        int64 `json:"latest_seq"`
		Truncated        bool  `json:"truncated"`
		SnapshotRequired bool  `json:"snapshot_required"`
	}
	if err := c3.Call(ctx, "session.events.since", map[string]any{"session_id": id, "last_seen": lastSeen, "replay_epoch": epoch}, &res); err != nil {
		return fmt.Errorf("session.events.since: %w", err)
	}
	log.Printf("events.since(%d): count=%d latest=%d truncated=%v snapshot_required=%v", lastSeen, res.Count, res.LatestSeq, res.Truncated, res.SnapshotRequired)
	if _, err := resume(ctx, c3, id); err != nil {
		return err
	}
	drain(ctx, c3, 500*time.Millisecond, nil)
	return nil
}

func newID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// drain consumes notifications for d, tracking the highest seq for s (if non-nil).
func drain(ctx context.Context, c *hermes.Conn, d time.Duration, s *session) {
	t := time.NewTimer(d)
	defer t.Stop()
	for {
		select {
		case f, ok := <-c.Notifications():
			if !ok {
				return
			}
			if s != nil && eventOf(f).SessionID == s.id && eventOf(f).Seq > s.lastSeq {
				s.lastSeq = eventOf(f).Seq
			}
		case <-t.C:
			return
		case <-ctx.Done():
			return
		}
	}
}
