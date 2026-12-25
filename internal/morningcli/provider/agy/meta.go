package agy

import (
	"context"
	"database/sql"
	"encoding/binary"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/vibeidle/morning/internal/morningcli/provider"
	"github.com/vibeidle/morning/internal/morningcli/scan"
	"github.com/vibeidle/morning/internal/morningcli/store"
)

var errMalformedProto = errors.New("agy: malformed protobuf wire data")

// stepDBInfo holds protobuf-decoded supplement fields for one conversation step from conversations/<id>.db.
type stepDBInfo struct {
	CreatedAt   time.Time
	FinishedAt  time.Time
	ServedModel string
	Input       int64
	Output      int64
	CacheWrite  int64
	CacheRead   int64
	HasUsage    bool
	ResponseID  string
	Deduped     bool // true when superseded by intra-.db or intra-group response_id dedup (M9)
}

type convDBData struct {
	Steps map[int]*stepDBInfo
}

type summaryRow struct {
	Title     string
	Preview   string
	CWD       string
	LastMod   time.Time
	Parent    string
	AgentName string
}

func (r summaryRow) digest() string {
	return r.Title + "\x00" + r.Preview + "\x00" + r.CWD + "\x00" + r.Parent + "\x00" + r.AgentName + "\x00" + strconv.FormatInt(store.TimeToUnixNano(r.LastMod), 10)
}

// pbWalk walks a protobuf message in wire format, skipping unknown/fixed-width fields without codegen.
func pbWalk(b []byte, fn func(num int, v uint64, d []byte)) error {
	for len(b) > 0 {
		tag, n := binary.Uvarint(b)
		if n <= 0 || tag>>3 == 0 {
			return errMalformedProto
		}
		b = b[n:]
		num := int(tag >> 3)
		switch tag & 7 {
		case 0:
			v, n := binary.Uvarint(b)
			if n <= 0 {
				return errMalformedProto
			}
			b = b[n:]
			fn(num, v, nil)
		case 1:
			if len(b) < 8 {
				return errMalformedProto
			}
			b = b[8:]
		case 2:
			l, n := binary.Uvarint(b)
			if n <= 0 || l > uint64(len(b)-n) {
				return errMalformedProto
			}
			fn(num, 0, b[n:n+int(l)])
			b = b[n+int(l):]
		case 5:
			if len(b) < 4 {
				return errMalformedProto
			}
			b = b[4:]
		default:
			return errMalformedProto
		}
	}
	return nil
}

func pbTime(b []byte) time.Time {
	var sec, nanos uint64
	if pbWalk(b, func(num int, v uint64, d []byte) {
		if d != nil {
			return
		}
		switch num {
		case 1:
			sec = v
		case 2:
			nanos = v
		}
	}) != nil {
		return time.Time{}
	}
	if sec == 0 || sec > 1<<40 || nanos >= 1e9 {
		return time.Time{}
	}
	return time.Unix(int64(sec), int64(nanos)).UTC()
}

// stripGeminiDeployment strips a single lowercase deployment letter suffix from gemini-* model IDs
// (e.g. "gemini-3.8-flash-n" -> "gemini-3.8-flash", "gemini-4-argon-d" -> "gemini-4-argon").
func stripGeminiDeployment(m string) string {
	i := strings.LastIndexByte(m, '-')
	if i < 0 || len(m)-i != 2 || m[i+1] < 'a' || m[i+1] > 'z' {
		return m
	}
	base := m[:i]
	if !strings.HasPrefix(base, "gemini-") || len(base) == len("gemini-") {
		return m
	}
	return base
}

// decodeGenMetadata extracts served_model (field 1.19, fallback 1.21/1.22) and last_step_index -> n+1 (field 1.20).
func decodeGenMetadata(b []byte) (model string, stepNext int, hasStepNext bool) {
	var named [3]string
	if pbWalk(b, func(num int, _ uint64, d []byte) {
		if num != 1 || d == nil {
			return
		}
		_ = pbWalk(d, func(n int, _ uint64, sub []byte) {
			if sub == nil {
				return
			}
			switch n {
			case 19:
				named[0] = strings.TrimSpace(string(sub))
			case 21:
				named[1] = strings.TrimSpace(string(sub))
			case 22:
				named[2] = strings.TrimSpace(string(sub))
			case 20:
				var k, v string
				_ = pbWalk(sub, func(kn int, _ uint64, kd []byte) {
					if kd == nil {
						return
					}
					if kn == 1 {
						k = string(kd)
					} else if kn == 2 {
						v = string(kd)
					}
				})
				if k == "last_step_index" {
					if idx, err := strconv.Atoi(strings.TrimSpace(v)); err == nil && idx >= 0 {
						stepNext, hasStepNext = idx+1, true
					}
				}
			}
		})
	}) != nil {
		return "", 0, false
	}
	for _, m := range named {
		if m != "" && len(m) <= 200 {
			model = stripGeminiDeployment(m)
			break
		}
	}
	return model, stepNext, hasStepNext
}

