package server

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"hermelien/internal/protocol"
	"hermelien/internal/translate"
)

func userMsg(clientID string, state protocol.MessageState, at time.Time) protocol.Message {
	return protocol.Message{
		ID: translate.UserMessageID(clientID), AgentID: "default", ClientID: clientID,
		Role: protocol.RoleUser, Text: "text of " + clientID, State: state, CreatedAt: at,
	}
}

// Completed sends leave the waiting set, and the send and cancel memories
// stay bounded.
func TestIndexForgetsCompletedSends(t *testing.T) {
	idx := newMsgIndex()
	base := time.Now().UTC()
	for i := range 10000 {
		cid := fmt.Sprintf("c%d", i)
		at := base.Add(time.Duration(i) * time.Millisecond)
		st, fresh := idx.claimSend(cid, translate.UserMessageID(cid), at)
		if !fresh {
			t.Fatalf("%s: claimed twice", cid)
		}
		idx.index(userMsg(cid, protocol.StateQueued, st.createdAt))
		idx.finishSend(cid, sendDone)
		idx.index(userMsg(cid, protocol.StateComplete, st.createdAt))
	}
	if n := len(idx.users); n != 0 {
		t.Errorf("%d users still indexed", n)
	}
	if n := idx.sends.Len(); n != sendMemory {
		t.Errorf("%d sends remembered, want %d", n, sendMemory)
	}
	if n := idx.recent.Len(); n != userWindow {
		t.Errorf("%d recent users, want %d", n, userWindow)
	}
	if !idx.hasMessagesFor("default") || idx.hasMessagesFor("other") {
		t.Error("hasMessagesFor")
	}

	// A cancel Hermelien made leaves cancels once journaled, and stays final.
	cid := "cx"
	idx.index(userMsg(cid, protocol.StateQueued, base))
	idx.cancelledHere(translate.UserMessageID(cid))
	idx.index(userMsg(cid, protocol.StateCancelled, base))
	if n := len(idx.cancels); n != 0 {
		t.Errorf("%d cancels kept", n)
	}
	if _, keep := idx.upsertUser(userMsg(cid, protocol.StateComplete, base), base, true); keep {
		t.Error("own cancel overridden")
	}
}

// The recent window of user messages past waiting keeps the newest
// userWindow, oldest out first, so sentUserAt answers for recent sends only.
func TestRecentUserWindowIsCapped(t *testing.T) {
	idx := newMsgIndex()
	base := time.Now().UTC()
	for i := range userWindow + 10 {
		idx.index(userMsg(fmt.Sprintf("c%d", i), protocol.StateComplete, base.Add(time.Duration(i)*time.Second)))
	}
	if n := idx.recent.Len(); n != userWindow {
		t.Fatalf("%d recent users, want %d", n, userWindow)
	}
	for i := range 10 {
		if _, ok := idx.sentUserAt(translate.UserMessageID(fmt.Sprintf("c%d", i))); ok {
			t.Errorf("c%d still remembered", i)
		}
	}
	last := userWindow + 9
	if at, ok := idx.sentUserAt(translate.UserMessageID(fmt.Sprintf("c%d", last))); !ok || !at.Equal(base.Add(time.Duration(last)*time.Second)) {
		t.Errorf("newest: %v %v", at, ok)
	}
	// Waiting and cancelled messages were not sent.
	idx.index(userMsg("w", protocol.StateQueued, base))
	idx.index(userMsg("x", protocol.StateCancelled, base))
	for _, cid := range []string{"w", "x"} {
		if _, ok := idx.sentUserAt(translate.UserMessageID(cid)); ok {
			t.Errorf("%s counts as sent", cid)
		}
	}
}

// A user message past waiting still takes the translator's later news of it
// (a reported cancel yields to a start; an idle send turns out queued).
func TestIndexMergesFromRecentWindow(t *testing.T) {
	idx := newMsgIndex()
	at := time.Now().UTC()
	idx.index(userMsg("a", protocol.StateCancelled, at))
	m, keep := idx.upsertUser(userMsg("a", protocol.StateComplete, at.Add(time.Hour)), time.Time{}, false)
	if !keep || m.State != protocol.StateComplete || !m.CreatedAt.Equal(at) {
		t.Fatalf("cancelled → complete: %+v %v", m, keep)
	}
	idx.index(userMsg("b", protocol.StateComplete, at))
	if _, keep := idx.upsertUser(userMsg("b", protocol.StateQueued, at), time.Time{}, false); !keep {
		t.Fatal("complete → queued dropped")
	}
	if _, keep := idx.upsertUser(userMsg("b", protocol.StateComplete, at), time.Time{}, false); keep {
		t.Fatal("unchanged upsert kept")
	}
}

