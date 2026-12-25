package storage

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aliyun/aliyun-oss-go-sdk/oss"
	"github.com/tencentyun/cos-go-sdk-v5"

	"github.com/vibeidle/morning/internal/base/conf"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestObjectAbsenceRequiresObjectCode(t *testing.T) {
	t.Parallel()
	for _, code := range []string{"NoSuchKey", "NoSuchBucket", "AccessDenied", ""} {
		for _, err := range []error{oss.ServiceError{Code: code, StatusCode: 404}, &cos.ErrorResponse{Code: code, Response: &http.Response{StatusCode: 404}}} {
			if got := IsObjectNotFound(&url.Error{Op: "DELETE", Err: err}); got != (code == "NoSuchKey") {
				t.Errorf("%T with code %q: object missing = %t", err, code, got)
			}
		}
	}
}

func TestCloudConfigurationAndS3Transport(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"s3", "oss", "cos", "qiniu", "unknown"} {
		if _, err := NewService(conf.StorageConfig{Items: []conf.StorageItem{{ID: "bad", Type: kind}}}); err == nil {
			t.Errorf("accepted empty %s configuration", kind)
		}
	}
	var mu sync.Mutex
	var stored string
	var signed bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.URL.Path != "/bucket/file_test" {
			t.Errorf("path-style object: %s", r.URL.Path)
		}
		if r.Header.Get("Authorization") != "" || r.URL.Query().Get("X-Amz-Signature") != "" {
			signed = true
		}
		switch r.Method {
		case "PUT":
			data, err := io.ReadAll(r.Body)
			if err != nil {
				t.Error(err)
			}
			stored = string(data)
		case "HEAD":
			w.Header().Set("Content-Length", "5")
			w.Header().Set("Content-Type", "text/plain")
		case "DELETE":
			stored = ""
		}
	}))
	defer server.Close()
	s, err := NewService(conf.StorageConfig{Items: []conf.StorageItem{{ID: "s3", Type: "s3", Config: map[string]any{"bucket_name": "bucket", "region": "us-east-1", "endpoint": server.URL, "access_key": "test", "secret_key": "test-secret", "use_path_style": true}}}})
	if err != nil {
		t.Fatal(err)
	}
	b := s.GetBackend("")
	if err := b.Upload(t.Context(), "file_test", "text/plain", strings.NewReader("hello")); err != nil {
		t.Fatal(err)
	}
	size, mime, err := b.Stat(t.Context(), "file_test")
	if err != nil || size != 5 || mime != "text/plain" {
		t.Fatal(size, mime, err)
	}
	for _, sign := range []func(context.Context, string, int64) (string, error){b.UploadPresignURL, b.DownloadURL} {
		raw, err := sign(t.Context(), "file_test", 60)
		if err != nil {
			t.Fatal(err)
		}
		u, err := url.Parse(raw)
		if err != nil || u.Path != "/bucket/file_test" || u.Query().Get("X-Amz-Expires") != "60" || u.Query().Get("X-Amz-Signature") == "" {
			t.Fatal("invalid signing descriptor", err)
		}
	}
	mu.Lock()
	got, ok := stored, signed
	mu.Unlock()
	if got != "hello" || !ok {
		t.Fatal("upload bytes or signature missing")
	}
	if err := b.Delete(t.Context(), "file_test"); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	got = stored
	mu.Unlock()
	if got != "" {
		t.Fatal("delete not forwarded")
	}
}

type testObject struct {
	id   string
	mime string
}

func (o testObject) ObjectID() string       { return o.id }
func (o testObject) ObjectMimeType() string { return o.mime }

