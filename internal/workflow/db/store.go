// Package db stores execution records; assembly supplies the database connection, independently of the application's business database.
package db

import (
	"context"
	"database/sql"
	"encoding/json/v2"
	stderrors "errors"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"gorm.io/gorm"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/trace"
	"github.com/vibeidle/morning/internal/workflow/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

// Store does not own the connection lifecycle or implicitly resume or retry executions.
type Store struct{ handle *database.Handle }

// New accepts an already opened execution database.
func New(handle *database.Handle) *Store { return &Store{handle: handle} }

// Migrate initializes the current execution tables.
func (s *Store) Migrate(ctx context.Context) error {
	if err := s.handle.AutoMigrate(ctx, &model.Run{}, &model.StepRun{}, &trace.Content{}); err != nil {
		return err
	}
	for _, stmt := range []string{
		"CREATE INDEX IF NOT EXISTS idx_runs_bot_id_id ON runs (bot_id, id DESC)",
		"CREATE INDEX IF NOT EXISTS idx_runs_report_id ON runs (has_primary_report, run_kind, id DESC)",
	} {
		if err := s.handle.Write().WithContext(ctx).Exec(stmt).Error; err != nil {
			return err
		}
	}
	if s.handle.Backend() == database.SQLite {
		if err := s.handle.Write().WithContext(ctx).Exec(
			"CREATE INDEX IF NOT EXISTS idx_runs_sqlite_search_id ON runs (id DESC, run_kind, has_primary_report, search_text)",
		).Error; err != nil {
			return err
		}
	}
	if s.handle.Backend() == database.PostgreSQL {
		if err := s.handle.Write().WithContext(ctx).Exec(
			"CREATE INDEX IF NOT EXISTS idx_runs_search_grams ON runs USING gin (search_grams) WITH (fastupdate = off)",
		).Error; err != nil {
			return err
		}
	}
	return nil
}

// MaxSearchTextBytes bounds persisted search_text so scans never grow with full report bodies.
const MaxSearchTextBytes = 4096

// TruncateSearchText trims and safely truncates s to at most MaxSearchTextBytes valid UTF-8 bytes.
func TruncateSearchText(s string) string {
	s = strings.TrimSpace(strings.ToValidUTF8(s, ""))
	if len(s) <= MaxSearchTextBytes {
		return s
	}
	cut := MaxSearchTextBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return strings.TrimSpace(s[:cut])
}

func escapeLikePattern(q string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return "%" + r.Replace(q) + "%"
}

func isCaseInvariant(q string) bool {
	return strings.ToLower(q) == strings.ToUpper(q)
}

// CreateRun saves frozen configuration; execution need not originate from an Automation, and its owner must determine start time and deadline.
func (s *Store) CreateRun(ctx context.Context, run model.Run) error {
	if err := run.ID.Validate(); err != nil {
		return err
	}
	if run.Config.IsSQLNull() || run.Status != "running" || !run.DeadlineAt.IsZero() && !run.DeadlineAt.After(run.StartedAt) {
		return errors.ErrInvalidArgument.New("Run requires a configuration, running state and optional future deadline")
	}
	run.StartedAt = sqltype.NormalizeTime(run.StartedAt)
	run.DeadlineAt = sqltype.NormalizeTime(run.DeadlineAt)
	run.SearchText = TruncateSearchText(run.SearchText)
	if s.handle.Backend() == database.PostgreSQL {
		run.SearchGrams = model.ExtractSearchGrams(run.SearchText)
	} else {
		run.SearchGrams = nil
	}
	return s.handle.Write().WithContext(ctx).Create(&run).Error
}

// Run returns lightweight execution information; content is read separately.
func (s *Store) Run(ctx context.Context, id base.RunID) (model.Run, error) {
	r, err := gorm.G[model.Run](s.handle.Read()).Where("id = ?", id).First(ctx)
	return r, lookupError(err)
}

// StoreSnapshot executes multiple workflow.db reads against a single consistent snapshot.
type StoreSnapshot struct {
	store *Store
	tx    *gorm.DB
}

// ReadSnapshot runs fn inside a single read-only repeatable-read transaction on PostgreSQL and on
// SQLite handles with a separate reader pool so multi-query projections (such as RunsDesc + RecordedIDs)
// observe the exact same snapshot. On single-connection SQLite handles (MaxOpen=1, no separate reader),
// fn executes directly on the read handle so synchronous test hooks cannot self-deadlock on the single pool.
func (s *Store) ReadSnapshot(ctx context.Context, fn func(snap *StoreSnapshot) error) error {
	if s.handle.Backend() == database.PostgreSQL {
		return s.handle.Read().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			return fn(&StoreSnapshot{store: s, tx: tx})
		}, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	}
	if s.handle.Stats().SeparateReader {
		return s.handle.Read().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			return fn(&StoreSnapshot{store: s, tx: tx})
		}, &sql.TxOptions{ReadOnly: true})
	}
	return fn(&StoreSnapshot{store: s, tx: s.handle.Read().WithContext(ctx)})
}

