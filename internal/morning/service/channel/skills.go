package channel

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"reflect"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/rs/zerolog"

	"github.com/vibeidle/morning/internal/base/channelclient"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/id"
	"github.com/vibeidle/morning/pkg/xlog"
)

func parseChannelSkillURI(uri string) (string, bool) {
	const prefix = "skill://"
	const suffix = "/SKILL.md"
	if !strings.HasPrefix(uri, prefix) || !strings.HasSuffix(uri, suffix) {
		return "", false
	}
	name := uri[len(prefix) : len(uri)-len(suffix)]
	if !id.ValidSemantic(name) {
		return "", false
	}
	return name, true
}

func declaredResourceSHA256(spec channelclient.ResourceSpec) (sha string, present bool) {
	if spec.Meta == nil {
		return "", false
	}
	raw, exists := spec.Meta[channelclient.MetaSHA256Key]
	if !exists || raw == nil {
		return "", false
	}
	s, ok := raw.(string)
	if !ok || s == "" {
		return "", false
	}
	return s, true
}

func extractSkillContent(res channelclient.ResourceReadResult) ([]byte, bool) {
	if len(res.Contents) != 1 {
		return nil, false
	}
	item := res.Contents[0]
	var raw []byte
	switch {
	case item.Text != "":
		raw = []byte(item.Text)
	case item.Blob != "":
		decoded, err := base64.StdEncoding.DecodeString(item.Blob)
		if err != nil {
			return nil, false
		}
		raw = decoded
	default:
		return nil, false
	}
	if len(bytes.TrimSpace(raw)) == 0 || !utf8.Valid(raw) || len(raw) > model.MaxChannelSkillBytes {
		return nil, false
	}
	return raw, true
}

func (s *Service) refreshSkillsSnapshot(ctx context.Context, channelID base.ChannelID, b *binding, client *channelclient.Client, resources []channelclient.ResourceSpec) {
	if s.store == nil {
		return
	}
	existingByID := map[string]model.ChannelSkillSnapshot{}
	if row, err := s.store.Channel(ctx, string(channelID)); err == nil {
		if stored, err := row.DecodeSkillsSnapshot(); err == nil {
			for _, item := range stored {
				existingByID[item.ID] = item
			}
		}
	}

	candidates := make([]channelclient.ResourceSpec, 0)
	for _, spec := range resources {
		isSkillMIME := spec.MIMEType == channelclient.SkillMIMEType
		isSkillScheme := strings.HasPrefix(spec.URI, "skill://")
		if !isSkillMIME && !isSkillScheme {
			continue
		}
		uriName, validURI := parseChannelSkillURI(spec.URI)
		if !isSkillMIME || !validURI || spec.Name != uriName {
			zerolog.Ctx(ctx).Warn().Str("channelID", string(channelID)).Str("uri", spec.URI).Str("name", spec.Name).Msg("skipping invalid Channel skill resource declaration")
			continue
		}
		candidates = append(candidates, spec)
	}
	slices.SortFunc(candidates, func(a, b channelclient.ResourceSpec) int {
		return cmp.Or(strings.Compare(a.Name, b.Name), strings.Compare(a.URI, b.URI))
	})

	deduped := make([]channelclient.ResourceSpec, 0, len(candidates))
	seen := make(map[string]struct{}, len(candidates))
	for _, spec := range candidates {
		if _, dup := seen[spec.Name]; dup {
			zerolog.Ctx(ctx).Warn().Str("channelID", string(channelID)).Str("skill", spec.Name).Msg("skipping duplicate Channel skill resource")
			continue
		}
		seen[spec.Name] = struct{}{}
		deduped = append(deduped, spec)
	}
	if len(deduped) > model.MaxChannelSkills {
		zerolog.Ctx(ctx).Warn().Str("channelID", string(channelID)).Int("count", len(deduped)).Int("limit", model.MaxChannelSkills).Msg("Channel skill resources exceed limit; truncating deterministically")
		deduped = deduped[:model.MaxChannelSkills]
	}

	next := make([]model.ChannelSkillSnapshot, 0, len(deduped))
	for _, spec := range deduped {
		name := spec.Name
		title := cmp.Or(strings.TrimSpace(spec.Title), name)
		metaSHA, hasMetaSHA := declaredResourceSHA256(spec)
		if hasMetaSHA && !model.ValidSHA256(metaSHA) {
			zerolog.Ctx(ctx).Warn().Str("channelID", string(channelID)).Str("skill", name).Msg("skipping Channel skill with invalid morning/sha256 metadata")
			continue
		}
		if hasMetaSHA {
			if prev, ok := existingByID[name]; ok && prev.SHA256 == metaSHA && prev.Content != "" {
				next = append(next, model.ChannelSkillSnapshot{
					ID:          name,
					Name:        title,
					Description: spec.Description,
					Content:     prev.Content,
					SHA256:      prev.SHA256,
				})
				continue
			}
		}
		if spec.Size != nil && *spec.Size > model.MaxChannelSkillBytes {
			zerolog.Ctx(ctx).Warn().Str("channelID", string(channelID)).Str("skill", name).Int64("size", *spec.Size).Msg("skipping oversize Channel skill resource")
			continue
		}
		readCtx, cancel := context.WithTimeout(ctx, uiManifestTimeout)
		res, err := client.ReadResource(readCtx, spec.URI)
		cancel()
		if err != nil {
			xlog.WithError(zerolog.Ctx(ctx).Warn(), err).Str("channelID", string(channelID)).Str("skill", name).Msg("Channel skill resource read failed; skipping item")
			continue
		}
		raw, ok := extractSkillContent(res)
		if !ok {
			zerolog.Ctx(ctx).Warn().Str("channelID", string(channelID)).Str("skill", name).Msg("skipping invalid or oversize Channel skill content")
			continue
		}
		sum := sha256.Sum256(raw)
		computedSHA := hex.EncodeToString(sum[:])
		if hasMetaSHA && computedSHA != metaSHA {
			zerolog.Ctx(ctx).Warn().Str("channelID", string(channelID)).Str("skill", name).Msg("skipping Channel skill with SHA-256 mismatch")
			continue
		}
		next = append(next, model.ChannelSkillSnapshot{
			ID:          name,
			Name:        title,
			Description: spec.Description,
			Content:     string(raw),
			SHA256:      computedSHA,
		})
	}
	s.saveSkillsSnapshot(ctx, channelID, b, client, next)
}

