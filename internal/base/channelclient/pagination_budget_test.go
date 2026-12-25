package channelclient

import (
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/vibeidle/morning/pkg/errors"
)

func testClient(t *testing.T, status int, body any) *Client {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.MarshalWrite(w, body)
	}))
	t.Cleanup(server.Close)
	return New(rewriteTransport{server.URL}, time.Second)
}

func envelope(items any, pagination map[string]any, total any) map[string]any {
	data := map[string]any{"items": items, "pagination": pagination}
	if total != nil {
		data["total"] = total
	}
	return map[string]any{"code": "ok", "data": data}
}

func TestP13EmptyContinuationRejected(t *testing.T) {
	t.Parallel()
	client := testClient(t, 200, envelope([]any{}, map[string]any{"has_more_before": false, "has_more_after": true, "after_cursor": "next"}, nil))
	_, err := client.ListMessages(t.Context(), MessageQuery{SessionID: "s", After: "anchor"})
	if !errors.Is(err, errors.ErrUpstream) {
		t.Fatal("empty non-advancing page accepted:", err)
	}
}

func TestP14MissingContinuationCursorRejected(t *testing.T) {
	t.Parallel()
	client := testClient(t, 200, envelope([]any{}, map[string]any{"has_more_before": false, "has_more_after": true}, nil))
	_, err := client.ListMessages(t.Context(), MessageQuery{SessionID: "s", After: "anchor"})
	if !errors.Is(err, errors.ErrUpstream) {
		t.Fatal("missing continuation cursor accepted:", err)
	}
}

func TestP16TotalMustCoverPage(t *testing.T) {
	t.Parallel()
	items := []any{
		map[string]any{"id": "a", "type": "text", "content": ""},
		map[string]any{"id": "b", "type": "text", "content": ""},
		map[string]any{"id": "c", "type": "text", "content": ""},
	}
	invalid := testClient(t, 200, envelope(items, map[string]any{"has_more_before": false, "has_more_after": false}, 2))
	if _, err := invalid.ListSessions(t.Context(), "", "", SessionFilter{}, 10); !errors.Is(err, errors.ErrUpstream) {
		t.Fatal("total below page count accepted:", err)
	}
	for _, total := range []any{12, nil} {
		valid := testClient(t, 200, envelope(items, map[string]any{"has_more_before": false, "has_more_after": false}, total))
		if _, err := valid.ListSessions(t.Context(), "", "", SessionFilter{}, 10); err != nil {
			t.Fatal("valid total rejected:", total, err)
		}
	}
	negative := testClient(t, 200, envelope(items, map[string]any{"has_more_before": false, "has_more_after": false}, -1))
	if _, err := negative.ListSessions(t.Context(), "", "", SessionFilter{}, 10); !errors.Is(err, errors.ErrUpstream) {
		t.Fatal("negative total accepted:", err)
	}
}

func TestP21SourceErrorKeepsOnlySafeData(t *testing.T) {
	t.Parallel()
	client := testClient(t, 400, map[string]any{"code": "common.invalid_argument", "message": "private", "data": map[string]any{"reason": "query_budget_exceeded", "maxBytes": 16777216, "secret": "leak", "debug": "leak"}})
	_, err := client.ListMessages(t.Context(), MessageQuery{SessionID: "s"})
	if !errors.Is(err, errors.ErrInvalidArgument) {
		t.Fatal(err)
	}
	tagged, ok := errors.AsType[interface {
		error
		Data() map[string]any
	}](err)
	if !ok {
		t.Fatal("safe data was dropped")
	}
	data := tagged.Data()
	if len(data) != 2 || data["reason"] != "query_budget_exceeded" || data["maxBytes"] != int64(16777216) {
		t.Fatalf("unsafe or incomplete data = %v", data)
	}
	for _, key := range []string{"secret", "debug"} {
		if _, present := data[key]; present {
			t.Fatalf("%s leaked", key)
		}
	}
}

func TestP05RecordTooLargeIsSourceViolation(t *testing.T) {
	t.Parallel()
	item := MessageResp{ID: "m", SessionID: "s", Type: "text", Content: strings.Repeat("\x01", 620000)}
	client := testClient(t, 200, envelope([]MessageResp{item}, map[string]any{"has_more_before": false, "has_more_after": false}, 1))
	_, err := client.ListMessages(t.Context(), MessageQuery{SessionID: "s"})
	if !errors.Is(err, errors.ErrUpstream) {
		t.Fatal("oversized record accepted:", err)
	}
	tagged, ok := errors.AsType[interface {
		error
		Data() map[string]any
	}](err)
	if !ok || tagged.Data()["reason"] != "record_too_large" {
		t.Fatal("record_too_large reason missing")
	}
}

func TestP03OversizeSourceResponseRejected(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":"ok","data":{"items":[],"padding":"`))
		_, _ = w.Write([]byte(strings.Repeat("a", 4<<20)))
		_, _ = w.Write([]byte(`"}}`))
	}))
	defer server.Close()
	client := New(rewriteTransport{server.URL}, time.Second)
	if _, err := client.ListSessions(t.Context(), "", "", SessionFilter{}, 10); !errors.Is(err, errors.ErrUpstream) {
		t.Fatal("oversized wire response accepted:", err)
	}
}

func pageReason(t *testing.T, err error) map[string]any {
	t.Helper()
	tagged, ok := errors.AsType[interface {
		error
		Data() map[string]any
	}](err)
	if !ok {
		t.Fatalf("safe source data missing: %v", err)
	}
	return tagged.Data()
}

