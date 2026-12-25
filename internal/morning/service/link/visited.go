package link

import (
	"context"
	"encoding/json/v2"
	"io"
	"net/http"
	"slices"
	"strings"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/linkcontext"
	"github.com/vibeidle/morning/pkg/errors"
)

const visitedHeader = "X-Morning-Visited"

// refusalResponse keeps a pre-dispatch refusal distinct from an uncertain transport failure.
func refusalResponse(status int) *http.Response {
	code := "common.unavailable"
	message := "Service unavailable."
	switch status {
	case http.StatusBadRequest:
		code = "common.bad_request"
		message = "Bad request."
	case http.StatusForbidden:
		code = "common.permission_denied"
		message = "Permission denied."
	case http.StatusNotFound:
		code = "common.not_found"
		message = "Resource not found."
	}
	return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"code":"` + code + `","message":"` + message + `"}`))}
}

func (s *Service) receiveVisited(r *http.Request, neighbour base.MorningID) (context.Context, error) {
	var ids []base.MorningID
	if len(r.Header.Values(visitedHeader)) != 1 || json.Unmarshal([]byte(r.Header.Get(visitedHeader)), &ids) != nil || len(ids) == 0 || ids[len(ids)-1] != neighbour {
		return nil, errors.ErrInvalidArgument.New("Invalid link ancestry.")
	}
	seen := make(map[base.MorningID]bool, len(ids))
	for _, id := range ids {
		if id.Validate() != nil || seen[id] {
			return nil, errors.ErrInvalidArgument.New("Invalid link ancestry.")
		}
		seen[id] = true
	}
	if seen[s.localID] {
		return nil, errors.ErrUnavailable.New("Instance link route loops.")
	}
	return linkcontext.WithVisited(r.Context(), append(ids, s.localID)), nil
}

func (s *Service) forwardRequest(ctx context.Context, r *http.Request, neighbour base.MorningID) (*http.Request, error) {
	ids := linkcontext.Visited(ctx)
	if len(ids) == 0 {
		ids = []base.MorningID{s.localID}
	}
	if slices.Contains(ids, neighbour) {
		return nil, errors.ErrUnavailable.New("Instance link route loops.")
	}
	data, err := json.Marshal(ids)
	if err != nil {
		return nil, err
	}
	req := r.Clone(ctx)
	req.Header.Set(visitedHeader, string(data))
	req.Header.Del("Authorization")
	req.Header.Del("Cookie")
	return req, nil
}
