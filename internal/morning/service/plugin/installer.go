package plugin

import (
	"cmp"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	stderrors "errors"
	"os"
	"path/filepath"
	"strings"
	"time"
	"uuid"

	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
	morningtool "github.com/vibeidle/morning/internal/morning/tool"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/id"
)

// UninstallOptions controls optional workspace data and local directory cleanup during uninstall.
type UninstallOptions = model.PluginUninstallOptions

// ValidatePackage checks function bundles and table declarations.
func (s *Service) ValidatePackage(ctx context.Context, b model.PluginBundle) error {
	row, err := s.store.PluginPackage(ctx, b.Manifest.Name)
	if err != nil && !errors.Is(err, errors.ErrNotFound) {
		return err
	}
	return s.validatePackage(ctx, b, row.PoolNodeID)
}

func (s *Service) validatePackage(ctx context.Context, b model.PluginBundle, pool base.WorkspaceNodeID) error {
	if err := Validate(b); err != nil {
		return err
	}
	if err := validateBoardFiles(b); err != nil {
		return err
	}
	active, reserved, _, err := s.builtins()
	if err != nil {
		return err
	}
	if err := checkBuiltinFunctionConflicts(b.Manifest, active); err != nil {
		return err
	}
	if err := s.store.WorkspaceRead(ctx, func(tx *db.WorkspaceTx) error { return tx.CheckPluginNames(b.Manifest, reserved) }); err != nil {
		return err
	}
	if _, err := bundleFunctions(ctx, b); err != nil {
		return err
	}
	if len(b.Manifest.Templates) == 0 {
		return nil
	}
	validated := stderrors.New("validated templates")
	err = s.publishTemplates(ctx, b, pool, true, func(*db.WorkspaceTx, base.WorkspaceNodeID) error { return validated })
	if stderrors.Is(err, validated) {
		return nil
	}
	return err
}

// Install stages complete files, joins canceled calls, and publishes metadata with templates.
func (s *Service) Install(ctx context.Context, b model.PluginBundle, devDirectory string) (model.PluginManifest, error) {
	ctx, err := s.manager(ctx)
	if err != nil {
		return model.PluginManifest{}, err
	}
	if devDirectory != "" {
		devDirectory, err = filepath.Abs(devDirectory)
		if err != nil {
			return model.PluginManifest{}, err
		}
		b, err = ReadDirectory(devDirectory)
		if err != nil {
			return model.PluginManifest{}, err
		}
	}
	return s.install(ctx, b, devDirectory, model.PluginSource{}, nil)
}

type installOptions struct {
	overwrite                 bool
	forceEnableOnHostApproval bool
}

// install keeps the staged old directory for recovery if publication or rollback fails.
func (s *Service) install(ctx context.Context, b model.PluginBundle, devDirectory string, source model.PluginSource, expected *model.PluginPackage) (model.PluginManifest, error) {
	return s.installWithOptions(ctx, b, devDirectory, source, expected, installOptions{})
}

