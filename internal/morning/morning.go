// Package morning is the application assembly entry point, combining services and managing runtime resources.
package morning

import (
	"context"
	"crypto/sha256"
	stderrors "errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"time"

	agentmodel "github.com/vibeidle/morning/internal/agent/model"

	"github.com/vibeidle/morning/internal/agent"
	agentdb "github.com/vibeidle/morning/internal/agent/db"
	"github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/morning/conf"
	"github.com/vibeidle/morning/internal/morning/db"
	morninghttp "github.com/vibeidle/morning/internal/morning/http"
	"github.com/vibeidle/morning/internal/morning/lexical"
	"github.com/vibeidle/morning/internal/morning/mcpclient"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/schema"
	"github.com/vibeidle/morning/internal/morning/service/admin"
	"github.com/vibeidle/morning/internal/morning/service/agentmedia"
	aiservice "github.com/vibeidle/morning/internal/morning/service/ai"
	analyzeservice "github.com/vibeidle/morning/internal/morning/service/analyze"
	"github.com/vibeidle/morning/internal/morning/service/apikey"
	attentionservice "github.com/vibeidle/morning/internal/morning/service/attention"
	botservice "github.com/vibeidle/morning/internal/morning/service/bot"
	channelservice "github.com/vibeidle/morning/internal/morning/service/channel"
	chatservice "github.com/vibeidle/morning/internal/morning/service/chat"
	entityservice "github.com/vibeidle/morning/internal/morning/service/entity"
	"github.com/vibeidle/morning/internal/morning/service/events"
	"github.com/vibeidle/morning/internal/morning/service/execution"
	fileservice "github.com/vibeidle/morning/internal/morning/service/file"
	"github.com/vibeidle/morning/internal/morning/service/library"
	linkservice "github.com/vibeidle/morning/internal/morning/service/link"
	mcpservice "github.com/vibeidle/morning/internal/morning/service/mcp"
	"github.com/vibeidle/morning/internal/morning/service/network"
	notifyservice "github.com/vibeidle/morning/internal/morning/service/notify"
	"github.com/vibeidle/morning/internal/morning/service/outbox"
	pendingactionservice "github.com/vibeidle/morning/internal/morning/service/pendingaction"
	"github.com/vibeidle/morning/internal/morning/service/pipeline"
	pluginservice "github.com/vibeidle/morning/internal/morning/service/plugin"
	scriptservice "github.com/vibeidle/morning/internal/morning/service/script"
	"github.com/vibeidle/morning/internal/morning/service/setting"
	storageservice "github.com/vibeidle/morning/internal/morning/service/storage"
	taskservice "github.com/vibeidle/morning/internal/morning/service/task"
	"github.com/vibeidle/morning/internal/morning/service/view"
	morningtool "github.com/vibeidle/morning/internal/morning/tool"
	collectorconfig "github.com/vibeidle/morning/internal/morningcli/config"
	"github.com/vibeidle/morning/internal/morningcli/identity"
	"github.com/vibeidle/morning/internal/morningcli/wsl"
	scriptdb "github.com/vibeidle/morning/internal/script/db"
	"github.com/vibeidle/morning/internal/update"
	"github.com/vibeidle/morning/internal/workflow"
	workflowdb "github.com/vibeidle/morning/internal/workflow/db"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/version"
	"github.com/vibeidle/morning/pkg/xlog"
)

// Service owns databases, connections, event outputs, and HTTP; construction must be followed by Close.
type Service struct {
	http             *morninghttp.Service
	network          *network.Service
	database         *database.Handle
	workflowDatabase *database.Handle
	runs             *workflow.Engine
	bots             *botservice.Service
	tasks            *taskservice.Service
	pipeline         *pipeline.Service
	chat             *chatservice.Service
	runStore         *workflowdb.Store
	agents           *agent.Service
	scripts          *scriptservice.Service
	plugins          *pluginservice.Service
	mcp              *mcpservice.Service
	links            *linkservice.Service
	channels         *channelservice.Service
	events           *events.Hub
	outbox           *outbox.Service
	pendingActions   *pendingactionservice.Service
	attention        *attentionservice.Service
	notify           *notifyservice.Service
	keys             *apikey.Service
	files            *fileservice.Service
	settings         *setting.SettingService
	localAgents      *channelservice.LocalAgents
	closeOnce        sync.Once
	closeErr         error
}

// assembly holds transient component references shared across morning.New startup stages.
type assembly struct {
	store          *db.Store
	agentStore     *agentdb.Store
	scriptStore    *scriptdb.Store
	jwt            *auth.JWT
	accounts       *admin.Service
	authentication *auth.Service
	registry       *tool.Registry
	modelClient    *llm.Client
	ai             *aiservice.Service
	storages       *storageservice.Service
	executions     *execution.Service
	entities       *entityservice.Service
	sessionTargets *model.SessionTargets
	analyze        *analyzeservice.Service
	catalog        *morningtool.Catalog
	library        *library.Service
	redactionKey   []byte
	callTimeout    time.Duration
	// Late holders bind services created after tool registration.
	localAgents *morningtool.Late[morningtool.LocalAgents]
	remotes     *morningtool.Late[morningtool.Remotes]
	receipts    *morningtool.Late[morningtool.ScriptReceipts]
}

// New builds routes after database migration and domain initialization without opening an HTTP listener.
// Validators not explicitly injected use instance API keys and administrator sessions; API keys carry Channel and registration permissions.
// SQLite keeps execution records in a separate database; PostgreSQL uses separate tables in the business database.
// The signing keys come from the persisted private key, so startup input cannot replace a key updated through the API.
func New(ctx context.Context, cfg conf.Config, logs *xlog.Loggers, verifiers auth.Verifiers) (*Service, error) {
	return newService(ctx, cfg, logs, verifiers, false)
}

