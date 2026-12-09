package hermes

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"time"
)

const (
	transcriptMaxLimit = 500 // session.transcript's largest page
	historyMaxPages    = 20
	historySeekPages   = 50
	historyCacheMax    = 1000
)

var errNotFound = errors.New("hermes transcript message not found")

var errCursorReset = errors.New("hermes transcript cursor was reset")

// transcriptPager pages a session's transcript backwards in time (the Bot
// Chat's, or any other's: reading never attaches). It remembers the
// transcript cursor that continues before each page it returned, per
// session, so the next older page needs no seek. It is safe for concurrent
// use.
type transcriptPager struct {
	pages *boundedMap[string, string] // sid\x00message id → transcript cursor
}

func newTranscriptPager() transcriptPager {
	return transcriptPager{pages: newBoundedMap[string, string](historyCacheMax)}
}

// history returns up to limit chat bubbles of session sid, read on c, oldest
// first: the latest with before == "", otherwise those older than the
// message with ID before. A remembered cursor that Hermes reset is dropped
// and the page sought again.
func (p transcriptPager) history(ctx context.Context, c *Conn, sid, before string, limit int) ([]RawMessage, error) {
	s := sessionOn(c, sid)
	msgs, err := p.page(ctx, s, before, limit, true)
	if errors.Is(err, errCursorReset) {
		msgs, err = p.page(ctx, s, before, limit, false)
	}
	return msgs, err
}

func (p transcriptPager) page(ctx context.Context, s *Session, before string, limit int, useCache bool) ([]RawMessage, error) {
	var out []RawMessage // oldest first
	cursor := ""
	if before != "" {
		key := s.ID + "\x00" + before
		cached, ok := p.pages.Get(key)
		if !useCache {
			p.pages.Delete(key)
			ok = false
		}
		if ok {
			cursor = cached
		} else {
			var err error
			out, cursor, err = p.seek(ctx, s, before)
			if errors.Is(err, errNotFound) {
				return nil, nil
			}
			if err != nil {
				return nil, err
			}
			if len(out) >= limit {
				// Trimmed: no cursor lines up with the oldest returned
				// message, so the next page will seek again.
				return out[len(out)-limit:], nil
			}
			if cursor == "" {
				return out, nil
			}
		}
	}
	older, cursor, err := p.pageBack(ctx, s, cursor, limit-len(out))
	if err != nil {
		return nil, err
	}
	out = append(older, out...)
	if len(out) > 0 && cursor != "" {
		p.pages.Put(s.ID+"\x00"+out[0].ID, cursor)
	}
	return out, nil
}

// seek walks back from the latest page to the message with ID before and
// returns the messages older than it on its page (oldest first) and the
// cursor of the page before that ("" when it was the transcript's first).
// errNotFound means the message is not within historySeekPages pages.
func (p transcriptPager) seek(ctx context.Context, s *Session, before string) (prefix []RawMessage, cursor string, err error) {
	for i := 0; i < historySeekPages; i++ {
		msgs, next, err := transcriptPage(ctx, s, cursor, transcriptMaxLimit)
		if err != nil {
			return nil, "", err
		}
		for j, m := range msgs {
			if m.ID == before {
				return msgs[:j], next, nil
			}
		}
		cursor = next
		if cursor == "" {
			break
		}
	}
	return nil, "", errNotFound
}

// pageBack reads backwards from cursor until it has n chat bubbles, the
// transcript starts or historyMaxPages pages are read. It returns them
// oldest first and the cursor that continues before them.
func (p transcriptPager) pageBack(ctx context.Context, s *Session, cursor string, n int) ([]RawMessage, string, error) {
	var out []RawMessage
	for i := 0; len(out) < n && i < historyMaxPages; i++ {
		want := min(n-len(out), transcriptMaxLimit)
		msgs, next, err := transcriptPage(ctx, s, cursor, want)
		if err != nil {
			return nil, "", err
		}
		out = append(msgs, out...)
		cursor = next
		if cursor == "" {
			break
		}
	}
	return out, cursor, nil
}