func (s *Service) installWithOptions(ctx context.Context, b model.PluginBundle, devDirectory string, source model.PluginSource, expected *model.PluginPackage, opts installOptions) (model.PluginManifest, error) {
	if err := checkHookReplacement(ctx, b.Manifest.Name); err != nil {
		return model.PluginManifest{}, err
	}
	if err := s.reservedPackage(b.Manifest.Name); err != nil {
		return model.PluginManifest{}, err
	}
	if err := s.ValidatePackage(ctx, b); err != nil {
		return model.PluginManifest{}, err
	}
	metadata, err := sqltype.EncodeJSON(b.Manifest)
	if err != nil {
		return model.PluginManifest{}, err
	}
	var published *model.PluginChanged
	var publishedVis string
	var publishedAt time.Time
	defer func() {
		if published != nil {
			s.publishChanged(ctx, *published, publishedVis, publishedAt)
		}
	}()
	s.transitions.Lock()
	defer s.transitions.Unlock()
	if err := s.recoverPackages(ctx); err != nil {
		return model.PluginManifest{}, err
	}
	now := sqltype.NormalizeTime(time.Now())
	if source.Spec != "" {
		source.InstalledAt = now
	}
	targetOrigin := model.PluginOriginInstalled
	if devDirectory != "" {
		targetOrigin = model.PluginOriginDev
	}
	digest := bundleDigest(b)
	scanRes := scanBundle(b)
	var serverHandlers map[string]model.PluginUIServerHandler
	if b.Manifest.HasServer() {
		if res, bErr := bundleBackend(ctx, b); bErr == nil {
			serverHandlers = res.serverHandlers
		}
	}
	newCaps := ExtractCapabilities(b, digest, scanRes, serverHandlers)
	newCapsJSON, err := json.Marshal(newCaps, json.Deterministic(true))
	if err != nil {
		return model.PluginManifest{}, err
	}
	hostApproval, hasHostApproval := morningtool.HostPluginApprovalFrom(ctx)
	hostApprover := ""
	if hasHostApproval {
		if !hostApproval.Matches(b.Manifest.Name, digest, newCapsJSON) {
			return model.PluginManifest{}, ErrApprovalRequired
		}
		hostApprover = hostApproval.Approver
	}
	autoOK := s.autoApproveEnabled()

	row := model.PluginPackage{Name: b.Manifest.Name, Epoch: uuid.NewV7().String(), Enabled: true, Origin: targetOrigin, Manifest: metadata, Digest: digest, DevDirectory: devDirectory, Source: source, CreatedAt: now, UpdatedAt: now}
	old, err := s.store.PluginPackage(ctx, row.Name)
	hasOld := err == nil
	if expected != nil && (errors.Is(err, errors.ErrNotFound) || err == nil && !sameInstallation(old, *expected)) {
		return model.PluginManifest{}, errSourceChanged
	}
	if hasOld {
		if old.EffectiveOrigin() != targetOrigin {
			if old.EffectiveOrigin() == model.PluginOriginLocal {
				return model.PluginManifest{}, localConflictError(row.Name)
			}
			return model.PluginManifest{}, errors.ErrConflict.Newf("Cannot change plugin %q origin from %q to %q", row.Name, old.EffectiveOrigin(), targetOrigin)
		}
		if expected == nil && old.EffectiveOrigin() == model.PluginOriginInstalled && targetOrigin == model.PluginOriginInstalled && !sameCanonicalSource(old.Source.Spec, source.Spec) {
			return model.PluginManifest{}, errCrossSourceConflict
		}
		if targetOrigin != model.PluginOriginDev {
			targetDir := filepath.Join(s.directory, row.Name)
			allRows, listErr := s.packages(ctx)
			if listErr != nil {
				return model.PluginManifest{}, listErr
			}
			if isProtectedByDevDir(targetDir, collectActiveDevDirs(allRows)) {
				return model.PluginManifest{}, errors.ErrConflict.Newf("Directory %q is in use by an active dev plugin and cannot be overwritten", targetDir)
			}
		}
		oldApproved := decodeApprovedCapabilities(old.ApprovedCapabilitiesJSON)
		if !autoOK && hostApprover == "" && (CapabilitiesExceed(newCaps, oldApproved, old.ApprovedBy == "") || pinnedGitHubTagDigestChanged(old, source.Spec, digest)) {
			return model.PluginManifest{}, ErrApprovalRequired
		}
		row.Epoch, row.CreatedAt, row.Enabled = old.Epoch, old.CreatedAt, old.Enabled
		row.PoolNodeID = old.PoolNodeID
		row.UserConfig = old.UserConfig
		row.ApprovedBy = old.ApprovedBy
		row.ApprovedCapabilitiesJSON = old.ApprovedCapabilitiesJSON
		row.AcceptedMountsJSON = old.AcceptedMountsJSON
		row.PinnedPagesJSON = old.PinnedPagesJSON
		row.SecretKeysJSON = old.SecretKeysJSON
		row.ForkedFromJSON = old.ForkedFromJSON
		row.AutoUpdatePolicy = old.AutoUpdatePolicy
		row.VisibilityOverride = old.VisibilityOverride
	} else if !errors.Is(err, errors.ErrNotFound) {
		return model.PluginManifest{}, err
	} else {
		if targetOrigin != model.PluginOriginDev {
			targetDir := filepath.Join(s.directory, row.Name)
			if info, statErr := os.Lstat(targetDir); statErr == nil {
				allRows, listErr := s.packages(ctx)
				if listErr != nil {
					return model.PluginManifest{}, listErr
				}
				if isProtectedByDevDir(targetDir, collectActiveDevDirs(allRows)) {
					return model.PluginManifest{}, errors.ErrConflict.Newf("Directory %q is in use by an active dev plugin and cannot be overwritten", targetDir)
				}
				if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
					return model.PluginManifest{}, errors.ErrConflict.Newf("Path %q exists on disk and is not a managed plugin directory", targetDir)
				}
				return model.PluginManifest{}, localConflictError(row.Name)
			} else if !os.IsNotExist(statErr) {
				return model.PluginManifest{}, statErr
			}
		}
		needsApproval := !autoOK && hostApprover == "" && RequiresCapabilityApproval(newCaps)
		if needsApproval {
			if targetOrigin == model.PluginOriginInstalled {
				row.Enabled = false
			}
		} else {
			capsJSON, encErr := sqltype.EncodeJSON(newCaps)
			if encErr != nil {
				return model.PluginManifest{}, encErr
			}
			approver := hostApprover
			if approver == "" {
				if p := auth.FromContext(ctx); p != nil && p.Subject != "" {
					approver = p.Subject
				} else {
					approver = auth.LocalAdmin
				}
			}
			row.ApprovedBy = approver
			row.ApprovedCapabilitiesJSON = capsJSON
		}
		pinnedJSON, pinErr := s.defaultPinnedPagesJSON(ctx, b.Manifest.UI)
		if pinErr != nil {
			return model.PluginManifest{}, pinErr
		}
		row.PinnedPagesJSON = pinnedJSON
	}

	updateApproval := false
	if hasOld && (autoOK || hostApprover != "") {
		capsJSON, encErr := sqltype.EncodeJSON(newCaps)
		if encErr != nil {
			return model.PluginManifest{}, encErr
		}
		approver := hostApprover
		if approver == "" {
			if p := auth.FromContext(ctx); p != nil && p.Subject != "" {
				approver = p.Subject
			} else {
				approver = auth.LocalAdmin
			}
		}
		row.ApprovedBy = approver
		row.ApprovedCapabilitiesJSON = capsJSON
		updateApproval = true
		if opts.forceEnableOnHostApproval && hostApprover != "" {
			row.Enabled = true
			row.Epoch = uuid.NewV7().String()
		}
	}

	var prevSchema jsontext.Value
	if hasOld {
		if prevManifest, decErr := old.Manifest.Decode[model.PluginManifest](); decErr == nil {
			prevSchema = prevManifest.ConfigSchema
		}
	}
	nextUserCfg, nextSecretKeys, secretsChanged, err := reconcileSecretKeys(prevSchema, b.Manifest.ConfigSchema, row.UserConfig, row.SecretKeysJSON)
	if err != nil {
		return model.PluginManifest{}, err
	}
	row.UserConfig = nextUserCfg
	row.SecretKeysJSON = nextSecretKeys

	explicitInstall := expected == nil
	if devDirectory != "" {
		var finish func()
		var stoppedServices []string
		if isDeferIfBusy(ctx) {
			var idle bool
			finish, stoppedServices, idle = s.stopForAutoUpdateIfIdle(ctx, row.Name)
			if !idle {
				return model.PluginManifest{}, errAutoUpdateDeferred
			}
		} else {
			finish, stoppedServices, err = s.stopForUpdateWithServices(ctx, row.Name)
		}
		installSucceeded := false
		defer func() {
			if installSucceeded {
				if !b.Manifest.HasPermission(model.PluginPermExec) {
					s.mu.Lock()
					s.markPackageServicesDesiredStoppedLocked(row.Name)
					s.mu.Unlock()
					return
				}
				if row.Enabled && (updateApproval || len(stoppedServices) > 0) {
					s.resumeManagedServicesForPackage(context.WithoutCancel(ctx), row.Name)
				}
				return
			}
			if len(stoppedServices) > 0 {
				s.restoreManagedServicesAfterRollback(context.WithoutCancel(ctx), row.Name, stoppedServices)
			}
		}()
		defer finish()
		if err != nil {
			return model.PluginManifest{}, err
		}
		releasePkg, err := s.acquirePackageLock(ctx, row.Name)
		if err != nil {
			return model.PluginManifest{}, err
		}
		defer releasePkg()
		if err = s.savePackageWithSideEffects(ctx, row, b, explicitInstall, updateApproval, hasOld && secretsChanged); err != nil {
			return model.PluginManifest{}, err
		}
		installSucceeded = true
		published = &model.PluginChanged{Name: row.Name, Enabled: row.Enabled, Digest: row.Digest}
		publishedVis = row.EffectiveVisibility(b.Manifest)
		publishedAt = row.UpdatedAt
		return b.Manifest, nil
	}
	stage, err := s.stageWithApproval(row, b, explicitInstall, updateApproval)
	if err != nil {
		return model.PluginManifest{}, err
	}
	cleanup := true
	defer func() {
		if cleanup {
			os.RemoveAll(stage)
		}
	}()
	var finish func()
	var stoppedServices []string
	if isDeferIfBusy(ctx) {
		var idle bool
		finish, stoppedServices, idle = s.stopForAutoUpdateIfIdle(ctx, row.Name)
		if !idle {
			return model.PluginManifest{}, errAutoUpdateDeferred
		}
	} else {
		finish, stoppedServices, err = s.stopForUpdateWithServices(ctx, row.Name)
	}
	installSucceeded := false
	defer func() {
		if installSucceeded {
			if row.Enabled && b.Manifest.HasPermission(model.PluginPermExec) && (updateApproval || len(stoppedServices) > 0) {
				s.resumeManagedServicesForPackage(context.WithoutCancel(ctx), row.Name)
			}
			return
		}
		if len(stoppedServices) > 0 {
			s.restoreManagedServicesAfterRollback(context.WithoutCancel(ctx), row.Name, stoppedServices)
		}
	}()
	defer finish()
	if err != nil {
		return model.PluginManifest{}, err
	}
	releasePkg, err := s.acquirePackageLock(ctx, row.Name)
	if err != nil {
		return model.PluginManifest{}, err
	}
	defer releasePkg()
	if err = s.publishFiles(stage, row.Name); err != nil {
		cleanup = false
		return model.PluginManifest{}, err
	}
	if err = s.savePackageWithSideEffects(ctx, row, b, explicitInstall, updateApproval, hasOld && secretsChanged); err != nil {
		rollback := s.restoreFiles(stage, row.Name)
		cleanup = rollback == nil
		return model.PluginManifest{}, errors.Join(err, rollback)
	}
	installSucceeded = true
	published = &model.PluginChanged{Name: row.Name, Enabled: row.Enabled, Digest: row.Digest}
	publishedVis = row.EffectiveVisibility(b.Manifest)
	publishedAt = row.UpdatedAt
	if err := os.Remove(filepath.Join(stage, "metadata.ready.json")); err != nil {
		cleanup = false
		return model.PluginManifest{}, err
	}
	return b.Manifest, nil
}

