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
	"github.com/vibeidle/morning/internal/base/channelclient"
	"github.com/vibeidle/morning/internal/base/channelrpc"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	channelservice "github.com/vibeidle/morning/internal/morning/service/channel"
	eventservice "github.com/vibeidle/morning/internal/morning/service/events"
	"github.com/vibeidle/morning/internal/morning/service/link"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/tunnel"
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

func TestChannelIconReregisterPreservesExisting(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		inst := newLinkInstance(t, h)
		getChannel := func(id string) ChannelResp {
			t.Helper()
			raw := inst.request(t, http.MethodGet, "/api/v1/channels/"+id, inst.admin, "", http.StatusOK)
			var env struct {
				Data ChannelResp `json:"data"`
			}
			if err := json.Unmarshal(raw, &env); err != nil {
				t.Fatalf("unmarshal channel: %v", err)
			}
			return env.Data
		}
		register := func(body string) string {
			t.Helper()
			raw := inst.request(t, http.MethodPost, "/api/channel", inst.admin, body, http.StatusOK)
			var env struct {
				Data RegistrationResp `json:"data"`
			}
			if err := json.Unmarshal(raw, &env); err != nil {
				t.Fatalf("unmarshal registration: %v", err)
			}
			return env.Data.ChannelID
		}

		firstPlainID := register(`{"protocolVersion":1,"finger":"f-plain-first","channelType":"fixture","accountID":"plain-first","displayName":"Plain"}`)
		if got := getChannel(firstPlainID); got.Icon != nil {
			t.Fatalf("first registration omitting icon = %+v, want nil", got.Icon)
		}

		chID := register(`{"protocolVersion":1,"finger":"f-keep","channelType":"fixture","accountID":"acct-keep","selfID":"u-keep","displayName":"Keep","icon":"radio"}`)
		if got := getChannel(chID); got.Icon == nil || got.Icon.Name != "radio" {
			t.Fatalf("initial icon = %+v, want radio", got.Icon)
		}

		sameID := register(`{"protocolVersion":1,"finger":"f-keep","channelType":"fixture","accountID":"acct-keep","selfID":"u-keep","displayName":"Keep Again"}`)
		if sameID != chID {
			t.Fatalf("normal re-register ID = %q, want %q", sameID, chID)
		}
		if got := getChannel(chID); got.Icon == nil || got.Icon.Name != "radio" || got.DisplayName != "Keep Again" {
			t.Fatalf("normal re-register omitting icon lost icon: %+v", got)
		}

		reqSameID := register(`{"protocolVersion":1,"finger":"f-keep","channelType":"fixture","accountID":"acct-keep","selfID":"u-keep","displayName":"Recovered","requestedChannelID":"` + chID + `"}`)
		if reqSameID != chID {
			t.Fatalf("requestedChannelID re-register ID = %q, want %q", reqSameID, chID)
		}
		if got := getChannel(chID); got.Icon == nil || got.Icon.Name != "radio" || got.DisplayName != "Recovered" {
			t.Fatalf("requestedChannelID re-register omitting icon lost icon: %+v", got)
		}

		_ = register(`{"protocolVersion":1,"finger":"f-keep","channelType":"fixture","accountID":"acct-keep","selfID":"u-keep","displayName":"Replaced","requestedChannelID":"` + chID + `","icon":"sparkles"}`)
		if got := getChannel(chID); got.Icon == nil || got.Icon.Name != "sparkles" {
			t.Fatalf("explicit new icon on re-register = %+v, want sparkles", got.Icon)
		}

		reassignRaw := inst.request(t, http.MethodPost, "/api/v1/channels/"+chID+"/reassign-id", inst.admin, "", http.StatusOK)
		var reassignEnv struct {
			Data ChannelResp `json:"data"`
		}
		if err := json.Unmarshal(reassignRaw, &reassignEnv); err != nil {
			t.Fatal(err)
		}
		reassignedID := reassignEnv.Data.ID
		reassignedRetryID := register(`{"protocolVersion":1,"finger":"f-keep","channelType":"fixture","accountID":"acct-keep","selfID":"u-keep","displayName":"After Reassign","requestedChannelID":"` + chID + `"}`)
		if reassignedRetryID != reassignedID {
			t.Fatalf("reassigned retry ID = %q, want %q", reassignedRetryID, reassignedID)
		}
		if got := getChannel(reassignedID); got.Icon == nil || got.Icon.Name != "sparkles" {
			t.Fatalf("reassigned recovery omitting icon lost icon: %+v", got.Icon)
		}
	})
}

