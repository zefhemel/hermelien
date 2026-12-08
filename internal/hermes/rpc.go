package hermes

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"sync"

	"github.com/coder/websocket"
)

// Frame is one inbound JSON-RPC frame that is not a response to our own call:
// either a notification or a server→client request.
//
// Hermes sends every notification as JSON-RPC method "event" with
// params {type, session_id, seq, payload}; Type/SessionID/Seq/Payload are
// decoded from those params for convenience (empty for other methods).
// Server→client requests (approval, clarify, …) carry a string ID and their
// own method name.
type Frame struct {
	Method string
	ID     json.RawMessage
	Params json.RawMessage
	Raw    json.RawMessage

	Type      string
	SessionID string
	Seq       int64
	Payload   json.RawMessage
}

// RPCError is a JSON-RPC error answer from the gateway.
type RPCError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

func (e *RPCError) Error() string { return fmt.Sprintf("hermes rpc error %d: %s", e.Code, e.Message) }

// ErrClosed is returned by Call when the connection is gone.
var ErrClosed = errors.New("hermes connection closed")

// Recorder observes every raw frame: dir is "in" (gateway→us) or "out".
type Recorder func(dir string, raw json.RawMessage)

// DialOption configures Dial.
type DialOption func(*dialConfig)

type dialConfig struct {
	recorder  Recorder
	readLimit int64
}

// WithRecorder records every frame in both directions (used by hermes-probe).
func WithRecorder(r Recorder) DialOption { return func(c *dialConfig) { c.recorder = r } }

// Conn is one hermes-gateway-v1 WebSocket connection.
type Conn struct {
	ws       *websocket.Conn
	recorder Recorder

	writeMu sync.Mutex

	mu      sync.Mutex
	nextID  int64
	pending map[string]chan response
	err     error

	notif  *queue
	sreqs  *queue
	done   chan struct{}
	cancel context.CancelFunc
}

type response struct {
	result json.RawMessage
	err    error
}

// Dial connects to the gateway described by ar. It offers all of ar.Protocols
// as subprotocols (the second carries the single-use ticket), sends no Origin
// header, and checks the selected subprotocol equals ar.Protocol.
func Dial(ctx context.Context, ar AttachResult, opts ...DialOption) (*Conn, error) {
	cfg := dialConfig{readLimit: 256 << 20}
	for _, o := range opts {
		o(&cfg)
	}
	ws, _, err := websocket.Dial(ctx, ar.URL, &websocket.DialOptions{Subprotocols: ar.Protocols})
	if err != nil {
		return nil, fmt.Errorf("dial hermes gateway: %w", err)
	}
	if got := ws.Subprotocol(); got != ar.Protocol {
		ws.Close(websocket.StatusProtocolError, "unexpected subprotocol")
		return nil, fmt.Errorf("hermes gateway selected subprotocol %q, want %q", got, ar.Protocol)
	}
	ws.SetReadLimit(cfg.readLimit)
	rctx, cancel := context.WithCancel(context.Background())
	c := &Conn{
		ws:       ws,
		recorder: cfg.recorder,
		pending:  map[string]chan response{},
		notif:    newQueue(),
		sreqs:    newQueue(),
		done:     make(chan struct{}),
		cancel:   cancel,
	}
	go c.readLoop(rctx)
	return c, nil
}

// Notifications delivers event notifications in arrival order. Closed when the connection ends.
func (c *Conn) Notifications() <-chan Frame { return c.notif.out }

// ServerRequests delivers server→client requests. Closed when the connection ends.
func (c *Conn) ServerRequests() <-chan Frame { return c.sreqs.out }

// Done is closed when the connection has ended; Err then reports why.
func (c *Conn) Done() <-chan struct{} { return c.done }

// Err returns the reason the connection ended (nil while open).
func (c *Conn) Err() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.err
}

// Call sends a request and waits for its response, decoding result into out (if non-nil).
func (c *Conn) Call(ctx context.Context, method string, params any, out any) error {
	if params == nil {
		params = struct{}{}
	}
	ch := make(chan response, 1)
	c.mu.Lock()
	if c.err != nil {
		err := c.err
		c.mu.Unlock()
		return fmt.Errorf("%w: %v", ErrClosed, err)
	}
	c.nextID++
	id := c.nextID
	key := strconv.FormatInt(id, 10)
	c.pending[key] = ch
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		delete(c.pending, key)
		c.mu.Unlock()
	}()

	if err := c.write(ctx, map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params}); err != nil {
		return err
	}
	select {
	case r := <-ch:
		if r.err != nil {
			return r.err
		}
		if out != nil && len(r.result) > 0 {
			if err := json.Unmarshal(r.result, out); err != nil {
				return fmt.Errorf("decode %s result: %w", method, err)
			}
		}
		return nil
	case <-ctx.Done():
		return ctx.Err()
	case <-c.done:
		// A response may have raced the close.
		select {
		case r := <-ch:
			if r.err != nil {
				return r.err
			}
			if out != nil && len(r.result) > 0 {
				return json.Unmarshal(r.result, out)
			}
			return nil
		default:
		}
		return fmt.Errorf("%w: %v", ErrClosed, c.Err())
	}
}

