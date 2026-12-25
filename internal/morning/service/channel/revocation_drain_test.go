package channel

import (
	"context"
	json "encoding/json/v2"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	sdk "github.com/vibeidle/morning/pkg/channel"
	channelmodel "github.com/vibeidle/morning/pkg/channel/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/tunnel"
)

// TestChannelKeyRevocationWhileOtherCommitDrains holds one Channel's database cleanup even after cancellation.
// The other Channel must disconnect on the credential scan, before its heartbeat expires.
func TestChannelKeyRevocationWhileOtherCommitDrains(t *testing.T) {
	t.Parallel()
	for _, reason := range []string{"expired-heartbeat", "revoked-key"} {
		t.Run(reason, func(t *testing.T) {
			t.Parallel()
			dbtest.RunSQLite(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
				f := newKeyFixture(t, store)
				a, c := f.key(t, false), f.key(t, false)
				connect := func(key, account string) (string, *tunnel.Session) {
					t.Helper()
					raw := keyRequest(t, f.server.Client(), f.server.URL, key, "", "", "POST", "/api/channel", `{"protocolVersion":1,"finger":"installation","channelType":"test","accountID":"`+account+`"}`, 200)
					var registration struct {
						Data struct {
							ChannelID string `json:"channelID"`
						} `json:"data"`
					}
					if err := json.Unmarshal(raw, &registration); err != nil {
						t.Fatal(err)
					}
					source, err := sdk.New(sdk.Config{MorningURL: f.server.URL, Info: channelmodel.Info{ChannelType: "test", AccountID: account}})
					if err != nil {
						t.Fatal(err)
					}
					id := registration.Data.ChannelID
					connection, err := tunnel.DialClient(t.Context(), f.server.Client(), f.server.URL+"/api/channel/tunnel", http.Header{"Authorization": {"Bearer " + key}, "X-Channel-ID": {id}, "X-Finger": {"installation"}})
					if err != nil {
						t.Fatal(err)
					}
					server := &http.Server{Handler: source}
					served := make(chan struct{})
					go func() { defer close(served); _ = connection.Serve(server) }()
					t.Cleanup(func() { connection.Close(); server.Close(); <-served })
					waitKeyState(t, func() bool { return f.manager.IsOnline(base.ChannelID(id)) })
					return id, connection
				}
				_, x := connect(a.Key, "x")
				yID, y := connect(c.Key, "y")
				entered, release := make(chan struct{}), make(chan struct{})
				if err := handle.Write().Callback().Update().Before("gorm:begin_transaction").Register("test:slow_channel_commit", func(tx *gorm.DB) {
					if tx.Statement.Table == "channels" {
						close(entered)
						select {
						case <-release:
						case <-tx.Statement.Context.Done():
							<-release
						}
					}
				}); err != nil {
					t.Fatal(err)
				}
				requestContext, cancel := context.WithCancel(t.Context())
				done := make(chan error, 1)
				go func() {
					req, err := http.NewRequestWithContext(requestContext, "POST", f.server.URL+"/api/channel/events", strings.NewReader(`{"events":[{"type":"channel.updated","data":{"displayName":"slow"}}]}`))
					if err != nil {
						done <- err
						return
					}
					req.Header.Set("Authorization", "Bearer "+c.Key)
					req.Header.Set("X-Channel-ID", yID)
					req.Header.Set("X-Finger", "installation")
					req.Header.Set("Content-Type", "application/json")
					resp, err := f.server.Client().Do(req)
					if resp != nil {
						_, _ = io.Copy(io.Discard, resp.Body)
						resp.Body.Close()
					}
					done <- err
				}()
				defer func() {
					close(release)
					cancel()
					<-done
				}()
				select {
				case <-entered:
				case err := <-done:
					done <- err
					t.Fatalf("event request ended before database barrier: %v", err)
				case <-time.After(2 * time.Second):
					t.Fatal("event did not reach the database barrier")
				}
				if reason == "expired-heartbeat" {
					AgeReadyHeartbeatForTest(t, f.manager, base.ChannelID(yID))
				} else {
					c.Status = model.APIKeyStatusDisabled
					if _, err := f.keys.Update(t.Context(), c); err != nil {
						t.Fatal(err)
					}
					select {
					case <-y.Done():
					case <-time.After(time.Second):
						t.Fatal("revoked Y connection remained open")
					}
				}
				a.Status = model.APIKeyStatusDisabled
				if _, err := f.keys.Update(t.Context(), a); err != nil {
					t.Fatal(err)
				}
				select {
				case <-x.Done():
				case <-time.After(time.Second):
					t.Fatal("revoked X connection remains open while another Channel commit drains")
				}
			})
		})
	}
}
