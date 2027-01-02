// Package db owns application migrations, parameterized queries, and transactions; network calls stay outside database transactions.
package db

import (
	"cmp"
	"context"
	stderrors "errors"
	"slices"
	"strings"
	"sync"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

// ChannelLabelChangeKind classifies a post-commit channel contact label change event.
type ChannelLabelChangeKind int

const (
	ChannelLabelChangeContact ChannelLabelChangeKind = iota + 1
	ChannelLabelChangeChannel
	ChannelLabelChangeDeleteChannel
)

// ChannelLabelChange notifies label consumers after a channel contact write commits.
type ChannelLabelChange struct {
	Kind      ChannelLabelChangeKind
	ChannelID base.ChannelID
	ContactID string
}

// Store does not own the Handle lifecycle. A deployment uses one write domain; run Migrate before startup.
type Store struct {
	handle          *database.Handle
	libraryWrites   chan struct{}
	pgLibraryWrites chan struct{}
	eventWrites     sync.Mutex
	// webhookCalls serializes retention with call completion within this process.
	webhookCalls sync.Mutex

	dirIndex              *directoryIndex
	labelObsMu            sync.RWMutex
	channelLabelObservers []func(ChannelLabelChange)

	agentSessionLocksMu sync.Mutex
	agentSessionLocks   map[base.AgentSessionID]*agentSessionLockEntry
}

type agentSessionLockEntry struct {
	mu   sync.Mutex
	refs int
}

// LockAgentSession acquires a per-AgentSessionID process mutex shared between continuation admission
// (ContinueRun) and zero-reference Run cleanup (Delete) so an admitted Run can never have its
// agent_session deleted concurrently, and a deleted session is rejected before admission commits.
func (s *Store) LockAgentSession(sid base.AgentSessionID) func() {
	if s == nil || sid == "" {
		return func() {}
	}
	s.agentSessionLocksMu.Lock()
	if s.agentSessionLocks == nil {
		s.agentSessionLocks = make(map[base.AgentSessionID]*agentSessionLockEntry)
	}
	entry, ok := s.agentSessionLocks[sid]
	if !ok {
		entry = &agentSessionLockEntry{}
		s.agentSessionLocks[sid] = entry
	}
	entry.refs++
	s.agentSessionLocksMu.Unlock()

	entry.mu.Lock()
	var once sync.Once
	return func() {
		once.Do(func() {
			entry.mu.Unlock()
			s.agentSessionLocksMu.Lock()
			entry.refs--
			if entry.refs == 0 {
				delete(s.agentSessionLocks, sid)
			}
			s.agentSessionLocksMu.Unlock()
		})
	}
}

// New accepts an already opened database.
func New(handle *database.Handle) *Store {
	s := &Store{
		handle:          handle,
		libraryWrites:   make(chan struct{}, 1),
		pgLibraryWrites: make(chan struct{}, 4),
	}
	s.dirIndex = newDirectoryIndex(s)
	return s
}

type txContextKey struct{}

type txAfterCommitKey struct{}

type postUnlockKey struct{}

type txAfterCommit struct {
	hooks      []func()
	postUnlock []func()
}

func (h *txAfterCommit) reset() {
	if h == nil {
		return
	}
	h.hooks = nil
	h.postUnlock = nil
}

func (h *txAfterCommit) flushInLock() {
	if h == nil {
		return
	}
	for _, fn := range h.hooks {
		fn()
	}
	h.hooks = nil
}

func (h *txAfterCommit) flushPostUnlock(ctx context.Context) {
	if h == nil || len(h.postUnlock) == 0 {
		return
	}
	hooks := h.postUnlock
	h.postUnlock = nil
	if collector, ok := ctx.Value(postUnlockKey{}).(*[]func()); ok && collector != nil {
		*collector = append(*collector, hooks...)
		return
	}
	for _, fn := range hooks {
		fn()
	}
}

// withTx attaches an active morning.db write transaction to ctx so nested store operations join it via savepoint.
func withTx(ctx context.Context, tx *gorm.DB) context.Context {
	return context.WithValue(ctx, txContextKey{}, tx)
}

func withAfterCommit(ctx context.Context, hooks *txAfterCommit) context.Context {
	return context.WithValue(ctx, txAfterCommitKey{}, hooks)
}

// WithPostUnlock attaches a slice that collects post-commit hooks meant to execute after any outer
// service mutex acquired for an atomic approval transaction has been released.
func WithPostUnlock(ctx context.Context, hooks *[]func()) context.Context {
	if hooks == nil {
		return ctx
	}
	return context.WithValue(ctx, postUnlockKey{}, hooks)
}

// WithoutTx returns a derived context stripped of active morning.db transaction and after-commit hooks
// so post-commit callbacks never reference a closed transaction.
func WithoutTx(ctx context.Context) context.Context {
	if ctx == nil {
		return context.Background()
	}
	ctx = context.WithValue(ctx, txContextKey{}, nil)
	ctx = context.WithValue(ctx, txAfterCommitKey{}, nil)
	return ctx
}

// InTx reports whether ctx carries an active morning.db write transaction.
func InTx(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	tx, ok := ctx.Value(txContextKey{}).(*gorm.DB)
	return ok && tx != nil
}

// RunAfterCommit runs fn immediately when no outer atomic transaction is active in ctx, or defers it
// until the outer transaction commits (while any outer atomic service lock is still held).
func RunAfterCommit(ctx context.Context, fn func()) {
	if fn == nil {
		return
	}
	if h, ok := ctx.Value(txAfterCommitKey{}).(*txAfterCommit); ok && h != nil {
		h.hooks = append(h.hooks, fn)
		return
	}
	fn()
}

// RunAfterUnlock runs fn immediately when no outer atomic transaction is active in ctx, or defers it
// until the outer transaction commits AND any outer atomic service lock has been released.
func RunAfterUnlock(ctx context.Context, fn func()) {
	if fn == nil {
		return
	}
	if h, ok := ctx.Value(txAfterCommitKey{}).(*txAfterCommit); ok && h != nil {
		h.postUnlock = append(h.postUnlock, fn)
		return
	}
	fn()
}

func (s *Store) runAfterUnlock(ctx context.Context, fn func()) {
	RunAfterUnlock(ctx, fn)
}

func (s *Store) readDB(ctx context.Context) *gorm.DB {
	if tx, ok := ctx.Value(txContextKey{}).(*gorm.DB); ok && tx != nil {
		return tx.WithContext(ctx)
	}
	return s.handle.Read().WithContext(ctx)
}

func (s *Store) writeDB(ctx context.Context) *gorm.DB {
	if tx, ok := ctx.Value(txContextKey{}).(*gorm.DB); ok && tx != nil {
		return tx.WithContext(ctx)
	}
	return s.handle.Write().WithContext(ctx)
}

func (s *Store) writeTx(ctx context.Context, fn func(tx *gorm.DB) error) error {
	if tx, ok := ctx.Value(txContextKey{}).(*gorm.DB); ok && tx != nil {
		return tx.WithContext(ctx).Transaction(fn)
	}
	return s.handle.Write().WithContext(ctx).Transaction(fn)
}

// OnChannelLabelsChanged registers a post-commit callback for channel contact label updates.
func (s *Store) OnChannelLabelsChanged(fn func(ChannelLabelChange)) {
	if s == nil || fn == nil {
		return
	}
	s.labelObsMu.Lock()
	s.channelLabelObservers = append(s.channelLabelObservers, fn)
	s.labelObsMu.Unlock()
}

func (s *Store) notifyChannelLabelsChanged(ev ChannelLabelChange) {
	if s == nil {
		return
	}
	s.labelObsMu.RLock()
	observers := append([]func(ChannelLabelChange){}, s.channelLabelObservers...)
	s.labelObsMu.RUnlock()
	for _, fn := range observers {
		fn(ev)
	}
}

// InvalidateDirectoryIndex clears all cached in-memory directory shards and global projections.
func (s *Store) InvalidateDirectoryIndex() {
	if s != nil && s.dirIndex != nil {
		s.dirIndex.invalidateAll()
	}
}

// Migrate initializes business tables idempotently; run it during single-instance downtime upgrades, never concurrently.
// Outbox indexes use the default collation; each trigger scope keeps at most one active draft, per Automation or per author outside Automations. Instance aliases and URLs, and Channel aliases within an owner, are unique only when nonempty.
func (s *Store) Migrate(ctx context.Context) error {
	if err := s.preMigrateV7(ctx); err != nil {
		return err
	}
	if s.handle.Write().Dialector.Name() == "postgres" {
		if err := s.handle.Write().WithContext(ctx).Exec(`CREATE TABLE IF NOT EXISTS tool_calls (id text COLLATE "C" PRIMARY KEY)`).Error; err != nil {
			return err
		}
	}
	if err := s.handle.AutoMigrate(ctx, &model.ToolCall{}, &model.RunAssignment{}, &model.ChatRunDelivery{}); err != nil {
		return err
	}
	if err := s.handle.AutoMigrate(ctx, &model.Morning{}, &model.Channel{}, &model.PeerChannelOffer{}, &model.ChannelEnablement{}, &model.ChannelOwnershipClaim{}, &model.ChannelTombstone{}, &model.Contact{}, &model.Group{}, &model.GroupMember{}, &model.ChannelSyncState{}, &model.Outbox{}, &model.OutboxCandidate{}, &model.OutboxTarget{}, &model.APIKey{}, &model.File{}, &model.FileStorage{}, &model.Storage{}, &model.Setting{}, &model.ModelProvider{}, &model.Skill{}, &model.Tool{}, &model.PluginPackage{}, &model.PluginService{}, &model.MCPServer{}, &model.Bot{}, &model.Automation{}, &model.AutomationSessionState{}, &model.PendingAction{}, &model.ApprovalSecret{}, &model.EventLog{}, &model.EventState{}, &model.EventGap{}, &model.EventExecution{}, &model.ChatSession{}, &model.ChatMessage{}, &model.Submessage{}, &model.Webhook{}, &model.WebhookCall{}, &model.WebhookDrop{}, &model.Identity{}, &model.IdentityLabel{}, &model.IdentityLabelSuppression{}, &model.Person{}, &model.PersonAccount{}, &model.PersonLinkExclusion{}, &model.ContentRef{}, &model.EntityRelation{}, &model.KVEntry{}, &model.NotificationState{}, &model.NotificationDelivery{}); err != nil {
		return err
	}
	if err := s.handle.Write().WithContext(ctx).Clauses(clause.OnConflict{DoNothing: true}).Create(&model.EventState{ID: 1}).Error; err != nil {
		return err
	}
	if err := s.initSearch(ctx); err != nil {
		return err
	}
	if err := s.handle.Write().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("key = ?", "summaryLanguage").Delete(&model.Setting{}).Error; err != nil {
			return err
		}
		return (&LibraryTx{tx: tx}).DeleteSearchObjects("kind = ?", "setting")
	}); err != nil {
		return err
	}
	if err := s.initLibrary(ctx); err != nil {
		return err
	}
	if err := s.postMigrateV7(ctx); err != nil {
		return err
	}
	if err := s.handle.AutoMigrate(ctx, &model.PluginPoolBinding{}, &model.PluginTemplateRecord{}); err != nil {
		return err
	}
	if err := s.handle.Write().WithContext(ctx).Exec(
		"UPDATE plugin_packages SET origin = CASE WHEN epoch = 'builtin' THEN 'builtin' WHEN dev_directory <> '' THEN 'dev' ELSE 'installed' END WHERE origin = ''",
	).Error; err != nil {
		return err
	}
	if err := initDirectoryIndexes(ctx, s.handle, true); err != nil {
		return err
	}
	if err := supersedeDuplicateOutboxDrafts(ctx, s.handle.Write()); err != nil {
		return err
	}
	for _, statement := range []string{
		"CREATE UNIQUE INDEX IF NOT EXISTS idx_assignment_request ON run_assignments(subject, request_key) WHERE request_key <> ''",
		"CREATE UNIQUE INDEX IF NOT EXISTS idx_outbox_draft_automation ON outbox(trigger_channel_id, trigger_session_id, automation_id, target_scope_digest) WHERE status = 'draft' AND trigger_message_id <> '' AND trigger_session_id <> '' AND automation_id <> ''",
		"CREATE UNIQUE INDEX IF NOT EXISTS idx_outbox_draft_author ON outbox(trigger_channel_id, trigger_session_id, author_kind, author_id, target_scope_digest) WHERE status = 'draft' AND trigger_message_id <> '' AND trigger_session_id <> '' AND automation_id = ''",
		"CREATE INDEX IF NOT EXISTS idx_outbox_status ON outbox(status, scheduled_at)",
		"CREATE INDEX IF NOT EXISTS idx_outbox_status_created ON outbox(status, created_at)",
		"CREATE INDEX IF NOT EXISTS idx_outbox_root ON outbox(root_id)",
		"CREATE INDEX IF NOT EXISTS idx_outbox_author ON outbox(author_kind, author_id, created_at)",
		"CREATE INDEX IF NOT EXISTS idx_outbox_run_status ON outbox(run_id, status)",
		"CREATE INDEX IF NOT EXISTS idx_outbox_trigger_session ON outbox(trigger_channel_id, trigger_session_id, status)",
		"CREATE INDEX IF NOT EXISTS idx_outbox_target_claim ON outbox_targets(channel_id, status)",
		"CREATE INDEX IF NOT EXISTS idx_outbox_target_status ON outbox_targets(outbox_id, status)",
		"CREATE INDEX IF NOT EXISTS idx_outbox_target_session ON outbox_targets(channel_id, session_id, outbox_id)",
		"CREATE UNIQUE INDEX IF NOT EXISTS idx_pending_actions_active_dedup ON pending_actions(run_id, tool_id, args_digest) WHERE state IN ('pending', 'dispatching', 'uncertain')",
		"CREATE INDEX IF NOT EXISTS idx_pending_actions_state_created ON pending_actions(state, created_at DESC)",
		"CREATE INDEX IF NOT EXISTS idx_pending_actions_bot_state ON pending_actions(bot_id, state)",
		"CREATE INDEX IF NOT EXISTS idx_pending_actions_automation_state ON pending_actions(automation_id, state)",
	} {
		if err := s.handle.Write().WithContext(ctx).Exec(statement).Error; err != nil {
			return err
		}
	}
	for _, statement := range []string{
		"CREATE UNIQUE INDEX IF NOT EXISTS idx_mornings_local ON mornings(local) WHERE local = true",
		"CREATE UNIQUE INDEX IF NOT EXISTS idx_mornings_alias ON mornings(alias) WHERE alias <> ''",
		"CREATE UNIQUE INDEX IF NOT EXISTS idx_mornings_url ON mornings(url) WHERE url <> ''",
		"CREATE UNIQUE INDEX IF NOT EXISTS idx_channels_alias ON channels(morning_id, alias) WHERE alias <> ''",
		"CREATE INDEX IF NOT EXISTS idx_identities_pinned ON identities(pinned_at DESC, identity_uri) WHERE pinned_at IS NOT NULL",
		"CREATE INDEX IF NOT EXISTS idx_content_refs_target ON content_refs(target_uri, at DESC)",
		"CREATE UNIQUE INDEX IF NOT EXISTS ux_entity_relations_edge ON entity_relations(source_uri, target_uri, category, forward_label, reverse_label)",
	} {
		if err := s.handle.Write().WithContext(ctx).Exec(statement).Error; err != nil {
			return err
		}
	}
	if err := s.backfillChatContentRefs(ctx); err != nil {
		return err
	}
	if err := s.rebuildLibraryIdentityRefs(ctx); err != nil {
		return err
	}
	return nil
}