// SetEnabled revokes the old lifecycle epoch, so re-enable cannot revive admitted work.
func (s *Service) SetEnabled(ctx context.Context, name string, enabled bool) error {
	return s.lifecycle(ctx, name, &enabled, UninstallOptions{})
}

// Uninstall removes a managed package (installed or local) along with its directory under plugins/,
// cancelling in-flight work while retaining Library pool data by default (dev plugins keep external directories untouched).
func (s *Service) Uninstall(ctx context.Context, name string) error {
	return s.UninstallWithOptions(ctx, name, UninstallOptions{})
}

// UninstallWithOptions removes a package with optional Library workspace pool cleanup (DeleteData);
// managed directories under plugins/ are always removed, while dev external directories are never touched.
func (s *Service) UninstallWithOptions(ctx context.Context, name string, opts UninstallOptions) error {
	return s.lifecycle(ctx, name, nil, opts)
}

func (s *Service) lifecycle(ctx context.Context, name string, enabled *bool, opts UninstallOptions) error {
	if enabled == nil {
		if err := s.reservedPackage(name); err != nil {
			return err
		}
	}
	ctx, err := s.manager(ctx)
	if err != nil {
		return err
	}
	var published *model.PluginChanged
	var publishedVis string
	var publishedAt time.Time
	defer func() {
		if published != nil {
			s.publishChanged(ctx, *published, publishedVis, publishedAt)
		}
	}()
	s.transitions.Lock()
	defer s.transitions.Unlock()
	if err := s.recoverPackages(ctx); err != nil {
		return err
	}
	stopped, notice, vis, at, removedOrigin, err := s.changeLifecycle(ctx, name, enabled, opts)
	if err != nil {
		return err
	}
	published, publishedVis, publishedAt = notice, vis, at
	for _, done := range stopped {
		<-done
	}
	if enabled == nil {
		s.mu.Lock()
		s.clearPackageServicesLocked(name)
		s.mu.Unlock()
		s.codeMu.Lock()
		delete(s.compiled, name)
		s.codeMu.Unlock()
		s.clearViewPosts(name)
		s.clearHTTPRecords(name)
		s.clearPluginEventEmits(name)
		if removedOrigin != model.PluginOriginDev {
			targetDir := filepath.Join(s.directory, name)
			if _, statErr := os.Lstat(targetDir); statErr == nil {
				tmpRoot := filepath.Join(s.directory, ".tmp")
				if mkErr := os.MkdirAll(tmpRoot, 0o755); mkErr != nil {
					return mkErr
				}
				trashDir := filepath.Join(tmpRoot, "uninstall-"+name+"-"+uuid.NewV7().String())
				if renErr := os.Rename(targetDir, trashDir); renErr != nil {
					if !os.IsNotExist(renErr) {
						return renErr
					}
				} else if rmErr := os.RemoveAll(trashDir); rmErr != nil {
					return rmErr
				}
			} else if !os.IsNotExist(statErr) {
				return statErr
			}
		}
	}
	return nil
}