func TestChannelIconOwnershipClaimsAssignNewIDAndTakeOver(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		inst := newLinkInstance(t, h)
		reqID := string(base.NewChannelID())

		inst.request(t, http.MethodPost, "/api/channel", inst.admin,
			`{"protocolVersion":1,"finger":"f-alice","channelType":"fixture","accountID":"acct-alice","selfID":"uid_alice","displayName":"Alice","avatarURL":"","icon":"globe","requestedChannelID":"`+reqID+`"}`,
			http.StatusOK)

		inst.request(t, http.MethodPost, "/api/channel", inst.admin,
			`{"protocolVersion":1,"finger":"f-bob","channelType":"fixture","accountID":"acct-bob","selfID":"uid_bob","displayName":"Bob Conflict","avatarURL":"","icon":"radio","requestedChannelID":"`+reqID+`"}`,
			http.StatusConflict)

		rawClaims := inst.request(t, http.MethodGet, "/api/v1/channel-claims?status=pending", inst.admin, "", http.StatusOK)
		var claimsEnv struct {
			Data ChannelOwnershipClaimsResp `json:"data"`
		}
		if err := json.Unmarshal(rawClaims, &claimsEnv); err != nil {
			t.Fatal(err)
		}
		if len(claimsEnv.Data.Items) != 1 {
			t.Fatalf("expected 1 pending claim, got %+v", claimsEnv.Data.Items)
		}
		claim := claimsEnv.Data.Items[0]

		rawRes := inst.request(t, http.MethodPost, "/api/v1/channel-claims/"+claim.ID+"/resolve", inst.admin,
			`{"action":"assign_new_id","revision":1}`, http.StatusOK)
		var resEnv struct {
			Data ChannelOwnershipClaimResp `json:"data"`
		}
		if err := json.Unmarshal(rawRes, &resEnv); err != nil {
			t.Fatal(err)
		}
		bobAssignedID := resEnv.Data.AssignedChannelID
		if bobAssignedID == "" || bobAssignedID == reqID {
			t.Fatalf("unexpected assignedChannelID %q", bobAssignedID)
		}

		bobRaw := inst.request(t, http.MethodGet, "/api/v1/channels/"+bobAssignedID, inst.admin, "", http.StatusOK)
		var bobEnv struct {
			Data ChannelResp `json:"data"`
		}
		if err := json.Unmarshal(bobRaw, &bobEnv); err != nil {
			t.Fatal(err)
		}
		if bobEnv.Data.Icon == nil || bobEnv.Data.Icon.Name != "radio" {
			t.Fatalf("assign_new_id channel icon = %+v, want radio", bobEnv.Data.Icon)
		}

		inst.request(t, http.MethodPost, "/api/channel", inst.admin,
			`{"protocolVersion":1,"finger":"f-bob","channelType":"fixture","accountID":"acct-bob","selfID":"uid_bob","displayName":"Bob Retried","avatarURL":"","requestedChannelID":"`+reqID+`"}`,
			http.StatusOK)
		bobRetryRaw := inst.request(t, http.MethodGet, "/api/v1/channels/"+bobAssignedID, inst.admin, "", http.StatusOK)
		var bobRetryEnv struct {
			Data ChannelResp `json:"data"`
		}
		if err := json.Unmarshal(bobRetryRaw, &bobRetryEnv); err != nil {
			t.Fatal(err)
		}
		if bobRetryEnv.Data.Icon == nil || bobRetryEnv.Data.Icon.Name != "radio" {
			t.Fatalf("conflict-assigned retry omitting icon lost icon: %+v", bobRetryEnv.Data.Icon)
		}

		ownerA := base.NewMorningID()
		ownerB := base.NewMorningID()
		chTakeOverID := base.NewChannelID()
		iconRadio, err := model.EncodeChannelIcon(&model.ChannelIcon{Name: "radio"})
		if err != nil {
			t.Fatal(err)
		}
		iconSparkles, err := model.EncodeChannelIcon(&model.ChannelIcon{Name: "sparkles"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := inst.store.SaveRemoteChannelsV2(t.Context(), ownerA, []model.RemoteChannel{{
			Channel:     model.Channel{ID: chTakeOverID, MorningID: ownerA, ChannelType: "discord", AccountID: "a1", SelfID: "dc_same", Name: "Sales"},
			MorningName: "OwnerA",
		}}, nil); err != nil {
			t.Fatal(err)
		}
		res1, err := inst.store.SaveRemoteChannelsV2(t.Context(), ownerB, []model.RemoteChannel{{
			Channel:     model.Channel{ID: chTakeOverID, MorningID: ownerB, ChannelType: "discord", AccountID: "a2", SelfID: "dc_same", Name: "SalesNew", IconJSON: iconRadio},
			MorningName: "OwnerB",
		}}, nil)
		if err != nil || len(res1.Claims) != 1 || res1.Claims[0].Revision != 1 {
			t.Fatalf("first claim = %+v err=%v", res1.Claims, err)
		}
		claimID := res1.Claims[0].ID

		resDup, err := inst.store.SaveRemoteChannelsV2(t.Context(), ownerB, []model.RemoteChannel{{
			Channel:     model.Channel{ID: chTakeOverID, MorningID: ownerB, ChannelType: "discord", AccountID: "a2", SelfID: "dc_same", Name: "SalesNew", IconJSON: iconRadio},
			MorningName: "OwnerB",
		}}, nil)
		if err != nil || len(resDup.Claims) != 1 || resDup.Claims[0].Revision != 1 {
			t.Fatalf("idempotent claim repeat changed revision: %+v err=%v", resDup.Claims, err)
		}

		resUpdated, err := inst.store.SaveRemoteChannelsV2(t.Context(), ownerB, []model.RemoteChannel{{
			Channel:     model.Channel{ID: chTakeOverID, MorningID: ownerB, ChannelType: "discord", AccountID: "a2", SelfID: "dc_same", Name: "SalesNew", IconJSON: iconSparkles},
			MorningName: "OwnerB",
		}}, nil)
		if err != nil || len(resUpdated.Claims) != 1 || resUpdated.Claims[0].Revision != 2 {
			t.Fatalf("icon-only claim update should bump revision to 2, got %+v err=%v", resUpdated.Claims, err)
		}

		inst.request(t, http.MethodPost, "/api/v1/channel-claims/"+claimID+"/resolve", inst.admin,
			`{"action":"take_over","revision":2}`, http.StatusOK)
		takenRaw := inst.request(t, http.MethodGet, "/api/v1/channels/"+string(chTakeOverID), inst.admin, "", http.StatusOK)
		var takenEnv struct {
			Data ChannelResp `json:"data"`
		}
		if err := json.Unmarshal(takenRaw, &takenEnv); err != nil {
			t.Fatal(err)
		}
		if takenEnv.Data.Icon == nil || takenEnv.Data.Icon.Name != "sparkles" {
			t.Fatalf("take_over channel icon = %+v, want sparkles", takenEnv.Data.Icon)
		}
	})
}