// EnsureChannel allocates a short variable-length ChannelID (starting at 5 chars, growing on collision)
// and reuses an existing local Channel with the same (type, account_id) when no requestedChannelID is supplied.
func (s *Store) EnsureChannel(ctx context.Context, channelType, accountID string) (model.Channel, error) {
	if err := base.ValidateAccount(channelType, accountID); err != nil {
		return model.Channel{}, err
	}
	morning, err := s.EnsureMorning(ctx)
	if err != nil {
		return model.Channel{}, err
	}
	if existing, err := s.ChannelIdentity(ctx, channelType, accountID); err == nil {
		return existing, nil
	} else if !errors.Is(err, errors.ErrNotFound) {
		return model.Channel{}, err
	}

	var created model.Channel
	err = s.handle.Write().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var lockedMorning model.Morning
		if err := tx.Select("id").Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ?", morning.ID).First(&lockedMorning).Error; err != nil {
			return err
		}
		var existing model.Channel
		if err := tx.Where("morning_id = ? AND type = ? AND account_id = ?", morning.ID, channelType, accountID).First(&existing).Error; err == nil {
			created = existing
			return nil
		} else if !errors.Is(lookupError(err), errors.ErrNotFound) {
			return err
		}

		candidateName, err := allocateLocalChannelNameTx(tx, morning.ID, accountID)
		if err != nil {
			return err
		}
		length := base.ChannelIDDefaultLength
		attemptsAtLen := 0
		for {
			if err := ctx.Err(); err != nil {
				return err
			}
			newID := base.NewChannelIDWithLength(length)
			var count int64
			if err := tx.Model(&model.Channel{}).Where("id = ?", newID).Count(&count).Error; err != nil {
				return err
			}
			if count > 0 {
				attemptsAtLen++
				if attemptsAtLen >= 8 && length < base.ChannelIDMaxLength {
					length++
					attemptsAtLen = 0
				}
				continue
			}
			row := model.Channel{ID: newID, MorningID: morning.ID, ChannelType: channelType, AccountID: accountID, Name: candidateName}
			if err := tx.Transaction(func(sp *gorm.DB) error {
				return sp.Create(&row).Error
			}); err != nil {
				if database.Classify(err) == database.Unique {
					attemptsAtLen++
					if attemptsAtLen >= 8 && length < base.ChannelIDMaxLength {
						length++
						attemptsAtLen = 0
					}
					continue
				}
				return err
			}
			created = row
			return nil
		}
	})
	if err != nil {
		return model.Channel{}, err
	}
	s.dirIndex.markChannelDirty(created.ID, true)
	return created, nil
}

