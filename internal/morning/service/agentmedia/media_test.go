package agentmedia

import (
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/mediaref"
)

// allModalities accepts all input modalities; most cases use it to avoid restrictions from specific modalities.
var allModalities = []string{llm.ModalityText, llm.ModalityImage, llm.ModalityFile, llm.ModalityAudio, llm.ModalityVideo}

const channelRef = "media://file_0000000000e008000000000000/image.png"

// fakeFiles follows the file service's Resolve rules: Channel references become proxy paths, completed with the public URL when configured;
// http(s) URLs remain unchanged, and global references use addresses or errs.
type fakeFiles struct {
	source interface {
		OpenFile(context.Context, base.ChannelID, mediaref.Reference) (*http.Response, error)
	}
	publicURL string
	addresses map[string]model.FileAddress
	local     string
}

func (f *fakeFiles) Resolve(_ context.Context, refs []string) ([]model.FileAddress, error) {
	result := make([]model.FileAddress, len(refs))
	for i, raw := range refs {
		if v, ok := f.addresses[raw]; ok {
			v.Ref = raw
			result[i] = v
			continue
		}
		result[i].Ref = raw
		if !strings.HasPrefix(raw, "media://") {
			result[i].URL = raw
			continue
		}
		ref, err := mediaref.Parse(raw)
		if err != nil {
			result[i].Error = model.FileErrorInvalid
			continue
		}
		result[i].URL = f.publicURL + "/files/" + ref.FilePath()
	}
	return result, nil
}

func (f *fakeFiles) Open(ctx context.Context, raw string, hint base.ChannelID) (*http.Response, error) {
	if f.local != "" {
		file, err := os.Open(f.local)
		return &http.Response{Body: file, Header: http.Header{"Content-Type": {"text/plain"}}}, err
	}
	ref, err := mediaref.Parse(raw)
	if err != nil {
		return nil, err
	}
	return f.source.OpenFile(ctx, hint, ref)
}
func newTestService(files *fakeFiles, source interface {
	OpenFile(context.Context, base.ChannelID, mediaref.Reference) (*http.Response, error)
}, origin string) *Service {
	files.source = source
	return New(files, origin)
}

type mediaSource struct {
	remaining int64
	read      int64
	closed    bool
	err       error
}

func (s *mediaSource) OpenFile(context.Context, base.ChannelID, mediaref.Reference) (*http.Response, error) {
	if s.err != nil {
		return nil, s.err
	}
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"image/png"}}, ContentLength: -1, Body: s}, nil
}

func (s *mediaSource) Read(p []byte) (int, error) {
	n := min(int64(len(p)), s.remaining)
	if n == 0 {
		return 0, io.EOF
	}
	clear(p[:n])
	s.remaining -= n
	s.read += n
	return int(n), nil
}

func (s *mediaSource) Close() error { s.closed = true; return nil }

func request(info llm.ModelInfo, refs ...llm.MediaRef) llm.Request {
	return llm.Request{Model: llm.ResolvedModel{Protocol: "openai-responses", Info: info}, Messages: []llm.Message{llm.UserMessage("", refs)}}
}

func TestSourceMediaInlineLimit(t *testing.T) {
	t.Parallel()
	const limit = 50 << 20
	for _, size := range []int64{3, limit + 2} {
		source := &mediaSource{remaining: size}
		wire, record, err := newTestService(&fakeFiles{}, source, "").Prepare(t.Context(), request(llm.ModelInfo{InputModalities: allModalities}, llm.MediaRef{ChannelID: base.NewChannelID(), Media: base.Media{URL: channelRef, Type: "image"}}))
		if err != nil || !source.closed || len(record.Media) != 1 {
			t.Fatalf("media preparation failed: closed=%v record=%+v err=%v", source.closed, record.Media, err)
		}
		body := wireBody(t, wire)
		if size <= limit {
			if source.read != size || record.Media[0].Transport != "base64" || !strings.Contains(body, "data:image/png;base64,AAAA") {
				t.Fatal("ordinary source image was not preserved")
			}
		} else if source.read > limit+1 || record.Media[0].Transport != "unread" || !strings.Contains(body, "Attachment unread") {
			t.Fatalf("oversize unknown-length source was not bounded and disclosed: bytes=%d transport=%s", source.read, record.Media[0].Transport)
		}
	}
}