// RecordedIDs identifies claims that have crossed the workflow store boundary within this snapshot.
func (snap *StoreSnapshot) RecordedIDs(ctx context.Context, ids []base.RunID) ([]base.RunID, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	unique := slices.Clone(ids)
	slices.Sort(unique)
	unique = slices.Compact(unique)
	recorded := make([]base.RunID, 0, min(len(unique), 64))
	for chunk := range slices.Chunk(unique, 500) {
		var part []base.RunID
		if err := snap.tx.WithContext(ctx).Model(&model.Run{}).Where("id IN ?", chunk).Pluck("id", &part).Error; err != nil {
			return nil, err
		}
		recorded = append(recorded, part...)
	}
	return recorded, nil
}

// Runs returns lightweight execution pages in ascending ID order within this snapshot.
func (snap *StoreSnapshot) Runs(ctx context.Context, filter model.RunFilter, after base.RunID, before string, limit int) ([]model.Run, error) {
	if limit < 1 || limit > 500 {
		return nil, errors.ErrInvalidArgument.New("Run page limit must be between 1 and 500")
	}
	query, err := snap.store.applyRunFilter(snap.tx.WithContext(ctx).Omit("config", "search_grams"), filter)
	if err != nil {
		return nil, err
	}
	return database.ReadKeyPage[model.Run](query, "id", string(after), before, limit)
}

func isSQLiteSearchIndexCovered(filter model.RunFilter) bool {
	return strings.TrimSpace(filter.Query) != "" &&
		filter.BotID == "" &&
		!filter.HasBotOnly &&
		filter.AutomationID == "" &&
		len(filter.AutomationIDs) == 0 &&
		len(filter.OriginKinds) == 0 &&
		filter.Source == "" &&
		len(filter.Statuses) == 0 &&
		!filter.HideQuiet
}

func (s *Store) runsDescTx(ctx context.Context, tx *gorm.DB, filter model.RunFilter, cursor base.RunID, limit int) ([]model.Run, error) {
	if limit < 1 || limit > 501 {
		return nil, errors.ErrInvalidArgument.New("Run page limit must be between 1 and 501")
	}
	baseTx := tx.WithContext(ctx)
	if baseTx.Dialector != nil && baseTx.Dialector.Name() == "sqlite" && isSQLiteSearchIndexCovered(filter) {
		q, err := s.applyRunFilter(baseTx.Model(&model.Run{}), filter)
		if err != nil {
			return nil, err
		}
		if cursor != "" {
			q = q.Where("id < ?", cursor)
		}
		var ids []base.RunID
		if err := q.Order("id DESC").Limit(limit).Pluck("id", &ids).Error; err != nil {
			return nil, err
		}
		if len(ids) == 0 {
			return []model.Run{}, nil
		}
		rows := []model.Run{}
		if err := baseTx.Omit("config", "search_grams").Where("id IN ?", ids).Order("id DESC").Find(&rows).Error; err != nil {
			return nil, err
		}
		return rows, nil
	}
	query, err := s.applyRunFilter(baseTx.Omit("config", "search_grams"), filter)
	if err != nil {
		return nil, err
	}
	if cursor != "" {
		query = query.Where("id < ?", cursor)
	}
	rows := []model.Run{}
	if err := query.Order("id DESC").Limit(limit).Find(&rows).Error; err != nil {
		return nil, err
	}
	return rows, nil
}