// Finished reply texts are remembered per agent, the newest replyMemory.
func TestKnownRepliesAreCapped(t *testing.T) {
	idx := newMsgIndex()
	at := time.Now().UTC()
	for i := range replyMemory + 10 {
		idx.index(protocol.Message{ID: fmt.Sprintf("a:%d", i), AgentID: "default", Role: protocol.RoleAgent,
			Text: fmt.Sprintf("reply %d", i), State: protocol.StateComplete, CreatedAt: at})
	}
	if n := idx.agentTexts["default"].Len(); n != replyMemory {
		t.Fatalf("%d texts, want %d", n, replyMemory)
	}
	if idx.knownReply("default", "reply 0") || !idx.knownReply("default", fmt.Sprintf("reply %d", replyMemory+9)) {
		t.Error("window")
	}
	if idx.knownReply("other", fmt.Sprintf("reply %d", replyMemory+9)) {
		t.Error("texts leak across agents")
	}
}

// The journal view a reconcile reads: turn bounds are sent user messages
// (not waiting or cancelled ones), answers are agent messages not streaming,
// per agent, among each agent's newest turnMemory messages by CreatedAt.
func TestJournalViewReadsTurns(t *testing.T) {
	idx := newMsgIndex()
	base := time.Now().UTC()
	at := func(s int) time.Time { return base.Add(time.Duration(s) * time.Second) }
	idx.index(userMsg("u1", protocol.StateComplete, at(0)))
	idx.index(userMsg("u2", protocol.StateCancelled, at(1)))
	idx.index(userMsg("u3", protocol.StateQueued, at(2)))
	idx.index(protocol.Message{ID: "a:1", AgentID: "default", Role: protocol.RoleAgent, State: protocol.StateStreaming, CreatedAt: at(3)})
	idx.index(userMsg("u4", protocol.StateFailed, at(5)))
	idx.index(protocol.Message{ID: "a:other", AgentID: "other", Role: protocol.RoleAgent, State: protocol.StateComplete, CreatedAt: at(4)})
	v := idx.view("default")
	if next, ok := v.NextSentUser(at(0)); !ok || !next.Equal(at(5)) {
		t.Errorf("next sent user %v %v, want the failed one", next, ok)
	}
	if _, ok := v.NextSentUser(at(5)); ok {
		t.Error("a next sent user after the last")
	}
	if v.AnsweredBetween(at(0), at(5)) {
		t.Error("a streaming reply (or another agent's) answered the turn")
	}
	idx.index(protocol.Message{ID: "a:1", AgentID: "default", Role: protocol.RoleAgent, Text: "done", State: protocol.StateFailed, CreatedAt: at(3)})
	if !v.AnsweredBetween(at(0), at(5)) || v.AnsweredBetween(at(4), at(5)) || !v.AnsweredBetween(at(3), time.Time{}) || v.AnsweredBetween(at(0), at(3)) {
		t.Error("answered window")
	}
	if !v.ReplyKnown(" done ") || idx.view("other").ReplyKnown("done") || !v.HasMessage("a:1") {
		t.Error("reply text or message lookup")
	}
	if got, ok := v.SentUserAt(translate.UserMessageID("u3")); !ok || !got.Equal(at(2)) {
		t.Errorf("a journaled waiting message's time: %v %v", got, ok)
	}
	// Bounded: the oldest by CreatedAt goes first, whatever order it came in.
	for i := range turnMemory {
		idx.index(protocol.Message{ID: fmt.Sprintf("a:n%d", i), AgentID: "default", Role: protocol.RoleAgent, State: protocol.StateComplete, CreatedAt: at(10 + i)})
	}
	if n := len(idx.turnMarks["default"]); n != turnMemory {
		t.Fatalf("%d marks, want %d", n, turnMemory)
	}
	if _, ok := v.NextSentUser(at(-1)); ok {
		t.Error("the oldest messages were kept")
	}
	idx.index(protocol.Message{ID: "a:late-old", AgentID: "default", Role: protocol.RoleAgent, State: protocol.StateComplete, CreatedAt: at(1)})
	if v.AnsweredBetween(at(0), at(5)) {
		t.Error("an older message than every kept one was kept")
	}
}

