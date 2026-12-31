package plugin

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
	stderrors "errors"
	"io/fs"
	"maps"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/rs/zerolog"
	"golang.org/x/sync/singleflight"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/base/event"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/pluginview"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
	morningtool "github.com/vibeidle/morning/internal/morning/tool"
	runtime "github.com/vibeidle/morning/internal/script"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/id"
	"github.com/vibeidle/morning/pkg/xlog"
)

// Catalog resolves existing capabilities under the caller's actual authority.
type Catalog interface {
	RuntimeContext(context.Context) (context.Context, morningtool.Access, error)
	Resolve(context.Context, string) (agenttool.ResolvedTool, error)
	Call(context.Context, string, string, jsontext.Value) (string, error)
	CheckCall(context.Context, string, bool) error
}

// Runtime runs installed code through the same engine and host-call boundary as execute.
type Runtime interface {
	Run(context.Context, runtime.Request) (runtime.Result, error)
}

// Workspace owns template publication and persisted write receipts.
type Workspace interface {
	Receipt(context.Context, string) (model.WorkspaceWriteResult, error)
	InstallTemplates(context.Context, model.WorkspaceTarget, map[string]jsontext.Value, bool, func(*db.WorkspaceTx, base.WorkspaceNodeID) (map[string]base.WorkspaceNodeID, error), func(*db.WorkspaceTx, base.WorkspaceNodeID, map[string]model.WorkspaceNode) error) error
}

// Publisher publishes persisted plugin lifecycle notifications; without injection, no events are emitted.
type Publisher interface {
	Publish(context.Context, event.Event) (event.PublishResult, error)
}

// Service keeps lifecycle transitions and call acceptance ordered; execution holds no lifecycle lock.
type Service struct {
	admissions          RunAdmissions
	publisher           Publisher
	botStopCascade      func(context.Context, []db.BotDisableTxResult)
	store               *db.Store
	catalog             Catalog
	runtime             Runtime
	workspace           Workspace
	mu                  sync.Mutex
	active              map[string]map[string]*activeCall
	jobs                map[string]map[string]*execJob
	services            map[string]map[string]*managedService
	channelSocketAddr   func() string
	serviceBackoff      time.Duration
	serviceMaxBackoff   time.Duration
	serviceStableWindow time.Duration
	serviceMaxCrashes   int
	closed              bool
	jobGrace            time.Duration
	transitions         sync.Mutex
	updating            map[string]chan struct{}
	directory           string
	bundles             map[string]*cachedBundle
	cacheGen            uint64
	statMeta            func(os.FileInfo) (int64, uint64, bool)
	devReloadFlights    singleflight.Group
	codeMu              sync.Mutex
	compiled            map[string]compiledPackage
	documents           *pluginview.Cache
	viewBuildSem        chan struct{}
	viewFlights         singleflight.Group
	viewBundleFn        func(context.Context, pluginview.Snapshot) (*pluginview.PreparedDocument, error)
	sources             sourceResolver
	checkGate           chan struct{}
	checkMu             sync.RWMutex
	checks              map[string]sourceCheck
	stopChecks          context.CancelFunc
	checksDone          chan struct{}
	hookStats           map[string]map[string]hookStat
	viewPostMu          sync.Mutex
	viewPosts           map[string][]time.Time
	eventEmitMu         sync.Mutex
	eventEmits          map[string][]time.Time
	httpRecordMu        sync.Mutex
	httpRecords         map[string]*pluginHTTPRing
	httpFetchTransport  http.RoundTripper
	httpTransportMu     sync.Mutex
	sharedHTTPTr        *http.Transport
	kv                  KVService
	now                 func() time.Time
	builtinMu           sync.Mutex
	builtinFS           fs.FS
	builtinLoaded       bool
	builtinsInv         builtinInventory
	builtinErr          error
	quarantined         map[string]struct{}
	autoApprove         bool
	catalogMu           sync.Mutex
	catalogSource       string
	defaultCatalogURLs  []string
	catalogGen          uint64
	catalogCache        *catalogCacheEntry
	catalogCacheTTL     time.Duration
	catalogFlights      singleflight.Group
	logMu               sync.Mutex
	pluginLogs          map[string]*pluginLogRing
	packageLocks        map[string]chan struct{}
	lastGoodUI          map[string]lastGoodUIEntry
	viewErrors          map[string]string
	watched             map[string]*watchedPackage
	stopWatch           context.CancelFunc
	watchDone           chan struct{}
	watchInterval       time.Duration
	watchDebounce       time.Duration
	reconcileEvery      time.Duration
	warnMu              sync.Mutex
	discoveryWarns      map[string]string
}

func New(store *db.Store, c Catalog, r Runtime, w Workspace, directory string) *Service {
	return &Service{
		store:           store,
		catalog:         c,
		runtime:         r,
		workspace:       w,
		directory:       directory,
		bundles:         map[string]*cachedBundle{},
		compiled:        map[string]compiledPackage{},
		updating:        map[string]chan struct{}{},
		active:          map[string]map[string]*activeCall{},
		documents:       pluginview.NewCache(viewCacheEntries, viewCacheBytes),
		viewBuildSem:    make(chan struct{}, maxConcurrentViewBuilds),
		jobs:            map[string]map[string]*execJob{},
		services:        map[string]map[string]*managedService{},
		jobGrace:        5 * time.Second,
		checkGate:       make(chan struct{}, 1),
		viewPosts:       map[string][]time.Time{},
		eventEmits:      map[string][]time.Time{},
		httpRecords:     map[string]*pluginHTTPRing{},
		now:             time.Now,
		catalogCacheTTL: defaultCatalogCacheTTL,
		packageLocks:    map[string]chan struct{}{},
		lastGoodUI:      map[string]lastGoodUIEntry{},
		viewErrors:      map[string]string{},
		watched:         map[string]*watchedPackage{},
		discoveryWarns:  map[string]string{},
	}
}

// SetPublisher connects the event hub for plugin.changed notifications.
func (s *Service) SetPublisher(p Publisher) { s.publisher = p }

// SetBotStopCascade wires the bot service's post-commit stop cascade so plugin disable/rollback/uninstall
// terminates in-flight runs, pending actions, and outbox dispatches for suspended/removed plugin bots.
func (s *Service) SetBotStopCascade(fn func(context.Context, []db.BotDisableTxResult)) {
	s.botStopCascade = fn
}

func (s *Service) finishBotStopCascade(ctx context.Context, stops []db.BotDisableTxResult) {
	if s.botStopCascade == nil || len(stops) == 0 {
		return
	}
	s.botStopCascade(ctx, stops)
}