// Reply answers a server→client request.
func (c *Conn) Reply(id json.RawMessage, result any) error {
	return c.write(context.Background(), map[string]any{"jsonrpc": "2.0", "id": id, "result": result})
}

// Close closes the connection.
func (c *Conn) Close() error {
	err := c.ws.Close(websocket.StatusNormalClosure, "")
	c.cancel()
	<-c.done
	return err
}

func (c *Conn) write(ctx context.Context, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	if c.recorder != nil {
		c.recorder("out", b)
	}
	if err := c.ws.Write(ctx, websocket.MessageText, b); err != nil {
		return fmt.Errorf("%w: %v", ErrClosed, err)
	}
	return nil
}

type envelope struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
	Result json.RawMessage `json:"result"`
	Error  *RPCError       `json:"error"`
}

type eventParams struct {
	Type      string          `json:"type"`
	SessionID string          `json:"session_id"`
	Seq       int64           `json:"seq"`
	Payload   json.RawMessage `json:"payload"`
}

func (c *Conn) readLoop(ctx context.Context) {
	var readErr error
	defer func() {
		c.mu.Lock()
		if readErr == nil {
			readErr = ErrClosed
		}
		c.err = readErr
		c.mu.Unlock()
		close(c.done)
		c.notif.close()
		c.sreqs.close()
		c.ws.CloseNow()
	}()
	for {
		_, data, err := c.ws.Read(ctx)
		if err != nil {
			readErr = err
			return
		}
		raw := json.RawMessage(data)
		if c.recorder != nil {
			c.recorder("in", raw)
		}
		var env envelope
		if err := json.Unmarshal(data, &env); err != nil {
			continue // not JSON-RPC; ignore
		}
		hasID := len(env.ID) > 0 && string(env.ID) != "null"
		switch {
		case env.Method == "" && hasID:
			c.mu.Lock()
			ch := c.pending[idKey(env.ID)]
			c.mu.Unlock()
			if ch != nil {
				if env.Error != nil {
					ch <- response{err: env.Error}
				} else {
					ch <- response{result: env.Result}
				}
			}
		case env.Method != "" && hasID:
			c.sreqs.push(Frame{Method: env.Method, ID: env.ID, Params: env.Params, Raw: raw, SessionID: sessionIDOf(env.Params)})
		case env.Method != "":
			f := Frame{Method: env.Method, Params: env.Params, Raw: raw}
			if env.Method == "event" {
				var ep eventParams
				if json.Unmarshal(env.Params, &ep) == nil {
					f.Type, f.SessionID, f.Seq, f.Payload = ep.Type, ep.SessionID, ep.Seq, ep.Payload
				}
			}
			c.notif.push(f)
		}
	}
}

func sessionIDOf(params json.RawMessage) string {
	var p struct {
		SessionID string `json:"session_id"`
	}
	_ = json.Unmarshal(params, &p)
	return p.SessionID
}

// idKey normalizes a JSON id (number or string) to a map key.
func idKey(id json.RawMessage) string {
	var n json.Number
	if err := json.Unmarshal(id, &n); err == nil {
		return n.String()
	}
	var s string
	if err := json.Unmarshal(id, &s); err == nil {
		return s
	}
	return string(id)
}

// queue is an unbounded FIFO feeding a channel, so a slow consumer never
// stalls the reader (and with it, responses to in-flight calls).
type queue struct {
	mu     sync.Mutex
	items  []Frame
	closed bool
	signal chan struct{}
	out    chan Frame
}

func newQueue() *queue {
	q := &queue{signal: make(chan struct{}, 1), out: make(chan Frame)}
	go q.pump()
	return q
}

func (q *queue) push(f Frame) {
	q.mu.Lock()
	q.items = append(q.items, f)
	q.mu.Unlock()
	select {
	case q.signal <- struct{}{}:
	default:
	}
}

func (q *queue) close() {
	q.mu.Lock()
	q.closed = true
	q.mu.Unlock()
	select {
	case q.signal <- struct{}{}:
	default:
	}
}

func (q *queue) pump() {
	defer close(q.out)
	for {
		q.mu.Lock()
		if len(q.items) == 0 {
			closed := q.closed
			q.mu.Unlock()
			if closed {
				return
			}
			<-q.signal
			continue
		}
		f := q.items[0]
		q.items[0] = Frame{}
		q.items = q.items[1:]
		q.mu.Unlock()
		q.out <- f
	}
}
