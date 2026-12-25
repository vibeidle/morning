package channel

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"reflect"
	"time"

	"github.com/rs/zerolog"

	"github.com/vibeidle/morning/internal/base/channelclient"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/xlog"
)

// uiManifestTimeout bounds one UI manifest resource discovery/read or remote detail fetch.
const uiManifestTimeout = 10 * time.Second

// refreshResources lists resources once per probe/refresh and feeds both UI manifest and skill snapshot sync.
// ErrResourcesUnsupported or ErrResourcesInvalid clears both declarations; transient list errors keep both last valid values.
func (s *Service) refreshResources(ctx context.Context, id base.ChannelID, b *binding, client *channelclient.Client) {
	listCtx, cancel := context.WithTimeout(ctx, uiManifestTimeout)
	resources, err := client.ListAllResources(listCtx)
	cancel()
	if err != nil {
		switch {
		case errors.Is(err, channelclient.ErrResourcesUnsupported):
			s.saveUIManifest(ctx, id, b, client, nil)
			s.saveSkillsSnapshot(ctx, id, b, client, nil)
		case errors.Is(err, channelclient.ErrResourcesInvalid):
			xlog.WithError(zerolog.Ctx(ctx).Warn(), err).Str("channelID", string(id)).Msg("invalid Channel resources list")
			s.saveUIManifest(ctx, id, b, client, nil)
			s.saveSkillsSnapshot(ctx, id, b, client, nil)
		default:
			xlog.WithError(zerolog.Ctx(ctx).Warn(), err).Str("channelID", string(id)).Msg("Channel resources list failed; keeping last declarations")
		}
		return
	}
	s.refreshUIManifestFrom(ctx, id, b, client, resources)
	s.refreshSkillsSnapshot(ctx, id, b, client, resources)
}

func (s *Service) refreshUIManifestFrom(ctx context.Context, id base.ChannelID, b *binding, client *channelclient.Client, resources []channelclient.ResourceSpec) {
	callCtx, cancel := context.WithTimeout(ctx, uiManifestTimeout)
	raw, declared, err := client.ReadUIManifestFrom(callCtx, resources)
	cancel()

	var manifest *model.ChannelUIManifest
	if err != nil {
		if errors.Is(err, channelclient.ErrResourcesInvalid) {
			xlog.WithError(zerolog.Ctx(ctx).Warn(), err).Str("channelID", string(id)).Msg("invalid UI manifest resource")
			manifest = nil
		} else {
			xlog.WithError(zerolog.Ctx(ctx).Warn(), err).Str("channelID", string(id)).Msg("UI manifest resource read failed; keeping the last declaration")
			return
		}
	} else if declared {
		manifest, err = model.ParseChannelUIManifest(raw)
		if err != nil {
			xlog.WithError(zerolog.Ctx(ctx).Warn(), err).Str("channelID", string(id)).Msg("invalid UI manifest")
			manifest = nil
		}
	}
	s.saveUIManifest(ctx, id, b, client, manifest)
}

func (s *Service) saveUIManifest(ctx context.Context, id base.ChannelID, b *binding, client *channelclient.Client, manifest *model.ChannelUIManifest) {
	if b != nil {
		b.commit.Lock()
		defer b.commit.Unlock()
		s.mu.Lock()
		current := !s.closed && s.bindings[id] == b && b.client == client && b.ctx.Err() == nil
		s.mu.Unlock()
		if !current {
			return
		}
	}
	row, err := s.store.Channel(ctx, string(id))
	if err != nil {
		xlog.WithError(zerolog.Ctx(ctx).Error(), err).Str("channelID", string(id)).Msg("read UI manifest failed")
		return
	}
	if stored, err := row.DecodeUIManifest(); err == nil && reflect.DeepEqual(stored, manifest) {
		return
	}
	if err := s.store.SetChannelUIManifest(ctx, id, manifest); err != nil {
		xlog.WithError(zerolog.Ctx(ctx).Error(), err).Str("channelID", string(id)).Msg("save UI manifest failed")
	}
}

// UIManifest returns the stored declaration. With refresh, a remote Channel fetches its owner's Channel DTO
// and caches any updated uiManifest; an online local Channel re-reads its UI manifest resource.
// Transient failures keep the stored value.
func (s *Service) UIManifest(ctx context.Context, id base.ChannelID, refresh bool) (*model.ChannelUIManifest, error) {
	row, remote, err := s.remoteRow(ctx, id)
	if err != nil {
		return nil, err
	}
	if refresh {
		if remote {
			var profile struct {
				UIManifest jsontext.Value `json:"uiManifest"`
			}
			callCtx, cancel := context.WithTimeout(ctx, uiManifestTimeout)
			remoteErr := s.remoteJSON(callCtx, id, remotePath(id), nil, &profile)
			cancel()
			if remoteErr != nil {
				xlog.WithError(zerolog.Ctx(ctx).Warn(), remoteErr).Str("channelID", string(id)).Msg("remote UI manifest refresh failed; keeping the last declaration")
			} else {
				var manifest *model.ChannelUIManifest
				trimmed := bytes.TrimSpace(profile.UIManifest)
				if len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null")) {
					parsed, parseErr := model.ParseChannelUIManifest(trimmed)
					if parseErr != nil {
						xlog.WithError(zerolog.Ctx(ctx).Warn(), parseErr).Str("channelID", string(id)).Msg("invalid remote UI manifest")
						manifest = nil
					} else {
						manifest = parsed
					}
				}
				s.saveUIManifest(ctx, id, nil, nil, manifest)
				if row, err = s.store.Channel(ctx, string(id)); err != nil {
					return nil, err
				}
			}
		} else {
			s.mu.Lock()
			b := s.bindings[id]
			var client *channelclient.Client
			if !s.closed && b != nil && b.ready && b.alive() && b.ctx.Err() == nil {
				client = b.client
			}
			s.mu.Unlock()
			if client != nil {
				s.refreshResources(ctx, id, b, client)
				if row, err = s.store.Channel(ctx, string(id)); err != nil {
					return nil, err
				}
			}
		}
	}
	return row.DecodeUIManifest()
}
