package analyze

import (
	"context"
	"encoding/json/jsontext"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/transcript"
)

// Channels supplies message history and channel/session metadata without requiring a sessions table in the main DB.
type Channels interface {
	GetChannel(ctx context.Context, id string) (model.Channel, error)
	GetSession(ctx context.Context, id base.ChannelID, key string) (model.Session, error)
	ListMessages(ctx context.Context, id base.ChannelID, q model.MessageQuery) (model.MessagePage, error)
}

// ContactLookup optionally resolves local cached contact display names for Transcript v2 rosters.
type ContactLookup interface {
	GetContact(ctx context.Context, id, key string, flush bool) (model.Contact, error)
}

// GroupLookup optionally resolves local cached group metadata when GetSession omits GroupID.
type GroupLookup interface {
	GetGroup(ctx context.Context, id, key string, flush bool) (model.Group, error)
}

// LocalDirectoryReader optionally provides direct local L1 directory reads for enabled local or synced remote Channels
// so analyze avoids per-sender cross-tunnel RPCs when local L1 cache is available.
type LocalDirectoryReader interface {
	HasLocalDirectory(ctx context.Context, channelID base.ChannelID) (bool, error)
	LocalContactsByIDs(ctx context.Context, channelID base.ChannelID, ids []string) ([]model.Contact, error)
	LocalGroup(ctx context.Context, channelID base.ChannelID, groupID string) (model.Group, error)
	LocalContact(ctx context.Context, channelID base.ChannelID, contactID string) (model.Contact, error)
}

// ModelSelector resolves a logical model ID or instance default for LLM generation.
type ModelSelector interface {
	SelectModel(ctx context.Context, modelID string, req llm.Requirements) (llm.ResolvedModel, error)
}

// LLMClient executes single independent LLM calls per chunk.
type LLMClient interface {
	Generate(ctx context.Context, req llm.Request, emit func(llm.Event) error) (llm.Response, error)
}

// WorkspaceTables provides Library table schema, row query, insert, and update operations for direct-write mode.
type WorkspaceTables interface {
	TableSchema(ctx context.Context, target, raw jsontext.Value) (model.SchemaPage, error)
	Rows(ctx context.Context, target, raw jsontext.Value) (model.RowsPage, error)
	Insert(ctx context.Context, target, input jsontext.Value, headerID string) (model.WorkspaceWriteResult, error)
	Update(ctx context.Context, target, input jsontext.Value, headerID string) (model.WorkspaceWriteResult, error)
}

// WorkspaceFieldEditor optionally enables host auto-provisioning of missing machine-readable ledger columns.
type WorkspaceFieldEditor interface {
	EditField(ctx context.Context, target jsontext.Value, action string, members, conditions map[string]jsontext.Value, header string) (*model.TableImpact, *model.WorkspaceWriteResult, error)
}

// RunAdmissions submits one-off summarize Runs through the task service so Chat wake deliveries are created atomically.
type RunAdmissions interface {
	AdmitOneOff(ctx context.Context, row model.RunAssignment, bind db.BindDestinations) (model.RunAssignment, error)
}

// SkillStore registers built-in Skills and reconciles legacy DB rows.
type SkillStore interface {
	RegisterBuiltinSkill(def model.Skill)
	Skill(ctx context.Context, id base.SkillID) (model.Skill, error)
	UpdateSkill(ctx context.Context, id base.SkillID, name, description, content *string, disabled *bool) (model.Skill, error)
	EnsureBuiltinSkillSource(ctx context.Context, id base.SkillID) error
}

// Service implements atomic chunked analysis (analyze.map), one-off summary Runs (analyze.summarize),
// and idempotent seeding of the editable built-in analyze-summary Skill.
type Service struct {
	channels         Channels
	models           ModelSelector
	llmClient        LLMClient
	workspace        WorkspaceTables
	admissions       RunAdmissions
	skills           SkillStore
	chunkBudget      int64
	retryBackoffs    []time.Duration
	rangeFetchPolicy transcript.RangeFetchPolicy
}

// New constructs an analyze Service with its collaborators.
func New(channels Channels, models ModelSelector, llmClient LLMClient, workspace WorkspaceTables, admissions RunAdmissions, skills SkillStore) *Service {
	return &Service{
		channels:      channels,
		models:        models,
		llmClient:     llmClient,
		workspace:     workspace,
		admissions:    admissions,
		skills:        skills,
		chunkBudget:   defaultChunkBudget,
		retryBackoffs: []time.Duration{time.Second, 3 * time.Second},
	}
}

// SetChunkBudget overrides the per-chunk token budget (primarily for deterministic testing).
func (s *Service) SetChunkBudget(budget int64) {
	if budget > 0 {
		s.chunkBudget = budget
	}
}

// SetRetryBackoffs overrides transient/timeout retry backoff delays (primarily for deterministic testing).
func (s *Service) SetRetryBackoffs(backoffs ...time.Duration) {
	s.retryBackoffs = backoffs
}

// SetRangeFetchPolicy overrides backward range fetch budget/backoff/clock hooks (primarily for deterministic testing).
func (s *Service) SetRangeFetchPolicy(policy transcript.RangeFetchPolicy) {
	s.rangeFetchPolicy = policy
}

// Initialize performs idempotent startup tasks such as seeding the editable built-in analyze-summary Skill.
func (s *Service) Initialize(ctx context.Context) error {
	return s.EnsureDefaultSkills(ctx)
}