func (s *Service) publishChanged(ctx context.Context, payload model.PluginChanged, visibility string, at time.Time) {
	if s.publisher == nil {
		return
	}
	if visibility == "" {
		visibility = model.PluginVisibilityAdmin
	}
	data, err := json.Marshal(payload, base.LocalTimes)
	if err != nil {
		xlog.WithError(zerolog.Ctx(ctx).Warn().Str("plugin", payload.Name), err).Msg("Plugin change event encoding failed")
		return
	}
	if _, err := s.publisher.Publish(context.WithoutCancel(ctx), event.Event{Type: event.PluginChanged, Time: at, Data: jsontext.Value(data), Visibility: visibility}); err != nil {
		xlog.WithError(zerolog.Ctx(ctx).Warn().Str("plugin", payload.Name), err).Msg("Plugin change event publish failed")
	}
}

func (s *Service) publishConfigChanged(ctx context.Context, name, visibility string, at time.Time) {
	if s.publisher == nil {
		return
	}
	if visibility == "" {
		visibility = model.PluginVisibilityAdmin
	}
	data, err := json.Marshal(struct {
		Name string `json:"name"`
	}{Name: name})
	if err != nil {
		xlog.WithError(zerolog.Ctx(ctx).Warn().Str("plugin", name), err).Msg("Plugin config change event encoding failed")
		return
	}
	if _, err := s.publisher.Publish(context.WithoutCancel(ctx), event.Event{Type: event.PluginConfigChanged, Time: at, Data: jsontext.Value(data), Visibility: visibility}); err != nil {
		xlog.WithError(zerolog.Ctx(ctx).Warn().Str("plugin", name), err).Msg("Plugin config change event publish failed")
	}
}

var ErrTargetMissing = model.ErrTargetMissing

func missingTarget(err error) error {
	if failure, ok := stderrors.AsType[*model.WorkspaceError](err); ok && failure.Code == "not_found" && failure.FieldPath == "" {
		return ErrTargetMissing
	}
	return err
}

func (s *Service) manager(ctx context.Context) (context.Context, error) {
	ctx, a, err := s.adminContext(ctx)
	if err != nil {
		return ctx, err
	}
	if !a.Management {
		return ctx, errors.ErrPermissionDenied
	}
	return ctx, nil
}

func (s *Service) adminContext(ctx context.Context) (context.Context, morningtool.Access, error) {
	ctx, access, err := s.catalog.RuntimeContext(ctx)
	if err == nil && !auth.FromContext(ctx).IsAdmin() {
		err = errors.ErrPermissionDenied
	}
	return ctx, access, err
}

type functionEntry struct{ name, surface string }

// splitCallableName splits a fully qualified plugin tool name.
// A2: Only when allowRule is true (automation actionSurface) does it recognize the internal "rule:<key>" prefix,
// without ever relaxing id.ValidPackageKey so Agent search/call, HTTP /call, and run.start can never resolve it.
func splitCallableName(name string, allowRule bool) (pkg, key string, isRule bool, ok bool) {
	pkg, key, ok = strings.Cut(name, ".")
	if !ok || !id.ValidPackageName(pkg) {
		return "", "", false, false
	}
	if allowRule {
		if rk, hasRule := strings.CutPrefix(key, "rule:"); hasRule {
			if !uiIDPattern.MatchString(rk) {
				return "", "", false, false
			}
			return pkg, rk, true, true
		}
	}
	if !id.ValidPackageKey(key) {
		return "", "", false, false
	}
	return pkg, key, false, true
}

func (s *Service) functionOwner(ctx context.Context, entry functionEntry) (string, string, error) {
	pkg, key, isRule, ok := splitCallableName(entry.name, entry.surface == actionSurface)
	if !ok {
		return "", "", errors.ErrNotFound.New("Installed tool not found: " + entry.name)
	}
	admitted, err := s.admitCall(ctx, pkg, false)
	if err != nil {
		return "", "", err
	}
	defer admitted.release()
	row, err := s.packageRow(admitted.ctx, pkg)
	if errors.Is(err, errors.ErrNotFound) {
		return "", "", errors.ErrNotFound.New("Installed tool not found: " + entry.name)
	}
	if err != nil {
		return "", "", admittedCause(admitted.ctx, err)
	}
	manifest, err := row.Manifest.Decode[model.PluginManifest]()
	if err != nil {
		return "", "", err
	}
	hasEntry := func(m model.PluginManifest) bool {
		if isRule {
			r, found := findManifestAutomationRule(m, key)
			return found && r.Action.Kind == "script"
		}
		_, found := m.Tools[key]
		return found
	}
	if hasEntry(manifest) {
		return pkg, key, nil
	}
	if row.Enabled && row.IsLiveDirectory() {
		manifest, err := readManifest(s.packageDirectory(row))
		if err != nil {
			return "", "", s.devReadError(admitted.ctx, row, entry, err)
		}
		if hasEntry(manifest) {
			return pkg, key, nil
		}
	}
	return "", "", errors.ErrNotFound.New("Installed tool not found: " + entry.name)
}

func (s *Service) bundle(ctx context.Context, name string, entry functionEntry) (model.PluginPackage, model.PluginBundle, error) {
	row, cached, err := s.bundleEntry(ctx, name, entry)
	if err != nil {
		return row, model.PluginBundle{}, err
	}
	return row, cached.bundle, nil
}

func (s *Service) bundleEntry(ctx context.Context, name string, entry functionEntry) (model.PluginPackage, *cachedBundle, error) {
	admitted, err := s.admitCall(ctx, name, false)
	if err != nil {
		return model.PluginPackage{}, nil, err
	}
	defer admitted.release()
	return s.loadBundleEntry(admitted.ctx, name, entry, admitted.cached, admitted.gen)
}

func (s *Service) bundleEntryReadOnly(ctx context.Context, name string) (model.PluginPackage, model.PluginManifest, error) {
	row, err := s.packageRow(ctx, name)
	if err != nil {
		return row, model.PluginManifest{}, err
	}
	if !row.Enabled {
		return row, model.PluginManifest{}, errors.ErrUnavailable.New("Plugin is disabled")
	}
	if row.Builtin {
		builtins, _, _, bErr := s.builtins()
		if bErr != nil {
			return row, model.PluginManifest{}, bErr
		}
		embedded, ok := builtins[row.Name]
		if !ok {
			return row, model.PluginManifest{}, errors.ErrNotFound.New("Built-in plugin not found: " + row.Name)
		}
		return row, embedded.cached.bundle.Manifest, nil
	}
	manifest, err := row.Manifest.Decode[model.PluginManifest]()
	if err != nil {
		return row, model.PluginManifest{}, err
	}
	return row, manifest, nil
}

func (s *Service) loadBundleEntry(ctx context.Context, name string, entry functionEntry, hint *cachedBundle, gen uint64) (model.PluginPackage, *cachedBundle, error) {
	row, err := s.packageRow(ctx, name)
	if err != nil {
		return row, nil, admittedCause(ctx, err)
	}
	if !row.Enabled {
		return row, nil, errors.ErrUnavailable.New("Plugin is disabled")
	}
	row, cached, err := s.acceptedBundleEntry(ctx, row, entry, hint, gen)
	if err != nil {
		return row, nil, admittedCause(ctx, err)
	}
	return row, cached, nil
}

