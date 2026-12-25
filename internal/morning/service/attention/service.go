// Package attention projects a unified read-only view across Outbox drafts, background pending_actions,
// Chat 4A tool approvals, Chat questions, attention/uncertain alerts, and morning.db resolved history.
package attention

import (
	"cmp"
	"context"
	"encoding/base64"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
	morningtool "github.com/vibeidle/morning/internal/morning/tool"
	"github.com/vibeidle/morning/pkg/errors"
)

// MaxPendingItems bounds finite full-merge reads across pending buckets.
const MaxPendingItems = 500

// Bucket constants for GET /api/v1/attention.
const (
	BucketAll       = "all"
	BucketOutbox    = "outbox"
	BucketAction    = "action"
	BucketQuestion  = "question"
	BucketAttention = "attention"
	BucketResolved  = "resolved"
)

// Accounts verifies administrator credentials.
type Accounts interface {
	Get(context.Context, string) (*auth.Principal, error)
}

// OutboxHydrator batch-hydrates Outbox tasks with Bot names, Channel names/types/online state, and Session names.
type OutboxHydrator interface {
	HydrateTasks(context.Context, []model.Outbox, map[string][]model.OutboxTarget) (model.OutboxHydration, error)
}

// ChatDeferredReader reads strictly read-only active pending/dispatching Chat deferred cards.
type ChatDeferredReader interface {
	ActiveDeferredCards(context.Context) ([]model.ActiveDeferredCard, error)
}

// Type aliases preserving attention package identifiers backed by internal/morning/model.
type (
	Query           = model.AttentionQuery
	Counts          = model.AttentionCounts
	AutomationAlert = model.AutomationAlert
	Item            = model.AttentionItem
	Result          = model.AttentionResult
)

// Service owns the read-only unified attention projection.
type Service struct {
	store    *db.Store
	accounts Accounts
	outbox   OutboxHydrator
	chat     ChatDeferredReader
	capLimit int
}

// New constructs an attention projection service.
func New(store *db.Store, accounts Accounts, outbox OutboxHydrator, chat ChatDeferredReader) *Service {
	return &Service{
		store:    store,
		accounts: accounts,
		outbox:   outbox,
		chat:     chat,
		capLimit: MaxPendingItems,
	}
}

func (s *Service) pendingCap() int {
	if s.capLimit > 0 {
		return s.capLimit
	}
	return MaxPendingItems
}

