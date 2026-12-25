package link

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"io"
	"net/http"
	"slices"

	"github.com/vibeidle/morning/internal/base/channelclient"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/mediaref"
)

// fileTransports includes both directions regardless of Channel advertisements or sharing grants.
func (s *Service) fileTransports() map[base.MorningID]http.RoundTripper {
	s.mu.Lock()
	defer s.mu.Unlock()
	result := make(map[base.MorningID]http.RoundTripper)
	for _, c := range s.connections() {
		if !s.closed && c.ctx.Err() == nil && c.session != nil && !c.session.IsClosed() && c.transport != nil {
			result[c.row.ID] = c.transport
		}
	}
	return result
}

// DiscoverFiles queries unvisited linked instances under the caller's overall deadline.
func (s *Service) DiscoverFiles(ctx context.Context, q model.FileQuery) ([]model.FileLocation, error) {
	ctx, cancel := context.WithDeadline(ctx, q.Deadline)
	defer cancel()
	raw, err := json.Marshal(q)
	if err != nil {
		return nil, err
	}
	out := make([]model.FileLocation, len(q.Refs))
	for i := range out {
		out[i].Error = model.FileErrorNotFound
	}
	type answer struct {
		id    base.MorningID
		items []model.FileLocation
	}
	transports := s.fileTransports()
	completed := make(chan answer, len(transports))
	slots := make(chan struct{}, 8)
	count := 0
	for id, transport := range transports {
		if slices.Contains(q.Visited, id) {
			continue
		}
		count++
		go func() {
			a := answer{id: id}
			defer func() { completed <- a }()
			select {
			case slots <- struct{}{}:
			case <-ctx.Done():
				return
			}
			defer func() { <-slots }()
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://link/files/query", bytes.NewReader(raw))
			if err != nil {
				return
			}
			req.Header.Set("Content-Type", "application/json")
			response, err := transport.RoundTrip(req)
			if err != nil {
				return
			}
			defer response.Body.Close()
			if response.StatusCode != http.StatusOK {
				return
			}
			var envelope struct {
				Code *string `json:"code"`
				Data struct {
					Items []model.FileLocation `json:"items"`
				} `json:"data"`
			}
			if json.UnmarshalRead(io.LimitReader(response.Body, 1<<20), &envelope) != nil || envelope.Code == nil || *envelope.Code != "ok" || len(envelope.Data.Items) != len(out) {
				return
			}
			a.items = envelope.Data.Items
		}()
	}
	for range count {
		var a answer
		select {
		case a = <-completed:
		case <-ctx.Done():
			for i := range out {
				if !out[i].Found {
					out[i].Error = model.FileErrorOffline
				}
			}
			return out, nil
		}
		complete := true
		for i := range out {
			if !out[i].Found {
				if len(a.items) == 0 {
					out[i].Error = model.FileErrorOffline
				} else if item := a.items[i]; item.Found && (item.Error == "" || item.Error == model.FileErrorPending) {
					out[i] = model.FileLocation{Found: true, InstanceID: a.id, Error: item.Error}
				} else if item.Error != model.FileErrorNotFound {
					out[i].Error = model.FileErrorOffline
				}
			}
			complete = complete && out[i].Found
		}
		if complete {
			return out, nil
		}
	}
	return out, nil
}

// GetFile streams one next hop without storing bytes or retrying on another connection.
func (s *Service) GetFile(ctx context.Context, id base.MorningID, method string, ref mediaref.Reference, header http.Header) (*http.Response, error) {
	transport := s.fileTransports()[id]
	if transport == nil {
		return nil, errors.ErrUnavailable
	}
	return channelclient.New(fileTransport{service: s, next: id, transport: transport}, 0).GetFile(ctx, method, ref, header)
}

// fileTransport guards fallback bytes, which have no Channel route to perform the check.
type fileTransport struct {
	service   *Service
	next      base.MorningID
	transport http.RoundTripper
}

func (t fileTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	req, err := t.service.forwardRequest(r.Context(), r, t.next)
	if errors.Is(err, errors.ErrUnavailable) {
		return refusalResponse(http.StatusServiceUnavailable), nil
	}
	if err != nil {
		return nil, err
	}
	return t.transport.RoundTrip(req)
}