func (s *Service) acceptedBundleEntry(ctx context.Context, row model.PluginPackage, entry functionEntry, hint *cachedBundle, gen uint64) (model.PluginPackage, *cachedBundle, error) {
	row, cached, err := s.refreshBundleEntry(ctx, row, false, hint, gen)
	if err != nil && row.IsLiveDirectory() && !errors.Is(err, ErrApprovalRequired) {
		err = s.devReadError(ctx, row, entry, err)
	}
	return row, cached, err
}

func (s *Service) refreshBundleEntry(ctx context.Context, row model.PluginPackage, forPrompt bool, hint *cachedBundle, gen uint64) (model.PluginPackage, *cachedBundle, error) {
	cached, hit, err := s.acquireBundle(row, hint, gen)
	if err == nil && !hit && row.IsLiveDirectory() && cached.digest != row.Digest {
		row, cached, err = s.reloadDevPackage(ctx, row)
	}
	if err != nil {
		if forPrompt && (errors.Is(err, errBundleDigestMismatch) || errors.Is(err, ErrApprovalRequired) || invalidDeclaration(err)) {
			return row, nil, ctx.Err()
		}
		return row, nil, err
	}
	return row, cached, nil
}

func packageRequiresPool(row model.PluginPackage, manifest model.PluginManifest) bool {
	return len(manifest.Templates) > 0 || row.PoolNodeID != ""
}

func (s *Service) current(ctx context.Context, snapshot model.PluginSnapshot) error {
	_, _, err := s.currentState(ctx, snapshot)
	return err
}

func (s *Service) currentState(ctx context.Context, snapshot model.PluginSnapshot) (model.PluginPackage, model.PluginManifest, error) {
	row, manifest, err := s.currentPackage(ctx, snapshot.Package, snapshot.Epoch, snapshot.Surface)
	if err != nil {
		return model.PluginPackage{}, model.PluginManifest{}, err
	}
	if _, err := callableTool(manifest, snapshot); err != nil {
		return model.PluginPackage{}, model.PluginManifest{}, err
	}
	return row, manifest, nil
}

func acceptedToolForCached(manifest model.PluginManifest, cached *cachedBundle, snapshot model.PluginSnapshot) (model.PluginTool, error) {
	if snapshot.ServerHandler != "" {
		if cached == nil || !manifest.HasServer() {
			return model.PluginTool{}, errors.ErrNotFound.New("ui.server handler is no longer available")
		}
		if cached.serverHandlersErr != nil {
			return model.PluginTool{}, cached.serverHandlersErr
		}
		h, ok := cached.serverHandlers[snapshot.ServerHandler]
		if !ok {
			return model.PluginTool{}, errors.ErrNotFound.New("ui.server handler is no longer exported: " + snapshot.ServerHandler)
		}
		return serverHandlerTool(manifest.UI.Server.Entry, h), nil
	}
	return acceptedTool(manifest, snapshot)
}

func acceptedTool(manifest model.PluginManifest, snapshot model.PluginSnapshot) (model.PluginTool, error) {
	tool, err := callableTool(manifest, snapshot)
	if err != nil {
		return tool, err
	}
	if snapshot.RuleKey != "" {
		return tool, nil
	}
	return workspaceTool(tool)
}

func callableTool(manifest model.PluginManifest, snapshot model.PluginSnapshot) (model.PluginTool, error) {
	if manifest.Name != snapshot.Package {
		return model.PluginTool{}, errors.ErrInvalidArgument
	}
	if snapshot.RuleKey != "" {
		if snapshot.Surface != actionSurface {
			return model.PluginTool{}, errors.ErrNotFound.New("Plugin script rule is only callable by automations")
		}
		r, ok := findManifestAutomationRule(manifest, snapshot.RuleKey)
		if !ok || r.Action.Kind != "script" {
			return model.PluginTool{}, errors.ErrNotFound.New("Plugin script rule is no longer declared: " + snapshot.RuleKey)
		}
		return model.PluginTool{
			Description: r.Name,
			Script:      r.Action.Script,
			InputSchema: jsontext.Value(`{"type":"object"}`),
			Coalesce:    r.Coalesce,
		}, nil
	}
	local, ok := strings.CutPrefix(snapshot.Name, snapshot.Package+".")
	if !ok {
		return model.PluginTool{}, errors.ErrInvalidArgument
	}
	if !callable(manifest, local, snapshot.Surface) {
		return model.PluginTool{}, errors.ErrNotFound.New("Installed tool is no longer callable")
	}
	return manifest.Tools[local], nil
}

// currentManifest rereads dev declarations from disk; accepting a snapshot does not freeze their authority.
func (s *Service) currentManifest(ctx context.Context, name, epoch string) (model.PluginManifest, error) {
	_, manifest, err := s.currentPackage(ctx, name, epoch, "")
	return manifest, err
}

// checkActiveEpoch verifies that the package remains enabled under the accepted epoch without re-reading disk plugin.json.
func (s *Service) checkActiveEpoch(ctx context.Context, name, epoch, surface string) error {
	if err := context.Cause(ctx); err != nil {
		return err
	}
	ctx, _, _, err := s.runtimeAccessContext(ctx, surface)
	if err != nil {
		return err
	}
	row, err := s.packageRow(ctx, name)
	if err != nil {
		return err
	}
	if !row.Enabled || row.Epoch != epoch {
		return errors.ErrUnavailable.New("Accepted plugin lifecycle is no longer active")
	}
	return nil
}

func (s *Service) currentPackage(ctx context.Context, name, epoch, surface string) (model.PluginPackage, model.PluginManifest, error) {
	var manifest model.PluginManifest
	if err := context.Cause(ctx); err != nil {
		return model.PluginPackage{}, manifest, err
	}
	ctx, _, _, err := s.runtimeAccessContext(ctx, surface)
	if err != nil {
		return model.PluginPackage{}, manifest, err
	}
	admitted, err := s.admitCall(ctx, name, false)
	if err != nil {
		return model.PluginPackage{}, manifest, err
	}
	defer admitted.release()
	row, err := s.packageRow(admitted.ctx, name)
	if err != nil {
		return model.PluginPackage{}, manifest, admittedCause(admitted.ctx, err)
	}
	if !row.Enabled || row.Epoch != epoch {
		return model.PluginPackage{}, manifest, errors.ErrUnavailable.New("Accepted plugin lifecycle is no longer active")
	}
	if row.IsLiveDirectory() {
		manifest, err = readManifest(s.packageDirectory(row))
		if err != nil {
			return model.PluginPackage{}, manifest, admittedCause(admitted.ctx, err)
		}
		if manifest.Name != name {
			return model.PluginPackage{}, manifest, errors.ErrConflict.New("Dev package identity changed")
		}
		return row, manifest, nil
	}
	manifest, err = row.Manifest.Decode[model.PluginManifest]()
	return row, manifest, err
}

// Resolve selects declarations; execution reloads the current installed code.
func (s *Service) Resolve(ctx context.Context, name string) (agenttool.ResolvedTool, error) {
	selected, _, err := s.resolveBundle(ctx, name, catalogSurface)
	return selected, err
}

