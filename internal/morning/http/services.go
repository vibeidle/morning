package http

import (
	"context"
	"encoding/json/jsontext"
	"io"
	"net/http"
	"os"
	"time"

	"github.com/gin-gonic/gin"

	agentmodel "github.com/vibeidle/morning/internal/agent/model"
	"github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/base/channelrpc"
	"github.com/vibeidle/morning/internal/base/event"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/trace"
	workflowmodel "github.com/vibeidle/morning/internal/workflow/model"
	"github.com/vibeidle/morning/pkg/mediaref"
	"github.com/vibeidle/morning/pkg/tunnel"
)

// ExecutionService provides admin Run domain queries, cancellation, and cleanup without accepting editable Run configuration.
type ExecutionService interface {
	ListRuns(context.Context, model.RunListQuery) (model.RunListResult, error)
	RunDetail(context.Context, base.RunID) (model.RunDetail, error)
	RunTrace(context.Context, base.RunID) (model.RunTrace, error)
	ListSteps(context.Context, base.RunID, base.StepRunID, string, int) (model.StepListResult, error)
	StepDetail(context.Context, base.StepRunID, int) (model.StepDetail, error)
	LatestRunsByAutomation(context.Context, []string) (map[string]workflowmodel.Run, error)
	Cancel(context.Context, base.RunID) error
	Delete(context.Context, base.RunID) error
}

// AgentSessionService provides admin reads for independent Agent sessions and entries.
type AgentSessionService interface {
	AgentSessions(context.Context, base.AgentSessionID, string, int) ([]agentmodel.Session, error)
	AgentSession(context.Context, base.AgentSessionID) (agentmodel.Session, error)
	AgentEntries(context.Context, base.AgentSessionID, base.AgentEntryID, int64, int64, int) ([]agentmodel.Entry, error)
	AgentEntry(context.Context, base.AgentEntryID) (agentmodel.Entry, error)
	AgentContent(context.Context, base.AgentSessionID, base.TraceContentID) (trace.Content, error)
	AgentContents(context.Context, base.AgentSessionID, []base.TraceContentID) (map[base.TraceContentID]trace.Content, error)
}

// AIService provides shared model, method, and tool configuration without exposing execution implementation or the database.
type AIService interface {
	AvailableModels(context.Context) ([]model.AvailableModel, error)
	Model(context.Context, string) (model.AvailableModel, error)
	Presets() []llm.Preset
	DiscoverModels(context.Context, model.DiscoveryInput) (model.Discovery, error)
	Providers(context.Context) ([]model.ModelProvider, error)
	Provider(context.Context, string) (model.ModelProvider, error)
	CreateProvider(context.Context, string, model.ProviderInput) (model.ModelProvider, error)
	UpdateProvider(context.Context, string, model.ProviderUpdate) (model.ModelProvider, error)
	DeleteProvider(context.Context, string) error
	DefaultModel(context.Context) (string, error)
	SetDefaultModel(context.Context, string) error
	CheckModel(context.Context, string, string) (model.ModelCheck, error)
	Skills(context.Context, model.Page) ([]model.Skill, error)
	Skill(context.Context, base.SkillID) (model.Skill, error)
	CreateSkill(context.Context, *model.Skill) error
	UpdateSkill(context.Context, base.SkillID, *string, *string, *string, *bool) (model.Skill, error)
	ResetSkill(context.Context, base.SkillID) (model.Skill, error)
	DeleteSkill(context.Context, base.SkillID) error
	DetachSkill(context.Context, base.SkillID) (model.PluginSkillDetachResult, error)
	Templates() []tool.ToolDefinition
	Tools(context.Context, model.Page) ([]model.ToolResource, error)
	Tool(context.Context, base.ToolID) (model.ToolResource, error)
	CreateTool(context.Context, *model.Tool) error
	UpdateTool(context.Context, base.ToolID, *string, *string, *jsontext.Value) (model.Tool, error)
	DeleteTool(context.Context, base.ToolID) error
}

