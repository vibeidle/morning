package http

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/spf13/pflag"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/auth"
	baseconf "github.com/vibeidle/morning/internal/base/conf"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	aiservice "github.com/vibeidle/morning/internal/morning/service/ai"
	channelservice "github.com/vibeidle/morning/internal/morning/service/channel"
	management "github.com/vibeidle/morning/internal/morning/tool"
	"github.com/vibeidle/morning/internal/morningcli/platform"
	"github.com/vibeidle/morning/internal/morningcli/route"
	sdk "github.com/vibeidle/morning/pkg/channel"
	sdkmodel "github.com/vibeidle/morning/pkg/channel/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

type associationAccounts struct{}

func (associationAccounts) Get(context.Context, string) (*auth.Principal, error) {
	return &auth.Principal{Kind: auth.LocalAdmin, Subject: auth.LocalAdmin}, nil
}

type associationItem struct {
	ID        string `json:"id"`
	GroupID   string `json:"groupID"`
	ContactID string `json:"contactID"`
}
type associationPage struct {
	Items      []associationItem `json:"items"`
	Pagination base.Pagination   `json:"pagination"`
	Total      *int64            `json:"total"`
}

// Only the external source is synthetic: SDK, tunnel, service, tool registry,
// HTTP handler and CLI flag parsing/client are real.
func TestSessionAssociationSurfaces(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		channels, err := channelservice.New(4, channelservice.ToolConfig{Timeout: time.Second}, store, fileRegistrationAllowed{}, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := channels.Close(); err != nil {
				t.Error(err)
			}
		})
		authentication, err := auth.New(baseconf.AuthConfig{CookieName: "association"}, "", auth.Verifiers{Bearer: func(context.Context, string) (*auth.Principal, error) {
			return associationAccounts{}.Get(t.Context(), "")
		}})
		if err != nil {
			t.Fatal(err)
		}
		service := &Service{channels: channels, callTimeout: time.Second}
		router := gin.New()
		service.initChannelRouter(router)
		service.initMessageRouter(router.Group("/api/v1/channels/:channelID", authentication.Middleware(), toolCaller))
		channels.SetHandler(router)
		server := httptest.NewServer(router)
		t.Cleanup(server.Close)
		client, err := platform.New(server.URL, "synthetic")
		if err != nil {
			t.Fatal(err)
		}
		accounts := management.WithChannelResolver(associationAccounts{}, channels)
		entries := management.ChannelEntries(accounts, channels, &management.Late[management.LocalAgents]{})
		registry, err := agenttool.NewRegistry(entries)
		if err != nil {
			t.Fatal(err)
		}
		catalog := management.NewCatalog(accounts, aiservice.New(store, nil, registry, nil), registry, channels)
		if err := registry.Register(catalog.Entries()...); err != nil {
			t.Fatal(err)
		}
		ctx := management.WithAccess(t.Context(), management.Access{Management: true, Subject: auth.LocalAdmin, ExecutionID: "association"})
		execute := func(name string, args any, out any) error {
			resolved, err := registry.Resolve(name, name, "", "", nil)
			if err != nil {
				return err
			}
			raw, err := json.Marshal(args)
			if err != nil {
				return err
			}
			result, err := registry.Execute(ctx, resolved, raw, true, true)
			if err != nil {
				return err
			}
			return json.Unmarshal([]byte(result), out)
		}
		sessions := []sdkmodel.Session{
			{ID: "session-0", Name: "Planning", GroupID: "other-group", ContactID: "other-contact"},
			{ID: "session-A", Name: "Planning", GroupID: "other-group", ContactID: "other-contact"},
			{ID: "session-B", Name: "Planning", GroupID: "group-A", ContactID: "contact-A"},
			{ID: "session-C", Name: "Planning", GroupID: "group-A", ContactID: "contact-B"},
			{ID: "session-D", Name: "Planning", GroupID: "group-%_/Case", ContactID: "contact-%_/Case"},
			{ID: "session-E", Name: "Planning", GroupID: "group-%_/case", ContactID: "contact-%_/case"},
			{ID: "session-F", Name: "Planning", GroupID: "group-XXa/Case", ContactID: "contact-XXa/Case"},
		}
		start := func(account, schema string) (*sdk.Service, func()) {
			t.Helper()
			source, err := sdk.New(sdk.Config{MorningURL: server.URL, Key: "synthetic", Info: sdkmodel.Info{ChannelType: "association", AccountID: account}})
			if err != nil {
				t.Fatal(err)
			}
			spec := sdkmodel.ToolSpec{Name: sdkmodel.ToolSessionList}
			if schema != "" {
				spec.InputSchema = jsontext.Value(`{"type":"object","properties":{"filter":` + schema + `}}`)
			}
			if err := sdk.Tool(source, spec, func(_ context.Context, query sdkmodel.PageQuery) (sdk.PageResult[sdkmodel.Session], error) {
				var filter map[string]string
				if len(query.Filter) > 0 {
					if err := json.Unmarshal(query.Filter, &filter); err != nil {
						return sdk.PageResult[sdkmodel.Session]{}, err
					}
				}
				matched := []sdkmodel.Session{}
				for _, session := range sessions {
					if group, ok := filter["groupID"]; ok && session.GroupID != group {
						continue
					}
					if contact, ok := filter["contactID"]; ok && session.ContactID != contact {
						continue
					}
					matched = append(matched, session)
				}
				hash, err := query.FilterHash()
				if err != nil {
					return sdk.PageResult[sdkmodel.Session]{}, err
				}
				return sdk.Page(matched, query, schema+":"+hash, func(session sdkmodel.Session) string { return session.ID }, 0)
			}); err != nil {
				t.Fatal(err)
			}
			return source, runTaskSource(t, channels, source)
		}
		schema := `{"type":"object","properties":{"groupID":{"type":"string","minLength":1},"contactID":{"type":"string","minLength":1}},"additionalProperties":false}`
		source, stop := start("declared", schema)
		id := source.ChannelID()
		// session.list is a standard protocol tool: Agents reach it through channel.sessions, never as a raw extension.
		var discovered model.ToolSearch
		if err := execute("search", map[string]any{"q": "session list", "channel": id}, &discovered); err != nil {
			t.Fatal(err)
		}
		if slices.ContainsFunc(discovered.Items, func(item model.CatalogTool) bool { return item.Name == sdkmodel.ToolSessionList }) {
			t.Fatalf("standard tool surfaced as an extension: %+v", discovered)
		}
		declared, err := channels.SearchTools(ctx, base.ChannelID(id), sdkmodel.ToolSessionList)
		if err != nil || len(declared) != 1 {
			t.Fatalf("source declaration: %+v %v", declared, err)
		}
		var declaration struct {
			Properties struct {
				Filter jsontext.Value `json:"filter"`
			} `json:"properties"`
		}
		if err := json.Unmarshal(declared[0].InputSchema, &declaration); err != nil {
			t.Fatal(err)
		}
		var gotSchema, wantSchema any
		if err := json.Unmarshal(declaration.Properties.Filter, &gotSchema); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal([]byte(schema), &wantSchema); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(gotSchema, wantSchema) {
			t.Fatalf("declared filter is not visible: %s", declaration.Properties.Filter)
		}
		call := func(surface, id, filter, after string, limit int) (associationPage, error) {
			page := associationPage{}
			switch surface {
			case "management":
				args := map[string]any{"channelID": id, "limit": limit}
				if filter != "" {
					args["filter"] = jsontext.Value(filter)
				}
				if after != "" {
					args["cursor"] = after
				}
				err := execute("channel.sessions", args, &page)
				return page, err
			case "HTTP":
				query := url.Values{}
				if filter != "" {
					query.Set("filter", filter)
				}
				if after != "" {
					query.Set("after", after)
				}
				query.Set("limit", strconv.Itoa(limit))
				request := httptest.NewRequest("GET", "/api/v1/channels/"+id+"/sessions?"+query.Encode(), nil)
				request.Header.Set("Authorization", "Bearer synthetic")
				response := httptest.NewRecorder()
				router.ServeHTTP(response, request)
				var envelope struct {
					Data    associationPage `json:"data"`
					Message string          `json:"message"`
				}
				if err := json.Unmarshal(response.Body.Bytes(), &envelope); err != nil {
					return page, err
				}
				switch response.Code {
				case 200:
				case 400:
					return page, errors.ErrInvalidArgument.New(envelope.Message)
				case 503:
					return page, errors.ErrUnavailable.New(envelope.Message)
				default:
					t.Fatalf("HTTP status %d: %s", response.Code, response.Body.String())
				}
				return envelope.Data, nil
			case "CLI":
				args := []string{"channel", id, "session", "--limit", strconv.Itoa(limit)}
				if filter != "" {
					args = append(args, "--filter", filter)
				}
				if after != "" {
					args = append(args, "--after", after)
				}
				fs := pflag.NewFlagSet("morning", pflag.ContinueOnError)
				flags := route.Flags{}
				route.Register(fs, &flags)
				invocation, err := route.Parse(fs, &flags, args)
				if err != nil {
					return page, err
				}
				filterValue := ""
				if invocation.Query.Filter != nil {
					filterValue = *invocation.Query.Filter
				}
				afterValue := ""
				if invocation.Query.After != nil {
					afterValue = *invocation.Query.After
				}
				result, err := client.Sessions(ctx, id, platform.PageOptions{Limit: invocation.Query.Limit, After: afterValue}, filterValue)
				if err != nil {
					return page, err
				}
				raw, err := json.Marshal(result)
				if err != nil {
					return page, err
				}
				err = json.Unmarshal(raw, &page)
				return page, err
			}
			t.Fatalf("unknown surface %s", surface)
			return page, nil
		}
		for _, surface := range []string{"management", "HTTP", "CLI"} {
			t.Run(surface, func(t *testing.T) {
				for _, tc := range []struct {
					filter string
					want   []associationItem
				}{
					{`{"groupID":"group-A"}`, []associationItem{{"session-B", "group-A", "contact-A"}, {"session-C", "group-A", "contact-B"}}},
					{`{"contactID":"contact-A"}`, []associationItem{{"session-B", "group-A", "contact-A"}}},
					{`{"groupID":"group-A","contactID":"contact-B"}`, []associationItem{{"session-C", "group-A", "contact-B"}}},
					{`{"groupID":"group-A","contactID":"other-contact"}`, []associationItem{}},
					{`{"groupID":"group-%_/Case"}`, []associationItem{{"session-D", "group-%_/Case", "contact-%_/Case"}}},
					{`{"contactID":"contact-%_/case"}`, []associationItem{{"session-E", "group-%_/case", "contact-%_/case"}}},
				} {
					page, err := call(surface, id, tc.filter, "", 2)
					if err != nil || !reflect.DeepEqual(page.Items, tc.want) || page.Pagination.HasMoreAfter || page.Total == nil || *page.Total != int64(len(tc.want)) {
						t.Fatalf("%s: %+v %v; want %+v", tc.filter, page, err, tc.want)
					}
				}
				first, err := call(surface, id, `{"groupID":"group-A"}`, "", 1)
				if err != nil || len(first.Items) != 1 || first.Items[0].ID != "session-B" || !first.Pagination.HasMoreAfter {
					t.Fatalf("first: %+v %v", first, err)
				}
				second, err := call(surface, id, `{ "groupID" : "group-A" }`, first.Pagination.AfterCursor, 1)
				if err != nil || len(second.Items) != 1 || second.Items[0].ID != "session-C" || second.Pagination.HasMoreAfter {
					t.Fatalf("second: %+v %v", second, err)
				}
				if _, err := call(surface, id, `{"groupID":"other-group"}`, first.Pagination.AfterCursor, 1); err == nil || errors.Describe(err).Kind != errors.InvalidArgument {
					t.Fatalf("cross-filter cursor: %v", err)
				}
			})
		}
		for _, decl := range []struct{ name, schema string }{{"empty", ""}, {"open", `{"type":"object"}`}, {"one-key", `{"type":"object","properties":{"groupID":{"type":"string"}}}`}} {
			unsupported, shutdown := start(decl.name, decl.schema)
			for _, surface := range []string{"management", "HTTP", "CLI"} {
				filter := `{"groupID":"group-A"}`
				if decl.name == "one-key" {
					filter = `{"groupID":"group-A","contactID":"contact-A"}`
				}
				if _, err := call(surface, unsupported.ChannelID(), filter, "", 2); (err == nil || errors.Describe(err).Kind != errors.InvalidArgument) || !strings.Contains(errors.Describe(err).Detail, "Unsupported session association filter") {
					t.Fatalf("%s/%s unsupported: %v", decl.name, surface, err)
				}
				page, err := call(surface, unsupported.ChannelID(), "", "", 1)
				if err != nil || len(page.Items) != 1 || page.Items[0].ID != "session-0" || !page.Pagination.HasMoreAfter {
					t.Fatalf("%s/%s unfiltered: %+v %v", decl.name, surface, page, err)
				}
			}
			shutdown()
		}
		stop()
		taskEventually(t, func() bool { return !channels.IsOnline(base.ChannelID(id)) })
		for _, surface := range []string{"management", "HTTP", "CLI"} {
			if _, err := call(surface, id, `{"groupID":"group-A"}`, "", 2); err == nil || errors.Describe(err).Kind != errors.Unavailable {
				t.Fatalf("%s offline: %v", surface, err)
			}
		}
	})
}