func (s *Service) changeLifecycle(ctx context.Context, name string, enabled *bool, opts UninstallOptions) ([]<-chan struct{}, *model.PluginChanged, string, time.Time, string, error) {
	releasePkg, err := s.acquirePackageLock(ctx, name)
	if err != nil {
		return nil, nil, "", time.Time{}, "", err
	}
	defer releasePkg()
	active, reserved, _, err := s.builtins()
	if err != nil {
		return nil, nil, "", time.Time{}, "", err
	}
	row, err := s.packageRow(ctx, name)
	if err != nil {
		return nil, nil, "", time.Time{}, "", err
	}
	origin := row.EffectiveOrigin()
	if enabled == nil && origin != model.PluginOriginDev {
		allRows, listErr := s.packages(ctx)
		if listErr != nil {
			return nil, nil, "", time.Time{}, origin, listErr
		}
		targetDir := filepath.Join(s.directory, name)
		if isProtectedByDevDir(targetDir, collectActiveDevDirs(allRows)) {
			return nil, nil, "", time.Time{}, origin, errors.ErrConflict.Newf("Directory %q is in use by an active dev plugin and cannot be removed", targetDir)
		}
	}
	if enabled != nil && row.Enabled == *enabled {
		return nil, nil, "", time.Time{}, origin, nil
	}
	visibility := model.PluginVisibilityAdmin
	if prevManifest, decErr := row.Manifest.Decode[model.PluginManifest](); decErr == nil {
		visibility = row.EffectiveVisibility(prevManifest)
	}
	var b model.PluginBundle
	var updateApproval bool
	if enabled != nil && *enabled {
		var digest string
		b, digest, err = s.readBundleWithDigest(row)
		if err != nil {
			return nil, nil, "", time.Time{}, origin, err
		}
		if b.Manifest.Name != row.Name {
			return nil, nil, "", time.Time{}, origin, errors.ErrConflict.New("Directory manifest name does not match plugin name: " + row.Name)
		}
		if err := s.validatePackage(ctx, b, row.PoolNodeID); err != nil {
			return nil, nil, "", time.Time{}, origin, err
		}
		var serverHandlers map[string]model.PluginUIServerHandler
		if b.Manifest.HasServer() {
			res, bErr := bundleBackend(ctx, b)
			if bErr != nil {
				return nil, nil, "", time.Time{}, origin, bErr
			}
			serverHandlers = res.serverHandlers
		}
		if !row.Builtin {
			if err := checkBuiltinFunctionConflicts(b.Manifest, active); err != nil {
				return nil, nil, "", time.Time{}, origin, err
			}
			hostApproval, hasHostApproval := morningtool.HostPluginApprovalFrom(ctx)
			if hasHostApproval {
				caps := ExtractCapabilities(b, digest, scanBundle(b), serverHandlers)
				capsBytes, encErr := json.Marshal(caps, json.Deterministic(true))
				if encErr != nil {
					return nil, nil, "", time.Time{}, origin, encErr
				}
				if !hostApproval.Matches(row.Name, digest, capsBytes) {
					return nil, nil, "", time.Time{}, origin, ErrApprovalRequired
				}
				capsJSON, parseErr := sqltype.ParseJSON(capsBytes)
				if parseErr != nil {
					return nil, nil, "", time.Time{}, origin, parseErr
				}
				row.ApprovedBy = hostApproval.Approver
				row.ApprovedCapabilitiesJSON = capsJSON
				updateApproval = true
			} else if err := s.checkCapabilitiesApproved(row, b, digest, serverHandlers); err != nil {
				return nil, nil, "", time.Time{}, origin, err
			}
		}
		manifestJSON, encErr := sqltype.EncodeJSON(b.Manifest)
		if encErr != nil {
			return nil, nil, "", time.Time{}, origin, encErr
		}
		row.Manifest = manifestJSON
		row.Digest = digest
		visibility = row.EffectiveVisibility(b.Manifest)
	}
	now := sqltype.NormalizeTime(time.Now())
	if enabled != nil {
		if row.CreatedAt.IsZero() {
			row.CreatedAt = now
		}
		row.Enabled = *enabled
		row.Epoch = uuid.NewV7().String()
		row.UpdatedAt = now
	}
	var botStops []db.BotDisableTxResult
	if enabled != nil && *enabled && !row.Builtin && row.PoolNodeID == "" {
		err = s.savePackageWithSideEffects(ctx, row, b, true, updateApproval, false)
	} else if row.Builtin && enabled != nil && *enabled && len(b.Manifest.Templates) > 0 {
		save := func(w *db.WorkspaceTx) error {
			if err := w.SavePlugin(row, b, reserved); err != nil {
				return err
			}
			var sErr error
			botStops, sErr = syncPluginAutomationBundleTx(w, row.Name, b, now, true, true)
			return sErr
		}
		err = s.publishTemplates(ctx, b, row.PoolNodeID, false, func(tx *db.WorkspaceTx, pool base.WorkspaceNodeID) error {
			row.PoolNodeID = pool
			return save(tx)
		})
		if errors.Is(err, ErrTargetMissing) {
			err = s.store.WorkspaceWrite(ctx, save)
		}
	} else {
		err = s.store.WorkspaceWrite(ctx, func(w *db.WorkspaceTx) error {
			if enabled == nil || !*enabled {
				if err := w.CancelPluginWork(name); err != nil {
					return err
				}
			}
			if enabled == nil {
				if opts.DeleteData {
					if err := w.DeletePluginPoolData(name, row.PoolNodeID); err != nil {
						return err
					}
				}
				var rErr error
				botStops, rErr = w.RemovePlugin(name)
				return rErr
			}
			if !*enabled {
				if err := w.StopAllPluginServices(name, now); err != nil {
					return err
				}
				if err := w.CancelPluginAutomationLanes(name); err != nil {
					return err
				}
				if err := w.SuspendPluginAutomationsTx(name, now); err != nil {
					return err
				}
				var sErr error
				botStops, sErr = w.SuspendPluginBotsTx(name, now)
				if sErr != nil {
					return sErr
				}
			}
			if err := w.SavePlugin(row, b, reserved); err != nil {
				return err
			}
			if updateApproval {
				if err := w.SavePluginApproval(row.Name, row.ApprovedBy, row.ApprovedCapabilitiesJSON, row.Manifest, row.Digest, row.Epoch, row.Enabled); err != nil {
					return err
				}
				if row.Enabled && b.Manifest.HasPermission(model.PluginPermExec) {
					if err := w.RefreshRunningPluginServicesDigest(row.Name, row.Digest, now); err != nil {
						return err
					}
				}
			}
			if *enabled {
				var sErr error
				botStops, sErr = syncPluginAutomationBundleTx(w, row.Name, b, now, true, true)
				return sErr
			}
			return nil
		})
	}
	if err != nil {
		return nil, nil, "", time.Time{}, origin, err
	}
	s.finishBotStopCascade(ctx, botStops)
	s.evictBundle(name)
	if enabled == nil || !*enabled {
		s.evictLastGoodUI(name)
	}
	notice := &model.PluginChanged{Name: row.Name}
	if enabled != nil {
		notice.Enabled = *enabled
		notice.Digest = row.Digest
	}
	if enabled == nil || !*enabled {
		if enabled != nil && !*enabled {
			s.mu.Lock()
			s.markPackageServicesDesiredStoppedLocked(name)
			s.mu.Unlock()
		}
		return s.cancelPackageWork(name, errors.ErrUnavailable.New("Plugin was disabled or uninstalled")), notice, visibility, now, origin, nil
	}
	if updateApproval && b.Manifest.HasPermission(model.PluginPermExec) {
		s.resumeManagedServicesForPackage(ctx, row.Name)
	}
	return nil, notice, visibility, now, origin, nil
}

