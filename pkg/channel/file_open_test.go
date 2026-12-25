package channel

import (
	"context"
	json "encoding/json/v2"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	channelhttp "github.com/vibeidle/morning/pkg/channel/http"
	"github.com/vibeidle/morning/pkg/channel/model"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestOpenFileRouting(t *testing.T) {
	t.Parallel()
	const own = "ch_0000000000e008000000000001"
	const other = "file_0000000000e008000000000002"
	const fid = "file_0000000000e008000000000000"
	var resolves atomic.Int32
	answers := map[string]model.FileResolveItem{
		"media://" + fid + "/f.png":       {URL: "/files/" + fid + "/f.png"},
		"media://" + other + "/t.jpg?x=2": {URL: "/files/" + other + "/t.jpg?x=2"},
		"media://" + other + "?bad=1":     {URL: "/files/" + other + "?mode=redirect"},
		"media://" + fid:                  {Error: model.FileErrorPending},
		"media://" + other:                {Error: model.FileErrorOffline},
		"https://cdn.example.test/x":      {Error: model.FileErrorInvalid},
	}
	morning := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			t.Error("public POST /files must not carry credentials")
		}
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/files":
			resolves.Add(1)
			var req model.FileResolveRequest
			if err := json.UnmarshalRead(r.Body, &req); err != nil || len(req.Refs) != 1 {
				t.Error("bad resolve request", err)
			}
			item := answers[req.Refs[0]]
			item.Ref = req.Refs[0]
			channelhttp.WriteResponse(w, r, 200, channelhttp.Response{Code: channelhttp.CodeOK, Data: model.FileResolveResponse{Items: []model.FileResolveItem{item}}})
		case r.Method == http.MethodGet && r.URL.Query().Get("mode") == "redirect":
			w.Header().Set("Location", "https://127.0.0.1/private")
			w.WriteHeader(http.StatusFound)
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/files/"+other+"/"):
			if r.URL.RawQuery != "x=2" {
				t.Error("description lost", r.URL)
			}
			io.WriteString(w, "foreign")
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/files/"):
			io.WriteString(w, "global-local")
		default:
			http.NotFound(w, r)
		}
	}))
	defer morning.Close()
	s, err := New(Config{MorningURL: morning.URL + "/", Info: model.Info{ChannelType: "mock", AccountID: "a"}})
	if err != nil {
		t.Fatal(err)
	}
	s.registration = model.Registration{ChannelID: own}
	var localCalls []string
	local := func(_ context.Context, path string) (io.ReadCloser, string, error) {
		localCalls = append(localCalls, path)
		if path == fid+"/h.jpg?x=1" {
			return io.NopCloser(strings.NewReader("local")), "image/jpeg", nil
		}
		return nil, "", ErrFileNotFound
	}
	read := func(ref string) (string, error) {
		body, _, err := s.OpenFile(t.Context(), ref, local)
		if err != nil {
			return "", err
		}
		defer body.Close()
		data, err := io.ReadAll(body)
		return string(data), err
	}
	for _, tc := range []struct{ ref, want string }{
		{"media://" + fid + "/h.jpg?x=1", "local"},
		{"media://" + fid + "/f.png", "global-local"},
		{"media://" + other + "/t.jpg?x=2", "foreign"},
	} {
		got, err := read(tc.ref)
		if err != nil || got != tc.want {
			t.Fatalf("%s: %q %v", tc.ref, got, err)
		}
	}
	if strings.Join(localCalls, ",") != fid+"/h.jpg?x=1,"+fid+"/f.png,"+other+"/t.jpg?x=2" {
		t.Fatalf("local routing: %v", localCalls)
	}
	before := resolves.Load()
	hit := func(context.Context, string) (io.ReadCloser, string, error) {
		return io.NopCloser(strings.NewReader("uploaded")), "text/plain", nil
	}
	if body, _, err := s.OpenFile(t.Context(), "media://"+fid, hit); err != nil || resolves.Load() != before {
		t.Fatal("local global hit still resolved remotely", err)
	} else {
		body.Close()
	}
	if _, err := read("media://" + own + "/" + fid); !errors.Is(err, errors.ErrInvalidArgument) || resolves.Load() != before {
		t.Fatal("old Channel-qualified reference accepted", err)
	}
	broken := func(context.Context, string) (io.ReadCloser, string, error) {
		return nil, "", errors.ErrPermissionDenied
	}
	if _, _, err := s.OpenFile(t.Context(), "media://"+fid, broken); !errors.Is(err, errors.ErrPermissionDenied) {
		t.Fatal("local failure masked", err)
	}
	for ref, want := range map[string]error{"media://" + fid: errors.ErrNotFound, "media://" + other: errors.ErrUnavailable, "https://cdn.example.test/x": errors.ErrInvalidArgument} {
		if _, err := read(ref); !errors.Is(err, want) {
			t.Fatalf("%s: %v", ref, err)
		}
	}
	if _, err := read("media://bad"); !errors.Is(err, errors.ErrInvalidArgument) {
		t.Fatal("invalid ref accepted", err)
	}
	if _, err := read("media://" + other + "?bad=1"); err == nil {
		t.Fatal("private storage redirect accepted")
	}
}

