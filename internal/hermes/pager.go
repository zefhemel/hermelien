package hermes

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

const (
	transcriptMaxLimit = 500 // session.transcript's largest page
	historyMaxPages    = 20
	historySeekPages   = 50
	historyCacheMax    = 1000
)

var errCursorReset = errors.New("hermes transcript cursor was reset")

// transcriptPager pages the Bot Chat's transcript backwards in time. It
// remembers the transcript cursor that continues before each page it
// returned, so the next older page needs no seek. It is safe for concurrent
// use.
type transcriptPager struct {
	pages *boundedMap[string, string] // sid\x00message id → transcript cursor
}

func newTranscriptPager() transcriptPager {
	return transcriptPager{pages: newBoundedMap[string, string](historyCacheMax)}
}

// history returns up to limit chat bubbles of session sid on c, oldest
// first: the latest with before == "", otherwise those older than the
// message with ID before. A remembered cursor that Hermes reset is dropped
// and the page sought again.
func (p transcriptPager) history(ctx context.Context, c *Conn, sid, before string, limit int) ([]RawMessage, error) {
	msgs, err := p.page(ctx, c, sid, before, limit, true)
	if errors.Is(err, errCursorReset) {
		msgs, err = p.page(ctx, c, sid, before, limit, false)
	}
	return msgs, err
}

func (p transcriptPager) page(ctx context.Context, c *Conn, sid, before string, limit int, useCache bool) ([]RawMessage, error) {
	var out []RawMessage // oldest first
	cursor := ""
	if before != "" {
		key := sid + "\x00" + before
		cached, ok := p.pages.Get(key)
		if !useCache {
			p.pages.Delete(key)
			ok = false
		}
		if ok {
			cursor = cached
		} else {
			// Unknown position (e.g. after a restart): walk back from the
			// latest page to the message.
			found := false
			for i := 0; i < historySeekPages && !found; i++ {
				msgs, next, err := transcriptPage(ctx, c, sid, cursor, transcriptMaxLimit)
				if err != nil {
					return nil, err
				}
				for j, m := range msgs {
					if m.ID == before {
						out, found = msgs[:j], true
						break
					}
				}
				cursor = next
				if cursor == "" {
					break
				}
			}
			if !found {
				return nil, nil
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
	for i := 0; len(out) < limit && i < historyMaxPages; i++ {
		want := min(limit-len(out), transcriptMaxLimit)
		msgs, next, err := transcriptPage(ctx, c, sid, cursor, want)
		if err != nil {
			return nil, err
		}
		out = append(msgs, out...)
		cursor = next
		if cursor == "" {
			break
		}
	}
	if len(out) > 0 && cursor != "" {
		p.pages.Put(sid+"\x00"+out[0].ID, cursor)
	}
	return out, nil
}

// transcriptPage fetches one session.transcript page (order "latest", so the
// cursor walks back in time) and returns its chat bubbles oldest first and
// the cursor of the next older page ("" at the start of the transcript).
func transcriptPage(ctx context.Context, c *Conn, sid, cursor string, limit int) ([]RawMessage, string, error) {
	var res transcriptResult
	var raw struct {
		Reset bool `json:"reset"`
	}
	var body json.RawMessage
	if err := c.Call(ctx, "session.transcript", transcriptParams{
		SessionID: sid, Order: "latest", Limit: limit, Cursor: cursor,
	}, &body); err != nil {
		return nil, "", fmt.Errorf("session.transcript: %w", err)
	}
	if err := json.Unmarshal(body, &res); err != nil {
		return nil, "", fmt.Errorf("decode session.transcript: %w", err)
	}
	_ = json.Unmarshal(body, &raw)
	if cursor != "" && raw.Reset {
		return nil, "", errCursorReset
	}
	var msgs []RawMessage
	for _, r := range res.Rows {
		if m, ok := r.bubble(); ok {
			msgs = append(msgs, m)
		}
	}
	next := res.NextCursor
	if len(res.Rows) == 0 {
		next = ""
	}
	return msgs, next, nil
}

// bubble converts a transcript row to a chat message; tool rows, compaction
// markers, assistant rows without text (tool calls) and the user rows Hermes
// writes for automation turns (wake-ups after background work, which live
// show only their reply) are not bubbles.
func (r transcriptRow) bubble() (RawMessage, bool) {
	if (r.Role != "user" && r.Role != "assistant") || (r.RowKind != "" && r.RowKind != "message") ||
		(r.Role == "user" && r.DisplayKind != "") {
		return RawMessage{}, false
	}
	var text string
	if json.Unmarshal(r.Text, &text) != nil || text == "" {
		return RawMessage{}, false
	}
	var id json.Number
	if json.Unmarshal(r.RowID, &id) != nil || id == "" {
		var s string
		if json.Unmarshal(r.RowID, &s) != nil || s == "" {
			return RawMessage{}, false
		}
		id = json.Number(s)
	}
	sec := int64(r.Timestamp)
	m := RawMessage{
		ID:        id.String(),
		Role:      r.Role,
		Text:      text,
		CreatedAt: time.Unix(sec, int64((r.Timestamp-float64(sec))*1e9)).UTC(),
	}
	if r.DisplayMetadata != nil {
		m.SubmissionID = r.DisplayMetadata.SubmissionID
	}
	return m, true
}