func (s *Service) promptBundleEntry(ctx context.Context, name string) (model.PluginPackage, *cachedBundle, error) {
	for range 3 {
		row, cached, err := func() (model.PluginPackage, *cachedBundle, error) {
			admitted, err := s.admitCall(ctx, name, false)
			if err != nil {
				return model.PluginPackage{}, nil, err
			}
			defer admitted.release()
			row, err := s.packageRow(admitted.ctx, name)
			if err != nil {
				return row, nil, admittedCause(admitted.ctx, err)
			}
			if !row.Enabled {
				return row, nil, nil
			}
			row, cached, err := s.refreshBundleEntry(admitted.ctx, row, true, admitted.cached, admitted.gen)
			if err != nil {
				return row, nil, admittedCause(admitted.ctx, err)
			}
			if cause := context.Cause(admitted.ctx); cause != nil {
				return row, nil, cause
			}
			return row, cached, nil
		}()
		if errors.Is(err, errUpdated) && ctx.Err() == nil {
			continue
		}
		if errors.Is(err, errors.ErrNotFound) {
			return model.PluginPackage{}, nil, nil
		}
		return row, cached, err
	}
	return model.PluginPackage{}, nil, errUpdated
}

// resolveBundle keeps metadata projections tied to the authorized tool snapshot.
func (s *Service) resolveBundle(ctx context.Context, name string, surface string) (agenttool.ResolvedTool, model.PluginBundle, error) {
	ctx, access, err := s.adminContext(ctx)
	if err != nil {
		return agenttool.ResolvedTool{}, model.PluginBundle{}, err
	}
	entry := functionEntry{name, surface}
	pkg, key, isRule, ok := splitCallableName(name, surface == actionSurface)
	if !ok {
		return agenttool.ResolvedTool{}, model.PluginBundle{}, errors.ErrNotFound.New("Installed tool not found: " + name)
	}
	admitted, err := s.admitCall(ctx, pkg, false)
	if err != nil {
		return agenttool.ResolvedTool{}, model.PluginBundle{}, err
	}
	defer admitted.release()
	row, err := s.packageRow(admitted.ctx, pkg)
	if errors.Is(err, errors.ErrNotFound) {
		return agenttool.ResolvedTool{}, model.PluginBundle{}, errors.ErrNotFound.New("Installed tool not found: " + name)
	}
	if err != nil {
		return agenttool.ResolvedTool{}, model.PluginBundle{}, admittedCause(admitted.ctx, err)
	}
	manifest, err := row.Manifest.Decode[model.PluginManifest]()
	if err != nil {
		return agenttool.ResolvedTool{}, model.PluginBundle{}, err
	}
	hasTarget := func(m model.PluginManifest) bool {
		if isRule {
			r, found := findManifestAutomationRule(m, key)
			return found && r.Action.Kind == "script"
		}
		t, found := m.Tools[key]
		if !found {
			return false
		}
		if surface == catalogSurface && !t.IsAgentVisible() && isAgentRestrictedToolCaller(ctx, access, pkg) {
			return false
		}
		return true
	}
	inStored := hasTarget(manifest)
	if !row.Enabled {
		if !inStored {
			return agenttool.ResolvedTool{}, model.PluginBundle{}, errors.ErrNotFound.New("Installed tool not found: " + name)
		}
		return agenttool.ResolvedTool{}, model.PluginBundle{}, errors.ErrUnavailable.New("Plugin is disabled")
	}
	if !inStored {
		if !row.IsLiveDirectory() {
			return agenttool.ResolvedTool{}, model.PluginBundle{}, errors.ErrNotFound.New("Installed tool not found: " + name)
		}
		liveManifest, err := readManifest(s.packageDirectory(row))
		if err != nil {
			return agenttool.ResolvedTool{}, model.PluginBundle{}, s.devReadError(admitted.ctx, row, entry, err)
		}
		if !hasTarget(liveManifest) {
			return agenttool.ResolvedTool{}, model.PluginBundle{}, errors.ErrNotFound.New("Installed tool not found: " + name)
		}
	}
	row, cached, err := s.acceptedBundleEntry(admitted.ctx, row, entry, admitted.cached, admitted.gen)
	if err != nil {
		return agenttool.ResolvedTool{}, model.PluginBundle{}, admittedCause(admitted.ctx, err)
	}
	selected, err := resolvedDeclaration(access, row, cached.bundle.Manifest, cached.digest, key, isRule, surface)
	return selected, cached.bundle, err
}

func resolvedDeclaration(access morningtool.Access, row model.PluginPackage, manifest model.PluginManifest, bundleDigest, key string, isRule bool, surface string) (agenttool.ResolvedTool, error) {
	name := functionName(row.Name, key)
	ruleKey := ""
	if isRule {
		name = ruleToolName(row.Name, key)
		ruleKey = key
	}
	var userConfigDigest string
	if rawCfg := row.UserConfig.Bytes(); len(rawCfg) > 0 {
		sum := sha256.Sum256(rawCfg)
		userConfigDigest = hex.EncodeToString(sum[:])
	}
	snapshot := model.PluginSnapshot{
		Package:          row.Name,
		PackageVersion:   manifest.Version,
		Epoch:            row.Epoch,
		BundleDigest:     cmp.Or(bundleDigest, row.Digest),
		UserConfigDigest: userConfigDigest,
		Name:             name,
		RuleKey:          ruleKey,
		Surface:          surface,
		Config:           jsontext.Value("{}"),
	}
	t, err := acceptedTool(manifest, snapshot)
	if err != nil {
		return agenttool.ResolvedTool{}, err
	}
	snapshot.Tool = t
	snapshot.Pool.NodeID = row.PoolNodeID
	raw, err := json.Marshal(snapshot)
	if err != nil {
		return agenttool.ResolvedTool{}, err
	}
	selected := agenttool.ResolvedTool{ID: name, DefinitionID: "plugin", Name: key, Description: t.Description, InputSchema: t.InputSchema, ReadOnly: t.ReadOnly, Config: raw}
	if access.ChatSessionID != "" && !isRule {
		selected = chatDeclaration(selected, t)
	}
	return selected, nil
}

