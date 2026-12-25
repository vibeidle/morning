package file

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	baseconf "github.com/vibeidle/morning/internal/base/conf"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/storage"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/mediaref"
)

type recordingChannels struct{ ChannelFiles }

func (c *recordingChannels) ResolveFiles(_ context.Context, id base.ChannelID, refs []mediaref.Reference) ([]model.FileAddress, error) {
	result := make([]model.FileAddress, len(refs))
	for i, ref := range refs {
		result[i] = model.FileAddress{Ref: ref.String(), URL: "/files/" + ref.FilePath()}
	}
	return result, nil
}

func resolveService(t *testing.T, store *db.Store) *Service {
	t.Helper()
	s3 := map[string]any{"bucket_name": "bucket", "region": "us-east-1", "endpoint": "https://s3.example.test", "access_key": "test", "secret_key": "test-secret", "use_path_style": true}
	objects, err := storage.NewService(baseconf.StorageConfig{Items: []baseconf.StorageItem{
		{ID: "disk", Type: "local", Config: map[string]any{"base_path": t.TempDir()}},
		{ID: "signed", Type: "s3", Config: s3},
		{ID: "public", Type: "s3", PublicDomain: "https://cdn.example.test/", Config: s3},
	}})
	if err != nil {
		t.Fatal(err)
	}
	return New(store, objects, nil, nil, "")
}

