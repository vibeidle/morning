// Package apikey manages account credentials, live verification, and coalesced usage timestamp writes.
package apikey

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/rs/zerolog"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/xlog"
)

const flushInterval = 30 * time.Second

// Service verifies current credentials and coalesces usage timestamp writes.
type Service struct {
	changed       chan struct{}
	db            *db.Store
	mu            sync.Mutex
	lastUsedAtMap map[base.APIKeyID]time.Time
	cancel        context.CancelFunc
	done          chan struct{}
}

// New only constructs the service; it starts no background work.
func New(store *db.Store) *Service {
	return &Service{changed: make(chan struct{}), db: store, lastUsedAtMap: make(map[base.APIKeyID]time.Time)}
}

// Create generates and saves the raw key; the zero status defaults to active.
func (s *Service) Create(ctx context.Context, key *model.APIKey) (*model.APIKey, error) {
	if strings.TrimSpace(key.Name) == "" {
		key.Name = "Device Link " + time.Now().Format("01-02 15:04")
	}
	if err := s.validateScope(ctx, key); err != nil {
		return nil, err
	}
	if key.Status == 0 {
		key.Status = model.APIKeyStatusActive
	}
	if !model.IsValidAPIKeyStatus(key.Status) {
		return nil, errors.ErrInvalidArgument.New("Invalid API key status.")
	}

	raw, err := s.generateKey(ctx)
	if err != nil {
		return nil, err
	}
	key.Key = raw
	if key.ID == "" {
		key.ID = base.NewAPIKeyID()
	}
	key.CreatedAt = time.Now().UTC()
	key.UpdatedAt = key.CreatedAt
	if err := s.db.CreateAPIKey(ctx, key); err != nil {
		return nil, err
	}
	s.notifyChanges()
	return key, nil
}

// generateKey preserves the key format and regenerates on collision.
func (s *Service) generateKey(ctx context.Context) (string, error) {
	for {
		key := fmt.Sprintf("sk-%sSW1nTUNQ%s", randomAlphanumeric(20), randomAlphanumeric(20))
		_, err := s.GetByKey(ctx, key)
		if errors.Is(err, errors.ErrNotFound) {
			return key, nil
		}
		if err != nil {
			return "", err
		}
	}
}

// randomAlphanumeric generates a random segment without URL-encoded separators.
func randomAlphanumeric(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	s := base64.RawURLEncoding.EncodeToString(b)[:n]
	if strings.ContainsAny(s, "-_") {
		return randomAlphanumeric(n)
	}
	return s
}

// Get reads a credential; HTTP authorizes administrator access before reading it.
func (s *Service) Get(ctx context.Context, id base.APIKeyID) (*model.APIKey, error) {
	if err := id.Validate(); err != nil {
		return nil, err
	}
	return s.db.APIKey(ctx, id)
}

// GetByKey queries by raw key.
func (s *Service) GetByKey(ctx context.Context, raw string) (*model.APIKey, error) {
	return s.db.APIKeyByKey(ctx, raw)
}

// List queries instance credentials by field with pagination.
func (s *Service) List(ctx context.Context, page model.Page, filters map[string]any) ([]*model.APIKey, int64, error) {
	if _, err := page.PageSize(); err != nil {
		return nil, 0, err
	}
	return s.db.APIKeys(ctx, page, filters)
}

// Update replaces only credential metadata, preserving the owning account and key.
func (s *Service) Update(ctx context.Context, key *model.APIKey) (*model.APIKey, error) {
	if utf8.RuneCountInString(key.Name) > 100 || !model.IsValidAPIKeyStatus(key.Status) {
		return nil, errors.ErrInvalidArgument.New("Invalid API key name or status.")
	}
	if err := s.validateScope(ctx, key); err != nil {
		return nil, err
	}
	existing, err := s.Get(ctx, key.ID)
	if err != nil {
		return nil, err
	}
	if existing.ReadOnly {
		return nil, errors.ErrConflict.New("Environment-managed keys are read-only.")
	}
	if err := s.db.UpdateAPIKeyFields(ctx, key.ID, map[string]any{"admin": key.Admin, "name": key.Name, "status": key.Status, "channel_permissions": key.ChannelPermissions, "all_channels": key.AllChannels, "all_channels_read_only": key.AllChannelsReadOnly, "channel_access": key.ChannelAccess, "morning_access": key.MorningAccess, "workspace_read": key.WorkspaceRead}); err != nil {
		return nil, err
	}
	s.notifyChanges()
	return s.Get(ctx, key.ID)
}