// List projects the unified pending-confirmation and attention view across all tracks without cross-DB pagination.
func (s *Service) List(ctx context.Context, subject string, q Query) (Result, error) {
	if strings.TrimSpace(subject) == "" {
		return Result{}, errors.ErrUnauthenticated
	}
	if s.accounts != nil {
		p, err := s.accounts.Get(ctx, subject)
		if err != nil {
			return Result{}, err
		}
		if p == nil || !p.IsAdmin() {
			return Result{}, errors.ErrPermissionDenied
		}
	}
	bucket := strings.TrimSpace(q.Bucket)
	if bucket == "" {
		bucket = BucketAll
	}
	switch bucket {
	case BucketAll, BucketOutbox, BucketAction, BucketQuestion, BucketAttention, BucketResolved:
	default:
		return Result{}, errors.ErrInvalidArgument.New("bucket must be all, outbox, action, question, attention, or resolved")
	}
	if q.BotID != "" {
		if err := base.BotID(q.BotID).Validate(); err != nil {
			return Result{}, err
		}
	}
	if len(q.Q) > 200 {
		return Result{}, errors.ErrInvalidArgument.New("q must be at most 200 bytes")
	}
	capN := s.pendingCap()
	limit := q.Limit
	if bucket == BucketResolved {
		if limit <= 0 {
			limit = 50
		}
		if limit > MaxPendingItems {
			limit = MaxPendingItems
		}
		return s.listResolved(ctx, q, limit)
	}
	if limit <= 0 {
		limit = capN
	}
	if limit > MaxPendingItems {
		limit = MaxPendingItems
	}

	drafts, err := s.store.DraftOutboxTasks(ctx, q.BotID, 0)
	if err != nil {
		return Result{}, err
	}
	pendingActs, err := s.store.ListPendingActions(ctx, []string{model.PendingActionStatePending}, q.BotID, 0)
	if err != nil {
		return Result{}, err
	}
	uncertainActs, err := s.store.ListPendingActions(ctx, []string{model.PendingActionStateUncertain}, q.BotID, 0)
	if err != nil {
		return Result{}, err
	}
	attOutbox, attTargets, err := s.store.AttentionOutboxTasks(ctx, q.BotID, 0)
	if err != nil {
		return Result{}, err
	}
	expiredAutos, err := s.store.AttentionAutomations(ctx, q.BotID, 0)
	if err != nil {
		return Result{}, err
	}
	var deferredCards []model.ActiveDeferredCard
	if s.chat != nil {
		deferredCards, err = s.chat.ActiveDeferredCards(ctx)
		if err != nil {
			return Result{}, err
		}
	}

	// Batch-load referenced chat sessions, bots, and automations for hydration.
	var chatSessIDs []string
	for _, card := range deferredCards {
		sessID := activeDeferredCardSessionID(card)
		if sessID != "" {
			chatSessIDs = append(chatSessIDs, sessID)
		}
	}
	chatSessions, err := s.store.ChatSessionsByIDs(ctx, chatSessIDs)
	if err != nil {
		return Result{}, err
	}

	var botIDs []base.BotID
	var autoIDs []base.TaskID
	collectBot := func(id string) {
		if id != "" {
			botIDs = append(botIDs, base.BotID(id))
		}
	}
	collectAuto := func(id string) {
		if id != "" {
			autoIDs = append(autoIDs, base.TaskID(id))
		}
	}
	for _, ob := range drafts {
		collectBot(ob.BotID)
		collectAuto(ob.AutomationID)
	}
	for _, ob := range attOutbox {
		collectBot(ob.BotID)
		collectAuto(ob.AutomationID)
	}
	for _, pa := range pendingActs {
		collectBot(string(pa.BotID))
		collectAuto(string(pa.AutomationID))
	}
	for _, pa := range uncertainActs {
		collectBot(string(pa.BotID))
		collectAuto(string(pa.AutomationID))
	}
	for _, a := range expiredAutos {
		collectBot(string(a.BotID))
	}
	for _, card := range deferredCards {
		collectBot(string(card.BotID))
		if card.Approval != nil {
			collectBot(string(card.Approval.BotID))
		}
	}
	for _, cs := range chatSessions {
		collectBot(cs.BotID)
	}
	botsByID, err := s.store.BotsByIDs(ctx, botIDs)
	if err != nil {
		return Result{}, err
	}
	autosByID, err := s.store.AutomationsByIDs(ctx, autoIDs)
	if err != nil {
		return Result{}, err
	}
	botNameOf := func(id string) string {
		if id == "" {
			return ""
		}
		if b, ok := botsByID[base.BotID(id)]; ok {
			return b.Name
		}
		return ""
	}
	autoNameOf := func(id string) string {
		if id == "" {
			return ""
		}
		if a, ok := autosByID[base.TaskID(id)]; ok {
			return a.Name
		}
		return ""
	}

	allOutbox := make([]model.Outbox, 0, len(drafts)+len(attOutbox))
	allOutbox = append(allOutbox, drafts...)
	allOutbox = append(allOutbox, attOutbox...)
	var outboxHydration model.OutboxHydration
	if s.outbox != nil && len(allOutbox) > 0 {
		outboxHydration, err = s.outbox.HydrateTasks(ctx, allOutbox, attTargets)
		if err != nil {
			return Result{}, err
		}
	}

	kw := strings.ToLower(strings.TrimSpace(q.Q))
	matchesQuery := func(parts ...string) bool {
		if kw == "" {
			return true
		}
		for _, part := range parts {
			if part != "" && strings.Contains(strings.ToLower(part), kw) {
				return true
			}
		}
		return false
	}

	var outboxItems []Item
	for _, ob := range drafts {
		obCopy := ob
		targets := outboxHydration.Targets[ob.ID]
		var targetHints []string
		for _, tgt := range targets {
			ref := model.SessionRef{ChannelID: base.ChannelID(tgt.ChannelID), SessionID: tgt.SessionID}
			if ui, ok := outboxHydration.TargetUI[ref]; ok {
				targetHints = append(targetHints, ui.ChannelName, ui.SessionName)
			}
			targetHints = append(targetHints, tgt.SessionID)
		}
		bName := cmp.Or(outboxHydration.BotNames[ob.BotID], botNameOf(ob.BotID))
		aName := autoNameOf(ob.AutomationID)
		title := cmp.Or(ob.Name, aName, ob.ID)
		if !matchesQuery(append([]string{ob.ID, title, ob.Reason, ob.HoldReason, bName, aName}, targetHints...)...) {
			continue
		}
		outboxItems = append(outboxItems, Item{
			ID:             ob.ID,
			Bucket:         BucketOutbox,
			Kind:           "outbox",
			Title:          title,
			Summary:        cmp.Or(ob.Reason, ob.HoldReason),
			Status:         ob.Status,
			BotID:          ob.BotID,
			BotName:        bName,
			AutomationID:   ob.AutomationID,
			AutomationName: aName,
			RunID:          ob.RunID,
			CreatedAt:      ob.CreatedAt,
			UpdatedAt:      ob.UpdatedAt,
			Outbox:         &obCopy,
			OutboxTargets:  targets,
		})
	}

	var actionItems []Item
	for _, pa := range pendingActs {
		bName := botNameOf(string(pa.BotID))
		aName := autoNameOf(string(pa.AutomationID))
		title := cmp.Or(pa.ToolTitle, pa.ToolID)
		if !matchesQuery(string(pa.ID), pa.ToolID, title, bName, aName, string(pa.RunID)) {
			continue
		}
		paCopy := morningtool.RedactPendingAction(pa)
		actionItems = append(actionItems, Item{
			ID:             string(pa.ID),
			Bucket:         BucketAction,
			Kind:           "pending_action",
			Title:          title,
			Summary:        pa.ToolID,
			Status:         pa.State,
			BotID:          string(pa.BotID),
			BotName:        bName,
			AutomationID:   string(pa.AutomationID),
			AutomationName: aName,
			RunID:          string(pa.RunID),
			CreatedAt:      pa.CreatedAt,
			UpdatedAt:      pa.UpdatedAt,
			PendingAction:  &paCopy,
		})
	}

	var questionItems []Item
	for _, card := range deferredCards {
		sessID := activeDeferredCardSessionID(card)
		cs, hasSess := chatSessions[sessID]
		if !hasSess {
			continue
		}
		cardBotID := string(card.BotID)
		if cardBotID == "" && card.Approval != nil {
			cardBotID = string(card.Approval.BotID)
		}
		effBotID := cmp.Or(cardBotID, cs.BotID)
		if q.BotID != "" && effBotID != q.BotID {
			continue
		}
		bName := botNameOf(effBotID)
		if card.Approval != nil && (card.Approval.Status == model.ChatDeferredStatusPending || card.Approval.Status == model.ChatDeferredStatusDispatching) {
			approval := *card.Approval
			toolID := approval.ToolID
			toolTitle := cmp.Or(approval.ToolTitle, toolID)
			if !matchesQuery(string(approval.ID), toolID, toolTitle, cs.Name, bName, sessID) {
				continue
			}
			createdAt := card.CreatedAt
			if createdAt.IsZero() {
				createdAt = approval.CreatedAt
			}
			approval.SessionID = cmp.Or(approval.SessionID, sessID)
			approval.BotID = base.BotID(effBotID)
			approval.ToolTitle = toolTitle
			approval.Args = morningtool.RedactSensitiveJSON(approval.Args)
			approval.CanDecide = approval.Status == model.ChatDeferredStatusPending && card.Subject == subject
			approval.CreatedAt = createdAt
			actionItems = append(actionItems, Item{
				ID:           string(approval.ID),
				Bucket:       BucketAction,
				Kind:         "chat_approval",
				Title:        toolTitle,
				Summary:      cmp.Or(cs.Name, toolID),
				Status:       approval.Status,
				BotID:        effBotID,
				BotName:      bName,
				SessionID:    sessID,
				CreatedAt:    createdAt,
				UpdatedAt:    createdAt,
				ChatApproval: &approval,
			})
			continue
		}
		if card.Question != nil && card.Question.Status == model.ChatDeferredStatusPending {
			qCard := *card.Question
			firstHeader := cs.Name
			firstPrompt := ""
			if len(qCard.Questions) > 0 {
				firstHeader = cmp.Or(qCard.Questions[0].Header, cs.Name)
				firstPrompt = qCard.Questions[0].Question
			}
			if !matchesQuery(string(qCard.ID), firstHeader, firstPrompt, cs.Name, bName, sessID) {
				continue
			}
			qCard.SessionID = cmp.Or(qCard.SessionID, sessID)
			qCard.CanAnswer = card.Subject == subject
			questionItems = append(questionItems, Item{
				ID:           string(qCard.ID),
				Bucket:       BucketQuestion,
				Kind:         "chat_question",
				Title:        cmp.Or(firstHeader, "Chat question"),
				Summary:      firstPrompt,
				Status:       qCard.Status,
				BotID:        effBotID,
				BotName:      bName,
				SessionID:    sessID,
				CreatedAt:    card.CreatedAt,
				UpdatedAt:    card.CreatedAt,
				ChatQuestion: &qCard,
			})
		}
	}

	var attentionItems []Item
	for _, ob := range attOutbox {
		obCopy := ob
		targets := attTargets[ob.ID]
		bName := cmp.Or(outboxHydration.BotNames[ob.BotID], botNameOf(ob.BotID))
		aName := autoNameOf(ob.AutomationID)
		title := cmp.Or(ob.Name, aName, ob.ID)
		if !matchesQuery(ob.ID, title, ob.Reason, bName, aName) {
			continue
		}
		attentionItems = append(attentionItems, Item{
			ID:             "outbox_att:" + ob.ID,
			Bucket:         BucketAttention,
			Kind:           "outbox_attention",
			Title:          title,
			Summary:        "Delivery outcome unknown or partially sent; requires manual verification",
			Status:         ob.Status,
			BotID:          ob.BotID,
			BotName:        bName,
			AutomationID:   ob.AutomationID,
			AutomationName: aName,
			RunID:          ob.RunID,
			CreatedAt:      ob.CreatedAt,
			UpdatedAt:      ob.UpdatedAt,
			Outbox:         &obCopy,
			OutboxTargets:  targets,
		})
	}
	for _, pa := range uncertainActs {
		paCopy := morningtool.RedactPendingAction(pa)
		bName := botNameOf(string(pa.BotID))
		aName := autoNameOf(string(pa.AutomationID))
		title := cmp.Or(pa.ToolTitle, pa.ToolID)
		if !matchesQuery(string(pa.ID), pa.ToolID, title, pa.ErrorMessage, bName, aName) {
			continue
		}
		attentionItems = append(attentionItems, Item{
			ID:             string(pa.ID),
			Bucket:         BucketAttention,
			Kind:           "action_uncertain",
			Title:          title,
			Summary:        cmp.Or(pa.ErrorMessage, "Action outcome uncertain; requires manual resolution"),
			Status:         pa.State,
			BotID:          string(pa.BotID),
			BotName:        bName,
			AutomationID:   string(pa.AutomationID),
			AutomationName: aName,
			RunID:          string(pa.RunID),
			CreatedAt:      pa.CreatedAt,
			UpdatedAt:      pa.UpdatedAt,
			PendingAction:  &paCopy,
		})
	}
	for _, a := range expiredAutos {
		bName := botNameOf(string(a.BotID))
		if !matchesQuery(string(a.ID), a.Name, a.ScheduleError, bName) {
			continue
		}
		alert := AutomationAlert{
			AutomationID:  a.ID,
			Name:          a.Name,
			BotID:         a.BotID,
			BotName:       bName,
			Trigger:       a.Trigger,
			AlertKind:     "expired_once",
			ScheduleError: a.ScheduleError,
			UpdatedAt:     a.UpdatedAt,
		}
		attentionItems = append(attentionItems, Item{
			ID:              "expired_once:" + string(a.ID),
			Bucket:          BucketAttention,
			Kind:            "automation_expired_once",
			Title:           a.Name,
			Summary:         a.ScheduleError,
			Status:          "expired",
			BotID:           string(a.BotID),
			BotName:         bName,
			AutomationID:    string(a.ID),
			AutomationName:  a.Name,
			CreatedAt:       a.CreatedAt,
			UpdatedAt:       a.UpdatedAt,
			AutomationAlert: &alert,
		})
	}

	sortItemsNewest(outboxItems)
	sortItemsNewest(actionItems)
	sortItemsNewest(questionItems)
	sortItemsNewest(attentionItems)

	counts := Counts{
		Outbox:    len(outboxItems),
		Action:    len(actionItems),
		Question:  len(questionItems),
		Attention: len(attentionItems),
	}
	counts.All = counts.Outbox + counts.Action + counts.Question + counts.Attention

	var selected []Item
	switch bucket {
	case BucketAll:
		selected = make([]Item, 0, counts.All)
		selected = append(selected, outboxItems...)
		selected = append(selected, actionItems...)
		selected = append(selected, questionItems...)
		selected = append(selected, attentionItems...)
		sortItemsNewest(selected)
	case BucketOutbox:
		selected = outboxItems
	case BucketAction:
		selected = actionItems
	case BucketQuestion:
		selected = questionItems
	case BucketAttention:
		selected = attentionItems
	}
	truncated := len(selected) > capN
	if len(selected) > capN {
		selected = selected[:capN]
	}
	if len(selected) > limit {
		selected = selected[:limit]
	}
	if selected == nil {
		selected = []Item{}
	}
	return Result{
		Counts:          counts,
		Truncated:       truncated,
		Items:           selected,
		OutboxHydration: outboxHydration,
	}, nil
}