// RunsDesc returns lightweight execution pages ordered newest-first (id DESC) within this snapshot.
func (snap *StoreSnapshot) RunsDesc(ctx context.Context, filter model.RunFilter, cursor base.RunID, limit int) ([]model.Run, error) {
	return snap.store.runsDescTx(ctx, snap.tx, filter, cursor, limit)
}

// CountRuns returns the exact count of Runs matching filter within this snapshot, ignoring cursor and hideQuiet.
func (snap *StoreSnapshot) CountRuns(ctx context.Context, filter model.RunFilter) (int64, error) {
	filter.HideQuiet = false
	filter.QuietExemptRunIDs = nil
	query, err := snap.store.applyRunFilter(snap.tx.WithContext(ctx).Model(&model.Run{}), filter)
	if err != nil {
		return 0, err
	}
	var total int64
	if err := query.Count(&total).Error; err != nil {
		return 0, err
	}
	return total, nil
}

// CountRuns returns the exact count of Runs matching filter, ignoring cursor and hideQuiet.
func (s *Store) CountRuns(ctx context.Context, filter model.RunFilter) (int64, error) {
	snap := &StoreSnapshot{store: s, tx: s.handle.Read().WithContext(ctx)}
	return snap.CountRuns(ctx, filter)
}

// LatestRunsByAutomation batch-loads the latest non-excluded Run per automation_id (by MAX(id)).
func (s *Store) LatestRunsByAutomation(ctx context.Context, automationIDs []string, excludeRunKinds []string) (map[string]model.Run, error) {
	out := make(map[string]model.Run, len(automationIDs))
	if len(automationIDs) == 0 {
		return out, nil
	}
	unique := slices.Clone(automationIDs)
	slices.Sort(unique)
	unique = slices.Compact(unique)
	for chunk := range slices.Chunk(unique, 500) {
		sub := s.handle.Read().WithContext(ctx).Model(&model.Run{}).
			Select("MAX(id)").
			Where("automation_id IN ?", chunk)
		if len(excludeRunKinds) > 0 {
			sub = sub.Where("run_kind NOT IN ?", excludeRunKinds)
		}
		sub = sub.Group("automation_id")
		var rows []model.Run
		if err := s.handle.Read().WithContext(ctx).
			Select("id", "automation_id", "status", "started_at").
			Where("id IN (?)", sub).
			Find(&rows).Error; err != nil {
			return nil, err
		}
		for _, row := range rows {
			out[row.AutomationID] = row
		}
	}
	return out, nil
}

// RecordedIDs identifies claims that have crossed the workflow store boundary.
func (s *Store) RecordedIDs(ctx context.Context, ids []base.RunID) ([]base.RunID, error) {
	snap := &StoreSnapshot{store: s, tx: s.handle.Read().WithContext(ctx)}
	return snap.RecordedIDs(ctx, ids)
}