// ChannelIdentity finds an existing adapter account without creating or modifying it.
func (s *Store) ChannelIdentity(ctx context.Context, channelType, accountID string) (model.Channel, error) {
	morning, err := s.EnsureMorning(ctx)
	if err != nil {
		return model.Channel{}, err
	}
	row, err := gorm.G[model.Channel](s.handle.Read()).Where("morning_id = ? AND type = ? AND account_id = ?", morning.ID, channelType, accountID).First(ctx)
	return row, lookupError(err)
}

// Channel returns persisted identity data without inferring online status.
func (s *Store) Channel(ctx context.Context, channelID string) (model.Channel, error) {
	if err := base.ChannelID(channelID).Validate(); err != nil {
		return model.Channel{}, err
	}
	var r model.Channel
	if err := s.readDB(ctx).Where("id = ?", channelID).First(&r).Error; err != nil {
		return model.Channel{}, lookupError(err)
	}
	return r, nil
}

// SaveInfo updates complete local Channel metadata, supporting requestedChannelID recovery and ownership claim generation.
// The calling domain authorizes first.
func (s *Store) SaveInfo(ctx context.Context, info model.Channel) (model.Channel, error) {
	if err := info.Validate(); err != nil {
		if errors.Is(err, errors.ErrInvalidArgument) {
			return model.Channel{}, err
		}
		return model.Channel{}, errors.ErrInvalidArgument.New(err.Error())
	}
	if info.RequestedChannelID != "" {
		return s.saveInfoWithRequestedID(ctx, info)
	}
	c, err := s.EnsureChannel(ctx, info.ChannelType, info.AccountID)
	if err != nil {
		return model.Channel{}, err
	}
	updates := map[string]any{"self_id": info.SelfID, "display_name": info.DisplayName, "avatar_url": info.AvatarURL, "payload": info.Payload, "accessor": info.Accessor}
	if !info.IconJSON.IsSQLNull() {
		updates["icon_json"] = info.IconJSON
	}
	if info.Finger != "" {
		updates["finger"] = info.Finger
	}
	if err := s.handle.Write().WithContext(ctx).Model(&model.Channel{}).Where("id = ?", string(c.ID)).Updates(updates).Error; err != nil {
		return model.Channel{}, err
	}
	s.dirIndex.markChannelDirty(c.ID, true)
	return s.Channel(ctx, string(c.ID))
}

