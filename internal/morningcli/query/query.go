// Package query combines pure database/sql location indexes from sessions.db with Body-From-Source reads,
// applying protocol pagination, byte-budgeted short pages, and single-session refresh on source drift.
package query

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"fmt"
	"os"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/rs/zerolog"

	"github.com/vibeidle/morning/internal/morningcli/store"
	"github.com/vibeidle/morning/pkg/channel"
	channelmodel "github.com/vibeidle/morning/pkg/channel/model"
	"github.com/vibeidle/morning/pkg/errors"
)

const (
	// DefaultLimit is the session/message/submessage list count when limit is unspecified.
	DefaultLimit = 20
	// MaxLimit is the maximum number of records per page.
	MaxLimit = 500
	// pageBudget is the soft target for assembling the items array; channel.Page validates the hard per-item limit.
	pageBudget = 7 << 19
	// positionTimeLayout uses fixed-length fractional seconds so position strings sort lexicographically by time.
	positionTimeLayout = "2006-01-02T15:04:05.000000000Z07:00"
	positionTimeLen    = 30
	descendingTimeLen  = 20
	pageBatch          = 32
	// defaultStaleRunningAfter matches scan.HotWindow: an unclosed "running" tail turn with no activity
	// for longer than this window is normalized to "interrupted" on read without rewriting sessions.db.
	defaultStaleRunningAfter = 15 * time.Minute
)

// SourceReader reconstructs protocol records from decoded store refs and on-demand source disk reads.
type SourceReader interface {
	Messages(context.Context, []store.MessageRow, []store.MessageRefs) ([]channelmodel.Message, error)
	Submessages(context.Context, []store.BlockRef) ([]channelmodel.Submessage, error)
}

// RefreshFunc refreshes ONLY the target single session group (ownerID != "") on ErrSourceChanged (Section 0.3 #6).
type RefreshFunc func(ctx context.Context, agent, ownerID string) error

// Reader queries sessions.db via pure database/sql (default SQLite cache_size, M16) and reads bodies on demand.
type Reader struct {
	db                *sql.DB
	store             *store.Store
	sources           map[string]SourceReader
	refresh           RefreshFunc
	agent             string
	generation        int64
	scope             string
	logger            zerolog.Logger
	now               func() time.Time
	staleRunningAfter time.Duration
	gateMu            sync.RWMutex
	sourceGate        func(context.Context) error
	stat              func(string) (os.FileInfo, error)
	isUnavailableUNC  func(string, error) bool
	// tooLarge counts items rejected by this process for exceeding the item limit; it contains no bodies.
	tooLarge atomic.Int64
}

// SetSourceGate installs an optional liveness check invoked before reading live source files.
func (r *Reader) SetSourceGate(gate func(context.Context) error) {
	r.gateMu.Lock()
	r.sourceGate = gate
	r.gateMu.Unlock()
}

func (r *Reader) getSourceGate() func(context.Context) error {
	r.gateMu.RLock()
	defer r.gateMu.RUnlock()
	return r.sourceGate
}

// PageOptions holds cursor pagination parameters shared by the three list types; zero Limit uses DefaultLimit.
type PageOptions struct {
	Limit  int
	After  string
	Before string
}

// SessionOptions holds session list filters and pagination.
type SessionOptions struct {
	PageOptions
	Filter string
}

// MessageOptions holds message list filters and pagination.
type MessageOptions struct {
	PageOptions
	Subsession string
	Sender     string
	Start      string
	End        string
	Type       string
	Keyword    string
}

// Open opens a dedicated pure database/sql read-only pool to sessions.db (default cache_size, M16).
func Open(ctx context.Context, st *store.Store, sources map[string]SourceReader, refresh RefreshFunc, logger zerolog.Logger) (*Reader, error) {
	if st == nil {
		return nil, errors.ErrInternal.New("The local store is unavailable")
	}
	home, scope := st.Home(), st.ChannelScope()
	if scope == "" {
		return nil, errors.ErrInternal.New("The index scope is empty")
	}
	db, err := store.OpenSessionsReadOnly(ctx, store.SessionsPath(home), 0)
	if err != nil {
		return nil, errors.ErrInternal.Wrap(err, "Cannot open the local index for reading")
	}
	var genStr string
	if err := db.QueryRowContext(ctx, `SELECT value FROM index_meta WHERE key = 'generation'`).Scan(&genStr); err != nil {
		_ = db.Close()
		return nil, errors.ErrInternal.Wrap(err, "Cannot read the local index generation")
	}
	generation, err := strconv.ParseInt(genStr, 10, 64)
	if err != nil {
		_ = db.Close()
		return nil, errors.ErrInternal.Wrap(err, "The local index generation is not a number")
	}
	var agent string
	_ = db.QueryRowContext(ctx, `SELECT value FROM index_meta WHERE key = 'agent'`).Scan(&agent)
	if agent == "" && len(sources) == 1 {
		for a := range sources {
			agent = a
		}
	}
	return &Reader{
		db:                db,
		store:             st,
		sources:           sources,
		refresh:           refresh,
		agent:             agent,
		generation:        generation,
		scope:             scope,
		logger:            logger,
		now:               time.Now,
		staleRunningAfter: defaultStaleRunningAfter,
	}, nil
}

