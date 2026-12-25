package agentchannel

import (
	"context"
	json "encoding/json/v2"
	"strings"
	"testing"
	"time"

	"github.com/spf13/pflag"

	"github.com/vibeidle/morning/internal/morningcli/platform"
	"github.com/vibeidle/morning/internal/morningcli/provider"
	"github.com/vibeidle/morning/internal/morningcli/query/querytest"
	"github.com/vibeidle/morning/internal/morningcli/route"
	"github.com/vibeidle/morning/pkg/channel"
	channelmodel "github.com/vibeidle/morning/pkg/channel/model"
)

// TestNativeIDsThroughChannelHTTPAndCLI runs serially because startMorning sets MORNING_HOME.
func TestNativeIDsThroughChannelHTTPAndCLI(t *testing.T) {
	origin := startMorning(t)
	apiKey := operatorKey(t, origin)
	st, reader := newReader(t)
	native := []string{"", "\x00", "\xff", "\u2003", "~", "~b.AA", "a:b/c", "x.turn", strings.Repeat("a", 511), strings.Repeat("b", 512)}
	session := &provider.Session{Agent: "claude", NativeID: "root/colon:", Threads: []*provider.Thread{{NativeID: "root/colon:"}}}
	for _, raw := range native {
		key := provider.NativeKey(raw)
		session.Threads[0].Inputs = append(session.Threads[0].Inputs, provider.Input{NativeID: key, Text: key})
	}
	if _, err := querytest.CommitSession(t.Context(), st, session); err != nil {
		t.Fatal(err)
	}
	tools := newService(t, reader, st.Home())
	owner := "claude:root/colon:"
	service, err := New(Options{Agent: "claude", Home: st.Home(), Server: origin, APIKey: "api-key", AccountID: testScope, Reader: reader})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- service.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	waitFor(t, 5*time.Second, "native identity Channel online", func() bool { return service.State().Phase == channel.PhaseOnline })
	if id := channelID(t, origin, apiKey); id != service.ChannelID() {
		t.Fatalf("registered Channel mismatch: %s", id)
	}
	client, err := platform.New(origin, apiKey)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	for _, raw := range native {
		id := provider.NativeKey(raw)
		flags := pflag.NewFlagSet("morning", pflag.ContinueOnError)
		var options route.Flags
		route.Register(flags, &options)
		invocation, err := route.Parse(flags, &options, []string{"session", owner, "message", id, "--json"})
		if err != nil || len(invocation.Route.IDs) != 2 || invocation.Route.IDs[1] != id {
			t.Fatalf("CLI altered ID %q: %+v %v", id, invocation, err)
		}
		message, _, err := client.Message(t.Context(), service.ChannelID(), owner, id)
		if err != nil || message.ID != id || message.SessionID != owner {
			t.Fatalf("HTTP ID %q: %+v %v", id, message, err)
		}
		args, err := json.Marshal(map[string]string{"sessionID": owner, "messageID": id})
		if err != nil {
			t.Fatal(err)
		}
		status, data := callTool(t, tools, "message.get", string(args))
		var got channelmodel.Message
		if err := json.Unmarshal(data, &got); err != nil || status != 200 || got.ID != id || got.Content != id {
			t.Fatalf("Channel ID %q: %d %s %v", id, status, data, err)
		}
	}
}