func (s *Store) saveInfoWithRequestedID(ctx context.Context, info model.Channel) (model.Channel, error) {
	if err := info.RequestedChannelID.Validate(); err != nil {
		return model.Channel{}, errors.ErrInvalidArgument.New("Invalid requested channel ID.")
	}
	local, err := s.EnsureMorning(ctx)
	if err != nil {
		return model.Channel{}, err
	}
	var savedID base.ChannelID
	var conflictErr error
	now := sqltype.NormalizeTime(info.UpdatedAt)
	if now.IsZero() {
		now = sqltype.NormalizeTime(time.Now().UTC())
	}
	err = s.handle.Write().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var lockedMorning model.Morning
		if err := tx.Select("id").Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ?", local.ID).First(&lockedMorning).Error; err != nil {
			return err
		}
		var existing model.Channel
		findErr := tx.Where("id = ?", info.RequestedChannelID).First(&existing).Error
		if errors.Is(lookupError(findErr), errors.ErrNotFound) {
			reassigned, found, rErr := findReassignedLocalChannelTx(tx, local.ID, info)
			if rErr != nil {
				return rErr
			}
			if !found {
				reassigned, found, rErr = findAssignedLocalConflictChannelTx(tx, info.RequestedChannelID, local.ID, info)
				if rErr != nil {
					return rErr
				}
			}
			if found {
				updates := map[string]any{
					"account_id":   info.AccountID,
					"self_id":      info.SelfID,
					"display_name": info.DisplayName,
					"avatar_url":   info.AvatarURL,
					"payload":      info.Payload,
					"accessor":     info.Accessor,
				}
				if !info.IconJSON.IsSQLNull() {
					updates["icon_json"] = info.IconJSON
				}
				if info.Finger != "" {
					updates["finger"] = info.Finger
				}
				if err := tx.Model(&model.Channel{}).Where("id = ?", reassigned.ID).Updates(updates).Error; err != nil {
					return err
				}
				savedID = reassigned.ID
				return nil
			}
			name, err := allocateLocalChannelNameTx(tx, local.ID, info.AccountID)
			if err != nil {
				return err
			}
			row := model.Channel{
				ID:          info.RequestedChannelID,
				MorningID:   local.ID,
				ChannelType: info.ChannelType,
				AccountID:   info.AccountID,
				SelfID:      info.SelfID,
				Finger:      info.Finger,
				Accessor:    info.Accessor,
				Name:        name,
				DisplayName: info.DisplayName,
				AvatarURL:   info.AvatarURL,
				IconJSON:    info.IconJSON,
				Payload:     info.Payload,
			}
			if err := tx.Create(&row).Error; err != nil {
				if database.Classify(err) == database.Unique {
					return model.ErrChannelIDConflict.Wrap(errors.ErrConflict, "Requested channel ID is already in use.")
				}
				return err
			}
			if err := tx.Where("channel_id = ?", row.ID).Delete(&model.ChannelTombstone{}).Error; err != nil {
				return err
			}
			savedID = row.ID
			return nil
		}
		if findErr != nil {
			return findErr
		}

		if existing.MorningID == local.ID {
			localConflictKind := ""
			localConflictMsg := ""
			if existing.ChannelType != info.ChannelType {
				localConflictKind = model.ClaimKindTypeMismatch
				localConflictMsg = "Requested channel ID belongs to a different channel type."
			} else if existing.SelfID != "" && info.SelfID != "" && existing.SelfID != info.SelfID {
				localConflictKind = model.ClaimKindAccountMismatch
				localConflictMsg = "Requested channel ID belongs to a different local account."
			} else if existing.Finger != "" && info.Finger != "" && existing.Finger != info.Finger && existing.AccountID != info.AccountID && (existing.SelfID == "" || info.SelfID == "") {
				localConflictKind = model.ClaimKindAccountMismatch
				localConflictMsg = "Requested channel ID is already bound to another local endpoint."
			}
			if localConflictKind != "" {
				if assigned, ok, aErr := findAssignedLocalConflictChannelTx(tx, existing.ID, local.ID, info); aErr != nil {
					return aErr
				} else if ok {
					updates := map[string]any{
						"account_id":   info.AccountID,
						"self_id":      info.SelfID,
						"display_name": info.DisplayName,
						"avatar_url":   info.AvatarURL,
						"payload":      info.Payload,
						"accessor":     info.Accessor,
					}
					if !info.IconJSON.IsSQLNull() {
						updates["icon_json"] = info.IconJSON
					}
					if info.Finger != "" {
						updates["finger"] = info.Finger
					}
					if err := tx.Model(&model.Channel{}).Where("id = ?", assigned.ID).Updates(updates).Error; err != nil {
						return err
					}
					savedID = assigned.ID
					return nil
				}
				incoming := model.RemoteChannel{
					Channel: model.Channel{
						ID:          info.RequestedChannelID,
						MorningID:   local.ID,
						ChannelType: info.ChannelType,
						AccountID:   info.AccountID,
						SelfID:      info.SelfID,
						Finger:      info.Finger,
						Name:        cmp.Or(info.DisplayName, info.AccountID),
						DisplayName: info.DisplayName,
						AvatarURL:   info.AvatarURL,
						IconJSON:    info.IconJSON,
						Payload:     info.Payload,
					},
					MorningName: local.Name,
					Online:      true,
				}
				unverifiable := localConflictKind == model.ClaimKindAccountMismatch && (existing.SelfID == "" || info.SelfID == "")
				if _, _, err := upsertOwnershipClaimTx(tx, existing, local.ID, incoming, local.ID, localConflictKind, unverifiable, true, now); err != nil {
					return err
				}
				conflictErr = model.ErrChannelIDConflict.Wrap(errors.ErrConflict, localConflictMsg)
				return nil
			}
			updates := map[string]any{
				"account_id":   info.AccountID,
				"self_id":      info.SelfID,
				"display_name": info.DisplayName,
				"avatar_url":   info.AvatarURL,
				"payload":      info.Payload,
				"accessor":     info.Accessor,
			}
			if !info.IconJSON.IsSQLNull() {
				updates["icon_json"] = info.IconJSON
			}
			if info.Finger != "" {
				updates["finger"] = info.Finger
			}
			if err := tx.Model(&model.Channel{}).Where("id = ?", existing.ID).Updates(updates).Error; err != nil {
				return err
			}
			savedID = existing.ID
			return nil
		}

		if assigned, ok, aErr := findAssignedLocalConflictChannelTx(tx, existing.ID, local.ID, info); aErr != nil {
			return aErr
		} else if ok {
			updates := map[string]any{
				"account_id":   info.AccountID,
				"self_id":      info.SelfID,
				"display_name": info.DisplayName,
				"avatar_url":   info.AvatarURL,
				"payload":      info.Payload,
				"accessor":     info.Accessor,
			}
			if !info.IconJSON.IsSQLNull() {
				updates["icon_json"] = info.IconJSON
			}
			if info.Finger != "" {
				updates["finger"] = info.Finger
			}
			if err := tx.Model(&model.Channel{}).Where("id = ?", assigned.ID).Updates(updates).Error; err != nil {
				return err
			}
			savedID = assigned.ID
			return nil
		}

		kind, unverifiable, linkStatus := classifyOwnershipConflict(existing, info.ChannelType, info.SelfID, false, true)
		incoming := model.RemoteChannel{
			Channel: model.Channel{
				ID:          info.RequestedChannelID,
				MorningID:   local.ID,
				ChannelType: info.ChannelType,
				AccountID:   info.AccountID,
				SelfID:      info.SelfID,
				Finger:      info.Finger,
				Name:        existing.Name,
				DisplayName: info.DisplayName,
				AvatarURL:   info.AvatarURL,
				IconJSON:    info.IconJSON,
				Payload:     info.Payload,
			},
			MorningName: local.Name,
			Online:      true,
		}
		if _, _, err := upsertOwnershipClaimTx(tx, existing, local.ID, incoming, local.ID, kind, unverifiable, false, now); err != nil {
			return err
		}
		if linkStatus == model.LinkChannelStatusPending {
			conflictErr = model.ErrChannelOwnershipClaimPending.Wrap(errors.ErrConflict, "Requested channel ID belongs to another device; confirm takeover in channel claims.")
		} else {
			conflictErr = model.ErrChannelIDConflict.Wrap(errors.ErrConflict, "Requested channel ID conflicts with an existing channel ("+kind+").")
		}
		return nil
	})
	if err != nil {
		return model.Channel{}, err
	}
	if conflictErr != nil {
		return model.Channel{}, conflictErr
	}
	s.dirIndex.markChannelDirty(savedID, true)
	return s.Channel(ctx, string(savedID))
}