// decodeStepMetadata decodes exa.cortex_pb.CortexStepMetadata (field 1 created_at, 7 finished_generating_at,
// 9 usage/response_id, 20.3 gen_metadata idx). Field 6 (TTFT) is intentionally omitted (C9).
func decodeStepMetadata(b []byte) (info stepDBInfo, genIdx int64, ok bool) {
	var usageRaw []byte
	if pbWalk(b, func(num int, _ uint64, d []byte) {
		switch num {
		case 1:
			if d != nil {
				info.CreatedAt = pbTime(d)
			}
		case 7:
			if d != nil {
				info.FinishedAt = pbTime(d)
			}
		case 9:
			usageRaw = d
		case 20:
			if d != nil {
				_ = pbWalk(d, func(n int, v uint64, sub []byte) {
					if n == 3 && sub == nil {
						genIdx = int64(v)
					}
				})
			}
		}
	}) != nil {
		return stepDBInfo{}, 0, false
	}
	if usageRaw != nil {
		if pbWalk(usageRaw, func(num int, v uint64, d []byte) {
			if d == nil {
				switch num {
				case 2:
					info.Input = int64(v)
					info.HasUsage = true
				case 3:
					info.Output = int64(v)
					info.HasUsage = true
				case 4:
					info.CacheWrite = int64(v)
					info.HasUsage = true
				case 5:
					info.CacheRead = int64(v)
					info.HasUsage = true
				}
			} else if num == 11 {
				info.ResponseID = string(d)
			}
		}) != nil {
			info.Input, info.Output, info.CacheWrite, info.CacheRead, info.HasUsage, info.ResponseID = 0, 0, 0, 0, false, ""
		}
	}
	return info, genIdx, true
}

// isDBContentError distinguishes corrupt, encrypted, or missing-schema SQLite databases
// (which gracefully fall back to pure JSONL) from transient OS/permission/busy read failures (M7).
func isDBContentError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "not a database") ||
		strings.Contains(msg, "database disk image is malformed") ||
		strings.Contains(msg, "no such table") ||
		strings.Contains(msg, "no such column")
}

// verifyReadableOptionalWAL checks that dbPath exists as a readable regular file and that
// an accompanying -wal file (if present) is also readable (M7).
func verifyReadableOptionalWAL(dbPath string) (exists bool, err error) {
	if _, err := os.Stat(dbPath); err != nil {
		if provider.IsNotExist(dbPath, err) {
			return false, nil
		}
		return false, err
	}
	if _, err := provider.VerifyReadableRegular(dbPath); err != nil {
		return true, err
	}
	walPath := dbPath + "-wal"
	if _, werr := os.Stat(walPath); werr == nil {
		if _, err := provider.VerifyReadableRegular(walPath); err != nil {
			return true, err
		}
	} else if !provider.IsNotExist(walPath, werr) {
		return true, werr
	}
	return true, nil
}

