package route

import (
	"reflect"
	"testing"

	"github.com/spf13/pflag"

	"github.com/vibeidle/morning/pkg/errors"
)

func parseArgs(t *testing.T, args ...string) (Invocation, error) {
	t.Helper()
	fs := pflag.NewFlagSet("morning", pflag.ContinueOnError)
	fs.SetOutput(nil)
	var flags Flags
	Register(fs, &flags)
	return Parse(fs, &flags, args)
}

func TestParseRoutes(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		args []string
		want Invocation
	}{
		{name: "default status", args: nil, want: Invocation{Kind: KindStatus}},
		{name: "status", args: []string{"status"}, want: Invocation{Kind: KindStatus}},
		{name: "status agent", args: []string{"status", "--agent", "codex"}, want: Invocation{Kind: KindStatus, Agent: "codex"}},
		{name: "enable positional", args: []string{"enable", "claude"}, want: Invocation{Kind: KindEnable, Agent: "claude"}},
		{name: "enable flag", args: []string{"enable", "--agent", "pi"}, want: Invocation{Kind: KindEnable, Agent: "pi"}},
		{name: "disable all", args: []string{"disable", "--all"}, want: Invocation{Kind: KindDisable, All: true}},
		{name: "start", args: []string{"start", "--agent", "claude"}, want: Invocation{Kind: KindStart, Agent: "claude"}},
		{name: "start foreground", args: []string{"start", "--agent", "claude", "--foreground"}, want: Invocation{Kind: KindStart, Agent: "claude", Foreground: true}},
		{name: "stop", args: []string{"stop", "--agent", "claude"}, want: Invocation{Kind: KindStop, Agent: "claude"}},
		{name: "help", args: []string{"--help"}, want: Invocation{Kind: KindHelp}},
		{name: "version", args: []string{"--version"}, want: Invocation{Kind: KindVersion}},

		{
			name: "session list",
			args: []string{"session"},
			want: Invocation{Kind: KindRoute, Route: Route{Scope: ScopeLocal, Resource: ResourceSession, List: true}, Query: Query{Limit: 20}},
		},
		{
			name: "session detail",
			args: []string{"session", "a/b"},
			want: Invocation{Kind: KindRoute, Route: Route{Scope: ScopeLocal, Resource: ResourceSession, IDs: []string{"a/b"}}},
		},
		{
			name: "dash keeps help as id",
			args: []string{"session", "--", "--help"},
			want: Invocation{Kind: KindRoute, Route: Route{Scope: ScopeLocal, Resource: ResourceSession, IDs: []string{"--help"}}},
		},
		{
			name: "create is action",
			args: []string{"session", "create"},
			want: Invocation{Kind: KindRoute, Route: Route{Scope: ScopeLocal, Resource: ResourceSession, Action: ActionCreate}},
		},
		{
			name: "dash keeps create as id",
			args: []string{"session", "--", "create"},
			want: Invocation{Kind: KindRoute, Route: Route{Scope: ScopeLocal, Resource: ResourceSession, IDs: []string{"create"}}},
		},
		{
			name: "dash before id and noun",
			args: []string{"session", "--limit", "5", "--", "create", "message"},
			want: Invocation{
				Kind:  KindRoute,
				Route: Route{Scope: ScopeLocal, Resource: ResourceMessage, List: true, IDs: []string{"create"}},
				Query: Query{Limit: 5},
			},
		},
		{
			name: "message list",
			args: []string{"session", "s1", "message"},
			want: Invocation{Kind: KindRoute, Route: Route{Scope: ScopeLocal, Resource: ResourceMessage, List: true, IDs: []string{"s1"}}, Query: Query{Limit: 20}},
		},
		{
			name: "message detail",
			args: []string{"session", "s1", "message", "m1"},
			want: Invocation{Kind: KindRoute, Route: Route{Scope: ScopeLocal, Resource: ResourceMessage, IDs: []string{"s1", "m1"}}},
		},
		{
			name: "submessage list",
			args: []string{"session", "s1", "message", "m1", "submessage"},
			want: Invocation{Kind: KindRoute, Route: Route{Scope: ScopeLocal, Resource: ResourceSubmessage, List: true, IDs: []string{"s1", "m1"}}, Query: Query{Limit: 20}},
		},
		{
			name: "subsession detail",
			args: []string{"session", "s1", "subsession", "sub1"},
			want: Invocation{Kind: KindRoute, Route: Route{Scope: ScopeLocal, Resource: ResourceSubsession, IDs: []string{"s1", "sub1"}}},
		},
		{
			name: "send action",
			args: []string{"session", "s1", "send"},
			want: Invocation{Kind: KindRoute, Route: Route{Scope: ScopeLocal, Resource: ResourceSession, IDs: []string{"s1"}, Action: ActionSend}},
		},
		{
			name: "cancel action",
			args: []string{"session", "s1", "cancel"},
			want: Invocation{Kind: KindRoute, Route: Route{Scope: ScopeLocal, Resource: ResourceSession, IDs: []string{"s1"}, Action: ActionCancel}},
		},
		{
			name: "dash keeps send as id",
			args: []string{"session", "--", "send"},
			want: Invocation{Kind: KindRoute, Route: Route{Scope: ScopeLocal, Resource: ResourceSession, IDs: []string{"send"}}},
		},
		{
			name: "limit at lower bound",
			args: []string{"session", "--limit", "1"},
			want: Invocation{Kind: KindRoute, Route: Route{Scope: ScopeLocal, Resource: ResourceSession, List: true}, Query: Query{Limit: 1}},
		},
		{
			name: "limit at upper bound",
			args: []string{"session", "--limit", "500"},
			want: Invocation{Kind: KindRoute, Route: Route{Scope: ScopeLocal, Resource: ResourceSession, List: true}, Query: Query{Limit: 500}},
		},
		{
			name: "message filters",
			args: []string{"session", "s1", "message", "--subsession", "sub", "--sender", "u", "--start", "t0", "--end", "t1", "--type", "text", "--keyword", "k", "--limit", "5", "--after", "c1"},
			want: Invocation{
				Kind:  KindRoute,
				Route: Route{Scope: ScopeLocal, Resource: ResourceMessage, List: true, IDs: []string{"s1"}},
				Query: Query{Subsession: new("sub"), Sender: new("u"), Start: new("t0"), End: new("t1"), Type: new("text"), Keyword: new("k"), Limit: 5, After: new("c1")},
			},
		},
		{
			name: "filter",
			args: []string{"session", "--filter", `{"agent":"claude"}`},
			want: Invocation{
				Kind:  KindRoute,
				Route: Route{Scope: ScopeLocal, Resource: ResourceSession, List: true},
				Query: Query{Filter: new(`{"agent":"claude"}`), Limit: 20},
			},
		},

		{
			name: "channel list",
			args: []string{"channel"},
			want: Invocation{Kind: KindRoute, Route: Route{Scope: ScopeChannel, Resource: ResourceChannel, List: true}, Query: Query{Limit: 100}},
		},
		{
			name: "channel detail",
			args: []string{"channel", "c1"},
			want: Invocation{Kind: KindRoute, Route: Route{Scope: ScopeChannel, ChannelID: "c1", Resource: ResourceChannel}},
		},
		{
			name: "dash keeps help as channel id",
			args: []string{"channel", "--", "--help"},
			want: Invocation{Kind: KindRoute, Route: Route{Scope: ScopeChannel, ChannelID: "--help", Resource: ResourceChannel}},
		},
		{
			name: "channel session list",
			args: []string{"channel", "c1", "session"},
			want: Invocation{Kind: KindRoute, Route: Route{Scope: ScopeChannel, ChannelID: "c1", Resource: ResourceSession, List: true}, Query: Query{Limit: 20}},
		},
		{
			name: "channel message list",
			args: []string{"channel", "c1", "session", "s1", "message"},
			want: Invocation{Kind: KindRoute, Route: Route{Scope: ScopeChannel, ChannelID: "c1", Resource: ResourceMessage, List: true, IDs: []string{"s1"}}, Query: Query{Limit: 20}},
		},
		{
			name: "channel contact list",
			args: []string{"channel", "c1", "contact"},
			want: Invocation{Kind: KindRoute, Route: Route{Scope: ScopeChannel, ChannelID: "c1", Resource: ResourceContact, List: true}, Query: Query{Limit: 100}},
		},
		{
			name: "channel contact detail",
			args: []string{"channel", "c1", "contact", "p1"},
			want: Invocation{Kind: KindRoute, Route: Route{Scope: ScopeChannel, ChannelID: "c1", Resource: ResourceContact, IDs: []string{"p1"}}},
		},
		{
			name: "channel group list",
			args: []string{"channel", "c1", "group"},
			want: Invocation{Kind: KindRoute, Route: Route{Scope: ScopeChannel, ChannelID: "c1", Resource: ResourceGroup, List: true}, Query: Query{Limit: 100}},
		},
		{
			name: "channel group detail",
			args: []string{"channel", "c1", "group", "g1"},
			want: Invocation{Kind: KindRoute, Route: Route{Scope: ScopeChannel, ChannelID: "c1", Resource: ResourceGroup, IDs: []string{"g1"}}},
		},
		{
			name: "channel member list",
			args: []string{"channel", "c1", "group", "g1", "member"},
			want: Invocation{Kind: KindRoute, Route: Route{Scope: ScopeChannel, ChannelID: "c1", Resource: ResourceMember, List: true, IDs: []string{"g1"}}, Query: Query{Limit: 100}},
		},
		{
			name: "channel tool list has no paging",
			args: []string{"channel", "c1", "tool"},
			want: Invocation{Kind: KindRoute, Route: Route{Scope: ScopeChannel, ChannelID: "c1", Resource: ResourceTool, List: true}},
		},
		{
			name: "channel tool detail",
			args: []string{"channel", "c1", "tool", "session.list"},
			want: Invocation{Kind: KindRoute, Route: Route{Scope: ScopeChannel, ChannelID: "c1", Resource: ResourceTool, IDs: []string{"session.list"}}},
		},
		{
			name: "json flag",
			args: []string{"session", "--json"},
			want: Invocation{Kind: KindRoute, JSON: true, Route: Route{Scope: ScopeLocal, Resource: ResourceSession, List: true}, Query: Query{Limit: 20}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseArgs(t, tt.args...)
			if err != nil {
				t.Fatalf("Parse(%v) error = %v", tt.args, err)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("Parse(%v) = %+v, want %+v", tt.args, got, tt.want)
			}
		})
	}
}