// RunsByIDs batch-reads lightweight Run metadata (omitting config) for the requested Run IDs.
func (s *Store) RunsByIDs(ctx context.Context, ids []base.RunID) (map[base.RunID]model.Run, error) {
	out := make(map[base.RunID]model.Run, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	unique := slices.Clone(ids)
	slices.Sort(unique)
	unique = slices.Compact(unique)
	for chunk := range slices.Chunk(unique, 500) {
		var rows []model.Run
		if err := s.handle.Read().WithContext(ctx).Omit("config", "search_grams").Where("id IN ?", chunk).Find(&rows).Error; err != nil {
			return nil, err
		}
		for _, r := range rows {
			out[r.ID] = r
		}
	}
	return out, nil
}

// RunsWithConfigBatch returns up to limit Runs strictly after the given ID in ascending ID order with full config.
func (s *Store) RunsWithConfigBatch(ctx context.Context, after base.RunID, limit int) ([]model.Run, error) {
	if limit <= 0 {
		limit = 200
	}
	q := s.handle.Read().WithContext(ctx).Order("id ASC").Limit(limit)
	if after != "" {
		q = q.Where("id > ?", after)
	}
	var rows []model.Run
	err := q.Find(&rows).Error
	return rows, err
}

func (s *Store) applyRunFilter(query *gorm.DB, filter model.RunFilter) (*gorm.DB, error) {
	if filter.BotID != "" {
		query = query.Where("bot_id = ?", filter.BotID)
	} else if filter.HasBotOnly {
		query = query.Where("bot_id <> ?", "")
	}
	if filter.AutomationID != "" {
		query = query.Where("automation_id = ?", filter.AutomationID)
	}
	if len(filter.AutomationIDs) > 0 {
		query = query.Where("automation_id IN ?", filter.AutomationIDs)
	}
	if len(filter.OriginKinds) > 0 {
		query = query.Where("origin_kind IN ?", filter.OriginKinds)
	}
	switch filter.Source {
	case "":
	case "automation":
		query = query.Where("automation_id <> ?", "")
	case "chat":
		query = query.Where("origin_kind = ?", "chat")
	case "direct":
		query = query.Where("origin_kind = ? AND automation_id = ?", "api", "")
	default:
		return nil, errors.ErrInvalidArgument.New("Invalid run source filter")
	}
	if len(filter.Statuses) > 0 {
		query = query.Where("status IN ?", filter.Statuses)
	}
	if len(filter.RunKinds) > 0 {
		query = query.Where("run_kind IN ?", filter.RunKinds)
	} else if len(filter.ExcludeRunKinds) > 0 {
		query = query.Where("run_kind NOT IN ?", filter.ExcludeRunKinds)
	}
	if filter.HasPrimaryReportOnly {
		if len(filter.PrimaryReportRunKinds) > 0 {
			query = query.Where("(has_primary_report = ? OR run_kind IN ?)", true, filter.PrimaryReportRunKinds)
		} else {
			query = query.Where("has_primary_report = ?", true)
		}
	}
	if q := strings.TrimSpace(filter.Query); q != "" {
		if query.Dialector != nil && query.Dialector.Name() == "postgres" {
			if grams := model.ExtractSearchGrams(q); len(grams) > 0 {
				query = query.Where(`search_grams @> CAST(? AS text[])`, grams)
			}
			if isCaseInvariant(q) {
				query = query.Where(`strpos(search_text, ?) > 0`, q)
			} else {
				query = query.Where(`strpos(LOWER(search_text), ?) > 0`, strings.ToLower(q))
			}
		} else if isCaseInvariant(q) {
			query = query.Where(`instr(search_text, ?) > 0`, q)
		} else {
			query = query.Where(`LOWER(search_text) LIKE ? ESCAPE '\'`, escapeLikePattern(strings.ToLower(q)))
		}
	}
	if filter.HideQuiet {
		if len(filter.QuietExemptRunIDs) > 0 {
			query = query.Where("(status <> ? OR has_primary_report = ? OR inserted_rows > 0 OR summary <> '' OR id IN ?)", "succeeded", true, filter.QuietExemptRunIDs)
		} else {
			query = query.Where("(status <> ? OR has_primary_report = ? OR inserted_rows > 0 OR summary <> '')", "succeeded", true)
		}
	}
	return query, nil
}

// Runs returns lightweight execution pages; storage filters by Automation, launch origins, source group, and statuses, with authorization determined by the application beforehand.
// Empty filter fields disable the corresponding predicates.
func (s *Store) Runs(ctx context.Context, filter model.RunFilter, after base.RunID, before string, limit int) ([]model.Run, error) {
	if limit < 1 || limit > 500 {
		return nil, errors.ErrInvalidArgument.New("Run page limit must be between 1 and 500")
	}
	query, err := s.applyRunFilter(s.handle.Read().WithContext(ctx).Omit("config", "search_grams"), filter)
	if err != nil {
		return nil, err
	}
	return database.ReadKeyPage[model.Run](query, "id", string(after), before, limit)
}

// RunsDesc returns lightweight execution pages ordered newest-first (id DESC) using an optional keyset cursor (id < cursor).
func (s *Store) RunsDesc(ctx context.Context, filter model.RunFilter, cursor base.RunID, limit int) ([]model.Run, error) {
	return s.runsDescTx(ctx, s.handle.Read(), filter, cursor, limit)
}

// HasRunWithConfigField reports whether any persisted Run's config JSON has top-level key equal to value.
func (s *Store) HasRunWithConfigField(ctx context.Context, key, value string) (bool, error) {
	if key == "" || value == "" {
		return false, nil
	}
	var count int64
	err := s.handle.Read().WithContext(ctx).Model(&model.Run{}).
		Where("config ->> ? = ?", key, value).
		Limit(1).
		Count(&count).Error
	return count > 0, err
}

// HasRunFactsContaining reports whether any persisted run_facts trace content belonging to an existing Run contains substr.
func (s *Store) HasRunFactsContaining(ctx context.Context, substr string) (bool, error) {
	if substr == "" {
		return false, nil
	}
	var count int64
	err := s.handle.Read().WithContext(ctx).
		Model(&trace.Content{}).
		Where("format = ? AND data LIKE ? ESCAPE '\\' AND EXISTS (SELECT 1 FROM runs WHERE runs.id = trace_contents.run_id)", "run_facts", escapeLikePattern(substr)).
		Limit(1).
		Count(&count).Error
	return count > 0, err
}

// PruneRunsByKind removes terminal runs of an opaque caller-supplied run_kind older than cutoff, along with their steps and trace contents.
func (s *Store) PruneRunsByKind(ctx context.Context, runKind string, olderThan time.Time) (int64, error) {
	if runKind == "" {
		return 0, nil
	}
	cutoff := sqltype.NormalizeTime(olderThan)
	var removed int64
	err := s.handle.Write().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var ids []base.RunID
		if err := tx.Model(&model.Run{}).
			Where("run_kind = ? AND status NOT IN ? AND started_at < ?", runKind, []string{"pending", "running"}, cutoff).
			Pluck("id", &ids).Error; err != nil {
			return err
		}
		if len(ids) == 0 {
			return nil
		}
		if err := tx.Where("run_id IN ?", ids).Delete(&trace.Content{}).Error; err != nil {
			return err
		}
		if err := tx.Where("run_id IN ?", ids).Delete(&model.StepRun{}).Error; err != nil {
			return err
		}
		res := tx.Where("id IN ?", ids).Delete(&model.Run{})
		removed = res.RowsAffected
		return res.Error
	})
	return removed, err
}

