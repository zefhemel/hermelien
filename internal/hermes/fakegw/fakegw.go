// Package fakegw is a fake hermes-gateway-v1 server that replays recordings
// made by cmd/hermes-probe (internal/hermes/testdata/recordings/*.jsonl).
// It backs the adapter tests and `hermelien --hermes=fake:…`.
//
// Replay model:
//
//   - Every (recording, conn) pair in the loaded recordings is one connection
//     script, used in order: the first WebSocket connection replays the first
//     recording's conn 1, the next one its conn 2, then the next recording's
//     conn 1, and so on. Once all are used, new connections get only the
//     first script's greeting (gateway.ready) and the fallback answers below.
//   - On connect, the script's frames recorded before the client's first
//     request (gateway.ready) are sent.
//   - When a request's method matches the script's next recorded request,
//     the server answers with the recorded response (its id rewritten to the
//     caller's) and the frames recorded after it, in order, up to the next
//     recorded request. Notifications are passed through verbatim.
//   - Server→client requests (frames with an id and a method, such as a batch
//     "clarify" or "sudo") are replayed like notifications. The client's
//     answer to one (a response frame {id, result|error}) gets no reply; when
//     its id matches the script's next recorded answer, the frames recorded
//     after that answer are sent, up to the next recorded request or answer.
//     So a recorded turn that waited for an answer waits for it on replay.
//     Answers are listed by Responses.
//   - A prompt.submit whose submission_id differs from the recorded one maps
//     the recorded id to the caller's in every frame sent after it (the
//     pending input's input_id), so the replayed turn belongs to the
//     caller's prompt, as with the real gateway.
//   - Otherwise (out of order, or past the script's end) the script does not
//     advance: gateway.ping answers {"ok":true}; any other method that has a
//     recorded response anywhere in the loaded recordings gets the first such
//     response (no notifications), preferring one recorded for a request
//     with the same params scope, query, session_id and cursor (see
//     fallbackKey); anything else gets a JSON-RPC error.
//
// Like the real gateway, every attach ticket is single-use: call AttachResult
// once per connection.
package fakegw

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"

	"hermelien/internal/hermes"
	"hermelien/internal/jsonrpc"
)

const (
	protocol     = "hermes-gateway-v1"
	ticketPrefix = "hermes-gateway-ticket."
)

// Server is a running fake gateway.
type Server struct {
	// Speed scales recorded t_ms gaps between replayed frames: 0 (default)
	// sends everything immediately, 1 replays in real time, 0.1 ten times
	// faster. Set it before calling AttachResult; each connection uses the
	// value read by the AttachResult call that minted its ticket.
	Speed float64

	hs       *httptest.Server
	scripts  []script
	greeting []recLine
	fallback map[string]json.RawMessage // fallbackKey or method → first recorded result/error frame

	mu       sync.Mutex
	next     int // next unused script
	tickets  map[string]float64
	instance int
	conns    map[*websocket.Conn]context.CancelFunc
	requests []hermes.Frame
	answers  []hermes.Frame
	closed   bool
	handlers sync.WaitGroup
}

type recLine struct {
	Dir   string          `json:"dir"`
	TMs   int64           `json:"t_ms"`
	Conn  int             `json:"conn"`
	Frame json.RawMessage `json:"frame"`
}

// step is one recorded client frame (a request, or the answer to a server
// request) and the inbound frames that followed it.
type step struct {
	method     string // "" for an answer to a server request
	id         string // recorded request id (normalized)
	submission string // recorded params.submission_id (prompt.submit)
	t          int64
	after      []recLine
}

// script is one recorded connection.
type script struct {
	lead  []recLine // inbound frames before the first request
	steps []step
}

// New starts a fake gateway replaying the given recordings. It panics if a
// recording cannot be loaded; use Open to get an error instead.
func New(recordings ...string) *Server {
	s, err := Open(recordings...)
	if err != nil {
		panic(err)
	}
	return s
}