func newService(ctx context.Context, cfg conf.Config, logs *xlog.Loggers, verifiers auth.Verifiers, desktopMode bool) (_ *Service, err error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	if logs == nil {
		return nil, errors.ErrInvalidArgument.New("Application loggers are required.")
	}
	ctx = logs.Service.WithContext(ctx)
	if err := lexical.Initialize(); err != nil {
		return nil, err
	}
	s := &Service{}
	defer func() {
		if err != nil {
			err = stderrors.Join(err, s.Close())
		}
	}()
	a := &assembly{callTimeout: time.Duration(cfg.Channel.CallTimeoutSeconds) * time.Second}
	if err := s.initDatabases(ctx, cfg, logs, a); err != nil {
		return nil, err
	}
	if err := s.initCoreServices(ctx, &cfg, logs, verifiers, a, desktopMode); err != nil {
		return nil, err
	}
	if err := s.initToolingAndExtensions(ctx, cfg, logs, a); err != nil {
		return nil, err
	}
	if err := s.initTransportAndStart(ctx, cfg, logs, a); err != nil {
		return nil, err
	}
	return s, nil
}

type migratedStores struct {
	business *db.Store
	agent    *agentdb.Store
	workflow *workflowdb.Store
	script   *scriptdb.Store
}

// migrateStores is the single authoritative schema migration list shared by startup and drift tests.
func migrateStores(ctx context.Context, business, execution *database.Handle) (migratedStores, error) {
	stores := migratedStores{
		business: db.New(business),
		agent:    agentdb.New(execution),
		workflow: workflowdb.New(execution),
		script:   scriptdb.New(execution),
	}
	if err := stores.business.Migrate(ctx); err != nil {
		return migratedStores{}, err
	}
	if err := stores.agent.Migrate(ctx); err != nil {
		return migratedStores{}, err
	}
	if err := stores.workflow.Migrate(ctx); err != nil {
		return migratedStores{}, err
	}
	if err := stores.script.Migrate(ctx); err != nil {
		return migratedStores{}, err
	}
	return stores, nil
}

// initDatabases opens and migrates business and execution databases and reconciles interrupted work.
func (s *Service) initDatabases(ctx context.Context, cfg conf.Config, logs *xlog.Loggers, a *assembly) (err error) {
	connection := database.DefaultConfig(database.Backend(cfg.Database.Backend))
	var workflowPath string
	if connection.Backend == database.SQLite {
		path := cfg.Database.SQLitePath
		if path == "" {
			path = filepath.Join(cfg.Home, "db", "morning.db")
		} else if !filepath.IsAbs(path) {
			path = filepath.Join(cfg.Home, path)
		}
		workflowPath = filepath.Join(cfg.Home, "db", "workflow.db")
		if filepath.Clean(path) == workflowPath {
			return errors.ErrInvalidArgument.New("Business SQLite path must differ from workflow.db")
		}
		connection.SQLite.Path = path
		connection.SQLite.Reader = database.PoolConfig{MaxOpen: 4, MaxIdle: 2}
		if err := connection.Validate(); err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return errors.Wrap(err, "prepare database directory")
		}
		if err := os.MkdirAll(filepath.Dir(workflowPath), 0o755); err != nil {
			return errors.Wrap(err, "prepare execution database directory")
		}
		targets := []schema.SQLiteTarget{
			{Name: "morning.db", Path: path},
			{Name: "workflow.db", Path: workflowPath},
		}
		if _, err := schema.PrepareSQLite(
			ctx,
			cfg.Home,
			targets,
			schema.CurrentVersion,
			version.Current(),
			schema.CurrentHash(database.SQLite),
			logs.Service,
		); err != nil {
			return err
		}
	} else {
		connection.Postgres.DSN = cfg.Database.PostgresDSN
	}

	s.database, err = database.Open(ctx, connection, logs.Service)
	if err != nil {
		return err
	}
	workflowConnection := s.database
	if connection.Backend == database.SQLite {
		executionConfig := database.DefaultConfig(database.SQLite)
		executionConfig.SQLite.Path = workflowPath
		executionConfig.SQLite.Reader = database.PoolConfig{MaxOpen: 2, MaxIdle: 1}
		s.workflowDatabase, err = database.Open(ctx, executionConfig, logs.Service)
		if err != nil {
			return err
		}
		workflowConnection = s.workflowDatabase
	}

	var releasePGLock func() error
	if connection.Backend == database.PostgreSQL {
		_, releasePGLock, err = schema.PreparePostgres(
			ctx,
			s.database,
			schema.CurrentVersion,
			version.Current(),
			schema.CurrentHash(database.PostgreSQL),
			logs.Service,
		)
		if err != nil {
			return err
		}
		defer func() {
			if releasePGLock != nil {
				if relErr := releasePGLock(); relErr != nil {
					xlog.WithError(logs.Service.Warn(), relErr).Msg("Failed to release PostgreSQL schema advisory lock")
				}
			}
		}()
	}

	stores, err := migrateStores(ctx, s.database, workflowConnection)
	if err != nil {
		return err
	}
	a.store = stores.business
	a.agentStore = stores.agent
	s.runStore = stores.workflow
	a.scriptStore = stores.script

	appVersion := version.Current()
	if connection.Backend == database.SQLite {
		hash := schema.CurrentHash(database.SQLite)
		if err := schema.Stamp(ctx, s.workflowDatabase, schema.CurrentVersion, appVersion, hash); err != nil {
			return err
		}
		if err := schema.Stamp(ctx, s.database, schema.CurrentVersion, appVersion, hash); err != nil {
			return err
		}
	} else {
		hash := schema.CurrentHash(database.PostgreSQL)
		if err := schema.Stamp(ctx, s.database, schema.CurrentVersion, appVersion, hash); err != nil {
			return err
		}
		if releasePGLock != nil {
			rel := releasePGLock
			releasePGLock = nil
			if err := rel(); err != nil {
				return err
			}
		}
	}

	s.agents = agent.NewService(a.agentStore)
	if err := taskservice.ReconcileClaims(ctx, a.store, s.runStore); err != nil {
		return err
	}
	if err := s.runStore.InterruptRunning(ctx); err != nil {
		return err
	}
	if err := a.store.ReconcileRunContentRefs(ctx, s.runStore); err != nil {
		return err
	}
	s.runs, err = workflow.New(logs.Service.WithContext(ctx), s.runStore, cfg.Execution.MaxConcurrent, cfg.Execution.MaxParallel, func(err error) {
		xlog.WithError(logs.Service.Error(), err).Msg("Execution finalization failed")
	})
	if err != nil {
		return err
	}
	return a.scriptStore.InterruptRunning(ctx)
}

