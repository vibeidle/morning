package model

import (
	"encoding/json/v2"
	"reflect"
	"testing"
	"time"
)

func TestMessageEstimateItemNoAnonymousEmbedding(t *testing.T) {
	t.Parallel()
	typ := reflect.TypeFor[MessageEstimateItem]()
	for field := range typ.Fields() {
		if field.Anonymous {
			t.Errorf("MessageEstimateItem has anonymous field %s", field.Name)
		}
	}
	start := time.Date(2026, 9, 1, 10, 0, 0, 0, time.UTC)
	item := MessageEstimateItem{Start: start, End: start.Add(time.Hour)}
	item.Messages = 3
	item.TextBytes = 42
	item.Types = map[string]int64{"text": 3}
	raw, err := json.Marshal(item)
	if err != nil {
		t.Fatal(err)
	}
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"start", "end", "messages", "textBytes", "types"} {
		if _, ok := obj[key]; !ok {
			t.Errorf("missing top-level JSON key %q in %s", key, raw)
		}
	}
}
