package channelclient

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/vibeidle/morning/pkg/errors"
)

// Subsession ownership: with valid pagination, accept entries in the same subsession and reject the entire page if any belong to another subsession.
// Pagination metadata must be valid; otherwise, pagination validation rejects the request before ownership is checked.
func TestListMessagesRequiresMatchingSubsession(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		requested string
		returned  string
		accepted  bool
	}{
		{"main item in main timeline", "", "", true},
		{"thread item in same thread", "thread", "thread", true},
		{"thread item in main timeline", "", "thread", false},
		{"main item in thread", "thread", "", false},
		{"other thread", "thread", "other", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var request ToolRequest
				if r.URL.Path != "/call" || json.UnmarshalRead(r.Body, &request) != nil || request.Name != ToolMessageList {
					t.Fatal("unexpected request")
				}
				var args map[string]jsontext.Value
				if json.Unmarshal(request.Arguments, &args) != nil {
					t.Fatal("invalid arguments")
				}
				if tc.requested == "" {
					if _, ok := args["subsessionID"]; ok {
						t.Fatal("omitted subsessionID was sent")
					}
				} else if string(args["subsessionID"]) != `"`+tc.requested+`"` {
					t.Fatal(args)
				}
				w.Header().Set("Content-Type", "application/json")
				io.WriteString(w, `{"code":"ok","data":{"items":[{"id":"m","sessionID":"s","type":"text","content":"x","subsessionID":"`+tc.returned+`"}],"pagination":{"has_more_before":false,"has_more_after":false}}}`)
			}))
			defer server.Close()
			client := New(rewriteTransport{server.URL}, time.Second)
			page, err := client.ListMessages(t.Context(), MessageQuery{SessionID: "s", SubsessionID: tc.requested})
			if tc.accepted {
				if err != nil || len(page.Items) != 1 || page.Items[0].ID != "m" || page.Items[0].SubsessionID != tc.returned {
					t.Fatalf("matching subsession page was rejected: %+v %v", page.Items, err)
				}
				return
			}
			if !errors.Is(err, errors.ErrUpstream) {
				t.Fatalf("item from subsession %q accepted for requested subsession %q: %v", tc.returned, tc.requested, err)
			}
		})
	}
}

func TestValidateSubsessions(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	valid := []SubsessionSummary{{ID: "a", Name: "A", ReplyCount: 1, LastReplyTime: at, CreatedAt: at}}
	if err := ValidateSubsessions(valid, "parent"); err != nil {
		t.Fatal(err)
	}
	tooMany := make([]SubsessionSummary, MaxSubsessions+1)
	for i := range tooMany {
		tooMany[i] = SubsessionSummary{ID: "t" + string(rune('a'+i%26)) + string(rune('a'+i/26))}
	}
	for _, tc := range []struct {
		name  string
		items []SubsessionSummary
		own   string
	}{
		{"too many", tooMany, ""},
		{"duplicate", []SubsessionSummary{{ID: "a"}, {ID: "a"}}, ""},
		{"invalid id", []SubsessionSummary{{ID: ""}}, ""},
		{"negative count", []SubsessionSummary{{ID: "a", ReplyCount: -1}}, ""},
		{"name too long", []SubsessionSummary{{ID: "a", Name: strings.Repeat("a", MaxSubsessionNameBytes+1)}}, ""},
		{"name nul", []SubsessionSummary{{ID: "a", Name: "a\x00b"}}, ""},
		{"invalid time", []SubsessionSummary{{ID: "a", CreatedAt: time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)}}, ""},
		{"self cycle", []SubsessionSummary{{ID: "a"}}, "a"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := ValidateSubsessions(tc.items, tc.own); !errors.Is(err, errors.ErrUpstream) {
				t.Fatalf("got %v", err)
			}
		})
	}
}

