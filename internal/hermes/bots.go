package hermes

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
)

// Bot settings: what Hermes Desktop's bot editor edits, read and written over
// the gateway (profiles.list / describe / configure / set_asset). The look
// (title, color, shape) lives in profile.yaml's ui_meta["hermes-bots"], which
// Desktop shares; writes merge into it (keeping keys this package does not
// know) with Hermes's per-key compare-and-swap, so a concurrent Desktop edit
// is never silently overwritten.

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

// Bots edits bot settings through the local Hermes gateway.
type Bots struct {
	HermesBin string
}

func (b Bots) with(ctx context.Context, fn func(c *Conn) error) error {
	ar, err := Attach(ctx, b.HermesBin, "default", AttachDiscover)
	if err != nil {
		return err
	}
	c, err := Dial(ctx, ar)
	if err != nil {
		return err
	}
	defer c.Close()
	return fn(c)
}

type rawProfile struct {
	Name        string                     `json:"name"`
	UIMeta      map[string]json.RawMessage `json:"ui_meta"`
	Revisions   map[string]int             `json:"ui_meta_revisions"`
	Description string                     `json:"description"`
}

// botsMeta reads a profile's ui_meta["hermes-bots"] (all keys) and its revision.
func botsMeta(ctx context.Context, c *Conn, profile string) (map[string]any, int, error) {
	var res struct {
		Profiles []rawProfile `json:"profiles"`
	}
	if err := c.Call(ctx, "profiles.list", nil, &res); err != nil {
		return nil, 0, fmt.Errorf("profiles.list: %w", err)
	}
	for _, p := range res.Profiles {
		if p.Name != profile {
			continue
		}
		meta := map[string]any{}
		if raw, ok := p.UIMeta[botsMarkerKey]; ok {
			_ = json.Unmarshal(raw, &meta)
		}
		return meta, p.Revisions[botsMarkerKey], nil
	}
	return nil, 0, fmt.Errorf("no hermes profile %q", profile)
}

// Get reads a bot's settings.
func (b Bots) Get(ctx context.Context, profile string) (BotSettings, error) {
	var out BotSettings
	err := b.with(ctx, func(c *Conn) error {
		meta, _, err := botsMeta(ctx, c, profile)
		if err != nil {
			return err
		}
		str := func(k string) string { s, _ := meta[k].(string); return s }
		out.Title, out.Color, out.Shape = str("title"), plainColor(str("color")), str("shape")
		if !knownShape(out.Shape) {
			out.Shape = ""
		}
		var d struct {
			Description string `json:"description"`
			Soul        string `json:"soul"`
		}
		if err := c.Call(ctx, "profiles.describe", map[string]any{"name": profile}, &d); err != nil {
			return fmt.Errorf("profiles.describe: %w", err)
		}
		out.Description, out.Soul = d.Description, d.Soul
		data, _, err := AvatarVia(ctx, c, profile)
		out.Picture = err == nil && data != nil && !IsFaceRaster(data)
		return nil
	})
	return out, err
}

// Update applies an update. Look fields merge into ui_meta["hermes-bots"]
// (marking it customized, as Desktop's editor does).
func (b Bots) Update(ctx context.Context, profile string, u BotUpdate) error {
	if err := u.Validate(); err != nil {
		return err
	}
	return b.with(ctx, func(c *Conn) error {
		params := map[string]any{"name": profile}
		if u.Title != nil || u.Color != nil || u.Shape != nil {
			meta, rev, err := botsMeta(ctx, c, profile)
			if err != nil {
				return err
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
			params["ui_meta"] = map[string]any{botsMarkerKey: meta}
			params["ui_meta_expected_revisions"] = map[string]int{botsMarkerKey: rev}
		}
		if u.Description != nil {
			params["description"] = strings.TrimSpace(*u.Description)
		}
		if u.Soul != nil {
			params["soul"] = *u.Soul
		}
		if len(params) == 1 {
			return nil
		}
		var res struct {
			OK      bool `json:"ok"`
			Applied struct {
				Conflicts map[string]json.RawMessage `json:"ui_meta_conflicts"`
			} `json:"applied"`
		}
		if err := c.Call(ctx, "profiles.configure", params, &res); err != nil {
			return fmt.Errorf("profiles.configure: %w", err)
		}
		if len(res.Applied.Conflicts) > 0 {
			return ErrConflict
		}
		if !res.OK {
			return errors.New("profiles.configure: hermes could not save every setting")
		}
		return nil
	})
}

// SetPicture stores the bot's picture (PNG, JPEG or WebP); nil data removes it.
func (b Bots) SetPicture(ctx context.Context, profile string, data []byte) error {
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
	return b.with(ctx, func(c *Conn) error {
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
		meta, rev, err := botsMeta(ctx, c, profile)
		if err != nil {
			return err
		}
		meta["custom"] = true
		if data == nil {
			delete(meta, "imageKind")
		} else {
			meta["imageKind"] = "photo"
		}
		return c.Call(ctx, "profiles.configure", map[string]any{
			"name":                       profile,
			"ui_meta":                    map[string]any{botsMarkerKey: meta},
			"ui_meta_expected_revisions": map[string]int{botsMarkerKey: rev},
		}, nil)
	})
}
