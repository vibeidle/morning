package http

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/base/channelrpc"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	channelservice "github.com/vibeidle/morning/internal/morning/service/channel"
	eventservice "github.com/vibeidle/morning/internal/morning/service/events"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
)

func TestChannelIconLifecycleAndValidation(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		hub, err := eventservice.New()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = hub.Close() })
		channels, err := channelservice.New(8, channelservice.ToolConfig{
			Timeout:        5 * time.Second,
			TimeoutMax:     time.Minute,
			RetentionDays:  7,
			RetentionCount: 1000,
		}, store, nil, hub)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = channels.Close() })

		svc := &Service{channels: channels}
		router := gin.New()
		router.Use(func(c *gin.Context) {
			ctx := context.WithValue(c.Request.Context(), channelSocketKey{}, true)
			ctx = auth.WithPrincipal(ctx, &auth.Principal{Kind: auth.LocalAdmin, Subject: "admin", Admin: true})
			c.Request = c.Request.WithContext(ctx)
			c.Next()
		})
		router.POST("/api/channel", svc.handleRegisterChannel)
		router.GET("/api/channel/tunnel", svc.channelSession, svc.handleTunnel)
		router.POST("/api/channel/events", svc.channelSession, svc.handleReportEvent)
		router.GET("/api/v1/channels", svc.handleChannels)
		router.GET("/api/v1/channels/:channelID", svc.handleChannel)

		srv := httptest.NewServer(router)
		defer srv.Close()

		getChannelRaw := func(id string) map[string]any {
			t.Helper()
			resp, err := http.Get(srv.URL + "/api/v1/channels/" + id)
			if err != nil {
				t.Fatalf("GET channel: %v", err)
			}
			defer resp.Body.Close()
			var env struct {
				Code string         `json:"code"`
				Data map[string]any `json:"data"`
			}
			if err := json.UnmarshalRead(resp.Body, &env); err != nil || resp.StatusCode != http.StatusOK || env.Code != "ok" {
				t.Fatalf("GET channel failed: status=%d env=%+v err=%v", resp.StatusCode, env, err)
			}
			return env.Data
		}

		regResp, err := http.Post(srv.URL+"/api/channel", "application/json", bytes.NewBufferString(`{"protocolVersion":1,"finger":"f-lucide","channelType":"custom-radio","accountID":"acct-lucide","displayName":"Radio","icon":"radio"}`))
		if err != nil {
			t.Fatal(err)
		}
		var regEnv struct {
			Code string           `json:"code"`
			Data RegistrationResp `json:"data"`
		}
		if err := json.UnmarshalRead(regResp.Body, &regEnv); err != nil || regResp.StatusCode != http.StatusOK || regEnv.Code != "ok" {
			t.Fatalf("register lucide failed: status=%d env=%+v err=%v", regResp.StatusCode, regEnv, err)
		}
		regResp.Body.Close()
		chID := regEnv.Data.ChannelID

		detail := getChannelRaw(chID)
		iconMap, ok := detail["icon"].(map[string]any)
		if !ok || iconMap["name"] != "radio" {
			t.Fatalf("GET channel icon = %#v, want {name: radio}", detail["icon"])
		}

		for _, badIcon := range []string{
			`""`,
			`"Bad_Icon!"`,
			`{"path":"M0 0\"><script>alert(1)</script>"}`,
			`{"path":"M0 0L10 10","viewBox":"0 0 24"}`,
			`{"path":"M0 0L10 10","mode":"invalid"}`,
			`123`,
		} {
			body := `{"protocolVersion":1,"finger":"f-bad","channelType":"custom-bad","accountID":"acct-bad","displayName":"Bad","icon":` + badIcon + `}`
			resp, err := http.Post(srv.URL+"/api/channel", "application/json", bytes.NewBufferString(body))
			if err != nil {
				t.Fatal(err)
			}
			var errEnv struct {
				Code string `json:"code"`
			}
			_ = json.UnmarshalRead(resp.Body, &errEnv)
			resp.Body.Close()
			if resp.StatusCode != http.StatusBadRequest || errEnv.Code != "common.invalid_argument" {
				t.Fatalf("bad icon %s: status=%d code=%q, want 400 common.invalid_argument", badIcon, resp.StatusCode, errEnv.Code)
			}
		}

		stream, err := channelrpc.DialWebSocket(t.Context(), srv.URL+"/api/channel/tunnel", http.Header{
			"X-Channel-ID": {chID},
			"X-Finger":     {"f-lucide"},
		})
		if err != nil {
			t.Fatalf("DialWebSocket: %v", err)
		}
		peer := channelrpc.NewPeer(stream, channelrpc.PeerOptions{
			Handler: func(_ context.Context, method string, _ jsontext.Value) (any, error) {
				switch method {
				case channelrpc.MethodInitialize:
					return channelrpc.InitializeResult{ProtocolVersion: channelrpc.Subprotocol}, nil
				case channelrpc.MethodToolsList:
					return map[string]any{"tools": []map[string]any{{"name": "channel.info"}}}, nil
				case channelrpc.MethodChannelInfo:
					return map[string]any{
						"displayName": "Radio Live",
						"icon":        map[string]any{"path": "M4 12h16M12 4v16", "mode": "fill"},
					}, nil
				default:
					return nil, &channelrpc.RPCError{Code: channelrpc.CodeMethodNotFound, Message: "not found"}
				}
			},
		})
		defer peer.Close()

		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			if channels.IsOnline(base.ChannelID(chID)) {
				break
			}
			time.Sleep(15 * time.Millisecond)
		}
		if !channels.IsOnline(base.ChannelID(chID)) {
			t.Fatal("channel did not become online")
		}

		detail = getChannelRaw(chID)
		iconMap, ok = detail["icon"].(map[string]any)
		if !ok || iconMap["path"] != "M4 12h16M12 4v16" || iconMap["viewBox"] != "0 0 24 24" || iconMap["mode"] != "fill" {
			t.Fatalf("after channel.info icon = %#v, want normalized SVG", detail["icon"])
		}

		postEvents := func(payload string) (int, string) {
			t.Helper()
			req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL+"/api/channel/events", bytes.NewBufferString(payload))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("X-Channel-ID", chID)
			req.Header.Set("X-Finger", "f-lucide")
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			var evEnv struct {
				Data struct {
					Events []struct {
						Notification string `json:"notification"`
					} `json:"events"`
				} `json:"data"`
			}
			_ = json.UnmarshalRead(resp.Body, &evEnv)
			note := ""
			if len(evEnv.Data.Events) > 0 {
				note = evEnv.Data.Events[0].Notification
			}
			return resp.StatusCode, note
		}

		status, note := postEvents(`{"events":[{"type":"channel.updated","data":{"displayName":"Radio Renamed"}}]}`)
		if status != http.StatusOK || note == "rejected" {
			t.Fatalf("channel.updated without icon failed: status=%d note=%q", status, note)
		}
		detail = getChannelRaw(chID)
		iconMap, ok = detail["icon"].(map[string]any)
		if !ok || iconMap["path"] != "M4 12h16M12 4v16" || detail["displayName"] != "Radio Renamed" {
			t.Fatalf("channel.updated without icon lost icon: %#v", detail)
		}

		status, note = postEvents(`{"events":[{"type":"channel.updated","data":{"icon":{"path":"M0 0<script>"}}}]}`)
		if status != http.StatusOK || note != "rejected" {
			t.Fatalf("channel.updated with XSS icon: status=%d note=%q, want 200 rejected", status, note)
		}
		detail = getChannelRaw(chID)
		iconMap, ok = detail["icon"].(map[string]any)
		if !ok || iconMap["path"] != "M4 12h16M12 4v16" {
			t.Fatalf("rejected channel.updated mutated icon: %#v", detail["icon"])
		}

		status, note = postEvents(`{"events":[{"type":"channel.updated","data":{"icon":"sparkles"}}]}`)
		if status != http.StatusOK || note == "rejected" {
			t.Fatalf("channel.updated with lucide icon failed: status=%d note=%q", status, note)
		}
		detail = getChannelRaw(chID)
		iconMap, ok = detail["icon"].(map[string]any)
		if !ok || iconMap["name"] != "sparkles" || iconMap["path"] != nil {
			t.Fatalf("channel.updated with lucide icon = %#v, want {name: sparkles}", detail["icon"])
		}

		noIconResp, err := http.Post(srv.URL+"/api/channel", "application/json", bytes.NewBufferString(`{"protocolVersion":1,"finger":"f-plain","channelType":"custom-plain","accountID":"acct-plain","displayName":"Plain"}`))
		if err != nil {
			t.Fatal(err)
		}
		var plainEnv struct {
			Code string           `json:"code"`
			Data RegistrationResp `json:"data"`
		}
		if err := json.UnmarshalRead(noIconResp.Body, &plainEnv); err != nil || noIconResp.StatusCode != http.StatusOK {
			t.Fatalf("plain register failed: status=%d err=%v", noIconResp.StatusCode, err)
		}
		noIconResp.Body.Close()
		plainDetail := getChannelRaw(plainEnv.Data.ChannelID)
		if _, hasIcon := plainDetail["icon"]; hasIcon {
			t.Fatalf("plain channel should omit icon, got %#v", plainDetail["icon"])
		}
	})
}

