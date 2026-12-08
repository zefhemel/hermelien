package server

import (
	"context"
	"net/url"
	"strings"
	"sync"

	"hermelien/internal/push"
)

// maxPushesInFlight is how many pushes are posted at once.
const maxPushesInFlight = 4

// pushLoop delivers the notifier's jobs, one job at a time (so a newer push
// with the same tag is posted after the one it replaces), until ctx ends.
func (s *Server) pushLoop(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case j := <-s.notifier.jobs:
			s.deliver(ctx, j)
		}
	}
}

// deliver posts j to every stored subscription its audience includes, at
// most maxPushesInFlight at a time, and deletes the subscriptions the push
// service reports gone. It returns when every post is done.
func (s *Server) deliver(ctx context.Context, j job) {
	if j.n.audience == noneForeground && j.p.any {
		return
	}
	subs, err := s.j.PushSubscriptions()
	if err != nil {
		s.log.Error("reading push subscriptions failed", "err", err)
		return
	}
	msg := push.Message{TTL: j.n.ttl, Urgency: j.n.urgency, Topic: push.TopicFor(j.n.Tag)}
	sem := make(chan struct{}, maxPushesInFlight)
	var wg sync.WaitGroup
	for _, sub := range subs {
		if j.n.audience == notForeground && sub.Device != "" && j.p.devices[sub.Device] {
			continue
		}
		target := push.Target{
			Endpoint: sub.Endpoint,
			Keys:     push.Keys{P256DH: sub.P256DH, Auth: sub.Auth},
			Subject:  subjectFor(sub.Origin),
		}
		m := msg
		m.Payload = push.Payload(j.n.Notification, sub.Origin)
		sem <- struct{}{}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			out, err := s.cfg.Push.Sender.Send(ctx, target, m)
			switch out {
			case push.Gone:
				if _, err := s.j.DeletePushSubscription(target.Endpoint); err != nil {
					s.log.Error("deleting a gone push subscription failed", "host", hostOf(target.Endpoint), "err", err)
					return
				}
				s.log.Info("push subscription gone; removed", "host", hostOf(target.Endpoint))
			case push.Failed:
				s.log.Warn("push failed", "host", hostOf(target.Endpoint), "err", err)
			}
		}()
	}
	wg.Wait()
}

// subjectFor is the VAPID subject for a subscription made on origin: the
// origin if it is https, else a mailto that reaches nobody.
func subjectFor(origin string) string {
	if strings.HasPrefix(origin, "https://") {
		return origin
	}
	return "mailto:owner@hermelien.invalid"
}

// hostOf is an endpoint's host (never its path: the subscription's secret).
func hostOf(endpoint string) string {
	u, err := url.Parse(endpoint)
	if err != nil {
		return ""
	}
	return u.Host
}
