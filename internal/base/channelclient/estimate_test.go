package channelclient

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"

	"github.com/vibeidle/morning/pkg/errors"
)

func TestEstimateToolDeclaration(t *testing.T) {
	t.Parallel()
	spec, schema, err := CompileTool(ToolSpec{Name: ToolMessageEstimate, ReadOnly: false, Stream: true, TimeoutSeconds: 90, InputSchema: jsontext.Value(`{"type":"array"}`)})
	if err != nil {
		t.Fatal(err)
	}
	if !spec.ReadOnly || spec.Stream || spec.TimeoutSeconds != 90 {
		t.Fatalf("metadata = %+v", spec)
	}
	for _, args := range []string{`{}`, `{"sessionID":"s","g":"minute"}`, `{"sessionID":"s","bucket":"hour"}`, `{"sessionID":1}`, `{"sessionID":"s","g":"hour","extra":true}`} {
		if err := ValidateArguments(schema, jsontext.Value(args)); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("accepted %s: %v", args, err)
		}
	}
	for _, args := range []string{`{"sessionID":"s"}`, `{"sessionID":"s","g":"hour"}`, `{"sessionID":"s","subsessionID":"t","start":"2026-09-01","end":"2026-09-02","g":"day"}`} {
		if err := ValidateArguments(schema, jsontext.Value(args)); err != nil {
			t.Fatalf("rejected %s: %v", args, err)
		}
	}
}

const validEstimateJSON = `{"g":"hour","start":"2026-09-01T10:00:00+08:00","end":"2026-09-01T12:00:00+08:00","total":{"messages":3,"textBytes":8,"tokens":6,"types":{"text":2,"image":1}},"items":[{"start":"2026-09-01T10:00:00+08:00","end":"2026-09-01T11:00:00+08:00","messages":2,"textBytes":8,"tokens":6,"types":{"text":2}},{"start":"2026-09-01T11:00:00+08:00","end":"2026-09-01T12:00:00+08:00","messages":1,"textBytes":0,"tokens":0,"types":{"image":1}}]}`

// The valid sample extends beyond both requested bounds: validating against the request must fail this test.
func TestEstimateMessages(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name   string
		mutate func(*MessageEstimate)
	}{
		{"valid", nil},
		{"outside", func(v *MessageEstimate) { v.Items[0].Start = v.Start.Add(-time.Hour) }},
		{"types", func(v *MessageEstimate) { v.Items[0].Types["text"] = 1 }},
		{"unknown-type", func(v *MessageEstimate) { v.Items[0].Types = map[string]int64{"quote": 2} }},
		{"zero-type", func(v *MessageEstimate) { v.Items[0].Types["image"] = 0 }},
		{"total", func(v *MessageEstimate) { v.Total.TextBytes++ }},
		{"total-types", func(v *MessageEstimate) { v.Total.Types = map[string]int64{"text": 3} }},
		{"total-tokens", func(v *MessageEstimate) { *v.Total.Tokens++ }},
		{"overlap", func(v *MessageEstimate) { v.Items[1].Start = v.Items[0].Start.Add(30 * time.Minute) }},
		{"unordered", func(v *MessageEstimate) { v.Items[0], v.Items[1] = v.Items[1], v.Items[0] }},
		{"g", func(v *MessageEstimate) { v.G = "week" }},
		{"effective-range", func(v *MessageEstimate) { v.End = v.Start }},
		{"negative", func(v *MessageEstimate) { v.Items[0].TextBytes = -1 }},
		{"negative-tokens", func(v *MessageEstimate) { v.Items[0].Tokens = new(int64(-1)) }},
		{"empty-bucket", func(v *MessageEstimate) { v.Items[1].Messages = 0; v.Items[1].Types = map[string]int64{} }},
	} {
		t.Run(test.name, func(t *testing.T) {
			var want MessageEstimate
			if err := json.Unmarshal([]byte(validEstimateJSON), &want); err != nil {
				t.Fatal(err)
			}
			if test.mutate != nil {
				test.mutate(&want)
			}
			request := MessageEstimateQuery{SessionID: "s", SubsessionID: "t", Start: "2026-09-01T10:30:00+08:00", End: "2026-09-01T11:30:00+08:00"}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				var call ToolRequest
				if err := json.UnmarshalRead(r.Body, &call); err != nil {
					t.Error(err)
					return
				}
				var got MessageEstimateQuery
				if err := json.Unmarshal(call.Arguments, &got); err != nil || got != request || call.Name != ToolMessageEstimate {
					t.Errorf("arguments=%s error=%v", call.Arguments, err)
				}
				if err := json.MarshalWrite(w, map[string]any{"code": "ok", "data": want}); err != nil {
					t.Error(err)
				}
			}))
			defer server.Close()
			got, err := New(rewriteTransport{server.URL}, time.Second).EstimateMessages(t.Context(), request)
			if test.mutate != nil {
				if !errors.Is(err, errors.ErrUpstream) {
					t.Fatalf("error=%v, want upstream", err)
				}
				return
			}
			if err != nil || !reflect.DeepEqual(got, want) {
				t.Fatalf("result=%+v error=%v", got, err)
			}
		})
	}
}

