package channel_test

import (
	"context"
	"crypto/sha256"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/base/channelclient"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/channel"
	"github.com/vibeidle/morning/internal/testutil/channeltest"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/tunnel"
)

type sessionFilterSource struct {
	account  string
	declare  string
	mu       sync.Mutex
	sessions []channelclient.SessionResp
	status   int
	errCode  string
	errData  map[string]any
	calls    int
	filter   string
}

func (s *sessionFilterSource) Info(context.Context) (model.Channel, error) {
	return model.Channel{ChannelType: "mock", AccountID: s.account, SelfID: "self"}, nil
}

func (s *sessionFilterSource) ToolSpecs() []channelclient.ToolSpec {
	s.mu.Lock()
	declare := s.declare
	s.mu.Unlock()
	spec := channelclient.ToolSpec{Name: channelclient.ToolSessionList}
	if declare != "" {
		spec.InputSchema = jsontext.Value(declare)
	}
	return []channelclient.ToolSpec{spec}
}

func (s *sessionFilterSource) setDeclare(value string) {
	s.mu.Lock()
	s.declare = value
	s.mu.Unlock()
}

func (s *sessionFilterSource) ServeHTTP(writer http.ResponseWriter, request *http.Request) {
	name, query := channeltest.Call(request)
	if name != channelclient.ToolSessionList {
		writer.WriteHeader(http.StatusNotFound)
		fmt.Fprint(writer, `{"code":"common.not_found"}`)
		return
	}
	s.mu.Lock()
	s.calls++
	filter := query.Get("filter")
	s.filter = filter
	status, errCode, errData, sessions, declare := s.status, s.errCode, s.errData, slices.Clone(s.sessions), s.declare
	s.mu.Unlock()
	writer.Header().Set("Content-Type", "application/json")
	if status != 0 {
		writer.WriteHeader(status)
		code := errCode
		if code == "" {
			switch status {
			case http.StatusBadRequest:
				code = "common.invalid_argument"
			case http.StatusUnauthorized:
				code = "common.unauthenticated"
			case http.StatusForbidden:
				code = "common.permission_denied"
			case http.StatusNotFound:
				code = "common.not_found"
			case http.StatusConflict:
				code = "common.conflict"
			case http.StatusServiceUnavailable:
				code = "common.unavailable"
			default:
				code = "common.internal"
			}
		}
		payload := map[string]any{"code": code, "message": "source error"}
		if len(errData) > 0 {
			payload["data"] = errData
		}
		raw, _ := json.Marshal(payload)
		_, _ = writer.Write(raw)
		return
	}
	scope := filterSchemaScope(declare, filter)
	after := query.Get("after")
	if after != "" && after != scope {
		writer.WriteHeader(http.StatusBadRequest)
		fmt.Fprint(writer, `{"code":"common.invalid_argument","message":"stale filter cursor"}`)
		return
	}
	limit, _ := strconv.Atoi(query.Get("limit"))
	page := channelclient.SessionPage{Items: sessions, Pagination: base.Pagination{}}
	if limit > 0 && limit < len(sessions) {
		if after == "" {
			page.Items = sessions[:limit]
			page.Pagination = base.Pagination{AfterCursor: scope, HasMoreAfter: true}
		} else {
			page.Items = sessions[limit:]
		}
	}
	data, _ := json.Marshal(page)
	fmt.Fprintf(writer, `{"code":"ok","data":%s}`, data)
}

// filterSchemaScope simulates the source's own cursor scope: filter digest plus normalized declaration digest.
func filterSchemaScope(declare, filter string) string {
	if filter == "" {
		filter = "{}"
	}
	hash, err := channelclient.FilterHash([]byte(filter))
	if err != nil {
		return "invalid"
	}
	if declare == "" {
		spec, _ := channelclient.StandardTool(channelclient.ToolSessionList)
		declare = string(spec.InputSchema)
	}
	var schema any
	if json.Unmarshal([]byte(declare), &schema) != nil {
		schema = declare
	}
	canonical, _ := json.Marshal(schema, json.Deterministic(true))
	return fmt.Sprintf("%s:%x", hash, sha256.Sum256(canonical))
}

const declaredAgentFilter = `{"type":"object","properties":{"filter":{"type":"object","properties":{"agent":{"enum":["claude","codex"]}},"additionalProperties":false}}}`