// Open is New with an error instead of a panic.
func Open(recordings ...string) (*Server, error) {
	s := &Server{
		fallback: map[string]json.RawMessage{},
		tickets:  map[string]float64{},
		conns:    map[*websocket.Conn]context.CancelFunc{},
		instance: 1,
	}
	for _, path := range recordings {
		if err := s.load(path); err != nil {
			return nil, err
		}
	}
	if len(s.scripts) == 0 {
		return nil, fmt.Errorf("fakegw: no recordings given")
	}
	s.greeting = s.scripts[0].lead
	mux := http.NewServeMux()
	mux.HandleFunc("/api/ws", s.serveWS)
	s.hs = httptest.NewServer(mux)
	return s, nil
}

func (s *Server) load(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("fakegw: %w", err)
	}
	defer f.Close()
	byConn := map[int]*script{}
	var order []int
	// Outstanding requests per conn: recorded id → method and fallbackKey,
	// to find responses for the fallback table.
	pendingMethod := map[int]map[string][2]string{}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 1<<20), 64<<20)
	for n := 1; sc.Scan(); n++ {
		var l recLine
		if err := json.Unmarshal(sc.Bytes(), &l); err != nil {
			return fmt.Errorf("fakegw: %s:%d: %w", path, n, err)
		}
		if l.Conn == 0 {
			l.Conn = 1
		}
		var fr jsonrpc.Envelope
		if err := json.Unmarshal(l.Frame, &fr); err != nil {
			return fmt.Errorf("fakegw: %s:%d: frame: %w", path, n, err)
		}
		cur := byConn[l.Conn]
		if cur == nil {
			cur = &script{}
			byConn[l.Conn] = cur
			order = append(order, l.Conn)
			pendingMethod[l.Conn] = map[string][2]string{}
		}
		switch l.Dir {
		case "out":
			id := jsonrpc.IDKey(fr.ID)
			cur.steps = append(cur.steps, step{method: fr.Method, id: id, t: l.TMs, submission: submissionID(fr.Params)})
			if fr.Method != "" {
				pendingMethod[l.Conn][id] = [2]string{fr.Method, fallbackKey(fr.Method, fr.Params)}
			}
		case "in":
			if fr.Method == "" && len(fr.ID) > 0 {
				id := jsonrpc.IDKey(fr.ID)
				if keys, ok := pendingMethod[l.Conn][id]; ok {
					for _, k := range keys {
						if _, seen := s.fallback[k]; !seen {
							s.fallback[k] = l.Frame
						}
					}
					delete(pendingMethod[l.Conn], id)
				}
			}
			if len(cur.steps) == 0 {
				cur.lead = append(cur.lead, l)
			} else {
				last := &cur.steps[len(cur.steps)-1]
				last.after = append(last.after, l)
			}
		default:
			return fmt.Errorf("fakegw: %s:%d: bad dir %q", path, n, l.Dir)
		}
	}
	if err := sc.Err(); err != nil {
		return fmt.Errorf("fakegw: %s: %w", path, err)
	}
	for _, c := range order {
		s.scripts = append(s.scripts, *byConn[c])
	}
	return nil
}

// URL is the gateway's WebSocket URL.
func (s *Server) URL() string {
	return "ws" + strings.TrimPrefix(s.hs.URL, "http") + "/api/ws"
}

// AttachResult mints a fresh single-use ticket, like `hermes gateway attach --json`.
func (s *Server) AttachResult() hermes.AttachResult {
	var b [16]byte
	_, _ = rand.Read(b[:])
	ticket := hex.EncodeToString(b[:])
	s.mu.Lock()
	s.tickets[ticket] = s.Speed
	inst := s.instance
	s.mu.Unlock()
	return hermes.AttachResult{
		URL:           s.URL(),
		Protocol:      protocol,
		Protocols:     []string{protocol, ticketPrefix + ticket},
		ProfileID:     "/fake/.hermes",
		InstanceID:    "fake-instance-" + strconv.Itoa(inst),
		CodeSHA:       "fake",
		ClientCodeSHA: "fake",
	}
}