// CatalogDeclarations projects enabled agent-visible tools for explicit discovery or the implicit Chat prompt.
func (s *Service) CatalogDeclarations(ctx context.Context, forPrompt bool) ([]model.CatalogTool, error) {
	out := []model.CatalogTool{}
	ctx, access, err := s.adminContext(ctx)
	if !forPrompt && errors.Is(err, errors.ErrPermissionDenied) {
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	rows, err := s.packages(ctx)
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		if !row.Enabled {
			continue
		}
		var cached *cachedBundle
		if forPrompt {
			row, cached, err = s.promptBundleEntry(ctx, row.Name)
		} else {
			row, cached, err = s.bundleEntry(ctx, row.Name, functionEntry{surface: catalogSurface})
			if errors.Is(err, errors.ErrPermissionDenied) || errors.Is(err, errors.ErrNotFound) || errors.Is(err, errors.ErrUnavailable) {
				continue
			}
		}
		if err != nil {
			return nil, err
		}
		if cached == nil {
			continue
		}
		b := cached.bundle
		for _, name := range slices.Sorted(maps.Keys(b.Manifest.Tools)) {
			tool := b.Manifest.Tools[name]
			if !tool.IsAgentVisible() || forPrompt && tool.ChatEntry == "" {
				continue
			}
			resolved, err := resolvedDeclaration(access, row, b.Manifest, row.Digest, name, false, catalogSurface)
			if err != nil {
				if forPrompt || errors.Is(err, errors.ErrPermissionDenied) || errors.Is(err, errors.ErrUnavailable) || errors.Is(err, errors.ErrNotFound) {
					continue
				}
				return nil, err
			}
			out = append(out, model.CatalogTool{
				Name:         resolved.ID,
				Source:       row.Name,
				Builtin:      row.Builtin,
				Domain:       row.Name,
				Description:  resolved.Description,
				InputKind:    "json",
				InputSchema:  slices.Clone(resolved.ModelParameters()),
				ReadOnly:     resolved.ReadOnly,
				OutputSchema: slices.Clone(tool.OutputSchema),
				ChatEntry:    tool.ChatEntry,
				OutputKind:   cmp.Or(tool.OutputKind, "value"),
			})
		}
	}
	return out, ctx.Err()
}

// EnabledSkills returns all Skills declared by currently enabled plugin packages, sorted by canonical SkillID.
func (s *Service) EnabledSkills(ctx context.Context) ([]model.Skill, error) {
	rows, err := s.packages(ctx)
	if err != nil {
		return nil, err
	}
	out := []model.Skill{}
	for _, row := range rows {
		if !row.Enabled {
			continue
		}
		loaded, cached, err := s.promptBundleEntry(ctx, row.Name)
		if err != nil {
			if errors.Is(err, errors.ErrPermissionDenied) || errors.Is(err, errors.ErrNotFound) || errors.Is(err, errors.ErrUnavailable) {
				continue
			}
			return nil, err
		}
		if cached == nil || !loaded.Enabled {
			continue
		}
		out = append(out, skillsFromBundle(loaded.Name, cached.bundle)...)
	}
	slices.SortFunc(out, func(a, b model.Skill) int { return cmp.Compare(a.ID, b.ID) })
	return out, ctx.Err()
}

// AllPluginSkills returns all Skills declared by registered plugin packages (including disabled plugins),
// used by M3 Skill Detach so users can detach skills even when the owning plugin is disabled.
func (s *Service) AllPluginSkills(ctx context.Context) ([]model.Skill, error) {
	rows, err := s.packages(ctx)
	if err != nil {
		return nil, err
	}
	out := []model.Skill{}
	for _, row := range rows {
		var b model.PluginBundle
		if row.Enabled {
			loaded, cached, err := s.promptBundleEntry(ctx, row.Name)
			if err == nil && cached != nil {
				b = cached.bundle
				row = loaded
			} else if rawB, rawErr := s.readBundleRaw(row); rawErr == nil {
				b = rawB
			} else {
				continue
			}
		} else {
			rawB, rawErr := s.readBundleRaw(row)
			if rawErr != nil {
				continue
			}
			b = rawB
		}
		out = append(out, skillsFromBundle(row.Name, b)...)
	}
	slices.SortFunc(out, func(a, b model.Skill) int { return cmp.Compare(a.ID, b.ID) })
	return out, ctx.Err()
}

func skillsFromBundle(pkgName string, b model.PluginBundle) []model.Skill {
	if len(b.Manifest.Skills) == 0 {
		return nil
	}
	out := make([]model.Skill, 0, len(b.Manifest.Skills))
	for _, sk := range b.Manifest.Skills {
		data, ok := b.Files[sk.File]
		if !ok {
			continue
		}
		out = append(out, model.Skill{
			ID:          base.SkillID(pkgName + "." + sk.ID),
			Name:        sk.Name,
			Description: sk.Description,
			Content:     string(data),
			Source:      model.SkillSourcePlugin,
			Origin:      pkgName,
			OriginID:    pkgName,
			ReadOnly:    true,
		})
	}
	return out
}

func invalidDeclaration(err error) bool {
	if failure, ok := model.WorkspacePublicError(err).(*model.WorkspaceError); ok {
		err = failure.ToolError()
		if errors.Is(err, errors.ErrNotFound) {
			return true
		}
	}
	return errors.Is(err, errors.ErrInvalidArgument) || errors.Is(err, errors.ErrConflict) || errors.Is(err, errors.ErrContentTooLarge) || errors.Is(err, errors.ErrResourceExhausted)
}

type packageKey struct{}

// Asset reads only the current invocation's own package assets and never returns credentials.
func (s *Service) Asset(ctx context.Context, pkg, path string) ([]byte, error) {
	snapshot, ok := ctx.Value(packageKey{}).(model.PluginSnapshot)
	if !ok || snapshot.Package != pkg {
		return nil, errors.ErrPermissionDenied
	}
	if snapshot.ServerHandler == "" {
		if err := s.current(ctx, snapshot); err != nil {
			return nil, err
		}
	}
	if !validPath(path) {
		return nil, errors.ErrInvalidArgument
	}
	_, b, err := s.bundle(ctx, pkg, functionEntry{snapshot.Name, snapshot.Surface})
	if err != nil {
		return nil, err
	}
	data, ok := b.Files[path]
	if !ok {
		return nil, errors.ErrNotFound
	}
	return slices.Clone(data), nil
}

// Documents offers declared documentation under tool-lookup authority, or disabled metadata to administrators.
func (s *Service) Documents(ctx context.Context, pkg string) ([]model.PluginDocument, error) {
	b, err := s.authorizedDocumentBundle(ctx, pkg)
	if err != nil {
		return nil, err
	}
	return b.Documents(), nil
}

// DisplayDocuments offers declared documentation plus auto-recognized root README.<locale>.md files for UI display.
func (s *Service) DisplayDocuments(ctx context.Context, pkg string) ([]model.PluginDocument, error) {
	b, err := s.authorizedDocumentBundle(ctx, pkg)
	if err != nil {
		return nil, err
	}
	return b.DisplayDocuments(), nil
}

func (s *Service) authorizedDocumentBundle(ctx context.Context, pkg string) (model.PluginBundle, error) {
	ctx, _, err := s.adminContext(ctx)
	if err != nil {
		return model.PluginBundle{}, err
	}
	admitted, err := s.admitCall(ctx, pkg, false)
	if err != nil {
		return model.PluginBundle{}, err
	}
	defer admitted.release()
	row, err := s.packageRow(admitted.ctx, pkg)
	if err != nil {
		return model.PluginBundle{}, admittedCause(admitted.ctx, err)
	}
	if !row.Enabled {
		if _, err := s.manager(admitted.ctx); err != nil {
			return model.PluginBundle{}, err
		}
		b, err := s.readBundle(row)
		if err != nil {
			return model.PluginBundle{}, err
		}
		return b, nil
	}
	b, _, err := s.documentBundle(admitted.ctx, pkg)
	if err != nil {
		return model.PluginBundle{}, admittedCause(admitted.ctx, err)
	}
	return b, nil
}

