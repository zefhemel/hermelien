package hermes_test

import (
	"context"
	"os"
	"path/filepath"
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

func TestListProfilesVia(t *testing.T) {
	s := fakegw.New(rectest.Path(t, "testdata/recordings/describe.jsonl"))
	defer s.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	c, err := hermes.Dial(ctx, s.AttachResult())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	got, err := hermes.ListProfilesVia(ctx, c)
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]hermes.AgentInfo{}
	for _, a := range got {
		ids[a.ID] = a
	}
	for _, want := range []string{"default", "fixlex", "github-actions-fixer", "maintenance"} {
		if _, ok := ids[want]; !ok {
			t.Errorf("missing profile %q in %+v", want, got)
		}
	}
	if got[0].ID != "default" {
		t.Errorf("first profile = %q, want the default one first", got[0].ID)
	}
	if d := ids["maintenance"]; !strings.Contains(d.Description, "vitals") || d.Name != "maintenance" {
		t.Errorf("maintenance = %+v", d)
	}
	if d := ids["default"]; d.ProfileYAML != "/Users/zef/.hermes/profile.yaml" {
		t.Errorf("default ProfileYAML = %q", d.ProfileYAML)
	}
	if !ids["fixlex"].HasBotsMarker || ids["default"].HasBotsMarker {
		t.Errorf("HasBotsMarker: fixlex=%v default=%v", ids["fixlex"].HasBotsMarker, ids["default"].HasBotsMarker)
	}
}