// initCoreServices initializes settings, authentication, AI, events, channels, tasks, files, outbox, executions, and entities.
// Model calls read the provider's latest credential lazily through a.ai after it is constructed below.
func (s *Service) initCoreServices(ctx context.Context, cfg *conf.Config, logs *xlog.Loggers, verifiers auth.Verifiers, a *assembly, desktopMode bool) (err error) {
	s.settings = setting.New(a.store)
	settings, err := s.settings.Initialize(ctx, model.SystemSettings{JWTPrivateKey: cfg.JWT.PrivateKey})
	if err != nil {
		return err
	}
	redactionSum := sha256.Sum256([]byte(settings.JWTPrivateKey + "\x00library-redaction"))
	a.redactionKey = redactionSum[:]
	a.jwt, err = auth.NewJWT(cfg.SigningConfig(settings.JWTPrivateKey))
	if err != nil {
		return err
	}
	s.keys = apikey.New(a.store)
	s.network, err = network.New(ctx, s.settings, cfg.HTTP.Addr, cfg.PublicURL, cfg.HTTPAddrExplicit, desktopMode)
	if err != nil {
		return err
	}
	cfg.HTTP.Addr = s.network.Addr()
	origin := s.network.PublicURL()
	a.accounts, err = admin.New(ctx, a.store, a.jwt, s.keys, cfg.AdminKey, origin)
	if err != nil {
		return err
	}
	a.accounts.SetPublicURL(s.network.PublicURL)
	if err := a.accounts.LogLink(logs.Service.WithContext(ctx)); err != nil {
		return err
	}
	if verifiers.Bearer == nil {
		verifiers.Bearer = a.accounts.VerifyKey
	}
	if verifiers.Cookie == nil {
		verifiers.Cookie = a.accounts.VerifyCookie
	}
	a.authentication, err = auth.New(cfg.Auth, cfg.PublicURL, verifiers)
	if err != nil {
		return err
	}
	credentials := credentialResolver(cfg.CredentialRefs)
	a.registry, err = tool.NewRegistry(tool.Builtins(&tool.HTTP{Credentials: credentials}))
	if err != nil {
		return err
	}
	a.modelClient = llm.New(nil, func(ctx context.Context, m llm.ResolvedModel) (string, error) { return a.ai.ProviderKey(ctx, m) })
	a.ai = aiservice.New(a.store, s.settings, a.registry, a.modelClient)
	seeds := make([]aiservice.ProviderSeed, len(cfg.ModelProviders))
	for i, p := range cfg.ModelProviders {
		seeds[i] = aiservice.ProviderSeed{ID: p.ID, Preset: p.Preset, Name: p.Name, BaseURL: p.BaseURL, APIKey: p.APIKey, Models: p.Models}
	}
	if err := a.ai.ImportProviders(ctx, seeds); err != nil {
		return err
	}
	s.events, err = events.New()
	if err != nil {
		return err
	}
	s.events.SetAdmission(a.store, channelservice.MessageValue)
	s.notify = notifyservice.New(a.store, s.events, notifyservice.Options{DesktopSupported: desktopMode})
	if err := s.notify.Subscribe(); err != nil {
		return err
	}
	a.entities = entityservice.New(a.store)
	if err := a.entities.InitializeLabels(ctx); err != nil {
		return err
	}
	sessionTargets := model.NewSessionTargets()
	s.channels, err = channelservice.New(cfg.Channel.MaxConnections, channelservice.ToolConfig{Timeout: a.callTimeout, TimeoutMax: time.Duration(cfg.Channel.ToolTimeoutMaxSeconds) * time.Second, RetentionDays: cfg.Channel.ToolCallRetentionDays, RetentionCount: cfg.Channel.ToolCallRetentionCount}, a.store, a.accounts, s.events)
	if err != nil {
		return err
	}
	s.channels.SetSessionTargets(sessionTargets)
	s.notify.SetChannels(s.channels)
	a.entities.SetChannelReader(s.channels)
	if err := s.channels.Start(ctx); err != nil {
		return err
	}
	s.tasks = taskservice.New(a.store, a.accounts, s.channels, s.runs, s.runStore, s.events, int64(cfg.Execution.RunTimeoutSeconds))
	s.tasks.SetSkills(a.ai)
	s.tasks.SetLabelLookup(a.entities.Labels().Lookup())
	s.tasks.SetSessionTargets(sessionTargets)
	a.sessionTargets = sessionTargets
	s.bots = botservice.New(a.store, s.runs, s.tasks, taskservice.ReconcileBotSchedule)
	s.bots.SetAskRuntime(a.ai, a.ai, a.modelClient, s.agents)

	a.storages = storageservice.New(a.store)
	if err := a.storages.Initialize(logs.Service.WithContext(ctx), cfg.Storage, filepath.Join(cfg.Home, "files")); err != nil {
		return err
	}
	s.files = fileservice.New(a.store, a.storages.Objects(), s.settings, a.jwt, origin)
	if err := s.files.Initialize(ctx, cfg.Home); err != nil {
		return err
	}
	s.files.SetResolver(s.channels, cfg.PublicURL, a.callTimeout)
	s.files.SetPublicURL(s.network.PublicURL)
	s.agents.PrepareMedia = agentmedia.New(s.files, cfg.PublicURL).Prepare
	if err := s.channels.StartBackups(logs.Service.WithContext(ctx), cfg.Home, s.files); err != nil {
		return err
	}
	s.outbox = outbox.New(a.store, s.channels, a.callTimeout, s.events)
	s.outbox.SetAccounts(a.accounts)
	s.notify.SetOutbox(s.outbox)
	if err := s.outbox.Initialize(ctx); err != nil {
		return err
	}
	s.pendingActions = pendingactionservice.New(a.store, a.accounts, nil, s.events)
	if _, err := s.pendingActions.RecoverDispatching(ctx); err != nil {
		return err
	}
	a.executions = execution.New(a.store, s.runStore, s.runs, s.agents)
	a.executions.SetScriptStore(a.scriptStore)
	a.executions.SetEventPublisher(s.events)
	a.executions.SetActiveRunOutputs(s.tasks.ActiveRunOutputs)
	s.tasks.SetContinueTargetReader(a.executions.ResolveContinueTarget)
	a.entities.SetRunLivenessReader(a.executions)
	return nil
}