func (s *Service) saveSkillsSnapshot(ctx context.Context, channelID base.ChannelID, b *binding, client *channelclient.Client, items []model.ChannelSkillSnapshot) {
	if s.store == nil {
		return
	}
	if items == nil {
		items = []model.ChannelSkillSnapshot{}
	}
	if b != nil {
		b.commit.Lock()
		defer b.commit.Unlock()
		s.mu.Lock()
		current := !s.closed && s.bindings[channelID] == b && b.client == client && b.ctx.Err() == nil
		s.mu.Unlock()
		if !current {
			return
		}
	}
	row, err := s.store.Channel(ctx, string(channelID))
	if err != nil {
		xlog.WithError(zerolog.Ctx(ctx).Error(), err).Str("channelID", string(channelID)).Msg("read Channel skills snapshot failed")
		return
	}
	if stored, err := row.DecodeSkillsSnapshot(); err == nil {
		if stored == nil {
			stored = []model.ChannelSkillSnapshot{}
		}
		if reflect.DeepEqual(stored, items) {
			return
		}
	}
	if err := s.store.SetChannelSkillsSnapshot(ctx, channelID, items); err != nil {
		xlog.WithError(zerolog.Ctx(ctx).Error(), err).Str("channelID", string(channelID)).Msg("save Channel skills snapshot failed")
	}
}

// ChannelSkills returns synced Skills from all local Channels (including offline Channels served from skills_snapshot).
func (s *Service) ChannelSkills(ctx context.Context) ([]model.Skill, error) {
	if s.store == nil {
		return []model.Skill{}, nil
	}
	local, err := s.store.Morning(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := s.store.AllChannels(ctx)
	if err != nil {
		return nil, err
	}
	out := []model.Skill{}
	for _, row := range rows {
		if row.MorningID != local.ID {
			continue
		}
		items, err := row.DecodeSkillsSnapshot()
		if err != nil {
			xlog.WithError(zerolog.Ctx(ctx).Warn(), err).Str("channelID", string(row.ID)).Msg("decode Channel skills snapshot failed")
			continue
		}
		if len(items) == 0 {
			continue
		}
		online := s.IsOnline(row.ID)
		origin := cmp.Or(strings.TrimSpace(row.DisplayName), row.ChannelType+"/"+row.AccountID)
		for _, item := range items {
			if !id.ValidSemantic(item.ID) {
				continue
			}
			out = append(out, model.Skill{
				ID:          base.SkillID("channel." + string(row.ID) + "." + item.ID),
				Name:        cmp.Or(item.Name, item.ID),
				Description: item.Description,
				Content:     item.Content,
				Source:      model.SkillSourceChannel,
				Origin:      origin,
				OriginID:    string(row.ID),
				ReadOnly:    true,
				Offline:     !online,
			})
		}
	}
	slices.SortFunc(out, func(a, b model.Skill) int { return cmp.Compare(a.ID, b.ID) })
	return out, nil
}