// unusedSource asserts that preparation does not access the Channel when the URL is public.
type unusedSource struct{ t *testing.T }

func (s unusedSource) OpenFile(context.Context, base.ChannelID, mediaref.Reference) (*http.Response, error) {
	s.t.Error("Channel was read although a public URL is available")
	return nil, io.EOF
}

// TestVoiceAndVideoProduceMediaBlocks verifies that voice and video reach the model.
func TestVoiceAndVideoProduceMediaBlocks(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		kind     string
		mime     string
		wantType string
		wantKey  string
	}{
		{"voice", "audio/wav", "input_audio", "audio_url"},
		{"video", "video/mp4", "input_video", "video_url"},
		{"image", "image/png", "input_image", "image_url"},
		{"file", "application/pdf", "input_file", "file_data"},
	} {
		t.Run(test.kind, func(t *testing.T) {
			source := &mediaSource{remaining: 3}
			wire, record, err := newTestService(&fakeFiles{}, source, "").Prepare(t.Context(), request(llm.ModelInfo{InputModalities: allModalities}, llm.MediaRef{ChannelID: base.NewChannelID(), Media: base.Media{URL: channelRef, Type: test.kind, MIMEType: test.mime}}))
			if err != nil {
				t.Fatal(err)
			}
			body := wireBody(t, wire)
			if record.Media[0].Transport != "base64" || !strings.Contains(body, `"type":"`+test.wantType+`"`) || !strings.Contains(body, `"`+test.wantKey+`"`) {
				t.Fatalf("unexpected block for %s: transport=%s body=%s", test.kind, record.Media[0].Transport, body)
			}
		})
	}
}

// TestInputModalitiesCloseKinds verifies that explicit declarations can disable a media kind without triggering resolution.
func TestInputModalitiesCloseKinds(t *testing.T) {
	t.Parallel()
	files := &fakeFiles{}
	wire, record, err := newTestService(files, unusedSource{t}, "").Prepare(t.Context(), request(llm.ModelInfo{InputModalities: []string{llm.ModalityImage}}, llm.MediaRef{ChannelID: base.NewChannelID(), Media: base.Media{URL: channelRef, Type: "voice", MIMEType: "audio/wav"}}))
	if err != nil {
		t.Fatal(err)
	}
	if record.Media[0].Transport != "unread" || !strings.Contains(wireBody(t, wire), "Attachment unread") {
		t.Fatal("explicitly unsupported kind was not reported as unread")
	}
}

// TestPublicOriginPrefersURL verifies that a configured public URL produces /files URLs for Channel files, preserving descriptions without accessing the Channel.
func TestPublicOriginPrefersURL(t *testing.T) {
	t.Parallel()
	const ref = "media://file_0000000000e008000000000000/cover.jpg?size=m"
	files := &fakeFiles{publicURL: "https://morning.example.com"}
	wire, record, err := newTestService(files, unusedSource{t}, "https://morning.example.com/").Prepare(t.Context(), request(llm.ModelInfo{InputModalities: allModalities}, llm.MediaRef{ChannelID: base.NewChannelID(), Media: base.Media{URL: ref, Type: "image"}}))
	if err != nil {
		t.Fatal(err)
	}
	want := "https://morning.example.com/files/file_0000000000e008000000000000/cover.jpg?size=m"
	if record.Media[0].Transport != "url" || !strings.Contains(wireBody(t, wire), want) {
		t.Fatalf("public address was not preferred: %s", wireBody(t, wire))
	}
	for _, target := range []string{"http://127.0.0.1/f/x", "http://10.0.0.5/f/x", "http://localhost/f/x", "file:///etc/passwd", "/files/x"} {
		if publicHTTPURL(target, "") {
			t.Fatalf("private, relative or non-HTTP address accepted: %s", target)
		}
	}
	if !publicHTTPURL("https://cdn.example.com/a.png", "") || !publicHTTPURL("http://127.0.0.1/f/x", "http://127.0.0.1") {
		t.Fatal("public address or declared origin was rejected")
	}
}

