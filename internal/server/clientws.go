package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/coder/websocket"

	"hermelien/internal/protocol"
	"hermelien/internal/translate"
)

// Friendly copy for error frames. Raw Hermes errors never reach clients.
const (
	errCopyUnreachable = "Couldn't reach Hermes. We'll keep trying."
	errCopyBadSend     = "That message couldn't be sent."
	errCopyNoAgent     = "That agent isn't available right now."
	errCopyServer      = "Something went wrong on the server. We'll keep trying."
	errCopyReadOnly    = "This chat is read-only"
	errCopyChatLimit   = "Close another chat first"
)

const (
	maxClientFrame  = 1 << 20 // bytes
	maxQueuedFrames = 20000   // a client this far behind is dropped; it resyncs by cursor
	pingEvery       = 30 * time.Second
	writeTimeout    = 15 * time.Second
	submitTimeout   = 2 * time.Minute
)

// session is one connected client WebSocket. Frames to the client go through
// an unbounded-but-capped queue drained by a single writer goroutine, so the
// hub never blocks on a slow client.
type session struct {
	srv    *Server
	ws     *websocket.Conn
	device string // the device cookie at upgrade (given one then if it had none); set once

	// visible is whether the client said its page is visible (guarded by
	// hub.mu, read by hub.presenceLocked).
	visible bool
	// chats is whether its hello had the "chats" feature (guarded by
	// hub.mu): an older client gets the Bot Chats only.
	chats bool

	mu     sync.Mutex
	queue  [][]byte
	wake   chan struct{}
	closed bool
	done   chan struct{}
}

func (s *Server) serveWS(w http.ResponseWriter, r *http.Request) {
	// A device without a cookie gets one with the upgrade (browsers keep
	// Set-Cookie from a 101), so a subscription it stores later names the
	// same device as this socket.
	device := deviceFor(w, r)
	ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{OriginPatterns: s.cfg.OriginPatterns})
	if err != nil {
		return // Accept wrote the response
	}
	ws.SetReadLimit(maxClientFrame)
	sess := &session{srv: s, ws: ws, device: device, wake: make(chan struct{}, 1), done: make(chan struct{})}
	defer s.hub.remove(sess) // added on hello
	defer s.chats.gone(sess)

	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	stop := context.AfterFunc(s.ctx, cancel) // server shutdown
	defer stop()
	go sess.writeLoop(ctx, cancel)
	go sess.pingLoop(ctx, cancel)

	for {
		_, data, err := ws.Read(ctx)
		if err != nil {
			break
		}
		f, err := protocol.DecodeClientFrame(data)
		if err != nil {
			s.log.Debug("bad client frame", "err", err)
			if inv, ok := errors.AsType[*protocol.InvalidFrameError](err); ok {
				sess.enqueue(refusal(inv.Frame))
			}
			continue
		}
		switch f := f.(type) {
		case protocol.HelloFrame:
			if err := s.hub.subscribe(sess, f.Cursor, slices.Contains(f.Features, protocol.FeatureChats)); err != nil {
				s.log.Error("client sync failed", "err", err)
				sess.enqueue(protocol.ErrorFrame{Message: errCopyServer})
			}
		case protocol.SendFrame:
			s.handleSend(sess, f)
		case protocol.AnswerFrame:
			s.handleAnswer(sess, f)
		case protocol.TaskActionFrame:
			s.handleTaskAction(sess, f)
		case protocol.QueueActionFrame:
			s.handleQueueAction(sess, f)
		case protocol.VisibilityFrame:
			s.hub.setVisible(sess, f.Visible)
			s.chats.visibility(sess, f.Visible)
		case protocol.ViewFrame:
			s.chats.view(sess, f.AgentID, f.SessionID)
		case protocol.PingFrame:
			// The client checks that this socket is alive (it can't see
			// WebSocket-level pings).
			sess.enqueue(protocol.PongFrame{})
		}
	}
	sess.close()
	ws.CloseNow()
}

