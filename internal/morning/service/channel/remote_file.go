package channel

import (
	"context"
	"net/http"
	"strings"

	"github.com/vibeidle/morning/internal/base/channelclient"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/pkg/errors"
)

func (s *Service) localMorning(ctx context.Context) (base.MorningID, error) {
	s.mu.Lock()
	id := s.localMorningID
	s.mu.Unlock()
	if id != "" {
		return id, nil
	}
	local, err := s.store.Morning(ctx)
	if err != nil {
		return "", err
	}
	s.mu.Lock()
	if s.localMorningID == "" {
		s.localMorningID = local.ID
	}
	id = s.localMorningID
	s.mu.Unlock()
	return id, nil
}

// fileClient keeps FileID capability reads separate from Channel data permissions.
func (s *Service) fileClient(ctx context.Context, id base.ChannelID, known bool) (*channelclient.Client, bool, error) {
	if client, err := s.GetClient(id); err == nil {
		return client, false, nil
	}
	row, err := s.store.Channel(ctx, string(id))
	if err != nil {
		return nil, false, err
	}
	localID, err := s.localMorning(ctx)
	if err != nil {
		return nil, false, err
	}
	if row.MorningID == localID {
		client, err := s.GetClient(id)
		return client, false, err
	}
	remotes := s.remoteChannels()
	if remotes == nil {
		return nil, true, errors.ErrUnavailable
	}
	return channelclient.New(remoteFileTransport{remotes, id, known}, s.timeout), true, nil
}

type remoteFileTransport struct {
	remotes RemoteChannels
	id      base.ChannelID
	known   bool
}

func (t remoteFileTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	req := r.Clone(r.Context())
	req.URL = r.URL.Clone()
	if r.Method == http.MethodPost && r.URL.Path == "/call" {
		req.URL.Path = "/channel-files/" + string(t.id)
		if t.known {
			req.URL.RawQuery = "known=true"
		}
	} else if (r.Method == http.MethodGet || r.Method == http.MethodHead) && strings.HasPrefix(r.URL.Path, "/files/") {
		req.URL.Path = "/channel-files/" + string(t.id) + strings.TrimPrefix(r.URL.Path, "/files")
		if r.URL.RawPath != "" {
			req.URL.RawPath = "/channel-files/" + string(t.id) + strings.TrimPrefix(r.URL.RawPath, "/files")
		}
	} else {
		return nil, errors.ErrPermissionDenied
	}
	return t.remotes.RemoteRequest(r.Context(), t.id, "", req)
}
