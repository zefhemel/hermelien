package server

import (
	"context"
	"log/slog"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"

	"hermelien/internal/hermes"
	"hermelien/internal/journal"
	"hermelien/internal/protocol"
)

// churnBots returns a different title on every Look.
type churnBots struct {
	fakeBots
	n atomic.Int64
}

func (c *churnBots) Look(context.Context, string) (hermes.BotLook, error) {
	return hermes.BotLook{Title: "t" + strconv.FormatInt(c.n.Add(1), 10), Avatar: []byte("x"), AvatarMIME: "image/png"}, nil
}

// refreshLook running while startup reads the looks must not race (run with -race).
func TestRefreshLookRacesStartup(t *testing.T) {
	j, err := journal.Open(t.TempDir() + "/j.db")
	if err != nil {
		t.Fatal(err)
	}
	defer j.Close()
	s := New(Config{
		Bots:         &churnBots{fakeBots: fakeBots{st: hermes.BotSettings{}}},
		Logger:       slog.New(slog.DiscardHandler),
		AgentInfo:    map[string]protocol.Agent{"default": {ID: "default", Title: "t0"}},
		AgentAvatars: map[string]Avatar{},
	}, map[string]AgentPort{"default": &stubPort{}}, j)
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			for k := 0; k < 20; k++ {
				s.refreshLook(context.Background(), "default")
			}
		}()
		go func() {
			defer wg.Done()
			for k := 0; k < 20; k++ {
				if err := s.startup(); err != nil {
					t.Error(err)
				}
			}
		}()
	}
	wg.Wait()
}

func TestLooksSet(t *testing.T) {
	var l looks
	a, changed := l.set("bob", protocol.Agent{Title: "T"}, nil)
	if !changed || a.ID != "bob" || a.Name != "bob" {
		t.Fatalf("got %+v %v", a, changed)
	}
	if _, changed := l.set("bob", protocol.Agent{Title: "T"}, nil); changed {
		t.Error("same look reported as changed")
	}
	av := &Avatar{Data: []byte("p"), MIME: "image/png"}
	a, changed = l.set("bob", protocol.Agent{Title: "T"}, av)
	if !changed || a.Avatar != av.URL("bob") {
		t.Fatalf("avatar: %+v %v", a, changed)
	}
	if got, ok := l.avatar("bob"); !ok || string(got.Data) != "p" {
		t.Errorf("avatar %v %v", got, ok)
	}
	l.set("bob", protocol.Agent{Title: "T2"}, nil)
	if _, ok := l.avatar("bob"); ok {
		t.Error("avatar kept after removal")
	}
	if g := l.get("nobody"); g.ID != "nobody" || g.Name != "nobody" {
		t.Errorf("unknown: %+v", g)
	}
}

func TestSameLookIgnoresStatusAndUnread(t *testing.T) {
	a := protocol.Agent{ID: "a", Name: "A", Title: "t", Avatar: "/x", Color: "red", Shape: "circle"}
	b := a
	b.Status, b.Unread = "working", 3
	if !sameLook(a, b) {
		t.Error("status and unread must not count")
	}
	for _, change := range []func(*protocol.Agent){
		func(x *protocol.Agent) { x.Name = "B" },
		func(x *protocol.Agent) { x.Title = "u" },
		func(x *protocol.Agent) { x.Avatar = "/y" },
		func(x *protocol.Agent) { x.Color = "blue" },
		func(x *protocol.Agent) { x.Shape = "square" },
	} {
		c := a
		change(&c)
		if sameLook(a, c) {
			t.Errorf("%+v should differ from %+v", c, a)
		}
	}
}
