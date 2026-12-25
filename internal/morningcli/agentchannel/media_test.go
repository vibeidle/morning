package agentchannel

import (
	"bytes"
	"context"
	"encoding/base64"
	json "encoding/json/v2"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/morningcli/provider"
	"github.com/vibeidle/morning/internal/morningcli/query/querytest"
	"github.com/vibeidle/morning/pkg/channel"
)

// TestProviderMediaReadableThroughMorning runs serially because startMorning sets MORNING_HOME.
func TestProviderMediaReadableThroughMorning(t *testing.T) {
	origin := startMorning(t)
	key := operatorKey(t, origin)
	cliHome := t.TempDir()
	local, reader := openIndex(t, cliHome)

	pngData, err := base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAFgwJ/lK3VAAAAAElFTkSuQmCC")
	if err != nil {
		t.Fatalf("decode png: %v", err)
	}
	at := time.Now().UTC()
	session := &provider.Session{
		Agent: "claude", NativeID: "image-session", Title: "Image", CreatedAt: at, UpdatedAt: at,
		Threads: []*provider.Thread{{NativeID: "image-session", Inputs: []provider.Input{{
			NativeID: "image-input", Text: "look", Time: at,
			Media: []provider.Media{{NativeID: "image-input.image.0", Name: "pic.png", MIMEType: "image/png", Data: pngData}},
		}}}},
	}
	if _, err := querytest.CommitSession(t.Context(), local, session); err != nil {
		t.Fatalf("CommitSession: %v", err)
	}

	service, err := New(Options{Agent: "claude", Home: cliHome, Server: origin, APIKey: "api-key", AccountID: testScope, Reader: reader})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- service.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("service run: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Error("channel service did not stop")
		}
	})
	waitFor(t, 10*time.Second, "channel online", func() bool { return service.State().Phase == channel.PhaseOnline })
	channelResource := channelID(t, origin, key)

	status, data := apiDo(t, origin, bearer(key), http.MethodGet, "/api/v1/channels/"+channelResource+"/sessions/claude:image-session/messages?limit=10", "")
	if status != http.StatusOK {
		t.Fatalf("messages = %d (%s)", status, data)
	}
	var messages struct {
		Items []struct {
			Media []struct {
				URL      string `json:"url"`
				Type     string `json:"type"`
				MIMEType string `json:"mimeType"`
			} `json:"media"`
		} `json:"items"`
	}
	if err := json.Unmarshal(data, &messages); err != nil || len(messages.Items) != 1 || len(messages.Items[0].Media) != 1 {
		t.Fatalf("messages = %s (%v)", data, err)
	}
	media := messages.Items[0].Media[0]
	prefix := "media://"
	if media.Type != "image" || media.MIMEType != "image/png" || !strings.HasPrefix(media.URL, prefix) {
		t.Fatalf("media = %+v", media)
	}
	filePath := strings.TrimPrefix(media.URL, prefix)

	response, err := http.Get(origin + "/files/" + filePath)
	if err != nil {
		t.Fatalf("GET file: %v", err)
	}
	body, _ := io.ReadAll(response.Body)
	response.Body.Close()
	if response.StatusCode != http.StatusOK || !bytes.Equal(body, pngData) {
		t.Fatalf("GET file = %d %d bytes", response.StatusCode, len(body))
	}
	if got := response.Header.Get("Content-Type"); got != "image/png" {
		t.Fatalf("Content-Type = %q", got)
	}

	head, err := http.Head(origin + "/files/" + filePath)
	if err != nil {
		t.Fatalf("HEAD file: %v", err)
	}
	head.Body.Close()
	if head.StatusCode != http.StatusOK || head.ContentLength != int64(len(pngData)) {
		t.Fatalf("HEAD = %d length %d", head.StatusCode, head.ContentLength)
	}

	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, origin+"/files/"+filePath, nil)
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	request.Header.Set("Range", "bytes=1-3")
	ranged, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("Range: %v", err)
	}
	rangedBody, _ := io.ReadAll(ranged.Body)
	ranged.Body.Close()
	if ranged.StatusCode != http.StatusPartialContent || !bytes.Equal(rangedBody, pngData[1:4]) {
		t.Fatalf("Range = %d %q", ranged.StatusCode, rangedBody)
	}

	resolveBody := `{"refs":["` + media.URL + `"]}`
	status, data = apiDo(t, origin, nil, http.MethodPost, "/files", resolveBody)
	if status != http.StatusOK {
		t.Fatalf("resolve = %d (%s)", status, data)
	}
	var resolved struct {
		Items []struct {
			URL   string `json:"url"`
			Error string `json:"error"`
		} `json:"items"`
	}
	if err := json.Unmarshal(data, &resolved); err != nil || len(resolved.Items) != 1 {
		t.Fatalf("resolve = %s (%v)", data, err)
	}
	if resolved.Items[0].Error != "" || resolved.Items[0].URL != "/files/"+filePath {
		t.Fatalf("resolved = %+v", resolved.Items[0])
	}

	fileID, _, _ := strings.Cut(filePath, "/")
	fileID, _, _ = strings.Cut(fileID, ".")
	if err := os.Remove(filepath.Join(cliHome, "files", fileID)); err != nil {
		t.Fatalf("remove derived file: %v", err)
	}
	missing, err := http.Get(origin + "/files/" + filePath)
	if err != nil {
		t.Fatalf("GET missing: %v", err)
	}
	missing.Body.Close()
	if missing.StatusCode != http.StatusNotFound {
		t.Fatalf("missing file = %d, want 404", missing.StatusCode)
	}
	status, data = apiDo(t, origin, nil, http.MethodPost, "/files", resolveBody)
	if status != http.StatusOK {
		t.Fatalf("resolve missing = %d (%s)", status, data)
	}
	if err := json.Unmarshal(data, &resolved); err != nil || len(resolved.Items) != 1 || resolved.Items[0].Error != "not_found" {
		t.Fatalf("resolve missing = %s (%v)", data, err)
	}
}