// initToolingAndExtensions registers built-in tools and wires pipeline, chat, catalog, library, scripts, and plugins.
func (s *Service) initToolingAndExtensions(ctx context.Context, cfg conf.Config, logs *xlog.Loggers, a *assembly) error {
	toolAccounts := morningtool.WithChannelResolver(a.accounts, s.channels)
	a.localAgents, a.remotes, a.receipts = &morningtool.Late[morningtool.LocalAgents]{}, &morningtool.Late[morningtool.Remotes]{}, &morningtool.Late[morningtool.ScriptReceipts]{}
	s.pipeline = pipeline.New(a.store, s.events)
	s.pipeline.SetLabelLookup(a.entities.Labels().Lookup())
	s.pipeline.SetSessionTargets(a.sessionTargets)
	s.pipeline.SetDropObserver(s.notify)
	s.chat = chatservice.New(a.store, s.settings, a.accounts, a.ai, s.channels, a.modelClient, a.registry, s.agents, s.events)
	s.notify.SetDeferredReader(s.chat)
	s.attention = attentionservice.New(a.store, a.accounts, s.outbox, s.chat)
	s.mcp = mcpservice.New(a.store, mcpservice.Options{Version: version.Current()})
	for _, entries := range [][]tool.Entry{
		morningtool.ChannelEntries(toolAccounts, s.channels, a.localAgents),
		morningtool.InboxEntries(toolAccounts, s.channels),
		morningtool.LocalAgentEntries(toolAccounts, a.localAgents),
		morningtool.MessageEntries(toolAccounts, s.channels),
		morningtool.EntityEntries(toolAccounts, a.entities),
		morningtool.OutboxEntries(toolAccounts, s.outbox, s.channels),
		morningtool.FileEntries(toolAccounts, s.files),
		morningtool.BotEntries(toolAccounts, s.bots),
		morningtool.AutomationEntries(toolAccounts, s.tasks, a.executions),
		morningtool.AttentionEntries(toolAccounts, s.attention),
		morningtool.PendingActionEntries(toolAccounts, s.pendingActions),
		morningtool.ModelEntries(toolAccounts, a.ai),
		morningtool.SkillEntries(toolAccounts, a.ai),
		morningtool.HTTPToolEntries(toolAccounts, a.ai),
		morningtool.StorageEntries(toolAccounts, a.storages),
		morningtool.APIKeyEntries(toolAccounts, s.keys),
		morningtool.RemoteEntries(toolAccounts, a.remotes),
		morningtool.WebhookEntries(toolAccounts, s.pipeline),
		morningtool.ChatEntries(toolAccounts, s.chat),
		morningtool.MCPEntries(toolAccounts, s.mcp),
	} {
		if err := a.registry.Register(entries...); err != nil {
			return err
		}
	}
	a.catalog = morningtool.NewCatalog(toolAccounts, a.ai, a.registry, s.channels)
	a.catalog.SetMCP(s.mcp)
	a.catalog.SetOutboxReader(s.outbox)
	a.catalog.SetBotChecker(a.store)
	a.catalog.SetPendingActionEnqueuer(s.pendingActions)
	a.catalog.SetChatSessionGrantChecker(s.chat)
	a.catalog.SetApprovalSecretStore(a.store)
	s.pendingActions.SetCatalog(a.catalog)
	s.bots.SetChatApprovalCanceler(s.chat)
	s.bots.SetEventPublisher(s.events)
	a.library = library.New(a.store, a.catalog)
	a.library.SetRedactionKey(a.redactionKey)
	a.library.SetSessionExpander(a.entities.ExpandAuthorizedSessionURIs)
	a.entities.SetLibraryContentReader(a.library)
	a.executions.SetLibraryReader(a.library)
	if err := a.library.Initialize(ctx); err != nil {
		return err
	}
	s.bots.SetLibrary(a.library)
	a.analyze = analyzeservice.New(s.channels, a.ai, a.modelClient, a.library, s.tasks, a.ai)
	if err := a.analyze.Initialize(ctx); err != nil {
		return err
	}
	if err := a.registry.Register(morningtool.LibraryEntries(toolAccounts, a.library)...); err != nil {
		return err
	}
	if err := a.registry.Register(morningtool.AnalyzeEntries(toolAccounts, a.analyze, s.channels)...); err != nil {
		return err
	}
	var lan morningtool.LANSharing
	if s.network != nil {
		lan = s.network
	}
	if err := a.registry.Register(morningtool.SystemEntries(toolAccounts, morningtool.SystemServices{Settings: s.settings, Defaults: a.ai, LAN: lan, Instance: s.channels, Audits: systemAudits{a.executions, s.channels, a.store}, Library: a.library, Scripts: a.receipts})...); err != nil {
		return err
	}
	if err := a.registry.Register(a.catalog.Entries()...); err != nil {
		return err
	}
	s.scripts = scriptservice.New(a.catalog, a.ai, a.modelClient, s.agents, a.scriptStore)
	s.scripts.SetTables(a.library)
	s.scripts.SetNotifier(s.notify)
	a.receipts.Set(s.scripts)
	if err := a.registry.Register(s.scripts.Entries()...); err != nil {
		return err
	}
	s.plugins = pluginservice.New(a.store, a.catalog, s.scripts, a.library, filepath.Join(cfg.Home, "plugins"))
	s.plugins.SetChannelSocketAddress(s.channels.SocketAddress)
	s.plugins.SetAutoApprove(cfg.PluginAutoApprove)
	s.plugins.SetCatalogSource(cfg.PluginCatalog)
	s.plugins.SetDefaultCatalogURLs(pluginservice.DefaultCatalogURLs())
	s.plugins.SetBotStopCascade(s.bots.FinishDisableCascades)
	a.ai.RegisterBuiltinSkill(pluginservice.MorningViewBuiltinSkill())
	a.ai.SetExternalSkills(s.plugins.EnabledSkills, s.channels.ChannelSkills)
	a.ai.SetAllPluginSkills(s.plugins.AllPluginSkills)
	s.scripts.SetExecResolver(s.plugins)
	s.scripts.SetRunStarter(s.plugins)
	s.scripts.SetAgentHooks(s.plugins.AgentHooks)
	a.catalog.SetInstalledFunctions(s.plugins)
	s.tasks.SetInstalledFunctions(s.plugins)
	s.tasks.SetBotStopCascade(s.bots.FinishDisableCascade)
	s.tasks.SetScriptRunner(s.scripts)
	s.tasks.SetAgentRuntime(a.catalog, a.ai, a.modelClient, s.agents, s.plugins.AgentHooks)
	s.plugins.SetRunAdmissions(s.tasks)
	if err := a.registry.Register(s.plugins.Entries()...); err != nil {
		return err
	}
	if err := s.plugins.Initialize(auth.WithPrincipal(ctx, &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})); err != nil {
		return err
	}
	s.plugins.SetPublisher(s.events)
	s.channels.SetBeforeSendHook(s.plugins)
	s.chat.SetCatalog(a.catalog)
	s.chat.SetAgentHooks(s.plugins.AgentHooks)
	s.chat.SetPluginChatDeclaration(pluginservice.ChatDeclaration)
	s.chat.SetPluginMentionResolver(s.plugins.MentionContext)
	s.chat.SetCredentials(a.ai)
	s.chat.SetTurnSidecar(s.chat.DefaultTurnSidecar())
	return s.pipeline.Start(logs.Service.WithContext(ctx))
}

