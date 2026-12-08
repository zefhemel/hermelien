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
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// Profiles: the install's Hermes profiles as Hermelien agents, and what
// Hermes Desktop's bot editor edits, read and written over the gateway
// (profiles.list / describe / configure / get_asset / set_asset). The look
// (title, color, shape) lives in profile.yaml's ui_meta["hermes-bots"], which
// Desktop shares; writes merge into it (keeping keys this package does not
// know) with Hermes's per-key compare-and-swap, so a concurrent Desktop edit
// is never silently overwritten.

// botsMarkerKey is the ui_meta key that Hermes Desktop's hermes-bots plugin
// uses to mark agent profiles; at least one profile must carry it for Desktop
// to show agents and their Bot Chats.
const botsMarkerKey = "hermes-bots"

// BotLook is how a profile shows itself: its header and picture.
type BotLook struct {
	Name  string // display name (falls back to the profile name)
	Title string // ui_meta.hermes-bots.title, if any
	Color string // ui_meta.hermes-bots.color, if it is a plain CSS color
	Shape string // ui_meta.hermes-bots.shape, if it is one of Shapes
	// Avatar is the profile's picture (profiles.get_asset), nil when it has
	// none or only a raster of its drawn face (see IsFaceRaster). Only Look
	// reads it.
	Avatar     []byte
	AvatarMIME string
}

// AgentInfo describes one Hermes profile as a Hermelien agent.
type AgentInfo struct {
	ID string // profile name, e.g. "default"
	BotLook
	Description string

	// ProfileYAML is where this profile's profile.yaml lives (it may not exist
	// yet: the default profile's home is ~/.hermes itself).
	ProfileYAML string
	// HasBotsMarker reports whether the profile carries ui_meta.hermes-bots.
	HasBotsMarker bool
}

// BotSettings is a bot's editable settings.
type BotSettings struct {
	Title       string `json:"title"`
	Color       string `json:"color"`
	Shape       string `json:"shape"`
	Description string `json:"description"`
	// Soul is the bot's persona (SOUL.md).
	Soul string `json:"soul"`
	// Picture reports whether the bot has an uploaded picture (not a face snapshot).
	Picture bool `json:"picture"`
}

// BotUpdate changes some settings; nil fields stay as they are.
type BotUpdate struct {
	Title       *string `json:"title"`
	Color       *string `json:"color"`
	Shape       *string `json:"shape"`
	Description *string `json:"description"`
	Soul        *string `json:"soul"`
}

// Limits on what a client may write.
const (
	MaxTitle       = 60
	MaxDescription = 500
	MaxSoul        = 64 << 10
	MaxPicture     = 4 << 20
)

// Shapes a bot's face can take (Hermes Desktop understands these names).
var Shapes = []string{"squircle", "circle", "pill", "hexagon", "cloud", "drop"}

// ErrInvalid marks a rejected update (bad value); ErrConflict a concurrent edit.
var (
	ErrInvalid  = errors.New("invalid bot setting")
	ErrConflict = errors.New("the bot was changed elsewhere; try again")
)

// Validate checks an update's values.
func (u BotUpdate) Validate() error {
	if u.Title != nil && (strings.TrimSpace(*u.Title) == "" || len([]rune(*u.Title)) > MaxTitle) {
		return fmt.Errorf("%w: a name needs 1 to %d characters", ErrInvalid, MaxTitle)
	}
	if u.Color != nil && *u.Color != "" && plainColor(*u.Color) == "" {
		return fmt.Errorf("%w: unsupported color %q", ErrInvalid, *u.Color)
	}
	if u.Shape != nil && *u.Shape != "" && !knownShape(*u.Shape) {
		return fmt.Errorf("%w: unknown shape %q", ErrInvalid, *u.Shape)
	}
	if u.Description != nil && len([]rune(*u.Description)) > MaxDescription {
		return fmt.Errorf("%w: the description is too long", ErrInvalid)
	}
	if u.Soul != nil && len(*u.Soul) > MaxSoul {
		return fmt.Errorf("%w: the personality is too long", ErrInvalid)
	}
	return nil
}

func knownShape(s string) bool {
	for _, k := range Shapes {
		if k == s {
			return true
		}
	}
	return false
}

// Profiles reads and edits the install's profiles through the gateway. Each
// call attaches with dial (to the default profile's gateway, without
// starting one) and closes the connection when done.
type Profiles struct {
	dial    DialFunc
	timeout time.Duration
}

// NewProfiles returns Profiles that dial with dial; timeout (if positive)
// bounds each call.
func NewProfiles(dial DialFunc, timeout time.Duration) Profiles {
	return Profiles{dial: dial, timeout: timeout}
}

// withConn runs fn on a fresh gateway connection.
func (p Profiles) withConn(ctx context.Context, fn func(ctx context.Context, c *Conn) error) error {
	if p.timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, p.timeout)
		defer cancel()
	}
	c, err := p.dial(ctx, AttachDiscover)
	if err != nil {
		return err
	}
	defer c.Close()
	return fn(ctx, c)
}