func TestResolveBranches(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		s := resolveService(t, store)
		channels := &recordingChannels{}
		s.SetResolver(channels, "", time.Second)
		create := func(f model.File) base.FileID {
			t.Helper()
			f.ID = base.NewFileID()
			if f.Name == "" {
				f.Name = "x.txt"
			}
			if err := store.CreateFile(t.Context(), &f); err != nil {
				t.Fatal(err)
			}
			return f.ID
		}
		local := create(model.File{PrimaryStorageID: "disk", Status: model.FileStatusSuccess})
		signed := create(model.File{PrimaryStorageID: "signed", Status: model.FileStatusSuccess, Ext: ".png"})
		public := create(model.File{PrimaryStorageID: "public", Status: model.FileStatusSuccess})
		fetching := create(model.File{PrimaryStorageID: "disk", Status: model.FileStatusPending, URL: "https://origin.example.test/a.png"})
		failedURL := create(model.File{PrimaryStorageID: "disk", Status: model.FileStatusFailed, URL: "https://origin.example.test/b.png"})
		pending := create(model.File{PrimaryStorageID: "disk", Status: model.FileStatusPending})
		failed := create(model.File{PrimaryStorageID: "disk", Status: model.FileStatusFailed})
		chA := base.NewChannelID()
		if err := store.CreateFile(t.Context(), &model.File{ID: "file_0000000000e008000000000000", Role: model.FileRoleKnown, ChannelID: chA}); err != nil {
			t.Fatal(err)
		}
		const fid = "file_0000000000e008000000000000"
		refs := []string{
			"media://" + string(local) + "/report.txt?v=1",
			"media://" + string(signed),
			"media://" + string(public),
			"media://" + string(fetching),
			"media://" + string(failedURL),
			"media://" + string(pending),
			"media://" + string(failed),
			"media://" + string(base.NewFileID()),
			"media://" + fid + ".jpg",
			"https://example.com/a.png?x=1",
			"media://" + fid,
			"media://" + fid + "/n.png",
			"ftp://example.com/a",
			"media://not-a-ref",
			"https://user:pw@example.com/a",
		}
		before := time.Now()
		got, err := s.Resolve(t.Context(), refs)
		if err != nil || len(got) != len(refs) {
			t.Fatalf("resolve: %v %d", err, len(got))
		}
		for i, ref := range refs {
			if got[i].Ref != ref {
				t.Fatalf("order not preserved at %d: %q", i, got[i].Ref)
			}
		}
		want := func(i int, url, errText string) {
			t.Helper()
			if got[i].URL != url || got[i].Error != errText {
				t.Fatalf("%d %s: got url=%q error=%q", i, refs[i], got[i].URL, got[i].Error)
			}
		}
		want(0, "/files/"+string(local)+"/report.txt?v=1", "")
		u, err := url.Parse(got[1].URL)
		if err != nil || u.Host != "s3.example.test" || u.Path != "/bucket/"+string(signed)+".png" || u.Query().Get("X-Amz-Signature") == "" || got[1].Error != "" {
			t.Fatalf("signed address: %+v", got[1])
		}
		if exp := got[1].ExpiresAt; exp.Before(before.Add(time.Hour-time.Minute)) || exp.After(time.Now().Add(time.Hour+time.Second)) {
			t.Fatalf("signed expiry: %v", exp)
		}
		want(2, "https://cdn.example.test/"+string(public), "")
		if !got[2].ExpiresAt.IsZero() || !got[0].ExpiresAt.IsZero() {
			t.Fatal("long-lived address carries an expiry")
		}
		want(3, "https://origin.example.test/a.png", "")
		want(4, "https://origin.example.test/b.png", "")
		want(5, "", model.FileErrorPending)
		want(6, "", model.FileErrorNotFound)
		want(7, "", model.FileErrorNotFound)
		want(8, "/files/"+fid+".jpg", "")
		want(9, refs[9], "")
		want(10, "/files/"+fid, "")
		want(11, "/files/"+fid+"/n.png", "")
		want(12, "", model.FileErrorInvalid)
		want(13, "", model.FileErrorInvalid)
		want(14, "", model.FileErrorInvalid)
		s.SetResolver(channels, "https://morning.example.com/", time.Second)
		got, err = s.Resolve(t.Context(), []string{refs[0], refs[8], refs[2]})
		if err != nil || got[0].URL != "https://morning.example.com/files/"+string(local)+"/report.txt?v=1" || got[1].URL != "https://morning.example.com/files/"+fid+".jpg" || got[2].URL != "https://cdn.example.test/"+string(public) {
			t.Fatalf("public URL completion: %+v %v", got, err)
		}

		s.SetResolver(nil, "", time.Second)
		got, err = s.Resolve(t.Context(), []string{refs[8]})
		if err != nil || got[0].Error != model.FileErrorOffline {
			t.Fatalf("missing channel resolver: %+v %v", got, err)
		}
		if _, err := s.Resolve(t.Context(), make([]string, MaxResolveRefs+1)); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("limit not enforced: %v", err)
		}
		if got, err := s.Resolve(t.Context(), nil); err != nil || len(got) != 0 {
			t.Fatalf("empty: %v %v", got, err)
		}

		internalURL := create(model.File{PrimaryStorageID: "disk", Status: model.FileStatusPending, URL: "https://127.0.0.1/secret.pdf"})
		privateURL := create(model.File{PrimaryStorageID: "disk", Status: model.FileStatusFailed, URL: "https://10.0.0.1/internal.txt"})
		localhostURL := create(model.File{PrimaryStorageID: "disk", Status: model.FileStatusPending, URL: "https://localhost/private"})
		singleSegment := create(model.File{PrimaryStorageID: "disk", Status: model.FileStatusFailed, URL: "https://intranet/doc"})
		got, err = s.Resolve(t.Context(), []string{"media://" + string(internalURL), "media://" + string(privateURL), "media://" + string(localhostURL), "media://" + string(singleSegment)})
		if err != nil || len(got) != 4 {
			t.Fatalf("internal URL resolve: %v %d", err, len(got))
		}
		want(0, "/files/"+string(internalURL), "")
		want(1, "/files/"+string(privateURL), "")
		want(2, "/files/"+string(localhostURL), "")
		want(3, "/files/"+string(singleSegment), "")
	})
}