// Steps paginates internal steps in creation order without loading input or output content.
func (s *Store) Steps(ctx context.Context, runID base.RunID, after base.StepRunID, before string, limit int) ([]model.StepRun, error) {
	if limit < 1 || limit > 500 {
		return nil, errors.ErrInvalidArgument.New("Step page limit must be between 1 and 500")
	}
	return database.ReadKeyPage[model.StepRun](s.handle.Read().WithContext(ctx).Where("run_id = ?", runID), "id", string(after), before, limit)
}

// InterruptRunning marks executions left by the previous process as failed, without resuming or resending.
// Call it only during single-instance startup, before admitting new work.
func (s *Store) InterruptRunning(ctx context.Context) error {
	const msg = "Execution interrupted by process exit"
	now := sqltype.NormalizeTime(time.Now())
	return s.handle.Write().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Model(&model.Run{}).Where("status IN ?", []string{"pending", "running"}).Updates(map[string]any{"status": "failed", "error": msg, "summary": msg, "finished_at": now}).Error; err != nil {
			return err
		}
		return tx.Model(&model.StepRun{}).Where("status IN ?", []string{"pending", "running"}).Updates(map[string]any{"status": "failed", "error": msg, "finished_at": now}).Error
	})
}

// SetStage updates stage counts only for a Run still executing.
func (s *Store) SetStage(ctx context.Context, id base.RunID, stage string, completed, total int64) error {
	if completed < 0 || total < -1 || total >= 0 && completed > total {
		return errors.ErrInvalidArgument.New("Invalid stage progress")
	}
	return changed(s.handle.Write().WithContext(ctx).Model(&model.Run{}).Where("id = ? AND status = ?", id, "running").Updates(map[string]any{"stage": stage, "completed_steps": completed, "total_steps": total}))
}

