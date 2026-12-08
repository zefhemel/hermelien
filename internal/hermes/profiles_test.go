package hermes_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"hermelien/internal/hermes"
	"hermelien/internal/hermes/fakegw"

	"hermelien/internal/rectest"
)

func writeFile(t *testing.T, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "profile.yaml")
	if err := os.WriteFile(p, []byte(content), 0o640); err != nil {
		t.Fatal(err)
	}
	return p
}

func readYAML(t *testing.T, path string) map[string]any {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := yaml.Unmarshal(b, &m); err != nil {
		t.Fatalf("result is not valid yaml: %v\n%s", err, b)
	}
	return m
}

func TestEnsureBotsMarkerAddsWhenMissing(t *testing.T) {
	p := writeFile(t, "name: x\nui_meta:\n  other: 1\n")
	changed, err := hermes.EnsureBotsMarker(p)
	if err != nil {
		t.Fatal(err)
	}
	if !changed {
		t.Fatal("first call: changed = false, want true")
	}
	m := readYAML(t, p)
	if m["name"] != "x" {
		t.Errorf("name = %v, want x", m["name"])
	}
	ui, ok := m["ui_meta"].(map[string]any)
	if !ok {
		t.Fatalf("ui_meta = %#v, want a mapping", m["ui_meta"])
	}
	if ui["other"] != 1 {
		t.Errorf("ui_meta.other = %#v, want 1", ui["other"])
	}
	bots, ok := ui["hermes-bots"].(map[string]any)
	if !ok || len(bots) != 0 {
		t.Errorf("ui_meta.hermes-bots = %#v, want {}", ui["hermes-bots"])
	}

	before, _ := os.ReadFile(p)
	changed, err = hermes.EnsureBotsMarker(p)
	if err != nil {
		t.Fatal(err)
	}
	if changed {
		t.Error("second call: changed = true, want false")
	}
	after, _ := os.ReadFile(p)
	if string(before) != string(after) {
		t.Errorf("second call rewrote the file:\n%s\n---\n%s", before, after)
	}
}

func TestEnsureBotsMarkerKeepsExistingMarkerAndComments(t *testing.T) {
	orig := "# my profile\nname: x # inline\nui_meta:\n  hermes-bots:\n    title: Bob\n"
	p := writeFile(t, orig)
	changed, err := hermes.EnsureBotsMarker(p)
	if err != nil || changed {
		t.Fatalf("EnsureBotsMarker = %v, %v; want false, nil", changed, err)
	}
	if b, _ := os.ReadFile(p); string(b) != orig {
		t.Errorf("file changed:\n%s", b)
	}

	p = writeFile(t, "# keep me\nname: x\nmodel: gpt # also me\n")
	changed, err = hermes.EnsureBotsMarker(p)
	if err != nil || !changed {
		t.Fatalf("EnsureBotsMarker = %v, %v; want true, nil", changed, err)
	}
	b, _ := os.ReadFile(p)
	for _, want := range []string{"# keep me", "# also me", "model: gpt"} {
		if !strings.Contains(string(b), want) {
			t.Errorf("result lost %q:\n%s", want, b)
		}
	}
	if ui, _ := readYAML(t, p)["ui_meta"].(map[string]any); ui == nil || ui["hermes-bots"] == nil {
		t.Errorf("no ui_meta.hermes-bots:\n%s", b)
	}
	if st, _ := os.Stat(p); st.Mode().Perm() != 0o640 {
		t.Errorf("mode = %v, want 0640", st.Mode().Perm())
	}
}

func TestEnsureBotsMarkerCreatesMissingFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), "profile.yaml")
	changed, err := hermes.EnsureBotsMarker(p)
	if err != nil || !changed {
		t.Fatalf("EnsureBotsMarker = %v, %v; want true, nil", changed, err)
	}
	ui, _ := readYAML(t, p)["ui_meta"].(map[string]any)
	if ui == nil || ui["hermes-bots"] == nil {
		t.Errorf("no ui_meta.hermes-bots in created file")
	}
}

func TestEnsureBotsMarkerRefusesNonMappingUIMeta(t *testing.T) {
	orig := "name: x\nui_meta: oops\n"
	p := writeFile(t, orig)
	if _, err := hermes.EnsureBotsMarker(p); err == nil {
		t.Fatal("want an error for a scalar ui_meta")
	}
	if b, _ := os.ReadFile(p); string(b) != orig {
		t.Errorf("file changed:\n%s", b)
	}
}