// initTransportAndStart builds HTTP and link transports, recovers runtime listeners, and launches background workers.
func (s *Service) initTransportAndStart(ctx context.Context, cfg conf.Config, logs *xlog.Loggers, a *assembly) (err error) {
	s.links, err = linkservice.New(a.store, s.keys, linkservice.Config{})
	if err != nil {
		return err
	}
	a.remotes.Set(s.links)
	views := view.New(a.store, s.channels, filepath.Join(cfg.Home, "cache", "views"))
	views.SetPublisher(s.events)
	views.SetPluginVisibility(s.plugins.EffectiveVisibility)
	s.plugins.SetKV(views)
	if err := views.PruneCache(ctx); err != nil {
		xlog.WithError(logs.Service.Warn(), err).Msg("channel view cache prune failed")
	}
	s.http, err = morninghttp.New(morninghttp.Deps{
		Config:         cfg.HTTP,
		Logs:           logs,
		Auth:           a.authentication,
		CallTimeout:    a.callTimeout,
		Accounts:       a.accounts,
		Keys:           s.keys,
		JWT:            a.jwt,
		Channels:       s.channels,
		Outbox:         s.outbox,
		PendingActions: s.pendingActions,
		Attention:      s.attention,
		Notifications:  s.notify,
		Events:         s.events,
		EventsHub:      NewEventsHubService(a.store, s.events, s.tasks, s.pipeline, s.channels),
		Files:          s.files,
		Settings:       s.settings,
		Storages:       a.storages,
		Catalog:        a.catalog,
		Library:        a.library,
		Plugins:        s.plugins,
		PluginViews:    s.plugins,
		Views:          views,
		AI:             a.ai,
		Executions:     a.executions,
		AgentSessions:  a.executions,
		Bots:           s.bots,
		Automations:    s.tasks,
		Pipeline:       s.pipeline,
		Chat:           s.chat,
		Entities:       a.entities,
		Analyze:        a.analyze,
		Links:          s.links,
		LANSharing:     s.network,
		UpdateChecker:  update.NewClient(),
		Rebindable:     !cfg.HTTPAddrExplicit,
	})
	if err != nil {
		return err
	}
	s.http.SetMCP(newMCPHTTPAdapter(s.mcp))
	s.network.SetListener(s.http)
	s.links.SetChannels(s.channels, s.http.LinkHandler())
	s.links.SetEvents(s.events)
	s.links.SetDirectorySyncTrigger(s.channels.TriggerRemoteDirectorySync)
	s.links.SetDirectoryWatermarkTrigger(s.channels.TriggerRemoteDirectorySyncWatermark)
	s.channels.SetDirectorySyncedHook(s.links.NotifyDirectoryUpdated)
	s.channels.SetRemotes(s.links)
	s.files.SetLinks(s.links)
	if err := s.chat.RecoverTurns(logs.Service.WithContext(ctx)); err != nil {
		return err
	}
	if _, err := s.chat.RecoverDispatchingApprovals(logs.Service.WithContext(ctx)); err != nil {
		return err
	}
	if err := s.chat.Listen(logs.Service.WithContext(ctx), s.events, a.executions); err != nil {
		return err
	}
	if err := s.tasks.Listen(logs.Service.WithContext(ctx), s.events); err != nil {
		return err
	}
	if err := s.links.Start(ctx); err != nil {
		return err
	}
	if err := s.http.ListenChannel(ctx, filepath.Join(cfg.Home, "run", "channel.sock")); err != nil {
		return err
	}
	s.plugins.StartManagedServices(logs.Service.WithContext(ctx))
	s.localAgents, err = channelservice.NewLocalAgents(logs.Service.WithContext(ctx), s.channels, s.settings, func(ctx context.Context, agent, account string) (channelservice.LocalConfig, error) {
		if account == "" {
			override, err := collectorconfig.AccountOverride(cfg.Home)
			if err != nil {
				return channelservice.LocalConfig{}, err
			}
			account, err = identity.Resolve(ctx, identity.System(), override)
			if err != nil {
				return channelservice.LocalConfig{}, err
			}
		}
		return buildLocalNativeCommand(cfg.Home, agent, account)
	}, collectorconfig.ProbeSource, channelservice.WithWSL(channelservice.WSLConfig{
		Inspector: channelservice.DefaultWSLInspector(),
		Command: func(_ context.Context, agent, distro, accountID, uncRoot string) (channelservice.LocalConfig, error) {
			return buildLocalWSLCommand(cfg.Home, agent, distro, accountID, uncRoot)
		},
		Hostname: identity.Hostname,
	}))
	if err != nil {
		return err
	}
	s.http.SetLocalAgents(s.localAgents)
	a.localAgents.Set(s.localAgents)
	for _, entry := range cfg.InstalledChannels {
		if !entry.Enabled {
			continue
		}
		env := make([]string, 0, len(entry.Env))
		for key, value := range entry.Env {
			env = append(env, key+"="+value)
		}
		_, err := s.channels.StartLocal(logs.Service.WithContext(ctx), channelservice.LocalConfig{
			Info:      model.Channel{ChannelType: entry.ChannelType, AccountID: entry.AccountID, DisplayName: entry.Name},
			Command:   entry.Command,
			Args:      entry.Args,
			Dir:       entry.Dir,
			FileRoot:  entry.FileRoot,
			Env:       env,
			Transport: entry.Transport,
			RedactEnv: true,
		})
		if err != nil {
			if entry.Transport != "stdio" && errors.Is(err, errors.ErrUnavailable) && s.channels.SocketAddress() == "" {
				logs.Service.Warn().Str("channelType", entry.ChannelType).Str("accountID", entry.AccountID).Msg("Skipping local Channel auto-start because the Channel socket is unavailable.")
				continue
			}
			return err
		}
	}
	if err := s.notify.Start(logs.Service.WithContext(ctx)); err != nil {
		return err
	}
	s.channels.StartOfflineMonitoring(logs.Service.WithContext(ctx))
	s.files.Start(logs.Service.WithContext(ctx))
	s.keys.Start(logs.Service.WithContext(ctx))
	s.outbox.Start(logs.Service.WithContext(ctx))
	s.plugins.StartUpdateChecks(logs.Service.WithContext(ctx))
	s.plugins.StartWatcher(logs.Service.WithContext(ctx))
	return nil
}

