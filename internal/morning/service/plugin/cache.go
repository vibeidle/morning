package plugin

import (
	"context"
	"encoding/json/jsontext"
	stderrors "errors"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/plugin/scan"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

const racyCleanWindow = 2 * time.Second

var errStatDirty = stderrors.New("directory stat requires full read")

type statEntry struct {
	relPath  string
	size     int64
	mtimeNs  int64
	ctimeNs  int64
	inode    uint64
	mode     fs.FileMode
	hasCtime bool
}

type dirSignature struct {
	entries []statEntry
}

func (a dirSignature) equal(b dirSignature) bool {
	if len(a.entries) != len(b.entries) {
		return false
	}
	for i := range a.entries {
		if a.entries[i] != b.entries[i] {
			return false
		}
	}
	return true
}

func (d dirSignature) isRacy(builtAt time.Time) bool {
	cutoff := builtAt.Add(-racyCleanWindow).UnixNano()
	for _, entry := range d.entries {
		if !entry.hasCtime {
			return true
		}
		if entry.mtimeNs >= cutoff || entry.ctimeNs >= cutoff {
			return true
		}
	}
	return false
}

// statDirectory walks a plugin directory in lexical order using metadata calls only (zero file reads).
// Any symlink, non-regular file, or walk error returns ok=false so the caller falls back to ReadDirectory.
func statDirectory(directory string, statMeta func(os.FileInfo) (int64, uint64, bool)) (dirSignature, bool) {
	if statMeta == nil {
		statMeta = FileStatMeta
	}
	root, err := os.OpenRoot(directory)
	if err != nil {
		return dirSignature{}, false
	}
	defer root.Close()
	var sig dirSignature
	err = fs.WalkDir(root.FS(), ".", func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return errStatDirty
		}
		if p == "." {
			return nil
		}
		if scan.IsIgnoredPackagePath(p) {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if d.Type()&fs.ModeSymlink != 0 {
			return errStatDirty
		}
		if d.IsDir() {
			return nil
		}
		if !d.Type().IsRegular() {
			return errStatDirty
		}
		info, err := d.Info()
		if err != nil {
			return errStatDirty
		}
		if info.Mode()&fs.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return errStatDirty
		}
		ctimeNs, inode, hasCtime := statMeta(info)
		sig.entries = append(sig.entries, statEntry{
			relPath:  p,
			size:     info.Size(),
			mtimeNs:  info.ModTime().UnixNano(),
			ctimeNs:  ctimeNs,
			inode:    inode,
			mode:     info.Mode(),
			hasCtime: hasCtime,
		})
		return nil
	})
	if err != nil {
		return dirSignature{}, false
	}
	return sig, true
}

type bundleCacheKey struct {
	name   string
	epoch  string
	digest string
}

// cachedBundle holds an immutable verified plugin bundle together with precomputed digests, server handlers, and stat freshness metadata.
type cachedBundle struct {
	key               bundleCacheKey
	directory         string
	isDev             bool
	bundle            model.PluginBundle
	digest            string
	hasUI             bool
	uiSnap            uiPackageSnapshot
	uiSnapErr         error
	serverHandlers    map[string]model.PluginUIServerHandler
	serverHandlersErr error
	sig               dirSignature
	builtAt           time.Time
	racy              bool
}

func (c *cachedBundle) uiSnapshot() (uiPackageSnapshot, error) {
	if !c.hasUI {
		return uiPackageSnapshot{}, errors.ErrNotFound.New("Package has no UI views")
	}
	return c.uiSnap, c.uiSnapErr
}

func buildCachedBundle(row model.PluginPackage, directory string, b model.PluginBundle, digest string, sig dirSignature, sigOK bool, builtAt time.Time) *cachedBundle {
	entry := &cachedBundle{
		key:       bundleCacheKey{name: row.Name, epoch: row.Epoch, digest: row.Digest},
		directory: directory,
		isDev:     row.IsLiveDirectory(),
		bundle:    b,
		digest:    digest,
		sig:       sig,
		builtAt:   builtAt,
		racy:      !sigOK || sig.isRacy(builtAt),
	}
	var backendDeps map[string]bool
	if b.Manifest.HasServer() || (b.Manifest.UI.HasViews() && bundleHasBackendScripts(b.Manifest)) {
		res, err := bundleBackend(context.Background(), b)
		if err != nil {
			if b.Manifest.HasServer() {
				entry.serverHandlersErr = err
			}
		} else {
			backendDeps = res.deps
			if b.Manifest.HasServer() {
				entry.serverHandlers = res.serverHandlers
			}
		}
	}
	if b.Manifest.UI.HasViews() {
		entry.hasUI = true
		entry.uiSnap, entry.uiSnapErr = uiSnapshotWithBackendDeps(b, backendDeps)
	}
	return entry
}

func (s *Service) nowTime() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

