package server

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"hermelien/internal/hermes"
	"hermelien/internal/journal"
	"hermelien/internal/protocol"
)

type fakeBots struct {
	st      hermes.BotSettings
	picture []byte
	err     error
}

func (f *fakeBots) Get(context.Context, string) (hermes.BotSettings, error) { return f.st, f.err }
func (f *fakeBots) Update(_ context.Context, _ string, u hermes.BotUpdate) error {
	if f.err != nil {
		return f.err
	}
	if err := u.Validate(); err != nil {
		return err
	}
	if u.Title != nil {
		f.st.Title = *u.Title
	}
	if u.Color != nil {
		f.st.Color = *u.Color
	}
	if u.Soul != nil {
		f.st.Soul = *u.Soul
	}
	return nil
}
func (f *fakeBots) SetPicture(_ context.Context, _ string, data []byte) error {
	f.picture = data
	f.st.Picture = data != nil
	return nil
}
func (f *fakeBots) Look(context.Context, string) (protocol.Agent, Avatar, error) {
	a := protocol.Agent{Name: "default", Title: f.st.Title, Color: f.st.Color}
	if f.picture != nil {
		return a, Avatar{Data: f.picture, MIME: "image/png"}, nil
	}
	return a, Avatar{}, nil
}

func TestBotSettingsAPI(t *testing.T) {
	j, err := journal.Open(t.TempDir() + "/j.db")
	if err != nil {
		t.Fatal(err)
	}
	defer j.Close()
	bots := &fakeBots{st: hermes.BotSettings{Title: "Hermie"}}
	s := New(Config{Bots: bots, Logger: slog.New(slog.DiscardHandler)}, map[string]AgentPort{"default": nil}, j)
	s.agents["default"] = &stubPort{}
	hs := httptest.NewServer(s)
	defer hs.Close()

	do := func(method, path, body string) *http.Response {
		req, _ := http.NewRequest(method, hs.URL+path, strings.NewReader(body))
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	res := do("GET", "/api/agents/default/settings", "")
	var st hermes.BotSettings
	_ = json.NewDecoder(res.Body).Decode(&st)
	if res.StatusCode != 200 || st.Title != "Hermie" {
		t.Fatalf("get: %d %+v", res.StatusCode, st)
	}
	res = do("PATCH", "/api/agents/default/settings", `{"title":"Hermes Jr","color":"#336699","soul":"Be kind."}`)
	_ = json.NewDecoder(res.Body).Decode(&st)
	if res.StatusCode != 200 || st.Title != "Hermes Jr" || st.Soul != "Be kind." {
		t.Fatalf("patch: %d %+v", res.StatusCode, st)
	}
	// The new look is journaled for clients.
	snap, _ := j.Snapshot(0)
	if len(snap.Agents) != 1 || snap.Agents[0].Title != "Hermes Jr" || snap.Agents[0].Color != "#336699" {
		t.Errorf("agents after patch: %+v", snap.Agents)
	}
	if res := do("PATCH", "/api/agents/default/settings", `{"color":"url(evil)"}`); res.StatusCode != 400 {
		t.Errorf("bad color: %d", res.StatusCode)
	}
	if res := do("GET", "/api/agents/nobody/settings", ""); res.StatusCode != 404 {
		t.Errorf("unknown agent: %d", res.StatusCode)
	}
	if res := do("PUT", "/api/agents/default/picture", "\x89PNG\r\n\x1a\nxxxx"); res.StatusCode != 204 {
		t.Errorf("picture: %d", res.StatusCode)
	}
	snap, _ = j.Snapshot(0)
	if a := snap.Agents[0]; !strings.HasPrefix(a.Avatar, "/api/agents/default/avatar?v=") {
		t.Errorf("avatar after upload: %q", a.Avatar)
	}
	if res := do("GET", snap.Agents[0].Avatar, ""); res.StatusCode != 200 {
		t.Errorf("serving the new picture: %d", res.StatusCode)
	}
	if res := do("DELETE", "/api/agents/default/picture", ""); res.StatusCode != 204 {
		t.Errorf("remove picture: %d", res.StatusCode)
	}
	snap, _ = j.Snapshot(0)
	if snap.Agents[0].Avatar != "" {
		t.Errorf("avatar after removal: %q", snap.Agents[0].Avatar)
	}
}

func TestBotUpdateValidate(t *testing.T) {
	s := func(v string) *string { return &v }
	for _, u := range []hermes.BotUpdate{
		{Title: s("  ")},
		{Title: s(strings.Repeat("x", 61))},
		{Color: s("red; x")},
		{Shape: s("star")},
		{Soul: s(strings.Repeat("x", hermes.MaxSoul+1))},
	} {
		if err := u.Validate(); err == nil {
			t.Errorf("%+v accepted", u)
		}
	}
	if err := (hermes.BotUpdate{Title: s("Hermie"), Color: s(""), Shape: s("cloud"), Soul: s("")}).Validate(); err != nil {
		t.Error(err)
	}
}