func TestEstimateRequestTimeZones(t *testing.T) {
	previous := time.Local
	time.Local = time.UTC
	t.Cleanup(func() { time.Local = previous })
	for _, request := range []MessageEstimateQuery{
		{SessionID: "s", Start: "2026-09-01", End: "2026-09-01T01:00:00+08:00"},
		{SessionID: "s", Start: "2026-09-01T23:00:00-08:00", End: "2026-09-02"},
		{SessionID: "s", G: "day"},
	} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			var call ToolRequest
			if err := json.UnmarshalRead(r.Body, &call); err != nil {
				t.Error(err)
				return
			}
			var got MessageEstimateQuery
			if err := json.Unmarshal(call.Arguments, &got); err != nil || got != request {
				t.Errorf("request changed: %+v, %v", got, err)
			}
			io.WriteString(w, `{"code":"ok","data":`+validEstimateJSON+`}`)
		}))
		_, err := New(rewriteTransport{server.URL}, time.Second).EstimateMessages(t.Context(), request)
		server.Close()
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, q := range []MessageEstimateQuery{
		{SessionID: "s", G: "minute"}, {SessionID: ""}, {SessionID: "s", Start: "yesterday"},
		{SessionID: "s", Start: "2026-09-03T00:00:00Z", End: "2026-09-01T00:00:00Z"},
	} {
		if _, err := New(rewriteTransport{"http://127.0.0.1:1"}, time.Second).EstimateMessages(t.Context(), q); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("query=%+v error=%v", q, err)
		}
	}
}

func TestEstimateItemLimits(t *testing.T) {
	t.Parallel()
	for _, g := range []string{"hour", "day"} {
		count, step := 366*24, time.Hour
		if g == "day" {
			count, step = 3660, 24*time.Hour
		}
		start := time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
		value := MessageEstimate{G: g, Start: start, End: start.Add(time.Duration(count+1) * step), Total: MessageEstimateCounts{Messages: int64(count), Types: map[string]int64{"text": int64(count)}}, Items: make([]MessageEstimateItem, count)}
		for i := range value.Items {
			value.Items[i] = MessageEstimateItem{Start: start.Add(time.Duration(i) * step), End: start.Add(time.Duration(i+1) * step), Messages: 1, Types: map[string]int64{"text": 1}}
		}
		if err := validateEstimate(value); err != nil {
			t.Fatalf("%s limit: %v", g, err)
		}
		value.Items = append(value.Items, MessageEstimateItem{Start: start.Add(time.Duration(count) * step), End: value.End, Messages: 1, Types: map[string]int64{"text": 1}})
		value.Total.Messages++
		value.Total.Types["text"]++
		if err := validateEstimate(value); !errors.Is(err, errors.ErrUpstream) {
			t.Fatalf("%s excess: %v", g, err)
		}
	}
}

// Raw objects retain omissions that marshaling MessageEstimate would silently fill with zero values.
func TestEstimateRequiredFields(t *testing.T) {
	t.Parallel()
	const empty = `{"g":"hour","start":"2026-09-01T10:00:00+08:00","end":"2026-09-01T12:00:00+08:00","total":{"messages":0,"textBytes":0,"types":{}},"items":[]}`
	cases := []struct {
		name, raw string
		valid     bool
	}{{"explicit-zero", empty, true}, {"optional-tokens", validEstimateJSON, true}}
	for _, scope := range []string{"result", "total", "item"} {
		fields := []string{"messages", "textBytes", "types"}
		if scope == "result" {
			fields = []string{"g", "start", "end", "total", "items"}
		}
		if scope == "item" {
			fields = append(fields, "start", "end")
		}
		for _, field := range fields {
			for _, null := range []bool{false, true} {
				var value map[string]any
				raw := empty
				if scope == "item" {
					raw = validEstimateJSON
				}
				if err := json.Unmarshal([]byte(raw), &value); err != nil {
					t.Fatal(err)
				}
				target := value
				if scope == "total" {
					target = value["total"].(map[string]any)
				}
				if scope == "item" {
					target = value["items"].([]any)[1].(map[string]any)
				}
				name := "missing-" + scope + "-" + field
				delete(target, field)
				if null {
					target[field] = nil
					name = "null-" + scope + "-" + field
				}
				body, err := json.Marshal(value)
				if err != nil {
					t.Fatal(err)
				}
				cases = append(cases, struct {
					name, raw string
					valid     bool
				}{name, string(body), false})
			}
		}
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				io.WriteString(w, `{"code":"ok","data":`+test.raw+`}`)
			}))
			defer server.Close()
			got, err := New(rewriteTransport{server.URL}, time.Second).EstimateMessages(t.Context(), MessageEstimateQuery{SessionID: "room"})
			if !test.valid {
				if !errors.Is(err, errors.ErrUpstream) {
					t.Fatalf("missing or null required field accepted: result=%+v error=%v", got, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if test.name == "explicit-zero" && (got.Total.Messages != 0 || got.Total.TextBytes != 0 || got.Total.Types == nil || got.Total.Tokens != nil || got.Items == nil || len(got.Items) != 0) {
				t.Fatalf("explicit zero changed: %+v", got)
			}
		})
	}
}

func TestMessageEstimateItemNoAnonymousEmbedding(t *testing.T) {
	t.Parallel()
	typ := reflect.TypeFor[MessageEstimateItem]()
	for field := range typ.Fields() {
		if field.Anonymous {
			t.Errorf("MessageEstimateItem has anonymous field %s", field.Name)
		}
	}
}