func TestParseUsageErrors(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		args []string
	}{
		{name: "unknown command", args: []string{"bogus"}},
		{name: "status takes no arguments", args: []string{"status", "extra"}},
		{name: "start requires agent", args: []string{"start"}},
		{name: "stop requires agent", args: []string{"stop"}},
		{name: "stop takes no foreground", args: []string{"stop", "--agent", "claude", "--foreground"}},
		{name: "start takes no arguments", args: []string{"start", "--agent", "claude", "extra"}},
		{name: "enable requires target", args: []string{"enable"}},
		{name: "enable rejects both agent and all", args: []string{"enable", "claude", "--all"}},
		{name: "enable rejects unknown agent", args: []string{"enable", "unknown"}},
		{name: "enable rejects positional and flag", args: []string{"enable", "claude", "--agent", "codex"}},
		{name: "unknown session noun", args: []string{"session", "s1", "bogus"}},
		{name: "extra message token", args: []string{"session", "s1", "message", "m1", "bogus"}},
		{name: "subsession requires id", args: []string{"session", "s1", "subsession"}},
		{name: "create takes no path", args: []string{"session", "create", "message"}},
		{name: "send takes no path", args: []string{"session", "s1", "send", "extra"}},
		{name: "channel unknown noun", args: []string{"channel", "c1", "bogus"}},
		{name: "channel detail takes one id", args: []string{"channel", "c1", "c2", "c3"}},
		{name: "contact takes one id", args: []string{"channel", "c1", "contact", "p1", "p2"}},
		{name: "member detail is not supported", args: []string{"channel", "c1", "group", "g1", "member", "m1"}},
		{name: "tool takes one name", args: []string{"channel", "c1", "tool", "a", "b"}},
		{name: "limit below range", args: []string{"session", "--limit", "0"}},
		{name: "limit above range", args: []string{"session", "--limit", "501"}},
		{name: "negative limit", args: []string{"session", "--limit", "-1"}},
		{name: "after before exclusive", args: []string{"session", "--after", "a", "--before", "b"}},
		{name: "filter on detail", args: []string{"session", "s1", "--filter", "{}"}},
		{name: "filter not an object", args: []string{"session", "--filter", "1"}},
		{name: "filter invalid json", args: []string{"session", "--filter", "{"}},
		{name: "message flag on session list", args: []string{"session", "--subsession", "s"}},
		{name: "paging on tool list", args: []string{"channel", "c1", "tool", "--limit", "5"}},
		{name: "paging on detail", args: []string{"channel", "c1", "--limit", "5"}},
		{name: "flag after dash is an id", args: []string{"session", "--", "--limit", "5"}},
		{name: "unknown flag", args: []string{"session", "--bogus"}},
		{name: "empty session id", args: []string{"session", ""}},
		{name: "empty session id before noun", args: []string{"session", "", "message"}},
		{name: "empty message id", args: []string{"session", "s1", "message", ""}},
		{name: "empty submessage parent id", args: []string{"session", "s1", "message", "", "submessage"}},
		{name: "empty subsession id", args: []string{"session", "s1", "subsession", ""}},
		{name: "empty id after dash", args: []string{"session", "--", ""}},
		{name: "empty channel id", args: []string{"channel", ""}},
		{name: "empty channel id before noun", args: []string{"channel", "", "session"}},
		{name: "empty channel session id", args: []string{"channel", "c1", "session", "s1", "subsession", ""}},
		{name: "empty contact id", args: []string{"channel", "c1", "contact", ""}},
		{name: "empty group id", args: []string{"channel", "c1", "group", ""}},
		{name: "empty member group id", args: []string{"channel", "c1", "group", "", "member"}},
		{name: "empty tool name", args: []string{"channel", "c1", "tool", ""}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := parseArgs(t, tt.args...)
			if err == nil {
				t.Fatalf("Parse(%v) succeeded, want usage error", tt.args)
			}
			if !errors.Is(err, ErrUsage) {
				t.Fatalf("Parse(%v) error = %v, want ErrUsage", tt.args, err)
			}
		})
	}
}

