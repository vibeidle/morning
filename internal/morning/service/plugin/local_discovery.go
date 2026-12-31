package plugin

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"uuid"

	"github.com/rs/zerolog"

	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/id"
	"github.com/vibeidle/morning/pkg/xlog"
)

func expandLocalSourcePath(raw string) (string, error) {
	directory := raw
	if relative, ok := strings.CutPrefix(directory, "~/"); ok {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		directory = filepath.Join(home, relative)
	}
	return filepath.Abs(directory)
}

func normalizePathForCompare(p string) string {
	cleaned := filepath.Clean(p)
	if resolved, err := filepath.EvalSymlinks(cleaned); err == nil {
		return filepath.Clean(resolved)
	}
	return cleaned
}

func pathEqualsOrParent(parent, child string) bool {
	if parent == child {
		return true
	}
	rel, err := filepath.Rel(parent, child)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

func isProtectedByDevDir(candidatePath string, devDirs []string) bool {
	candClean := filepath.Clean(candidatePath)
	candResolved := normalizePathForCompare(candidatePath)
	for _, devRaw := range devDirs {
		if devRaw == "" {
			continue
		}
		devClean := filepath.Clean(devRaw)
		devResolved := normalizePathForCompare(devRaw)
		if pathEqualsOrParent(candClean, devClean) ||
			pathEqualsOrParent(candResolved, devResolved) ||
			pathEqualsOrParent(candClean, devResolved) ||
			pathEqualsOrParent(candResolved, devClean) {
			return true
		}
	}
	return false
}

func collectActiveDevDirs(rows []model.PluginPackage) []string {
	var devDirs []string
	for _, row := range rows {
		if row.EffectiveOrigin() == model.PluginOriginDev && row.DevDirectory != "" {
			devDirs = append(devDirs, row.DevDirectory)
		}
	}
	return devDirs
}

func localConflictError(name string) error {
	return errors.ErrConflict.Newf(
		"Local plugin %q already exists in plugins/; move the directory out of plugins/, uninstall the registration, and retry",
		name,
	)
}

func (s *Service) warnDiscoveryOnce(ctx context.Context, dirName, reason string) {
	s.warnMu.Lock()
	if s.discoveryWarns == nil {
		s.discoveryWarns = map[string]string{}
	}
	prev, seen := s.discoveryWarns[dirName]
	if seen && prev == reason {
		s.warnMu.Unlock()
		return
	}
	s.discoveryWarns[dirName] = reason
	s.warnMu.Unlock()
	zerolog.Ctx(ctx).Warn().Str("dir", dirName).Str("reason", reason).Msg("Skipping unmanaged directory under plugins/")
}

func (s *Service) clearDiscoveryWarn(dirName string) {
	s.warnMu.Lock()
	delete(s.discoveryWarns, dirName)
	s.warnMu.Unlock()
}

// reconcileDiskPackages automatically discovers direct subdirectories containing a regular plugin.json
// under $MORNING_HOME/plugins/ and inserts them into plugin_packages as enabled=false, approved_by=""
// without touching Library or creating pools (M1). Verified .morning-meta.json metadata restores
// origin="installed" (with source) or forkedFrom provenance on origin="local" rows; invalid or
// tampered metadata degrades safely to origin="local". When tryLock is false (startup Initialize),
// it also converges .morning-meta.json for existing managed DB rows; when tryLock is true
// (ManagementList, GetPluginDetail, watcher), it skips immediately if s.transitions is held and
// never writes metadata to disk.
func (s *Service) reconcileDiskPackages(ctx context.Context, tryLock bool) error {
	if s == nil || s.store == nil || s.directory == "" {
		return nil
	}
	if tryLock {
		if !s.transitions.TryLock() {
			return nil
		}
	} else {
		s.transitions.Lock()
	}
	defer s.transitions.Unlock()

	if err := s.recoverPackages(ctx); err != nil {
		return err
	}
	entries, err := os.ReadDir(s.directory)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	rows, err := s.packages(ctx)
	if err != nil {
		return err
	}
	existingNames := make(map[string]bool, len(rows))
	for _, row := range rows {
		existingNames[row.Name] = true
	}
	_, reservedBuiltins, _, _ := s.builtins()
	devDirs := collectActiveDevDirs(rows)

	now := sqltype.NormalizeTime(s.nowTime())
	for _, de := range entries {
		dirName := de.Name()
		if strings.HasPrefix(dirName, ".") {
			continue
		}
		fullPath := filepath.Join(s.directory, dirName)
		info, lstatErr := os.Lstat(fullPath)
		if lstatErr != nil {
			continue
		}
		if info.Mode()&os.ModeSymlink != 0 {
			s.warnDiscoveryOnce(ctx, dirName, "symlink")
			continue
		}
		if !info.IsDir() {
			continue
		}
		if !id.ValidPackageName(dirName) || strings.Contains(dirName, "/") || model.ReservedPackageNamespace(dirName) {
			s.warnDiscoveryOnce(ctx, dirName, "invalid_or_reserved_name")
			continue
		}
		if _, isBuiltin := reservedBuiltins[dirName]; isBuiltin {
			s.warnDiscoveryOnce(ctx, dirName, "reserved_builtin")
			continue
		}
		if isProtectedByDevDir(fullPath, devDirs) {
			continue
		}
		manifestInfo, mErr := os.Lstat(filepath.Join(fullPath, "plugin.json"))
		if mErr != nil || !manifestInfo.Mode().IsRegular() {
			if mErr != nil && !os.IsNotExist(mErr) {
				s.warnDiscoveryOnce(ctx, dirName, "unreadable_manifest")
			} else if mErr == nil {
				s.warnDiscoveryOnce(ctx, dirName, "non_regular_manifest")
			}
			continue
		}
		s.clearDiscoveryWarn(dirName)
		if existingNames[dirName] {
			continue
		}

		// Read and parse; if invalid or name mismatches, register a minimal placeholder row so
		// ManagementList / GetPluginDetail can surface loadError and allow /files inspection or uninstall.
		var manifestJSON sqltype.JSON
		digest := ""
		var secretKeys sqltype.JSON
		var pinnedPages sqltype.JSON
		origin := model.PluginOriginLocal
		var source model.PluginSource
		var forkedFromJSON sqltype.JSON
		warnReason := ""
		if b, readErr := ReadDirectory(fullPath); readErr == nil && b.Manifest.Name == dirName {
			if encoded, encErr := sqltype.EncodeJSON(b.Manifest); encErr == nil {
				manifestJSON = encoded
				digest = bundleDigest(b)
				_, secretKeys, _, _ = reconcileSecretKeys(nil, b.Manifest.ConfigSchema, sqltype.JSON{}, sqltype.JSON{})
				pinnedPages, _ = s.defaultPinnedPagesJSON(ctx, b.Manifest.UI)
				origin, source, forkedFromJSON, warnReason = recoverDirMeta(fullPath, dirName, digest)
			}
		}
		if len(manifestJSON.Bytes()) == 0 {
			placeholder := model.PluginManifest{Name: dirName}
			if encoded, encErr := sqltype.EncodeJSON(placeholder); encErr == nil {
				manifestJSON = encoded
			}
		}
		row := model.PluginPackage{
			Name:            dirName,
			Epoch:           uuid.NewV7().String(),
			Enabled:         false,
			Origin:          origin,
			Manifest:        manifestJSON,
			Digest:          digest,
			PinnedPagesJSON: pinnedPages,
			SecretKeysJSON:  secretKeys,
			ForkedFromJSON:  forkedFromJSON,
			Source:          source,
			CreatedAt:       now,
			UpdatedAt:       now,
		}
		var inserted bool
		if insertErr := s.store.WorkspaceWrite(ctx, func(tx *db.WorkspaceTx) error {
			var err error
			inserted, err = tx.InsertDiscoveredLocalPlugin(row)
			return err
		}); insertErr != nil {
			xlog.WithError(zerolog.Ctx(ctx).Warn(), insertErr).Str("plugin", dirName).Msg("Auto-register discovered local plugin failed")
			continue
		}
		if inserted && warnReason != "" {
			zerolog.Ctx(ctx).Warn().Str("plugin", dirName).Str("reason", warnReason).Msg("Degraded discovered plugin directory to local due to invalid .morning-meta.json")
		}
		existingNames[dirName] = true
	}
	if !tryLock {
		s.convergeDirMetas(ctx, rows, reservedBuiltins, devDirs)
	}
	s.checkActiveServicesForDigestDrift(ctx)
	return nil
}

// refreshDisabledLocalMetadata updates a disabled local plugin's stored manifest, digest, and secret key history
// when its disk files are edited or repaired (M2), without touching Library, user_config, or enabling the plugin.
func (s *Service) refreshDisabledLocalMetadata(ctx context.Context, row *model.PluginPackage, b model.PluginBundle, digest string) {
	if s.store == nil || row.Enabled || row.EffectiveOrigin() != model.PluginOriginLocal {
		return
	}
	manifestJSON, err := sqltype.EncodeJSON(b.Manifest)
	if err != nil {
		return
	}
	now := sqltype.NormalizeTime(s.nowTime())
	var nextSecretKeys sqltype.JSON
	var latestUserConfig sqltype.JSON
	var applied bool
	if err := s.store.WorkspaceWrite(ctx, func(tx *db.WorkspaceTx) error {
		persisted, pErr := tx.PluginPackage(row.Name)
		if pErr != nil {
			return pErr
		}
		if persisted.Enabled || persisted.EffectiveOrigin() != model.PluginOriginLocal {
			return nil
		}
		var prevSchema []byte
		if pm, decErr := persisted.Manifest.Decode[model.PluginManifest](); decErr == nil {
			prevSchema = pm.ConfigSchema
		}
		var secretsChanged bool
		var recErr error
		_, nextSecretKeys, secretsChanged, recErr = reconcileSecretKeys(prevSchema, b.Manifest.ConfigSchema, persisted.UserConfig, persisted.SecretKeysJSON)
		if recErr != nil {
			return recErr
		}
		if err := tx.RefreshDisabledPluginMetadata(row.Name, manifestJSON, digest); err != nil {
			return err
		}
		if secretsChanged {
			if err := tx.SavePluginSecretKeys(row.Name, nextSecretKeys); err != nil {
				return err
			}
		}
		latestUserConfig = persisted.UserConfig
		applied = true
		return nil
	}); err == nil && applied {
		row.Manifest = manifestJSON
		row.Digest = digest
		row.UserConfig = latestUserConfig
		row.SecretKeysJSON = nextSecretKeys
		row.UpdatedAt = now
	}
}

// ReconcileDiskPackages forces a synchronous disk scan under s.transitions.Lock() (e.g. startup or explicit refresh).
func (s *Service) ReconcileDiskPackages(ctx context.Context) error {
	return s.reconcileDiskPackages(ctx, false)
}

func (s *Service) detectInstallConflict(ctx context.Context, name, rawSource string) *model.PluginInstallConflict {
	rows, _ := s.packages(ctx)
	devDirs := collectActiveDevDirs(rows)
	if row, err := s.packageRow(ctx, name); err == nil {
		manifest, _ := row.Manifest.Decode[model.PluginManifest]()
		origin := row.EffectiveOrigin()
		existingPath := ""
		if origin == model.PluginOriginDev {
			existingPath = row.DevDirectory
		} else if !row.Builtin {
			existingPath = filepath.Join(s.directory, row.Name)
		}
		sameSource := false
		overwriteBlocked := false
		existingError := ""
		existingSourceSpec := ""
		if origin == model.PluginOriginInstalled {
			existingSourceSpec = row.Source.Spec
			sameSource = sameCanonicalSource(row.Source.Spec, rawSource)
			if !sameSource {
				overwriteBlocked = true
				existingError = "Plugin is already installed from a different source; uninstall it first before installing from another source"
			}
		} else if rawSource != "" {
			if row.Source.Spec != "" && row.Source.Spec == rawSource {
				sameSource = true
			} else if spec, pErr := parseSource(rawSource); pErr == nil && spec.kind == "local" {
				if absSrc, aErr := expandLocalSourcePath(spec.name); aErr == nil && existingPath != "" {
					sameSource = normalizePathForCompare(absSrc) == normalizePathForCompare(existingPath)
				}
			}
		}
		if origin == model.PluginOriginLocal {
			overwriteBlocked = true
			existingError = "Local plugin already exists in plugins/; move the directory out of plugins/, uninstall the registration, and retry"
		} else if origin != model.PluginOriginDev && existingPath != "" && isProtectedByDevDir(existingPath, devDirs) {
			overwriteBlocked = true
			existingError = "Directory is in use by an active dev plugin and cannot be overwritten"
		}
		return &model.PluginInstallConflict{
			Kind:               "registered",
			ExistingOrigin:     origin,
			ExistingVersion:    manifest.Version,
			ExistingPath:       existingPath,
			ExistingSourceSpec: existingSourceSpec,
			SameSource:         sameSource,
			HasGit:             existingPath != "" && hasGitDir(existingPath),
			ExistingError:      existingError,
			OverwriteBlocked:   overwriteBlocked,
		}
	}
	if s.directory != "" && name != "" {
		targetDir := filepath.Join(s.directory, name)
		if info, statErr := os.Lstat(targetDir); statErr == nil {
			existingErr := "Local directory already exists in plugins/; move it out of plugins/ and retry"
			if isProtectedByDevDir(targetDir, devDirs) {
				existingErr = "Directory is in use by an active dev plugin and cannot be overwritten"
			} else if !info.IsDir() {
				existingErr = "A non-directory entry already exists at the target plugin path"
			}
			return &model.PluginInstallConflict{
				Kind:             "disk_conflict",
				ExistingPath:     targetDir,
				HasGit:           info.IsDir() && hasGitDir(targetDir),
				IsSymlink:        info.Mode()&os.ModeSymlink != 0,
				ExistingError:    existingErr,
				OverwriteBlocked: true,
			}
		}
	}
	return nil
}