// profileRecord is one profile as profiles.list reports it.
type profileRecord struct {
	Name        string                     `json:"name"`
	Path        string                     `json:"path"`
	IsDefault   bool                       `json:"is_default"`
	Description string                     `json:"description"`
	DisplayName string                     `json:"display_name"`
	UIMeta      map[string]json.RawMessage `json:"ui_meta"`
	Revisions   map[string]int             `json:"ui_meta_revisions"`
}

// botsMeta is the record's ui_meta["hermes-bots"] (all keys; nil without
// the marker) and its revision. It is the only parser of that key.
func (r profileRecord) botsMeta() (map[string]any, int) {
	raw, ok := r.UIMeta[botsMarkerKey]
	if !ok {
		return nil, r.Revisions[botsMarkerKey]
	}
	meta := map[string]any{}
	_ = json.Unmarshal(raw, &meta)
	if meta == nil { // a JSON null marker
		meta = map[string]any{}
	}
	return meta, r.Revisions[botsMarkerKey]
}

// look is the record's look without the picture: unsupported colors and
// shapes are dropped.
func (r profileRecord) look() BotLook {
	l := BotLook{Name: r.DisplayName}
	if l.Name == "" {
		l.Name = r.Name
	}
	meta, _ := r.botsMeta()
	str := func(k string) string { s, _ := meta[k].(string); return s }
	l.Title, l.Color = str("title"), plainColor(str("color"))
	if s := str("shape"); knownShape(s) {
		l.Shape = s
	}
	return l
}

func (r profileRecord) info() AgentInfo {
	info := AgentInfo{ID: r.Name, BotLook: r.look(), Description: r.Description}
	if r.Path != "" {
		info.ProfileYAML = filepath.Join(r.Path, "profile.yaml")
	}
	_, info.HasBotsMarker = r.UIMeta[botsMarkerKey]
	return info
}

// records lists the profiles (profiles.list).
func records(ctx context.Context, c *Conn) ([]profileRecord, error) {
	var res struct {
		Profiles []profileRecord `json:"profiles"`
	}
	if err := c.Call(ctx, "profiles.list", nil, &res); err != nil {
		return nil, fmt.Errorf("profiles.list: %w", err)
	}
	return res.Profiles, nil
}

// record finds one profile in profiles.list.
func record(ctx context.Context, c *Conn, profile string) (profileRecord, error) {
	rs, err := records(ctx, c)
	if err != nil {
		return profileRecord{}, err
	}
	for _, r := range rs {
		if r.Name == profile {
			return r, nil
		}
	}
	return profileRecord{}, fmt.Errorf("no hermes profile %q", profile)
}

// List lists the install's profiles, the default one first. Their looks
// carry no picture (Look reads it).
func (p Profiles) List(ctx context.Context) ([]AgentInfo, error) {
	var out []AgentInfo
	err := p.withConn(ctx, func(ctx context.Context, c *Conn) error {
		rs, err := records(ctx, c)
		if err != nil {
			return err
		}
		sort.SliceStable(rs, func(i, j int) bool { return rs[i].IsDefault && !rs[j].IsDefault })
		for _, r := range rs {
			if r.Name != "" {
				out = append(out, r.info())
			}
		}
		return nil
	})
	return out, err
}

// Look reads one profile's look, with its picture.
func (p Profiles) Look(ctx context.Context, profile string) (BotLook, error) {
	var l BotLook
	err := p.withConn(ctx, func(ctx context.Context, c *Conn) error {
		r, err := record(ctx, c, profile)
		if err != nil {
			return err
		}
		l = r.look()
		if data, mime, err := asset(ctx, c, profile); err == nil && data != nil && !IsFaceRaster(data) {
			l.Avatar, l.AvatarMIME = data, mime
		}
		return nil
	})
	return l, err
}

// Get reads a bot's settings.
func (p Profiles) Get(ctx context.Context, profile string) (BotSettings, error) {
	var out BotSettings
	err := p.withConn(ctx, func(ctx context.Context, c *Conn) error {
		r, err := record(ctx, c, profile)
		if err != nil {
			return err
		}
		l := r.look()
		out.Title, out.Color, out.Shape = l.Title, l.Color, l.Shape
		if out.Description, out.Soul, err = describe(ctx, c, profile); err != nil {
			return err
		}
		data, _, err := asset(ctx, c, profile)
		out.Picture = err == nil && data != nil && !IsFaceRaster(data)
		return nil
	})
	return out, err
}

// configureParams are profiles.configure's parameters; nil fields are left
// out.
type configureParams struct {
	Name              string         `json:"name"`
	UIMeta            map[string]any `json:"ui_meta,omitempty"`
	ExpectedRevisions map[string]int `json:"ui_meta_expected_revisions,omitempty"`
	Description       *string        `json:"description,omitempty"`
	Soul              *string        `json:"soul,omitempty"`
}