// Authentication is the capability required by HTTP authentication entry points.
type Authentication interface {
	CookieName() string
	CheckOrigin(*http.Request) error
	Middleware() gin.HandlerFunc
	Revalidate(*http.Request) (*auth.Principal, error)
	VerifyBearer(context.Context, string) (*auth.Principal, error)
}

// SettingService is the capability required by system settings HTTP endpoints, without generic settings-table reads or writes.
type SettingService interface {
	System(context.Context) (model.SystemSettings, error)
	RestartRequired(model.SystemSettings) bool
	UpdateSystem(context.Context, map[string]string) error
	ResetSystem(context.Context, string) error
	Get(context.Context, string) (string, error)
	Set(context.Context, string, string, string) error
}

// StorageService is the consumer-defined contract for storage management HTTP endpoints; returned credential fields are redacted.
type StorageService interface {
	List(context.Context) ([]model.StorageInfo, error)
	Get(context.Context, string) (model.StorageInfo, error)
	Create(context.Context, string, model.StorageInput) (model.StorageInfo, error)
	Update(context.Context, string, model.StorageInput) (model.StorageInfo, error)
	Delete(context.Context, string) error
	Test(context.Context, string) (model.StorageTest, error)
	Settings(context.Context) (model.StorageSettings, error)
	UpdateSettings(context.Context, *string) (model.StorageSettings, error)
}

// AccountService is the consumer-defined contract for administrator authentication endpoints.
type AccountService interface {
	Login(context.Context, string) (string, *auth.Principal, error)
	RenewSession(auth.Session) (string, error)
}

// JWTService verifies upload tickets and writes or clears session Cookies.
type JWTService interface {
	Verify(string) (*auth.Claims, error)
	SetCookie(*gin.Context, string) error
	ClearCookie(*gin.Context) error
}

// APIKeyService is the contract for self-service and admin credential operations.
type APIKeyService interface {
	Get(context.Context, base.APIKeyID) (*model.APIKey, error)
	List(context.Context, model.Page, map[string]any) ([]*model.APIKey, int64, error)
	Create(context.Context, *model.APIKey) (*model.APIKey, error)
	Update(context.Context, *model.APIKey) (*model.APIKey, error)
	Delete(context.Context, base.APIKeyID) error
	UpdateKey(context.Context, base.APIKeyID, string) (*model.APIKey, error)
	// Changes closes after a committed credential mutation.
	Changes() <-chan struct{}
}

// ChannelManagementService owns instance identity, channel metadata, backups, and manual sync.
type ChannelManagementService interface {
	ChannelMorning(context.Context, base.MorningID) (model.Morning, error)
	DeleteRemoteChannel(context.Context, base.ChannelID) error
	Morning(context.Context) (model.Morning, error)
	RenameMorning(context.Context, string) (model.Morning, error)
	ResolveChannel(context.Context, string, *auth.Principal) (model.Channel, error)
	UpdateChannel(context.Context, base.ChannelID, model.ChannelChanges) (model.Channel, error)
	ReassignChannelID(context.Context, base.ChannelID) (model.Channel, error)
	DeleteMessageBackup(context.Context, base.ChannelID) error
	MessageBackupProgress(context.Context, base.ChannelID) (model.MessageBackup, error)
	GetChannel(ctx context.Context, id string) (model.Channel, error)
	ListChannels(ctx context.Context, page model.Page) ([]model.Channel, error)
	LocalStatus(base.ChannelID) (string, string)
	Sync(ctx context.Context, id string, refresh bool) (int, error)
	UIManifest(context.Context, base.ChannelID, bool) (*model.ChannelUIManifest, error)
}