// ReassignLocalChannelID allocates a fresh longer short ChannelID for an existing local Channel,
// leaving all historical L2 identities and references on oldID intact.
func (s *Store) ReassignLocalChannelID(ctx context.Context, oldID base.ChannelID) (model.Channel, error) {
	if err := oldID.Validate(); err != nil {
		return model.Channel{}, err
	}
	local, err := s.EnsureMorning(ctx)
	if err != nil {
		return model.Channel{}, err
	}
	var created model.Channel
	now := time.Now().UTC()
	err = s.handle.Write().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var lockedMorning model.Morning
		if err := tx.Select("id").Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ?", local.ID).First(&lockedMorning).Error; err != nil {
			return err
		}
		var existing model.Channel
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ?", oldID).First(&existing).Error; err != nil {
			return lookupError(err)
		}
		if existing.MorningID != local.ID {
			return errors.ErrPermissionDenied.New("Only local Channels can be reassigned a new ID here.")
		}

		oldSuffixLen := len(strings.TrimPrefix(string(oldID), "ch_"))
		length := min(max(oldSuffixLen+1, base.ChannelIDDefaultLength+1), base.ChannelIDMaxLength)
		newID, err := allocateUnusedLocalChannelIDTx(ctx, tx, length)
		if err != nil {
			return err
		}

		var identCount int64
		if err := tx.Model(&model.Identity{}).Where("channel_id = ?", oldID).Count(&identCount).Error; err != nil {
			return err
		}
		if err := purgeChannelL1Tx(tx, oldID); err != nil {
			return err
		}
		if identCount > 0 {
			if err := upsertChannelTombstoneTx(tx, existing, local.Name, model.ArchiveReasonChannelRemoved, now); err != nil {
				return err
			}
		}
		if err := deleteSkillsByPrefixTx(tx, model.SkillSourceChannel, "channel."+string(oldID)+"."); err != nil {
			return err
		}
		if err := tx.Where("channel_id = ?", oldID).Delete(&model.ChannelEnablement{}).Error; err != nil {
			return err
		}
		if err := tx.Where("id = ?", oldID).Delete(&model.Channel{}).Error; err != nil {
			return err
		}

		row := model.Channel{
			ID:                   newID,
			MorningID:            local.ID,
			ReassignedFromIDs:    appendReassignedFromIDs(existing.ReassignedFromIDs, oldID),
			ChannelType:          existing.ChannelType,
			AccountID:            existing.AccountID,
			SelfID:               existing.SelfID,
			Finger:               existing.Finger,
			Accessor:             existing.Accessor,
			Name:                 existing.Name,
			Alias:                existing.Alias,
			DisplayName:          existing.DisplayName,
			AvatarURL:            existing.AvatarURL,
			IconJSON:             existing.IconJSON,
			Comment:              existing.Comment,
			Payload:              existing.Payload,
			MessageBackupEnabled: false,
		}
		if err := tx.Create(&row).Error; err != nil {
			return err
		}
		created = row
		return nil
	})
	if err != nil {
		return model.Channel{}, err
	}
	s.dirIndex.markChannelDirty(oldID, true)
	s.dirIndex.markChannelDirty(created.ID, true)
	return created, nil
}