// transcriptPage fetches one session.transcript page (order "latest", so the
// cursor walks back in time) and returns its chat bubbles oldest first and
// the cursor of the next older page ("" at the start of the transcript).
func transcriptPage(ctx context.Context, s *Session, cursor string, limit int) ([]RawMessage, string, error) {
	page, err := s.Transcript(ctx, TranscriptQuery{Order: "latest", Limit: limit, Cursor: cursor})
	if err != nil {
		return nil, "", err
	}
	if cursor != "" && page.Reset {
		return nil, "", errCursorReset
	}
	return page.Messages, page.Next, nil
}

// pageBubbles converts one transcript page's rows (oldest first) to chat
// bubbles. Each tool row's call is folded into the Steps of the next
// assistant bubble; steps reset at every user row, and those whose
// assistant bubble falls on a newer page are dropped.
func pageBubbles(rows []transcriptRow) []RawMessage {
	var out []RawMessage
	var steps []ToolStep
	for _, r := range rows {
		switch r.Role {
		case "tool":
			steps = append(steps, ToolStep{ID: r.ToolCallID, Name: r.toolName(), Context: r.Context})
			continue
		case "user":
			steps = nil
		}
		m, ok := r.bubble()
		if !ok {
			continue
		}
		if m.Role == "assistant" {
			m.Steps, steps = steps, nil
		}
		out = append(out, m)
	}
	return out
}

// toolName is a tool row's tool: its name, or its first label's when Hermes
// wrote the generic "tool_call".
func (r transcriptRow) toolName() string {
	if (r.Name == "" || r.Name == "tool_call") && len(r.Labels) > 0 && r.Labels[0].Name != "" {
		return r.Labels[0].Name
	}
	return r.Name
}

// bubble converts a transcript row to a chat message; tool rows, assistant
// rows without text (tool calls) and the other machine user rows Hermes
// writes are not bubbles. A wake-up after background work (typed, with its
// Work, or untyped legacy) and a scheduled job's report are bubbles of their
// kind (workEnd, userKind), and so is a compaction marker (compaction). The
// owner's own typed rows, a steer and a slash skill command (from any app),
// are chat. An assistant row keeps its display_kind ("failed_turn": Hermes's
// notice that the turn failed).
func (r transcriptRow) bubble() (RawMessage, bool) {
	if r.RowKind == "compaction" {
		return r.compaction(), true
	}
	if (r.Role != "user" && r.Role != "assistant") || (r.RowKind != "" && r.RowKind != "message") {
		return RawMessage{}, false
	}
	var text string
	if json.Unmarshal(r.Text, &text) != nil || text == "" {
		return RawMessage{}, false
	}
	if r.RowID == "" {
		return RawMessage{}, false
	}
	m := RawMessage{ID: string(r.RowID), Role: r.Role, Text: text, CreatedAt: time.Time(r.Timestamp), DisplayKind: r.DisplayKind}
	var displayText string
	if r.DisplayMetadata != nil {
		m.SubmissionID, displayText = r.DisplayMetadata.SubmissionID, r.DisplayMetadata.DisplayText
	}
	if r.Role == "user" {
		if w, ok := workEnd(r.DisplayKind, displayText, text); ok {
			m.Kind, m.Work = RowWorkDone, &w
			return m, true
		}
		if r.DisplayKind == "steer" || r.DisplayKind == "skill_invocation" {
			return m, true
		}
		var ok bool
		if m.Kind, m.Title, m.Text, ok = userKind(r.DisplayKind, text); !ok {
			return RawMessage{}, false
		}
	}
	return m, true
}

// compaction is a compaction marker's bubble: a system row (it takes no
// turn's steps), under its row id or, without one, "compaction:" + its unix
// time. Its text, the summary written for the model, is not carried.
func (r transcriptRow) compaction() RawMessage {
	at := time.Time(r.Timestamp)
	id := string(r.RowID)
	if id == "" {
		id = CompactionID(at)
	}
	return RawMessage{ID: id, Role: "system", CreatedAt: at, Kind: RowCompaction}
}

// CompactionID is the id of a compaction marker without a row id, made
// from its time: "compaction:" + unix seconds.
func CompactionID(at time.Time) string {
	return "compaction:" + strconv.FormatInt(at.Unix(), 10)
}