// withBotsMeta sets the hermes-bots ui_meta to write, guarded by the
// revision it was read at.
func (cp *configureParams) withBotsMeta(meta map[string]any, rev int) {
	cp.UIMeta = map[string]any{botsMarkerKey: meta}
	cp.ExpectedRevisions = map[string]int{botsMarkerKey: rev}
}

// configure calls profiles.configure; a ui_meta conflict is ErrConflict.
func configure(ctx context.Context, c *Conn, cp configureParams) error {
	var res struct {
		OK      bool `json:"ok"`
		Applied struct {
			Conflicts map[string]json.RawMessage `json:"ui_meta_conflicts"`
		} `json:"applied"`
	}
	if err := c.Call(ctx, "profiles.configure", cp, &res); err != nil {
		return fmt.Errorf("profiles.configure: %w", err)
	}
	if len(res.Applied.Conflicts) > 0 {
		return ErrConflict
	}
	if !res.OK {
		return errors.New("profiles.configure: hermes could not save every setting")
	}
	return nil
}

// describe reads a profile's description and soul (profiles.describe).
func describe(ctx context.Context, c *Conn, profile string) (description, soul string, err error) {
	var d struct {
		Description string `json:"description"`
		Soul        string `json:"soul"`
	}
	if err := c.Call(ctx, "profiles.describe", map[string]any{"name": profile}, &d); err != nil {
		return "", "", fmt.Errorf("profiles.describe: %w", err)
	}
	return d.Description, d.Soul, nil
}

// asset reads a profile's avatar picture (profiles.get_asset); nil data
// when it has none.
func asset(ctx context.Context, c *Conn, profile string) (data []byte, mime string, err error) {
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

// Update applies an update. Look fields merge into ui_meta["hermes-bots"]
// (marking it customized, as Desktop's editor does).
func (p Profiles) Update(ctx context.Context, profile string, u BotUpdate) error {
	if err := u.Validate(); err != nil {
		return err
	}
	return p.withConn(ctx, func(ctx context.Context, c *Conn) error {
		cp := configureParams{Name: profile}
		if u.Title != nil || u.Color != nil || u.Shape != nil {
			r, err := record(ctx, c, profile)
			if err != nil {
				return err
			}
			meta, rev := r.botsMeta()
			if meta == nil {
				meta = map[string]any{}
			}
			set := func(k string, v *string) {
				if v == nil {
					return
				}
				if *v == "" {
					delete(meta, k)
				} else {
					meta[k] = strings.TrimSpace(*v)
				}
			}
			set("title", u.Title)
			set("color", u.Color)
			set("shape", u.Shape)
			if u.Color != nil || u.Shape != nil {
				meta["custom"] = true
			}
			cp.withBotsMeta(meta, rev)
		}
		if u.Description != nil {
			d := strings.TrimSpace(*u.Description)
			cp.Description = &d
		}
		cp.Soul = u.Soul
		if cp.UIMeta == nil && cp.Description == nil && cp.Soul == nil {
			return nil
		}
		return configure(ctx, c, cp)
	})
}

// SetPicture stores the bot's picture (PNG, JPEG or WebP); nil data removes it.
func (p Profiles) SetPicture(ctx context.Context, profile string, data []byte) error {
	params := map[string]any{"name": profile, "asset": "avatar"}
	if data == nil {
		params["clear"] = true
	} else {
		if len(data) > MaxPicture {
			return fmt.Errorf("%w: the picture is too large", ErrInvalid)
		}
		mime := http.DetectContentType(data)
		switch mime {
		case "image/png", "image/jpeg", "image/webp":
		default:
			return fmt.Errorf("%w: pictures must be PNG, JPEG or WebP", ErrInvalid)
		}
		params["data"] = "data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(data)
	}
	return p.withConn(ctx, func(ctx context.Context, c *Conn) error {
		var res struct {
			OK bool `json:"ok"`
		}
		if err := c.Call(ctx, "profiles.set_asset", params, &res); err != nil {
			return fmt.Errorf("profiles.set_asset: %w", err)
		}
		if !res.OK {
			return errors.New("profiles.set_asset: not saved")
		}
		// Desktop shows the picture once the bot is marked customized as a photo.
		r, err := record(ctx, c, profile)
		if err != nil {
			return err
		}
		meta, rev := r.botsMeta()
		if meta == nil {
			meta = map[string]any{}
		}
		meta["custom"] = true
		if data == nil {
			delete(meta, "imageKind")
		} else {
			meta["imageKind"] = "photo"
		}
		cp := configureParams{Name: profile}
		cp.withBotsMeta(meta, rev)
		return c.Call(ctx, "profiles.configure", cp, nil)
	})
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