func (s *Service) packageDirectory(row model.PluginPackage) string {
	if row.DevDirectory != "" {
		return row.DevDirectory
	}
	return filepath.Join(s.directory, row.Name)
}

func (s *Service) peekBundleCache(name string) (*cachedBundle, uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.bundles[name], s.cacheGen
}

func (s *Service) storeBundleCache(name string, entry *cachedBundle, gen uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.updating[name] != nil || s.cacheGen != gen {
		return
	}
	if s.bundles == nil {
		s.bundles = map[string]*cachedBundle{}
	}
	s.bundles[name] = entry
}

func (s *Service) evictBundleLocked(name string) {
	delete(s.bundles, name)
	s.cacheGen++
}

func (s *Service) evictBundle(name string) {
	s.mu.Lock()
	s.evictBundleLocked(name)
	s.mu.Unlock()
}

func (s *Service) isUpdatingOrClosed(name string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closed || s.updating[name] != nil
}

func (s *Service) cachedMatches(entry *cachedBundle, row model.PluginPackage, directory string) bool {
	if entry == nil || entry.racy {
		return false
	}
	if entry.key.name != row.Name || entry.key.epoch != row.Epoch || entry.key.digest != row.Digest {
		return false
	}
	if entry.directory != directory || entry.isDev != row.IsLiveDirectory() {
		return false
	}
	liveSig, ok := statDirectory(directory, s.statMeta)
	return ok && entry.sig.equal(liveSig)
}

func (s *Service) acquireBundle(row model.PluginPackage, hint *cachedBundle, gen uint64) (*cachedBundle, bool, error) {
	if row.Builtin {
		builtins, _, _, err := s.builtins()
		if err != nil {
			return nil, false, err
		}
		embedded, ok := builtins[row.Name]
		if !ok {
			return nil, false, errors.ErrNotFound.New("Built-in plugin not found: " + row.Name)
		}
		return embedded.cached, true, nil
	}
	directory := s.packageDirectory(row)
	if s.cachedMatches(hint, row, directory) {
		return hint, true, nil
	}
	builtAt := s.nowTime()
	sig, sigOK := statDirectory(directory, s.statMeta)
	b, digest, err := s.readBundleWithDigest(row)
	if err != nil {
		if errors.Is(err, errBundleDigestMismatch) {
			s.stopServicesOnDigestMismatch(context.Background(), row.Name)
		}
		return nil, false, err
	}
	entry := buildCachedBundle(row, directory, b, digest, sig, sigOK, builtAt)
	if !row.IsLiveDirectory() || digest == row.Digest {
		if err := s.checkCapabilitiesApproved(row, b, digest, entry.serverHandlers); err != nil {
			if errors.Is(err, ErrApprovalRequired) {
				s.stopServicesOnDigestMismatch(context.Background(), row.Name)
			}
			return nil, false, err
		}
		s.storeBundleCache(row.Name, entry, gen)
	}
	return entry, false, nil
}

type devReloadResult struct {
	row   model.PluginPackage
	entry *cachedBundle
}

