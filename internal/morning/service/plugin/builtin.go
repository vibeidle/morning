package plugin

import (
	"context"
	"encoding/json/jsontext"
	stderrors "errors"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/rs/zerolog"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/xlog"
	"github.com/vibeidle/morning/plugins"
)

type builtinPackage struct {
	row    model.PluginPackage
	bundle model.PluginBundle
	codes  map[string]string
	cached *cachedBundle
}

type builtinFailure struct {
	name string
	err  error
}

type builtinInventory struct {
	packages map[string]builtinPackage
	reserved map[string]struct{}
	failures []builtinFailure
}

// SetBuiltinFS overrides the embedded built-in package filesystem before initialization.
func (s *Service) SetBuiltinFS(files fs.FS) {
	s.builtinMu.Lock()
	defer s.builtinMu.Unlock()
	s.builtinFS = files
	s.builtinLoaded = false
	s.builtinsInv = builtinInventory{}
	s.builtinErr = nil
	s.quarantined = nil
}

func (s *Service) quarantineBuiltin(name string) {
	s.builtinMu.Lock()
	defer s.builtinMu.Unlock()
	if s.quarantined == nil {
		s.quarantined = map[string]struct{}{}
	}
	s.quarantined[name] = struct{}{}
}

var (
	defaultBuiltinsOnce sync.Once
	defaultBuiltinsInv  builtinInventory
	defaultBuiltinsErr  error
)

// defaultBuiltinPackages uses a stable initial epoch so untouched built-ins survive binary upgrades; persisted toggles still override it.
func defaultBuiltinPackages() (builtinInventory, error) {
	defaultBuiltinsOnce.Do(func() {
		defaultBuiltinsInv, defaultBuiltinsErr = discoverPackages(plugins.Files)
	})
	return defaultBuiltinsInv, defaultBuiltinsErr
}

func (s *Service) builtins() (map[string]builtinPackage, map[string]struct{}, []builtinFailure, error) {
	s.builtinMu.Lock()
	defer s.builtinMu.Unlock()
	var inv builtinInventory
	var err error
	if s.builtinFS == nil {
		inv, err = defaultBuiltinPackages()
	} else {
		if !s.builtinLoaded {
			s.builtinsInv, s.builtinErr = discoverPackages(s.builtinFS)
			s.builtinLoaded = true
		}
		inv, err = s.builtinsInv, s.builtinErr
	}
	if err != nil {
		return nil, nil, nil, err
	}
	active := inv.packages
	if len(s.quarantined) > 0 {
		active = make(map[string]builtinPackage, len(inv.packages))
		for name, pkg := range inv.packages {
			if _, isolated := s.quarantined[name]; !isolated {
				active[name] = pkg
			}
		}
	}
	return active, inv.reserved, inv.failures, nil
}

func functionName(pkg, function string) string {
	return pkg + "." + function
}

