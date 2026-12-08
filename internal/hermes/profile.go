package hermes

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// botsMarkerKey is the ui_meta key that Hermes Desktop's hermes-bots plugin
// uses to mark agent profiles; at least one profile must carry it for Desktop
// to show agents and their Bot Chats.
const botsMarkerKey = "hermes-bots"

// AgentInfo describes one Hermes profile as a Hermelien agent.
type AgentInfo struct {
	ID          string // profile name, e.g. "default"
	Name        string // display name (falls back to ID)
	Title       string // ui_meta.hermes-bots.title, if any
	Description string
	Color       string // ui_meta.hermes-bots.color, if it is a plain CSS color
	Shape       string // ui_meta.hermes-bots.shape, if it is one of Shapes
	// Avatar is the profile's picture (profiles.get_asset), nil when it has
	// none or only a raster of its drawn face (see IsFaceRaster).
	Avatar     []byte
	AvatarMIME string

	// ProfileYAML is where this profile's profile.yaml lives (it may not exist
	// yet: the default profile's home is ~/.hermes itself).
	ProfileYAML string
	// HasBotsMarker reports whether the profile carries ui_meta.hermes-bots.
	HasBotsMarker bool
}

// ListProfiles lists the install's profiles via the gateway (`hermes profile
// list` has no machine-readable output). It attaches to the default profile's
// gateway without starting one.
func ListProfiles(ctx context.Context, hermesBin string) ([]AgentInfo, error) {
	ar, err := Attach(ctx, hermesBin, "default", AttachDiscover)
	if err != nil {
		return nil, err
	}
	c, err := Dial(ctx, ar)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	infos, err := ListProfilesVia(ctx, c)
	if err != nil {
		return nil, err
	}
	for i := range infos {
		data, mime, err := AvatarVia(ctx, c, infos[i].ID)
		if err == nil && data != nil && !IsFaceRaster(data) {
			infos[i].Avatar, infos[i].AvatarMIME = data, mime
		}
	}
	return infos, nil
}

// AvatarVia reads a profile's avatar picture (profiles.get_asset); nil data
// when it has none.
func AvatarVia(ctx context.Context, c *Conn, profile string) (data []byte, mime string, err error) {
	var res struct {
		Found bool   `json:"found"`
		MIME  string `json:"mime"`
		Data  string `json:"data"` // data URL
	}
	if err := c.Call(ctx, "profiles.get_asset", map[string]any{"name": profile, "asset": "avatar"}, &res); err != nil {
		return nil, "", fmt.Errorf("profiles.get_asset: %w", err)
	}
	if !res.Found {
		return nil, "", nil
	}
	_, b64, ok := strings.Cut(res.Data, ";base64,")
	if !ok {
		return nil, "", errors.New("profiles.get_asset: not a base64 data URL")
	}
	data, err = base64.StdEncoding.DecodeString(b64)
	if err != nil {
		return nil, "", fmt.Errorf("profiles.get_asset: %w", err)
	}
	switch res.MIME {
	case "image/png", "image/jpeg", "image/webp":
	default:
		return nil, "", fmt.Errorf("profiles.get_asset: unexpected type %q", res.MIME)
	}
	return data, res.MIME, nil
}

// IsFaceRaster reports whether an avatar is Hermes Desktop's 160×160 PNG
// snapshot of a drawn face (shape, color, eyes) rather than a picture someone
// chose. Clients draw that face themselves, live.
func IsFaceRaster(data []byte) bool {
	if len(data) < 24 || !bytes.HasPrefix(data, []byte("\x89PNG\r\n\x1a\n")) {
		return false
	}
	w := binary.BigEndian.Uint32(data[16:20])
	h := binary.BigEndian.Uint32(data[20:24])
	return w == 160 && h == 160
}

var cssColor = regexp.MustCompile(`^(#[0-9a-fA-F]{3,8}|(rgb|rgba|hsl|hsla)\([0-9.,%/ deg]+\))$`)

// plainColor returns s if it is a plain CSS color (#hex, rgb(), hsl()), else "".
func plainColor(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 40 || !cssColor.MatchString(s) {
		return ""
	}
	return s
}