// ManagementList exposes installed declarations to administrators without granting execution.
func (s *Service) ManagementList(ctx context.Context) ([]model.PluginSummary, error) {
	ctx, err := s.manager(ctx)
	if err != nil {
		return nil, err
	}
	_ = s.reconcileDiskPackages(ctx, true)

	rows, err := s.packages(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]model.PluginSummary, 0, len(rows))
	names := make([]string, 0, len(rows))
	for _, row := range rows {
		item, err := s.buildPluginSummary(ctx, row)
		if err != nil {
			return nil, err
		}
		names = append(names, row.Name)
		out = append(out, item)
	}
	if len(names) > 0 {
		var templatesByPkg map[string][]model.PluginTemplateBinding
		err = s.store.WorkspaceRead(ctx, func(tx *db.WorkspaceTx) error {
			var err error
			templatesByPkg, err = tx.PluginTemplatesByPackages(names)
			return err
		})
		if err != nil {
			return nil, err
		}
		inUseMap := s.inUseByPackages(ctx, rows, out, templatesByPkg)
		for i := range out {
			out[i].TemplateBindings = templatesByPkg[out[i].Name]
			if usage, ok := inUseMap[out[i].Name]; ok {
				usageCopy := usage
				out[i].InUse = &usageCopy
			}
		}
	}
	return out, nil
}

func (s *Service) buildPluginSummary(ctx context.Context, row model.PluginPackage) (model.PluginSummary, error) {
	manifest, err := row.Manifest.Decode[model.PluginManifest]()
	if err != nil {
		manifest = model.PluginManifest{Name: row.Name}
	}
	b := model.PluginBundle{Manifest: manifest}
	var cached *cachedBundle
	approvalRequired := false
	viewErrMsg := s.getViewError(row.Name)
	fallbackUIDigest := ""
	effectiveDigest := row.Digest
	loadError := ""
	dirMissing := false
	hasGit := false

	pkgDir := ""
	if !row.Builtin {
		pkgDir = s.packageDirectory(row)
		if _, statErr := os.Stat(pkgDir); os.IsNotExist(statErr) {
			dirMissing = true
			loadError = "Plugin directory not found on disk"
		} else if statErr == nil {
			hasGit = hasGitDir(pkgDir)
		}
	}

	if row.Enabled {
		if !dirMissing {
			if updatedRow, live, err := s.bundleEntry(ctx, row.Name, functionEntry{}); err == nil {
				if live.digest != "" {
					effectiveDigest = live.digest
				}
				if row.IsLiveDirectory() && live.bundle.Manifest.UI.HasViews() && viewErrMsg != "" {
					if uiSnap, builtDocs, buildErr := s.validateViewBundle(ctx, live.bundle); buildErr == nil {
						row, b, cached = updatedRow, live.bundle, live
						s.recordLastGoodUI(row.Name, live.bundle, uiSnap, builtDocs)
						s.clearViewError(row.Name)
						viewErrMsg = ""
					} else {
						viewErrMsg = formatWatchError(buildErr)
						s.setViewError(row.Name, viewErrMsg)
						if lastGood, ok := s.getLastGoodUI(row.Name); ok {
							b = lastGood.bundle
							fallbackUIDigest = lastGood.uiSnap.digest
						}
					}
				} else {
					row, b, cached = updatedRow, live.bundle, live
					if row.IsLiveDirectory() && !live.bundle.Manifest.UI.HasViews() {
						s.clearViewError(row.Name)
						viewErrMsg = ""
					}
				}
			} else if errors.Is(err, ErrApprovalRequired) {
				approvalRequired = true
				if diskBundle, diskDigest, dErr := s.readBundleWithDigest(row); dErr == nil {
					if diskDigest != "" {
						effectiveDigest = diskDigest
					}
					b = diskBundle
				}
			} else if row.IsLiveDirectory() {
				loadError = formatWatchError(err)
				viewErrMsg = loadError
				s.setViewError(row.Name, viewErrMsg)
				if lastGood, ok := s.getLastGoodUI(row.Name); ok {
					b = lastGood.bundle
					fallbackUIDigest = lastGood.uiSnap.digest
				}
			} else {
				loadError = formatWatchError(err)
			}
		}
	} else if !row.Builtin && !dirMissing {
		if diskBundle, diskDigest, dErr := s.readBundleWithDigest(row); dErr == nil {
			if diskBundle.Manifest.Name != row.Name {
				loadError = "Manifest name " + diskBundle.Manifest.Name + " does not match directory name " + row.Name
			} else {
				b = diskBundle
				if diskDigest != "" {
					effectiveDigest = diskDigest
				}
				var handlers map[string]model.PluginUIServerHandler
				if diskBundle.Manifest.HasServer() {
					if res, bErr := bundleBackend(ctx, diskBundle); bErr == nil {
						handlers = res.serverHandlers
					} else {
						loadError = formatWatchError(bErr)
					}
				}
				if loadError == "" {
					if row.EffectiveOrigin() == model.PluginOriginLocal && (row.Digest != diskDigest) {
						s.refreshDisabledLocalMetadata(ctx, &row, diskBundle, diskDigest)
					}
					if err := s.checkCapabilitiesApproved(row, diskBundle, diskDigest, handlers); errors.Is(err, ErrApprovalRequired) {
						approvalRequired = true
					}
				}
			}
		} else {
			loadError = formatWatchError(dErr)
		}
	}

	needsConfig, _ := s.evaluateConfigState(ctx, row, b.Manifest)
	var forkedFrom *model.PluginForkedFrom
	if len(row.ForkedFromJSON.Bytes()) > 0 {
		if decoded, fErr := row.ForkedFromJSON.Decode[model.PluginForkedFrom](); fErr == nil && decoded.Name != "" {
			forkedFrom = &decoded
		}
	}
	var pinnedPages []string
	if !approvalRequired {
		pinnedPages = filterEffectivePinnedPages(b.Manifest.UI, decodePinnedPages(row.PinnedPagesJSON))
	}
	acceptedMounts := filterEffectiveAcceptedMounts(b.Manifest.UI, decodeAcceptedMounts(row.AcceptedMountsJSON))
	canUndo := row.EffectiveOrigin() == model.PluginOriginLocal && !dirMissing && gitCanUndo(ctx, pkgDir)
	devDir := ""
	if row.EffectiveOrigin() == model.PluginOriginDev {
		devDir = row.DevDirectory
	}
	item := model.PluginSummary{
		Name:               row.Name,
		Title:              b.Manifest.DisplayTitle(),
		Titles:             maps.Clone(b.Manifest.Titles),
		Icon:               b.Manifest.Icon.Normalized(),
		Author:             b.Manifest.Author,
		Homepage:           b.Manifest.Homepage,
		Repository:         b.Manifest.Repository,
		License:            b.Manifest.License,
		Keywords:           slices.Clone(b.Manifest.Keywords),
		Engines:            b.Manifest.Engines,
		Epoch:              row.Epoch,
		Digest:             effectiveDigest,
		Description:        b.Manifest.Description,
		Descriptions:       maps.Clone(b.Manifest.Descriptions),
		Version:            b.Manifest.Version,
		Permissions:        b.Manifest.SortedPermissions(),
		RiskLevel:          b.Manifest.RiskLevel(),
		Visibility:         row.EffectiveVisibility(b.Manifest),
		VisibilityOverride: row.VisibilityOverride,
		AutoUpdatePolicy:   row.EffectiveAutoUpdatePolicy(),
		Origin:             row.EffectiveOrigin(),
		DevDirectory:       devDir,
		Enabled:            row.Enabled,
		ApprovalRequired:   approvalRequired,
		ApprovedBy:         row.ApprovedBy,
		NeedsConfig:        needsConfig,
		Builtin:            row.Builtin,
		Configurable:       b.Manifest.Configurable(),
		Capabilities:       b.Manifest.Capabilities(),
		Documents:          b.EffectiveDocs(),
		Tools:              []model.PluginToolSummary{},
		Tables:             []string{},
		ForkedFrom:         forkedFrom,
		PinnedPages:        pinnedPages,
		AcceptedMounts:     acceptedMounts,
		CanUndo:            canUndo,
		ViewError:          viewErrMsg,
		LoadError:          loadError,
		DirMissing:         dirMissing,
		HasGit:             hasGit,
	}
	if ui := b.Manifest.UI; ui.HasUI() {
		summary := projectUISummary(ui)
		if cached != nil && ui.HasViews() {
			if snap, err := cached.uiSnapshot(); err == nil {
				summary.Digest = snap.digest
			}
		} else if fallbackUIDigest != "" {
			summary.Digest = fallbackUIDigest
		}
		item.UI = summary
	}
	for _, toolKey := range slices.Sorted(maps.Keys(b.Manifest.Tools)) {
		t, tErr := workspaceTool(b.Manifest.Tools[toolKey])
		if tErr != nil {
			t = b.Manifest.Tools[toolKey]
		}
		item.Tools = append(item.Tools, model.PluginToolSummary{
			Name:         functionName(row.Name, toolKey),
			Description:  t.Description,
			Script:       t.Script,
			InputSchema:  t.InputSchema,
			Parameters:   t.Parameters,
			ReadOnly:     t.ReadOnly,
			AgentVisible: t.IsAgentVisible(),
			RedactInput:  t.RedactInput,
		})
	}
	for _, tpl := range b.Manifest.Templates {
		item.Tables = append(item.Tables, model.PluginPoolPath(row.Name)+"/"+tpl)
	}
	item.Hooks = s.hookSummaries(row.Name, b.Manifest.Hooks)
	if row.Source.Spec != "" {
		item.Source, item.Update = &row.Source, new(s.updateState(row))
	}
	return item, nil
}