// buildLocalNativeCommand constructs the supervised native collector process config,
// clearing MORNING_AGENT_SESSION_WSL_DISTRO so native children never inherit a WSL distro from the parent environment or shared .env.
func buildLocalNativeCommand(home, agent, account string) (channelservice.LocalConfig, error) {
	spec, ok := base.LookupLocalAgent(agent)
	if !ok {
		return channelservice.LocalConfig{}, errors.ErrInvalidArgument.New("Agent must be claude, codex, pi, or agy.")
	}
	executable, err := os.Executable()
	if err != nil {
		return channelservice.LocalConfig{}, err
	}
	return channelservice.LocalConfig{
		Info:    model.Channel{ChannelType: spec.ChannelType, AccountID: account},
		Command: executable,
		Args:    []string{"agent-session", "start", "--agent", spec.Agent, "--foreground"},
		Env: []string{
			"MORNING_HOME=" + home,
			"MORNING_AGENT_SESSION_ACCOUNT_ID=" + account,
			"MORNING_AGENT_SESSION_WSL_DISTRO=",
		},
	}, nil
}

// buildLocalWSLCommand constructs the supervised per-distro WSL collector process config.
func buildLocalWSLCommand(home, agent, distro, accountID, uncRoot string) (channelservice.LocalConfig, error) {
	spec, ok := base.LookupLocalAgent(agent)
	if !ok {
		return channelservice.LocalConfig{}, errors.ErrInvalidArgument.New("Agent must be claude, codex, pi, or agy.")
	}
	rootEnvKey, ok := wsl.AgentRootEnvKey(spec.Agent)
	if !ok {
		return channelservice.LocalConfig{}, errors.ErrInvalidArgument.New("Agent is not supported for WSL collection.")
	}
	executable, err := os.Executable()
	if err != nil {
		return channelservice.LocalConfig{}, err
	}
	return channelservice.LocalConfig{
		Info:    model.Channel{ChannelType: spec.ChannelType, AccountID: accountID, DisplayName: spec.Title + " (WSL: " + distro + ")"},
		Command: executable,
		Args:    []string{"agent-session", "start", "--agent", spec.Agent, "--foreground"},
		Env: []string{
			"MORNING_HOME=" + home,
			"MORNING_AGENT_SESSION_ACCOUNT_ID=" + accountID,
			"MORNING_AGENT_SESSION_WSL_DISTRO=" + distro,
			rootEnvKey + "=" + uncRoot,
		},
	}, nil
}

// BrowserAddress returns the loopback address of the Web console, or why HTTP is not listening.
// It carries no credential and is injected only into the local control socket, never the HTTP router.
func (s *Service) BrowserAddress(context.Context) (string, error) {
	return s.http.LoopbackURL()
}

// Close releases application-owned components in reverse dependency order; HTTP must already be stopped or not yet started. Repeated calls are safe.
func (s *Service) Close() error {
	s.closeOnce.Do(func() {
		if s.chat != nil {
			s.chat.Close()
		}
		if s.agents != nil {
			s.agents.SuspendChat()
		}
		if s.pipeline != nil {
			s.pipeline.Close()
		}
		if s.notify != nil {
			s.closeErr = stderrors.Join(s.closeErr, s.notify.Close())
		}
		if s.tasks != nil {
			s.tasks.Close()
		}
		if s.runs != nil {
			s.runs.Close()
		}
		if s.scripts != nil {
			s.scripts.Close()
		}
		if s.agents != nil {
			s.agents.Close()
		}
		if s.plugins != nil {
			s.plugins.Close()
		}
		if s.mcp != nil {
			s.closeErr = stderrors.Join(s.closeErr, s.mcp.Close())
		}
		if s.outbox != nil {
			s.closeErr = stderrors.Join(s.closeErr, s.outbox.Close())
		}
		if s.links != nil {
			s.closeErr = stderrors.Join(s.closeErr, s.links.Close())
		}
		if s.localAgents != nil {
			s.localAgents.Close()
		}
		if s.channels != nil {
			s.closeErr = stderrors.Join(s.closeErr, s.channels.Close())
		}
		if s.http != nil {
			s.closeErr = stderrors.Join(s.closeErr, s.http.CloseChannel())
		}
		if s.events != nil {
			s.closeErr = stderrors.Join(s.closeErr, s.events.Close())
		}
		if s.files != nil {
			s.files.Stop()
		}
		if s.keys != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			s.closeErr = stderrors.Join(s.closeErr, s.keys.Shutdown(ctx))
			cancel()
		}
		if s.workflowDatabase != nil {
			s.closeErr = stderrors.Join(s.closeErr, s.workflowDatabase.Close())
		}
		if s.database != nil {
			s.closeErr = stderrors.Join(s.closeErr, s.database.Close())
		}
	})
	return s.closeErr
}