// ChannelToolService owns channel tool discovery, direct sends, and tool call records.
type ChannelToolService interface {
	Tools(context.Context, base.ChannelID) ([]model.ChannelTool, bool, string, error)
	SearchTools(context.Context, base.ChannelID, string) ([]model.ChannelTool, error)
	CallTool(context.Context, model.ToolInvocation, func(model.ToolFrame) error) (jsontext.Value, error)
	SendMessage(context.Context, model.DirectSend) (jsontext.Value, error)
	SendMessageStream(context.Context, model.DirectSend, func(model.ToolFrame) error) (jsontext.Value, error)
	ToolTimeoutMax() time.Duration
	ToolCallTimeout(base.ChannelID, string) time.Duration
	ToolCalls(context.Context, model.ToolCallFilter, model.Page) ([]model.ToolCall, error)
	ToolCall(context.Context, base.ToolCallID) (model.ToolCall, error)
}

// ChannelConversationService owns sessions, messages, subsessions, and submessages.
type ChannelConversationService interface {
	GetSession(ctx context.Context, id base.ChannelID, key string) (model.Session, error)
	ListSessions(ctx context.Context, id base.ChannelID, after, before, filter string, limit int) (model.SessionPage, error)
	SearchSessions(ctx context.Context, id base.ChannelID, q string, limit int) (model.SessionSearchResult, error)
	ListMessages(ctx context.Context, id base.ChannelID, q model.MessageQuery) (model.MessagePage, error)
	SearchChannelMessages(ctx context.Context, id base.ChannelID, q model.MessageSearchQuery) (model.MessageSearchResult, error)
	SearchMessages(ctx context.Context, q model.MessageSearchQuery) (model.MessageSearchResult, error)
	EstimateSessionMessages(ctx context.Context, id base.ChannelID, q model.MessageEstimateQuery) (model.MessageEstimateResult, error)
	SessionContextMessages(ctx context.Context, id base.ChannelID, q model.MessageQuery, after string) ([]model.Message, error)
	GetMessage(ctx context.Context, id base.ChannelID, sessionID, key string) (model.Message, error)
	GetMessageContext(ctx context.Context, channelID, sessionID, messageID string, before, after int) (model.MessageContext, error)
	GetSubsession(ctx context.Context, id base.ChannelID, sessionID, subsessionID string) (model.Subsession, bool, error)
	ListSubmessages(ctx context.Context, id base.ChannelID, q model.SubmessageQuery) (model.SubmessagePage, error)
}

// ChannelDirectoryService owns contacts and groups on a Channel.
type ChannelDirectoryService interface {
	ListContacts(ctx context.Context, id string, q model.ContactFilter) ([]model.Contact, int64, error)
	GetContact(ctx context.Context, id, key string, flush bool) (model.Contact, error)
	GetContactDetail(ctx context.Context, id, key string, flush bool) (model.Contact, []model.ContactGroup, error)
	GetContactGroups(ctx context.Context, id, key string) ([]model.ContactGroup, error)
	ListGroups(ctx context.Context, id string, q model.GroupFilter) ([]model.Group, int64, error)
	GetGroup(ctx context.Context, id, key string, flush bool) (model.Group, error)
	ListGroupMembers(ctx context.Context, id, group, key string, q model.Page, flush bool) ([]model.GroupMember, int64, error)
	ListGroupMemberViews(ctx context.Context, id, group, contactID, keyword, filter string, q model.Page, flush bool) ([]model.GroupMemberView, int64, error)
}

// ChannelFileService owns media reference resolution and Channel file reads.
type ChannelFileService interface {
	ResolveFiles(context.Context, base.ChannelID, []mediaref.Reference) ([]model.FileAddress, error)
	DiscoverChannelFiles(context.Context, base.ChannelID, []mediaref.Reference) []model.FileAddress
	GetFile(ctx context.Context, id base.ChannelID, method string, ref mediaref.Reference, header http.Header) (*http.Response, error)
}