type baselineLinkAdvertisement struct {
	ID                 base.ChannelID           `json:"id"`
	Permission         uint64                   `json:"permission"`
	Degree             int                      `json:"degree"`
	OwnerTimestamp     time.Time                `json:"ownerTimestamp"`
	MorningName        string                   `json:"morningName"`
	MorningID          base.MorningID           `json:"morningID"`
	Type               string                   `json:"type"`
	AccountID          string                   `json:"accountID"`
	SelfID             string                   `json:"selfID,omitempty"`
	Name               string                   `json:"name"`
	DisplayName        string                   `json:"displayName"`
	AvatarURL          string                   `json:"avatarURL"`
	Payload            jsontext.Value           `json:"payload,omitzero"`
	HasOwnerBackup     bool                     `json:"hasOwnerBackup,omitempty"`
	Online             bool                     `json:"online"`
	Visited            []base.MorningID         `json:"visited,omitempty"`
	DirectoryOwnerID   base.MorningID           `json:"directoryOwnerID,omitempty"`
	DirectorySyncEpoch int64                    `json:"directorySyncEpoch,omitempty"`
	DirectorySeq       int64                    `json:"directorySeq,omitempty"`
	ToolsError         string                   `json:"toolsError,omitempty"`
	Tools              []channelclient.ToolSpec `json:"tools"`
}

type baselineLinkOffer struct {
	ID             base.ChannelID   `json:"id"`
	Permission     uint64           `json:"permission"`
	Hops           int              `json:"hops"`
	MorningID      base.MorningID   `json:"morningID"`
	MorningName    string           `json:"morningName"`
	Type           string           `json:"type"`
	AccountID      string           `json:"accountID"`
	SelfID         string           `json:"selfID,omitempty"`
	Name           string           `json:"name"`
	DisplayName    string           `json:"displayName"`
	AvatarURL      string           `json:"avatarURL"`
	Payload        jsontext.Value   `json:"payload,omitzero"`
	HasOwnerBackup bool             `json:"hasOwnerBackup,omitempty"`
	Online         bool             `json:"online"`
	OwnerOffline   bool             `json:"ownerOffline,omitempty"`
	Visited        []base.MorningID `json:"visited"`
}

