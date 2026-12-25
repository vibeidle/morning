package channel_test

import (
	"context"
	"os"

	"github.com/vibeidle/morning/pkg/channel"
	"github.com/vibeidle/morning/pkg/channel/model"
)

// ExampleNew uses an HTTP API key with channelAccess permission. Unix sockets need no key.
func ExampleNew() {
	service, err := channel.New(channel.Config{MorningURL: "http://localhost:8080", Key: os.Getenv("MORNING_API_KEY"), StateDir: "channel-sessions", Info: model.Info{ChannelType: "example", AccountID: "account-1", SelfID: "self-1", DisplayName: "Example"}})
	if err != nil {
		panic(err)
	}
	err = service.Tool(model.ToolSpec{Name: "example.hello", ReadOnly: true, InputSchema: []byte(`{"type":"object","additionalProperties":false}`)}, func(ctx context.Context, call *channel.Call) error {
		return call.JSON(map[string]string{"greeting": "hello"})
	})
	if err != nil {
		panic(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := service.Run(ctx); err != nil {
		panic(err)
	}
	// Output:
}