// ChannelRuntimeService owns Channel registration, tunnel connections, bound auth, heartbeats, tasks, and events.
type ChannelRuntimeService interface {
	Register(ctx context.Context, authorization string, socket bool, value model.Channel) (model.Registration, error)
	AuthorizeBound(context.Context) error
	WithRequest(context.Context, string, bool, base.ChannelID, string, func(context.Context, model.Channel) error) error
	SetHandler(handler http.Handler)
	SetSocketAddress(string)
	GetBoundInfo(ctx context.Context) (model.Channel, bool)
	HeartbeatContext(ctx context.Context) error
	ReportTasks(context.Context, []model.ChannelTask) error
	ListTasks(base.ChannelID) []model.ChannelTask
	Connect(ctx context.Context, id base.ChannelID, token string, upgrade func() (*tunnel.Session, error)) error
	ConnectRPC(ctx context.Context, id base.ChannelID, token string, upgrade func() (*channelrpc.Peer, error)) error
	IsOnline(id base.ChannelID) bool
	ReportEventBatch(ctx context.Context, incoming []base.ChannelEvent) ([]model.EventReportResult, error)
	ReportRawEventBatch(ctx context.Context, incoming []jsontext.Value) ([]model.EventReportResult, error)
}

// ChannelService composes the Channel capability subdomains used by HTTP routes and injected by assembly.
type ChannelService interface {
	ChannelManagementService
	ChannelToolService
	ChannelConversationService
	ChannelDirectoryService
	ChannelFileService
	ChannelRuntimeService
}

// OutboxService is the capability for HTTP bulk-send and scheduled tasks; ChannelService handles direct sends.
type OutboxService interface {
	CreateTask(context.Context, model.OutboxDraft) (*model.Outbox, error)
	GetTask(context.Context, string) (*model.Outbox, error)
	GetTaskWithTargets(context.Context, string) (model.OutboxDetail, error)
	ListTasks(context.Context, model.OutboxFilter) ([]model.Outbox, int64, error)
	ListTargets(context.Context, string, string, model.Page) ([]model.OutboxTarget, int64, error)
	HydrateTasks(context.Context, []model.Outbox, map[string][]model.OutboxTarget) (model.OutboxHydration, error)
	ApproveTask(context.Context, string, model.OutboxApproveInput) (*model.Outbox, error)
	DiscardTask(context.Context, string) (*model.Outbox, error)
	AddCandidate(context.Context, string, []model.OutboxContentItem, string, string, string) (*model.OutboxCandidate, error)
	UpdateCandidate(context.Context, string, int64, string, []model.OutboxContentItem, string, string, *int64) (*model.OutboxCandidate, error)
	ResolveTask(context.Context, string, model.OutboxResolveInput) (model.OutboxResolveResult, error)
	CancelTask(context.Context, string) (int64, *model.Outbox, error)
	RetryTask(context.Context, string) (*model.Outbox, error)
	UpdateScheduledTask(context.Context, string, *time.Time, *string) error
}

// EventService exposes only HTTP event subscriptions; read permission is determined from the event's referenced resource on dequeue.
type EventService interface {
	Serve(http.ResponseWriter, *http.Request, string, func(context.Context, bool) error, func(context.Context, event.Event) (bool, error), func(event.Event) bool)
}

// EventsHubService provides admin-only read-only Events Hub queries, type discovery, rule diagnostics, and health snapshots.
type EventsHubService interface {
	EventTypes(context.Context) ([]model.EventTypeInfo, error)
	ListEventLog(context.Context, model.EventLogQuery) (model.EventLogPage, error)
	GetEventDetail(context.Context, string) (model.EventDetail, error)
	DiagnoseEvent(context.Context, string) (model.EventDiagnoseResult, error)
	EventHealth(context.Context) (model.EventHealth, error)
}