// ListProfilesVia lists profiles over an open gateway connection
// (profiles.list). The default profile comes first.
func ListProfilesVia(ctx context.Context, c *Conn) ([]AgentInfo, error) {
	var res profilesListResult
	if err := c.Call(ctx, "profiles.list", nil, &res); err != nil {
		return nil, fmt.Errorf("profiles.list: %w", err)
	}
	type ranked struct {
		info AgentInfo
		def  bool
	}
	var rs []ranked
	for _, p := range res.Profiles {
		if p.Name == "" {
			continue
		}
		info := AgentInfo{
			ID:          p.Name,
			Name:        p.DisplayName,
			Description: p.Description,
		}
		if info.Name == "" {
			info.Name = p.Name
		}
		if p.Path != "" {
			info.ProfileYAML = filepath.Join(p.Path, "profile.yaml")
		}
		if raw, ok := p.UIMeta[botsMarkerKey]; ok {
			info.HasBotsMarker = true
			var meta struct {
				Title string `json:"title"`
				Color string `json:"color"`
				Shape string `json:"shape"`
			}
			_ = json.Unmarshal(raw, &meta)
			info.Title = meta.Title
			info.Color = plainColor(meta.Color)
			if knownShape(meta.Shape) {
				info.Shape = meta.Shape
			}
		}
		rs = append(rs, ranked{info, p.IsDefault})
	}
	sort.SliceStable(rs, func(i, j int) bool { return rs[i].def && !rs[j].def })
	out := make([]AgentInfo, len(rs))
	for i, r := range rs {
		out[i] = r.info
	}
	return out, nil
}

// EnsureBotsMarker makes sure the profile.yaml at path carries
// `ui_meta: { hermes-bots: {} }`. It is the only config write Hermelien makes:
// it never touches an existing marker or any other key, keeps comments, and
// creates the file when it does not exist. It reports whether it wrote.
func EnsureBotsMarker(path string) (changed bool, err error) {
	if real, err := filepath.EvalSymlinks(path); err == nil {
		path = real // write through a symlinked profile.yaml, don't replace the link
	}
	data, err := os.ReadFile(path)
	mode := fs.FileMode(0o644)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		data = nil
	case err != nil:
		return false, err
	default:
		if st, err := os.Stat(path); err == nil {
			mode = st.Mode().Perm()
		}
	}

	var doc yaml.Node
	if len(bytes.TrimSpace(data)) > 0 {
		if err := yaml.Unmarshal(data, &doc); err != nil {
			return false, fmt.Errorf("parse %s: %w", path, err)
		}
	}
	if doc.Kind == 0 || len(doc.Content) == 0 {
		doc = yaml.Node{Kind: yaml.DocumentNode, Content: []*yaml.Node{{Kind: yaml.MappingNode, Tag: "!!map"}}}
	}
	if doc.Kind != yaml.DocumentNode || len(doc.Content) != 1 {
		return false, fmt.Errorf("%s: unexpected yaml document", path)
	}
	root := doc.Content[0]
	if root.Kind == yaml.ScalarNode && root.Tag == "!!null" {
		*root = yaml.Node{Kind: yaml.MappingNode, Tag: "!!map", HeadComment: root.HeadComment}
	}
	if root.Kind != yaml.MappingNode {
		return false, fmt.Errorf("%s: top level is not a mapping", path)
	}

	marker := func() []*yaml.Node {
		return []*yaml.Node{
			{Kind: yaml.ScalarNode, Tag: "!!str", Value: botsMarkerKey},
			{Kind: yaml.MappingNode, Tag: "!!map", Style: yaml.FlowStyle},
		}
	}
	uiMeta := mappingValue(root, "ui_meta")
	switch {
	case uiMeta == nil:
		root.Content = append(root.Content,
			&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "ui_meta"},
			&yaml.Node{Kind: yaml.MappingNode, Tag: "!!map", Content: marker()})
	case uiMeta.Kind == yaml.ScalarNode && uiMeta.Tag == "!!null":
		*uiMeta = yaml.Node{Kind: yaml.MappingNode, Tag: "!!map", Content: marker(), LineComment: uiMeta.LineComment}
	case uiMeta.Kind == yaml.MappingNode:
		if mappingValue(uiMeta, botsMarkerKey) != nil {
			return false, nil
		}
		if uiMeta.Style&yaml.FlowStyle != 0 && len(uiMeta.Content) == 0 {
			uiMeta.Style = 0
		}
		uiMeta.Content = append(uiMeta.Content, marker()...)
	default:
		return false, fmt.Errorf("%s: ui_meta is not a mapping; not touching it", path)
	}

	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(&doc); err != nil {
		return false, err
	}
	if err := enc.Close(); err != nil {
		return false, err
	}
	if err := writeFileAtomic(path, buf.Bytes(), mode); err != nil {
		return false, err
	}
	return true, nil
}

// mappingValue returns the value node for key in mapping m, or nil.
func mappingValue(m *yaml.Node, key string) *yaml.Node {
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return m.Content[i+1]
		}
	}
	return nil
}

func writeFileAtomic(path string, data []byte, mode fs.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".profile-*.yaml")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
