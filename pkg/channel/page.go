package channel

import (
	"cmp"
	"encoding/base64"
	"encoding/json/v2"
	"slices"

	"github.com/vibeidle/morning/pkg/channel/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// EncodeCursor encodes a source-owned cursor value; it does not authenticate it.
func EncodeCursor(value any) (string, error) {
	raw, err := json.Marshal(value)
	if err != nil {
		return "", err
	}
	token := base64.RawURLEncoding.EncodeToString(raw)
	if len(token) > 4096 {
		return "", errors.ErrInvalidArgument.New("Cursor exceeds 4096 bytes.")
	}
	return token, nil
}

// DecodeCursor strictly decodes one source-owned value, rejecting oversized tokens.
func DecodeCursor(token string, value any) error {
	if len(token) > 4096 {
		return errors.ErrInvalidArgument.New("Cursor exceeds 4096 bytes.")
	}
	raw, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil || json.Unmarshal(raw, value, json.RejectUnknownMembers(true)) != nil {
		return errors.ErrInvalidArgument.New("Invalid cursor.")
	}
	return nil
}

// PageResult is a bidirectional page in ascending source order.
type PageResult[T any] struct {
	// Items is empty rather than null when no records match.
	Items []T `json:"items"`
	// Pagination is scoped to this exact source query.
	Pagination model.Pagination `json:"pagination"`
	// Total is available because Page operates on a complete in-memory slice.
	Total *int64 `json:"total"`
}

type pageCursor struct {
	Version  int    `json:"v"`
	Scope    string `json:"scope"`
	Position string `json:"position"`
}

const (
	// MaxItemBytes is the encoding limit for one Session, Message, or Submessage; sources must not exceed it.
	MaxItemBytes = 3670016
	// MaxPageBytes is the general protocol limit for the final uncompressed success envelope.
	MaxPageBytes = 4194304
)

// Page selects a keyset page from items already sorted by a unique ascending
// position. Scope must bind all filters and the source generation. Budget is the
// serialized items-array soft target in bytes (zero uses 3.5 MiB); callers reserve
// the remaining response budget for pagination and still check the final container.
// A single item may exceed the soft target up to [MaxItemBytes] so that a legal
// large record is returned as a one-item page instead of being rejected or skipped.
// An explicit budget below [MaxItemBytes] also limits the first item, including the array brackets.
func Page[T any](items []T, query model.PageQuery, scope string, position func(T) string, budget int) (PageResult[T], error) {
	result := PageResult[T]{Items: []T{}, Total: new(int64(len(items)))}
	if query.Limit < 0 || query.Limit > 500 || query.After != "" && query.Before != "" || query.After == "END" || budget < 0 || budget == 1 {
		return result, errors.ErrInvalidArgument
	}
	limit := cmp.Or(query.Limit, 100)
	budget = cmp.Or(budget, 7<<19)
	var anchor pageCursor
	token := cmp.Or(query.After, query.Before)
	if token != "" && token != "END" {
		if err := DecodeCursor(token, &anchor); err != nil {
			return result, err
		}
		if anchor.Version != 1 || anchor.Scope != scope {
			return result, errors.ErrInvalidArgument.New("Cursor belongs to another query.")
		}
	}
	begin, end := 0, len(items)
	if query.After != "" {
		begin, _ = slices.BinarySearchFunc(items, anchor.Position, func(item T, key string) int { return cmp.Compare(position(item), key) })
		for begin < end && position(items[begin]) <= anchor.Position {
			begin++
		}
	}
	if query.Before != "" && query.Before != "END" {
		end, _ = slices.BinarySearchFunc(items, anchor.Position, func(item T, key string) int { return cmp.Compare(position(item), key) })
	}
	reverse := query.Before != ""
	used := 2
	first, last := end, end
	if !reverse {
		first, last = begin, begin
	}
	for last-first < limit && first >= begin && last <= end {
		index := last
		if reverse {
			index = first - 1
		}
		if index < begin || index >= end {
			break
		}
		raw, err := json.Marshal(items[index])
		if err != nil {
			return result, err
		}
		if len(raw) > MaxItemBytes {
			return result, errors.ErrInvalidArgument.New("An item exceeds the record byte limit.")
		}
		cost := len(raw)
		if last > first {
			cost++
		}
		single := false
		if used+cost > budget {
			if first != last {
				break
			}
			if budget < MaxItemBytes {
				return result, errors.ErrInvalidArgument.New("An item exceeds the page byte budget.")
			}
			single = true
		} else {
			used += cost
		}
		if reverse {
			first--
		} else {
			last++
		}
		if single {
			break
		}
	}
	result.Items = append(result.Items, items[first:last]...)
	if first < last {
		result.Pagination.HasMoreBefore = first > 0
		result.Pagination.HasMoreAfter = last < len(items)
		cursor := func(item T) (string, error) {
			return EncodeCursor(pageCursor{Version: 1, Scope: scope, Position: position(item)})
		}
		var err error
		if result.Pagination.HasMoreBefore {
			result.Pagination.BeforeCursor, err = cursor(items[first])
			if err != nil {
				return result, err
			}
		}
		if result.Pagination.HasMoreAfter {
			result.Pagination.AfterCursor, err = cursor(items[last-1])
			if err != nil {
				return result, err
			}
		}
	} else if token != "" && token != "END" {
		index, found := slices.BinarySearchFunc(items, anchor.Position, func(item T, key string) int { return cmp.Compare(position(item), key) })
		result.Pagination.HasMoreBefore = index > 0
		if found {
			index++
		}
		result.Pagination.HasMoreAfter = index < len(items)
		if result.Pagination.HasMoreBefore {
			result.Pagination.BeforeCursor = token
		}
		if result.Pagination.HasMoreAfter {
			result.Pagination.AfterCursor = token
		}
	}
	return result, nil
}
