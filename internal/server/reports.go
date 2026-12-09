package server

import (
	"context"
	"time"

	"hermelien/internal/protocol"
	"hermelien/internal/translate"
)

const (
	// reportRows is how many of the latest transcript rows the report
	// fallback reads.
	reportRows = 5
	// reportTimeout bounds the report fallback's transcript read.
	reportTimeout = 30 * time.Second
)

// fetchReportsLater runs fetchReports in the background, counted by wg (so
// Run waits for it): it reads the transcript, so it must not hold up the
// event pump.
func (s *Server) fetchReportsLater(a *agent) {
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		s.fetchReports(a)
	}()
}

// fetchReports is the fallback for a scheduled job's report Hermes delivered
// without listing it as pending (its turn opened with a bare message.start,
// see translate.Translator.TakeUnannounced): it reads the latest transcript
// rows and journals the reports among them the journal lacks (neither the
// row nor a live copy of it, see filterHistory).
func (s *Server) fetchReports(a *agent) {
	ctx, cancel := context.WithTimeout(s.ctx, reportTimeout)
	raw, err := a.port.History(ctx, "", "", reportRows)
	cancel()
	if err != nil {
		if s.ctx.Err() == nil {
			s.log.Warn("reading scheduled reports from the transcript failed", "agent", a.id, "err", err)
		}
		return
	}
	rows := translate.FromHistory(a.id, raw)
	a.commit(s, "", func(*translate.Translator) []protocol.Event {
		var events []protocol.Event
		for _, m := range s.filterHistory(rows) {
			if m.Kind == protocol.KindReport && !s.idx.hasMessage(m.ID) {
				events = append(events, protocol.MessageUpserted(m))
			}
		}
		return events
	})
}