func discoverPackages(root fs.FS) (builtinInventory, error) {
	inv := builtinInventory{
		packages: map[string]builtinPackage{},
		reserved: map[string]struct{}{},
	}
	owners := map[string]string{}
	manifests, err := fs.Glob(root, "*/plugin.json")
	if err != nil {
		return builtinInventory{}, err
	}
	for _, manifest := range manifests {
		name := path.Dir(manifest)
		inv.reserved[name] = struct{}{}
		files, err := fs.Sub(root, name)
		if err != nil {
			inv.failures = append(inv.failures, builtinFailure{name: name, err: err})
			continue
		}
		b, err := readFS(files)
		if err != nil {
			inv.failures = append(inv.failures, builtinFailure{name: name, err: err})
			continue
		}
		if b.Manifest.Name != name {
			return builtinInventory{}, errors.ErrConflict.New("Embedded manifest name differs from directory: " + name)
		}
		for _, key := range slices.Sorted(maps.Keys(b.Manifest.Tools)) {
			full := functionName(name, key)
			if owners[full] != "" {
				return builtinInventory{}, errors.ErrConflict.New("Duplicate embedded tool: " + full)
			}
		}
		res, err := bundleBackend(context.Background(), b)
		if err != nil {
			inv.failures = append(inv.failures, builtinFailure{name: name, err: err})
			continue
		}
		raw, err := sqltype.EncodeJSON(b.Manifest)
		if err != nil {
			inv.failures = append(inv.failures, builtinFailure{name: name, err: err})
			continue
		}
		for key := range b.Manifest.Tools {
			owners[functionName(name, key)] = name
		}
		digest := bundleDigest(b)
		row := model.PluginPackage{Name: name, Builtin: true, Origin: model.PluginOriginBuiltin, Epoch: "builtin", Enabled: true, Manifest: raw, Digest: digest}
		entry := &cachedBundle{
			key:            bundleCacheKey{name: name, epoch: row.Epoch, digest: digest},
			bundle:         b,
			digest:         digest,
			serverHandlers: res.serverHandlers,
		}
		if b.Manifest.UI.HasViews() {
			entry.hasUI = true
			entry.uiSnap, entry.uiSnapErr = uiSnapshotWithBackendDeps(b, res.deps)
		}
		inv.packages[name] = builtinPackage{row: row, bundle: b, codes: res.codes, cached: entry}
	}
	return inv, nil
}

func checkBuiltinFunctionConflicts(candidate model.PluginManifest, active map[string]builtinPackage) error {
	for _, other := range active {
		if full := candidate.ConflictingTool(other.bundle.Manifest); full != "" {
			return errors.ErrConflict.New("Tool name already registered: " + full)
		}
	}
	return nil
}

func invalidBuiltinTemplate(err error) bool {
	if err == nil || errors.Is(err, ErrTargetMissing) || errors.Is(err, errors.ErrConflict) {
		return false
	}
	if errors.Is(err, errors.ErrInvalidArgument) {
		return true
	}
	if failure, ok := stderrors.AsType[*model.LibraryError](err); ok {
		toolErr := failure.ToolError()
		return errors.Is(toolErr, errors.ErrInvalidArgument) || errors.Is(toolErr, errors.ErrContentTooLarge)
	}
	return false
}

func mergeBuiltinRow(embedded model.PluginPackage, persisted *model.PluginPackage, pool base.LibraryNodeID) model.PluginPackage {
	row := embedded
	row.Builtin = true
	row.Origin = model.PluginOriginBuiltin
	row.DevDirectory = ""
	row.Source = model.PluginSource{}
	if persisted != nil {
		row.Enabled = persisted.Enabled
		if persisted.Epoch != "" {
			row.Epoch = persisted.Epoch
		}
		if persisted.PoolNodeID != "" {
			row.PoolNodeID = persisted.PoolNodeID
		}
		row.CreatedAt = persisted.CreatedAt
		row.UpdatedAt = persisted.UpdatedAt
		row.UserConfig = persisted.UserConfig
		row.ApprovedBy = persisted.ApprovedBy
		row.ForkedFromJSON = persisted.ForkedFromJSON
		row.ApprovedCapabilitiesJSON = persisted.ApprovedCapabilitiesJSON
		row.AcceptedMountsJSON = persisted.AcceptedMountsJSON
		row.PinnedPagesJSON = persisted.PinnedPagesJSON
		row.SecretKeysJSON = persisted.SecretKeysJSON
		row.AutoUpdatePolicy = persisted.AutoUpdatePolicy
		row.VisibilityOverride = persisted.VisibilityOverride
	}
	if pool != "" {
		row.PoolNodeID = pool
	}
	return row
}

func mergeBuiltinTx(tx *db.LibraryTx, embedded model.PluginPackage) (model.PluginPackage, error) {
	var persisted *model.PluginPackage
	if existing, err := tx.PluginPackage(embedded.Name); err == nil {
		persisted = &existing
	} else if !errors.Is(err, errors.ErrNotFound) {
		return model.PluginPackage{}, err
	}
	pool, err := tx.PluginPool(embedded.Name)
	if err != nil {
		return model.PluginPackage{}, err
	}
	return mergeBuiltinRow(embedded, persisted, pool), nil
}