// listResolved queries morning.db terminal history directly without ever reading workflow.db.
func (s *Service) listResolved(ctx context.Context, q Query, limit int) (Result, error) {
	var beforeAt *time.Time
	var beforeID string
	if q.Cursor != "" {
		tVal, idVal, cErr := decodeResolvedCursor(q.Cursor)
		if cErr != nil {
			return Result{}, errors.ErrInvalidArgument.New("Invalid cursor")
		}
		beforeAt = &tVal
		beforeID = idVal
	}
	keys, obs, pas, hasMore, rErr := s.store.ResolvedAttentionMorningDB(ctx, q.BotID, q.Q, beforeAt, beforeID, limit)
	if rErr != nil {
		return Result{}, rErr
	}
	resOutboxList := make([]model.Outbox, 0, len(obs))
	var resBotIDs []base.BotID
	var resAutoIDs []base.TaskID
	for _, ob := range obs {
		resOutboxList = append(resOutboxList, ob)
		if ob.BotID != "" {
			resBotIDs = append(resBotIDs, base.BotID(ob.BotID))
		}
		if ob.AutomationID != "" {
			resAutoIDs = append(resAutoIDs, base.TaskID(ob.AutomationID))
		}
	}
	for _, pa := range pas {
		if pa.BotID != "" {
			resBotIDs = append(resBotIDs, pa.BotID)
		}
		if pa.AutomationID != "" {
			resAutoIDs = append(resAutoIDs, pa.AutomationID)
		}
	}
	resBots, err := s.store.BotsByIDs(ctx, resBotIDs)
	if err != nil {
		return Result{}, err
	}
	resAutos, err := s.store.AutomationsByIDs(ctx, resAutoIDs)
	if err != nil {
		return Result{}, err
	}
	var resHydration model.OutboxHydration
	if s.outbox != nil && len(resOutboxList) > 0 {
		resHydration, err = s.outbox.HydrateTasks(ctx, resOutboxList, nil)
		if err != nil {
			return Result{}, err
		}
	}

	items := make([]Item, 0, len(keys))
	for _, k := range keys {
		switch k.Kind {
		case "outbox":
			ob, ok := obs[k.ID]
			if !ok {
				continue
			}
			obCopy := ob
			bName := cmp.Or(resHydration.BotNames[ob.BotID], resBots[base.BotID(ob.BotID)].Name)
			aName := resAutos[base.TaskID(ob.AutomationID)].Name
			items = append(items, Item{
				ID:             ob.ID,
				Bucket:         BucketResolved,
				Kind:           "outbox",
				Title:          cmp.Or(ob.Name, aName, ob.ID),
				Summary:        cmp.Or(ob.Reason, ob.CancelReason, ob.Status),
				Status:         ob.Status,
				BotID:          ob.BotID,
				BotName:        bName,
				AutomationID:   ob.AutomationID,
				AutomationName: aName,
				RunID:          ob.RunID,
				CreatedAt:      ob.CreatedAt,
				UpdatedAt:      ob.UpdatedAt,
				Outbox:         &obCopy,
				OutboxTargets:  resHydration.Targets[ob.ID],
			})
		case "pending_action":
			pa, ok := pas[base.PendingActionID(k.ID)]
			if !ok {
				continue
			}
			paCopy := morningtool.RedactPendingAction(pa)
			bName := resBots[pa.BotID].Name
			aName := resAutos[pa.AutomationID].Name
			items = append(items, Item{
				ID:             string(pa.ID),
				Bucket:         BucketResolved,
				Kind:           "pending_action",
				Title:          cmp.Or(pa.ToolTitle, pa.ToolID),
				Summary:        cmp.Or(pa.RejectReason, pa.ResolveNote, pa.ErrorMessage, pa.State),
				Status:         pa.State,
				BotID:          string(pa.BotID),
				BotName:        bName,
				AutomationID:   string(pa.AutomationID),
				AutomationName: aName,
				RunID:          string(pa.RunID),
				CreatedAt:      pa.CreatedAt,
				UpdatedAt:      pa.UpdatedAt,
				PendingAction:  &paCopy,
			})
		}
	}
	nextCursor := ""
	if hasMore && len(keys) > 0 {
		last := keys[len(keys)-1]
		nextCursor = encodeResolvedCursor(last.UpdatedAt, last.ID)
	}
	return Result{
		Items:           items,
		NextCursor:      nextCursor,
		OutboxHydration: resHydration,
	}, nil
}