func TestPresignUploadCapabilities(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	svc, err := NewService(conf.StorageConfig{
		Default: "disk",
		Items: []conf.StorageItem{
			{ID: "disk", Type: TypeLocal, Config: map[string]any{"base_path": dir}},
			{ID: "kodo", Type: TypeQiniu, Config: map[string]any{
				"bucket_name": "bucket",
				"domain":      "https://cdn.example.invalid",
				"access_key":  "ak",
				"secret_key":  "sk",
				"region":      "z2",
			}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	obj := testObject{id: "file_demo.txt", mime: "text/plain"}

	localPlan, err := svc.PresignUpload(t.Context(), obj, "disk", 3600)
	if err != nil || !localPlan.Local || localPlan.URL != "" || localPlan.Method != "" {
		t.Fatalf("local presign = %+v, err=%v", localPlan, err)
	}
	if !svc.IsLocal("disk") || svc.IsLocal("kodo") || svc.IsLocal("missing") {
		t.Fatalf("IsLocal mismatch: disk=%v kodo=%v missing=%v", svc.IsLocal("disk"), svc.IsLocal("kodo"), svc.IsLocal("missing"))
	}

	const expireSeconds int64 = 3600
	before := time.Now().Unix()
	qiniuPlan, err := svc.PresignUpload(t.Context(), obj, "kodo", expireSeconds)
	after := time.Now().Unix()
	if err != nil {
		t.Fatal(err)
	}
	if qiniuPlan.Local || qiniuPlan.URL != "https://upload-z2.qiniup.com" || qiniuPlan.Method != "POST" || qiniuPlan.FileField != "file" {
		t.Fatalf("qiniu presign = %+v", qiniuPlan)
	}
	if qiniuPlan.Fields["key"] != obj.id || qiniuPlan.Fields["token"] == "" {
		t.Fatalf("qiniu presign fields = %+v", qiniuPlan.Fields)
	}
	parts := strings.Split(qiniuPlan.Fields["token"], ":")
	if len(parts) != 3 || parts[0] != "ak" || parts[1] == "" {
		t.Fatalf("qiniu token format = %q", qiniuPlan.Fields["token"])
	}
	policyJSON, err := base64.URLEncoding.DecodeString(parts[2])
	if err != nil {
		t.Fatalf("decode qiniu putPolicy: %v", err)
	}
	var putPolicy struct {
		Scope    string `json:"scope"`
		Deadline int64  `json:"deadline"`
	}
	if err := json.Unmarshal(policyJSON, &putPolicy); err != nil {
		t.Fatalf("unmarshal qiniu putPolicy: %v", err)
	}
	if putPolicy.Scope != "bucket:"+obj.id {
		t.Fatalf("qiniu putPolicy scope = %q, want %q", putPolicy.Scope, "bucket:"+obj.id)
	}
	if putPolicy.Deadline < before+expireSeconds || putPolicy.Deadline > after+expireSeconds {
		t.Fatalf("qiniu putPolicy deadline = %d, want in [%d, %d]", putPolicy.Deadline, before+expireSeconds, after+expireSeconds)
	}

	if _, err := svc.PresignUpload(t.Context(), obj, "missing", 3600); !errors.Is(err, ErrStorageNotFound) || errors.Describe(err).Kind != errors.Unavailable {
		t.Fatalf("missing storage err = %v, kind = %v", err, errors.Describe(err).Kind)
	}
	if err := svc.Upload(t.Context(), obj, "disk", strings.NewReader("payload")); err != nil {
		t.Fatal(err)
	}
	f, ok, err := svc.OpenLocal(t.Context(), obj, "disk")
	if err != nil || !ok || f == nil {
		t.Fatalf("OpenLocal(disk) = %v, %v, %v", f, ok, err)
	}
	defer f.Close()
	data, err := io.ReadAll(f)
	if err != nil || string(data) != "payload" {
		t.Fatalf("OpenLocal bytes = %q, %v", data, err)
	}
	if f2, ok, err := svc.OpenLocal(t.Context(), obj, "kodo"); err != nil || ok || f2 != nil {
		t.Fatalf("OpenLocal(kodo) = %v, %v, %v", f2, ok, err)
	}
}
