package chat

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"slices"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

func (a *access) confirmReceipt(ctx context.Context, message llm.Message) error {
	var receipt model.RunReceipt
	text := message.Text()
	if json.Unmarshal([]byte(text), &receipt, json.RejectUnknownMembers(true)) != nil || receipt.RunID.Validate() != nil || len(receipt.Summary) == 0 {
		return nil
	}
	assignment, err := a.s.store.Assignment(ctx, receipt.RunID)
	if errors.Is(err, errors.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	entryID := base.AgentEntryID(assignment.RequestKey)
	if assignment.Subject != a.cfg.Subject || entryID.Validate() != nil {
		return nil
	}
	cfg, err := assignment.Config.Decode[model.RunConfig]()
	if err != nil {
		return err
	}
	session := chatSessionRef(a.cfg).SessionID
	if session == "" || cfg.OneOff == nil || cfg.ChatWakeOrigin().SessionID != session || cfg.OneOff.Receipt.RunID != receipt.RunID {
		return nil
	}
	entry, err := a.s.agents.Store().Entry(ctx, entryID)
	if errors.Is(err, errors.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if entry.SessionID != a.handle.SessionID || entry.InputEntryID != a.handle.InputEntryID || entry.Role != "tool" || entry.Status != "succeeded" || entry.ProviderCallID != message.ToolCallID {
		return nil
	}
	messages, err := a.s.agents.Store().EntryMessages(ctx, entry)
	if err != nil || len(messages) != 1 || messages[0].Text() != text {
		return err
	}
	matches, err := matchesReceipt(text, cfg.OneOff.Receipt)
	if err != nil || !matches {
		return err
	}
	if err := a.s.store.ReserveChatDelivery(ctx, session, receipt.RunID); err != nil {
		return err
	}
	if !slices.Contains(a.runIDs, receipt.RunID) {
		a.runIDs = append(a.runIDs, receipt.RunID)
	}
	return nil
}

func matchesReceipt(text string, receipt model.RunReceipt) (bool, error) {
	expected, err := sqltype.EncodeJSON(receipt)
	if err != nil {
		return false, err
	}
	actual, err := sqltype.ParseJSON([]byte(text))
	return err == nil && bytes.Equal(actual.Bytes(), expected.Bytes()), nil
}
