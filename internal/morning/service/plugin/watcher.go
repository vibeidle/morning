package plugin

import (
	"context"
	"encoding/json/jsontext"
	"strings"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/pluginview"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

const (
	defaultWatchInterval     = 500 * time.Millisecond
	defaultWatchDebounce     = 150 * time.Millisecond
	defaultWatchTTL          = 10 * time.Minute
	defaultReconcileInterval = 5 * time.Second
)

type lastGoodUIEntry struct {
	bundle model.PluginBundle
	uiSnap uiPackageSnapshot
	docs   map[string]*pluginview.PreparedDocument
}

type watchedPackage struct {
	lastSig       dirSignature
	hasSig        bool
	lastDigest    string
	lastError     string
	pendingSig    dirSignature
	pendingActive bool
	pendingSince  time.Time
	lastTouched   time.Time
	refs          int
}

func (s *Service) recordLastGoodUI(name string, b model.PluginBundle, snap uiPackageSnapshot, docs map[string]*pluginview.PreparedDocument) {
	if snap.digest == "" {
		return
	}
	copiedDocs := make(map[string]*pluginview.PreparedDocument, len(docs))
	for entryID, doc := range docs {
		if doc == nil {
			continue
		}
		copiedDocs[entryID] = doc
		s.documents.Add(name+"\x00"+entryID+"\x00"+snap.digest, doc)
	}
	s.mu.Lock()
	if s.lastGoodUI == nil {
		s.lastGoodUI = map[string]lastGoodUIEntry{}
	}
	s.lastGoodUI[name] = lastGoodUIEntry{
		bundle: b,
		uiSnap: snap,
		docs:   copiedDocs,
	}
	delete(s.viewErrors, name)
	s.mu.Unlock()
}

func (s *Service) recordLastGoodDoc(name, entryID string, b model.PluginBundle, snap uiPackageSnapshot, doc *pluginview.PreparedDocument) {
	if snap.digest == "" || doc == nil {
		return
	}
	s.mu.Lock()
	if s.lastGoodUI == nil {
		s.lastGoodUI = map[string]lastGoodUIEntry{}
	}
	existing := s.lastGoodUI[name]
	if existing.uiSnap.digest != snap.digest || existing.docs == nil {
		existing = lastGoodUIEntry{
			bundle: b,
			uiSnap: snap,
			docs:   map[string]*pluginview.PreparedDocument{},
		}
	}
	existing.docs[entryID] = doc
	s.lastGoodUI[name] = existing
	delete(s.viewErrors, name)
	s.mu.Unlock()
}

func (s *Service) getLastGoodUI(name string) (lastGoodUIEntry, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	entry, ok := s.lastGoodUI[name]
	return entry, ok
}

func (s *Service) setViewError(name, errMsg string) {
	s.mu.Lock()
	if s.viewErrors == nil {
		s.viewErrors = map[string]string{}
	}
	s.viewErrors[name] = errMsg
	s.mu.Unlock()
}

func (s *Service) clearViewError(name string) {
	s.mu.Lock()
	delete(s.viewErrors, name)
	s.mu.Unlock()
}

func (s *Service) getViewError(name string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.viewErrors[name]
}

func (s *Service) evictLastGoodUI(name string) {
	s.mu.Lock()
	delete(s.lastGoodUI, name)
	delete(s.viewErrors, name)
	delete(s.watched, name)
	s.mu.Unlock()
}

func (s *Service) touchWatchedPackage(name string, sig dirSignature, digest string) {
	now := s.nowTime()
	s.mu.Lock()
	if s.watched == nil {
		s.watched = map[string]*watchedPackage{}
	}
	w := s.watched[name]
	if w == nil {
		w = &watchedPackage{}
		s.watched[name] = w
	}
	if len(sig.entries) > 0 {
		w.lastSig = sig
		w.hasSig = true
	}
	if digest != "" {
		w.lastDigest = digest
	}
	w.lastError = ""
	w.pendingActive = false
	w.lastTouched = now
	s.mu.Unlock()
}

func (s *Service) renewWatch(name string) {
	now := s.nowTime()
	s.mu.Lock()
	if s.watched == nil {
		s.watched = map[string]*watchedPackage{}
	}
	w := s.watched[name]
	if w == nil {
		w = &watchedPackage{}
		s.watched[name] = w
	}
	w.lastTouched = now
	s.mu.Unlock()
}

// WatchPackage increments the active watch reference count for a live local/dev package.
func (s *Service) WatchPackage(name string) {
	now := s.nowTime()
	s.mu.Lock()
	if s.watched == nil {
		s.watched = map[string]*watchedPackage{}
	}
	w := s.watched[name]
	if w == nil {
		w = &watchedPackage{}
		s.watched[name] = w
	}
	w.refs++
	w.lastTouched = now
	s.mu.Unlock()
}

// UnwatchPackage decrements the active watch reference count for a package.
func (s *Service) UnwatchPackage(name string) {
	now := s.nowTime()
	s.mu.Lock()
	if w := s.watched[name]; w != nil {
		if w.refs > 0 {
			w.refs--
		}
		w.lastTouched = now
	}
	s.mu.Unlock()
}

// StartWatcher starts the zero-dependency 500ms statDirectory polling loop for active local/dev packages.
func (s *Service) StartWatcher(ctx context.Context) {
	s.mu.Lock()
	if s.closed || s.stopWatch != nil {
		s.mu.Unlock()
		return
	}
	interval := s.watchInterval
	if interval <= 0 {
		interval = defaultWatchInterval
	}
	reconcileInterval := s.reconcileEvery
	if reconcileInterval <= 0 {
		reconcileInterval = defaultReconcileInterval
	}
	watchCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	done := make(chan struct{})
	s.stopWatch = cancel
	s.watchDone = done
	s.mu.Unlock()

	go func() {
		defer close(done)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		reconcileTicker := time.NewTicker(reconcileInterval)
		defer reconcileTicker.Stop()
		for {
			select {
			case <-watchCtx.Done():
				return
			case <-ticker.C:
				s.pollWatchedOnce(watchCtx)
			case <-reconcileTicker.C:
				_ = s.reconcileDiskPackages(watchCtx, true)
			}
		}
	}()
}

func (s *Service) pollWatchedOnce(ctx context.Context) {
	now := s.nowTime()
	debounce := s.watchDebounce
	if debounce < 0 {
		debounce = 0
	} else if debounce == 0 && s.watchInterval == 0 {
		debounce = defaultWatchDebounce
	}
	ttl := defaultWatchTTL

	s.mu.Lock()
	names := make([]string, 0, len(s.watched))
	for name, w := range s.watched {
		if w.refs <= 0 && !w.lastTouched.IsZero() && now.Sub(w.lastTouched) > ttl {
			delete(s.watched, name)
			continue
		}
		names = append(names, name)
	}
	s.mu.Unlock()

	for _, name := range names {
		if ctx.Err() != nil {
			return
		}
		row, err := s.packageRow(ctx, name)
		if err != nil || !row.Enabled || !row.IsLiveDirectory() {
			continue
		}
		dir := s.packageDirectory(row)
		sig, sigOK := statDirectory(dir, s.statMeta)

		shouldSync := false
		s.mu.Lock()
		w := s.watched[name]
		if w != nil {
			changed := !w.hasSig || !sigOK || !sig.equal(w.lastSig)
			if !changed {
				w.pendingActive = false
			} else if debounce == 0 {
				w.pendingActive = false
				shouldSync = true
			} else if !w.pendingActive || !sig.equal(w.pendingSig) {
				w.pendingSig = sig
				w.pendingActive = true
				w.pendingSince = now
			} else if now.Sub(w.pendingSince) >= debounce {
				w.pendingActive = false
				shouldSync = true
			}
		}
		s.mu.Unlock()

		if shouldSync {
			s.syncWatchedPackage(ctx, name, sig, sigOK)
		}
	}
}

func formatWatchError(err error) string {
	if err == nil {
		return ""
	}
	raw := strings.TrimSpace(err.Error())
	detail := strings.TrimSpace(errors.Describe(err).Detail)
	if raw != "" {
		return raw
	}
	return detail
}

func (s *Service) syncWatchedPackage(ctx context.Context, name string, sig dirSignature, sigOK bool) {
	row, err := s.packageRow(ctx, name)
	if err != nil || !row.Enabled || !row.IsLiveDirectory() {
		return
	}
	dir := s.packageDirectory(row)
	b, readErr := ReadDirectory(dir)
	if readErr != nil {
		s.handleWatchedError(ctx, row, sig, sigOK, readErr)
		return
	}
	if b.Manifest.Name != row.Name {
		s.handleWatchedError(ctx, row, sig, sigOK, errors.ErrConflict.New("Plugin directory identity changed"))
		return
	}
	digest := bundleDigest(b)

	s.mu.Lock()
	w := s.watched[name]
	alreadySynced := w != nil && w.lastDigest == digest && digest == row.Digest && w.lastError == ""
	if alreadySynced && sigOK {
		w.lastSig = sig
		w.hasSig = true
	}
	s.mu.Unlock()
	if alreadySynced {
		return
	}

	var serverHandlers map[string]model.PluginUIServerHandler
	if b.Manifest.HasServer() {
		if res, bErr := bundleBackend(ctx, b); bErr == nil {
			serverHandlers = res.serverHandlers
		}
	}
	if err := s.checkCapabilitiesApproved(row, b, digest, serverHandlers); err != nil {
		if errors.Is(err, ErrApprovalRequired) {
			s.stopServicesOnDigestMismatch(ctx, row.Name)
			s.mu.Lock()
			if w := s.watched[name]; w != nil {
				if sigOK {
					w.lastSig = sig
					w.hasSig = true
				}
				w.lastDigest = digest
				w.lastError = ""
			}
			s.mu.Unlock()
			s.publishChanged(ctx, model.PluginChanged{
				Name:    row.Name,
				Enabled: row.Enabled,
				Digest:  row.Digest,
			}, row.EffectiveVisibility(b.Manifest), s.nowTime())
		}
		return
	}

	if err := s.validatePackage(ctx, b, row.PoolNodeID); err != nil {
		s.handleWatchedError(ctx, row, sig, sigOK, err)
		return
	}
	uiSnap, builtDocs, err := s.validateViewBundle(ctx, b)
	if err != nil {
		s.handleWatchedError(ctx, row, sig, sigOK, err)
		return
	}

	releasePkg, err := s.acquirePackageLock(ctx, name)
	if err != nil {
		return
	}
	defer releasePkg()

	latestRow, err := s.packageRow(ctx, name)
	if err != nil || !latestRow.Enabled || !latestRow.IsLiveDirectory() || latestRow.Epoch != row.Epoch {
		return
	}
	_, liveDigest, err := s.readBundleWithDigest(latestRow)
	if err != nil || liveDigest != digest {
		return
	}
	s.mu.Lock()
	w = s.watched[name]
	alreadySyncedLocked := w != nil && w.lastDigest == digest && digest == latestRow.Digest && w.lastError == ""
	if alreadySyncedLocked && sigOK {
		w.lastSig = sig
		w.hasSig = true
	}
	s.mu.Unlock()
	if alreadySyncedLocked {
		return
	}
	row = latestRow

	var oldBundle model.PluginBundle
	hasOldBundle := false
	s.mu.Lock()
	if cached := s.bundles[name]; cached != nil {
		oldBundle = cached.bundle
		hasOldBundle = true
	}
	s.mu.Unlock()
	cssOnly := false
	if hasOldBundle {
		_, cssOnly = s.isPureUIChange(ctx, oldBundle, b)
	}

	now := sqltype.NormalizeTime(s.nowTime())
	if digest != row.Digest {
		active, reserved, _, bErr := s.builtins()
		if bErr != nil {
			return
		}
		if err := checkBuiltinFunctionConflicts(b.Manifest, active); err != nil {
			s.handleWatchedError(ctx, row, sig, sigOK, err)
			return
		}
		s.mu.Lock()
		stoppedServices, svcDones := s.stopPackageServicesLocked(row.Name, false)
		s.mu.Unlock()
		for _, done := range svcDones {
			select {
			case <-done:
			case <-ctx.Done():
				return
			}
		}
		var botStops []db.BotDisableTxResult
		autoRefresh := s.autoApproveEnabled() && b.Manifest.HasPermission(model.PluginPermExec)
		reloadDB := func(tx *db.LibraryTx) error {
			persisted, pErr := tx.PluginPackage(row.Name)
			if pErr != nil {
				return pErr
			}
			var prevSchema jsontext.Value
			if pm, decErr := persisted.Manifest.Decode[model.PluginManifest](); decErr == nil {
				prevSchema = pm.ConfigSchema
			}
			nextUserCfg, nextSecretKeys, secretsChanged, recErr := reconcileSecretKeys(prevSchema, b.Manifest.ConfigSchema, persisted.UserConfig, persisted.SecretKeysJSON)
			if recErr != nil {
				return recErr
			}
			if err := tx.ReloadPlugin(row, b, digest, reserved); err != nil {
				return err
			}
			if autoRefresh {
				if err := tx.RefreshRunningPluginServicesDigest(row.Name, digest, now); err != nil {
					return err
				}
			}
			if secretsChanged {
				if err := tx.SavePluginSecretState(row.Name, nextUserCfg, nextSecretKeys); err != nil {
					return err
				}
			}
			var sErr error
			botStops, sErr = syncPluginAutomationBundleTx(tx, row.Name, b, now, s.isPackageEffectivelyActive(row, b), false)
			return sErr
		}
		var writeErr error
		if len(b.Manifest.Templates) == 0 {
			writeErr = s.store.LibraryWrite(ctx, func(tx *db.LibraryTx) error {
				if packageRequiresPool(row, b.Manifest) {
					if _, err := installedPool(tx, row, false); err != nil {
						return err
					}
				}
				return reloadDB(tx)
			})
		} else {
			writeErr = s.publishTemplates(ctx, b, row.PoolNodeID, false, func(tx *db.LibraryTx, pool base.LibraryNodeID) error {
				row.PoolNodeID = pool
				return reloadDB(tx)
			})
		}
		if writeErr != nil {
			if len(stoppedServices) > 0 {
				s.restoreManagedServicesAfterRollback(ctx, row.Name, stoppedServices)
			}
			s.handleWatchedError(ctx, row, sig, sigOK, writeErr)
			return
		}
		s.finishBotStopCascade(ctx, botStops)
		row.Digest = digest
		if autoRefresh || len(stoppedServices) > 0 {
			s.resumeManagedServicesForPackage(ctx, row.Name)
		}
	}

	entry := buildCachedBundle(row, dir, b, digest, sig, sigOK, now)
	s.mu.Lock()
	if s.bundles == nil {
		s.bundles = map[string]*cachedBundle{}
	}
	s.bundles[name] = entry
	s.cacheGen++
	if w := s.watched[name]; w != nil {
		if sigOK {
			w.lastSig = sig
			w.hasSig = true
		}
		w.lastDigest = digest
		w.lastError = ""
	}
	s.mu.Unlock()

	if uiSnap.digest != "" {
		s.recordLastGoodUI(name, b, uiSnap, builtDocs)
	}
	s.clearViewError(name)

	s.publishChanged(ctx, model.PluginChanged{
		Name:     row.Name,
		Enabled:  row.Enabled,
		Digest:   digest,
		UIDigest: uiSnap.digest,
		CSSOnly:  cssOnly,
	}, row.EffectiveVisibility(b.Manifest), now)
}

func (s *Service) handleWatchedError(ctx context.Context, row model.PluginPackage, sig dirSignature, sigOK bool, err error) {
	errMsg := formatWatchError(err)
	s.setViewError(row.Name, errMsg)
	shouldPublish := true
	s.mu.Lock()
	if w := s.watched[row.Name]; w != nil {
		if sigOK {
			w.lastSig = sig
			w.hasSig = true
		}
		if w.lastError == errMsg {
			shouldPublish = false
		}
		w.lastError = errMsg
	}
	s.mu.Unlock()
	if !shouldPublish {
		return
	}
	uiDigest := ""
	if lastGood, ok := s.getLastGoodUI(row.Name); ok {
		uiDigest = lastGood.uiSnap.digest
	}
	vis := model.PluginVisibilityAdmin
	if m, decErr := row.Manifest.Decode[model.PluginManifest](); decErr == nil {
		vis = row.EffectiveVisibility(m)
	}
	s.publishChanged(ctx, model.PluginChanged{
		Name:     row.Name,
		Enabled:  row.Enabled,
		Digest:   row.Digest,
		UIDigest: uiDigest,
		Error:    errMsg,
	}, vis, s.nowTime())
}
