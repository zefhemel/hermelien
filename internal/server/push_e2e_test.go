package server

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"hermelien/internal/journal"
	"hermelien/internal/protocol"
	"hermelien/internal/push"
	"hermelien/internal/push/pushtest"
)

// Device cookies (22 base64url characters) of the two test devices.
const (
	device1 = "d1AAAAAAAAAAAAAAAAAAAA"
	device2 = "d2AAAAAAAAAAAAAAAAAAAA"
)

// pushCfg is a Config with push on, posting to svc.
func pushCfg(t *testing.T, svc *pushtest.Service) Config {
	t.Helper()
	v, err := push.GenerateVAPID()
	if err != nil {
		t.Fatal(err)
	}
	return Config{
		AgentInfo: map[string]protocol.Agent{"default": {Name: "Hermes"}},
		Push:      &PushConfig{VAPID: v, Sender: &push.Sender{VAPID: v}, AllowEndpoints: []string{svc.URL + "/sub/"}},
	}
}

// storeSubs stores subscriptions named d1 and d2 at svc, for device1 and
// device2.
func storeSubs(t *testing.T, svc *pushtest.Service, j *journal.Journal) {
	t.Helper()
	for i, name := range []string{"d1", "d2"} {
		tg := svc.Subscribe(t, name)
		err := j.PutPushSubscription(journal.PushSubscription{
			Endpoint: tg.Endpoint, P256DH: tg.Keys.P256DH, Auth: tg.Keys.Auth,
			Device: []string{device1, device2}[i], Origin: "https://h.ts.net",
			CreatedAt: time.Unix(int64(1_800_000_000+i), 0),
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}

func names(rs []pushtest.Received) []string {
	var out []string
	for _, r := range rs {
		out = append(out, r.Name)
	}
	return out
}

func TestNotifyAudience(t *testing.T) {
	reply := notification{Notification: push.Notification{AgentID: "default", Title: "Hermes", Body: "Hi", Tag: "default/chat", Path: "/?agent=default"},
		urgency: push.UrgencyNormal, ttl: time.Hour, audience: noneForeground}
	proactive := reply
	proactive.audience = notForeground
	approvalN := notification{Notification: push.Notification{AgentID: "default", Title: "Hermes", Body: "Hermes wants to delete a folder",
		Tag: "default/p:1", Path: "/?agent=default&open=p%3A1", Renotify: true}, urgency: push.UrgencyHigh, ttl: time.Hour, audience: notForeground}
	for _, tc := range []struct {
		name string
		job  job
		want []string
	}{
		{"reply with something in front", job{reply, presence{any: true, devices: map[string]bool{}}}, nil},
		{"reply with nothing in front", job{reply, presence{}}, []string{"d1", "d2"}},
		{"approval with d1 in front", job{approvalN, presence{any: true, devices: map[string]bool{device1: true}}}, []string{"d2"}},
		{"proactive with nothing in front", job{proactive, presence{}}, []string{"d1", "d2"}},
		{"proactive with an anonymous session in front", job{proactive, presence{any: true, devices: map[string]bool{}}}, []string{"d1", "d2"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc := pushtest.New(t)
			j := openJournal(t)
			storeSubs(t, svc, j)
			s := New(pushCfg(t, svc), nil, j)
			s.deliver(context.Background(), tc.job)
			got := names(svc.Received())
			if len(got) != len(tc.want) {
				t.Fatalf("sent to %v, want %v", got, tc.want)
			}
			seen := map[string]bool{}
			for _, n := range got {
				seen[n] = true
			}
			for _, n := range tc.want {
				if !seen[n] {
					t.Errorf("sent to %v, want %v", got, tc.want)
				}
			}
			for _, r := range svc.Received() {
				if r.Header.Get("Topic") != push.TopicFor(tc.job.n.Tag) || r.Header.Get("Urgency") != string(tc.job.n.urgency) || r.Header.Get("TTL") != "3600" {
					t.Errorf("headers %v", r.Header)
				}
			}
		})
	}
}

func TestSubjectFor(t *testing.T) {
	for in, want := range map[string]string{
		"https://h.ts.net":      "https://h.ts.net",
		"http://localhost:8080": "mailto:owner@hermelien.invalid",
		"":                      "mailto:owner@hermelien.invalid",
	} {
		if got := subjectFor(in); got != want {
			t.Errorf("subjectFor(%q) = %q, want %q", in, got, want)
		}
	}
}

type pushedJSON struct {
	Notification struct {
		Title    string `json:"title"`
		Body     string `json:"body"`
		Tag      string `json:"tag"`
		Navigate string `json:"navigate"`
	} `json:"notification"`
}

func decodePush(t *testing.T, r pushtest.Received) pushedJSON {
	t.Helper()
	var p pushedJSON
	if err := json.Unmarshal(r.Plaintext, &p); err != nil {
		t.Fatalf("push to %s: %v: %s", r.Name, err, r.Plaintext)
	}
	return p
}

const approvalPayload2 = `{"kind":"approval","prompt_id":"ap2","command":"rm -rf /tmp/y","description":"recursive delete","choices":["once","deny"],"timeout_s":300}`

func TestPushEndToEnd(t *testing.T) {
	svc := pushtest.New(t)
	fa := newFakeAgent()
	e := newActionEnv(t, fa, pushCfg(t, svc), func(j *journal.Journal) { storeSubs(t, svc, j) })

	// A message typed elsewhere and its reply, nobody looking: both devices.
	e.feed(fa, sessionInfo(true, pendingRow("A2", "desk-1", "started", "Book me a flight")))
	e.feed(fa, hev("message.start", "A2", 2, `{}`))
	e.feed(fa, hev("message.complete", "A2", 2, `{"text":"**Booked.** See you in Lisbon.","status":"complete"}`))
	got := svc.Wait(t, 2, 5*time.Second)
	for _, r := range got {
		p := decodePush(t, r)
		if p.Notification.Title != "Hermes" || p.Notification.Body != "Booked. See you in Lisbon." ||
			p.Notification.Navigate != "https://h.ts.net/?agent=default" || p.Notification.Tag != "default/chat" {
			t.Errorf("push to %s: %+v", r.Name, p)
		}
	}

	// d1 in front: an approval goes to d2 only.
	h := http.Header{}
	h.Set("Cookie", deviceCookie+"="+device1)
	c := dialClientWith(t, e.ctx, e.hs.URL, &websocket.DialOptions{HTTPHeader: h})
	c.send(protocol.HelloFrame{})
	c.until(isEvents)
	c.send(protocol.VisibilityFrame{Visible: true})
	waitPresence(t, e, "d1 in front", func(p presence) bool { return p.devices[device1] })
	e.feed(fa, approvalEvent())
	got = svc.Wait(t, 3, 5*time.Second)
	if r := got[2]; r.Name != "d2" {
		t.Errorf("approval went to %s, want d2", r.Name)
	} else if p := decodePush(t, r); p.Notification.Body == "" || p.Notification.Tag == "" {
		t.Errorf("approval push: %+v", p)
	}

	// d2's subscription is gone: its row is deleted, d1 still gets nothing.
	svc.Respond("d2", http.StatusGone)
	e.feed(fa, hev("approval.request", "adm2", 8, approvalPayload2))
	for {
		subs, err := e.j.PushSubscriptions()
		if err != nil {
			t.Fatal(err)
		}
		if len(subs) == 1 {
			if subs[0].Device != device1 {
				t.Errorf("left %+v, want d1's", subs[0])
			}
			break
		}
		if e.ctx.Err() != nil {
			t.Fatalf("d2's row was never deleted: %+v", subs)
		}
		time.Sleep(5 * time.Millisecond)
	}
	if got := names(svc.Received()); len(got) != 4 || got[3] != "d2" {
		t.Errorf("pushes %v, want the last to d2 only", got)
	}
}

// Without Config.Push nothing is pushed and the hub has no hook.
func TestPushOffHasNoHook(t *testing.T) {
	e := newActionEnv(t, newFakeAgent(), Config{}, nil)
	if e.srv.hub.notify != nil || e.srv.notifier != nil {
		t.Error("push is off but a notifier is installed")
	}
}

// A device that enables notifications while its page is open: the socket
// was opened before the device had a cookie, so the upgrade gives it one and
// the subscription stored next carries the same id. A "needs you" push then
// skips that device while it is in front.
func TestFirstEnableSkipsTheDeviceInFront(t *testing.T) {
	svc := pushtest.New(t)
	e := newActionEnv(t, newFakeAgent(), pushCfg(t, svc), func(j *journal.Journal) { storeSubs(t, svc, j) })

	ws, res, err := websocket.Dial(e.ctx, "ws"+strings.TrimPrefix(e.hs.URL, "http")+"/ws", nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ws.CloseNow() })
	var dev string
	for _, c := range res.Cookies() {
		if c.Name == deviceCookie {
			dev = c.Value
		}
	}
	if len(dev) != deviceIDLen {
		t.Fatalf("the upgrade set no device cookie: %v", res.Header["Set-Cookie"])
	}
	c := &client{t: t, ws: ws, frames: make(chan any, 1000), ctx: e.ctx}
	go func() {
		defer close(c.frames)
		for {
			_, b, err := ws.Read(e.ctx)
			if err != nil {
				return
			}
			if f, err := decodeServerFrame(b); err == nil {
				c.frames <- f
			}
		}
	}()
	c.send(protocol.HelloFrame{})
	c.until(isEvents)
	c.send(protocol.VisibilityFrame{Visible: true})

	// The Enable tap: the PUT carries the cookie from the upgrade.
	tg := svc.Subscribe(t, "me")
	b64 := base64.RawURLEncoding.EncodeToString
	body, _ := json.Marshal(subBody{Endpoint: tg.Endpoint, Keys: subKeys{P256DH: b64(tg.Keys.P256DH), Auth: b64(tg.Keys.Auth)}})
	req, _ := http.NewRequest("PUT", e.hs.URL+"/api/push/subscription", bytes.NewReader(body))
	req.Header.Set("Cookie", deviceCookie+"="+dev)
	put, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	put.Body.Close()
	if put.StatusCode != http.StatusNoContent {
		t.Fatalf("PUT: %d", put.StatusCode)
	}
	if c := deviceSetCookie(put); c != nil {
		t.Errorf("the PUT minted another device: %v", c.Value)
	}

	waitPresence(t, e, "this device in front", func(p presence) bool { return p.devices[dev] })
	approvalN := notification{Notification: push.Notification{AgentID: "default", Title: "Hermes", Body: "Hermes wants to delete a folder",
		Tag: "default/p:1", Path: "/?agent=default&open=p%3A1", Renotify: true}, urgency: push.UrgencyHigh, ttl: time.Hour, audience: notForeground}
	e.srv.deliver(e.ctx, job{approvalN, e.srv.hub.presence()})
	got := names(svc.Received())
	if len(got) != 2 || got[0] == "me" || got[1] == "me" {
		t.Errorf("sent to %v, want d1 and d2 only", got)
	}
}