func (r *Reader) nowTime() time.Time {
	if r != nil && r.now != nil {
		return r.now()
	}
	return time.Now()
}

func (r *Reader) staleWindow() time.Duration {
	if r != nil && r.staleRunningAfter > 0 {
		return r.staleRunningAfter
	}
	return defaultStaleRunningAfter
}

// Close releases the read-only pool and is safe to call repeatedly.
func (r *Reader) Close() error {
	if r == nil || r.db == nil {
		return nil
	}
	db := r.db
	r.db = nil
	return db.Close()
}

func (r *Reader) agentForSession(sessionID string) string {
	if prefix, _, ok := cutColon(sessionID); ok && prefix != "" {
		if _, exists := r.sources[prefix]; exists {
			return prefix
		}
	}
	if r.agent != "" {
		return r.agent
	}
	for a := range r.sources {
		return a
	}
	return ""
}

func cutColon(s string) (string, string, bool) {
	for i := 0; i < len(s); i++ {
		if s[i] == ':' {
			return s[:i], s[i+1:], true
		}
	}
	return "", "", false
}

func parseSessionFilter(raw string) (string, string, error) {
	if raw == "" {
		raw = "{}"
	}
	canonical, err := channelmodel.NormalizeFilter([]byte(raw))
	if err != nil {
		return "", "", ErrInvalidQuery.Wrap(err, "The session filter is invalid.")
	}
	var filter struct {
		CWD *string `json:"cwd"`
	}
	if err := json.Unmarshal([]byte(canonical), &filter, json.RejectUnknownMembers(true)); err != nil {
		return "", "", ErrInvalidQuery.New("The session filter only supports the cwd field.")
	}
	var cwd string
	if filter.CWD != nil {
		if *filter.CWD == "" {
			return "", "", ErrInvalidQuery.New("The session filter cwd must be nonempty.")
		}
		cwd = *filter.CWD
	}
	digest := sha256.Sum256([]byte(canonical))
	return cwd, hex.EncodeToString(digest[:]), nil
}

func (r *Reader) queryScope(kind string, fields ...string) string {
	hasher := sha256.New()
	hasher.Write([]byte(kind))
	for _, field := range append([]string{r.scope}, fields...) {
		hasher.Write([]byte{0})
		hasher.Write([]byte(strconv.Itoa(len(field))))
		hasher.Write([]byte{':'})
		hasher.Write([]byte(field))
	}
	return "morning-cli/" + strconv.FormatInt(r.generation, 10) + "/" + hex.EncodeToString(hasher.Sum(nil))
}

func validatePage(opts PageOptions) (channelmodel.PageQuery, error) {
	limit := opts.Limit
	if limit == 0 {
		limit = DefaultLimit
	}
	if limit < 1 || limit > MaxLimit {
		return channelmodel.PageQuery{}, ErrInvalidQuery.Newf("limit must be between 1 and %d", MaxLimit)
	}
	if opts.After != "" && opts.Before != "" {
		return channelmodel.PageQuery{}, ErrInvalidQuery.New("after and before are mutually exclusive.")
	}
	if opts.After == "END" {
		return channelmodel.PageQuery{}, ErrInvalidQuery.New("after cannot be END.")
	}
	return channelmodel.PageQuery{Limit: limit, After: opts.After, Before: opts.Before}, nil
}

func cursorPosition(token string) (string, error) {
	var shape struct {
		Version  int    `json:"v"`
		Scope    string `json:"scope"`
		Position string `json:"position"`
	}
	if err := channel.DecodeCursor(token, &shape); err != nil {
		return "", ErrInvalidQuery.Wrap(err, "The page cursor is invalid.")
	}
	if shape.Position == "" {
		return "", ErrInvalidQuery.New("The page cursor is invalid.")
	}
	return shape.Position, nil
}

func validateCursor(token, scope string) error {
	if token == "" || token == "END" {
		return nil
	}
	var shape struct {
		Version  int    `json:"v"`
		Scope    string `json:"scope"`
		Position string `json:"position"`
	}
	if err := channel.DecodeCursor(token, &shape); err != nil {
		return ErrInvalidQuery.Wrap(err, "The page cursor is invalid.")
	}
	if shape.Version != 1 || shape.Scope != scope {
		return ErrInvalidQuery.New("The cursor belongs to another query or an older index generation.")
	}
	return nil
}

type pageCollector[T any] struct {
	limit int
	used  int
	items []T
	more  bool
}

func (c *pageCollector[T]) add(item T) (bool, error) {
	if len(c.items) >= c.limit {
		c.more = true
		return true, nil
	}
	raw, err := json.Marshal(item)
	if err != nil {
		return false, errors.ErrInternal.Wrap(err, "Cannot encode the local record")
	}
	if len(raw) > channel.MaxItemBytes {
		return false, ErrRecordTooLarge.New("record_too_large")
	}
	cost := len(raw)
	if len(c.items) > 0 {
		cost++
	}
	if len(c.items) > 0 && c.used+cost > pageBudget {
		c.more = true
		return true, nil
	}
	c.items = append(c.items, item)
	c.used += cost
	return false, nil
}

