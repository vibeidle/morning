package model

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/vibeidle/morning/pkg/errors"
)

func TestParseChannelTasksJSONAcceptsValidSnapshots(t *testing.T) {
	t.Parallel()

	items, err := ParseChannelTasksJSON([]byte(`{"items":[]}`))
	if err != nil || len(items) != 0 {
		t.Fatalf("empty snapshot = %+v, %v; want empty slice, nil", items, err)
	}

	raw := `{"items":[
		{
			"id":"t-1",
			"type":"sync",
			"title":"Sync messages",
			"state":"running",
			"progress":{"current":0,"total":0,"unit":"items"},
			"message":"working",
			"startedAt":"2026-11-06T18:00:00+08:00",
			"updatedAt":"2026-11-06T18:05:00+08:00"
		},
		{
			"id":"t-2",
			"type":"index",
			"title":"Index",
			"state":"succeeded",
			"startedAt":"2026-11-06T10:00:00Z",
			"updatedAt":"2026-11-06T10:00:00Z"
		}
	]}`
	items, err = ParseChannelTasksJSON([]byte(raw))
	if err != nil {
		t.Fatalf("valid snapshot rejected: %v", err)
	}
	if len(items) != 2 {
		t.Fatalf("len(items) = %d, want 2", len(items))
	}
	wantStart := time.Date(2026, 11, 6, 10, 0, 0, 0, time.UTC)
	wantUpdate := time.Date(2026, 11, 6, 10, 5, 0, 0, time.UTC)
	if items[0].ID != "t-1" || !items[0].HasProgress || items[0].Current != 0 || !items[0].HasTotal || items[0].Total != 0 || items[0].Unit != "items" || !items[0].StartedAt.Equal(wantStart) || items[0].StartedAt.Location() != time.UTC || !items[0].UpdatedAt.Equal(wantUpdate) {
		t.Fatalf("items[0] = %+v", items[0])
	}
	if items[1].ID != "t-2" || items[1].HasProgress || items[1].HasTotal || items[1].State != "succeeded" {
		t.Fatalf("items[1] = %+v", items[1])
	}
}

func TestParseChannelTasksJSONRejectsInvalidSnapshots(t *testing.T) {
	t.Parallel()

	item := `{"id":"new","type":"rpa","title":"Step","state":"running","progress":{"current":0,"total":0},"startedAt":"2026-11-06T10:00:00Z","updatedAt":"2026-11-06T10:00:00Z"}`
	tooMany := make([]string, MaxChannelTasks+1)
	for i := range tooMany {
		tooMany[i] = strings.Replace(item, `"new"`, fmt.Sprintf(`"id-%d"`, i), 1)
	}

	cases := map[string]string{
		"empty":              ``,
		"null":               `null`,
		"array":              `[]`,
		"missing items":      `{}`,
		"null items":         `{"items":null}`,
		"null item":          `{"items":[null]}`,
		"unknown field":      `{"channelID":"ch_1","items":[]}`,
		"duplicate key":      `{"items":[],"items":[]}`,
		"trailing value":     `{"items":[]} {}`,
		"oversize":           `{"items":[]}` + strings.Repeat(" ", MaxChannelTaskBodyBytes),
		"too many items":     `{"items":[` + strings.Join(tooMany, ",") + `]}`,
		"duplicate id":       `{"items":[` + item + `,` + item + `]}`,
		"invalid state":      `{"items":[` + strings.Replace(item, `"running"`, `"unknown"`, 1) + `]}`,
		"blank id":           `{"items":[` + strings.Replace(item, `"new"`, `"   "`, 1) + `]}`,
		"nul byte in title":  `{"items":[` + strings.Replace(item, `"Step"`, `"a\u0000b"`, 1) + `]}`,
		"long id":            `{"items":[` + strings.Replace(item, `"new"`, `"`+strings.Repeat("x", 129)+`"`, 1) + `]}`,
		"long type":          `{"items":[` + strings.Replace(item, `"rpa"`, `"`+strings.Repeat("x", 65)+`"`, 1) + `]}`,
		"long title":         `{"items":[` + strings.Replace(item, `"Step"`, `"`+strings.Repeat("x", 257)+`"`, 1) + `]}`,
		"long message":       `{"items":[` + strings.Replace(item, `"state":"running"`, `"state":"running","message":"`+strings.Repeat("x", 1025)+`"`, 1) + `]}`,
		"missing startedAt":  `{"items":[{"id":"a","type":"rpa","title":"Step","state":"running","updatedAt":"2026-11-06T10:00:00Z"}]}`,
		"missing updatedAt":  `{"items":[{"id":"a","type":"rpa","title":"Step","state":"running","startedAt":"2026-11-06T10:00:00Z"}]}`,
		"unordered times":    `{"items":[` + strings.Replace(item, `"updatedAt":"2026-11-06T10:00:00Z"`, `"updatedAt":"2026-11-06T09:59:59Z"`, 1) + `]}`,
		"missing current":    `{"items":[` + strings.Replace(item, `"current":0,`, "", 1) + `]}`,
		"negative current":   `{"items":[` + strings.Replace(item, `"current":0`, `"current":-1`, 1) + `]}`,
		"negative total":     `{"items":[` + strings.Replace(item, `"total":0`, `"total":-1`, 1) + `]}`,
		"long progress unit": `{"items":[` + strings.Replace(item, `"total":0`, `"total":0,"unit":"`+strings.Repeat("u", 33)+`"`, 1) + `]}`,
	}

	for name, raw := range cases {
		if got, err := ParseChannelTasksJSON([]byte(raw)); err == nil || !errors.Is(err, errors.ErrInvalidArgument) {
			t.Errorf("%s: got (%+v, %v), want ErrInvalidArgument", name, got, err)
		}
	}
}