// A session joins the hub's broadcasts on hello, not on connect.
func TestSessionWithoutHelloGetsNoBroadcast(t *testing.T) {
	e := newStubEnv(t, newStubPort(0, time.Now()), nil)
	c := e.dial()
	c.send(protocol.PingFrame{})
	c.until(func(f any) bool { _, ok := f.(protocol.PongFrame); return ok })
	e.srv.hub.mu.Lock()
	n := len(e.srv.hub.sessions)
	e.srv.hub.mu.Unlock()
	if n != 0 {
		t.Fatalf("%d sessions before hello", n)
	}
	if _, err := e.srv.hub.append(protocol.AgentStatus("default", "thinking")); err != nil {
		t.Fatal(err)
	}
	c.quiet(200*time.Millisecond, isEvents)

	c.send(protocol.HelloFrame{Cursor: 0})
	c.until(isEvents)
	if _, err := e.srv.hub.append(protocol.AgentStatus("default", "")); err != nil {
		t.Fatal(err)
	}
	c.until(func(f any) bool {
		ef, ok := f.(protocol.EventsFrame)
		return ok && len(ef.Events) == 1 && ef.Events[0].Type == protocol.TypeAgentStatus
	})
}

// A send past the send memory still maps its transcript copy to the id it
// was journaled under: history paging drops the copy, a merge refuses it.
func TestOldSendsStillMatchTheirTranscriptCopies(t *testing.T) {
	idx := newMsgIndex()
	base := time.Now().UTC()
	for i := range sendMemory + 10 {
		cid := fmt.Sprintf("c%d", i)
		at := base.Add(time.Duration(i) * time.Millisecond)
		idx.claimSend(cid, translate.UserMessageID(cid), at)
		idx.index(userMsg(cid, protocol.StateComplete, at))
		idx.finishSend(cid, sendDone)
	}
	if got := idx.journaledAs("c0"); got != translate.UserMessageID("c0") {
		t.Fatalf("journaledAs(c0) = %q", got)
	}
	copyRow := protocol.Message{ID: "r:7", AgentID: "default", ClientID: "c0", Role: protocol.RoleUser,
		Text: "text of c0", State: protocol.StateComplete, CreatedAt: base}
	s := &Server{idx: idx}
	if got := s.filterHistory([]protocol.Message{copyRow}); len(got) != 0 {
		t.Errorf("transcript copy of an old send kept: %+v", got)
	}
	if _, keep := idx.upsertUser(copyRow, time.Time{}, false); keep {
		t.Error("transcript copy of an old send merged")
	}
	if got := idx.journaledAs("never"); got != "" {
		t.Errorf("journaledAs(never) = %q", got)
	}
}

// Turn marks with equal CreatedAt are evicted by id, so which one goes does
// not depend on map order.
func TestMarkTurnTieBreaksByID(t *testing.T) {
	at := time.Now().UTC()
	for range 20 {
		idx := newMsgIndex()
		for i := range turnMemory + 1 {
			idx.markTurn(protocol.Message{ID: fmt.Sprintf("m%04d", i), AgentID: "default", Role: protocol.RoleAgent, CreatedAt: at})
		}
		if _, ok := idx.turnMarks["default"]["m0000"]; ok {
			t.Fatal("the smallest id among equal times should be evicted")
		}
	}
}

// A silent reply, or a message of another kind than chat, never answers a
// turn nor counts as a known reply.
func TestSilentReplyIsNotAnAnswer(t *testing.T) {
	idx := newMsgIndex()
	t0 := time.Now().UTC()
	idx.index(userMsg("u1", protocol.StateComplete, t0))
	idx.index(protocol.Message{ID: "a:1", AgentID: "default", Role: protocol.RoleAgent, State: protocol.StateStreaming, Text: "NO_RE", CreatedAt: t0.Add(time.Second)})
	idx.index(protocol.Message{ID: "a:1", AgentID: "default", Role: protocol.RoleAgent, State: protocol.StateSilent, CreatedAt: t0.Add(time.Second)})
	idx.index(protocol.Message{ID: "n:1", AgentID: "default", Role: protocol.RoleAgent, Kind: protocol.KindNotice, Text: "Earlier conversation summarized", State: protocol.StateComplete, CreatedAt: t0.Add(2 * time.Second)})
	v := idx.view("default")
	if v.AnsweredBetween(t0, time.Time{}) {
		t.Error("a silent reply or a notice answered the turn")
	}
	if v.ReplyKnown("Earlier conversation summarized") {
		t.Error("a notice's text is a known reply")
	}
}