// FileService is the domain contract for upload, confirmation, and file reads.
type FileService interface {
	QueryFiles(context.Context, model.FileQuery) ([]model.FileLocation, error)
	Lookup(context.Context, string, base.ChannelID) (*model.File, error)
	LookupForRead(context.Context, string) (*model.File, error)
	EvictLocatedOwner(base.FileID, base.ChannelID)
	ResolveWithOptions(context.Context, []string, model.ResolveOptions) ([]model.FileAddress, error)
	ReadChannel(context.Context, *model.File, string, mediaref.Reference, http.Header) (*http.Response, error)

	Upload(context.Context, *model.File, io.Reader) (*model.File, error)
	UploadAuthorized(context.Context, string, io.Reader) (*model.File, error)
	UploadByURL(context.Context, *model.File, string) (*model.File, error)
	PresignUploadIdempotent(context.Context, *model.File) (*model.FileUpload, error)
	ConfirmUpload(context.Context, base.FileID) (*model.File, error)
	Get(context.Context, base.FileID) (*model.File, error)
	List(context.Context, model.FileFilter, model.Page) ([]model.File, int64, error)
	Delete(context.Context, base.FileID) error
	DownloadURL(context.Context, base.FileID, int64) (string, error)
	Resolve(context.Context, []string) ([]model.FileAddress, error)
	BatchDownloadURLs(context.Context, []base.FileID, int64) (map[string]model.FileDownloadInfo, map[string]string)
	OpenLocal(context.Context, *model.File) (*os.File, error)
	OpenThumbnail(context.Context, *model.File, int) (*os.File, string, time.Time, error)
}

// BotService provides CRUD and lifecycle management for Bot aggregates.
type BotService interface {
	Create(context.Context, model.BotChanges) (model.Bot, error)
	Get(context.Context, base.BotID) (model.Bot, error)
	List(context.Context, *bool) ([]model.Bot, error)
	AutomationCount(context.Context, base.BotID) (int64, error)
	AutomationCounts(context.Context, []base.BotID) (map[base.BotID]int64, error)
	Update(context.Context, base.BotID, model.BotChanges) (model.Bot, error)
	Delete(context.Context, base.BotID) error
	Disable(context.Context, base.BotID) (model.BotDisableSummary, error)
	Enable(context.Context, base.BotID) (model.BotEnableSummary, error)
}

// AutomationService provides domain operations for saving configuration and launching Runs; request configuration cannot override caller identity.
type AutomationService interface {
	Create(context.Context, string, model.AutomationChanges) (model.Automation, error)
	Upsert(context.Context, string, model.AutomationChanges) (model.Automation, error)
	Get(context.Context, string, base.TaskID) (model.Automation, error)
	List(context.Context, string, model.Page) ([]model.Automation, error)
	Update(context.Context, string, base.TaskID, model.AutomationChanges) (model.Automation, error)
	Delete(context.Context, string, base.TaskID) error
	Sessions(context.Context, string, base.TaskID) ([]model.AutomationSessionState, error)
	SessionStates(context.Context, base.ChannelID, string) ([]model.AutomationSessionState, error)
	Start(context.Context, string, base.TaskID) (workflowmodel.Run, error)
	Trial(context.Context, string, base.TaskID, model.TrialInput) (model.TrialResult, error)
	PreviewHistory(context.Context, string, model.AutomationHistoryPreviewInput) (model.AutomationHistoryPreviewResult, error)
	ContinueRun(context.Context, string, model.RunOrigin, base.RunID, model.ContinueRunInput) (workflowmodel.Run, error)
	DetachBot(context.Context, string, base.BotID) (model.PluginBotDetachResult, error)
	DetachAutomation(context.Context, string, base.TaskID) (model.PluginAutomationDetachResult, error)
}