func (s *Service) reloadDevPackage(ctx context.Context, row model.PluginPackage) (model.PluginPackage, *cachedBundle, error) {
	if cause := context.Cause(ctx); cause != nil {
		return row, nil, cause
	}
	val, err, _ := s.devReloadFlights.Do(row.Name, func() (any, error) {
		reloadCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), UpdateWait)
		defer cancel()
		if s.isUpdatingOrClosed(row.Name) {
			return nil, errUpdated
		}
		latestRow, err := s.packageRow(reloadCtx, row.Name)
		if err != nil {
			return nil, err
		}
		if !latestRow.Enabled || !latestRow.IsLiveDirectory() {
			return nil, errors.ErrUnavailable.New("Plugin is disabled")
		}
		if latestRow.Epoch != row.Epoch {
			return nil, errors.ErrUnavailable.New("Accepted plugin lifecycle is no longer active")
		}
		_, gen := s.peekBundleCache(latestRow.Name)
		builtAt := s.nowTime()
		directory := s.packageDirectory(latestRow)
		sig, sigOK := statDirectory(directory, s.statMeta)
		b, digest, err := s.readBundleWithDigest(latestRow)
		if err != nil {
			return nil, err
		}
		var serverHandlers map[string]model.PluginUIServerHandler
		if b.Manifest.HasServer() {
			if res, bErr := bundleBackend(reloadCtx, b); bErr == nil {
				serverHandlers = res.serverHandlers
			}
		}
		if err := s.checkCapabilitiesApproved(latestRow, b, digest, serverHandlers); err != nil {
			if errors.Is(err, ErrApprovalRequired) {
				s.stopServicesOnDigestMismatch(reloadCtx, latestRow.Name)
			}
			return nil, err
		}
		if digest != latestRow.Digest {
			if err := s.validatePackage(reloadCtx, b, latestRow.PoolNodeID); err != nil {
				s.setViewError(latestRow.Name, formatWatchError(err))
				return nil, err
			}
			uiSnap, builtDocs, err := s.validateViewBundle(reloadCtx, b)
			if err != nil {
				s.setViewError(latestRow.Name, formatWatchError(err))
				return nil, err
			}
			active, reserved, _, err := s.builtins()
			if err != nil {
				return nil, err
			}
			if err := checkBuiltinFunctionConflicts(b.Manifest, active); err != nil {
				s.setViewError(latestRow.Name, formatWatchError(err))
				return nil, err
			}
			releasePkg, err := s.acquirePackageLock(reloadCtx, latestRow.Name)
			if err != nil {
				return nil, err
			}
			defer releasePkg()
			if s.isUpdatingOrClosed(latestRow.Name) {
				return nil, errUpdated
			}
			_, liveDigest, err := s.readBundleWithDigest(latestRow)
			if err != nil {
				return nil, err
			}
			if liveDigest != digest {
				return nil, errors.ErrConflict.New("Plugin changed on disk during dev reload; resolve it again")
			}
			s.mu.Lock()
			stoppedServices, svcDones := s.stopPackageServicesLocked(latestRow.Name, false)
			s.mu.Unlock()
			for _, done := range svcDones {
				select {
				case <-done:
				case <-reloadCtx.Done():
					return nil, reloadCtx.Err()
				}
			}
			var appliedUserCfg sqltype.JSON
			var appliedSecretKeys sqltype.JSON
			var appliedSecretsChanged bool
			var botStops []db.BotDisableTxResult
			autoRefresh := s.autoApproveEnabled() && b.Manifest.HasPermission(model.PluginPermExec)
			reloadAndReconcile := func(tx *db.LibraryTx) error {
				persisted, err := tx.PluginPackage(latestRow.Name)
				if err != nil {
					return err
				}
				var prevSchema jsontext.Value
				if prevManifest, decErr := persisted.Manifest.Decode[model.PluginManifest](); decErr == nil {
					prevSchema = prevManifest.ConfigSchema
				}
				nextUserCfg, nextSecretKeys, secretsChanged, err := reconcileSecretKeys(prevSchema, b.Manifest.ConfigSchema, persisted.UserConfig, persisted.SecretKeysJSON)
				if err != nil {
					return err
				}
				if err := tx.ReloadPlugin(latestRow, b, digest, reserved); err != nil {
					return err
				}
				if autoRefresh {
					if err := tx.RefreshRunningPluginServicesDigest(latestRow.Name, digest, builtAt); err != nil {
						return err
					}
				}
				if secretsChanged {
					if err := tx.SavePluginSecretState(latestRow.Name, nextUserCfg, nextSecretKeys); err != nil {
						return err
					}
					appliedUserCfg = nextUserCfg
					appliedSecretKeys = nextSecretKeys
					appliedSecretsChanged = true
				}
				botStops, err = syncPluginAutomationBundleTx(tx, latestRow.Name, b, builtAt, s.isPackageEffectivelyActive(latestRow, b), false)
				return err
			}
			if len(b.Manifest.Templates) == 0 {
				err = s.store.LibraryWrite(reloadCtx, func(tx *db.LibraryTx) error {
					if packageRequiresPool(latestRow, b.Manifest) {
						if _, err := installedPool(tx, latestRow, false); err != nil {
							return err
						}
					}
					return reloadAndReconcile(tx)
				})
			} else {
				err = s.publishTemplates(reloadCtx, b, latestRow.PoolNodeID, false, func(tx *db.LibraryTx, pool base.LibraryNodeID) error {
					latestRow.PoolNodeID = pool
					return reloadAndReconcile(tx)
				})
			}
			if err != nil {
				if len(stoppedServices) > 0 {
					s.restoreManagedServicesAfterRollback(reloadCtx, latestRow.Name, stoppedServices)
				}
				return nil, err
			}
			s.finishBotStopCascade(reloadCtx, botStops)
			latestRow.Digest = digest
			if appliedSecretsChanged {
				latestRow.UserConfig = appliedUserCfg
				latestRow.SecretKeysJSON = appliedSecretKeys
			}
			if uiSnap.digest != "" {
				s.recordLastGoodUI(latestRow.Name, b, uiSnap, builtDocs)
			}
			s.clearViewError(latestRow.Name)
			if autoRefresh || len(stoppedServices) > 0 {
				s.resumeManagedServicesForPackage(reloadCtx, latestRow.Name)
			}
		}
		entry := buildCachedBundle(latestRow, directory, b, digest, sig, sigOK, builtAt)
		s.storeBundleCache(latestRow.Name, entry, gen)
		return devReloadResult{row: latestRow, entry: entry}, nil
	})
	if err != nil {
		return row, nil, err
	}
	if cause := context.Cause(ctx); cause != nil {
		return row, nil, cause
	}
	got := val.(devReloadResult)
	return got.row, got.entry, nil
}