// Requests returns every request the clients sent, in arrival order.
func (s *Server) Requests() []hermes.Frame {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]hermes.Frame(nil), s.requests...)
}

// Responses returns every answer the clients sent to server requests
// (response frames {id, result|error}), in arrival order.
func (s *Server) Responses() []hermes.Frame {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]hermes.Frame(nil), s.answers...)
}

// DropConnections abruptly closes every open connection and changes the
// instance id, simulating a gateway restart. Outstanding tickets stay valid.
func (s *Server) DropConnections() {
	s.mu.Lock()
	s.instance++
	conns := s.conns
	s.conns = map[*websocket.Conn]context.CancelFunc{}
	s.mu.Unlock()
	for c, cancel := range conns {
		cancel()
		c.CloseNow()
	}
}

// Close drops all connections and stops the server.
func (s *Server) Close() {
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
	s.DropConnections()
	s.hs.Close()
	s.handlers.Wait()
}

func (s *Server) serveWS(w http.ResponseWriter, r *http.Request) {
	ticket := ""
	for _, h := range r.Header.Values("Sec-WebSocket-Protocol") {
		for _, p := range strings.Split(h, ",") {
			if p = strings.TrimSpace(p); strings.HasPrefix(p, ticketPrefix) {
				ticket = strings.TrimPrefix(p, ticketPrefix)
			}
		}
	}
	s.mu.Lock()
	speed, ok := s.tickets[ticket]
	if ok {
		delete(s.tickets, ticket)
	}
	closed := s.closed
	s.mu.Unlock()
	if closed {
		http.Error(w, "gateway closed", http.StatusServiceUnavailable)
		return
	}
	if !ok {
		http.Error(w, "invalid or used ticket", http.StatusUnauthorized)
		return
	}
	ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{protocol}})
	if err != nil {
		return
	}
	ws.SetReadLimit(64 << 20)

	ctx, cancel := context.WithCancel(context.Background())
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		cancel()
		ws.CloseNow()
		return
	}
	s.conns[ws] = cancel
	sc := script{lead: s.greeting}
	if s.next < len(s.scripts) {
		sc = s.scripts[s.next]
		s.next++
	}
	s.handlers.Add(1)
	s.mu.Unlock()
	defer s.handlers.Done()
	defer func() {
		s.mu.Lock()
		delete(s.conns, ws)
		s.mu.Unlock()
		cancel()
		ws.CloseNow()
	}()

	c := &conn{ws: ws, ctx: ctx, speed: speed}
	// Requests are read on their own goroutine so a drop is noticed even
	// while frames are being paced out.
	reqs := make(chan jsonrpc.Envelope)
	go func() {
		defer cancel()
		for {
			_, data, err := ws.Read(ctx)
			if err != nil {
				return
			}
			var fr jsonrpc.Envelope
			if json.Unmarshal(data, &fr) != nil {
				continue
			}
			isAnswer := fr.IsResponse()
			if fr.Method == "" && !isAnswer {
				continue
			}
			f := hermes.Frame{
				Method: fr.Method, ID: fr.ID, Params: fr.Params,
				Raw: append(json.RawMessage(nil), data...),
			}
			s.mu.Lock()
			if isAnswer {
				s.answers = append(s.answers, f)
			} else {
				s.requests = append(s.requests, f)
			}
			s.mu.Unlock()
			select {
			case reqs <- fr:
			case <-ctx.Done():
				return
			}
		}
	}()

	if len(sc.lead) > 0 && !c.send(sc.lead[0].TMs, sc.lead, "", nil) {
		return
	}
	pos := 0
	for {
		var req jsonrpc.Envelope
		select {
		case req = <-reqs:
		case <-ctx.Done():
			return
		}
		if req.Method == "" {
			// An answer to a server request: never replied to. It advances
			// the script only when it is the recorded answer due next.
			if pos < len(sc.steps) && sc.steps[pos].method == "" && sc.steps[pos].id == jsonrpc.IDKey(req.ID) {
				st := sc.steps[pos]
				pos++
				if !c.send(st.t, st.after, "", nil) {
					return
				}
			}
			continue
		}
		if pos < len(sc.steps) && sc.steps[pos].method == req.Method {
			st := sc.steps[pos]
			pos++
			if mine := submissionID(req.Params); st.submission != "" && mine != "" && mine != st.submission {
				c.subst = append(c.subst, [2][]byte{[]byte(strconv.Quote(st.submission)), []byte(strconv.Quote(mine))})
			}
			if !c.send(st.t, st.after, st.id, req.ID) {
				return
			}
			continue
		}
		if !c.write(s.fallbackFrame(req)) {
			return
		}
	}
}

