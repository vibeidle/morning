package channel

import (
	"context"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/vibeidle/morning/internal/base/channelclient"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/mediaref"
)

// DiscoverFiles asks online owners without interpreting proxy fallbacks as existence.
func (s *Service) DiscoverFiles(ctx context.Context, refs []mediaref.Reference, hint base.ChannelID) ([]model.FileOwner, error) {
	if model.ToolCallerFrom(ctx).Kind == "" {
		ctx = model.WithToolCaller(ctx, "internal", "file.lookup")
	}
	result := make([]model.FileOwner, len(refs))
	failed := make([]bool, len(refs))
	for i := range result {
		result[i].Error = model.FileErrorNotFound
	}
	s.mu.Lock()
	var ids []base.ChannelID
	for id, b := range s.bindings {
		if !s.closed && b.ready && b.alive() {
			ids = append(ids, id)
		}
	}
	s.mu.Unlock()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var mu sync.Mutex
	ask := func(id base.ChannelID) {
		mu.Lock()
		var indexes []int
		var batch []mediaref.Reference
		for i, r := range refs {
			if result[i].ChannelID == "" {
				indexes = append(indexes, i)
				batch = append(batch, r)
			}
		}
		mu.Unlock()
		if len(batch) == 0 {
			return
		}
		answers := s.DiscoverChannelFiles(ctx, id, batch)
		mu.Lock()
		defer mu.Unlock()
		for j, i := range indexes {
			if result[i].ChannelID != "" {
				continue
			}
			switch answers[j].Error {
			case "", model.FileErrorPending:
				result[i] = model.FileOwner{ChannelID: id, Error: answers[j].Error, URL: answers[j].URL, ExpiresAt: answers[j].ExpiresAt, Probed: answers[j].Probed}
			case model.FileErrorNotFound:
			default:
				failed[i] = true
			}
		}
		complete := true
		for _, r := range result {
			complete = complete && r.ChannelID != ""
		}
		if complete {
			cancel()
		}
	}
	if hint != "" {
		if slices.Contains(ids, hint) {
			ask(hint)
			ids = slices.DeleteFunc(ids, func(id base.ChannelID) bool { return id == hint })
		} else if _, remote, err := s.fileClient(ctx, hint, false); err == nil && remote {
			ask(hint)
		}
	}
	jobs := make(chan base.ChannelID)
	var wg sync.WaitGroup
	for range min(8, len(ids)) {
		wg.Go(func() {
			for id := range jobs {
				ask(id)
			}
		})
	}
	for _, id := range ids {
		select {
		case jobs <- id:
		case <-ctx.Done():
		}
	}
	close(jobs)
	wg.Wait()
	for i := range result {
		if result[i].ChannelID == "" && (failed[i] || ctx.Err() != nil) {
			result[i].Error = model.FileErrorOffline
		}
	}
	return result, nil
}

// DiscoverChannelFiles probes one owner, including its current remote route.
func (s *Service) DiscoverChannelFiles(ctx context.Context, id base.ChannelID, refs []mediaref.Reference) []model.FileAddress {
	parentCtx := model.WithToolCaller(ctx, "internal", "file.lookup")
	out := make([]model.FileAddress, len(refs))
	for i := range out {
		out[i].Error = model.FileErrorOffline
	}
	callCtx, cancel := context.WithTimeout(parentCtx, s.timeout)
	defer cancel()
	client, remote, err := s.fileClient(callCtx, id, false)
	if err != nil {
		return out
	}
	if remote || s.declares(id, channelclient.ToolFileResolve) {
		raw := make([]string, len(refs))
		for i, ref := range refs {
			raw[i] = ref.String()
		}
		items, err := client.ResolveFiles(withSkipToolLog(callCtx), raw)
		if err != nil {
			s.warnFileResolveFailure(parentCtx, id, "discover", err)
			return out
		}
		for i, item := range items {
			switch item.Error {
			case "", model.FileErrorPending, model.FileErrorNotFound:
				out[i].Error, out[i].Probed = item.Error, item.Probed && item.Error != model.FileErrorNotFound
				if channelclient.ValidRedirect(item.URL) {
					out[i].URL = item.URL
					out[i].ExpiresAt, _ = time.Parse(time.RFC3339, item.ExpiresAt)
				}
			}
		}
		return out
	}
	for i, ref := range refs {
		response, err := client.GetFile(callCtx, http.MethodHead, ref, nil)
		if errors.Is(err, errors.ErrNotFound) {
			out[i].Error = model.FileErrorNotFound
			continue
		}
		if err != nil {
			continue
		}
		response.Body.Close()
		if response.StatusCode == http.StatusOK || response.StatusCode == http.StatusFound {
			out[i].Error, out[i].Probed = "", true
		}
	}
	return out
}