// A machine row's copy is one of the same agent, kind, title and text, with
// another id, journaled within 15 minutes.
func TestMachineRowAt(t *testing.T) {
	idx := newMsgIndex()
	t0 := time.Now().UTC()
	rep := protocol.Message{ID: "rep:a1", AgentID: "default", Role: protocol.RoleUser, Kind: protocol.KindReport,
		Title: "Plant watering", Text: "## Garden", State: protocol.StateComplete, CreatedAt: t0}
	idx.index(rep)
	cp := rep
	cp.ID, cp.CreatedAt = "r:9", t0.Add(machineRowWindow)
	if at, ok := idx.machineRowAt(cp); !ok || !at.Equal(t0) {
		t.Errorf("copy 15 min later: %v %v", at, ok)
	}
	for name, m := range map[string]protocol.Message{
		"same id":     rep,
		"too late":    func() protocol.Message { m := cp; m.CreatedAt = t0.Add(machineRowWindow + time.Second); return m }(),
		"other title": func() protocol.Message { m := cp; m.Title = "Bird feeding"; return m }(),
		"other text":  func() protocol.Message { m := cp; m.Text = "## Yard"; return m }(),
		"other kind":  func() protocol.Message { m := cp; m.Kind = protocol.KindNotice; return m }(),
		"other agent": func() protocol.Message { m := cp; m.AgentID = "work"; return m }(),
		"chat":        func() protocol.Message { m := cp; m.Kind = ""; return m }(),
	} {
		if at, ok := idx.machineRowAt(m); ok {
			t.Errorf("%s: matched %v", name, at)
		}
	}
	// A journaled transcript copy is no live copy of another transcript row.
	r1 := cp
	r1.Title, r1.CreatedAt = "Sheep count", t0
	idx.index(r1)
	r2 := r1
	r2.ID, r2.CreatedAt = "r:15", t0.Add(time.Minute)
	if at, ok := idx.machineRowAt(r2); ok {
		t.Errorf("transcript copy matched transcript copy at %v", at)
	}
}

// Returning to a chat fetches its newest transcript page, which holds the
// chat's replies the journal has under admission ids: those copies are
// dropped (a turn the journal answers, or a known reply text), in that chat
// only. Other rows stay.
func TestHistoryDropsTranscriptCopiesOfJournaledReplies(t *testing.T) {
	idx := newMsgIndex()
	base := time.Now().UTC()
	sent := userMsg("c1", protocol.StateComplete, base)
	sent.SessionID = "s1"
	idx.claimSend("c1", sent.ID, base)
	idx.index(sent)
	idx.finishSend("c1", sendDone)
	idx.index(protocol.Message{ID: translate.MessageIDForAdmission("a1"), AgentID: "default", SessionID: "s1",
		Role: protocol.RoleAgent, Text: "Packed the bags.", State: protocol.StateComplete, CreatedAt: base.Add(time.Second)})
	running := userMsg("c2", protocol.StateComplete, base.Add(time.Minute))
	running.SessionID = "s1"
	idx.claimSend("c2", running.ID, running.CreatedAt)
	idx.index(running)
	idx.finishSend("c2", sendDone)
	idx.index(protocol.Message{ID: translate.MessageIDForAdmission("a2"), AgentID: "default", SessionID: "s1",
		Role: protocol.RoleAgent, Text: "Looking", State: protocol.StateStreaming, CreatedAt: base.Add(61 * time.Second)})

	row := func(id string, role protocol.Role, cid, text string, at time.Time) protocol.Message {
		return protocol.Message{ID: id, AgentID: "default", SessionID: "s1", Role: role, ClientID: cid,
			Text: text, State: protocol.StateComplete, CreatedAt: at}
	}
	page := []protocol.Message{
		row("r:1", protocol.RoleUser, "", "older prompt", base.Add(-time.Hour)),
		row("r:2", protocol.RoleAgent, "", "Older answer.", base.Add(-time.Hour+time.Second)),
		row("r:3", protocol.RoleUser, "c1", "text of c1", base),
		row("r:4", protocol.RoleAgent, "", "Checking the list.", base.Add(2*time.Second)),
		row("r:5", protocol.RoleAgent, "", "Packed the bags.", base.Add(3*time.Second)),
		row("r:6", protocol.RoleUser, "c2", "text of c2", base.Add(time.Minute)),
		row("r:7", protocol.RoleAgent, "", "Looking at flights.", base.Add(62*time.Second)),
	}
	s := &Server{idx: idx}
	var ids []string
	for _, m := range s.historyPage(page, nil) {
		ids = append(ids, m.ID)
	}
	if got := strings.Join(ids, ","); got != "r:1,r:2" {
		t.Errorf("kept %s, want r:1,r:2", got)
	}

	// The same reply text in another chat is that chat's own.
	other := row("r:9", protocol.RoleAgent, "", "Packed the bags.", base)
	other.SessionID = "s2"
	if got := s.historyPage([]protocol.Message{other}, nil); len(got) != 1 {
		t.Errorf("another chat's row with a known text dropped")
	}
}