func TestProfilesListRecorded(t *testing.T) {
	s := fakegw.New(rectest.Path(t, "testdata/recordings/describe.jsonl"))
	defer s.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	got, err := fakeProfiles(s).List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]hermes.AgentInfo{}
	for _, a := range got {
		ids[a.ID] = a
	}
	if _, ok := ids["default"]; !ok || len(got) < 2 {
		t.Fatalf("want the default profile and at least one named profile, got %+v", got)
	}
	if got[0].ID != "default" {
		t.Errorf("first profile = %q, want the default one first", got[0].ID)
	}
	if d := ids["default"]; !strings.HasSuffix(d.ProfileYAML, "/.hermes/profile.yaml") || d.HasBotsMarker {
		t.Errorf("default = %+v", d)
	}
	marked := false
	for _, a := range got[1:] {
		marked = marked || a.HasBotsMarker
		if a.Name == "" {
			t.Errorf("profile without a name: %+v", a)
		}
	}
	if !marked {
		t.Error("want at least one named profile with the bots marker")
	}
}

// fakeProfiles reads profiles through gw.
func fakeProfiles(gw *fakegw.Server) hermes.Profiles {
	return hermes.NewProfiles(func(ctx context.Context, _ hermes.AttachMode) (*hermes.Conn, error) {
		return hermes.Dial(ctx, gw.AttachResult())
	}, 10*time.Second)
}

