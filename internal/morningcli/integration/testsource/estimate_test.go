package testsource

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vibeidle/morning/pkg/channel"
	"github.com/vibeidle/morning/pkg/channel/channeltest"
	channelmodel "github.com/vibeidle/morning/pkg/channel/model"
	"github.com/vibeidle/morning/pkg/errors"
)

func registeredFixture(t *testing.T, source *Source) *channel.Service {
	t.Helper()
	service, err := channel.New(channel.Config{MorningURL: "http://localhost", Info: channelmodel.Info{ChannelType: "mock", AccountID: "estimate"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := source.Register(service); err != nil {
		t.Fatal(err)
	}
	return service
}

func TestEstimateStandardRegistration(t *testing.T) {
	t.Parallel()
	service := registeredFixture(t, New())
	response := httptest.NewRecorder()
	service.ServeHTTP(response, httptest.NewRequest("GET", "/tools", nil))
	var listing struct {
		Data struct {
			Items []channelmodel.ToolSpec `json:"items"`
		} `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &listing); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, spec := range listing.Data.Items {
		if spec.Name != channelmodel.ToolMessageEstimate {
			continue
		}
		found = true
		var in, out struct {
			Properties map[string]jsontext.Value `json:"properties"`
			Required   []string                  `json:"required"`
		}
		if err := json.Unmarshal(spec.InputSchema, &in); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(spec.OutputSchema, &out); err != nil {
			t.Fatal(err)
		}
		if len(in.Properties) != 5 || !slices.Equal(in.Required, []string{"sessionID"}) {
			t.Fatalf("input=%s", spec.InputSchema)
		}
		for _, key := range []string{"sessionID", "subsessionID", "start", "end", "g"} {
			if _, ok := in.Properties[key]; !ok {
				t.Fatal("missing input", key)
			}
		}
		if len(out.Properties) != 5 || !slices.Equal(out.Required, []string{"g", "start", "end", "total", "items"}) || strings.Contains(string(spec.OutputSchema), "mediaCount") || strings.Contains(string(spec.OutputSchema), "exhausted") {
			t.Fatalf("output=%s", spec.OutputSchema)
		}
	}
	if !found {
		t.Fatal("message.estimate was not declared")
	}
	for _, test := range []struct {
		args   map[string]string
		status int
	}{
		{map[string]string{"sessionID": SessionID, "g": "hour", "start": "2026-09-01T10:30:00+08:00", "end": "2026-09-01T11:30:00+08:00"}, 200},
		{map[string]string{"sessionID": SessionID}, 200},
		{map[string]string{"sessionID": SessionID, "bucket": "hour"}, 400},
	} {
		response, err := channeltest.Call(service, channelmodel.ToolMessageEstimate, test.args)
		if err != nil || response.Code != test.status {
			t.Fatalf("call=%+v response=%v error=%v", test.args, response, err)
		}
	}
}

func TestFixtureMessageTools(t *testing.T) {
	t.Parallel()
	start := time.Date(2020, 6, 1, 10, 0, 0, 0, time.Local)
	source := New()
	source.AppendMessages(channelmodel.Message{ID: "m1", Time: start.Add(time.Minute), Type: channelmodel.MessageTypeText, Content: "hello"})
	service := registeredFixture(t, source)
	call := func(name string, args any, wantStatus int) []byte {
		t.Helper()
		response, err := channeltest.Call(service, name, args)
		if err != nil {
			t.Fatal(err)
		}
		if response.Code != wantStatus {
			t.Fatalf("%s: status %d, want %d: %s", name, response.Code, wantStatus, response.Body.String())
		}
		return response.Body.Bytes()
	}
	var estimate struct {
		Data channelmodel.MessageEstimate `json:"data"`
	}
	interval := channelmodel.MessageEstimateQuery{SessionID: SessionID, Start: start.Format(time.RFC3339), End: start.Add(time.Hour).Format(time.RFC3339), G: "hour"}
	raw := call(channelmodel.ToolMessageEstimate, interval, http.StatusOK)
	if err := json.Unmarshal(raw, &estimate); err != nil || estimate.Data.Total.Messages != 1 || estimate.Data.Total.TextBytes != 5 {
		t.Fatalf("estimate for hello: %s, %v", raw, err)
	}
	var blocks struct {
		Data channelmodel.SubmessagePage `json:"data"`
	}
	query := channelmodel.SubmessageQuery{SessionID: SessionID, MessageID: "m1", Limit: 1}
	raw = call(channelmodel.ToolSubmessageList, query, http.StatusOK)
	if err := json.Unmarshal(raw, &blocks); err != nil || !reflect.DeepEqual(blocks.Data, channelmodel.SubmessagePage{Items: []channelmodel.Submessage{}, Total: new(int64)}) {
		t.Fatalf("empty block page: %s, %v", raw, err)
	}
	query.SessionID = "room/missing"
	call(channelmodel.ToolSubmessageList, query, http.StatusNotFound)
	query.SessionID, query.After = SessionID, "invalid-cursor"
	call(channelmodel.ToolSubmessageList, query, http.StatusBadRequest)
}

func TestEstimateRangeContract(t *testing.T) {
	previous := time.Local
	time.Local = time.FixedZone("UTC+8", 8*3600)
	t.Cleanup(func() { time.Local = previous })
	source := New()
	at := time.Date(2026, 9, 1, 10, 0, 0, 0, time.Local)
	source.AppendMessages(channelmodel.Message{ID: "one", Type: "text", Content: "hi", Time: at.Add(5 * time.Minute)}, channelmodel.Message{ID: "two", Type: "image", Time: at.AddDate(0, 0, 1)}, channelmodel.Message{ID: "unknown", Type: "text", Content: "unknown time"})
	for _, test := range []struct {
		start, end, g, wantG, wantStart, wantEnd string
		items                                    int
	}{
		{"2026-09-01", "2026-09-03", "", "day", "2026-09-01T00:00:00+08:00", "2026-09-03T00:00:00+08:00", 2},
		{"2026-09-01", "2026-09-03", "hour", "hour", "2026-09-01T00:00:00+08:00", "2026-09-03T00:00:00+08:00", 2},
		{"2026-09-01T10:30:00+08:00", "2026-09-01T11:30:00+08:00", "day", "day", "2026-09-01T00:00:00+08:00", "2026-09-02T00:00:00+08:00", 1},
		{"2026-09-01T00:30:00+08:00", "2026-09-02T00:00:00+08:00", "", "day", "2026-09-01T00:00:00+08:00", "2026-09-02T00:00:00+08:00", 1},
		{"", "2026-09-03", "", "day", "2026-09-01T00:00:00+08:00", "2026-09-03T00:00:00+08:00", 2},
	} {
		got, err := source.estimate(channelmodel.MessageEstimateQuery{SessionID: SessionID, Start: test.start, End: test.end, G: test.g})
		if err != nil || got.G != test.wantG || got.Start.Format(time.RFC3339) != test.wantStart || got.End.Format(time.RFC3339) != test.wantEnd || len(got.Items) != test.items {
			t.Fatalf("case=%+v result=%+v error=%v", test, got, err)
		}
	}
	for _, test := range []struct {
		g, start, end string
		valid         bool
	}{
		{"hour", "2024-01-01", "2025-01-01", true}, {"hour", "2024-01-01", "2025-01-02", false},
		{"day", "2010-01-01", "2020-01-09", true}, {"day", "2010-01-01", "2020-01-10", false},
	} {
		_, err := source.estimate(channelmodel.MessageEstimateQuery{SessionID: SessionID, Start: test.start, End: test.end, G: test.g})
		if (err == nil) != test.valid || !test.valid && !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("limit=%+v error=%v", test, err)
		}
	}
	now := time.Now()
	source.AppendMessages(channelmodel.Message{ID: "latest", Type: "text", Content: "latest", Time: now.Add(-time.Minute)})
	got, err := source.estimate(channelmodel.MessageEstimateQuery{SessionID: SessionID, Start: now.Add(-2 * time.Hour).Format(time.RFC3339), End: now.AddDate(0, 0, 1).Format(time.RFC3339), G: "day"})
	ceiling := estimateCeil(time.Now(), "hour")
	if err != nil || got.Total.Messages != 1 || got.End.After(ceiling) {
		t.Fatalf("future=%+v error=%v", got, err)
	}
	if _, err := source.estimate(channelmodel.MessageEstimateQuery{SessionID: SessionID, SubsessionID: "unsupported"}); !errors.Is(err, errors.ErrNotFound) {
		t.Fatalf("subsession error=%v", err)
	}
	empty, err := source.estimate(channelmodel.MessageEstimateQuery{SessionID: SessionID, Start: "2020-01-01", End: "2020-01-02"})
	if err != nil || len(empty.Items) != 0 || !reflect.DeepEqual(empty.Total, channelmodel.MessageEstimateCounts{Types: map[string]int64{}}) {
		t.Fatalf("empty=%+v error=%v", empty, err)
	}
}