// Delete physically deletes and immediately revokes a credential; later rotation cannot restore the deleted row.
func (s *Service) Delete(ctx context.Context, id base.APIKeyID) error {
	if err := id.Validate(); err != nil {
		return err
	}
	key, err := s.Get(ctx, id)
	if err != nil {
		return err
	}
	if key.ReadOnly {
		return errors.ErrConflict.New("Environment-managed keys are read-only.")
	}
	if err := s.db.DeleteAPIKey(ctx, id); err != nil {
		return err
	}
	s.notifyChanges()
	return nil
}

// UpdateKey replaces the raw key with the caller's key, preserving status.
func (s *Service) UpdateKey(ctx context.Context, id base.APIKeyID, key string) (*model.APIKey, error) {
	old, err := s.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	if old.ReadOnly {
		return nil, errors.ErrConflict.New("Environment-managed keys are read-only.")
	}
	if key == "" {
		key, err = s.generateKey(ctx)
		if err != nil {
			return nil, err
		}
	}
	if err := model.ValidateAPIKey(key); err != nil {
		return nil, err
	}
	if err := s.db.UpdateAPIKeyFields(ctx, id, map[string]any{"key": key}); err != nil {
		return nil, err
	}
	s.notifyChanges()
	return s.Get(ctx, id)
}

// Verify reads the current credential and records successful use.
func (s *Service) Verify(ctx context.Context, raw string) (*model.APIKey, error) {
	if strings.Contains(raw, ":") {
		return nil, model.ErrAuthInvalidCredentials.Wrap(errors.ErrUnauthenticated, "")
	}
	key, err := s.db.APIKeyByKey(ctx, raw)
	if err != nil {
		if errors.Is(err, errors.ErrNotFound) {
			return nil, model.ErrAuthInvalidCredentials.Wrap(errors.ErrUnauthenticated, "")
		}
		return nil, err
	}
	if !key.IsActive() {
		return nil, model.ErrAuthKeyDisabled.Wrap(errors.ErrUnauthenticated, "")
	}

	s.recordLastUsedAt(key.ID)
	return key, nil
}

// Start begins background coalescing once; the owner must call Shutdown before closing the DB.
func (s *Service) Start(ctx context.Context) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.done != nil {
		return
	}
	ctx, s.cancel = context.WithCancel(ctx)
	s.done = make(chan struct{})
	go func() {
		defer close(s.done)
		ticker := time.NewTicker(flushInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				if err := s.flushLastUsedAt(ctx); err != nil {
					xlog.WithError(zerolog.Ctx(ctx).Error(), err).Msg("flush API key use failed")
				}
			case <-ctx.Done():
				return
			}
		}
	}()
}

// Shutdown waits for the background worker and flushes; on failure it retains pending writes and returns the error to the caller.
func (s *Service) Shutdown(ctx context.Context) error {
	s.mu.Lock()
	cancel, done := s.cancel, s.done
	s.mu.Unlock()
	if cancel != nil {
		cancel()
		<-done
	}
	return s.flushLastUsedAt(ctx)
}

// recordLastUsedAt coalesces usage timestamps for the current credential to avoid a database write per request.
func (s *Service) recordLastUsedAt(id base.APIKeyID) {
	s.mu.Lock()
	s.lastUsedAtMap[id] = time.Now().UTC()
	s.mu.Unlock()
}

// flushLastUsedAt writes usage timestamps in batches; failures merge back into pending writes without overwriting newer timestamps.
func (s *Service) flushLastUsedAt(ctx context.Context) error {
	s.mu.Lock()
	data := s.lastUsedAtMap
	s.lastUsedAtMap = make(map[base.APIKeyID]time.Time)
	s.mu.Unlock()
	if len(data) == 0 {
		return nil
	}
	if err := s.db.BatchUpdateLastUsedAt(ctx, data); err != nil {
		s.mu.Lock()
		for id, at := range data {
			if at.After(s.lastUsedAtMap[id]) {
				s.lastUsedAtMap[id] = at
			}
		}
		s.mu.Unlock()
		return err
	}
	return nil
}

