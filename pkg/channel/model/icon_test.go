package model

import (
	"encoding/json/v2"
	"strings"
	"testing"

	"github.com/vibeidle/morning/pkg/errors"
)

func TestChannelIconJSONAndValidation(t *testing.T) {
	t.Parallel()

	t.Run("valid lucide icon round-trip", func(t *testing.T) {
		var icon ChannelIcon
		if err := json.Unmarshal([]byte(`"sparkles"`), &icon); err != nil {
			t.Fatalf("unmarshal lucide: %v", err)
		}
		if err := icon.Validate(); err != nil {
			t.Fatalf("validate lucide: %v", err)
		}
		norm := icon.Normalized()
		if norm == nil || norm.Name != "sparkles" || norm.Path != "" {
			t.Fatalf("unexpected normalized lucide: %+v", norm)
		}
		raw, err := json.Marshal(norm)
		if err != nil || string(raw) != `"sparkles"` {
			t.Fatalf("marshal lucide = %s err=%v", raw, err)
		}
	})

	t.Run("valid svg path defaults and fill mode", func(t *testing.T) {
		var icon ChannelIcon
		if err := json.Unmarshal([]byte(`{"path":"M4 12h16M12 4v16"}`), &icon); err != nil {
			t.Fatalf("unmarshal svg: %v", err)
		}
		if err := icon.Validate(); err != nil {
			t.Fatalf("validate svg: %v", err)
		}
		norm := icon.Normalized()
		if norm.Path != "M4 12h16M12 4v16" || norm.ViewBox != "0 0 24 24" || norm.Mode != "stroke" {
			t.Fatalf("unexpected normalized svg: %+v", norm)
		}

		var fillIcon ChannelIcon
		if err := json.Unmarshal([]byte(`{"path":"M0 0h24v24H0z","viewBox":"0 0 32 32","mode":"fill"}`), &fillIcon); err != nil {
			t.Fatalf("unmarshal fill svg: %v", err)
		}
		if err := fillIcon.Validate(); err != nil {
			t.Fatalf("validate fill svg: %v", err)
		}
		raw, err := json.Marshal(fillIcon.Normalized())
		if err != nil || !strings.Contains(string(raw), `"mode":"fill"`) || !strings.Contains(string(raw), `"viewBox":"0 0 32 32"`) {
			t.Fatalf("marshal fill svg = %s err=%v", raw, err)
		}
	})

	t.Run("nil icon is valid", func(t *testing.T) {
		var nilIcon *ChannelIcon
		if err := nilIcon.Validate(); err != nil {
			t.Fatalf("nil icon should validate: %v", err)
		}
		if nilIcon.Normalized() != nil {
			t.Fatal("nil icon Normalized should be nil")
		}
	})

	t.Run("rejects invalid icon values and xss payloads", func(t *testing.T) {
		invalid := []*ChannelIcon{
			{},
			{Name: "Bad_Icon!"},
			{Name: "-leading-dash"},
			{Name: strings.Repeat("a", 50)},
			{Name: "sparkles", Path: "M0 0L10 10"},
			{Path: `M0 0"><script>alert(1)</script>`},
			{Path: "M0 0; javascript:alert(1)"},
			{Path: "   "},
			{Path: "M" + strings.Repeat("0", MaxChannelIconPathBytes)},
			{Path: "M0 0L10 10", ViewBox: "0 0 24"},
			{Path: "M0 0L10 10", ViewBox: "0 0 24 24 onload=alert(1)"},
			{Path: "M0 0L10 10", Mode: "both"},
		}
		for idx, icon := range invalid {
			err := icon.Validate()
			if !errors.Is(err, errors.ErrInvalidArgument) {
				t.Errorf("case %d (%+v): got err=%v, want ErrInvalidArgument", idx, icon, err)
			}
		}
	})

	t.Run("rejects unknown object members and non-string-or-object json", func(t *testing.T) {
		for _, raw := range []string{
			`123`,
			`true`,
			`[]`,
			`{"path":"M0 0L10 10","extra":"bad"}`,
		} {
			var icon ChannelIcon
			if err := json.Unmarshal([]byte(raw), &icon); err == nil {
				t.Errorf("expected unmarshal error for %s, got %+v", raw, icon)
			}
		}
	})

	t.Run("omits icon when nil in protocol structs", func(t *testing.T) {
		regRaw, err := json.Marshal(RegisterReq{ProtocolVersion: 1, Finger: "f", ChannelType: "demo", AccountID: "a"})
		if err != nil || strings.Contains(string(regRaw), `"icon"`) {
			t.Fatalf("RegisterReq without icon should omit icon: %s err=%v", regRaw, err)
		}
		infoRaw, err := json.Marshal(ChannelInfo{})
		if err != nil || string(infoRaw) != `{}` {
			t.Fatalf("empty ChannelInfo = %s err=%v", infoRaw, err)
		}
	})
}