func TestChannelIconPropagatesOverLink(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		a, b := linkPair(t, databasetest.Open(t, h.Backend()))
		ch := attachLinkedSource(t, b, "icon-alice")
		iconJSON, err := model.EncodeChannelIcon(&model.ChannelIcon{
			Path:    "M4 12h16M12 4v16",
			ViewBox: "0 0 24 24",
			Mode:    "fill",
		})
		if err != nil {
			t.Fatal(err)
		}
		ch.IconJSON = iconJSON
		if _, err := b.store.SaveInfo(t.Context(), ch); err != nil {
			t.Fatal(err)
		}

		a.add(t, b, b.admin)
		awaitRemoteChannel(t, a, ch.ID, true)

		raw := a.request(t, "GET", "/api/v1/channels/"+string(ch.ID), a.admin, "", http.StatusOK)
		var chEnv struct {
			Data ChannelResp `json:"data"`
		}
		if err := json.Unmarshal(raw, &chEnv); err != nil {
			t.Fatalf("unmarshal remote channel: %v raw=%s", err, raw)
		}
		if chEnv.Data.Icon == nil || chEnv.Data.Icon.Path != "M4 12h16M12 4v16" || chEnv.Data.Icon.ViewBox != "0 0 24 24" || chEnv.Data.Icon.Mode != "fill" {
			t.Fatalf("remote channel icon = %+v, want propagated SVG icon", chEnv.Data.Icon)
		}

		bMorning, err := b.store.Morning(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		offersRaw := a.request(t, "GET", "/api/v1/remotes/"+string(bMorning.ID)+"/channels", a.admin, "", http.StatusOK)
		var offersEnv struct {
			Data RemoteChannelsResp `json:"data"`
		}
		if err := json.Unmarshal(offersRaw, &offersEnv); err != nil {
			t.Fatalf("unmarshal remote offers: %v raw=%s", err, offersRaw)
		}
		var found *RemoteChannelOfferResp
		for i := range offersEnv.Data.Items {
			if offersEnv.Data.Items[i].ChannelID == string(ch.ID) {
				found = &offersEnv.Data.Items[i]
				break
			}
		}
		if found == nil || found.Icon == nil || found.Icon.Path != "M4 12h16M12 4v16" || found.Icon.Mode != "fill" {
			t.Fatalf("remote offer icon = %+v, want propagated SVG icon", found)
		}
	})
}