// readConversationDB reads conversations/<id>.db via provider.OpenReadOnly (M4),
// applying gen_metadata last_step_index -> n+1 mapping.
// Distinguishes absent DB (nil, nil), malformed/encrypted DB content (nil, nil),
// and transient OS/permission/busy read errors (nil, err) so callers preserve existing projections (M7).
func readConversationDB(ctx context.Context, dbPath string) (*convDBData, error) {
	if strings.HasSuffix(dbPath, ".db.migrating") {
		return nil, nil
	}
	dirOK, dirErr := checkChildDir(filepath.Dir(dbPath))
	if dirErr != nil {
		return nil, dirErr
	}
	if !dirOK {
		return nil, nil
	}
	exists, err := verifyReadableOptionalWAL(dbPath)
	if err != nil {
		return nil, err
	}
	if !exists {
		return nil, nil
	}
	db, cleanup, err := provider.OpenReadOnly(ctx, dbPath)
	if err != nil {
		if isDBContentError(err) {
			return nil, nil
		}
		return nil, err
	}
	defer cleanup()

	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		if isDBContentError(err) {
			return nil, nil
		}
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	gens := make(map[int64]string)
	fallbackModels := make(map[int]string)
	if rows, qerr := tx.QueryContext(ctx, "SELECT idx, data FROM gen_metadata WHERE data IS NOT NULL"); qerr == nil {
		for rows.Next() {
			var idx int64
			var b []byte
			if rows.Scan(&idx, &b) != nil {
				continue
			}
			m, nextStep, hasNext := decodeGenMetadata(b)
			if m == "" {
				continue
			}
			gens[idx] = m
			if hasNext {
				fallbackModels[nextStep] = m
			}
		}
		rerr := rows.Err()
		_ = rows.Close()
		if rerr != nil && !isDBContentError(rerr) {
			return nil, rerr
		}
	} else if !isDBContentError(qerr) {
		return nil, qerr
	}

	steps := make(map[int]*stepDBInfo)
	if rows, qerr := tx.QueryContext(ctx, "SELECT idx, metadata FROM steps WHERE metadata IS NOT NULL ORDER BY idx"); qerr == nil {
		for rows.Next() {
			var idx int64
			var b []byte
			if rows.Scan(&idx, &b) != nil {
				continue
			}
			info, genIdx, ok := decodeStepMetadata(b)
			if !ok {
				continue
			}
			stepIdx := int(idx)
			if m, found := gens[genIdx]; found {
				info.ServedModel = m
			} else if m, found := fallbackModels[stepIdx]; found {
				info.ServedModel = m
			}
			cp := info
			steps[stepIdx] = &cp
		}
		rerr := rows.Err()
		_ = rows.Close()
		if rerr != nil && !isDBContentError(rerr) {
			return nil, rerr
		}
	} else if !isDBContentError(qerr) {
		return nil, qerr
	}

	for stepIdx, m := range fallbackModels {
		if existing, ok := steps[stepIdx]; ok {
			if existing.ServedModel == "" {
				existing.ServedModel = m
			}
		} else {
			steps[stepIdx] = &stepDBInfo{ServedModel: m}
		}
	}
	if len(steps) == 0 {
		return nil, nil
	}
	return &convDBData{Steps: steps}, nil
}

// isContributableStep reports whether (conv, stepIdx) exists as a MODEL/PLANNER_RESPONSE step in the
// parsed transcript, belongs to a turn that projects at least one visible block, and has non-zero usage
// to contribute, so unprojected DB rows or empty RUNNING placeholders never win response_id dedup (M9).
func isContributableStep(red *convReducer, visible map[int]bool, stepIdx int, st *stepDBInfo) bool {
	if red == nil || st == nil || st.ResponseID == "" || !visible[stepIdx] {
		return false
	}
	rec := red.steps[stepIdx]
	if rec == nil || rec.Source != "MODEL" || rec.Type != "PLANNER_RESPONSE" {
		return false
	}
	return mergeStepUsage(rec, st) != nil
}

// dedupGroupResponses executes both Stage 1 (intra-.db replacement) and Stage 2 (intra-group parent/child)
// response_id dedup within a single root session group (M9), considering ONLY steps that project into
// visible turns in the current parsed transcripts, with zero global cross-group state.
func dedupGroupResponses(rootID string, convs []convMember, reducers map[string]*convReducer, dbByConv map[string]*convDBData) {
	visibleByConv := make(map[string]map[int]bool, len(convs))
	for _, m := range convs {
		red := reducers[m.convID]
		if red == nil {
			continue
		}
		visible := red.projectedTurnSteps(m.convID != rootID)
		visibleByConv[m.convID] = visible
		data := dbByConv[m.convID]
		if data == nil {
			continue
		}
		idxs := make([]int, 0, len(data.Steps))
		for idx := range data.Steps {
			idxs = append(idxs, idx)
		}
		slices.Sort(idxs)
		byResp := make(map[string]int)
		for _, idx := range idxs {
			st := data.Steps[idx]
			if !isContributableStep(red, visible, idx, st) {
				continue
			}
			if prevIdx, seen := byResp[st.ResponseID]; seen {
				if prev := data.Steps[prevIdx]; prev != nil {
					prev.Deduped = true
				}
			}
			byResp[st.ResponseID] = idx
		}
	}

	if len(convs) < 2 {
		return
	}
	ordered := slices.Clone(convs)
	slices.SortFunc(ordered, func(a, b convMember) int {
		if a.depth != b.depth {
			if a.depth > b.depth {
				return -1
			}
			return 1
		}
		return strings.Compare(a.convID, b.convID)
	})
	seen := make(map[string]bool)
	for _, m := range ordered {
		data := dbByConv[m.convID]
		red := reducers[m.convID]
		if data == nil || red == nil {
			continue
		}
		visible := visibleByConv[m.convID]
		idxs := make([]int, 0, len(data.Steps))
		for idx := range data.Steps {
			idxs = append(idxs, idx)
		}
		slices.Sort(idxs)
		for _, idx := range idxs {
			st := data.Steps[idx]
			if st == nil || st.Deduped || !isContributableStep(red, visible, idx, st) {
				continue
			}
			if seen[st.ResponseID] {
				st.Deduped = true
				continue
			}
			seen[st.ResponseID] = true
		}
	}
}