func TestSharingUpdatesFileLinks(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		s := resolveService(t, store)
		s.SetResolver(&recordingChannels{}, "", time.Second)
		origin := "http://127.0.0.1:8080"
		s.SetPublicURL(func() string { return origin })
		file := model.File{ID: base.NewFileID(), Name: "synthetic.txt", PrimaryStorageID: "disk", Status: model.FileStatusSuccess}
		if err := store.CreateFile(t.Context(), &file); err != nil {
			t.Fatal(err)
		}
		channel := base.NewChannelID()
		if err := store.CreateFile(t.Context(), &model.File{ID: "file_0000000000e008000000000000", Role: model.FileRoleKnown, ChannelID: channel}); err != nil {
			t.Fatal(err)
		}
		refs := []string{"media://" + string(file.ID), "media://file_0000000000e008000000000000"}
		for _, sharing := range []bool{false, true, false} {
			origin = "http://127.0.0.1:8080"
			if sharing {
				origin = "http://192.0.2.10:8080"
			}
			got, err := s.DownloadURL(t.Context(), file.ID, 300)
			if err != nil || got != origin+"/files/"+string(file.ID) {
				t.Fatalf("download: %s, %v", got, err)
			}
			addresses, err := s.Resolve(t.Context(), refs)
			if err != nil {
				t.Fatal(err)
			}
			for _, address := range addresses {
				if !strings.HasPrefix(address.URL, "/files/") {
					t.Fatalf("resolver expanded derived LAN origin without MORNING_PUBLIC_URL: %+v", address)
				}
			}
		}

		s.SetResolver(&recordingChannels{}, "https://morning.example.test", time.Second)
		abs, err := s.ResolveWithOptions(t.Context(), refs, model.ResolveOptions{})
		if err != nil {
			t.Fatal(err)
		}
		for _, address := range abs {
			if !strings.HasPrefix(address.URL, "https://morning.example.test/files/") {
				t.Fatalf("explicit public URL not applied: %+v", address)
			}
		}
		rel, err := s.ResolveWithOptions(t.Context(), refs, model.ResolveOptions{RelativeURL: true})
		if err != nil {
			t.Fatal(err)
		}
		for _, address := range rel {
			if !strings.HasPrefix(address.URL, "/files/") {
				t.Fatalf("relative option did not keep /files/ path: %+v", address)
			}
		}
	})
}

func (c *recordingChannels) DiscoverFiles(_ context.Context, refs []mediaref.Reference, _ base.ChannelID) ([]model.FileOwner, error) {
	out := make([]model.FileOwner, len(refs))
	for i := range out {
		out[i].Error = model.FileErrorNotFound
	}
	return out, nil
}
func (c *recordingChannels) LocalFile(context.Context, string) (string, int64, string, error) {
	return "", 0, "", nil
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (fn roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return fn(req)
}

func TestResolveLocalExternalURLUnavailable(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		s := resolveService(t, store)
		if err := s.Initialize(t.Context(), t.TempDir()); err != nil {
			t.Fatal(err)
		}
		s.client = &http.Client{
			Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: http.StatusBadGateway,
					Header:     make(http.Header),
					Body:       io.NopCloser(strings.NewReader("upstream failure")),
					Request:    req,
				}, nil
			}),
		}

		const externalURL = "https://cdn.example.test/media/unavailable.png"
		localItems, err := s.ResolveWithOptions(t.Context(), []string{externalURL}, model.ResolveOptions{Local: true})
		if err != nil || len(localItems) != 1 {
			t.Fatalf("local resolve = %+v, %v", localItems, err)
		}
		if localItems[0].LocalPath != "" || localItems[0].URL != "" || localItems[0].Error != model.FileErrorUnavailable {
			t.Fatalf("local external URL failure = %+v, want error=%q", localItems[0], model.FileErrorUnavailable)
		}

		tcpItems, err := s.ResolveWithOptions(t.Context(), []string{externalURL}, model.ResolveOptions{})
		if err != nil || len(tcpItems) != 1 {
			t.Fatalf("tcp resolve = %+v, %v", tcpItems, err)
		}
		if tcpItems[0].Error != "" || tcpItems[0].URL != externalURL {
			t.Fatalf("tcp external URL = %+v, want original URL %q", tcpItems[0], externalURL)
		}

		chA := base.NewChannelID()
		channelFile := model.File{ID: base.NewFileID(), Role: model.FileRoleKnown, ChannelID: chA}
		if err := store.CreateFile(t.Context(), &channelFile); err != nil {
			t.Fatal(err)
		}
		channelItems, err := s.ResolveWithOptions(t.Context(), []string{"media://" + string(channelFile.ID)}, model.ResolveOptions{Local: true})
		if err != nil || len(channelItems) != 1 {
			t.Fatalf("channel local resolve = %+v, %v", channelItems, err)
		}
		if channelItems[0].Error != model.FileErrorOffline {
			t.Fatalf("channel-owned local failure = %+v, want error=%q", channelItems[0], model.FileErrorOffline)
		}
	})
}
