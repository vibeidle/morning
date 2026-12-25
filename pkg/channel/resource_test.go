package channel

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/v2"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/vibeidle/morning/pkg/channel/model"
	"github.com/vibeidle/morning/pkg/errors"
)

func newTestResourceService(t *testing.T) *Service {
	t.Helper()
	svc, err := New(Config{
		MorningURL: "http://127.0.0.1:8080",
		Info:       model.Info{ChannelType: "mock", AccountID: "acct-1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	return svc
}

func TestServiceResourceRegistrationValidation(t *testing.T) {
	t.Parallel()
	svc := newTestResourceService(t)
	noop := func(context.Context) (model.ResourceContent, error) {
		return model.ResourceContent{Text: "ok"}, nil
	}

	for _, badURI := range []string{"", "   ", "manifest", "://missing-scheme", "ui://has space", "ui://has\nnewline", "ui://has\ttab"} {
		if err := svc.Resource(model.ResourceSpec{URI: badURI, Name: "r"}, noop); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Errorf("URI %q: got %v, want ErrInvalidArgument", badURI, err)
		}
	}
	for _, badName := range []string{"", "   ", "\xff"} {
		if err := svc.Resource(model.ResourceSpec{URI: "res://valid", Name: badName}, noop); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Errorf("Name %q: got %v, want ErrInvalidArgument", badName, err)
		}
	}
	if err := svc.Resource(model.ResourceSpec{URI: "res://nil-handler", Name: "r"}, nil); !errors.Is(err, errors.ErrInvalidArgument) {
		t.Fatalf("nil handler: got %v, want ErrInvalidArgument", err)
	}
	neg := int64(-1)
	if err := svc.Resource(model.ResourceSpec{URI: "res://neg-size", Name: "r", Size: &neg}, noop); !errors.Is(err, errors.ErrInvalidArgument) {
		t.Fatalf("negative size: got %v, want ErrInvalidArgument", err)
	}

	if err := svc.Resource(model.ResourceSpec{URI: "res://one", Name: "one"}, noop); err != nil {
		t.Fatalf("valid registration failed: %v", err)
	}
	if err := svc.Resource(model.ResourceSpec{URI: "res://one", Name: "one-dup"}, noop); !errors.Is(err, errors.ErrConflict) {
		t.Fatalf("duplicate URI: got %v, want ErrConflict", err)
	}

	svc.mu.Lock()
	svc.running = true
	svc.mu.Unlock()
	if err := svc.Resource(model.ResourceSpec{URI: "res://late", Name: "late"}, noop); !errors.Is(err, errors.ErrConflict) {
		t.Fatalf("post-Run registration: got %v, want ErrConflict", err)
	}
}

func TestServiceUIHelper(t *testing.T) {
	t.Parallel()
	svc := newTestResourceService(t)
	sha := strings.Repeat("a", 64)
	manifest := model.UIManifest{
		BuiltinView: "conversation",
		UI: &model.CustomUI{
			Document: "media://file_01",
			SHA256:   sha,
			Bridge:   1,
			Title:    "Custom View",
			Header:   model.CustomUIHeaderView,
		},
	}
	if err := svc.UI(manifest); err != nil {
		t.Fatalf("svc.UI: %v", err)
	}
	if err := svc.UI(manifest); !errors.Is(err, errors.ErrConflict) {
		t.Fatalf("duplicate svc.UI: got %v, want ErrConflict", err)
	}

	rec := httptest.NewRecorder()
	svc.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/resources", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /resources status=%d body=%s", rec.Code, rec.Body.String())
	}
	var listEnv struct {
		Code string                   `json:"code"`
		Data model.ResourceListResult `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &listEnv); err != nil {
		t.Fatalf("decode /resources: %v", err)
	}
	if listEnv.Code != "ok" || len(listEnv.Data.Resources) != 1 {
		t.Fatalf("unexpected list result: %+v", listEnv)
	}
	spec := listEnv.Data.Resources[0]
	if spec.URI != model.UIManifestResourceURI || spec.Name != "ui-manifest" || spec.MIMEType != model.UIManifestMIMEType || spec.Size == nil || *spec.Size <= 0 {
		t.Fatalf("unexpected UI spec: %+v", spec)
	}

	readRec := httptest.NewRecorder()
	readReq := httptest.NewRequest(http.MethodPost, "/resources/read", strings.NewReader(`{"uri":"ui://manifest"}`))
	readReq.Header.Set("Content-Type", "application/json")
	svc.ServeHTTP(readRec, readReq)
	if readRec.Code != http.StatusOK {
		t.Fatalf("POST /resources/read status=%d body=%s", readRec.Code, readRec.Body.String())
	}
	var readEnv struct {
		Code string                   `json:"code"`
		Data model.ResourceReadResult `json:"data"`
	}
	if err := json.Unmarshal(readRec.Body.Bytes(), &readEnv); err != nil {
		t.Fatalf("decode /resources/read: %v", err)
	}
	if readEnv.Code != "ok" || len(readEnv.Data.Contents) != 1 {
		t.Fatalf("unexpected read result: %+v", readEnv)
	}
	content := readEnv.Data.Contents[0]
	if content.URI != model.UIManifestResourceURI || content.MIMEType != model.UIManifestMIMEType {
		t.Fatalf("unexpected content metadata: %+v", content)
	}
	sum := sha256.Sum256([]byte(content.Text))
	wantDigest := hex.EncodeToString(sum[:])
	if gotDigest, _ := spec.Meta[model.MetaSHA256Key].(string); gotDigest != wantDigest || *spec.Size != int64(len(content.Text)) {
		t.Fatalf("digest/size mismatch: meta=%v size=%v wantDigest=%s wantSize=%d", spec.Meta, *spec.Size, wantDigest, len(content.Text))
	}
	var decoded model.UIManifest
	if err := json.Unmarshal([]byte(content.Text), &decoded); err != nil || decoded.UI == nil || decoded.UI.SHA256 != sha || decoded.BuiltinView != "conversation" {
		t.Fatalf("decoded UIManifest mismatch: %+v err=%v", decoded, err)
	}
}

func TestServiceSkillHelper(t *testing.T) {
	t.Parallel()
	svc := newTestResourceService(t)

	for _, bad := range []model.SkillSpec{
		{Name: "", Content: "body"},
		{Name: "Upper", Content: "body"},
		{Name: "has.dot", Content: "body"},
		{Name: "a/b", Content: "body"},
		{Name: "empty-body", Content: ""},
		{Name: "spaces-only", Content: "   \n\t "},
		{Name: "bad-utf8", Content: string([]byte{0xff, 0xfe})},
		{Name: "too-large", Content: strings.Repeat("a", model.MaxChannelSkillBytes+1)},
	} {
		if err := svc.Skill(bad); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Errorf("Skill(%q): got %v, want ErrInvalidArgument", bad.Name, err)
		}
	}

	if err := svc.Skill(model.SkillSpec{
		Name:        "triage",
		Description: "Classify incoming messages",
		Content:     "# Triage\nFollow these steps.",
	}); err != nil {
		t.Fatalf("valid Skill failed: %v", err)
	}
	if err := svc.Skill(model.SkillSpec{Name: "triage", Content: "dup"}); !errors.Is(err, errors.ErrConflict) {
		t.Fatalf("duplicate Skill: got %v, want ErrConflict", err)
	}

	rec := httptest.NewRecorder()
	svc.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/resources", nil))
	var listEnv struct {
		Code string                   `json:"code"`
		Data model.ResourceListResult `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &listEnv); err != nil {
		t.Fatal(err)
	}
	if listEnv.Code != "ok" || len(listEnv.Data.Resources) != 1 {
		t.Fatalf("expected 1 skill resource, got %+v", listEnv.Data.Resources)
	}
	spec := listEnv.Data.Resources[0]
	wantContent := "# Triage\nFollow these steps."
	wantSum := sha256.Sum256([]byte(wantContent))
	if spec.URI != "skill://triage/SKILL.md" || spec.Name != "triage" || spec.Title != "triage" || spec.Description != "Classify incoming messages" || spec.MIMEType != model.SkillMIMEType {
		t.Fatalf("unexpected skill spec: %+v", spec)
	}
	if spec.Size == nil || *spec.Size != int64(len(wantContent)) || spec.Meta[model.MetaSHA256Key] != hex.EncodeToString(wantSum[:]) {
		t.Fatalf("unexpected skill size/meta: %+v", spec)
	}

	readRec := httptest.NewRecorder()
	readReq := httptest.NewRequest(http.MethodPost, "/resources/read", strings.NewReader(`{"uri":"skill://triage/SKILL.md"}`))
	readReq.Header.Set("Content-Type", "application/json")
	svc.ServeHTTP(readRec, readReq)
	if readRec.Code != http.StatusOK {
		t.Fatalf("read skill status=%d body=%s", readRec.Code, readRec.Body.String())
	}
	var readEnv struct {
		Data model.ResourceReadResult `json:"data"`
	}
	if err := json.Unmarshal(readRec.Body.Bytes(), &readEnv); err != nil {
		t.Fatal(err)
	}
	if len(readEnv.Data.Contents) != 1 || readEnv.Data.Contents[0].Text != wantContent || readEnv.Data.Contents[0].URI != "skill://triage/SKILL.md" {
		t.Fatalf("unexpected skill read: %+v", readEnv.Data)
	}
}