// List returns the current executable package catalog, excluding private bundle contents.
func (s *Service) List(ctx context.Context) ([]model.PluginSummary, error) {
	ctx, _, err := s.adminContext(ctx)
	if err != nil {
		return nil, err
	}
	out := []model.PluginSummary{}
	rows, err := s.packages(ctx)
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		_, b, err := s.bundle(ctx, row.Name, functionEntry{surface: actionSurface})
		if err != nil {
			if errors.Is(err, errors.ErrPermissionDenied) || errors.Is(err, errors.ErrUnavailable) || errors.Is(err, errors.ErrNotFound) {
				continue
			}
			return nil, err
		}
		tools := []model.PluginToolSummary{}
		for _, name := range slices.Sorted(maps.Keys(b.Manifest.Tools)) {
			selected, _, err := s.resolveBundle(ctx, functionName(row.Name, name), actionSurface)
			if err == nil {
				err = s.catalog.CheckCall(ctx, selected.ID, selected.ReadOnly)
			}
			if err != nil {
				if errors.Is(err, errors.ErrPermissionDenied) || errors.Is(err, errors.ErrUnavailable) || errors.Is(err, errors.ErrNotFound) {
					continue
				}
				return nil, err
			}
			schema, err := agenttool.CompileSchema(selected.ModelParameters())
			if err != nil {
				xlog.WithError(zerolog.Ctx(ctx).Warn(), err).Str("tool", selected.ID).Msg("Skip invalid plugin declaration")
				continue
			}
			if schema.Bool != nil && !*schema.Bool || schema.Types != nil && !slices.Contains(schema.Types.ToStrings(), "object") {
				continue
			}
			t := b.Manifest.Tools[name]
			tools = append(tools, model.PluginToolSummary{
				Name:         selected.ID,
				Description:  selected.Description,
				InputSchema:  slices.Clone(selected.ModelParameters()),
				Parameters:   maps.Clone(t.Parameters),
				ReadOnly:     t.ReadOnly,
				AgentVisible: t.IsAgentVisible(),
			})
		}
		if len(tools) == 0 {
			continue
		}
		var uiSummary *model.PluginUISummary
		if b.Manifest.UI.HasViews() {
			uiSummary = &model.PluginUISummary{}
		}
		out = append(out, model.PluginSummary{
			Name:         b.Manifest.Name,
			Title:        b.Manifest.DisplayTitle(),
			Titles:       maps.Clone(b.Manifest.Titles),
			Description:  b.Manifest.Description,
			Descriptions: maps.Clone(b.Manifest.Descriptions),
			Version:      b.Manifest.Version,
			Permissions:  b.Manifest.SortedPermissions(),
			RiskLevel:    b.Manifest.RiskLevel(),
			Enabled:      true,
			Builtin:      row.Builtin,
			Capabilities: b.Manifest.Capabilities(),
			Documents:    b.EffectiveDocs(),
			Tools:        tools,
			UI:           uiSummary,
		})
	}
	return out, nil
}

func projectUISummary(ui *model.PluginUI) *model.PluginUISummary {
	summary := &model.PluginUISummary{}
	for _, page := range ui.Pages {
		summary.Pages = append(summary.Pages, model.PluginUIPageSummary{
			ID:        page.ID,
			Title:     page.Title,
			Titles:    maps.Clone(page.Titles),
			Icon:      page.Icon.Normalized(),
			KeepAlive: page.KeepAlive,
			Replaces:  page.Replaces,
			Board:     page.Board,
		})
	}
	for _, panel := range ui.Panels {
		summary.Panels = append(summary.Panels, model.PluginUIPanelSummary{
			ID:           panel.ID,
			Slot:         panel.Slot,
			Title:        panel.Title,
			Titles:       maps.Clone(panel.Titles),
			Icon:         panel.Icon.Normalized(),
			ChannelTypes: slices.Clone(panel.ChannelTypes),
			KeepAlive:    panel.KeepAlive,
		})
	}
	for _, action := range ui.Actions {
		summary.Actions = append(summary.Actions, model.PluginUIActionSummary{
			ID:           action.ID,
			Placement:    action.Placement,
			Title:        action.Title,
			Titles:       maps.Clone(action.Titles),
			Icon:         action.Icon.Normalized(),
			ChannelTypes: slices.Clone(action.ChannelTypes),
			Open:         action.Open,
			Run:          action.Run,
		})
	}
	return summary
}