func allocateUnusedLocalChannelIDTx(ctx context.Context, tx *gorm.DB, startLen int) (base.ChannelID, error) {
	length := min(max(startLen, base.ChannelIDDefaultLength), base.ChannelIDMaxLength)
	attemptsAtLen := 0
	for {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		cand := base.NewChannelIDWithLength(length)
		var chCount, tombCount int64
		if err := tx.Model(&model.Channel{}).Where("id = ?", cand).Count(&chCount).Error; err != nil {
			return "", err
		}
		if err := tx.Model(&model.ChannelTombstone{}).Where("channel_id = ?", cand).Count(&tombCount).Error; err != nil {
			return "", err
		}
		if chCount == 0 && tombCount == 0 {
			return cand, nil
		}
		attemptsAtLen++
		if attemptsAtLen >= 8 && length < base.ChannelIDMaxLength {
			length++
			attemptsAtLen = 0
		}
	}
}

func appendReassignedFromIDs(existing sqltype.StringList, added base.ChannelID) sqltype.StringList {
	out := make(sqltype.StringList, 0, len(existing)+1)
	for _, v := range existing {
		if v != "" && !slices.Contains(out, v) {
			out = append(out, v)
		}
	}
	if added != "" && !slices.Contains(out, string(added)) {
		out = append(out, string(added))
	}
	return out
}