func TestP13EmptyContinuationKeepsSafeReason(t *testing.T) {
	t.Parallel()
	client := testClient(t, 200, envelope([]any{}, map[string]any{"has_more_before": false, "has_more_after": true, "after_cursor": "next"}, nil))
	_, err := client.ListMessages(t.Context(), MessageQuery{SessionID: "s", After: "anchor"})
	if !errors.Is(err, errors.ErrUpstream) || pageReason(t, err)["reason"] != "invalid_pagination" {
		t.Fatal("empty continuation reason:", err)
	}
}

func TestP14MissingContinuationCursorKeepsSafeReason(t *testing.T) {
	t.Parallel()
	client := testClient(t, 200, envelope([]any{}, map[string]any{"has_more_before": false, "has_more_after": true}, nil))
	_, err := client.ListMessages(t.Context(), MessageQuery{SessionID: "s", After: "anchor"})
	if !errors.Is(err, errors.ErrUpstream) || pageReason(t, err)["reason"] != "invalid_pagination" {
		t.Fatal("missing cursor reason:", err)
	}
}

func TestP16TotalContradictionKeepsSafeReason(t *testing.T) {
	t.Parallel()
	items := []any{map[string]any{"id": "a", "type": "text"}}
	client := testClient(t, 200, envelope(items, map[string]any{"has_more_before": false, "has_more_after": false}, 0))
	_, err := client.ListSessions(t.Context(), "", "", SessionFilter{}, 10)
	if !errors.Is(err, errors.ErrUpstream) || pageReason(t, err)["reason"] != "invalid_pagination" {
		t.Fatal("total contradiction reason:", err)
	}
}

func TestR3DefaultEmptyPageCannotClaimMore(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		list func(*Client) error
	}{
		{"sessions", func(c *Client) error {
			_, err := c.ListSessions(t.Context(), "", "", SessionFilter{}, 10)
			return err
		}},
		{"submessages", func(c *Client) error {
			_, err := c.ListSubmessages(t.Context(), "s", "m", "", "", 10)
			return err
		}},
		{"messages-latest", func(c *Client) error {
			_, err := c.ListMessages(t.Context(), MessageQuery{SessionID: "s"})
			return err
		}},
		{"messages-start", func(c *Client) error {
			_, err := c.ListMessages(t.Context(), MessageQuery{SessionID: "s", Start: "2026-01-01T00:00:00Z"})
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pagination := map[string]any{"has_more_before": false, "has_more_after": true, "after_cursor": "next"}
			if tc.name == "messages-latest" {
				pagination = map[string]any{"has_more_before": true, "has_more_after": false, "before_cursor": "prev"}
			}
			client := testClient(t, 200, envelope([]any{}, pagination, nil))
			if err := tc.list(client); !errors.Is(err, errors.ErrUpstream) || pageReason(t, err)["reason"] != "invalid_pagination" {
				t.Fatalf("default empty page accepted: %v", err)
			}
		})
	}
}

func TestR3EmptyReverseContinuationIsValid(t *testing.T) {
	t.Parallel()
	client := testClient(t, 200, envelope([]any{}, map[string]any{"has_more_before": true, "has_more_after": false, "before_cursor": "prev"}, nil))
	if _, err := client.ListMessages(t.Context(), MessageQuery{SessionID: "s", After: "anchor"}); err != nil {
		t.Fatalf("empty page with reverse continuation rejected: %v", err)
	}
}

func TestR1ResponseCursorCannotEqualRequest(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		item any
		list func(*Client) error
	}{
		{"sessions", map[string]any{"id": "s"}, func(c *Client) error {
			_, err := c.ListSessions(t.Context(), "A", "", SessionFilter{}, 10)
			return err
		}},
		{"messages", map[string]any{"id": "m", "sessionID": "s", "type": "text"}, func(c *Client) error {
			_, err := c.ListMessages(t.Context(), MessageQuery{SessionID: "s", After: "A"})
			return err
		}},
		{"submessages", map[string]any{"id": "b", "position": 0, "type": "text"}, func(c *Client) error {
			_, err := c.ListSubmessages(t.Context(), "s", "m", "A", "", 10)
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := testClient(t, 200, envelope([]any{tc.item}, map[string]any{"has_more_before": false, "has_more_after": true, "after_cursor": "A"}, nil))
			if err := tc.list(client); !errors.Is(err, errors.ErrUpstream) || pageReason(t, err)["reason"] != "invalid_pagination" {
				t.Fatalf("same cursor accepted: %v", err)
			}
		})
	}
}

func TestR1OppositeDirectionMayReuseCursor(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		item any
		list func(*Client) error
	}{
		{"sessions", map[string]any{"id": "s"}, func(c *Client) error {
			_, err := c.ListSessions(t.Context(), "", "A", SessionFilter{}, 10)
			return err
		}},
		{"messages", map[string]any{"id": "m", "sessionID": "s", "type": "text"}, func(c *Client) error {
			_, err := c.ListMessages(t.Context(), MessageQuery{SessionID: "s", Before: "A"})
			return err
		}},
		{"submessages", map[string]any{"id": "b", "position": 0, "type": "text"}, func(c *Client) error {
			_, err := c.ListSubmessages(t.Context(), "s", "m", "", "A", 10)
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := testClient(t, 200, envelope([]any{tc.item}, map[string]any{"has_more_before": false, "has_more_after": true, "after_cursor": "A"}, nil))
			if err := tc.list(client); err != nil {
				t.Fatalf("opposite direction cursor rejected: %v", err)
			}
		})
	}
}
