package cli

import (
	"bytes"
	"reflect"
	"strings"
	"testing"

	channelmodel "github.com/vibeidle/morning/pkg/channel/model"

	"github.com/spf13/pflag"

	"github.com/vibeidle/morning/internal/morningcli/route"
)

func TestRenderNextPageCommandWithReservedWordID(t *testing.T) {
	t.Parallel()
	cursor := "CURSOR"
	before := func() *string { value := cursor; return &value }
	tests := []struct {
		name string
		inv  route.Invocation
		want route.Invocation
	}{
		{
			name: "reserved action as session id",
			inv: route.Invocation{
				Route: route.Route{Scope: route.ScopeLocal, Resource: route.ResourceMessage, List: true, IDs: []string{"create"}},
				Query: route.Query{Limit: 1},
			},
			want: route.Invocation{
				Route: route.Route{Scope: route.ScopeLocal, Resource: route.ResourceMessage, List: true, IDs: []string{"create"}},
				Query: route.Query{Limit: 1, Before: before()},
			},
		},
		{
			name: "resource word as session id",
			inv: route.Invocation{
				Route: route.Route{Scope: route.ScopeLocal, Resource: route.ResourceMessage, List: true, IDs: []string{"message"}},
				Query: route.Query{Limit: 1},
			},
			want: route.Invocation{
				Route: route.Route{Scope: route.ScopeLocal, Resource: route.ResourceMessage, List: true, IDs: []string{"message"}},
				Query: route.Query{Limit: 1, Before: before()},
			},
		},
		{
			name: "flag shape as session id",
			inv: route.Invocation{
				Route: route.Route{Scope: route.ScopeLocal, Resource: route.ResourceMessage, List: true, IDs: []string{"--help"}},
				Query: route.Query{Limit: 1},
			},
			want: route.Invocation{
				Route: route.Route{Scope: route.ScopeLocal, Resource: route.ResourceMessage, List: true, IDs: []string{"--help"}},
				Query: route.Query{Limit: 1, Before: before()},
			},
		},
		{
			name: "flag shape as message id",
			inv: route.Invocation{
				Route: route.Route{Scope: route.ScopeLocal, Resource: route.ResourceSubmessage, List: true, IDs: []string{"create", "--help"}},
				Query: route.Query{Limit: 1},
			},
			want: route.Invocation{
				Route: route.Route{Scope: route.ScopeLocal, Resource: route.ResourceSubmessage, List: true, IDs: []string{"create", "--help"}},
				Query: route.Query{Limit: 1, Before: before()},
			},
		},
		{
			name: "flag shape as channel id",
			inv: route.Invocation{
				Route: route.Route{Scope: route.ScopeChannel, ChannelID: "--help", Resource: route.ResourceSession, List: true},
				Query: route.Query{Limit: 1},
			},
			want: route.Invocation{
				Route: route.Route{Scope: route.ScopeChannel, ChannelID: "--help", Resource: route.ResourceSession, List: true},
				Query: route.Query{Limit: 1, Before: before()},
			},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			command := nextPageCommand(test.inv, "before", cursor)
			parsed := parseNextPageCommand(t, command)
			if !reflect.DeepEqual(parsed.Route, test.want.Route) {
				t.Fatalf("route = %+v, want %+v (command %q)", parsed.Route, test.want.Route, command)
			}
			if !reflect.DeepEqual(parsed.Query, test.want.Query) {
				t.Fatalf("query = %+v, want %+v (command %q)", parsed.Query, test.want.Query, command)
			}
		})
	}
}

func parseNextPageCommand(t *testing.T, command string) route.Invocation {
	t.Helper()
	fields := strings.Fields(command)
	args := make([]string, 0, len(fields)-1)
	for _, field := range fields[1:] {
		args = append(args, strings.Trim(field, "'"))
	}
	fs := pflag.NewFlagSet("morning", pflag.ContinueOnError)
	flags := route.Flags{}
	route.Register(fs, &flags)
	invocation, err := route.Parse(fs, &flags, args)
	if err != nil {
		t.Fatalf("parse %q: %v", command, err)
	}
	return invocation
}

func TestSessionIndexingRendering(t *testing.T) {
	var output bytes.Buffer
	session := channelmodel.Session{ID: "codex:pending", Name: "Pending", IndexingState: "indexing"}
	if err := renderSessions(&output, []channelmodel.Session{session}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), "[indexing]") {
		t.Fatalf("list hides indexing state: %s", output.String())
	}
	output.Reset()
	if err := renderSessionDetail(&output, session); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), "indexing") {
		t.Fatalf("detail hides indexing state: %s", output.String())
	}
}

func TestMessagePayloadToleratesMalformedRichField(t *testing.T) {
	t.Parallel()
	msg := channelmodel.Message{
		ID:      "m1",
		Type:    channelmodel.MessageTypeText,
		Content: "reply text",
		Payload: []byte(`{"quote":{"messageID":"m0","senderName":"Alice","content":"hi"},"poll":{"question":"x","options":"bad"},"meta":"bad"}`),
	}
	got := messageBody(msg)
	if !strings.Contains(got, "> [Quote|Alice]") || !strings.Contains(got, "reply text") {
		t.Fatalf("messageBody lost quote on malformed sibling field: %q", got)
	}
}