func buildSummaryChildren(rows map[string]summaryRow) map[string][]string {
	children := make(map[string][]string)
	for cid, row := range rows {
		if row.Parent != "" && isSafeConvID(row.Parent) {
			children[row.Parent] = append(children[row.Parent], cid)
		}
	}
	for parent := range children {
		slices.Sort(children[parent])
	}
	return children
}

// loadSummariesDB reads Tier 1 metadata from <rootDir>/conversation_summaries.db via provider.OpenReadOnly,
// tolerating older schemas that omit preview, parent_conversation_id, or agent_name.
// Returns an error ONLY on transient OS/permission/busy read failures (M7).
func loadSummariesDB(ctx context.Context, rootDir string) (map[string]summaryRow, error) {
	dbPath := filepath.Join(rootDir, "conversation_summaries.db")
	exists, err := verifyReadableOptionalWAL(dbPath)
	if err != nil {
		return nil, err
	}
	if !exists {
		return map[string]summaryRow{}, nil
	}
	db, cleanup, err := provider.OpenReadOnly(ctx, dbPath)
	if err != nil {
		if isDBContentError(err) {
			return map[string]summaryRow{}, nil
		}
		return nil, err
	}
	defer cleanup()

	cols, err := provider.TableColumns(ctx, db, "conversation_summaries")
	if err != nil {
		if isDBContentError(err) {
			return map[string]summaryRow{}, nil
		}
		return nil, err
	}
	if !cols["conversation_id"] {
		return map[string]summaryRow{}, nil
	}
	colExpr := func(name string) string {
		if cols[name] {
			return name
		}
		return "''"
	}
	query := "SELECT conversation_id, " +
		colExpr("title") + ", " +
		colExpr("preview") + ", " +
		colExpr("workspace_uris") + ", " +
		colExpr("last_modified_time") + ", " +
		colExpr("parent_conversation_id") + ", " +
		colExpr("agent_name") +
		" FROM conversation_summaries"

	rows, err := db.QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	homes := homeFilterSet(rootDir)
	out := make(map[string]summaryRow)
	for rows.Next() {
		var id string
		var title, preview, ws, parent, agentName sql.NullString
		var last any
		if rows.Scan(&id, &title, &preview, &ws, &last, &parent, &agentName) != nil || !isSafeConvID(id) {
			continue
		}
		var uris []string
		if ws.String != "" {
			_ = json.Unmarshal([]byte(ws.String), &uris)
		}
		out[id] = summaryRow{
			Title:     strings.TrimSpace(title.String),
			Preview:   strings.TrimSpace(preview.String),
			CWD:       selectWorkspaceURI(uris, homes),
			LastMod:   parseSummaryTime(last),
			Parent:    strings.TrimSpace(parent.String),
			AgentName: strings.TrimSpace(agentName.String),
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// resolveSummaryCWD resolves CWD from same-root conversation_summaries.db with up to 32 hops
// of parent_conversation_id inheritance (C10 + M8).
func resolveSummaryCWD(summaries map[string]summaryRow, convID string) string {
	visited := make(map[string]bool)
	cur := convID
	for hop := 0; hop <= 32 && cur != ""; hop++ {
		if visited[cur] {
			return ""
		}
		visited[cur] = true
		row, ok := summaries[cur]
		if !ok {
			return ""
		}
		if row.CWD != "" {
			return row.CWD
		}
		cur = row.Parent
	}
	return ""
}

// readMetaCWD reads Tier 2 metadata from <rootDir>/conversations/<convID>.meta (JSON {cwd}).
func readMetaCWD(rootDir, convID string) string {
	convsDir := filepath.Join(rootDir, "conversations")
	if ok, err := checkChildDir(convsDir); err != nil || !ok {
		return ""
	}
	metaPath := filepath.Join(convsDir, convID+".meta")
	info, err := os.Stat(metaPath)
	if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > 1<<20 {
		return ""
	}
	f, err := scan.OpenSharedRead(metaPath)
	if err != nil {
		return ""
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, 1<<20))
	if err != nil {
		return ""
	}
	var payload struct {
		CWD string `json:"cwd"`
	}
	if json.Unmarshal(raw, &payload) != nil {
		return ""
	}
	return strings.TrimSpace(payload.CWD)
}

func homeFilterSet(rootDir string) map[string]bool {
	set := make(map[string]bool, 2)
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		set[filepath.Clean(home)] = true
	}
	slash := filepath.ToSlash(filepath.Clean(rootDir))
	if idx := strings.Index(slash, "/.gemini/"); idx > 0 {
		set[filepath.Clean(filepath.FromSlash(slash[:idx]))] = true
	}
	return set
}

func selectWorkspaceURI(uris []string, homes map[string]bool) string {
	for _, raw := range uris {
		p := parseFileURI(raw)
		if p == "" || isFilteredWorkspace(p, homes) {
			continue
		}
		return p
	}
	return ""
}

func parseFileURI(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme != "file" || u.Path == "" {
		return ""
	}
	if u.Host != "" && u.Host != "localhost" {
		return ""
	}
	return filepath.Clean(u.Path)
}

func isFilteredWorkspace(path string, homes map[string]bool) bool {
	cleaned := filepath.Clean(path)
	if homes[cleaned] {
		return true
	}
	for _, tmp := range []string{"/tmp", "/private/tmp", "/var/tmp"} {
		if cleaned == tmp || strings.HasPrefix(cleaned, tmp+"/") {
			return true
		}
	}
	return false
}

func parseSummaryTime(v any) time.Time {
	switch typed := v.(type) {
	case time.Time:
		return typed.UTC()
	case string:
		for _, layout := range []string{
			"2006-01-02 15:04:05.999999999-07:00",
			time.RFC3339Nano,
			time.RFC3339,
			"2006-01-02 15:04:05.999999999",
		} {
			if t, err := time.Parse(layout, typed); err == nil {
				return t.UTC()
			}
		}
	case []byte:
		return parseSummaryTime(string(typed))
	case int64:
		if typed > 1e12 {
			return provider.ParseMillis(typed)
		}
		return provider.ParseUnixSeconds(typed)
	}
	return time.Time{}
}

func dbAndWALStamp(dbPath string) (string, time.Time) {
	var parts []string
	var maxMod time.Time
	for _, p := range []string{dbPath, dbPath + "-wal"} {
		info, err := os.Stat(p)
		if err != nil || !info.Mode().IsRegular() {
			parts = append(parts, "0:0::0")
			continue
		}
		if info.ModTime().After(maxMod) {
			maxMod = info.ModTime()
		}
		parts = append(parts, fmt.Sprintf("%d:%d:%s:%o", info.Size(), store.TimeToUnixNano(info.ModTime()), scan.FileIdentity(info), info.Mode().Perm()))
	}
	return strings.Join(parts, ";"), maxMod
}

func convDBAndWALStamp(rootDir, convID string) (string, time.Time) {
	convsDir := filepath.Join(rootDir, "conversations")
	if ok, err := checkChildDir(convsDir); err != nil || !ok {
		return "0:0::0;0:0::0", time.Time{}
	}
	return dbAndWALStamp(filepath.Join(convsDir, convID+".db"))
}

func convMetaStamp(rootDir, convID string) (string, time.Time) {
	convsDir := filepath.Join(rootDir, "conversations")
	if ok, err := checkChildDir(convsDir); err != nil || !ok {
		return "", time.Time{}
	}
	return fileQuickStamp(filepath.Join(convsDir, convID+".meta"))
}

func fileQuickStamp(path string) (string, time.Time) {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return "", time.Time{}
	}
	return fmt.Sprintf("%d:%d:%s", info.Size(), store.TimeToUnixNano(info.ModTime()), scan.FileIdentity(info)), info.ModTime()
}