func sortItemsNewest(items []Item) {
	slices.SortStableFunc(items, func(a, b Item) int {
		if !a.UpdatedAt.Equal(b.UpdatedAt) {
			if a.UpdatedAt.After(b.UpdatedAt) {
				return -1
			}
			return 1
		}
		return cmp.Compare(b.ID, a.ID)
	})
}

func encodeResolvedCursor(at time.Time, id string) string {
	raw := strconv.FormatInt(at.UTC().UnixMicro(), 10) + "|" + id
	return base64.RawURLEncoding.EncodeToString([]byte(raw))
}

func decodeResolvedCursor(cursor string) (time.Time, string, error) {
	raw, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		return time.Time{}, "", err
	}
	microStr, id, ok := strings.Cut(string(raw), "|")
	if !ok || id == "" {
		return time.Time{}, "", errors.ErrInvalidArgument
	}
	micro, err := strconv.ParseInt(microStr, 10, 64)
	if err != nil {
		return time.Time{}, "", err
	}
	return time.UnixMicro(micro).UTC(), id, nil
}

func activeDeferredCardSessionID(card model.ActiveDeferredCard) string {
	if card.SessionID != "" {
		return card.SessionID
	}
	if card.Approval != nil && card.Approval.SessionID != "" {
		return card.Approval.SessionID
	}
	if card.Question != nil && card.Question.SessionID != "" {
		return card.Question.SessionID
	}
	return ""
}