const declaredAgentModeFilter = `{"type":"object","properties":{"filter":{"type":"object","properties":{"agent":{"enum":["claude","codex"]},"mode":{"enum":["all"]}},"additionalProperties":false}}}`

// Equivalent semantics with different written ordering verify that refreshing only the declaration does not invalidate cursors.
const declaredAgentModeFilterReordered = `{ "properties": {"filter": {"additionalProperties":false,"properties":{"mode":{"enum":["all"]},"agent":{"enum":["claude","codex"]}},"type":"object"}}, "type":"object" }`

const declaredWideFilter = `{"type":"object","properties":{"filter":{"type":"object"}}}`

func newFilterService(t *testing.T, store *db.Store) *channel.Service {
	t.Helper()
	service, err := channel.New(4, channel.ToolConfig{Timeout: 2 * time.Second, TimeoutMax: 600 * time.Second, RetentionDays: 7, RetentionCount: 100000}, store, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := service.Close(); err != nil {
			t.Error(err)
		}
	})
	return service
}

func connectFilterSource(t *testing.T, service *channel.Service, source *sessionFilterSource) (base.ChannelID, *tunnel.Session) {
	t.Helper()
	wire := channeltest.Connect(t, service, source, nil)
	rows, err := service.ListChannels(t.Context(), model.Page{Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if row.AccountID == source.account {
			return row.ID, wire
		}
	}
	t.Fatal("channel not found", source.account)
	return "", nil
}

func TestSessionFilterDeclarationValidation(t *testing.T) {
	t.Parallel()
	dbtest.RunSQLite(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := model.WithToolCaller(t.Context(), "user", "filter-reader")
		for _, test := range []struct {
			name, declare, filter string
			valid                 bool
		}{
			{"default-rejects", "", `{"agent":"codex"}`, false},
			{"default-accepts-empty", "", `{}`, true},
			{"specialized-accepts", declaredAgentFilter, `{"agent":"codex"}`, true},
			{"specialized-rejects", declaredAgentFilter, `{"agent":"other"}`, false},
			{"specialized-rejects-non-object", declaredAgentFilter, `[]`, false},
			{"invalid-json", declaredAgentFilter, `{"agent":`, false},
		} {
			t.Run(test.name, func(t *testing.T) {
				service := newFilterService(t, store)
				source := &sessionFilterSource{account: "filter-" + test.name, declare: test.declare, sessions: []channelclient.SessionResp{{ID: "s", Name: "session"}}}
				id, _ := connectFilterSource(t, service, source)
				page, err := service.ListSessions(ctx, id, "", "", test.filter, 0)
				if test.valid {
					if err != nil || len(page.Items) != 1 {
						t.Fatalf("valid filter: %v calls=%d", err, source.calls)
					}
					return
				}
				if !errors.Is(err, errors.ErrInvalidArgument) {
					t.Fatalf("expected invalid argument, got %v", err)
				}
				if source.calls != 0 {
					t.Fatal("invalid filter reached the source")
				}
			})
		}
	})
}

func TestSessionListRawCallFilterBounds(t *testing.T) {
	t.Parallel()
	dbtest.RunSQLite(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := model.WithToolCaller(t.Context(), "user", "raw-filter-reader")
		service := newFilterService(t, store)
		source := &sessionFilterSource{account: "raw-filter", declare: declaredWideFilter, sessions: []channelclient.SessionResp{{ID: "s", Name: "session"}}}
		id, _ := connectFilterSource(t, service, source)
		sized := func(size int) string {
			return `{"a":"` + strings.Repeat("x", size-len(`{"a":""}`)) + `"}`
		}
		for _, test := range []struct {
			name   string
			filter string
			reject bool
		}{
			{"exact limit", sized(4096), false},
			{"over limit", sized(4097), true},
			{"depth 4", `{"a":{"b":{"c":{}}}}`, false},
			{"depth 5", `{"a":{"b":{"c":{"d":{}}}}}`, true},
			{"whitespace padding", "{" + strings.Repeat(" ", 4095) + "}", true},
			{"duplicate keys", `{"a":1,"a":2}`, true},
		} {
			t.Run(test.name, func(t *testing.T) {
				source.mu.Lock()
				source.calls = 0
				source.mu.Unlock()
				_, err := service.CallTool(ctx, model.ToolInvocation{
					ChannelID: id,
					Name:      channelclient.ToolSessionList,
					Arguments: jsontext.Value(`{"filter":` + test.filter + `}`),
				}, nil)
				source.mu.Lock()
				calls := source.calls
				source.mu.Unlock()
				if test.reject {
					if !errors.Is(err, errors.ErrInvalidArgument) || calls != 0 {
						t.Fatalf("rejected filter: err=%v source calls=%d", err, calls)
					}
					return
				}
				if err != nil || calls != 1 {
					t.Fatalf("valid filter: err=%v source calls=%d", err, calls)
				}
			})
		}
	})
}