func (s *Service) devReadError(ctx context.Context, row model.PluginPackage, entry functionEntry, err error) error {
	if !s.canReadDevError(ctx, row, entry) {
		if err := ctx.Err(); err != nil {
			return err
		}
		return errors.ErrPermissionDenied
	}
	return err
}

// canReadDevError requires live execution authority before disclosing file validation details.
func (s *Service) canReadDevError(ctx context.Context, row model.PluginPackage, entry functionEntry) bool {
	ctx, access, err := s.adminContext(ctx)
	if err != nil {
		return false
	}
	current, err := s.packageRow(ctx, row.Name)
	if err != nil || !current.Enabled || current.Epoch != row.Epoch || current.DevDirectory != row.DevDirectory || !current.IsLiveDirectory() {
		return false
	}
	manifest, err := readManifest(s.packageDirectory(current))
	live := err == nil
	if err != nil {
		manifest, err = current.Manifest.Decode[model.PluginManifest]()
		if err != nil {
			return false
		}
	}
	if manifest.Name != row.Name {
		return false
	}
	if entry.name != "" {
		name, ok := strings.CutPrefix(entry.name, row.Name+".")
		return ok && callableForCaller(ctx, access, manifest, name, entry.surface) && s.catalog.CheckCall(ctx, entry.name, live && manifest.Tools[name].ReadOnly) == nil
	}
	for name, tool := range manifest.Tools {
		id := functionName(row.Name, name)
		if callableForCaller(ctx, access, manifest, name, cmp.Or(entry.surface, catalogSurface)) && s.catalog.CheckCall(ctx, id, live && tool.ReadOnly) == nil {
			return true
		}
	}
	return false
}

func (s *Service) documentBundle(ctx context.Context, pkg string) (model.PluginBundle, string, error) {
	row, b, err := s.bundle(ctx, pkg, functionEntry{})
	if err != nil {
		return b, "", err
	}
	if len(b.Manifest.Tools) == 0 {
		if _, err := s.manager(ctx); err != nil {
			return b, "", err
		}
		return b, row.Epoch, nil
	}
	for name := range b.Manifest.Tools {
		selected, resolved, err := s.resolveBundle(ctx, functionName(pkg, name), actionSurface)
		if errors.Is(err, errors.ErrNotFound) {
			selected, resolved, err = s.resolveBundle(ctx, functionName(pkg, name), catalogSurface)
		}
		if err == nil {
			err = s.catalog.CheckCall(ctx, selected.ID, selected.ReadOnly)
		}
		if err != nil {
			if errors.Is(err, errors.ErrPermissionDenied) || errors.Is(err, errors.ErrUnavailable) || errors.Is(err, errors.ErrNotFound) {
				continue
			}
			return b, "", err
		}
		var snapshot model.PluginSnapshot
		if err := json.Unmarshal(selected.Config, &snapshot); err != nil {
			return b, "", err
		}
		return resolved, snapshot.Epoch, nil
	}
	return b, "", errors.ErrPermissionDenied
}

// SearchDocuments uses the same authorized snapshot as Documents, never private package files.
func (s *Service) SearchDocuments(ctx context.Context) ([]model.SearchObject, error) {
	out := []model.SearchObject{}
	ctx, _, err := s.adminContext(ctx)
	if errors.Is(err, errors.ErrPermissionDenied) {
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	rows, err := s.packages(ctx)
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		if !row.Enabled {
			continue
		}
		bundle, epoch, err := s.documentBundle(ctx, row.Name)
		if err != nil {
			if errors.Is(err, errors.ErrPermissionDenied) || errors.Is(err, errors.ErrUnavailable) || errors.Is(err, errors.ErrNotFound) {
				continue
			}
			return nil, err
		}
		objects, err := bundle.SearchDocuments(epoch)
		if err != nil {
			return nil, err
		}
		out = append(out, objects...)
	}
	return out, nil
}

// SearchBoardKeys returns indexed search_objects keys for enabled declarative plugin board pages
// visible to the caller's principal (all enabled boards for admins; workspace-visible boards for WorkspaceRead callers).
func (s *Service) SearchBoardKeys(ctx context.Context) ([]string, error) {
	principal := auth.FromContext(ctx)
	isAdmin := false
	if principal != nil && principal.IsAdmin() {
		if adminCtx, _, err := s.adminContext(ctx); err == nil {
			ctx = adminCtx
			isAdmin = true
		} else {
			isAdmin = true
		}
	} else if principal == nil {
		if adminCtx, _, err := s.adminContext(ctx); err == nil {
			ctx = adminCtx
			isAdmin = true
		} else {
			return nil, nil
		}
	} else if !principal.CanReadWorkspace() {
		return nil, nil
	}
	rows, err := s.packages(ctx)
	if err != nil {
		return nil, err
	}
	keys := []string{}
	for _, row := range rows {
		if !row.Enabled {
			continue
		}
		updatedRow, cached, bErr := s.bundleEntry(ctx, row.Name, functionEntry{})
		if bErr != nil {
			continue
		}
		if !isAdmin && updatedRow.EffectiveVisibility(cached.bundle.Manifest) != model.PluginVisibilityWorkspace {
			continue
		}
		objects, err := cached.bundle.BoardSearchObjects(updatedRow.Epoch)
		if err != nil {
			return nil, err
		}
		for _, obj := range objects {
			keys = append(keys, obj.Key)
		}
	}
	slices.Sort(keys)
	return keys, nil
}

// AssetContext binds a host-created asset session after the same live authority check as tool lookup.
func (s *Service) AssetContext(ctx context.Context, pkg string) (context.Context, error) {
	ctx, _, err := s.adminContext(ctx)
	if err != nil {
		return ctx, err
	}
	_, bundle, err := s.bundle(ctx, pkg, functionEntry{})
	if err != nil {
		return ctx, err
	}
	for name := range bundle.Manifest.Tools {
		selected, err := s.Resolve(ctx, functionName(pkg, name))
		if err == nil {
			err = s.catalog.CheckCall(ctx, selected.ID, selected.ReadOnly)
		}
		if err != nil {
			if errors.Is(err, errors.ErrPermissionDenied) || errors.Is(err, errors.ErrUnavailable) || errors.Is(err, errors.ErrNotFound) {
				continue
			}
			return ctx, err
		}
		var snapshot model.PluginSnapshot
		if err := json.Unmarshal(selected.Config, &snapshot); err != nil {
			return ctx, err
		}
		return context.WithValue(ctx, packageKey{}, snapshot), nil
	}
	return ctx, errors.ErrPermissionDenied
}