func endpointMatchesTarget(infoFinger, infoAccountID, infoSelfID, targetFinger, targetAccountID, targetSelfID string) bool {
	if infoSelfID != "" && targetSelfID != "" && infoSelfID != targetSelfID {
		return false
	}
	if infoFinger != "" && targetFinger != "" {
		return infoFinger == targetFinger
	}
	return infoAccountID != "" && targetAccountID == infoAccountID
}

func findReassignedLocalChannelTx(tx *gorm.DB, localID base.MorningID, info model.Channel) (model.Channel, bool, error) {
	if info.RequestedChannelID == "" {
		return model.Channel{}, false, nil
	}
	var rows []model.Channel
	if err := tx.Where("morning_id = ? AND type = ?", localID, info.ChannelType).
		Order("created_at DESC, id ASC").
		Find(&rows).Error; err != nil {
		return model.Channel{}, false, err
	}
	reqStr := string(info.RequestedChannelID)
	for _, r := range rows {
		if slices.Contains(r.ReassignedFromIDs, reqStr) && endpointMatchesTarget(info.Finger, info.AccountID, info.SelfID, r.Finger, r.AccountID, r.SelfID) {
			return r, true, nil
		}
	}
	return model.Channel{}, false, nil
}

func findAssignedLocalConflictChannelTx(tx *gorm.DB, conflictID base.ChannelID, localID base.MorningID, info model.Channel) (model.Channel, bool, error) {
	if reassigned, ok, err := findReassignedLocalChannelTx(tx, localID, info); err != nil || ok {
		return reassigned, ok, err
	}
	var claims []model.ChannelOwnershipClaim
	if err := tx.Where("channel_id = ? AND incoming_morning_id = ? AND resolution = ? AND assigned_channel_id <> ''",
		conflictID, localID, model.ClaimActionAssignNewID).
		Order("resolved_at DESC, id DESC").
		Find(&claims).Error; err != nil {
		return model.Channel{}, false, err
	}
	for _, cl := range claims {
		if cl.IncomingChannelType != info.ChannelType {
			continue
		}
		if !endpointMatchesTarget(info.Finger, info.AccountID, info.SelfID, cl.IncomingFinger, cl.IncomingAccountID, cl.IncomingSelfID) {
			continue
		}
		var ch model.Channel
		if err := tx.Where("id = ? AND morning_id = ?", cl.AssignedChannelID, localID).First(&ch).Error; err == nil {
			if endpointMatchesTarget(info.Finger, info.AccountID, info.SelfID, ch.Finger, ch.AccountID, ch.SelfID) {
				return ch, true, nil
			}
		}
	}
	return model.Channel{}, false, nil
}