// profilesGateway is a fake gateway with three synthetic profiles: default
// (no marker), bob (a look that needs normalising, plus a key Hermelien
// does not know) and ann (a valid look). Every profile has a 512×512 PNG.
func profilesGateway(t *testing.T) *fakegw.Server {
	t.Helper()
	pic := append([]byte("\x89PNG\r\n\x1a\n\x00\x00\x00\x0dIHDR"), 0, 0, 2, 0, 0, 0, 2, 0)
	calls := []struct {
		method string
		result any
	}{
		{"profiles.list", map[string]any{"profiles": []map[string]any{
			{"name": "bob", "path": "/h/.hermes/profiles/bob", "display_name": "Bob", "description": "builds",
				"ui_meta":           map[string]any{"hermes-bots": map[string]any{"title": " Builder", "color": "red", "shape": "blob", "extra": 1}},
				"ui_meta_revisions": map[string]int{"hermes-bots": 7}},
			{"name": "default", "path": "/h/.hermes", "is_default": true, "ui_meta": map[string]any{}},
			{"name": "ann", "path": "/h/.hermes/profiles/ann",
				"ui_meta": map[string]any{"hermes-bots": map[string]any{"title": "Ann", "color": "#123456", "shape": "circle"}}},
		}}},
		{"profiles.get_asset", map[string]any{"found": true, "mime": "image/png",
			"data": "data:image/png;base64," + base64.StdEncoding.EncodeToString(pic)}},
		{"profiles.describe", map[string]any{"description": "builds", "soul": "be kind"}},
		{"profiles.configure", map[string]any{"ok": true, "applied": map[string]any{}}},
	}
	var b strings.Builder
	enc := json.NewEncoder(&b)
	for i, c := range calls {
		id := i + 1
		_ = enc.Encode(map[string]any{"dir": "out", "conn": 1, "frame": map[string]any{"jsonrpc": "2.0", "id": id, "method": c.method, "params": map[string]any{}}})
		_ = enc.Encode(map[string]any{"dir": "in", "conn": 1, "frame": map[string]any{"jsonrpc": "2.0", "id": id, "result": c.result}})
	}
	p := filepath.Join(t.TempDir(), "profiles.jsonl")
	if err := os.WriteFile(p, []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	gw := fakegw.New(p)
	t.Cleanup(gw.Close)
	return gw
}

// requested lists the params of every request for method.
func requested(gw *fakegw.Server, method string) []map[string]any {
	var out []map[string]any
	for _, f := range gw.Requests() {
		if f.Method == method {
			var p map[string]any
			_ = json.Unmarshal(f.Params, &p)
			out = append(out, p)
		}
	}
	return out
}

func TestProfilesLookReadsOnlyTheRequestedProfile(t *testing.T) {
	gw := profilesGateway(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	l, err := fakeProfiles(gw).Look(ctx, "ann")
	if err != nil {
		t.Fatal(err)
	}
	if l.Name != "ann" || l.Title != "Ann" || l.Color != "#123456" || l.Shape != "circle" {
		t.Errorf("look = %+v", l)
	}
	if l.Avatar == nil || l.AvatarMIME != "image/png" {
		t.Errorf("avatar = %d bytes, %q; want the picture", len(l.Avatar), l.AvatarMIME)
	}
	assets := requested(gw, "profiles.get_asset")
	if len(assets) != 1 || assets[0]["name"] != "ann" {
		t.Errorf("get_asset requests = %v, want one for ann", assets)
	}
	if _, err := fakeProfiles(gw).Look(ctx, "nobody"); err == nil {
		t.Error("Look of an unknown profile: want an error")
	}
}

func TestProfilesListAndGetAgreeOnTheLook(t *testing.T) {
	gw := profilesGateway(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	p := fakeProfiles(gw)
	list, err := p.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 3 || list[0].ID != "default" {
		t.Fatalf("list = %+v, want three profiles, default first", list)
	}
	for _, a := range list {
		st, err := p.Get(ctx, a.ID)
		if err != nil {
			t.Fatal(err)
		}
		if st.Title != a.Title || st.Color != a.Color || st.Shape != a.Shape {
			t.Errorf("%s: Get look (%q %q %q) != List look (%q %q %q)", a.ID, st.Title, st.Color, st.Shape, a.Title, a.Color, a.Shape)
		}
		if !st.Picture || st.Soul != "be kind" {
			t.Errorf("%s: settings = %+v", a.ID, st)
		}
		l, err := p.Look(ctx, a.ID)
		if err != nil {
			t.Fatal(err)
		}
		if l.Name != a.Name || l.Title != a.Title || l.Color != a.Color || l.Shape != a.Shape {
			t.Errorf("%s: Look %+v != List %+v", a.ID, l, a.BotLook)
		}
	}
	byID := map[string]hermes.AgentInfo{}
	for _, a := range list {
		byID[a.ID] = a
	}
	if b := byID["bob"]; b.Name != "Bob" || b.Title != " Builder" || b.Color != "" || b.Shape != "" || !b.HasBotsMarker || b.Description != "builds" {
		t.Errorf("bob = %+v, want an unsupported color and shape dropped", b)
	}
	if d := byID["default"]; d.Name != "default" || d.HasBotsMarker || d.ProfileYAML != "/h/.hermes/profile.yaml" {
		t.Errorf("default = %+v", d)
	}
	if n := len(requested(gw, "profiles.get_asset")); n != 6 {
		t.Errorf("get_asset requests = %d, want one per Get and Look (List reads no pictures)", n)
	}
}

func TestProfilesUpdateMergesTheLook(t *testing.T) {
	gw := profilesGateway(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	title, color := "New", "#fff"
	if err := fakeProfiles(gw).Update(ctx, "bob", hermes.BotUpdate{Title: &title, Color: &color}); err != nil {
		t.Fatal(err)
	}
	got := requested(gw, "profiles.configure")
	if len(got) != 1 {
		t.Fatalf("configure requests = %v", got)
	}
	want := map[string]any{
		"name": "bob",
		"ui_meta": map[string]any{"hermes-bots": map[string]any{
			"title": "New", "color": "#fff", "shape": "blob", "extra": float64(1), "custom": true}},
		"ui_meta_expected_revisions": map[string]any{"hermes-bots": float64(7)},
	}
	if !reflect.DeepEqual(got[0], want) {
		t.Errorf("configure params = %v\nwant %v", got[0], want)
	}
}

func TestProfilesUpdateSendsEmptyDescriptionAndSoul(t *testing.T) {
	gw := profilesGateway(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	empty := ""
	if err := fakeProfiles(gw).Update(ctx, "bob", hermes.BotUpdate{Description: &empty, Soul: &empty}); err != nil {
		t.Fatal(err)
	}
	got := requested(gw, "profiles.configure")
	if len(got) != 1 {
		t.Fatalf("configure requests = %v", got)
	}
	want := map[string]any{"name": "bob", "description": "", "soul": ""}
	if !reflect.DeepEqual(got[0], want) {
		t.Errorf("configure params = %v\nwant %v (cleared, not left out)", got[0], want)
	}
}