// TestGlobalFileAddressOrInline verifies that global files use public signed URLs directly and fall back to local inlining for relative local paths.
func TestGlobalFileAddressOrInline(t *testing.T) {
	t.Parallel()
	fid := "media://" + string(base.NewFileID())
	files := &fakeFiles{addresses: map[string]model.FileAddress{fid: {URL: "https://bucket.example.com/obj?sig=1"}}}
	wire, record, err := newTestService(files, unusedSource{t}, "").Prepare(t.Context(), request(llm.ModelInfo{InputModalities: allModalities}, llm.MediaRef{Media: base.Media{URL: fid, Type: "image"}}))
	if err != nil || record.Media[0].Transport != "url" || !strings.Contains(wireBody(t, wire), "bucket.example.com/obj?sig=1") {
		t.Fatalf("signed address not used: %v", err)
	}
	path := filepath.Join(t.TempDir(), "a.txt")
	if err := os.WriteFile(path, []byte("hi"), 0o600); err != nil {
		t.Fatal(err)
	}
	files = &fakeFiles{local: path, addresses: map[string]model.FileAddress{fid: {URL: "/files/" + strings.TrimPrefix(fid, "media://")}}}
	wire, record, err = newTestService(files, unusedSource{t}, "").Prepare(t.Context(), request(llm.ModelInfo{InputModalities: allModalities}, llm.MediaRef{Media: base.Media{URL: fid, Type: "image"}}))
	if err != nil || record.Media[0].Transport != "base64" || !strings.Contains(wireBody(t, wire), "data:text/plain;base64,aGk=") {
		t.Fatalf("local file not inlined: %v %s", err, wireBody(t, wire))
	}
}

// TestUnreadableMediaBecomesNote verifies that not_found/pending/offline becomes a one-line note without failing the whole turn.
func TestUnreadableMediaBecomesNote(t *testing.T) {
	t.Parallel()
	missing, pending, offline := "media://"+string(base.NewFileID()), "media://"+string(base.NewFileID()), "media://"+string(base.NewFileID())
	files := &fakeFiles{addresses: map[string]model.FileAddress{
		missing: {Error: model.FileErrorNotFound},
		pending: {Error: model.FileErrorPending},
		offline: {Error: model.FileErrorOffline},
	}}
	refs := []llm.MediaRef{{Media: base.Media{URL: missing, Type: "image"}}, {Media: base.Media{URL: pending, Type: "image"}}, {Media: base.Media{URL: offline, Type: "image"}}, {ChannelID: base.NewChannelID(), Media: base.Media{URL: channelRef, Type: "image"}}}
	source := &mediaSource{err: errors.ErrUnavailable.New("offline")}
	wire, record, err := newTestService(files, source, "").Prepare(t.Context(), request(llm.ModelInfo{InputModalities: allModalities}, refs...))
	if err != nil {
		t.Fatal(err)
	}
	body := wireBody(t, wire)
	for _, note := range []string{"[Attachment unread: the file cannot currently be located; it may not be registered yet or may have been deleted.]", "[Attachment unread: the file upload has not finished.]", "[Attachment unread: the source is offline and temporarily unavailable.]"} {
		if !strings.Contains(body, note) {
			t.Fatalf("note %q missing: %s", note, body)
		}
	}
	for _, m := range record.Media {
		if m.Transport != "unread" {
			t.Fatalf("unreadable media transported: %+v", record.Media)
		}
	}
	if strings.Count(body, "[Attachment unread: the source is offline and temporarily unavailable.]") != 2 {
		t.Fatalf("offline channel read did not degrade to note: %s", body)
	}
}