// CreateStep records an internal step, writing input content and step metadata in one transaction.
func (s *Store) CreateStep(ctx context.Context, step model.StepRun, input *trace.Content) error {
	if err := step.ID.Validate(); err != nil {
		return err
	}
	step.StartedAt = sqltype.NormalizeTime(step.StartedAt)
	if step.Needs == nil {
		step.Needs = sqltype.StringList{}
	}
	return s.handle.Write().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var count int64
		if err := tx.Model(&model.Run{}).Where("id = ? AND status = ?", step.RunID, "running").Count(&count).Error; err != nil {
			return err
		}
		if count == 0 {
			return errors.ErrConflict.New("Run is not active")
		}
		if input != nil {
			if err := tx.Create(input).Error; err != nil {
				return err
			}
			step.InputContentID = input.ID
		}
		return tx.Create(&step).Error
	})
}

// FinishStep saves results, preserving partial output even if the step fails.
func (s *Store) FinishStep(ctx context.Context, id base.StepRunID, status, message string, output *trace.Content) error {
	if status != "succeeded" && status != "failed" && status != "canceled" && status != "skipped" {
		return errors.ErrInvalidArgument.New("Invalid terminal step state")
	}
	return s.handle.Write().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		updates := map[string]any{"status": status, "error": message, "finished_at": sqltype.NormalizeTime(time.Now())}
		if output != nil {
			if err := tx.Create(output).Error; err != nil {
				return err
			}
			updates["output_content_id"] = output.ID
		}
		return changed(tx.Model(&model.StepRun{}).Where("id = ? AND status IN ?", id, []string{"pending", "running"}).Updates(updates))
	})
}

// StartStep records the actual start only after dependencies and capacity are ready.
func (s *Store) StartStep(ctx context.Context, id base.StepRunID) error {
	return changed(s.handle.Write().WithContext(ctx).Model(&model.StepRun{}).Where("id = ? AND status = ?", id, "pending").Updates(map[string]any{"status": "running", "started_at": sqltype.NormalizeTime(time.Now())}))
}

type finishConfig struct {
	summary             string
	insertedRows        int64
	facts               *trace.Content
	runKind             string
	hasPrimaryReport    bool
	hasPrimaryReportSet bool
	searchText          string
	searchTextSet       bool
}

// FinishOption supplies optional terminal metadata persisted alongside FinishRun.
type FinishOption func(*finishConfig)

// WithSummary overrides the derived single-line run summary when non-empty.
func WithSummary(summary string) FinishOption {
	return func(cfg *finishConfig) { cfg.summary = summary }
}

// WithInsertedRows records the count of unique workspace rows inserted by committed writes in this Run.
func WithInsertedRows(count int64) FinishOption {
	return func(cfg *finishConfig) {
		if count > 0 {
			cfg.insertedRows = count
		}
	}
}

// WithFacts persists an authoritative system-authored RunFacts content record alongside FinishRun.
func WithFacts(content *trace.Content) FinishOption {
	return func(cfg *finishConfig) {
		cfg.facts = content
	}
}