func TestParseJSONModeOnUsageError(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name string
		args []string
		want bool
	}{
		{name: "limit before json", args: []string{"--json", "session", "--limit", "0"}, want: true},
		{name: "json after unknown path", args: []string{"bogus", "--json"}, want: true},
		{name: "json after unknown flag", args: []string{"--bogus", "--json"}, want: true},
		{name: "json=1 on error", args: []string{"--bogus", "--json=1"}, want: true},
		{name: "json=True on error", args: []string{"--bogus", "--json=True"}, want: true},
		{name: "json=0 on error", args: []string{"--bogus", "--json=0"}, want: false},
		{name: "json=False on error", args: []string{"--bogus", "--json=False"}, want: false},
		{name: "json=false on error", args: []string{"--bogus", "--json=false"}, want: false},
		{name: "json=invalid on error", args: []string{"--bogus", "--json=invalid"}, want: false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			inv, err := parseArgs(t, tt.args...)
			if err == nil {
				t.Fatalf("Parse(%v) succeeded, want usage error", tt.args)
			}
			if inv.JSON != tt.want {
				t.Fatalf("Parse(%v).JSON = %v, want %v", tt.args, inv.JSON, tt.want)
			}
			if got := JSONRequested(tt.args); got != tt.want {
				t.Fatalf("JSONRequested(%v) = %v, want %v", tt.args, got, tt.want)
			}
		})
	}
}