func (s *Server) fallbackFrame(req jsonrpc.Envelope) []byte {
	if req.Method == "gateway.ping" {
		return mustJSON(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]bool{"ok": true}})
	}
	if rec, ok := s.fallback[fallbackKey(req.Method, req.Params)]; ok {
		return jsonrpc.WithID(rec, req.ID)
	}
	if rec, ok := s.fallback[req.Method]; ok {
		return jsonrpc.WithID(rec, req.ID)
	}
	return mustJSON(map[string]any{"jsonrpc": "2.0", "id": req.ID, "error": map[string]any{
		"code":    -32601,
		"message": "fakegw: no recorded response for " + req.Method,
	}})
}

// fallbackKey is method with the params that pick one of its recorded
// answers: scope, query, session_id and cursor (other params, such as
// limit, don't matter).
func fallbackKey(method string, params json.RawMessage) string {
	var p struct {
		Scope     string `json:"scope"`
		Query     string `json:"query"`
		SessionID string `json:"session_id"`
		Cursor    string `json:"cursor"`
	}
	_ = json.Unmarshal(params, &p)
	return method + "\x00" + p.Scope + "\x00" + p.Query + "\x00" + p.SessionID + "\x00" + p.Cursor
}

type conn struct {
	ws    *websocket.Conn
	ctx   context.Context
	speed float64
	subst [][2][]byte // recorded → caller's submission ids, JSON-quoted
}

// submissionID is params.submission_id ("" if none).
func submissionID(params json.RawMessage) string {
	var p struct {
		SubmissionID string `json:"submission_id"`
	}
	_ = json.Unmarshal(params, &p)
	return p.SubmissionID
}

// send replays frames, pacing them by the recorded gaps (scaled by speed)
// from base. The response to recorded request recID gets id callerID.
func (c *conn) send(base int64, frames []recLine, recID string, callerID json.RawMessage) bool {
	prev := base
	for _, l := range frames {
		if gap := time.Duration(float64(l.TMs-prev) * c.speed * float64(time.Millisecond)); gap > 0 {
			t := time.NewTimer(gap)
			select {
			case <-t.C:
			case <-c.ctx.Done():
				t.Stop()
				return false
			}
		}
		prev = l.TMs
		out := []byte(l.Frame)
		if recID != "" {
			var fr jsonrpc.Envelope
			if json.Unmarshal(l.Frame, &fr) == nil && fr.Method == "" && len(fr.ID) > 0 && jsonrpc.IDKey(fr.ID) == recID {
				out = jsonrpc.WithID(l.Frame, callerID)
			}
		}
		for _, r := range c.subst {
			out = bytes.ReplaceAll(out, r[0], r[1])
		}
		if !c.write(out) {
			return false
		}
	}
	return true
}

func (c *conn) write(b []byte) bool {
	return c.ws.Write(c.ctx, websocket.MessageText, b) == nil
}

func mustJSON(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}