// WithRunKind overrides the opaque caller-supplied run_kind when non-empty.
func WithRunKind(kind string) FinishOption {
	return func(cfg *finishConfig) {
		if kind != "" {
			cfg.runKind = kind
		}
	}
}

// WithHasPrimaryReport sets the opaque caller-supplied has_primary_report flag on terminal persistence.
func WithHasPrimaryReport(has bool) FinishOption {
	return func(cfg *finishConfig) {
		cfg.hasPrimaryReport = has
		cfg.hasPrimaryReportSet = true
	}
}

// WithSearchText updates the opaque caller-supplied search_text (UTF-8 truncated to at most 4 KiB) when non-empty.
func WithSearchText(text string) FinishOption {
	return func(cfg *finishConfig) {
		if trimmed := TruncateSearchText(text); trimmed != "" {
			cfg.searchText = trimmed
			cfg.searchTextSet = true
		}
	}
}

const maxRunSummaryRunes = 160

func firstNonEmptyLine(text string) string {
	for line := range strings.SplitSeq(text, "\n") {
		trimmed := strings.TrimSpace(strings.TrimRight(line, "\r"))
		if trimmed != "" {
			return trimmed
		}
	}
	return ""
}

func stripMarkdownPrefix(line string) string {
	s := strings.TrimSpace(line)
	for {
		switch {
		case strings.HasPrefix(s, "#"):
			rest := strings.TrimLeft(s, "#")
			if rest == "" || strings.HasPrefix(rest, " ") || strings.HasPrefix(rest, "\t") {
				s = strings.TrimSpace(rest)
				continue
			}
		case strings.HasPrefix(s, ">"):
			s = strings.TrimSpace(strings.TrimPrefix(s, ">"))
			continue
		case strings.HasPrefix(s, "- "), strings.HasPrefix(s, "* "), strings.HasPrefix(s, "+ "):
			s = strings.TrimSpace(s[2:])
			continue
		}
		i := 0
		for i < len(s) && s[i] >= '0' && s[i] <= '9' {
			i++
		}
		if i > 0 && i+1 < len(s) && (s[i] == '.' || s[i] == ')') && (s[i+1] == ' ' || s[i+1] == '\t') {
			s = strings.TrimSpace(s[i+2:])
			continue
		}
		break
	}
	return strings.Join(strings.Fields(s), " ")
}

func truncateRunes(s string, maxRunes int) string {
	if utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	runes := []rune(s)
	return strings.TrimSpace(string(runes[:maxRunes])) + "…"
}

// ExtractRunSummary derives a concise, language-neutral single-line summary from result.text or terminal error message.
func ExtractRunSummary(status, message string, result *trace.Content) string {
	if result != nil && result.Data != "" {
		var body struct {
			Text any `json:"text"`
		}
		if json.Unmarshal([]byte(result.Data), &body) == nil {
			if text, ok := body.Text.(string); ok {
				if line := stripMarkdownPrefix(firstNonEmptyLine(text)); line != "" {
					return truncateRunes(line, maxRunSummaryRunes)
				}
			}
		}
	}
	switch status {
	case "failed", "interrupted", "evicted":
		if line := strings.Join(strings.Fields(firstNonEmptyLine(message)), " "); line != "" {
			return truncateRunes(line, maxRunSummaryRunes)
		}
	}
	return ""
}

