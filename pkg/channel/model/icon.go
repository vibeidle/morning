package model

import (
	"bytes"
	"cmp"
	"encoding/json/v2"
	"fmt"
	"regexp"
	"strings"

	"github.com/vibeidle/morning/pkg/errors"
)

const (
	// MaxChannelIconPathBytes is the maximum allowed byte length of a single SVG path data string.
	MaxChannelIconPathBytes = 2048
)

var (
	channelIconSVGPathPattern = regexp.MustCompile(`^[MmLlHhVvCcSsQqTtAaZz0-9.,+\-\s]+$`)
	channelIconViewBoxPattern = regexp.MustCompile(`^-?\d+(?:\.\d+)?\s+-?\d+(?:\.\d+)?\s+\d+(?:\.\d+)?\s+\d+(?:\.\d+)?$`)
	channelIconLucidePattern  = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,48}$`)
)

// ChannelIcon declares either a validated Lucide icon name (JSON string)
// or a sanitized single-path SVG specification (JSON object {path, viewBox?, mode?}).
type ChannelIcon struct {
	Name    string
	Path    string
	ViewBox string
	Mode    string
}

type channelIconObject struct {
	Path    string `json:"path"`
	ViewBox string `json:"viewBox,omitempty"`
	Mode    string `json:"mode,omitempty"`
}

// UnmarshalJSON decodes either a string Lucide icon name or an object {path, viewBox?, mode?}.
func (i *ChannelIcon) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return fmt.Errorf("empty channel icon")
	}
	switch trimmed[0] {
	case '"':
		var name string
		if err := json.Unmarshal(trimmed, &name); err != nil {
			return err
		}
		*i = ChannelIcon{Name: name}
		return nil
	case '{':
		var obj channelIconObject
		if err := json.Unmarshal(trimmed, &obj, json.RejectUnknownMembers(true)); err != nil {
			return err
		}
		*i = ChannelIcon{Path: obj.Path, ViewBox: obj.ViewBox, Mode: obj.Mode}
		return nil
	default:
		return fmt.Errorf("channel icon must be a string or an SVG path object")
	}
}

// MarshalJSON encodes string Lucide names as strings and SVG specs as objects.
func (i ChannelIcon) MarshalJSON() ([]byte, error) {
	if i.Name != "" && i.Path == "" {
		return json.Marshal(i.Name)
	}
	return json.Marshal(channelIconObject{Path: i.Path, ViewBox: i.ViewBox, Mode: i.Mode})
}

// Validate checks that the icon is either nil, a valid kebab-case Lucide icon name,
// or a strictly sanitized single-path SVG specification.
func (i *ChannelIcon) Validate() error {
	if i == nil {
		return nil
	}
	if i.Name != "" {
		if i.Path != "" || i.ViewBox != "" || i.Mode != "" {
			return errors.ErrInvalidArgument.New("Channel icon cannot mix name and SVG path fields.")
		}
		if !channelIconLucidePattern.MatchString(i.Name) {
			return errors.ErrInvalidArgument.New("Invalid Lucide icon name: " + i.Name)
		}
		return nil
	}
	if strings.TrimSpace(i.Path) == "" || len(i.Path) > MaxChannelIconPathBytes || !channelIconSVGPathPattern.MatchString(i.Path) {
		return errors.ErrInvalidArgument.New("Invalid SVG icon path.")
	}
	if i.ViewBox != "" && !channelIconViewBoxPattern.MatchString(i.ViewBox) {
		return errors.ErrInvalidArgument.New("Invalid SVG icon viewBox.")
	}
	if i.Mode != "" && i.Mode != "stroke" && i.Mode != "fill" {
		return errors.ErrInvalidArgument.New("SVG icon mode must be stroke or fill.")
	}
	return nil
}

// Normalized returns a copy with default viewBox ("0 0 24 24") and mode ("stroke") applied for SVG icons.
func (i *ChannelIcon) Normalized() *ChannelIcon {
	if i == nil {
		return nil
	}
	if i.Name != "" && i.Path == "" {
		return &ChannelIcon{Name: i.Name}
	}
	return &ChannelIcon{
		Path:    i.Path,
		ViewBox: cmp.Or(i.ViewBox, "0 0 24 24"),
		Mode:    cmp.Or(i.Mode, "stroke"),
	}
}