func TestResourcesHTTPPaginationAndErrors(t *testing.T) {
	t.Parallel()
	svc := newTestResourceService(t)
	for i := 104; i >= 0; i-- {
		uri := fmt.Sprintf("res://item-%03d", i)
		name := fmt.Sprintf("item-%03d", i)
		val := fmt.Sprintf("value-%03d", i)
		if err := svc.Resource(model.ResourceSpec{URI: uri, Name: name, MIMEType: "text/plain"}, func(context.Context) (model.ResourceContent, error) {
			return model.ResourceContent{Text: val}, nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := svc.Resource(model.ResourceSpec{URI: "res://mismatch", Name: "mismatch"}, func(context.Context) (model.ResourceContent, error) {
		return model.ResourceContent{URI: "res://other", Text: "bad"}, nil
	}); err != nil {
		t.Fatal(err)
	}

	rec1 := httptest.NewRecorder()
	svc.ServeHTTP(rec1, httptest.NewRequest(http.MethodGet, "/resources", nil))
	if rec1.Code != http.StatusOK {
		t.Fatalf("page 1 status=%d", rec1.Code)
	}
	var page1 struct {
		Code string                   `json:"code"`
		Data model.ResourceListResult `json:"data"`
	}
	if err := json.Unmarshal(rec1.Body.Bytes(), &page1); err != nil || page1.Code != "ok" {
		t.Fatal(err)
	}
	if len(page1.Data.Resources) != 100 || page1.Data.Resources[0].URI != "res://item-000" || page1.Data.Resources[99].URI != "res://item-099" || page1.Data.NextCursor != "res://item-099" {
		t.Fatalf("page 1 mismatch: len=%d first=%s last=%s next=%q", len(page1.Data.Resources), page1.Data.Resources[0].URI, page1.Data.Resources[len(page1.Data.Resources)-1].URI, page1.Data.NextCursor)
	}

	rec2 := httptest.NewRecorder()
	svc.ServeHTTP(rec2, httptest.NewRequest(http.MethodGet, "/resources?cursor="+page1.Data.NextCursor, nil))
	var page2 struct {
		Data model.ResourceListResult `json:"data"`
	}
	if err := json.Unmarshal(rec2.Body.Bytes(), &page2); err != nil {
		t.Fatal(err)
	}
	if len(page2.Data.Resources) != 6 || page2.Data.Resources[0].URI != "res://item-100" || page2.Data.Resources[5].URI != "res://mismatch" || page2.Data.NextCursor != "" {
		t.Fatalf("page 2 mismatch: %+v", page2.Data)
	}

	recEmpty := httptest.NewRecorder()
	svc.ServeHTTP(recEmpty, httptest.NewRequest(http.MethodGet, "/resources?cursor=zzz://end", nil))
	if recEmpty.Code != http.StatusOK || !strings.Contains(recEmpty.Body.String(), `"resources":[]`) {
		t.Fatalf("empty page must return [] array: status=%d body=%s", recEmpty.Code, recEmpty.Body.String())
	}

	rec405List := httptest.NewRecorder()
	svc.ServeHTTP(rec405List, httptest.NewRequest(http.MethodPost, "/resources", nil))
	if rec405List.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST /resources: status=%d, want 405", rec405List.Code)
	}
	rec405Read := httptest.NewRecorder()
	svc.ServeHTTP(rec405Read, httptest.NewRequest(http.MethodGet, "/resources/read", nil))
	if rec405Read.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET /resources/read: status=%d, want 405", rec405Read.Code)
	}

	for _, badBody := range []string{`{}`, `{"uri":""}`, `{"uri":"res://item-000","extra":true}`, `[]`, `null`, `"str"`} {
		req := httptest.NewRequest(http.MethodPost, "/resources/read", bytes.NewBufferString(badBody))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		svc.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("POST /resources/read %s: status=%d body=%s, want 400", badBody, rec.Code, rec.Body.String())
		}
	}

	missingReq := httptest.NewRequest(http.MethodPost, "/resources/read", strings.NewReader(`{"uri":"res://missing"}`))
	missingReq.Header.Set("Content-Type", "application/json")
	missingRec := httptest.NewRecorder()
	svc.ServeHTTP(missingRec, missingReq)
	if missingRec.Code != http.StatusNotFound {
		t.Fatalf("missing resource: status=%d, want 404", missingRec.Code)
	}

	mismatchReq := httptest.NewRequest(http.MethodPost, "/resources/read", strings.NewReader(`{"uri":"res://mismatch"}`))
	mismatchReq.Header.Set("Content-Type", "application/json")
	mismatchRec := httptest.NewRecorder()
	svc.ServeHTTP(mismatchRec, mismatchReq)
	if mismatchRec.Code != http.StatusInternalServerError {
		t.Fatalf("mismatched URI handler: status=%d, want 500", mismatchRec.Code)
	}
}