// Run is the CLI application entry point, owning logging and component assembly and shutdown.
func Run(ctx context.Context, cfg conf.Config) error { return RunReady(ctx, cfg, nil) }

// RunReady starts the application and reports readiness after binding its HTTP listener.
func RunReady(ctx context.Context, cfg conf.Config, ready func(*Service)) error {
	return runReady(ctx, cfg, ready, false)
}

// RunDesktop defaults HTTP off when MORNING_HTTP_ADDR is unset and tolerates bind failure for the app-owned listener.
func RunDesktop(ctx context.Context, cfg conf.Config, ready func(*Service)) error {
	return runReady(ctx, cfg, ready, true)
}

func runReady(ctx context.Context, cfg conf.Config, ready func(*Service), desktopMode bool) (err error) {
	if err := cfg.Validate(); err != nil {
		return err
	}
	if ctx.Err() != nil {
		return nil
	}
	logs, err := xlog.Open(cfg.Log)
	if err != nil {
		return err
	}
	defer func() { err = stderrors.Join(err, logs.Close()) }()
	service, err := newService(ctx, cfg, logs, auth.Verifiers{}, desktopMode)
	if err != nil {
		return err
	}
	logs.Service.Info().Str("version", version.Current()).Msg("starting morning")
	run := service.http.RunReady
	if desktopMode && !cfg.HTTPAddrExplicit {
		run = service.http.RunDesktop
	}
	if err = stderrors.Join(run(ctx, func() {
		if ready != nil {
			ready(service)
		}
	}), service.Close()); err == nil {
		logs.Service.Info().Msg("morning stopped")
	}
	return err
}

// credentialResolver limits configurable HTTP-tool references so tools cannot read other deployment secrets.
func credentialResolver(refs []string) llm.Credentials {
	allowed := slices.Clone(refs)
	return func(ctx context.Context, ref string) (string, error) {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		if ref == "" || !slices.Contains(allowed, ref) {
			return "", errors.ErrPermissionDenied.New("Credential reference is not allowed by deployment configuration")
		}
		return os.Getenv(ref), nil
	}
}

// systemAudits joins the diagnostic readers owned by separate services for system.audit.
type systemAudits struct {
	executions *execution.Service
	channels   *channelservice.Service
	store      *db.Store
}

func (v systemAudits) AgentSessions(ctx context.Context, after base.AgentSessionID, before string, limit int) ([]agentmodel.Session, error) {
	return v.executions.AgentSessions(ctx, after, before, limit)
}

func (v systemAudits) ToolCalls(ctx context.Context, filter model.ToolCallFilter, page model.Page) ([]model.ToolCall, error) {
	return v.channels.ToolCalls(ctx, filter, page)
}

func (v systemAudits) AdmissionGaps(ctx context.Context, principal *auth.Principal, page model.Page) ([]model.EventGap, error) {
	if !principal.IsAdmin() {
		return nil, errors.ErrPermissionDenied
	}
	if v.store == nil {
		return nil, errors.ErrUnavailable
	}
	for _, value := range []string{page.After, page.Before} {
		if value == "" || value == database.KeyPageEnd {
			continue
		}
		n, err := strconv.ParseInt(value, 10, 64)
		if err != nil || n < 1 {
			return nil, errors.ErrInvalidArgument
		}
	}
	if _, err := page.PageSize(); err != nil {
		return nil, err
	}
	return v.store.ListEventGaps(ctx, page)
}

type mcpHTTPAdapter struct {
	svc *mcpservice.Service
}

func newMCPHTTPAdapter(svc *mcpservice.Service) morninghttp.MCPService {
	if svc == nil {
		return nil
	}
	return mcpHTTPAdapter{svc: svc}
}

func mcpServerRespFromView(v mcpservice.MCPServerView) morninghttp.MCPServerResp {
	headers := v.Headers
	if headers == nil {
		headers = map[string]string{}
	}
	var lastSyncedAt time.Time
	if !v.LastSyncedAt.IsZero() {
		lastSyncedAt = v.LastSyncedAt.Local()
	}
	return morninghttp.MCPServerResp{
		ID:                    string(v.ID),
		Slug:                  v.Slug,
		Name:                  v.Name,
		Description:           v.Description,
		URL:                   v.URL,
		Mode:                  v.Mode,
		Headers:               headers,
		TimeoutSeconds:        v.TimeoutSeconds,
		ConfigVersion:         v.ConfigVersion,
		ProtocolVersion:       v.ProtocolVersion,
		ServerName:            v.ServerName,
		ServerVersion:         v.ServerVersion,
		ToolCount:             v.ToolCount,
		OnDemandToolCount:     v.OnDemandToolCount,
		ToolOverrideCount:     v.ToolOverrideCount,
		ResourceCount:         v.ResourceCount,
		ResourceTemplateCount: v.ResourceTemplateCount,
		ResourcesSupported:    v.ResourcesSupported,
		ReferenceCount:        v.ReferenceCount,
		SnapshotWarnings:      slices.Clone(v.SnapshotWarnings),
		LastError:             v.LastError,
		LastSyncedAt:          lastSyncedAt,
		CreatedAt:             v.CreatedAt.Local(),
		UpdatedAt:             v.UpdatedAt.Local(),
	}
}

func mcpBindingRefsToHTTP(refs []model.MCPBindingReference) []morninghttp.MCPBindingReferenceResp {
	out := make([]morninghttp.MCPBindingReferenceResp, 0, len(refs))
	for _, r := range refs {
		var tools []string
		if len(r.Tools) > 0 {
			tools = slices.Clone(r.Tools)
		}
		out = append(out, morninghttp.MCPBindingReferenceResp{
			ID:       r.ID,
			Name:     r.Name,
			AllTools: r.AllTools,
			Tools:    tools,
		})
	}
	return out
}