// refusal is the error frame for a client frame that broke its rules
// (protocol's Validate), with the error copy of its kind.
func refusal(f protocol.ClientFrame) protocol.ErrorFrame {
	switch f := f.(type) {
	case protocol.SendFrame:
		return protocol.ErrorFrame{ClientID: f.ClientID, Message: errCopyBadSend}
	case protocol.AnswerFrame:
		return protocol.ErrorFrame{ClientID: f.ClientID, Message: errCopyBadAnswer}
	case protocol.TaskActionFrame:
		return protocol.ErrorFrame{ClientID: f.ClientID, Message: errCopyBadTask}
	case protocol.QueueActionFrame:
		return protocol.ErrorFrame{ClientID: f.ClientID, Message: errCopyBadTask}
	}
	return protocol.ErrorFrame{Message: errCopyBadFrame}
}

// enqueue queues a frame for the client. It never blocks.
func (s *session) enqueue(frame any) {
	b, err := json.Marshal(frame)
	if err != nil {
		s.srv.log.Error("marshal frame", "err", err)
		return
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	if len(s.queue) >= maxQueuedFrames {
		s.mu.Unlock()
		s.srv.log.Warn("client too slow; dropping it (it will resync)")
		s.close()
		s.ws.CloseNow()
		return
	}
	s.queue = append(s.queue, b)
	s.mu.Unlock()
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func (s *session) close() {
	s.mu.Lock()
	if !s.closed {
		s.closed = true
		close(s.done)
	}
	s.queue = nil
	s.mu.Unlock()
}

func (s *session) writeLoop(ctx context.Context, cancel context.CancelFunc) {
	defer cancel()
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.done:
			return
		case <-s.wake:
		}
		for {
			s.mu.Lock()
			q := s.queue
			s.queue = nil
			s.mu.Unlock()
			if len(q) == 0 {
				break
			}
			for _, b := range q {
				wctx, wcancel := context.WithTimeout(ctx, writeTimeout)
				err := s.ws.Write(wctx, websocket.MessageText, b)
				wcancel()
				if err != nil {
					return
				}
			}
		}
	}
}

func (s *session) pingLoop(ctx context.Context, cancel context.CancelFunc) {
	t := time.NewTicker(pingEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		pctx, pcancel := context.WithTimeout(ctx, writeTimeout)
		err := s.ws.Ping(pctx)
		pcancel()
		if err != nil {
			cancel()
			return
		}
	}
}

// handleSend journals the user message, acks it, then submits it to Hermes,
// in the chat it names (sessionId; none is the Bot Chat). A chat that isn't
// open is opened first (it is the one the client shows), within the limit
// of open chats; a read-only (messaging-lane) chat refuses it before
// anything is journaled. Sent while the chat is busy, it is journaled
// queued: it waits in Hermes's queue (unless Hermes's receipt says it
// started after all: complete). A clientId is handled once: a repeat only
// gets its ack again, unless the first attempt failed, in which case it is
// retried (Hermes itself admits a submission_id once, so a retry never
// creates a second turn).
func (s *Server) handleSend(sess *session, f protocol.SendFrame) {
	a := s.agents[f.AgentID]
	sid := ""
	if a != nil {
		sid = s.chatID(a, f.SessionID)
	}
	if sid == "" {
		s.send(sess, a, "", f)
		return
	}
	if readOnly, known := s.chats.readOnly(a.id, sid); known {
		if readOnly {
			sess.enqueue(protocol.ErrorFrame{ClientID: f.ClientID, Message: errCopyReadOnly})
			return
		}
		s.send(sess, a, sid, f)
		return
	}
	// Not listed since the server started: ask Hermes first.
	s.goHermes(lookupTimeout, "session lookup", func(ctx context.Context) error {
		readOnly, err := s.lookupReadOnly(ctx, a, sid)
		switch {
		case err != nil:
			sess.enqueue(protocol.ErrorFrame{ClientID: f.ClientID, Message: errCopyUnreachable})
		case readOnly:
			sess.enqueue(protocol.ErrorFrame{ClientID: f.ClientID, Message: errCopyReadOnly})
		default:
			s.send(sess, a, sid, f)
		}
		return err
	}, "agent", f.AgentID)
}