// FinishRun saves terminal state and available results; late success cannot overwrite a canceled execution.
func (s *Store) FinishRun(ctx context.Context, id base.RunID, status, message string, result *trace.Content, opts ...FinishOption) error {
	if status != "succeeded" && status != "partial" && status != "failed" && status != "canceled" && status != "interrupted" {
		return errors.ErrInvalidArgument.New("Invalid terminal run state")
	}
	var cfg finishConfig
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	summary := strings.TrimSpace(cfg.summary)
	if summary == "" {
		summary = ExtractRunSummary(status, message, result)
	} else {
		summary = truncateRunes(strings.Join(strings.Fields(firstNonEmptyLine(summary)), " "), maxRunSummaryRunes)
	}
	return s.handle.Write().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		updates := map[string]any{"status": status, "error": message, "summary": summary, "inserted_rows": cfg.insertedRows, "finished_at": sqltype.NormalizeTime(time.Now())}
		if cfg.runKind != "" {
			updates["run_kind"] = cfg.runKind
		}
		if cfg.hasPrimaryReportSet {
			updates["has_primary_report"] = cfg.hasPrimaryReport
		}
		if cfg.searchTextSet {
			updates["search_text"] = cfg.searchText
			if s.handle.Backend() == database.PostgreSQL {
				updates["search_grams"] = model.ExtractSearchGrams(cfg.searchText)
			}
		}
		if result != nil {
			if err := tx.Create(result).Error; err != nil {
				return err
			}
			updates["result_content_id"] = result.ID
		}
		if cfg.facts != nil {
			if err := tx.Create(cfg.facts).Error; err != nil {
				return err
			}
		}
		return changed(tx.Model(&model.Run{}).Where("id = ? AND status = ?", id, "running").Updates(updates))
	})
}

// Content reads content by ID; the calling domain checks access first.
func (s *Store) Content(ctx context.Context, id base.TraceContentID) (trace.Content, error) {
	r, err := gorm.G[trace.Content](s.handle.Read()).Where("id = ?", id).First(ctx)
	return r, lookupError(err)
}

// RunFacts returns the authoritative system-authored RunFacts content persisted for a Run, if any.
func (s *Store) RunFacts(ctx context.Context, runID base.RunID) (trace.Content, bool, error) {
	r, err := gorm.G[trace.Content](s.handle.Read()).
		Where("run_id = ? AND format = ?", runID, "run_facts").
		Order("id DESC").
		First(ctx)
	if err != nil {
		if stderrors.Is(err, gorm.ErrRecordNotFound) {
			return trace.Content{}, false, nil
		}
		return trace.Content{}, false, lookupError(err)
	}
	return r, true, nil
}

// NewContent assigns an identity to immutable content and consistently records UTC.
func NewContent(runID base.RunID, format, data string) trace.Content {
	return trace.Content{ID: base.NewTraceContentID(), RunID: runID, Format: format, Data: data, Bytes: int64(len(data)), CreatedAt: sqltype.NormalizeTime(time.Now())}
}

// DeleteRun physically removes terminal executions; records cannot be deleted while running.
func (s *Store) DeleteRun(ctx context.Context, id base.RunID) error {
	return s.handle.Write().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var run model.Run
		if err := tx.Where("id = ?", id).First(&run).Error; err != nil {
			return lookupError(err)
		}
		if run.Status == "running" {
			return errors.ErrConflict.New("Cancel or finish the run before deleting it")
		}
		for _, row := range []any{&model.StepRun{}, &trace.Content{}} {
			if err := tx.Where("run_id = ?", id).Delete(row).Error; err != nil {
				return err
			}
		}
		return tx.Where("id = ?", id).Delete(&model.Run{}).Error
	})
}

func changed(result *gorm.DB) error {
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 0 {
		return errors.ErrConflict.New("Execution state changed or record does not exist")
	}
	return nil
}
func lookupError(err error) error {
	if stderrors.Is(err, gorm.ErrRecordNotFound) {
		return errors.ErrNotFound
	}
	return err
}

// HasRunningRun checks whether the same Automation still lacks a persisted terminal state, covering admission between work callback completion and terminal-state commit.
func (s *Store) HasRunningRun(ctx context.Context, automationID string) (bool, error) {
	var count int64
	err := s.handle.Read().WithContext(ctx).Model(&model.Run{}).Where("automation_id = ? AND status = ?", automationID, "running").Count(&count).Error
	return count > 0, err
}

// Step queries actual execution information by globally unique step ID.
func (s *Store) Step(ctx context.Context, id base.StepRunID) (model.StepRun, error) {
	row, err := gorm.G[model.StepRun](s.handle.Read()).Where("id = ?", id).First(ctx)
	return row, lookupError(err)
}