// validateScope rejects contradictory grants and nonexistent Channel IDs at the management boundary.
func (s *Service) validateScope(ctx context.Context, key *model.APIKey) error {
	if key.ChannelPermissions.IsSQLNull() {
		var err error
		key.ChannelPermissions, err = sqltype.EncodeJSON([]base.ChannelPermission{})
		if err != nil {
			return err
		}
	}
	grants, err := key.ChannelPermissions.Decode[[]base.ChannelPermission]()
	if err != nil {
		return err
	}
	if grants == nil {
		key.ChannelPermissions, err = sqltype.EncodeJSON([]base.ChannelPermission{})
		if err != nil {
			return err
		}
	}
	if key.Admin && (key.AllChannels || len(grants) > 0 || key.AllChannelsReadOnly || key.ChannelAccess || key.MorningAccess || key.WorkspaceRead) {
		return errors.ErrInvalidArgument.New("Admin keys imply all permissions; Channel scope and grants must be unset.")
	}
	if key.AllChannels && len(grants) != 0 {
		return errors.ErrInvalidArgument.New("Choose all Channels or an explicit Channel set.")
	}
	if key.AllChannelsReadOnly && !key.AllChannels {
		return errors.ErrInvalidArgument.New("allChannelsReadOnly requires allChannels.")
	}
	seen := map[string]bool{}
	for _, grant := range grants {
		id := grant.ChannelID
		if seen[id] {
			return errors.ErrInvalidArgument.New("Duplicate Channel permission.")
		}
		seen[id] = true
		if err := base.ChannelID(id).Validate(); err != nil {
			return err
		}
		if _, err := s.db.Channel(ctx, id); err != nil {
			return err
		}
	}
	return nil
}

// Initialize creates the first default or maintains the environment-managed administrator.
// Restoring an environment override reclaims its retained credential rather than creating a second key.
// It reports created=true only when a fresh default key is inserted without an explicit override.
func (s *Service) Initialize(ctx context.Context, override string) (base.APIKeyID, bool, error) {
	if override != "" {
		if err := model.ValidateAPIKey(override); err != nil {
			return "", false, err
		}
		rows, _, err := s.db.APIKeys(ctx, model.Page{Limit: 1}, map[string]any{"read_only": true})
		if err != nil {
			return "", false, err
		}
		var key *model.APIKey
		if len(rows) > 0 {
			key = rows[0]
			if key.Key != override {
				if err := s.db.UpdateAPIKeyFields(ctx, key.ID, map[string]any{"key": override}); err != nil {
					return "", false, err
				}
				s.notifyChanges()
			}
		} else {
			key, err = s.GetByKey(ctx, override)
			switch {
			case errors.Is(err, errors.ErrNotFound):
				now := time.Now().UTC()
				key = &model.APIKey{ID: base.NewAPIKeyID(), Key: override, Name: "MORNING_ADMIN_KEY", Admin: true, ReadOnly: true, Status: model.APIKeyStatusActive, CreatedAt: now, UpdatedAt: now}
				err = s.db.CreateAPIKey(ctx, key)
			case err == nil:
				err = s.db.UpdateAPIKeyFields(ctx, key.ID, map[string]any{
					"admin": true, "read_only": true, "status": model.APIKeyStatusActive,
					"channel_permissions": "[]", "all_channels": false, "all_channels_read_only": false, "channel_access": false, "morning_access": false, "workspace_read": false,
				})
			}
			if err != nil {
				return "", false, err
			}
		}
		if _, err := s.db.InitializeAPIKey(ctx, nil); err != nil {
			return "", false, err
		}
		return key.ID, false, nil
	}
	managed, _, err := s.db.APIKeys(ctx, model.Page{Limit: 500}, map[string]any{"read_only": true})
	if err != nil {
		return "", false, err
	}
	for _, key := range managed {
		if err := s.db.UpdateAPIKeyFields(ctx, key.ID, map[string]any{"read_only": false}); err != nil {
			return "", false, err
		}
		s.notifyChanges()
	}
	raw, err := s.generateKey(ctx)
	if err != nil {
		return "", false, err
	}
	now := time.Now().UTC()
	candidateID := base.NewAPIKeyID()
	id, err := s.db.InitializeAPIKey(ctx, &model.APIKey{ID: candidateID, Key: raw, Name: "default", Admin: true, Status: model.APIKeyStatusActive, CreatedAt: now, UpdatedAt: now})
	if err != nil {
		return "", false, err
	}
	return id, id == candidateID, nil
}

// Changes closes after a committed credential mutation so link grants update immediately.
func (s *Service) Changes() <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.changed
}

// Associations loads linked direct remote devices and registered local channels for the supplied API key IDs.
func (s *Service) Associations(ctx context.Context, keyIDs []base.APIKeyID) (map[base.APIKeyID][]model.APIKeyLinkedDevice, map[base.APIKeyID][]model.APIKeyRegisteredChannel, error) {
	return s.db.APIKeyAssociations(ctx, keyIDs)
}

func (s *Service) notifyChanges() {
	s.mu.Lock()
	defer s.mu.Unlock()
	close(s.changed)
	s.changed = make(chan struct{})
}