func TestParseJSONAfterDashIsID(t *testing.T) {
	t.Parallel()
	inv, err := parseArgs(t, "session", "--", "--json")
	if err != nil {
		t.Fatalf("Parse error = %v", err)
	}
	if inv.JSON {
		t.Fatal("--json after -- must not enable JSON output")
	}
	if !reflect.DeepEqual(inv.Route.IDs, []string{"--json"}) {
		t.Fatalf("IDs = %v, want the literal --json ID", inv.Route.IDs)
	}
}

func TestParsePathHelp(t *testing.T) {
	t.Parallel()
	tool, err := parseArgs(t, "channel", "c1", "tool", "--help")
	if err != nil {
		t.Fatalf("tool help error = %v", err)
	}
	if tool.Kind != KindHelp || tool.Help == nil {
		t.Fatalf("tool help = %+v, want path help", tool)
	}
	if tool.Help.Usage != "morning channel <ref> tool" {
		t.Fatalf("tool usage = %q", tool.Help.Usage)
	}
	for _, flag := range tool.Help.Flags {
		if flag.Name == "limit" || flag.Name == "filter" {
			t.Fatalf("tool help lists rejected flag --%s", flag.Name)
		}
	}
	if len(tool.Help.Children) != 1 || tool.Help.Children[0] != "morning channel <ref> tool <name>" {
		t.Fatalf("tool children = %v", tool.Help.Children)
	}

	message, err := parseArgs(t, "session", "s1", "message", "--help")
	if err != nil {
		t.Fatalf("message help error = %v", err)
	}
	names := make(map[string]bool)
	for _, flag := range message.Help.Flags {
		names[flag.Name] = true
	}
	if !names["keyword"] || !names["limit"] || names["filter"] {
		t.Fatalf("message help flags = %v", names)
	}

	start, err := parseArgs(t, "start", "--help")
	if err != nil {
		t.Fatalf("start help error = %v", err)
	}
	if start.Help == nil || start.Help.Usage != "morning agent-session start" {
		t.Fatalf("start help = %+v", start.Help)
	}
	foundForeground := false
	for _, flag := range start.Help.Flags {
		if flag.Name == "foreground" {
			foundForeground = true
		}
	}
	if !foundForeground {
		t.Fatalf("start help misses --foreground: %+v", start.Help.Flags)
	}

	root, err := parseArgs(t, "--help")
	if err != nil {
		t.Fatalf("root help error = %v", err)
	}
	if root.Kind != KindHelp || root.Help != nil {
		t.Fatalf("root help = %+v, want nil Help for the root", root)
	}
}