func TestResourcesChangedEvent(t *testing.T) {
	t.Parallel()
	ev, err := ResourcesChanged()
	if err != nil {
		t.Fatal(err)
	}
	if ev.Type != "resources.changed" || string(ev.Data) != "{}" {
		t.Fatalf("ResourcesChanged() = %+v", ev)
	}
}

func TestServiceResourceMetaDeepCloneAndValidation(t *testing.T) {
	t.Parallel()
	noop := func(context.Context) (model.ResourceContent, error) {
		return model.ResourceContent{Text: "ok"}, nil
	}

	t.Run("rejects_non_json_meta", func(t *testing.T) {
		t.Parallel()
		svc := newTestResourceService(t)
		for _, tc := range []struct {
			uri  string
			meta map[string]any
		}{
			{uri: "res://bad-func", meta: map[string]any{"fn": func() {}}},
			{uri: "res://bad-chan", meta: map[string]any{"ch": make(chan int)}},
			{uri: "res://bad-nested", meta: map[string]any{"nested": map[string]any{"fn": func() {}}}},
		} {
			if err := svc.Resource(model.ResourceSpec{URI: tc.uri, Name: "bad", Meta: tc.meta}, noop); !errors.Is(err, errors.ErrInvalidArgument) {
				t.Errorf("Resource(%s) with non-JSON meta: got %v, want ErrInvalidArgument", tc.uri, err)
			}
		}

		rec := httptest.NewRecorder()
		svc.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/resources", nil))
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"resources":[]`) {
			t.Fatalf("invalid registrations must not be stored: status=%d body=%s", rec.Code, rec.Body.String())
		}
	})

	t.Run("isolates_nested_meta_mutations", func(t *testing.T) {
		t.Parallel()
		svc := newTestResourceService(t)

		nestedInner := map[string]any{"flag": true}
		nestedMap := map[string]any{"version": "v1", "inner": nestedInner}
		nestedSliceItem := map[string]any{"step": float64(1)}
		nestedSlice := []any{"alpha", nestedSliceItem}
		size := int64(42)

		spec := model.ResourceSpec{
			URI:  "res://meta",
			Name: "meta",
			Size: &size,
			Meta: map[string]any{
				"nested": nestedMap,
				"tags":   nestedSlice,
			},
		}
		if err := svc.Resource(spec, noop); err != nil {
			t.Fatalf("valid registration failed: %v", err)
		}

		size = 999
		spec.Meta["extra"] = "mutated"
		nestedMap["version"] = "mutated"
		nestedInner["flag"] = false
		nestedSlice[0] = "mutated"
		nestedSliceItem["step"] = float64(99)

		wantMeta := map[string]any{
			"nested": map[string]any{
				"version": "v1",
				"inner":   map[string]any{"flag": true},
			},
			"tags": []any{
				"alpha",
				map[string]any{"step": float64(1)},
			},
		}

		fetchResources := func(t *testing.T) []model.ResourceSpec {
			t.Helper()
			rec := httptest.NewRecorder()
			svc.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/resources", nil))
			if rec.Code != http.StatusOK {
				t.Fatalf("GET /resources status=%d body=%s", rec.Code, rec.Body.String())
			}
			var env struct {
				Code string                   `json:"code"`
				Data model.ResourceListResult `json:"data"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
				t.Fatalf("decode /resources: %v", err)
			}
			if env.Code != "ok" {
				t.Fatalf("GET /resources code=%q", env.Code)
			}
			return env.Data.Resources
		}

		got := fetchResources(t)
		if len(got) != 1 || got[0].URI != "res://meta" {
			t.Fatalf("unexpected resources: %+v", got)
		}
		if got[0].Size == nil || *got[0].Size != 42 {
			t.Fatalf("size mutated after registration: got %v, want 42", got[0].Size)
		}
		if !reflect.DeepEqual(got[0].Meta, wantMeta) {
			t.Fatalf("meta mutated after caller modification:\ngot:  %#v\nwant: %#v", got[0].Meta, wantMeta)
		}

		svc.mu.Lock()
		readCopy := cloneResourceSpec(svc.resources["res://meta"].spec)
		svc.mu.Unlock()
		readCopy.Meta["nested"].(map[string]any)["version"] = "read-mutated"
		readCopy.Meta["tags"].([]any)[0] = "read-mutated"

		gotAfterRead := fetchResources(t)
		if len(gotAfterRead) != 1 || !reflect.DeepEqual(gotAfterRead[0].Meta, wantMeta) {
			t.Fatalf("meta mutated through read-side clone:\ngot:  %#v\nwant: %#v", gotAfterRead[0].Meta, wantMeta)
		}
	})
}
