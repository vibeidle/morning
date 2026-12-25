package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/vibeidle/morning/pkg/channel"
	"github.com/vibeidle/morning/pkg/channel/model"
	"github.com/vibeidle/morning/pkg/id"
)

func TestCommunityChannelBudgetsAndProtocol(t *testing.T) {
	t.Parallel()

	goBytes, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatalf("read main.go: %v", err)
	}
	goLines := strings.Count(string(goBytes), "\n")
	if goLines > 300 {
		t.Fatalf("examples/community-channel/main.go has %d lines, exceeds 300 LOC cap", goLines)
	}

	uiBytes, err := os.ReadFile("ui/index.html")
	if err != nil {
		t.Fatalf("read ui/index.html: %v", err)
	}
	uiLines := strings.Count(string(uiBytes), "\n")
	if uiLines > 500 {
		t.Fatalf("examples/community-channel/ui/index.html has %d lines, exceeds 500 LOC cap", uiLines)
	}
	if len(uiBytes) > 25_600 {
		t.Fatalf("examples/community-channel/ui/index.html is %d bytes, exceeds 25,600 B cap", len(uiBytes))
	}

	svc, store, err := newCommunityService(channel.Config{MorningURL: "http://127.0.0.1:8080"})
	if err != nil {
		t.Fatalf("newCommunityService: %v", err)
	}

	callTool := func(name string, args any) map[string]any {
		t.Helper()
		rawArgs, err := json.Marshal(args)
		if err != nil {
			t.Fatal(err)
		}
		body, err := json.Marshal(map[string]any{
			"callID":    id.NewTypeID("call"),
			"name":      name,
			"arguments": jsontext.Value(rawArgs),
		})
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, "/call", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		svc.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("tool %s status=%d body=%s", name, rec.Code, rec.Body.String())
		}
		var env struct {
			Code string         `json:"code"`
			Data map[string]any `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil || env.Code != "ok" {
			t.Fatalf("decode tool %s: %v (code=%q)", name, err, env.Code)
		}
		return env.Data
	}

	listRec := httptest.NewRecorder()
	svc.ServeHTTP(listRec, httptest.NewRequest(http.MethodGet, "/resources", nil))
	if listRec.Code != http.StatusOK {
		t.Fatalf("GET /resources status=%d body=%s", listRec.Code, listRec.Body.String())
	}
	var listEnv struct {
		Code string                   `json:"code"`
		Data model.ResourceListResult `json:"data"`
	}
	if err := json.Unmarshal(listRec.Body.Bytes(), &listEnv); err != nil || listEnv.Code != "ok" {
		t.Fatalf("decode /resources: %v (code=%q)", err, listEnv.Code)
	}
	if len(listEnv.Data.Resources) != 1 || listEnv.Data.Resources[0].URI != model.UIManifestResourceURI || listEnv.Data.Resources[0].MIMEType != model.UIManifestMIMEType {
		t.Fatalf("unexpected /resources: %+v", listEnv.Data.Resources)
	}

	readReq := httptest.NewRequest(http.MethodPost, "/resources/read", strings.NewReader(`{"uri":"ui://manifest"}`))
	readReq.Header.Set("Content-Type", "application/json")
	readRec := httptest.NewRecorder()
	svc.ServeHTTP(readRec, readReq)
	if readRec.Code != http.StatusOK {
		t.Fatalf("POST /resources/read status=%d body=%s", readRec.Code, readRec.Body.String())
	}
	var readEnv struct {
		Code string                   `json:"code"`
		Data model.ResourceReadResult `json:"data"`
	}
	if err := json.Unmarshal(readRec.Body.Bytes(), &readEnv); err != nil || readEnv.Code != "ok" || len(readEnv.Data.Contents) != 1 {
		t.Fatalf("decode /resources/read: %v body=%s", err, readRec.Body.String())
	}
	var manifest model.UIManifest
	if err := json.Unmarshal([]byte(readEnv.Data.Contents[0].Text), &manifest); err != nil {
		t.Fatalf("unmarshal UI manifest: %v", err)
	}
	if manifest.UI == nil || manifest.UI.Bridge != 1 || manifest.UI.Document != "media://"+store.docFileID {
		t.Fatalf("unexpected UI manifest: %+v", manifest)
	}

	fileRec := httptest.NewRecorder()
	svc.ServeHTTP(fileRec, httptest.NewRequest(http.MethodGet, "/files/"+store.docFileID, nil))
	if fileRec.Code != http.StatusOK {
		t.Fatalf("GET /files/%s status=%d", store.docFileID, fileRec.Code)
	}
	gotSum := sha256.Sum256(fileRec.Body.Bytes())
	if hex.EncodeToString(gotSum[:]) != manifest.UI.SHA256 {
		t.Fatalf("SHA-256 mismatch between /files and UI manifest")
	}

	spaces := callTool("community.spaces", map[string]any{})
	if len(spaces["spaces"].([]any)) != 2 {
		t.Fatalf("expected 2 spaces, got %v", spaces["spaces"])
	}

	reacted := callTool("community.react", map[string]any{"messageID": "m-1", "emoji": "🔥"})
	reactMap := reacted["reactions"].(map[string]any)
	if len(reactMap["🔥"].([]any)) != 1 {
		t.Fatalf("expected reaction added, got %v", reactMap)
	}

	sent := callTool(model.ToolMessageSend, map[string]any{
		"sessionID":    "room-ann",
		"subsessionID": "th-1",
		"contents":     []map[string]any{{"content": "Thread reply from test"}},
	})
	if len(sent["messages"].([]any)) != 1 {
		t.Fatalf("expected 1 sent message, got %v", sent)
	}

	threadPage := callTool(model.ToolMessageList, map[string]any{"sessionID": "room-ann", "subsessionID": "th-1"})
	if len(threadPage["items"].([]any)) != 3 {
		t.Fatalf("expected 3 thread messages after send, got %d", len(threadPage["items"].([]any)))
	}
}