func writePackageFile(name string, data []byte) error {
	return writePackageFileWithMode(name, data, 0644)
}

func writePackageFileWithMode(name string, data []byte, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(name), 0755); err != nil {
		return err
	}
	file, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	_, writeErr := file.Write(data)
	syncErr := file.Sync()
	return errors.Join(writeErr, syncErr, file.Close())
}

// stage keeps a complete replacement and recovery metadata in $MORNING_HOME/plugins/.tmp/.
// Only a completed, synced metadata.ready.json authorizes publication or recovery.
func (s *Service) stage(row model.PluginPackage, b model.PluginBundle, explicitInstall bool) (string, error) {
	return s.stageWithApproval(row, b, explicitInstall, false)
}

func (s *Service) stageWithApproval(row model.PluginPackage, b model.PluginBundle, explicitInstall, updateApproval bool) (string, error) {
	root := filepath.Join(s.directory, ".tmp")
	if err := os.MkdirAll(root, 0755); err != nil {
		return "", err
	}
	stage, err := os.MkdirTemp(root, row.Name+"-")
	if err != nil {
		return "", err
	}
	ok := false
	defer func() {
		if !ok {
			os.RemoveAll(stage)
		}
	}()
	for name, data := range b.Files {
		if err := writePackageFile(filepath.Join(stage, "new", filepath.FromSlash(name)), data); err != nil {
			return "", err
		}
	}
	manifest, err := sqltype.EncodeJSON(b.Manifest)
	if err != nil {
		return "", err
	}
	if err := writePackageFile(filepath.Join(stage, "new", "plugin.json"), manifest.Bytes()); err != nil {
		return "", err
	}
	if meta, ok := dirMetaForRow(row, cmp.Or(row.Digest, bundleDigest(b))); ok {
		metaBytes, err := marshalDirMeta(meta)
		if err != nil {
			return "", err
		}
		if err := writePackageFileWithMode(filepath.Join(stage, "new", dirMetaFileName), metaBytes, 0600); err != nil {
			return "", err
		}
	}
	metadata, err := json.Marshal(stagedPackage{PluginPackage: row, Manifest: row.Manifest.Bytes(), ApprovedCapabilities: row.ApprovedCapabilitiesJSON.Bytes(), PinnedPages: row.PinnedPagesJSON.Bytes(), ExplicitInstall: explicitInstall, UpdateApproval: updateApproval})
	if err != nil {
		return "", err
	}
	if err := writePackageFile(filepath.Join(stage, "metadata.json"), metadata); err != nil {
		return "", err
	}
	if err := os.Rename(filepath.Join(stage, "metadata.json"), filepath.Join(stage, "metadata.ready.json")); err != nil {
		return "", err
	}
	ok = true
	return stage, nil
}