// Channels provides stable pagination by server ID. The calling domain filters authorization; results must not be broadcast directly.
func (s *Store) Channels(ctx context.Context, page model.Page, channelIDs []string) ([]model.Channel, error) {
	limit, err := page.PageSize()
	if err != nil {
		return nil, err
	}
	query := s.handle.Read().WithContext(ctx)

	if channelIDs != nil {
		query = query.Where("id IN ?", channelIDs)
	}
	rows, err := database.ReadKeyPage[model.Channel](query, "id", page.After, page.Before, limit)
	if err != nil {
		return nil, err
	}
	return rows, nil
}

// AllChannels returns every persisted Channel in ascending ID order for server-side authorization filtering.
func (s *Store) AllChannels(ctx context.Context) ([]model.Channel, error) {
	var rows []model.Channel
	err := s.handle.Read().WithContext(ctx).Order("id ASC").Find(&rows).Error
	return rows, err
}

// lookupError converts ORM record-not-found errors to public errors while preserving other database errors.
func lookupError(err error) error {
	if stderrors.Is(err, gorm.ErrRecordNotFound) {
		return errors.ErrNotFound
	}
	return err
}

// SetMessageBackup updates only the server-owned Channel backup switch.
func (s *Store) SetMessageBackup(ctx context.Context, id base.ChannelID, enabled bool) error {
	return s.handle.Write().WithContext(ctx).Model(&model.Channel{}).Where("id = ?", id).Update("message_backup_enabled", enabled).Error
}

// BackupChannels returns Channels requiring independent SQLite backups to start.
func (s *Store) BackupChannels(ctx context.Context) ([]model.Channel, error) {
	var rows []model.Channel
	err := s.handle.Read().WithContext(ctx).Where("message_backup_enabled = ?", true).Find(&rows).Error
	return rows, err
}

// UpdateChannelNames persists only supplied owner fields; source writers cannot use this path.
func (s *Store) UpdateChannelNames(ctx context.Context, id base.ChannelID, changes model.ChannelChanges) (model.Channel, error) {
	updates := map[string]any{}
	if changes.Name != nil {
		updates["name"] = *changes.Name
	}
	if changes.Alias != nil {
		updates["alias"] = *changes.Alias
	}
	if changes.Comment != nil {
		updates["comment"] = *changes.Comment
	}
	if len(updates) != 0 {
		err := s.handle.Write().WithContext(ctx).Model(&model.Channel{}).Where("id = ?", id).Updates(updates).Error
		if database.Classify(err) == database.Unique {
			return model.Channel{}, errors.ErrConflict.New("Channel name or alias is already in use.")
		}
		if err != nil {
			return model.Channel{}, err
		}
		s.dirIndex.markChannelDirty(id, true)
	}
	return s.Channel(ctx, string(id))
}

// SetChannelUIManifest replaces the stored ui.manifest declaration; nil stores SQL NULL. A missing Channel returns ErrNotFound.
func (s *Store) SetChannelUIManifest(ctx context.Context, id base.ChannelID, manifest *model.ChannelUIManifest) error {
	value := sqltype.JSON{}
	if manifest != nil {
		var err error
		if value, err = sqltype.EncodeJSON(manifest); err != nil {
			return err
		}
	}
	result := s.handle.Write().WithContext(ctx).Model(&model.Channel{}).Where("id = ?", string(id)).Update("ui_manifest", value)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 0 {
		return errors.ErrNotFound
	}
	return nil
}

// SetChannelToolsSnapshot replaces the stored normalized tool declarations; empty/nil stores SQL NULL. A missing Channel returns ErrNotFound.
func (s *Store) SetChannelToolsSnapshot(ctx context.Context, id base.ChannelID, items []model.ChannelToolSnapshot) error {
	value := sqltype.JSON{}
	if len(items) > 0 {
		var err error
		if value, err = sqltype.EncodeJSON(items); err != nil {
			return err
		}
	}
	result := s.handle.Write().WithContext(ctx).Model(&model.Channel{}).Where("id = ?", string(id)).Update("tools_snapshot", value)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 0 {
		return errors.ErrNotFound
	}
	return nil
}

// SetChannelSkillsSnapshot replaces the stored synced skill:// declarations; empty/nil stores []. A missing Channel returns ErrNotFound.
func (s *Store) SetChannelSkillsSnapshot(ctx context.Context, id base.ChannelID, items []model.ChannelSkillSnapshot) error {
	if items == nil {
		items = []model.ChannelSkillSnapshot{}
	}
	value, err := sqltype.EncodeJSON(items)
	if err != nil {
		return err
	}
	result := s.handle.Write().WithContext(ctx).Model(&model.Channel{}).Where("id = ?", string(id)).Update("skills_snapshot", value)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 0 {
		return errors.ErrNotFound
	}
	return nil
}