func TestOpenFileSSRFProtection(t *testing.T) {
	t.Parallel()
	const fid = "file_0000000000e008000000000000"
	attacker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("SDK should never reach attacker target", r.URL)
	}))
	defer attacker.Close()
	morning := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/files" {
			if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/files/") {
				w.Header().Set("Content-Type", "text/plain")
				io.WriteString(w, "morning-hosted")
				return
			}
			http.NotFound(w, r)
			return
		}
		var req model.FileResolveRequest
		if err := json.UnmarshalRead(r.Body, &req); err != nil || len(req.Refs) != 1 {
			t.Error("bad resolve request", err)
			return
		}
		ref := req.Refs[0]
		item := model.FileResolveItem{Ref: ref}
		switch {
		case strings.Contains(ref, "loopback"):
			item.URL = "http://127.0.0.1/admin"
		case strings.Contains(ref, "private"):
			item.URL = "http://192.168.1.1/secret"
		case strings.Contains(ref, "linklocal"):
			item.URL = "http://169.254.169.254/metadata"
		case strings.Contains(ref, "relative"):
			item.URL = "/files/" + fid + "/safe.txt"
		default:
			item.Error = model.FileErrorNotFound
		}
		channelhttp.WriteResponse(w, r, 200, channelhttp.Response{Code: channelhttp.CodeOK, Data: model.FileResolveResponse{Items: []model.FileResolveItem{item}}})
	}))
	defer morning.Close()
	s, err := New(Config{MorningURL: morning.URL, Info: model.Info{ChannelType: "mock", AccountID: "a"}})
	if err != nil {
		t.Fatal(err)
	}
	s.registration = model.Registration{ChannelID: "ch_0000000000e008000000000001"}
	for _, tc := range []struct {
		ref  string
		desc string
	}{
		{"media://" + fid + "/loopback", "loopback address"},
		{"media://" + fid + "/private", "private network"},
		{"media://" + fid + "/linklocal", "link-local address"},
	} {
		body, _, err := s.OpenFile(t.Context(), tc.ref, nil)
		if err == nil {
			body.Close()
			t.Errorf("%s: SDK accessed %s via media:// resolve", tc.ref, tc.desc)
		} else if !errors.Is(err, errors.ErrPermissionDenied) {
			t.Errorf("%s: want ErrPermissionDenied for %s, got %v", tc.ref, tc.desc, err)
		}
	}
	body, mime, err := s.OpenFile(t.Context(), "media://"+fid+"/relative", nil)
	if err != nil {
		t.Fatalf("MorningURL-relative path rejected: %v", err)
	}
	defer body.Close()
	data, _ := io.ReadAll(body)
	if string(data) != "morning-hosted" || mime != "text/plain" {
		t.Errorf("MorningURL-relative content: got %q %q", data, mime)
	}
}

func TestErrFileNotFoundSentinelCompatibility(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		err  error
	}{
		{"direct", ErrFileNotFound},
		{"wrapped", errors.Wrap(ErrFileNotFound, "local read")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if !errors.Is(tc.err, errors.ErrNotFound) {
				t.Errorf("errors.Is(%v, errors.ErrNotFound) = false, want true", tc.err)
			}
			if !errors.Is(tc.err, ErrFileNotFound) {
				t.Errorf("errors.Is(%v, ErrFileNotFound) = false, want true", tc.err)
			}
			report := errors.Describe(tc.err)
			if report.Code != "common.not_found" || report.Kind != errors.NotFound || report.Message != "Resource not found" || report.Detail != "File is not stored locally." {
				t.Errorf("unexpected report: %+v", report)
			}
			if stack := errors.Stack(tc.err); len(stack) != 0 {
				t.Errorf("unexpected init stack on NotFound sentinel: %v", stack)
			}
		})
	}
}