func (s *Service) packageRow(ctx context.Context, name string) (model.PluginPackage, error) {
	active, reserved, _, err := s.builtins()
	if err != nil {
		return model.PluginPackage{}, err
	}
	if embedded, ok := active[name]; ok {
		var row model.PluginPackage
		err := s.store.LibraryRead(ctx, func(tx *db.LibraryTx) error {
			var err error
			row, err = mergeBuiltinTx(tx, embedded.row)
			return err
		})
		return row, err
	}
	if _, isReserved := reserved[name]; isReserved {
		return model.PluginPackage{}, errors.ErrNotFound.New("Built-in plugin is unavailable: " + name)
	}
	return s.store.PluginPackage(ctx, name)
}

// packages merges executable sources; embedded code and manifests stay authoritative while persisted built-in lifecycle state survives restarts.
func (s *Service) packages(ctx context.Context) ([]model.PluginPackage, error) {
	active, reserved, _, err := s.builtins()
	if err != nil {
		return nil, err
	}
	persistedBuiltins := make(map[string]model.PluginPackage, len(active))
	out := make([]model.PluginPackage, 0, len(active))
	after := ""
	for {
		rows, err := s.store.PluginPackages(ctx, after, 100)
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			if _, isReserved := reserved[row.Name]; isReserved {
				if _, ok := active[row.Name]; ok {
					persistedBuiltins[row.Name] = row
				}
				continue
			}
			out = append(out, row)
		}
		if len(rows) < 100 {
			break
		}
		after = rows[len(rows)-1].Name
	}
	if len(active) > 0 {
		pools := make(map[string]base.LibraryNodeID, len(active))
		err := s.store.LibraryRead(ctx, func(tx *db.LibraryTx) error {
			for name := range active {
				pool, err := tx.PluginPool(name)
				if err != nil {
					return err
				}
				pools[name] = pool
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
		for name, embedded := range active {
			var persisted *model.PluginPackage
			if row, ok := persistedBuiltins[name]; ok {
				persisted = &row
			}
			out = append(out, mergeBuiltinRow(embedded.row, persisted, pools[name]))
		}
	}
	slices.SortFunc(out, func(a, b model.PluginPackage) int { return strings.Compare(a.Name, b.Name) })
	return out, nil
}

// Initialize publishes enabled built-in templates and searchable documents without installing code.
// Existing business schemas, rows, and persisted built-in lifecycle state remain untouched on restart and binary upgrade.
func (s *Service) Initialize(ctx context.Context) error {
	if s.directory != "" {
		if err := os.MkdirAll(s.directory, 0755); err != nil {
			return err
		}
		_ = os.Chmod(s.directory, 0755)
	}
	if err := s.recoverPackages(ctx); err != nil {
		return err
	}
	if err := s.cleanupRemovedBuiltins(ctx); err != nil {
		return err
	}
	if err := s.upgradeLegacyBoardPlugins(ctx); err != nil {
		return err
	}
	if err := s.reconcileDiskPackages(ctx, false); err != nil {
		return err
	}
	active, _, failures, err := s.builtins()
	if err != nil {
		return err
	}
	for _, failure := range failures {
		xlog.WithError(zerolog.Ctx(ctx).Warn(), failure.err).Str("package", failure.name).Msg("Skip invalid built-in plugin package")
		if err := s.store.LibraryWrite(ctx, func(w *db.LibraryTx) error {
			if err := w.DeletePluginAutomations(failure.name); err != nil {
				return err
			}
			return w.IndexPlugin(model.PluginPackage{Name: failure.name, Enabled: false}, model.PluginBundle{})
		}); err != nil {
			return err
		}
	}
	for _, name := range slices.Sorted(maps.Keys(active)) {
		row, err := s.packageRow(ctx, name)
		if err != nil {
			return err
		}
		b := active[name].bundle
		syncAndIndex := func(w *db.LibraryTx) error {
			persisted, lookupErr := w.PluginPackage(name)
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
			}
			if b.Manifest.HasAutomation() {
				if err := w.EnsureBuiltinPackage(row); err != nil {
					return err
				}
			} else if err := w.RefreshBuiltinPackage(row); err != nil {
				return err
			}
			if secretsChanged {
				if err := w.SavePluginSecretState(name, nextUserCfg, nextSecretKeys); err != nil {
					return err
				}
			}
			if _, err := syncPluginAutomationBundleTx(w, name, b, s.nowTime(), row.Enabled, false); err != nil {
				return err
			}
			return w.IndexPlugin(row, b)
		}
		if !row.Enabled || len(b.Manifest.Templates) == 0 {
			if err := s.store.LibraryWrite(ctx, syncAndIndex); err != nil {
				return err
			}
			continue
		}
		err = s.publishTemplates(ctx, b, row.PoolNodeID, false, func(tx *db.LibraryTx, pool base.LibraryNodeID) error {
			row.PoolNodeID = pool
			return syncAndIndex(tx)
		})
		if errors.Is(err, ErrTargetMissing) {
			err = s.store.LibraryWrite(ctx, syncAndIndex)
		}
		if err != nil {
			if invalidBuiltinTemplate(err) && ctx.Err() == nil {
				xlog.WithError(zerolog.Ctx(ctx).Warn(), err).Str("package", name).Msg("Skip built-in plugin with invalid template")
				s.quarantineBuiltin(name)
				if cleanErr := s.store.LibraryWrite(ctx, func(w *db.LibraryTx) error {
					if err := w.DeletePluginAutomations(name); err != nil {
						return err
					}
					return w.IndexPlugin(model.PluginPackage{Name: name, Enabled: false}, model.PluginBundle{})
				}); cleanErr != nil {
					return cleanErr
				}
				continue
			}
			return err
		}
	}
	return nil
}

// cleanupRemovedBuiltins removes retired built-in packages (such as "today") from legacy databases
// without affecting user-installed third-party packages of the same name.
func (s *Service) cleanupRemovedBuiltins(ctx context.Context) error {
	return s.store.LibraryWrite(ctx, func(w *db.LibraryTx) error {
		existing, err := w.PluginPackage("today")
		if err != nil {
			if !errors.Is(err, errors.ErrNotFound) {
				return err
			}
			return w.DeletePluginBindings("today")
		}
		if !s.isLegacyBuiltinRow(existing) {
			return nil
		}
		if _, err := w.RemovePlugin("today"); err != nil {
			return err
		}
		return w.DeletePluginBindings("today")
	})
}

func (s *Service) isLegacyBuiltinRow(row model.PluginPackage) bool {
	if row.Origin != "" && row.Origin != model.PluginOriginBuiltin {
		return false
	}
	if row.DevDirectory != "" || row.Source.Spec != "" {
		return false
	}
	if s.directory != "" {
		if _, err := os.Stat(filepath.Join(s.directory, row.Name, "plugin.json")); err == nil {
			return false
		}
	}
	return true
}

const (
	catalogSurface = "catalog"
	actionSurface  = "action"
	viewSurface    = "view"
)

func callable(m model.PluginManifest, name, surface string) bool {
	switch surface {
	case viewSurface:
		return m.HasServer()
	case catalogSurface, actionSurface:
		_, exists := m.Tools[name]
		return exists
	default:
		return false
	}
}

func (s *Service) reservedPackage(name string) error {
	_, reserved, _, err := s.builtins()
	if err != nil {
		return err
	}
	if _, isReserved := reserved[name]; isReserved {
		return errors.ErrPermissionDenied.New("Built-in packages cannot be installed, updated or uninstalled")
	}
	return nil
}