// The index tells a send made here (claimSend) from a user message another
// app typed, which the translator follows from Hermes's queue.
func TestIndexKnowsSendsMadeHere(t *testing.T) {
	idx := newMsgIndex()
	at := time.Now().UTC()
	idx.claimSend("c-here", translate.UserMessageID("c-here"), at)
	idx.index(userMsg("c-here", protocol.StateComplete, at))
	idx.finishSend("c-here", sendDone)
	idx.index(userMsg("c-desk", protocol.StateComplete, at))
	if !idx.sentHere("c-here") || idx.sentHere("c-desk") || idx.sentHere("never") {
		t.Errorf("sentHere: here %v, desk %v, never %v", idx.sentHere("c-here"), idx.sentHere("c-desk"), idx.sentHere("never"))
	}
}

// A steer (sent here, journaled under its clientId) is handed to the running
// turn: its transcript row sits among that turn's replies and starts no
// turn, so the reply pieces after it are still copies of the turn's
// journaled reply (as translate.Steers has steers in a gap).
func TestHistorySteerKeepsTheTurnsKnownReply(t *testing.T) {
	idx := newMsgIndex()
	base := time.Now().UTC()
	sent := userMsg("c1", protocol.StateComplete, base)
	sent.SessionID = "s1"
	idx.claimSend("c1", sent.ID, base)
	idx.index(sent)
	idx.finishSend("c1", sendDone)
	idx.index(protocol.Message{ID: translate.MessageIDForAdmission("a1"), AgentID: "default", SessionID: "s1",
		Role: protocol.RoleAgent, Text: "Looking", State: protocol.StateStreaming, CreatedAt: base.Add(time.Second)})
	steer := userMsg("c2", protocol.StateComplete, base.Add(30*time.Second))
	steer.SessionID = "s1"
	idx.claimSend("c2", steer.ID, steer.CreatedAt)
	idx.index(steer)
	idx.finishSend("c2", sendDone)

	row := func(id string, role protocol.Role, cid, text string, at time.Time) protocol.Message {
		return protocol.Message{ID: id, AgentID: "default", SessionID: "s1", Role: role, ClientID: cid,
			Text: text, State: protocol.StateComplete, CreatedAt: at}
	}
	page := []protocol.Message{
		row("r:1", protocol.RoleUser, "c1", "text of c1", base),
		row("r:2", protocol.RoleAgent, "", "Checking the map.", base.Add(2*time.Second)),
		row("r:3", protocol.RoleUser, "c2", "text of c2", base.Add(30*time.Second)),
		row("r:4", protocol.RoleAgent, "", "Taking the coast road instead.", base.Add(31*time.Second)),
	}
	s := &Server{idx: idx}
	if got := s.historyPage(page, map[string]bool{"r:3": true}); len(got) != 0 {
		var ids []string
		for _, m := range got {
			ids = append(ids, m.ID)
		}
		t.Errorf("kept %s, want none", strings.Join(ids, ","))
	}

	// A user message typed in another app after the steer is no steer: it
	// starts a turn the journal lacks, whose reply is kept.
	page = append(page,
		row("r:5", protocol.RoleUser, "", "And book a hotel", base.Add(2*time.Minute)),
		row("r:6", protocol.RoleAgent, "", "Booked the Alfama hotel.", base.Add(2*time.Minute+time.Second)),
	)
	var ids []string
	for _, m := range s.historyPage(page, map[string]bool{"r:3": true}) {
		ids = append(ids, m.ID)
	}
	if got := strings.Join(ids, ","); got != "r:5,r:6" {
		t.Errorf("kept %s, want r:5,r:6", got)
	}
}