// send journals, acks and submits a send to chat sid of agent a (nil: an
// agent this server doesn't have).
func (s *Server) send(sess *session, a *agent, sid string, f protocol.SendFrame) {
	msgID := translate.UserMessageID(f.ClientID)
	st, fresh := s.idx.claimSend(f.ClientID, msgID, time.Now().UTC())
	if !fresh {
		sess.enqueue(protocol.AckFrame{ClientID: f.ClientID, MessageID: st.messageID})
		return
	}
	msg := protocol.Message{
		ID:        msgID,
		AgentID:   f.AgentID,
		SessionID: sid,
		ClientID:  f.ClientID,
		Role:      protocol.RoleUser,
		Text:      f.Text,
		State:     protocol.StateComplete,
		CreatedAt: st.createdAt,
	}
	if a == nil {
		// No agent to order it with: journaled failed at once.
		msg.State = protocol.StateFailed
		if _, err := s.hub.append(protocol.MessageUpserted(msg)); err != nil {
			s.log.Error("journal user message", "err", err)
			s.sendNotJournaled(sess, f.ClientID)
			return
		}
		sess.enqueue(protocol.AckFrame{ClientID: f.ClientID, MessageID: msgID})
		s.idx.finishSend(f.ClientID, sendFailed)
		sess.enqueue(protocol.ErrorFrame{ClientID: f.ClientID, Message: errCopyNoAgent})
		return
	}
	// Journaled under the agent's lock, as the translator's updates are: the
	// busy check and the append see the same state.
	journaled := a.commit(s, sid, func(*translate.Translator) []protocol.Event {
		if s.idx.status(protocol.ChatKey(f.AgentID, sid)) != translate.StatusIdle {
			// The chat is busy: the message waits in Hermes's queue.
			// (Hermes's receipt can't tell: it says "queued" for an idle
			// send too.) The translator follows it from Hermes's pending
			// list from here on.
			msg.State = protocol.StateQueued
		}
		return []protocol.Event{protocol.MessageUpserted(msg)}
	})
	if journaled == nil {
		s.sendNotJournaled(sess, f.ClientID)
		return
	}
	sess.enqueue(protocol.AckFrame{ClientID: f.ClientID, MessageID: msgID})

	// fail journals the message failed, as it is journaled now (the
	// translator may have changed it since it was sent), so the user can
	// retry it (also after a restart); a retry of the clientId is submitted
	// again, and Hermes admits a submission_id once, so it never runs twice.
	fail := func(copy string) {
		a.commit(s, sid, func(*translate.Translator) []protocol.Event {
			m, ok := s.idx.userMessage(msgID)
			if !ok {
				m = msg
			}
			m.State, m.CanSteer = protocol.StateFailed, false
			return []protocol.Event{protocol.MessageUpserted(m)}
		})
		s.idx.finishSend(f.ClientID, sendFailed)
		sess.enqueue(protocol.ErrorFrame{ClientID: f.ClientID, Message: copy})
	}
	queued := msg.State == protocol.StateQueued
	s.goHermes(submitTimeout, "submit", func(ctx context.Context) error {
		if sid != "" {
			if err := s.ensureOpen(ctx, a, sid, sess); err != nil {
				copy := errCopyUnreachable
				if errors.Is(err, errChatLimit) {
					copy = errCopyChatLimit
				}
				fail(copy)
				return err
			}
		}
		res, err := a.port.Submit(ctx, sid, f.Text, f.ClientID)
		if err == nil {
			if queued && !res.Queued {
				s.leaveQueue(a, sid, msgID, protocol.StateComplete)
			}
			s.idx.finishSend(f.ClientID, sendDone)
			return nil
		}
		// Failed, or the server is shutting down before Hermes took it: it
		// must not stay "sent".
		fail(errCopyUnreachable)
		if sid != "" && s.idx.status(protocol.ChatKey(f.AgentID, sid)) == translate.StatusIdle {
			// No turn started, nor runs: the chat holds no own turn (its
			// grace period goes on, and it may be evicted).
			s.chats.turnIdle(a.id, sid)
		}
		return err
	}, "agent", f.AgentID)
}

// sendNotJournaled forgets the claim of a send the journal did not take and
// tells its client.
func (s *Server) sendNotJournaled(sess *session, clientID string) {
	s.idx.releaseSend(clientID)
	sess.enqueue(protocol.ErrorFrame{ClientID: clientID, Message: errCopyServer})
}