func mcpServerDetailRespFromService(d mcpservice.MCPServerDetail) morninghttp.MCPServerDetailResp {
	base := mcpServerRespFromView(d.MCPServerView)
	toolModes := d.ToolModes
	if toolModes == nil {
		toolModes = map[string]string{}
	}
	tools := make([]morninghttp.MCPToolResp, 0, len(d.Tools))
	for _, t := range d.Tools {
		tools = append(tools, morninghttp.MCPToolResp{
			Name:          t.Name,
			Title:         t.Title,
			Description:   t.Description,
			InputSchema:   t.InputSchema,
			OutputSchema:  t.OutputSchema,
			ReadOnlyHint:  t.ReadOnlyHint,
			EffectiveMode: t.EffectiveMode,
			OverrideMode:  t.OverrideMode,
		})
	}
	resources := make([]morninghttp.MCPResourceResp, 0, len(d.Resources))
	for _, r := range d.Resources {
		resources = append(resources, morninghttp.MCPResourceResp{
			URI:         r.URI,
			Name:        r.Name,
			Title:       r.Title,
			Description: r.Description,
			MIMEType:    r.MIMEType,
		})
	}
	templates := make([]morninghttp.MCPResourceTemplateResp, 0, len(d.ResourceTemplates))
	for _, rt := range d.ResourceTemplates {
		templates = append(templates, morninghttp.MCPResourceTemplateResp{
			URITemplate: rt.URITemplate,
			Name:        rt.Name,
			Title:       rt.Title,
			Description: rt.Description,
			MIMEType:    rt.MIMEType,
		})
	}
	return morninghttp.MCPServerDetailResp{
		ID:                    base.ID,
		Slug:                  base.Slug,
		Name:                  base.Name,
		Description:           base.Description,
		URL:                   base.URL,
		Mode:                  base.Mode,
		Headers:               base.Headers,
		TimeoutSeconds:        base.TimeoutSeconds,
		ConfigVersion:         base.ConfigVersion,
		ProtocolVersion:       base.ProtocolVersion,
		ServerName:            base.ServerName,
		ServerVersion:         base.ServerVersion,
		ToolCount:             base.ToolCount,
		OnDemandToolCount:     base.OnDemandToolCount,
		ToolOverrideCount:     base.ToolOverrideCount,
		ResourceCount:         base.ResourceCount,
		ResourceTemplateCount: base.ResourceTemplateCount,
		ResourcesSupported:    base.ResourcesSupported,
		ReferenceCount:        base.ReferenceCount,
		SnapshotWarnings:      base.SnapshotWarnings,
		LastError:             base.LastError,
		LastSyncedAt:          base.LastSyncedAt,
		CreatedAt:             base.CreatedAt,
		UpdatedAt:             base.UpdatedAt,
		ToolModes:             toolModes,
		Instructions:          d.Instructions,
		Tools:                 tools,
		Resources:             resources,
		ResourceTemplates:     templates,
		Bots:                  mcpBindingRefsToHTTP(d.Bots),
		Automations:           mcpBindingRefsToHTTP(d.Automations),
	}
}

func (a mcpHTTPAdapter) List(ctx context.Context) ([]morninghttp.MCPServerResp, error) {
	items, err := a.svc.List(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]morninghttp.MCPServerResp, 0, len(items))
	for _, item := range items {
		out = append(out, mcpServerRespFromView(item))
	}
	return out, nil
}

func (a mcpHTTPAdapter) Get(ctx context.Context, id base.MCPServerID) (morninghttp.MCPServerDetailResp, error) {
	detail, err := a.svc.Get(ctx, id)
	if err != nil {
		return morninghttp.MCPServerDetailResp{}, err
	}
	return mcpServerDetailRespFromService(detail), nil
}

func (a mcpHTTPAdapter) Create(ctx context.Context, in morninghttp.MCPCreateInput, syncNow bool) (morninghttp.MCPServerDetailResp, error) {
	detail, err := a.svc.Create(ctx, mcpservice.CreateInput{
		Slug:           in.Slug,
		Name:           in.Name,
		Description:    in.Description,
		URL:            in.URL,
		Mode:           in.Mode,
		ToolModes:      in.ToolModes,
		Headers:        in.Headers,
		TimeoutSeconds: in.TimeoutSeconds,
	}, syncNow)
	if err != nil {
		return morninghttp.MCPServerDetailResp{}, err
	}
	return mcpServerDetailRespFromService(detail), nil
}

func (a mcpHTTPAdapter) Update(ctx context.Context, id base.MCPServerID, changes model.MCPServerChanges) (morninghttp.MCPServerDetailResp, error) {
	detail, err := a.svc.Update(ctx, id, changes)
	if err != nil {
		return morninghttp.MCPServerDetailResp{}, err
	}
	return mcpServerDetailRespFromService(detail), nil
}

func (a mcpHTTPAdapter) Delete(ctx context.Context, id base.MCPServerID, force bool) ([]model.MCPBindingReference, []model.MCPBindingReference, error) {
	return a.svc.Delete(ctx, id, force)
}

func (a mcpHTTPAdapter) Probe(ctx context.Context, in morninghttp.MCPProbeInput) (mcpclient.ProbeResult, error) {
	return a.svc.Probe(ctx, mcpservice.ProbeInput{
		ID:             in.ID,
		URL:            in.URL,
		Headers:        in.Headers,
		TimeoutSeconds: in.TimeoutSeconds,
	})
}

func (a mcpHTTPAdapter) Sync(ctx context.Context, id base.MCPServerID) (morninghttp.MCPServerDetailResp, error) {
	detail, err := a.svc.Sync(ctx, id)
	if err != nil {
		return morninghttp.MCPServerDetailResp{}, err
	}
	return mcpServerDetailRespFromService(detail), nil
}

func (a mcpHTTPAdapter) PreviewResource(ctx context.Context, id base.MCPServerID, uri string) (mcpclient.ResourcePreviewResult, error) {
	return a.svc.PreviewResource(ctx, id, uri)
}

func (a mcpHTTPAdapter) DiscoverMagpie(ctx context.Context, baseURL, apiKey string) (mcpclient.MagpieDiscoverResult, error) {
	return a.svc.DiscoverMagpie(ctx, baseURL, apiKey)
}