type stagedPackage struct {
	model.PluginPackage
	Manifest             jsontext.Value `json:"manifest"`
	ApprovedCapabilities jsontext.Value `json:"approvedCapabilities,omitempty"`
	PinnedPages          jsontext.Value `json:"pinnedPages,omitempty"`
	ExplicitInstall      bool           `json:"explicitInstall"`
	UpdateApproval       bool           `json:"updateApproval,omitempty"`
}

// publishFiles uses whole-directory renames. Recovery restores the old directory if
// the process stops in the gap, or finishes metadata publication once new is moved.
func (s *Service) publishFiles(stage, name string) error {
	target := filepath.Join(s.directory, name)
	if err := os.Rename(target, filepath.Join(stage, "old")); err != nil && !os.IsNotExist(err) {
		return err
	}
	if err := os.Rename(filepath.Join(stage, "new"), target); err != nil {
		return errors.Join(err, s.restoreFiles(stage, name))
	}
	return nil
}

// restoreFiles holds the rejected replacement in staging until the previous directory is restored.
func (s *Service) restoreFiles(stage, name string) error {
	target := filepath.Join(s.directory, name)
	if _, err := os.Lstat(target); err == nil {
		if err := os.Rename(target, filepath.Join(stage, "rejected")); err != nil {
			return err
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	if err := os.Rename(filepath.Join(stage, "old"), target); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

func bundleTemplates(b model.PluginBundle) map[string]jsontext.Value {
	templates := make(map[string]jsontext.Value, len(b.Manifest.Templates))
	for _, name := range b.Manifest.Templates {
		templates[name] = b.Files[name]
	}
	return templates
}

func (s *Service) savePackage(ctx context.Context, row model.PluginPackage, b model.PluginBundle, explicitInstall bool) error {
	return s.savePackageWithSideEffects(ctx, row, b, explicitInstall, false, false)
}

// isPackageEffectivelyActive reports whether a package's bots and automation rules should be active
// (suspended=false) given its enabled state, built-in status, auto-approve mode, and approval status.
func (s *Service) isPackageEffectivelyActive(row model.PluginPackage, b model.PluginBundle) bool {
	if !row.Enabled {
		return false
	}
	if row.Builtin || s.autoApproveEnabled() || row.ApprovedBy != "" {
		return true
	}
	var serverHandlers map[string]model.PluginUIServerHandler
	if b.Manifest.HasServer() {
		if res, err := bundleBackend(context.Background(), b); err == nil {
			serverHandlers = res.serverHandlers
		}
	}
	return !RequiresCapabilityApproval(ExtractCapabilities(b, cmp.Or(row.Digest, bundleDigest(b)), scanBundle(b), serverHandlers))
}

func (s *Service) savePackageWithSideEffects(ctx context.Context, row model.PluginPackage, b model.PluginBundle, explicitInstall, updateApproval, updateSecrets bool) error {
	active, reserved, _, err := s.builtins()
	if err != nil {
		return err
	}
	if err := checkBuiltinFunctionConflicts(b.Manifest, active); err != nil {
		return err
	}
	var botStops []db.BotDisableTxResult
	persist := func(tx *db.WorkspaceTx) error {
		persisted, lookupErr := tx.PluginPackage(row.Name)
		if lookupErr != nil && !errors.Is(lookupErr, errors.ErrNotFound) {
			return lookupErr
		}
		var nextUserCfg sqltype.JSON
		var nextSecretKeys sqltype.JSON
		var secretsChanged bool
		if lookupErr == nil {
			var prevSchema jsontext.Value
			if prevManifest, decErr := persisted.Manifest.Decode[model.PluginManifest](); decErr == nil {
				prevSchema = prevManifest.ConfigSchema
			}
			var recErr error
			nextUserCfg, nextSecretKeys, secretsChanged, recErr = reconcileSecretKeys(prevSchema, b.Manifest.ConfigSchema, persisted.UserConfig, persisted.SecretKeysJSON)
			if recErr != nil {
				return recErr
			}
		} else {
			_, nextSecretKeys, _, err = reconcileSecretKeys(nil, b.Manifest.ConfigSchema, row.UserConfig, row.SecretKeysJSON)
			if err != nil {
				return err
			}
			row.SecretKeysJSON = nextSecretKeys
		}
		if err := tx.SavePlugin(row, b, reserved); err != nil {
			return err
		}
		if updateApproval {
			if err := tx.SavePluginApproval(row.Name, row.ApprovedBy, row.ApprovedCapabilitiesJSON, row.Manifest, row.Digest, row.Epoch, row.Enabled); err != nil {
				return err
			}
			if row.Enabled && b.Manifest.HasPermission(model.PluginPermExec) {
				syncAt := row.UpdatedAt
				if syncAt.IsZero() {
					syncAt = time.Now()
				}
				if err := tx.RefreshRunningPluginServicesDigest(row.Name, row.Digest, syncAt); err != nil {
					return err
				}
			}
		}
		if !b.Manifest.HasPermission(model.PluginPermExec) {
			syncAt := row.UpdatedAt
			if syncAt.IsZero() {
				syncAt = time.Now()
			}
			if err := tx.StopAllPluginServices(row.Name, syncAt); err != nil {
				return err
			}
		}
		if lookupErr == nil && (secretsChanged || updateSecrets) {
			if err := tx.SavePluginSecretState(row.Name, nextUserCfg, nextSecretKeys); err != nil {
				return err
			}
		}
		syncAt := row.UpdatedAt
		if syncAt.IsZero() {
			syncAt = time.Now()
		}
		pkgActive := s.isPackageEffectivelyActive(row, b)
		reEnable := pkgActive && lookupErr == nil && !persisted.Enabled
		var sErr error
		botStops, sErr = syncPluginAutomationBundleTx(tx, row.Name, b, syncAt, pkgActive, reEnable)
		return sErr
	}
	if len(b.Manifest.Templates) == 0 {
		err = s.store.WorkspaceWrite(ctx, func(tx *db.WorkspaceTx) error {
			pool, err := installedPool(tx, row, explicitInstall)
			if err != nil {
				return err
			}
			row.PoolNodeID = pool.NodeID
			if err := tx.SavePluginPool(row.Name, pool.NodeID); err != nil {
				return err
			}
			return persist(tx)
		})
	} else {
		err = s.publishTemplates(ctx, b, row.PoolNodeID, false, func(w *db.WorkspaceTx, pool base.WorkspaceNodeID) error {
			row.PoolNodeID = pool
			return persist(w)
		})
	}
	if err == nil {
		s.finishBotStopCascade(ctx, botStops)
	}
	return err
}

func ensurePoolParent(tx *db.WorkspaceTx) error {
	const parentPath = "/Plugins"
	node, err := tx.Node(model.WorkspaceTarget{Path: parentPath})
	if err == nil {
		if node.Kind != "directory" {
			return errors.ErrConflict.New("Cannot create plugin pool: /Plugins is occupied by a non-directory")
		}
		return nil
	}
	if !errors.Is(missingTarget(err), ErrTargetMissing) {
		return err
	}
	_, err = tx.CreateNode(parentPath, "directory", "")
	return err
}

func installedPool(tx *db.WorkspaceTx, row model.PluginPackage, reinstall bool) (model.WorkspaceBinding, error) {
	path := model.PluginPoolPath(row.Name)
	ref := model.WorkspaceBinding{NodeID: row.PoolNodeID}
	if ref.NodeID == "" {
		var err error
		ref.NodeID, err = tx.PluginPool(row.Name)
		if err != nil {
			return ref, err
		}
	}
	if ref.NodeID != "" {
		node, err := tx.Node(model.WorkspaceTarget{Ref: &ref})
		if err == nil {
			if node.Kind != "directory" {
				return ref, ErrTargetMissing
			}
			ref.AdmissionPath, err = tx.Path(node)
			return ref, err
		}
		if !errors.Is(missingTarget(err), ErrTargetMissing) || !reinstall {
			return ref, missingTarget(err)
		}
		if _, err := tx.Node(model.WorkspaceTarget{Path: path}); err == nil {
			return ref, errors.ErrConflict.New("A different object occupies the package pool: " + path)
		} else if !errors.Is(missingTarget(err), ErrTargetMissing) {
			return ref, err
		}
	}
	if !reinstall {
		return ref, ErrTargetMissing
	}
	if err := ensurePoolParent(tx); err != nil {
		return ref, err
	}
	node, err := tx.CreateNode(path, "directory", "")
	return model.WorkspaceBinding{NodeID: node.ID, AdmissionPath: path}, err
}

// recoverPackages treats a replacement still in .tmp as unpublished even if the old directory moved.
// If the metadata and search transaction fails, recovery restores the files matching the retained metadata.
func (s *Service) recoverPackages(ctx context.Context) error {
	root := filepath.Join(s.directory, ".tmp")
	entries, err := os.ReadDir(root)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, entry := range entries {
		stage := filepath.Join(root, entry.Name())
		raw, err := os.ReadFile(filepath.Join(stage, "metadata.ready.json"))
		if os.IsNotExist(err) {
			if err := os.RemoveAll(stage); err != nil {
				return err
			}
			continue
		}
		if err != nil {
			return err
		}
		var metadata stagedPackage
		if err := json.Unmarshal(raw, &metadata); err != nil {
			return err
		}
		row := metadata.PluginPackage
		row.Manifest, err = sqltype.ParseJSON(metadata.Manifest)
		if err != nil {
			return err
		}
		if len(metadata.ApprovedCapabilities) > 0 {
			row.ApprovedCapabilitiesJSON, err = sqltype.ParseJSON(metadata.ApprovedCapabilities)
			if err != nil {
				return err
			}
		}
		if len(metadata.PinnedPages) > 0 {
			row.PinnedPagesJSON, err = sqltype.ParseJSON(metadata.PinnedPages)
			if err != nil {
				return err
			}
		}
		if !id.ValidPackageName(row.Name) || !validPath(row.Name) || strings.Contains(row.Name, "/") {
			return errors.ErrInvalidArgument.New("Invalid staged plugin identity")
		}
		if err := s.reservedPackage(row.Name); err != nil {
			return err
		}
		current, lookupErr := s.store.PluginPackage(ctx, row.Name)
		if lookupErr == nil && current.UpdatedAt.Equal(row.UpdatedAt) && sameInstallation(current, row) && current.DevDirectory == row.DevDirectory && current.Enabled == row.Enabled {
			if err := os.RemoveAll(stage); err != nil {
				return err
			}
			continue
		}
		if lookupErr != nil && !errors.Is(lookupErr, errors.ErrNotFound) {
			return lookupErr
		}
		_, err = os.Stat(filepath.Join(stage, "new"))
		if err == nil {
			if _, err := os.Lstat(filepath.Join(stage, "old")); err == nil {
				if err := s.restoreFiles(stage, row.Name); err != nil {
					return err
				}
			}
		} else if os.IsNotExist(err) {
			if _, rejectedErr := os.Stat(filepath.Join(stage, "rejected")); rejectedErr == nil {
				if err := os.Rename(filepath.Join(stage, "old"), filepath.Join(s.directory, row.Name)); err != nil && !os.IsNotExist(err) {
					return err
				}
				if err := os.RemoveAll(stage); err != nil {
					return err
				}
				continue
			}
			b, err := s.readBundle(row)
			if err != nil {
				return err
			}
			if err := s.savePackageWithSideEffects(ctx, row, b, metadata.ExplicitInstall, metadata.UpdateApproval, true); err != nil {
				if rollbackErr := s.restoreFiles(stage, row.Name); rollbackErr != nil {
					return errors.Join(err, rollbackErr)
				}
			}
		} else {
			return err
		}
		if err := os.RemoveAll(stage); err != nil {
			return err
		}
		s.evictBundle(row.Name)
	}
	return nil
}