func TestValidateSendRequestDetail(t *testing.T) {
	t.Parallel()
	err := ValidateSendRequest(SendReq{
		SessionID: "demo",
		Contents:  []SendContent{{Type: "unknown", Content: "hi"}},
	})
	if !errors.Is(err, errors.ErrInvalidArgument) {
		t.Fatalf("expected ErrInvalidArgument, got %v", err)
	}
	report := errors.Describe(err)
	if report.Detail != "unsupported message type" {
		t.Fatalf("Detail = %q, want %q", report.Detail, "unsupported message type")
	}
}

func TestSearchMessagesClient(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)
	t.Run("cross-session-and-scoped", func(t *testing.T) {
		var sawArgs map[string]jsontext.Value
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var req ToolRequest
			if r.URL.Path != "/call" || json.UnmarshalRead(r.Body, &req) != nil || req.Name != ToolMessageSearch || req.Stream {
				t.Fatalf("unexpected request: %+v", req)
			}
			sawArgs = nil
			if err := json.Unmarshal(req.Arguments, &sawArgs); err != nil {
				t.Fatal(err)
			}
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"code":"ok","data":{"items":[{"id":"m1","sessionID":"s1","subsessionID":"sub1","time":"2026-06-01T10:00:00Z","type":"text","content":"hello needle"}],"pagination":{"has_more_before":false,"has_more_after":true,"after_cursor":"tok1"}}}`)
		}))
		defer server.Close()
		client := New(rewriteTransport{server.URL}, time.Second)

		page, err := client.SearchMessages(t.Context(), MessageSearchQuery{Keyword: "needle", Limit: 10})
		if err != nil || len(page.Items) != 1 || page.Items[0].ID != "m1" || page.Items[0].SessionID != "s1" || !page.Pagination.HasMoreAfter || page.Pagination.AfterCursor != "tok1" {
			t.Fatalf("cross-session SearchMessages = %+v %v", page, err)
		}
		if _, ok := sawArgs["sessionID"]; ok {
			t.Fatalf("expected sessionID omitted, got %v", sawArgs)
		}

		page, err = client.SearchMessages(t.Context(), MessageSearchQuery{
			Keyword:      "needle",
			SessionID:    "s1",
			SubsessionID: "sub1",
			Start:        at.Add(-time.Hour).Format(time.RFC3339),
			End:          at.Add(time.Hour).Format(time.RFC3339),
			Limit:        10,
		})
		if err != nil || len(page.Items) != 1 {
			t.Fatalf("scoped SearchMessages = %+v %v", page, err)
		}

		if _, err := client.SearchMessages(t.Context(), MessageSearchQuery{Keyword: "needle", SessionID: "s2"}); !errors.Is(err, errors.ErrUpstream) {
			t.Fatalf("mismatched sessionID err = %v, want ErrUpstream", err)
		}
		if _, err := client.SearchMessages(t.Context(), MessageSearchQuery{Keyword: "needle", SessionID: "s1", SubsessionID: "other"}); !errors.Is(err, errors.ErrUpstream) {
			t.Fatalf("mismatched subsessionID err = %v, want ErrUpstream", err)
		}
		if _, err := client.SearchMessages(t.Context(), MessageSearchQuery{Keyword: "needle", Start: at.Add(time.Hour).Format(time.RFC3339)}); !errors.Is(err, errors.ErrUpstream) {
			t.Fatalf("out-of-range time err = %v, want ErrUpstream", err)
		}
	})

	t.Run("invalid-args", func(t *testing.T) {
		client := New(rewriteTransport{"http://127.0.0.1:0"}, time.Second)
		for _, q := range []MessageSearchQuery{
			{},
			{Keyword: strings.Repeat("a", 4097)},
			{Keyword: "ok", SubsessionID: "sub1"},
			{Keyword: "ok", After: "a", Before: "b"},
			{Keyword: "ok", Limit: 501},
		} {
			if _, err := client.SearchMessages(t.Context(), q); !errors.Is(err, errors.ErrInvalidArgument) {
				t.Fatalf("query %+v err = %v, want ErrInvalidArgument", q, err)
			}
		}
	})
}
