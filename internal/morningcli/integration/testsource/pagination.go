package testsource

import (
	"cmp"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"slices"
	"strings"
	"time"

	"github.com/vibeidle/morning/pkg/channel"
	channelmodel "github.com/vibeidle/morning/pkg/channel/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// pageInput holds pagination parameters shared by the test source's three directory list types.
type pageInput struct {
	After  string `json:"after"`
	Before string `json:"before"`
	Limit  int    `json:"limit"`
}

func (p pageInput) pagination() pageQuery {
	return pageQuery(p)
}

type pageQuery struct {
	After  string
	Before string
	Limit  int
}

// cursor binds the source, filter scope, and position; it cannot continue after source restart or filter changes.
type cursor struct {
	Version  int       `json:"v"`
	Scope    string    `json:"s"`
	ID       string    `json:"id"`
	Time     time.Time `json:"t,omitzero"`
	Position int64     `json:"p,omitzero"`
}

type itemRef struct {
	ID       string
	Time     time.Time
	Position int64
}

func encodeCursor(value cursor) string {
	value.Version = 1
	raw, _ := json.Marshal(value)
	return base64.RawURLEncoding.EncodeToString(raw)
}

func decodeCursor(raw, scope string) (cursor, error) {
	var value cursor
	if len(raw) > 4096 {
		return value, errors.ErrInvalidArgument.New("Invalid pagination cursor.")
	}
	data, err := base64.RawURLEncoding.DecodeString(raw)
	if err == nil {
		err = json.Unmarshal(data, &value, json.RejectUnknownMembers(true))
	}
	if err != nil || value.Version != 1 || value.Scope != scope || value.ID == "" {
		return cursor{}, errors.ErrInvalidArgument.New("Invalid pagination cursor.")
	}
	return value, nil
}

// paginate returns a page from sorted source records; before reads backward from the anchor while preserving forward order within the page.
func paginate(scope string, items []itemRef, q pageQuery, newest bool) ([]itemRef, channelmodel.Pagination, error) {
	var pagination channelmodel.Pagination
	if q.After == "END" || q.After != "" && q.Before != "" || len(q.After) > 4096 || len(q.Before) > 4096 || q.Limit < 0 || q.Limit > 500 {
		return nil, pagination, errors.ErrInvalidArgument.New("Invalid page query.")
	}
	limit := q.Limit
	if limit == 0 {
		limit = 100
	}
	compare := func(a, b itemRef) int {
		return cmp.Or(cmp.Compare(a.Position, b.Position), a.Time.Compare(b.Time), strings.Compare(a.ID, b.ID))
	}
	anchor := itemRef{}
	token := cmp.Or(q.After, q.Before)
	if token != "" && token != "END" {
		value, err := decodeCursor(token, scope)
		if err != nil {
			return nil, pagination, err
		}
		anchor = itemRef{ID: value.ID, Time: value.Time, Position: value.Position}
	}
	begin, end := 0, len(items)
	if q.After != "" {
		begin = sortSearch(len(items), func(i int) bool { return compare(items[i], anchor) > 0 })
	}
	if q.Before != "" && q.Before != "END" {
		end = sortSearch(len(items), func(i int) bool { return compare(items[i], anchor) >= 0 })
	}
	if q.Before != "" || q.After == "" && newest {
		begin = max(begin, end-limit)
	} else {
		end = min(end, begin+limit)
	}
	selected := items[begin:end]
	pagination.HasMoreBefore = begin > 0
	pagination.HasMoreAfter = end < len(items)
	first, last := anchor, anchor
	if len(selected) > 0 {
		first, last = selected[0], selected[len(selected)-1]
	}
	if pagination.HasMoreBefore {
		pagination.BeforeCursor = encodeCursor(cursor{Scope: scope, ID: first.ID, Time: first.Time, Position: first.Position})
	}
	if pagination.HasMoreAfter {
		pagination.AfterCursor = encodeCursor(cursor{Scope: scope, ID: last.ID, Time: last.Time, Position: last.Position})
	}
	return selected, pagination, nil
}

// sortSearch returns the first index satisfying the condition, equivalent to sort.Search without depending on a closure-based search implementation.
func sortSearch(length int, predicate func(int) bool) int {
	low, high := 0, length
	for low < high {
		middle := int(uint(low+high) >> 1)
		if predicate(middle) {
			high = middle
		} else {
			low = middle + 1
		}
	}
	return low
}

// listMessages filters then paginates in ascending time and ID order, reading the latest page by default.
func (s *Source) listMessages(q channelmodel.MessageQuery) (channelmodel.MessagePage, error) {
	result := channelmodel.MessagePage{Items: []channelmodel.Message{}}
	if _, ok := s.session(q.SessionID); !ok {
		return result, errors.ErrNotFound
	}
	if q.After == "END" || q.After != "" && q.Before != "" || q.Limit < 0 || q.Limit > 500 {
		return result, errors.ErrInvalidArgument.New("Invalid message query.")
	}
	start, end, err := messageRange(q.Start, q.End)
	if err != nil {
		return result, errors.ErrInvalidArgument.New("Invalid message time range.")
	}
	scopeData, _ := json.Marshal(struct {
		SessionID    string `json:"sessionID"`
		SubsessionID string `json:"subsessionID"`
		Start        string `json:"start"`
		End          string `json:"end"`
		Type         string `json:"type"`
		SenderID     string `json:"senderID"`
	}{q.SessionID, q.SubsessionID, formatTime(start), formatTime(end), q.Type, q.SenderID})
	sum := sha256.Sum256(scopeData)
	scope := "messages:" + hex.EncodeToString(sum[:8])
	s.mu.Lock()
	messages := slices.Clone(s.messages)
	s.mu.Unlock()
	filtered := make([]itemRef, 0, len(messages))
	byID := make(map[string]channelmodel.Message, len(messages))
	for _, message := range messages {
		if message.SessionID != q.SessionID || message.SubsessionID != q.SubsessionID {
			continue
		}
		if q.Type != "" && message.Type != q.Type || q.SenderID != "" && message.SenderID != q.SenderID {
			continue
		}
		if !start.IsZero() && (message.Time.IsZero() || message.Time.Before(start)) || !end.IsZero() && (message.Time.IsZero() || !message.Time.Before(end)) {
			continue
		}
		filtered = append(filtered, itemRef{ID: message.ID, Time: message.Time})
		byID[message.ID] = message
	}
	slices.SortFunc(filtered, func(a, b itemRef) int { return cmp.Or(a.Time.Compare(b.Time), strings.Compare(a.ID, b.ID)) })
	selected, pagination, err := paginate(scope, filtered, pageQuery{After: q.After, Before: q.Before, Limit: q.Limit}, q.After == "" && q.Start == "")
	if err != nil {
		return result, err
	}
	result.Pagination = pagination
	result.Total = new(int64(len(filtered)))
	for _, ref := range selected {
		result.Items = append(result.Items, byID[ref.ID])
	}
	return result, nil
}

// messageRange parses [start,end), interpreting dates as midnight in the service process's local timezone.
func messageRange(rawStart, rawEnd string) (time.Time, time.Time, error) {
	parse := func(raw string) (time.Time, error) {
		if raw == "" {
			return time.Time{}, nil
		}
		layout := time.RFC3339Nano
		if len(raw) == len(time.DateOnly) {
			layout = time.DateOnly
		}
		value, err := time.ParseInLocation(layout, raw, time.Local)
		if err != nil || value.Year() < 1 || value.Year() > 9999 {
			return time.Time{}, errors.ErrInvalidArgument.New("Invalid message time range.")
		}
		return value, nil
	}
	start, err := parse(rawStart)
	if err != nil {
		return start, time.Time{}, err
	}
	end, err := parse(rawEnd)
	if err != nil {
		return start, end, err
	}
	if !start.IsZero() && !end.IsZero() && !start.Before(end) {
		return start, end, errors.ErrInvalidArgument.New("start must be before end.")
	}
	return start, end, nil
}

func formatTime(value time.Time) string {
	if value.IsZero() {
		return ""
	}
	return value.UTC().Format(time.RFC3339Nano)
}

// session reads a session from the group directory; its preview uses only that session's latest message.
func (s *Source) session(id string) (channelmodel.Session, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	group, ok := s.groups[id]
	value := channelmodel.Session{ID: id, Name: group.Name, GroupID: id}
	for _, message := range s.messages {
		if message.SessionID == id && !message.Time.Before(value.LastMessageTime) {
			value.LastMessageTime = message.Time
			value.Content = message.Content
		}
	}
	return value, ok
}

// group returns group details with all members; the caller must hold the lock.
func (s *Source) group(id string) (channelmodel.Group, bool) {
	value, ok := s.groups[id]
	if !ok {
		return value, false
	}
	value.Members = slices.Clone(s.members[id])
	return value, true
}

// sortedKeys returns map keys in ascending order.
func sortedKeys[T any](values map[string]T) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys
}

// mustJSON encodes source records for event payloads.
func mustJSON(value any) jsontext.Value {
	raw, _ := json.Marshal(value)
	return jsontext.Value(raw)
}

// decode strictly decodes arguments already validated against the tool declaration.
func decode(call *channel.Call, value any) error {
	if err := json.Unmarshal(call.Arguments, value, json.RejectUnknownMembers(true)); err != nil {
		return errors.ErrInvalidArgument.New("Invalid tool arguments.")
	}
	return nil
}