// PipelineService manages independent storage and forwarding; routes require current admin authorization.
type PipelineService interface {
	Webhooks(context.Context) ([]model.Webhook, error)
	Webhook(context.Context, base.WebhookID) (model.Webhook, error)
	WebhookSummaries(context.Context, []base.WebhookID) (map[base.WebhookID]model.WebhookSummary, error)
	ResolveSessionNames(context.Context, []model.SessionRef) (map[string]string, error)
	SaveWebhook(context.Context, base.WebhookID, model.WebhookChanges) (model.Webhook, error)
	DeleteWebhook(context.Context, base.WebhookID) error
	Calls(context.Context, base.WebhookID, string, base.WebhookCallID, string, int) ([]model.WebhookCall, error)
	TestWebhook(context.Context, base.WebhookID) (model.WebhookCall, error)
	ProbeWebhookURL(context.Context, string, string, base.WebhookID) (model.WebhookProbeResult, error)
	RedeliverCall(context.Context, base.WebhookID, base.WebhookCallID) (model.WebhookCall, error)
	Drops(context.Context, base.WebhookID) ([]model.WebhookDrop, error)
	AckDrops(context.Context, base.WebhookID, time.Time) (int64, error)
	MatchWebhookEvent(model.Webhook, event.Event) bool
}

// EntityService is the HTTP domain contract for deterministic identity observations and cross-channel directory reads.
type EntityService interface {
	SearchDirectory(context.Context, *auth.Principal, model.DirectoryQuery, model.Page) (model.DirectoryResult, error)
	DirectorySummary(context.Context, *auth.Principal, bool, bool) (model.DirectorySummary, error)
	Get(context.Context, string) (model.IdentityDetails, error)
	GetRichDetail(context.Context, *auth.Principal, string, string) (model.IdentityRichDetail, error)
	GetIdentityStats(context.Context, *auth.Principal, string, string) (model.IdentityStatsResult, error)
	ListIdentityGroups(context.Context, *auth.Principal, string, string, string, int) (model.IdentityGroupsResult, error)
	ListIdentityMessages(context.Context, *auth.Principal, string, string, string, string, int) (model.IdentityMessagesResult, error)
	ListIdentitySessions(context.Context, *auth.Principal, string, string, int) (model.IdentitySessionsResult, error)
	ListIdentityContent(context.Context, *auth.Principal, model.IdentityContentQuery) (model.IdentityContentResult, error)
	ListRelations(context.Context, *auth.Principal, string, string) (model.EntityRelationsResult, error)
	CreateRelation(context.Context, model.EntityRelationCreateInput) (model.EntityRelation, error)
	DeleteRelation(context.Context, base.RelationID) error
	UpdateNote(context.Context, string, string) (model.IdentityDetails, error)
	Annotate(context.Context, model.IdentityAnnotateInput) ([]model.IdentityDetails, error)
	AnnotateWithResult(context.Context, model.IdentityAnnotateInput) (model.IdentityAnnotateResult, error)
	ListLabels(context.Context, *auth.Principal) ([]model.IdentityLabelSummary, error)
	LinkPerson(context.Context, []string, string) (model.PersonView, error)
	UpdatePerson(context.Context, base.PersonID, model.PersonUpdateInput) (model.PersonView, error)
	UnlinkPerson(context.Context, string) error
	DismissPersonPair(context.Context, string, string, string, string) (model.PersonLinkExclusion, error)
	UndoDismissPersonPair(context.Context, string, string) error
	ListPersonLinkExclusions(context.Context, string) ([]model.PersonLinkExclusion, error)
	PersonSuggestions(context.Context) ([]model.PersonMergeSuggestion, error)
	PersonSuggestionsFiltered(context.Context, string, int) ([]model.PersonMergeSuggestion, error)
	PersonForIdentity(context.Context, *auth.Principal, string) (*model.PersonView, error)
	PersonAccountAdvisories(context.Context, model.SenderSelection) ([]model.PersonAccountAdvisory, error)
}

// AnalyzeService provides one-off agent-backed session analysis summary admission for HTTP routes.
type AnalyzeService interface {
	Summarize(context.Context, string, model.RunOrigin, model.AnalyzeSummarizeInput) (workflowmodel.Run, error)
}