func (r *Reader) finishPage[T any](
	items []T,
	pq channelmodel.PageQuery,
	scope string,
	position func(T) string,
	reverse bool,
	more bool,
	total *int64,
) (channel.PageResult[T], error) {
	result := channel.PageResult[T]{Items: []T{}, Total: total}
	if reverse {
		slices.Reverse(items)
	}
	result.Items = append(result.Items, items...)
	token := pq.After
	if token == "" {
		token = pq.Before
	}
	if len(items) > 0 {
		if reverse {
			result.Pagination.HasMoreBefore = more
			result.Pagination.HasMoreAfter = pq.Before != "" && pq.Before != "END"
		} else {
			result.Pagination.HasMoreAfter = more
			result.Pagination.HasMoreBefore = pq.After != ""
		}
	} else if pq.After != "" {
		result.Pagination.HasMoreBefore = true
	} else if pq.Before != "" && pq.Before != "END" {
		result.Pagination.HasMoreAfter = true
	}
	cursor := func(value T) (string, error) {
		return channel.EncodeCursor(struct {
			Version  int    `json:"v"`
			Scope    string `json:"scope"`
			Position string `json:"position"`
		}{Version: 1, Scope: scope, Position: position(value)})
	}
	var err error
	if result.Pagination.HasMoreBefore {
		if len(items) > 0 {
			result.Pagination.BeforeCursor, err = cursor(items[0])
		} else {
			result.Pagination.BeforeCursor = token
		}
		if err != nil {
			return result, errors.ErrInternal.Wrap(err, "Cannot encode the local page cursor")
		}
	}
	if result.Pagination.HasMoreAfter {
		if len(items) > 0 {
			result.Pagination.AfterCursor, err = cursor(items[len(items)-1])
		} else {
			result.Pagination.AfterCursor = token
		}
		if err != nil {
			return result, errors.ErrInternal.Wrap(err, "Cannot encode the local page cursor")
		}
	}
	return result, nil
}

// RecordTooLargeCount returns this process's count of rejected oversized items.
func (r *Reader) RecordTooLargeCount() int64 {
	if r == nil {
		return 0
	}
	return r.tooLarge.Load()
}

func (r *Reader) tooLargeError(resource string) error {
	r.tooLarge.Add(1)
	r.logger.Warn().
		Str("event", "record_too_large").
		Str("resource", resource).
		Msg("The local index contains a record larger than the protocol item limit")
	return ErrRecordTooLarge.New("record_too_large")
}

func (r *Reader) checkItem(value any, resource string) error {
	raw, err := json.Marshal(value)
	if err != nil {
		return errors.ErrInternal.Wrap(err, "Cannot encode the local record")
	}
	if len(raw) <= channel.MaxItemBytes {
		return nil
	}
	return r.tooLargeError(resource)
}

func messagePosition(item channelmodel.Message) string {
	return item.Time.UTC().Format(positionTimeLayout) + item.ID
}

func sessionPosition(item channelmodel.Session) string {
	return sessionTimeKey(item.LastMessageTime) + item.ID
}

// sessionTimeKey uses explicit store.TimeToUnixNano (Section 0.3 #1) so zero times map deterministically to 0.
func sessionTimeKey(value time.Time) string {
	inverted := ^(uint64(store.TimeToUnixNano(value)) + 1<<63)
	return fmt.Sprintf("%020d", inverted)
}

func parseSessionPosition(position string) (time.Time, string, bool) {
	if len(position) < descendingTimeLen {
		return time.Time{}, "", false
	}
	inverted, err := strconv.ParseUint(position[:descendingTimeLen], 10, 64)
	if err != nil {
		return time.Time{}, "", false
	}
	nanos := int64(^inverted - 1<<63)
	return store.UnixNanoToTime(nanos), position[descendingTimeLen:], true
}

func parseTimePosition(position string) (time.Time, string, bool) {
	if len(position) < positionTimeLen {
		return time.Time{}, "", false
	}
	value, err := time.Parse(positionTimeLayout, position[:positionTimeLen])
	if err != nil {
		return time.Time{}, "", false
	}
	return value.UTC(), position[positionTimeLen:], true
}

func parseSubmessagePosition(position string) (int64, string, bool) {
	if len(position) < 19 {
		return 0, "", false
	}
	value, err := strconv.ParseInt(position[:19], 10, 64)
	if err != nil {
		return 0, "", false
	}
	return value - 1<<62, position[19:], true
}

func submessagePosition(item channelmodel.Submessage) string {
	return formatPosition(item.Position) + item.ID
}

func formatPosition(position int64) string {
	return strconv.FormatInt(position+1<<62, 10)
}

func marshalPayload(raw []byte) jsontext.Value {
	if len(raw) == 0 {
		return nil
	}
	return jsontext.Value(append([]byte(nil), raw...))
}

func parseTime(raw string) time.Time {
	if raw == "" {
		return time.Time{}
	}
	value, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		return time.Time{}
	}
	return value.UTC()
}
