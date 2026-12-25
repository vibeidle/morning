package channel_test

import (
	"context"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/base/channelclient"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	service "github.com/vibeidle/morning/internal/morning/service/channel"
	"github.com/vibeidle/morning/internal/testutil/channeltest"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

type cancelSource struct{ entered, exited chan struct{} }

func (*cancelSource) Info(context.Context) (model.Channel, error) {
	return model.Channel{ChannelType: "mock", AccountID: "script-cancel"}, nil
}
func (s *cancelSource) SendMessage(ctx context.Context, _ channelclient.SendReq) (channelclient.SendResp, error) {
	close(s.entered)
	<-ctx.Done()
	close(s.exited)
	return channelclient.SendResp{}, ctx.Err()
}
func TestRuntimeSendCancellationReachesSource(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		manager, err := service.New(2, service.ToolConfig{Timeout: time.Second, TimeoutMax: time.Second, RetentionDays: 7, RetentionCount: 100}, store, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := manager.Close(); err != nil {
				t.Error(err)
			}
		})
		source := &cancelSource{entered: make(chan struct{}), exited: make(chan struct{})}
		channeltest.Connect(t, manager, source, nil)
		rows, err := manager.ListChannels(t.Context(), model.Page{Limit: 10})
		if err != nil || len(rows) != 1 {
			t.Fatal(rows, err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		request := streamRequest(rows[0].ID, base.NewToolCallID())
		request.CancelWithCaller = true
		done := make(chan error, 1)
		go func() { _, err := manager.SendMessage(ctx, request); done <- err }()
		select {
		case <-source.entered:
		case <-time.After(time.Second):
			t.Fatal("send did not enter source")
		}
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Fatal("send cancellation lost", err)
		}
		select {
		case <-source.exited:
		case <-time.After(100 * time.Millisecond):
			t.Fatal("source send detached after runtime cancellation")
		}
		receipt, err := manager.ToolCall(t.Context(), request.CallID)
		if err != nil || receipt.Status != "failed" {
			t.Fatal("canceled send receipt", receipt, err)
		}
	})
}
