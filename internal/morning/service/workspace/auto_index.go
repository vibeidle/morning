package workspace

import (
	"cmp"
	"context"
	"encoding/json/jsontext"
	"slices"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/workspace/table"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

const (
	// DefaultAutoIndexMaxGlobal sets the verified default global partial-index cap (64).
	DefaultAutoIndexMaxGlobal = 64
	// HardAutoIndexMaxGlobal is the absolute safety ceiling (96) to prevent PG/SQLite write regression.
	HardAutoIndexMaxGlobal = 96
	// DefaultAutoIndexMaxPerTable limits auto partial indexes on any single table.
	DefaultAutoIndexMaxPerTable = 6
	// DefaultAutoIndexMinRows gates auto indexes to tables with at least 1,000 rows.
	DefaultAutoIndexMinRows = 1000
)

const (
	AutoIndexPriorityView    = 1
	AutoIndexPriorityMessage = 2
	AutoIndexPriorityMatch   = 3
)

// AutoIndexPolicy governs automatic partial expression index creation and LRU eviction.
type AutoIndexPolicy struct {
	MaxGlobalIndexes int
	MaxTableIndexes  int
	MinTableRows     int
}

// DefaultAutoIndexPolicy returns the default automatic partial-index policy parameters.
func DefaultAutoIndexPolicy() AutoIndexPolicy {
	return AutoIndexPolicy{
		MaxGlobalIndexes: DefaultAutoIndexMaxGlobal,
		MaxTableIndexes:  DefaultAutoIndexMaxPerTable,
		MinTableRows:     DefaultAutoIndexMinRows,
	}
}

func (p AutoIndexPolicy) normalized() AutoIndexPolicy {
	if p.MaxGlobalIndexes <= 0 {
		p.MaxGlobalIndexes = DefaultAutoIndexMaxGlobal
	}
	if p.MaxGlobalIndexes > HardAutoIndexMaxGlobal {
		p.MaxGlobalIndexes = HardAutoIndexMaxGlobal
	}
	if p.MaxTableIndexes <= 0 {
		p.MaxTableIndexes = DefaultAutoIndexMaxPerTable
	}
	if p.MaxTableIndexes > p.MaxGlobalIndexes {
		p.MaxTableIndexes = p.MaxGlobalIndexes
	}
	if p.MinTableRows < 0 {
		p.MinTableRows = 0
	}
	return p
}

// AutoIndexCandidate identifies one field eligible for an automatic partial expression index.
type AutoIndexCandidate struct {
	FieldID  base.WorkspaceFieldID
	Priority int
}

// SetAutoIndexPolicy overrides the service's auto-index policy (clamped to HardAutoIndexMaxGlobal=96).
func (s *Service) SetAutoIndexPolicy(policy AutoIndexPolicy) {
	s.autoIndexMu.Lock()
	defer s.autoIndexMu.Unlock()
	s.autoIndexPolicy = policy.normalized()
}

func (s *Service) autoIndexNowLocked() time.Time {
	now := sqltype.NormalizeTime(time.Now())
	if !now.After(s.autoIndexClock) {
		now = s.autoIndexClock.Add(time.Microsecond)
	}
	s.autoIndexClock = now
	return now
}

// ReconcileAutoIndexes evaluates candidates for tableID against AutoIndexPolicy,
// creating partial expression indexes (CONCURRENTLY outside tx on PostgreSQL) and evicting coldest LRU indexes when capped.
func (s *Service) ReconcileAutoIndexes(ctx context.Context, tableID base.WorkspaceNodeID, candidates []AutoIndexCandidate) error {
	if tableID == "" || len(candidates) == 0 {
		return nil
	}
	s.autoIndexMu.Lock()
	defer s.autoIndexMu.Unlock()

	policy := s.autoIndexPolicy.normalized()
	eligible, err := s.store.WorkspaceTableHasAtLeastRows(ctx, tableID, policy.MinTableRows)
	if err != nil || !eligible {
		return err
	}

	var snap *table.Snapshot
	if err := s.store.WorkspaceRead(ctx, func(tx *db.WorkspaceTx) error {
		def, err := tx.Definition(tableID)
		if err != nil {
			return err
		}
		snap, err = table.Open(tableID, def.ETag(), def.Definition.Bytes())
		return err
	}); err != nil {
		return err
	}
	if snap == nil {
		return nil
	}

	explicitLeading := map[base.WorkspaceFieldID]bool{}
	for _, idx := range snap.Definition().Indexes {
		if len(idx.Fields) > 0 {
			explicitLeading[idx.Fields[0]] = true
		}
	}

	bestByField := map[base.WorkspaceFieldID]int{}
	order := make([]base.WorkspaceFieldID, 0, len(candidates))
	for _, c := range candidates {
		if c.FieldID == "" || explicitLeading[c.FieldID] {
			continue
		}
		f, err := snap.Field(string(c.FieldID), "")
		if err != nil || !f.OrderedIndex || f.Kind == "multiSelect" || f.Kind == "attachment" || f.Config.Multiple {
			continue
		}
		prio := c.Priority
		if prio <= 0 {
			prio = AutoIndexPriorityView
		}
		if prev, exists := bestByField[c.FieldID]; !exists {
			bestByField[c.FieldID] = prio
			order = append(order, c.FieldID)
		} else if prio > prev {
			bestByField[c.FieldID] = prio
		}
	}
	if len(order) == 0 {
		return nil
	}
	slices.SortStableFunc(order, func(a, b base.WorkspaceFieldID) int {
		return cmp.Compare(bestByField[b], bestByField[a])
	})

	existing, err := s.store.ListWorkspaceAutoIndexes(ctx)
	if err != nil {
		return err
	}
	byName := make(map[string]model.WorkspaceAutoIndex, len(existing))
	tableIndexes := map[base.WorkspaceNodeID][]model.WorkspaceAutoIndex{}
	for _, item := range existing {
		byName[item.Name] = item
		tableIndexes[item.TableID] = append(tableIndexes[item.TableID], item)
	}

	wsql := db.NewWorkspaceSQL(s.store.Backend())
	protected := map[string]bool{}
	var toTouch []string

	for _, fid := range order {
		name := db.WorkspaceAutoIndexName(tableID, fid)
		if cur, ok := byName[name]; ok {
			protected[name] = true
			now := s.autoIndexNowLocked()
			if bestByField[fid] > cur.Priority {
				cur.Priority = bestByField[fid]
				cur.LastUsedAt = now
				if err := s.store.UpsertWorkspaceAutoIndex(ctx, cur); err != nil {
					return err
				}
				byName[name] = cur
			} else {
				toTouch = append(toTouch, name)
				cur.LastUsedAt = now
				byName[name] = cur
			}
		}
	}
	if len(toTouch) > 0 {
		if err := s.store.TouchWorkspaceAutoIndexes(ctx, toTouch, s.autoIndexNowLocked()); err != nil {
			return err
		}
	}

	dropIndex := func(victim model.WorkspaceAutoIndex) error {
		if err := s.store.ExecAutoIndexDDL(ctx, wsql.AutoIndexDropDDL(victim.Name)); err != nil {
			return err
		}
		if err := s.store.DeleteWorkspaceAutoIndexes(ctx, []string{victim.Name}); err != nil {
			return err
		}
		delete(byName, victim.Name)
		tableIndexes[victim.TableID] = slices.DeleteFunc(tableIndexes[victim.TableID], func(it model.WorkspaceAutoIndex) bool {
			return it.Name == victim.Name
		})
		return nil
	}

	pickColdest := func(pool []model.WorkspaceAutoIndex) (model.WorkspaceAutoIndex, bool) {
		var best model.WorkspaceAutoIndex
		found := false
		for _, item := range pool {
			if protected[item.Name] {
				continue
			}
			cur := byName[item.Name]
			if !found ||
				cur.LastUsedAt.Before(best.LastUsedAt) ||
				(cur.LastUsedAt.Equal(best.LastUsedAt) && (cur.Priority < best.Priority || (cur.Priority == best.Priority && cur.Name < best.Name))) {
				best = cur
				found = true
			}
		}
		return best, found
	}

	for _, fid := range order {
		name := db.WorkspaceAutoIndexName(tableID, fid)
		if _, exists := byName[name]; exists {
			continue
		}
		if len(tableIndexes[tableID]) >= policy.MaxTableIndexes {
			victim, ok := pickColdest(tableIndexes[tableID])
			if !ok || bestByField[fid] <= victim.Priority {
				continue
			}
			if err := dropIndex(victim); err != nil {
				return err
			}
		}
		for len(byName) >= policy.MaxGlobalIndexes {
			all := make([]model.WorkspaceAutoIndex, 0, len(byName))
			for _, v := range byName {
				all = append(all, v)
			}
			victim, ok := pickColdest(all)
			if !ok {
				break
			}
			if err := dropIndex(victim); err != nil {
				return err
			}
		}
		if len(byName) >= policy.MaxGlobalIndexes {
			break
		}
		f, err := snap.Field(string(fid), "")
		if err != nil {
			continue
		}
		idxName, createDDL, dropDDL := wsql.AutoIndexDDL(tableID, f)
		if err := s.store.CreateAutoIndexDDL(ctx, idxName, createDDL, dropDDL); err != nil {
			return err
		}
		now := s.autoIndexNowLocked()
		meta := model.WorkspaceAutoIndex{
			Name:       idxName,
			TableID:    tableID,
			FieldID:    fid,
			Priority:   bestByField[fid],
			LastUsedAt: now,
			CreatedAt:  now,
		}
		if err := s.store.UpsertWorkspaceAutoIndex(ctx, meta); err != nil {
			return err
		}
		byName[idxName] = meta
		tableIndexes[tableID] = append(tableIndexes[tableID], meta)
		protected[idxName] = true
	}
	return nil
}

// DropTableAutoIndexes drops auto-managed partial indexes for a dropped table (when fieldIDs is empty)
// or for specific dropped/converted fields, executing DDL outside any transaction block.
func (s *Service) DropTableAutoIndexes(ctx context.Context, tableID base.WorkspaceNodeID, fieldIDs ...base.WorkspaceFieldID) error {
	if tableID == "" {
		return nil
	}
	s.autoIndexMu.Lock()
	defer s.autoIndexMu.Unlock()

	existing, err := s.store.ListWorkspaceAutoIndexes(ctx)
	if err != nil {
		return err
	}
	fieldSet := make(map[base.WorkspaceFieldID]bool, len(fieldIDs))
	for _, fid := range fieldIDs {
		fieldSet[fid] = true
	}
	wsql := db.NewWorkspaceSQL(s.store.Backend())
	var dropped []string
	for _, item := range existing {
		if item.TableID != tableID {
			continue
		}
		if len(fieldSet) > 0 && !fieldSet[item.FieldID] {
			continue
		}
		if err := s.store.ExecAutoIndexDDL(ctx, wsql.AutoIndexDropDDL(item.Name)); err != nil {
			return err
		}
		dropped = append(dropped, item.Name)
	}
	return s.store.DeleteWorkspaceAutoIndexes(ctx, dropped)
}

func extractViewAutoIndexCandidates(view model.TableView) []AutoIndexCandidate {
	var cands []AutoIndexCandidate
	add := func(fid base.WorkspaceFieldID) {
		if fid != "" && fid.Validate() == nil {
			cands = append(cands, AutoIndexCandidate{FieldID: fid, Priority: AutoIndexPriorityView})
		}
	}
	if view.GroupByFieldID != "" {
		add(view.GroupByFieldID)
	}
	if view.DateFieldID != "" {
		add(view.DateFieldID)
	}
	if view.EndDateFieldID != "" {
		add(view.EndDateFieldID)
	}
	for _, s := range view.Sort {
		add(base.WorkspaceFieldID(s.Field))
	}
	var walk func(jsontext.Value)
	walk = func(raw jsontext.Value) {
		if len(raw) == 0 || raw.Kind() != '{' {
			return
		}
		var ast filterAST
		if decode(raw, &ast) != nil {
			return
		}
		if ast.Op == "and" || ast.Op == "or" || ast.Op == "not" {
			for _, child := range ast.Args {
				walk(child)
			}
			return
		}
		if ast.Field != "" {
			add(base.WorkspaceFieldID(ast.Field))
		}
	}
	walk(view.Filter)
	return cands
}