func newBaselineLinkTunnelHandler(t *testing.T, onChannels func(method string, items []baselineLinkAdvertisement), onOffers func(method string, items []baselineLinkOffer), onReject func(path, body string)) http.Handler {
	t.Helper()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case (r.Method == http.MethodPut || r.Method == http.MethodPatch) && r.URL.Path == "/channels":
			var raw bytes.Buffer
			_, _ = raw.ReadFrom(r.Body)
			var input struct {
				Items    []baselineLinkAdvertisement `json:"items"`
				Channels []base.ChannelID            `json:"channels"`
			}
			if err := json.Unmarshal(raw.Bytes(), &input, json.RejectUnknownMembers(true)); err != nil {
				onReject(r.Method+" "+r.URL.Path, raw.String())
				http.Error(w, "Invalid advertisement", http.StatusBadRequest)
				return
			}
			onChannels(r.Method, input.Items)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"accepted":true}`))
		case (r.Method == http.MethodPut || r.Method == http.MethodPatch) && r.URL.Path == "/offers":
			var raw bytes.Buffer
			_, _ = raw.ReadFrom(r.Body)
			var input struct {
				Items    []baselineLinkOffer `json:"items"`
				Channels []base.ChannelID    `json:"channels"`
			}
			if err := json.Unmarshal(raw.Bytes(), &input, json.RejectUnknownMembers(true)); err != nil {
				onReject(r.Method+" "+r.URL.Path, raw.String())
				http.Error(w, "Invalid catalog offers", http.StatusBadRequest)
				return
			}
			onOffers(r.Method, input.Items)
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusNoContent)
		}
	})
}

func TestChannelIconLinkBaselineCompatibilityAndBidirectionalNegotiation(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		t.Run("baseline_peer_inbound_and_outbound_omits_icon", func(t *testing.T) {
			inst := newLinkInstance(t, databasetest.Open(t, h.Backend()))
			plainCh := attachLinkedSource(t, inst, "plain-user")
			iconCh := attachLinkedSource(t, inst, "icon-user")
			iconJSON, err := model.EncodeChannelIcon(&model.ChannelIcon{Name: "radio"})
			if err != nil {
				t.Fatal(err)
			}
			iconCh.IconJSON = iconJSON
			if _, err := inst.store.SaveInfo(t.Context(), iconCh); err != nil {
				t.Fatal(err)
			}

			type channelPush struct {
				method string
				items  []baselineLinkAdvertisement
			}
			type offerPush struct {
				method string
				items  []baselineLinkOffer
			}

			baselineID := base.NewMorningID()
			rejectCh := make(chan string, 16)
			inChannels := make(chan channelPush, 32)
			inOffers := make(chan offerPush, 32)

			baselineIdentity := link.EncodeIdentity(link.Identity{
				ID:      baselineID,
				Name:    "BaselinePeerInbound",
				Version: link.Version,
			})
			inboundSess, err := tunnel.DialClient(t.Context(), inst.server.Client(), inst.server.URL+link.Path, http.Header{
				"Authorization":     {"Bearer " + inst.admin},
				link.IdentityHeader: {baselineIdentity},
			})
			if err != nil {
				t.Fatalf("baseline inbound dial failed: %v", err)
			}
			defer inboundSess.Close()
			inSrv := &http.Server{
				Handler: newBaselineLinkTunnelHandler(
					t,
					func(method string, items []baselineLinkAdvertisement) { inChannels <- channelPush{method, items} },
					func(method string, items []baselineLinkOffer) { inOffers <- offerPush{method, items} },
					func(path, body string) { rejectCh <- path + ": " + body },
				),
				ReadHeaderTimeout: 5 * time.Second,
			}
			go func() { _ = inboundSess.Serve(inSrv) }()
			defer inSrv.Close()

			waitChan := func(ch <-chan channelPush, rejCh <-chan string, match func(channelPush) bool, label string) {
				t.Helper()
				deadline := time.After(5 * time.Second)
				for {
					select {
					case rej := <-rejCh:
						t.Fatalf("baseline peer rejected %s: %s", label, rej)
					case p := <-ch:
						if match(p) {
							return
						}
					case <-deadline:
						t.Fatalf("timed out waiting for %s", label)
					}
				}
			}
			waitOffer := func(ch <-chan offerPush, rejCh <-chan string, match func(offerPush) bool, label string) {
				t.Helper()
				deadline := time.After(5 * time.Second)
				for {
					select {
					case rej := <-rejCh:
						t.Fatalf("baseline peer rejected %s: %s", label, rej)
					case p := <-ch:
						if match(p) {
							return
						}
					case <-deadline:
						t.Fatalf("timed out waiting for %s", label)
					}
				}
			}
			hasChannelDisplay := func(items []baselineLinkAdvertisement, id base.ChannelID, want string) bool {
				for _, item := range items {
					if item.ID == id && item.DisplayName == want {
						return true
					}
				}
				return false
			}
			hasOfferDisplay := func(items []baselineLinkOffer, id base.ChannelID, want string) bool {
				for _, item := range items {
					if item.ID == id && item.DisplayName == want {
						return true
					}
				}
				return false
			}

			waitChan(inChannels, rejectCh, func(p channelPush) bool {
				return p.method == http.MethodPut && len(p.items) >= 2
			}, "inbound PUT /channels >= 2")
			waitOffer(inOffers, rejectCh, func(p offerPush) bool {
				return p.method == http.MethodPut && len(p.items) >= 2
			}, "inbound PUT /offers >= 2")

			iconCh.DisplayName = "Icon Updated For Patch"
			if _, err := inst.store.SaveInfo(t.Context(), iconCh); err != nil {
				t.Fatal(err)
			}
			inst.links.NotifyDirectoryUpdated(iconCh.ID)
			waitChan(inChannels, rejectCh, func(p channelPush) bool {
				return hasChannelDisplay(p.items, iconCh.ID, "Icon Updated For Patch")
			}, "inbound /channels updated displayName")
			waitOffer(inOffers, rejectCh, func(p offerPush) bool {
				return hasOfferDisplay(p.items, iconCh.ID, "Icon Updated For Patch")
			}, "inbound /offers updated displayName")

			outBaselineID := base.NewMorningID()
			outChannels := make(chan channelPush, 32)
			outOffers := make(chan offerPush, 32)
			outRejectCh := make(chan string, 16)
			acceptsShares := true
			outPeerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set(link.IdentityHeader, link.EncodeIdentity(link.Identity{
					ID:            outBaselineID,
					Name:          "BaselinePeerOutbound",
					Version:       link.Version,
					AcceptsShares: &acceptsShares,
				}))
				sess, err := tunnel.Upgrade(w, r)
				if err != nil {
					return
				}
				defer sess.Close()
				srv := &http.Server{
					Handler: newBaselineLinkTunnelHandler(
						t,
						func(method string, items []baselineLinkAdvertisement) { outChannels <- channelPush{method, items} },
						func(method string, items []baselineLinkOffer) { outOffers <- offerPush{method, items} },
						func(path, body string) { outRejectCh <- path + ": " + body },
					),
					ReadHeaderTimeout: 5 * time.Second,
				}
				_ = sess.Serve(srv)
				_ = srv.Close()
			}))
			defer outPeerSrv.Close()

			inst.request(t, http.MethodPost, "/api/v1/remotes", inst.admin,
				`{"url":"`+outPeerSrv.URL+`","key":"baseline-key"}`, http.StatusOK)
			waitChan(outChannels, outRejectCh, func(p channelPush) bool {
				return p.method == http.MethodPut
			}, "outbound initial PUT /channels")
			waitOffer(outOffers, outRejectCh, func(p offerPush) bool {
				return p.method == http.MethodPut
			}, "outbound initial PUT /offers")

			inst.request(t, http.MethodPut, "/api/v1/remotes/"+string(outBaselineID)+"/shares", inst.admin,
				`{"channelPermissions":[{"channelID":"`+string(plainCh.ID)+`","readOnly":true},{"channelID":"`+string(iconCh.ID)+`","readOnly":true}]}`,
				http.StatusOK)
			waitChan(outChannels, outRejectCh, func(p channelPush) bool {
				return len(p.items) >= 2
			}, "outbound /channels >= 2 after shares")
			waitOffer(outOffers, outRejectCh, func(p offerPush) bool {
				return len(p.items) >= 2
			}, "outbound /offers >= 2 after shares")

			iconCh.DisplayName = "Icon Updated For Outbound Patch"
			if _, err := inst.store.SaveInfo(t.Context(), iconCh); err != nil {
				t.Fatal(err)
			}
			inst.links.NotifyDirectoryUpdated(iconCh.ID)
			waitChan(outChannels, outRejectCh, func(p channelPush) bool {
				return hasChannelDisplay(p.items, iconCh.ID, "Icon Updated For Outbound Patch")
			}, "outbound /channels updated displayName")
			waitOffer(outOffers, outRejectCh, func(p offerPush) bool {
				return hasOfferDisplay(p.items, iconCh.ID, "Icon Updated For Outbound Patch")
			}, "outbound /offers updated displayName")
		})

		t.Run("capable_peers_propagate_icon_bidirectionally_full_and_patch", func(t *testing.T) {
			a, b := linkPair(t, databasetest.Open(t, h.Backend()))
			chFromB := attachLinkedSource(t, b, "cap-b-alice")
			iconRadio, err := model.EncodeChannelIcon(&model.ChannelIcon{Name: "radio"})
			if err != nil {
				t.Fatal(err)
			}
			chFromB.IconJSON = iconRadio
			if _, err := b.store.SaveInfo(t.Context(), chFromB); err != nil {
				t.Fatal(err)
			}

			chFromA := attachLinkedSource(t, a, "cap-a-bob")
			iconGlobe, err := model.EncodeChannelIcon(&model.ChannelIcon{Name: "globe"})
			if err != nil {
				t.Fatal(err)
			}
			chFromA.IconJSON = iconGlobe
			if _, err := a.store.SaveInfo(t.Context(), chFromA); err != nil {
				t.Fatal(err)
			}

			a.add(t, b, b.admin)
			awaitRemoteChannel(t, a, chFromB.ID, true)

			bMorning, err := b.store.Morning(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			a.request(t, http.MethodPut, "/api/v1/remotes/"+string(bMorning.ID)+"/shares", a.admin,
				`{"channelPermissions":[{"channelID":"`+string(chFromA.ID)+`","readOnly":true}]}`, http.StatusOK)
			awaitRemoteChannel(t, b, chFromA.ID, true)

			assertRemoteIcon := func(inst *linkInstance, id base.ChannelID, peerID base.MorningID, wantName string) {
				t.Helper()
				deadline := time.Now().Add(5 * time.Second)
				for time.Now().Before(deadline) {
					raw := inst.request(t, http.MethodGet, "/api/v1/channels/"+string(id), inst.admin, "", http.StatusOK)
					var chEnv struct {
						Data ChannelResp `json:"data"`
					}
					_ = json.Unmarshal(raw, &chEnv)
					offersRaw := inst.request(t, http.MethodGet, "/api/v1/remotes/"+string(peerID)+"/channels", inst.admin, "", http.StatusOK)
					var offersEnv struct {
						Data RemoteChannelsResp `json:"data"`
					}
					_ = json.Unmarshal(offersRaw, &offersEnv)
					var offerIconName string
					for _, item := range offersEnv.Data.Items {
						if item.ChannelID == string(id) && item.Icon != nil {
							offerIconName = item.Icon.Name
						}
					}
					if chEnv.Data.Icon != nil && chEnv.Data.Icon.Name == wantName && offerIconName == wantName {
						return
					}
					time.Sleep(25 * time.Millisecond)
				}
				t.Fatalf("channel %s icon did not converge to %q on peer", id, wantName)
			}

			aMorning, err := a.store.Morning(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			assertRemoteIcon(a, chFromB.ID, bMorning.ID, "radio")
			assertRemoteIcon(b, chFromA.ID, aMorning.ID, "globe")

			iconSparkles, err := model.EncodeChannelIcon(&model.ChannelIcon{Name: "sparkles"})
			if err != nil {
				t.Fatal(err)
			}
			chFromB.IconJSON = iconSparkles
			if _, err := b.store.SaveInfo(t.Context(), chFromB); err != nil {
				t.Fatal(err)
			}
			b.links.NotifyDirectoryUpdated(chFromB.ID)

			chFromA.IconJSON = iconSparkles
			if _, err := a.store.SaveInfo(t.Context(), chFromA); err != nil {
				t.Fatal(err)
			}
			a.links.NotifyDirectoryUpdated(chFromA.ID)

			assertRemoteIcon(a, chFromB.ID, bMorning.ID, "sparkles")
			assertRemoteIcon(b, chFromA.ID, aMorning.ID, "sparkles")
		})
	})
}
