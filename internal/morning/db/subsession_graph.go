package db

import (
	stderrors "errors"

	"gorm.io/gorm"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
)

// validateMessageGraph rejects direct self-loops in anchor arrays and cycles that make an ancestor subsession a child again.
// Unknown ancestor chains stop at available data without preventing later events from filling gaps.
func validateMessageGraph(tx *gorm.DB, row model.Message, batch graphBatch) error {
	if row.Subsessions.IsSQLNull() {
		return nil
	}
	items, err := row.DecodeSubsessions()
	if err != nil {
		return err
	}
	if err := model.ValidateSubsessions(items); err != nil {
		return err
	}
	for _, item := range items {
		if batch.conflicts[row.SessionID+"\x00"+item.ID] {
			return model.ErrInvalidSubsessionGraph
		}
		if row.SubsessionID != "" && row.SubsessionID == item.ID {
			return model.ErrInvalidSubsessionGraph
		}
		ancestor, err := isAncestorThread(tx, row.ChannelID, row.SessionID, item.ID, row.SubsessionID, batch)
		if err != nil {
			return err
		}
		if ancestor {
			return model.ErrInvalidSubsessionGraph
		}
	}
	return nil
}

// validateSubsessionAnchor requires the anchor message to belong to the same root session and the subsession to be absent from the anchor's ancestor chain.
func validateSubsessionAnchor(tx *gorm.DB, row model.Subsession) error {
	if row.AnchorMessageID == "" {
		return nil
	}
	var anchor model.Message
	err := tx.Where("channel_id = ? AND session_id = ? AND id = ?", row.ChannelID, row.SessionID, row.AnchorMessageID).First(&anchor).Error
	if stderrors.Is(err, gorm.ErrRecordNotFound) {
		var elsewhere int64
		if err := tx.Model(&model.Message{}).Where("channel_id = ? AND session_id <> ? AND id = ?", row.ChannelID, row.SessionID, row.AnchorMessageID).Count(&elsewhere).Error; err != nil {
			return err
		}
		if elsewhere > 0 {
			return model.ErrInvalidSubsessionGraph
		}
		return nil
	}
	if err != nil {
		return err
	}
	if anchor.SubsessionID == row.ID {
		return model.ErrInvalidSubsessionGraph
	}
	ancestor, err := isAncestorThread(tx, row.ChannelID, row.SessionID, row.ID, anchor.SubsessionID, graphBatch{})
	if err != nil {
		return err
	}
	if ancestor {
		return model.ErrInvalidSubsessionGraph
	}
	return nil
}

// graphBatch contains not-yet-persisted messages from one write so cycles can be detected within a page before persistence.
type graphBatch struct {
	messages  map[string]model.Message
	anchors   map[string]string
	conflicts map[string]bool
}

func newGraphBatch(rows []model.Message) graphBatch {
	batch := graphBatch{messages: make(map[string]model.Message, len(rows)), anchors: make(map[string]string), conflicts: make(map[string]bool)}
	for _, row := range rows {
		batch.messages[row.SessionID+"\x00"+row.ID] = row
		if row.Subsessions.IsSQLNull() {
			continue
		}
		items, err := row.DecodeSubsessions()
		if err != nil {
			continue
		}
		for _, item := range items {
			key := row.SessionID + "\x00" + item.ID
			if previous, ok := batch.anchors[key]; ok && previous != row.ID {
				batch.conflicts[key] = true
				continue
			}
			batch.anchors[key] = row.ID
		}
	}
	return batch
}

// isAncestorThread follows the anchor message's subsession ancestry looking for target; stop at unknown subsessions and treat repeated nodes as cycles.
func isAncestorThread(tx *gorm.DB, channelID base.ChannelID, sessionID, target, start string, batch graphBatch) (bool, error) {
	seen := make(map[string]bool)
	for current := start; current != ""; {
		if current == target {
			return true, nil
		}
		if seen[current] {
			return true, nil
		}
		seen[current] = true
		anchorID, err := graphAnchor(tx, channelID, sessionID, current, batch)
		if err != nil || anchorID == "" {
			return false, err
		}
		anchor, ok := batch.messages[sessionID+"\x00"+anchorID]
		if !ok {
			err = tx.Where("channel_id = ? AND session_id = ? AND id = ?", channelID, sessionID, anchorID).First(&anchor).Error
			if stderrors.Is(err, gorm.ErrRecordNotFound) {
				return false, nil
			}
			if err != nil {
				return false, err
			}
		}
		current = anchor.SubsessionID
	}
	return false, nil
}

func graphAnchor(tx *gorm.DB, channelID base.ChannelID, sessionID, threadID string, batch graphBatch) (string, error) {
	if anchorID, ok := batch.anchors[sessionID+"\x00"+threadID]; ok {
		return anchorID, nil
	}
	var thread model.Subsession
	err := tx.Where("channel_id = ? AND session_id = ? AND id = ?", channelID, sessionID, threadID).First(&thread).Error
	if stderrors.Is(err, gorm.ErrRecordNotFound) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return thread.AnchorMessageID, nil
}