func TestSessionFilterCursorBindsSchemaGeneration(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := model.WithToolCaller(t.Context(), "user", "filter-scope-reader")
		service := newFilterService(t, store)
		source := &sessionFilterSource{account: "filter-scope", declare: declaredAgentModeFilter, sessions: []channelclient.SessionResp{{ID: "a", Name: "first"}, {ID: "b", Name: "second"}}}
		id, _ := connectFilterSource(t, service, source)
		const filter = `{"mode":"all","agent":"codex"}`

		first, err := service.ListSessions(ctx, id, "", "", filter, 1)
		if err != nil || len(first.Items) != 1 || !first.Pagination.HasMoreAfter || first.Pagination.AfterCursor == "" {
			t.Fatalf("first page = %+v %v", first, err)
		}
		cursor := first.Pagination.AfterCursor

		source.setDeclare(declaredAgentModeFilterReordered)
		second, err := service.ListSessions(ctx, id, cursor, "", `{"agent":"codex","mode":"all"}`, 1)
		if err != nil || len(second.Items) != 1 || second.Items[0].ID != "b" {
			t.Fatalf("unchanged schema refresh rejected the cursor: %+v %v", second, err)
		}

		source.setDeclare(declaredWideFilter)
		if _, err := service.ListSessions(ctx, id, cursor, "", filter, 1); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("schema change kept the old cursor: %v", err)
		}

		third, err := service.ListSessions(ctx, id, "", "", filter, 1)
		if err != nil || third.Pagination.AfterCursor == "" || third.Pagination.AfterCursor == cursor {
			t.Fatalf("new schema cursor = %+v %v", third, err)
		}
		page, err := service.ListSessions(ctx, id, third.Pagination.AfterCursor, "", filter, 1)
		if err != nil || len(page.Items) != 1 || page.Items[0].ID != "b" {
			t.Fatalf("new cursor page = %+v %v", page, err)
		}
	})
}

func TestSessionFilterOfflineMatrix(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := model.WithToolCaller(t.Context(), "user", "filter-backup-reader")
		home := t.TempDir()
		service := newFilterService(t, store)
		if err := service.StartBackups(t.Context(), home, nil); err != nil {
			t.Fatal(err)
		}
		source := &sessionFilterSource{account: "filter-backup", declare: declaredAgentFilter, sessions: []channelclient.SessionResp{{ID: "s", Name: "session"}}}
		id, wire := connectFilterSource(t, service, source)
		if _, err := service.UpdateMessageBackup(ctx, id, true); err != nil {
			t.Fatal(err)
		}
		waitFilter(t, func() bool {
			progress, err := service.MessageBackupProgress(ctx, id)
			return err == nil && progress.Sessions >= 1
		})
		for _, test := range []struct {
			status int
			want   error
		}{{http.StatusUnauthorized, errors.ErrUnauthenticated}, {http.StatusNotFound, errors.ErrNotFound}, {http.StatusConflict, errors.ErrConflict}} {
			source.mu.Lock()
			source.status = test.status
			source.mu.Unlock()
			if _, err := service.ListSessions(ctx, id, "", "", `{"agent":"codex"}`, 0); !errors.Is(err, test.want) {
				t.Fatalf("status %d: %v", test.status, err)
			}
		}
		source.mu.Lock()
		source.status = 0
		source.mu.Unlock()
		_ = wire.Close()
		waitFilter(t, func() bool { return !service.IsOnline(id) })
		if _, err := service.ListSessions(ctx, id, "", "", `{"agent":"codex"}`, 0); !errors.Is(err, errors.ErrUnavailable) {
			t.Fatalf("non-empty filter offline: %v", err)
		}
		for _, filter := range []string{"", `{}`, `{ }`} {
			page, err := service.ListSessions(ctx, id, "", "", filter, 0)
			if err != nil || !page.FromBackup || len(page.Items) != 1 {
				t.Fatalf("empty filter %q: %+v %v", filter, page, err)
			}
		}
	})
}