// wireBody returns the actual request body; transmitted media content appears only here.
func wireBody(t *testing.T, r llm.Request) string {
	t.Helper()
	body, err := llm.RequestBody(r)
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

func TestPublicMediaURLPassesThrough(t *testing.T) {
	t.Parallel()
	const target = "https://cdn.example.com/a.png?x=1"
	wire, record, err := newTestService(&fakeFiles{}, unusedSource{t}, "").Prepare(t.Context(), request(llm.ModelInfo{InputModalities: allModalities}, llm.MediaRef{ChannelID: base.NewChannelID(), Media: base.Media{URL: target, Type: "image"}}))
	if err != nil {
		t.Fatal(err)
	}
	if body := wireBody(t, wire); record.Media[0].Transport != "url" || !strings.Contains(body, `"image_url":"`+target+`"`) {
		t.Fatalf("public media URL not passed through unchanged: %s", body)
	}
}

// Without MORNING_PUBLIC_URL, instance-hosted files resolve to relative paths and stay inline.
func TestLANOriginKeepsMediaInline(t *testing.T) {
	t.Parallel()
	files := &fakeFiles{}
	source := &mediaSource{remaining: 3}
	service := newTestService(files, source, "")
	wire, record, err := service.Prepare(t.Context(), request(llm.ModelInfo{InputModalities: allModalities}, llm.MediaRef{ChannelID: base.NewChannelID(), Media: base.Media{URL: channelRef, Type: "image"}}))
	if err != nil || record.Media[0].Transport != "base64" || !strings.Contains(wireBody(t, wire), "data:image/png;base64,AAAA") {
		t.Fatalf("relative hosted file not inlined: %+v %v", record.Media, err)
	}
}

// TestPublicHTTPURLRejectsNonPublicNetworks verifies that agentmedia delegates SSRF address checks to publicnet.
func TestPublicHTTPURLRejectsNonPublicNetworks(t *testing.T) {
	t.Parallel()
	rejected := []string{
		"http://127.0.0.1/a.png",
		"http://[::1]/a.png",
		"http://[::ffff:127.0.0.1]/a.png",
		"http://[::ffff:10.0.0.1]/a.png",
		"http://[::ffff:169.254.169.254]/a.png",
		"http://169.254.169.254/latest/meta-data",
		"http://[fe80::1]/a.png",
		"http://[fe80::1%25en0]/a.png",
		"http://10.0.0.1/a.png",
		"http://172.16.0.1/a.png",
		"http://192.168.1.1/a.png",
		"http://[fc00::1]/a.png",
		"http://100.64.0.1/a.png",
		"http://198.18.0.1/a.png",
		"http://0.0.0.0/a.png",
		"http://[2001:db8::1]/a.png",
		"http://localhost/a.png",
		"http://LOCALHOST/a.png",
		"http://sub.localhost/a.png",
		"http://intranet/a.png",
		"file:///etc/passwd",
		"/files/x",
	}
	for _, target := range rejected {
		if publicHTTPURL(target, "") {
			t.Errorf("accepted non-public URL %q", target)
		}
	}
	accepted := []string{
		"https://cdn.example.com/a.png",
		"https://8.8.8.8/a.png",
		"https://[2606:4700:4700::1111]/a.png",
	}
	for _, target := range accepted {
		if !publicHTTPURL(target, "") {
			t.Errorf("rejected public URL %q", target)
		}
	}
	for _, target := range []string{"http://127.0.0.1/a.png", "http://[::ffff:127.0.0.1]/a.png", "http://169.254.169.254/a.png", "http://10.0.0.1/a.png"} {
		fid := "media://" + string(base.NewFileID())
		files := &fakeFiles{addresses: map[string]model.FileAddress{fid: {URL: target}}}
		source := &mediaSource{remaining: 3}
		wire, record, err := newTestService(files, source, "").Prepare(t.Context(), request(llm.ModelInfo{InputModalities: allModalities}, llm.MediaRef{ChannelID: base.NewChannelID(), Media: base.Media{URL: fid, Type: "image"}}))
		if err != nil {
			t.Fatalf("%s: unexpected error %v", target, err)
		}
		if record.Media[0].Transport == "url" || strings.Contains(wireBody(t, wire), target) {
			t.Fatalf("%s: non-public URL leaked directly to provider: transport=%s", target, record.Media[0].Transport)
		}
	}
}