func waitFilter(t *testing.T, condition func() bool) {
	t.Helper()
	deadline := time.NewTimer(8 * time.Second)
	defer deadline.Stop()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for !condition() {
		select {
		case <-deadline.C:
			t.Fatal("condition not reached")
		case <-ticker.C:
		}
	}
}

// Sources built before association filters may accept unknown keys in an open
// schema; morning must reject them even if that source would return a success.
func TestSessionAssociationFilterUnsupportedLegacySource(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := model.WithToolCaller(t.Context(), "user", "association-reader")
		service := newFilterService(t, store)
		source := &sessionFilterSource{account: "legacy-association", declare: declaredWideFilter, sessions: []channelclient.SessionResp{{ID: "actual-session", GroupID: "group-A"}}}
		id, _ := connectFilterSource(t, service, source)
		for _, raw := range []bool{false, true} {
			call := func(filter string) ([]channelclient.SessionResp, error) {
				if raw {
					result, err := service.CallTool(ctx, model.ToolInvocation{ChannelID: id, Name: channelclient.ToolSessionList, Arguments: jsontext.Value(`{"filter":` + filter + `}`)}, nil)
					if err != nil {
						return nil, err
					}
					var page channelclient.SessionPage
					if err := json.Unmarshal(result, &page); err != nil {
						return nil, err
					}
					return page.Items, nil
				}
				page, err := service.ListSessions(ctx, id, "", "", filter, 1)
				items := make([]channelclient.SessionResp, 0, len(page.Items))
				for _, item := range page.Items {
					items = append(items, channelclient.SessionResp{ID: item.ID, GroupID: item.GroupID})
				}
				return items, err
			}
			items, err := call(`{}`)
			if err != nil || len(items) != 1 || items[0].ID != "actual-session" {
				t.Fatalf("raw=%v positive control: %+v %v", raw, items, err)
			}
			for _, filter := range []string{`{"groupID":"group-A"}`, `{"contactID":"contact-A"}`} {
				if _, err := call(filter); !errors.Is(err, errors.ErrInvalidArgument) || !strings.Contains(errors.Describe(err).Detail, "Unsupported session association filter") {
					t.Fatalf("raw=%v filter=%s: %v", raw, filter, err)
				}
			}
		}
	})
}

func TestSessionFilterPreservesActionRequiredOverOffline(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := model.WithToolCaller(t.Context(), "user", "action-required-reader")
		service := newFilterService(t, store)
		source := &sessionFilterSource{
			account: "action-required",
			declare: declaredAgentFilter,
			status:  http.StatusServiceUnavailable,
			errCode: "channel.action_required",
			errData: map[string]any{
				"reason":    "reauth",
				"errorCode": "source.reauth",
				"hint":      "Sign in again",
				"extra":     "drop",
			},
		}
		id, wire := connectFilterSource(t, service, source)

		_, errUnfiltered := service.ListSessions(ctx, id, "", "", "", 0)
		_, errFiltered := service.ListSessions(ctx, id, "", "", `{"agent":"codex"}`, 0)
		for label, err := range map[string]error{"unfiltered": errUnfiltered, "filtered": errFiltered} {
			if !errors.Is(err, errors.ErrUnavailable) {
				t.Fatalf("%s: expected ErrUnavailable sentinel, got %v", label, err)
			}
			if got := errors.Describe(err).Code; got != "channel.action_required" {
				t.Fatalf("%s: code=%q want=channel.action_required", label, got)
			}
			remote, ok := errors.AsType[*channelclient.RemoteError](err)
			if !ok {
				t.Fatalf("%s: expected *channelclient.RemoteError, got %T", label, err)
			}
			data := remote.Data()
			if data["reason"] != "reauth" || data["errorCode"] != "source.reauth" || data["hint"] != "Sign in again" {
				t.Fatalf("%s: safe data=%#v", label, data)
			}
			if _, leaked := data["extra"]; leaked {
				t.Fatalf("%s: untrusted field leaked: %#v", label, data)
			}
		}

		_ = wire.Close()
		waitFilter(t, func() bool { return !service.IsOnline(id) })
		_, errOffline := service.ListSessions(ctx, id, "", "", `{"agent":"codex"}`, 0)
		if !errors.Is(errOffline, errors.ErrUnavailable) || errors.Describe(errOffline).Code != "channel.offline" {
			t.Fatalf("disconnected filtered query: err=%v report=%+v", errOffline, errors.Describe(errOffline))
		}
	})
}
