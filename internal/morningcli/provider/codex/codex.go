// Package codex reads Codex rollout JSONL/.zst files and state*.sqlite metadata as read-only data
// using connected-component grouping (M5), a single unified reducer (C11), and M4 zero-write SQLite access.
package codex

import (
	"bufio"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/klauspost/compress/zstd"

	"github.com/vibeidle/morning/internal/morningcli/provider"
	"github.com/vibeidle/morning/internal/morningcli/scan"
	"github.com/vibeidle/morning/internal/morningcli/store"
	"github.com/vibeidle/morning/internal/morningcli/wsl"
	"github.com/vibeidle/morning/pkg/errors"
)

const (
	defaultWarmCacheBytes = 24 << 20
	maxForkParentCache    = 16
)

type groupCache struct {
	files       []string
	dbStamp     string
	forkStamp   string
	fingerprint string
	reducers    map[string]*rolloutReducer
	projCache   *provider.ProjectionCache
}

type codexSourceFP struct {
	Owner     string   `json:"o"`
	RootID    string   `json:"r"`
	Files     []string `json:"f"`
	DBStamp   string   `json:"d,omitempty"`
	ForkStamp string   `json:"k,omitempty"`
	Empty     bool     `json:"e,omitempty"`
}

func encodeCodexFP(ownerID, rootID string, files []string, dbStamp, forkStamp string, empty bool) string {
	fids := make([]string, len(files))
	for i, path := range files {
		fids[i] = rolloutFileID(path)
	}
	slices.Sort(fids)
	raw, _ := json.Marshal(codexSourceFP{
		Owner:     ownerID,
		RootID:    rootID,
		Files:     fids,
		DBStamp:   dbStamp,
		ForkStamp: forkStamp,
		Empty:     empty,
	})
	return string(raw)
}

func decodeCodexFP(raw string) (codexSourceFP, bool) {
	if !strings.HasPrefix(raw, "{") {
		return codexSourceFP{}, false
	}
	var fp codexSourceFP
	if json.Unmarshal([]byte(raw), &fp) != nil {
		return codexSourceFP{}, false
	}
	return fp, true
}

type headerMeta struct {
	threadMeta
	identity    string
	size, modNS int64
}

type dbCacheEntry struct {
	stamp   string
	threads map[string]*threadMeta
}

type forkCacheEntry struct {
	path        string
	size, modNS int64
	data        *parentCheckpoints
}

// Provider reads sessions, archived_sessions, and state*.sqlite metadata under CODEX_HOME.
type Provider struct {
	root          string
	store         *store.Store
	lru           *scan.ByteLRU[string, *groupCache]
	coldCacheSeen atomic.Int64
	readDir       func(string) ([]os.DirEntry, error)

	metaMu            sync.Mutex
	headers           map[string]headerMeta
	dbCache           map[string]dbCacheEntry
	mergedDBStamp     string
	mergedDBThreads   map[string]*threadMeta
	fileToRoot        map[string]string
	rootToFiles       map[string][]string
	threadToRoot      map[string]string
	threadRolloutPath map[string]string
	forkCache         []forkCacheEntry
}

var (
	_ scan.Provider       = (*Provider)(nil)
	_ provider.BodyReader = (*Provider)(nil)
)

// DefaultRoot resolves CODEX_HOME or ~/.codex without creating directories.
func DefaultRoot() string {
	return provider.EnvRoot([]string{"CODEX_HOME"}, func() string { return provider.JoinHome(".codex") })
}

// New creates a provider when the default directory exists.
func New(st *store.Store) (*Provider, bool) {
	if root := DefaultRoot(); root != "" && provider.Exists(root) {
		return NewAt(root, st), true
	}
	return nil, false
}

// NewAt creates a Codex provider rooted at root.
func NewAt(root string, st *store.Store) *Provider {
	return &Provider{
		root: root, store: st,
		lru:               scan.NewByteLRU[string, *groupCache](defaultWarmCacheBytes),
		headers:           make(map[string]headerMeta),
		dbCache:           make(map[string]dbCacheEntry),
		fileToRoot:        make(map[string]string),
		rootToFiles:       make(map[string][]string),
		threadToRoot:      make(map[string]string),
		threadRolloutPath: make(map[string]string),
	}
}

func (p *Provider) Agent() string         { return "codex" }
func (p *Provider) Root() string          { return p.root }
func (p *Provider) EvictGroup(key string) { p.lru.Delete(key) }

// WatchPaths watches sessions/, archived_sessions/, and pins all state*.sqlite files into the 2s hot set (M4).
func (p *Provider) WatchPaths() []string {
	paths := []string{filepath.Join(p.root, "sessions"), filepath.Join(p.root, "archived_sessions")}
	dbs, err := p.discoverDatabases()
	if err != nil {
		return []string{p.root}
	}
	return append(paths, dbs...)
}

func (p *Provider) discoverDatabases() ([]string, error) {
	if wsl.IsUNCPath(p.root) {
		return nil, nil
	}
	readDir := p.readDir
	if readDir == nil {
		readDir = os.ReadDir
	}
	entries, err := readDir(p.root)
	if wsl.IsUnavailableUNCError(p.root, err) {
		return nil, err
	}
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var files []string
	for _, entry := range entries {
		name := entry.Name()
		if !entry.IsDir() && strings.HasPrefix(name, "state") && strings.HasSuffix(name, ".sqlite") {
			files = append(files, filepath.Join(p.root, name))
		}
	}
	slices.Sort(files)
	return files, nil
}

func (p *Provider) refreshMetadataDBs(ctx context.Context) (map[string]*threadMeta, string, bool) {
	dbs, err := p.discoverDatabases()
	if err != nil {
		return nil, "", true
	}
	stamps := make([]string, len(dbs))
	present := make(map[string]bool, len(dbs))
	for i, dbPath := range dbs {
		present[dbPath] = true
		stamps[i] = databaseFingerprint(dbPath)
	}
	combinedStamp := strings.Join(stamps, "||")

	p.metaMu.Lock()
	if p.mergedDBThreads != nil && p.mergedDBStamp == combinedStamp && len(p.dbCache) == len(dbs) {
		allMatch := true
		for i, dbPath := range dbs {
			if cached, ok := p.dbCache[dbPath]; !ok || cached.stamp != stamps[i] {
				allMatch = false
				break
			}
		}
		if allMatch {
			cachedMerged := p.mergedDBThreads
			p.metaMu.Unlock()
			return cachedMerged, combinedStamp, false
		}
	}
	p.metaMu.Unlock()

	merged := make(map[string]*threadMeta)
	anyFailed := false
	mergeMap := func(src map[string]*threadMeta) {
		for id, s := range src {
			if dst := merged[id]; dst == nil {
				cp := *s
				merged[id] = &cp
			} else {
				dst.mergeFrom(*s, true)
			}
		}
	}
	for i, dbPath := range dbs {
		fp := stamps[i]
		p.metaMu.Lock()
		cached, ok := p.dbCache[dbPath]
		p.metaMu.Unlock()
		if ok && cached.stamp == fp {
			mergeMap(cached.threads)
			continue
		}
		threads, loadErr := loadStateDB(ctx, dbPath, fp)
		if loadErr != nil {
			anyFailed = true
			(provider.ReadFailure{Path: dbPath, Category: "database"}).Log(ctx, p.Agent())
			if ok {
				mergeMap(cached.threads)
			}
			continue
		}
		p.metaMu.Lock()
		p.dbCache[dbPath] = dbCacheEntry{stamp: fp, threads: threads}
		p.metaMu.Unlock()
		mergeMap(threads)
	}
	p.metaMu.Lock()
	for path := range p.dbCache {
		if !present[path] {
			delete(p.dbCache, path)
		}
	}
	if !anyFailed {
		p.mergedDBStamp = combinedStamp
		p.mergedDBThreads = merged
	}
	p.metaMu.Unlock()
	return merged, combinedStamp, anyFailed
}

func loadStateDB(ctx context.Context, path, fp string) (map[string]*threadMeta, error) {
	db, cleanup, err := provider.OpenReadOnly(ctx, path)
	if err != nil {
		return nil, err
	}
	defer cleanup()
	if databaseFingerprint(path) != fp {
		return nil, provider.ErrSourceChanged.New("The Codex state database changed while opening")
	}
	cols, err := provider.TableColumns(ctx, db, "threads")
	if err != nil || len(cols) == 0 {
		return map[string]*threadMeta{}, err
	}
	threads := make(map[string]*threadMeta)
	err = provider.QueryRowsEach(ctx, db, "SELECT * FROM threads ORDER BY id", func(row map[string]string) error {
		id := row["id"]
		if id == "" {
			return nil
		}
		info := parseSource(jsontext.Value(row["source"]))
		threads[id] = &threadMeta{
			threadID: id, parent: cmp.Or(row["parent_thread_id"], info.parent),
			cwd: row["cwd"], title: provider.FitText(row["title"], 200),
			nickname: cmp.Or(row["agent_nickname"], info.nickname), role: cmp.Or(row["agent_role"], info.role),
			historyMode: row["history_mode"],
			archived:    row["archived"] == "1" || strings.EqualFold(row["archived"], "true"),
			subagent:    info.subagent || strings.Contains(row["source"], "subagent"),
			created:     firstTime(parseMillisCol(row["created_at_ms"]), parseEpochCol(row["created_at"])),
			updated:     firstTime(parseMillisCol(row["updated_at_ms"]), parseEpochCol(row["updated_at"])),
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if databaseFingerprint(path) != fp {
		return nil, provider.ErrSourceChanged.New("The Codex state database changed while reading")
	}
	return threads, nil
}

// Discover performs Stage 1 discovery: walks sessions/ and archived_sessions/, deduplicates .jsonl/.jsonl.zst twins,
// reads session_meta headers + state*.sqlite, and groups rollouts into connected components (M5 + M6).
func (p *Provider) Discover(ctx context.Context) (scan.DiscoveryResult, error) {
	p.coldCacheSeen.Store(0)
	res := scan.DiscoveryResult{OrphanReasons: make(map[string]string)}
	unc := wsl.IsUNCPath(p.root)
	if _, err := os.Stat(p.root); err != nil {
		if wsl.IsUnavailableUNCError(p.root, err) {
			return res, err
		}
		if os.IsNotExist(err) {
			return res, nil
		}
		return res, err
	}
	dbThreads, _, _ := p.refreshMetadataDBs(ctx)

	type rawFile struct {
		path    string
		info    os.FileInfo
		blocked bool
	}
	var rawFiles []rawFile
	for _, sub := range []string{"archived_sessions", "sessions"} {
		dir := filepath.Join(p.root, sub)
		linfo, lerr := os.Lstat(dir)
		if wsl.IsUnavailableUNCError(dir, lerr) {
			return res, lerr
		}
		if os.IsNotExist(lerr) {
			continue
		}
		if lerr != nil {
			res.UnreadableDirs = append(res.UnreadableDirs, dir)
			(provider.ReadFailure{Path: dir, Category: "read"}).Log(ctx, p.Agent())
			continue
		}
		if unc && linfo.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 {
			continue
		}
		walkDir := dir
		if linfo.Mode()&os.ModeSymlink != 0 {
			if target, err := filepath.EvalSymlinks(dir); err == nil {
				walkDir = filepath.Clean(target)
			}
		}
		if err := filepath.WalkDir(walkDir, func(path string, d fs.DirEntry, walkErr error) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			logical := path
			if walkDir != dir {
				if rel, relErr := filepath.Rel(walkDir, path); relErr == nil && rel != "." {
					logical = filepath.Join(dir, rel)
				}
			}
			if walkErr != nil {
				if wsl.IsUnavailableUNCError(path, walkErr) {
					return walkErr
				}
				if !os.IsNotExist(walkErr) {
					res.UnreadableDirs = append(res.UnreadableDirs, logical)
					(provider.ReadFailure{Path: logical, Category: "read"}).Log(ctx, p.Agent())
				}
				return nil
			}
			if unc && d.Type()&(fs.ModeSymlink|fs.ModeIrregular) != 0 {
				return nil
			}
			if d.IsDir() || !isRolloutFile(d.Name()) {
				return nil
			}
			if d.Type()&fs.ModeSymlink != 0 {
				info, serr := os.Stat(path)
				if wsl.IsUnavailableUNCError(path, serr) {
					return serr
				}
				if serr == nil && info.Mode().IsRegular() {
					rawFiles = append(rawFiles, rawFile{path: logical, info: info})
				}
				return nil
			}
			info, ierr := d.Info()
			if ierr != nil {
				if wsl.IsUnavailableUNCError(path, ierr) {
					return ierr
				}
				if !os.IsNotExist(ierr) {
					rawFiles = append(rawFiles, rawFile{path: logical, blocked: true})
				}
				return nil
			}
			rawFiles = append(rawFiles, rawFile{path: logical, info: info, blocked: !info.Mode().IsRegular()})
			return nil
		}); err != nil {
			return res, err
		}
	}

	plainStems := make(map[string]bool, len(rawFiles))
	for _, rf := range rawFiles {
		if strings.HasSuffix(strings.ToLower(rf.path), ".jsonl") {
			plainStems[twinStemKey(rf.path)] = true
		}
	}
	type fileInfo struct {
		path      string
		modTime   time.Time
		meta      headerMeta
		blocked   bool
		priorRoot string
	}
	discovered := make([]fileInfo, 0, len(rawFiles))
	hasRollout := make(map[string]bool, len(rawFiles))
	parentOf := make(map[string]string, len(rawFiles)+len(dbThreads))
	subagentOf := make(map[string]bool, len(rawFiles)+len(dbThreads))
	threadPath := make(map[string]string, len(rawFiles))

	for id, dm := range dbThreads {
		if dm.parent != "" {
			parentOf[id] = dm.parent
		}
		if dm.subagent {
			subagentOf[id] = true
		}
	}
	for _, rf := range rawFiles {
		if err := ctx.Err(); err != nil {
			return res, err
		}
		if strings.HasSuffix(strings.ToLower(rf.path), ".jsonl.zst") && plainStems[twinStemKey(rf.path)] {
			continue
		}
		if rf.blocked {
			tid, prevParent, prevRoot := p.recoverPriorThread(ctx, rf.path)
			hasRollout[tid] = true
			if prevParent != "" && parentOf[tid] == "" {
				parentOf[tid] = prevParent
			}
			discovered = append(discovered, fileInfo{
				path: rf.path, meta: headerMeta{threadMeta: threadMeta{threadID: tid, parent: prevParent}},
				blocked: true, priorRoot: prevRoot,
			})
			continue
		}
		hm, hdrErr := p.readHeaderCached(ctx, rf.path, rf.info)
		if hdrErr != nil {
			tid, prevParent, prevRoot := p.recoverPriorThread(ctx, rf.path)
			hasRollout[tid] = true
			if prevParent != "" && parentOf[tid] == "" {
				parentOf[tid] = prevParent
			}
			(provider.ReadFailure{Path: rf.path, Category: "read"}).Log(ctx, p.Agent())
			discovered = append(discovered, fileInfo{
				path: rf.path, modTime: rf.info.ModTime(),
				meta:    headerMeta{threadMeta: threadMeta{threadID: tid, parent: prevParent}},
				blocked: true, priorRoot: prevRoot,
			})
			continue
		}
		hasRollout[hm.threadID] = true
		if hm.parent != "" && parentOf[hm.threadID] == "" {
			parentOf[hm.threadID] = hm.parent
		}
		if hm.subagent {
			subagentOf[hm.threadID] = true
		}
		if prev := threadPath[hm.threadID]; prev == "" || rf.path < prev {
			threadPath[hm.threadID] = rf.path
		}
		discovered = append(discovered, fileInfo{path: rf.path, modTime: rf.info.ModTime(), meta: hm})
	}

	resolveRoot := func(id string) string {
		seen := make(map[string]bool, 4)
		for cur := id; ; {
			if seen[cur] {
				return id
			}
			seen[cur] = true
			parent := parentOf[cur]
			if parent == "" {
				return cur
			}
			if !hasRollout[parent] && dbThreads[parent] == nil {
				if subagentOf[cur] {
					return ""
				}
				return cur
			}
			cur = parent
		}
	}

	type compBuild struct {
		files   []string
		modTime time.Time
		blocked bool
	}
	comps := make(map[string]*compBuild)
	fileMap := make(map[string]string, len(discovered))
	threadToRoot := make(map[string]string, len(discovered))
	for _, fi := range discovered {
		rootID := resolveRoot(fi.meta.threadID)
		if fi.blocked && fi.priorRoot != "" && hasRollout[fi.priorRoot] {
			rootID = fi.priorRoot
		}
		if rootID == "" || !hasRollout[rootID] {
			res.OrphanReasons[fi.meta.threadID] = provider.OrphanParentMissing
			continue
		}
		c := comps[rootID]
		if c == nil {
			c = &compBuild{}
			comps[rootID] = c
		}
		c.files = append(c.files, fi.path)
		if fi.modTime.After(c.modTime) {
			c.modTime = fi.modTime
		}
		c.blocked = c.blocked || fi.blocked
		fileMap[fi.path] = rootID
		if fi.meta.threadID != "" {
			threadToRoot[fi.meta.threadID] = rootID
		}
		threadToRoot[rootID] = rootID
	}

	rootFiles := make(map[string][]string, len(comps))
	for rootID, c := range comps {
		slices.Sort(c.files)
		rootFiles[rootID] = slices.Clone(c.files)
		blockErr := ""
		if c.blocked {
			blockErr = "One or more Codex rollouts could not be read"
		}
		res.Groups = append(res.Groups, scan.Group{
			Key: rootID, OwnerID: "codex:" + provider.NativeKey(rootID),
			ModTime: c.modTime, Files: c.files, Blocked: c.blocked, BlockErr: blockErr,
		})
	}
	p.metaMu.Lock()
	p.fileToRoot, p.rootToFiles, p.threadToRoot, p.threadRolloutPath = fileMap, rootFiles, threadToRoot, threadPath
	p.metaMu.Unlock()
	return res, nil
}

// DiscoverPlaceholder builds a lightweight Stage 1 'indexing' placeholder from cached root header metadata.
func (p *Provider) DiscoverPlaceholder(_ context.Context, group scan.Group) *store.SessionPlaceholder {
	if group.Blocked || group.Key == "" {
		return nil
	}
	p.metaMu.Lock()
	var hm headerMeta
	for _, f := range group.Files {
		if h, ok := p.headers[f]; ok && h.threadID == group.Key {
			hm = h
			break
		}
	}
	var dbTitle, dbCWD string
	for _, entry := range p.dbCache {
		if dm := entry.threads[group.Key]; dm != nil {
			dbTitle, dbCWD = cmp.Or(dbTitle, dm.title), cmp.Or(dbCWD, dm.cwd)
		}
	}
	p.metaMu.Unlock()
	cwd, title := cmp.Or(hm.cwd, dbCWD), cmp.Or(hm.title, dbTitle)
	return &store.SessionPlaceholder{
		ID: group.OwnerID, NativeID: group.Key, CWD: provider.DisplayText(cwd), LastMessageTime: group.ModTime.UTC(),
		Payload: provider.BuildPlaceholderPayload(p.Agent(), group.Key, cwd, title, hm.created, group.ModTime.UTC()),
	}
}

// ResolveFiles maps hot-polled dirty rollout or state*.sqlite paths directly to affected connected-component Groups.
func (p *Provider) ResolveFiles(ctx context.Context, paths []string) ([]scan.Group, error) {
	if len(paths) == 0 {
		return nil, nil
	}
	cleanRoot, resolvedRoot, sep := filepath.Clean(p.root), "", string(filepath.Separator)
	if r, err := filepath.EvalSymlinks(cleanRoot); err == nil && filepath.Clean(r) != cleanRoot {
		resolvedRoot = filepath.Clean(r)
	}
	p.metaMu.Lock()
	prevDB := p.mergedDBThreads
	fileMap := maps.Clone(p.fileToRoot)
	threadToRoot := maps.Clone(p.threadToRoot)
	rootFiles := make(map[string][]string, len(p.rootToFiles))
	for k, v := range p.rootToFiles {
		rootFiles[k] = slices.Clone(v)
	}
	p.metaMu.Unlock()

	roots := make(map[string]bool)
	sawStateDB := false
	for _, hint := range paths {
		target := filepath.Clean(hint)
		if resolvedRoot != "" {
			if rel, err := filepath.Rel(resolvedRoot, target); err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+sep) {
				target = filepath.Join(cleanRoot, rel)
			}
		}
		if p.isStateDatabase(strings.TrimSuffix(strings.TrimSuffix(target, "-wal"), "-shm")) {
			sawStateDB = true
			continue
		}
		if !isRolloutFile(filepath.Base(target)) {
			continue
		}
		if rootID, ok := fileMap[target]; ok {
			roots[rootID] = true
		} else {
			disc, err := p.Discover(ctx)
			return disc.Groups, err
		}
	}

	if sawStateDB {
		if len(fileMap) == 0 {
			disc, err := p.Discover(ctx)
			return disc.Groups, err
		}
		newDB, _, dbFailed := p.refreshMetadataDBs(ctx)
		if dbFailed && len(newDB) == 0 {
			return nil, provider.ErrSourceChanged.New("Codex state database could not be read")
		}
		changedTIDs := make(map[string]bool)
		linkageChanged := false
		checkTID := func(tid string) {
			oldMeta, newMeta := prevDB[tid], newDB[tid]
			if threadMetaEqual(oldMeta, newMeta) {
				return
			}
			changedTIDs[tid] = true
			var oldParent, newParent string
			var oldSub, newSub bool
			if oldMeta != nil {
				oldParent, oldSub = oldMeta.parent, oldMeta.subagent
			}
			if newMeta != nil {
				newParent, newSub = newMeta.parent, newMeta.subagent
			}
			if oldParent != newParent || oldSub != newSub {
				linkageChanged = true
			}
		}
		for tid := range prevDB {
			checkTID(tid)
		}
		for tid := range newDB {
			if !changedTIDs[tid] {
				checkTID(tid)
			}
		}
		if linkageChanged {
			disc, err := p.Discover(ctx)
			if err != nil {
				return nil, err
			}
			p.metaMu.Lock()
			newThreadToRoot := maps.Clone(p.threadToRoot)
			p.metaMu.Unlock()
			affectedRoots := maps.Clone(roots)
			for tid := range changedTIDs {
				if r := threadToRoot[tid]; r != "" {
					affectedRoots[r] = true
				}
				if r := newThreadToRoot[tid]; r != "" {
					affectedRoots[r] = true
				}
			}
			var out []scan.Group
			for _, g := range disc.Groups {
				if affectedRoots[g.Key] || !slices.Equal(rootFiles[g.Key], g.Files) {
					out = append(out, g)
				}
			}
			return out, nil
		}
		for tid := range changedTIDs {
			if rootID := threadToRoot[tid]; rootID != "" {
				roots[rootID] = true
			}
		}
	}

	groups := make([]scan.Group, 0, len(roots))
	for _, rootID := range slices.Sorted(maps.Keys(roots)) {
		files := rootFiles[rootID]
		if len(files) == 0 {
			continue
		}
		var modTime time.Time
		blocked := false
		for _, f := range files {
			if info, err := os.Stat(f); err != nil || !info.Mode().IsRegular() {
				blocked = true
			} else if info.ModTime().After(modTime) {
				modTime = info.ModTime()
			}
		}
		blockErr := ""
		if blocked {
			blockErr = "One or more Codex rollouts could not be read"
		}
		groups = append(groups, scan.Group{
			Key: rootID, OwnerID: "codex:" + provider.NativeKey(rootID),
			ModTime: modTime, Files: files, Blocked: blocked, BlockErr: blockErr,
		})
	}
	return groups, nil
}

// ResolveOwner maps a single ownerID ("codex:<rootID>") directly to its connected-component Group for RefreshSession.
func (p *Provider) ResolveOwner(ctx context.Context, ownerID string) (scan.Group, bool, error) {
	disc, err := p.Discover(ctx)
	if err != nil {
		return scan.Group{}, false, err
	}
	for _, g := range disc.Groups {
		if g.OwnerID == ownerID {
			return g, true, nil
		}
	}
	if len(disc.UnreadableDirs) > 0 {
		return scan.Group{}, false, fmt.Errorf("codex: one or more session directories could not be read")
	}
	return scan.Group{}, false, nil
}

// ParseGroup parses one Codex connected component (1 root + all descendant subagents) into 1 owner (M5 + M6 + C11).
// Any unreadable rollout skips committing the entire owner and preserves existing projections intact.
func (p *Provider) ParseGroup(ctx context.Context, group scan.Group, pctx *scan.ParseContext) (scan.ParseResult, error) {
	if group.Blocked {
		return scan.ParseResult{OwnerID: group.OwnerID, Blocked: true, ParseError: group.BlockErr}, nil
	}
	if len(group.Files) == 0 {
		return scan.ParseResult{OwnerID: group.OwnerID, Unchanged: true}, nil
	}
	if pctx == nil {
		pctx = &scan.ParseContext{}
	}
	sr := pctx.Reader
	if sr == nil {
		sr = scan.NewStreamReader()
		defer sr.Close()
	}

	dbThreads, _, dbFailed := p.refreshMetadataDBs(ctx)
	if dbFailed && len(dbThreads) == 0 {
		return scan.ParseResult{OwnerID: group.OwnerID, Blocked: true, ParseError: "Codex state database could not be read"}, nil
	}

	storedByID := make(map[string]store.SourceFile, len(group.Files))
	currentIDs := make(map[string]bool, len(group.Files))
	for _, path := range group.Files {
		fid := rolloutFileID(path)
		currentIDs[fid] = true
		if sf, found, err := p.store.Source(ctx, fid); err == nil && found {
			storedByID[fid] = sf
		}
	}

	dbStamp := p.computeGroupMetaStamp(ctx, group.Key, group.Files, dbThreads)
	forkStamp := p.computeForkStamp(ctx, group.Files)
	expectedFP := encodeCodexFP(group.OwnerID, group.Key, group.Files, dbStamp, forkStamp, false)
	expectedEmptyFP := encodeCodexFP(group.OwnerID, group.Key, group.Files, dbStamp, forkStamp, true)
	ownerIndexed := p.store.OwnerIndexed(ctx, group.OwnerID)

	prevCache, hasCache := p.lru.Get(group.Key)
	if pctx.Force {
		hasCache = false
		prevCache = nil
	}

	var removedSources []string
	prevMemberIDs := make(map[string]bool)
	if hasCache {
		for _, oldPath := range prevCache.files {
			if oid := rolloutFileID(oldPath); !currentIDs[oid] {
				prevMemberIDs[oid] = true
			}
		}
	}
	for _, sf := range storedByID {
		if fp, ok := decodeCodexFP(sf.Fingerprint); ok && fp.Owner == group.OwnerID {
			for _, oid := range fp.Files {
				if !currentIDs[oid] {
					prevMemberIDs[oid] = true
				}
			}
		}
	}
	for oid := range prevMemberIDs {
		prevSF, found, err := p.store.Source(ctx, oid)
		if err != nil || !found || prevSF.Path == "" {
			removedSources = append(removedSources, oid)
			continue
		}
		if _, lerr := os.Lstat(prevSF.Path); provider.IsNotExist(prevSF.Path, lerr) {
			removedSources = append(removedSources, oid)
			continue
		} else if lerr != nil {
			(provider.ReadFailure{Path: prevSF.Path, Category: "read"}).Log(ctx, p.Agent())
			return scan.ParseResult{OwnerID: group.OwnerID, Blocked: true, ParseError: "One or more Codex rollouts could not be read"}, nil
		}
		if _, verr := provider.VerifyReadableRegular(prevSF.Path); verr != nil {
			(provider.ReadFailure{Path: prevSF.Path, Category: "read"}).Log(ctx, p.Agent())
			return scan.ParseResult{OwnerID: group.OwnerID, Blocked: true, ParseError: "One or more Codex rollouts could not be read"}, nil
		}
	}
	slices.Sort(removedSources)

	if !pctx.Force && !hasCache && len(storedByID) == len(group.Files) && len(removedSources) == 0 {
		if unchanged, blocked := p.checkUnchanged(ctx, group, storedByID, expectedFP, expectedEmptyFP, ownerIndexed); blocked {
			return scan.ParseResult{OwnerID: group.OwnerID, Blocked: true, ParseError: "One or more Codex rollouts could not be read"}, nil
		} else if unchanged {
			return scan.ParseResult{OwnerID: group.OwnerID, Unchanged: true}, nil
		}
	}

	allStoredMatchFP := len(storedByID) == len(group.Files)
	if allStoredMatchFP {
		for _, path := range group.Files {
			if storedByID[rolloutFileID(path)].Fingerprint != expectedFP {
				allStoredMatchFP = false
				break
			}
		}
	}

	forkChanged := !hasCache || pctx.Force || prevCache.forkStamp != forkStamp
	wantCache := pctx.Hot || hasCache || (p.lru.UsedBytes()+p.coldCacheSeen.Load()) < defaultWarmCacheBytes
	var nextProjCache *provider.ProjectionCache
	if wantCache {
		if hasCache && !pctx.Force && prevCache.projCache != nil && prevCache.fingerprint == expectedFP && ownerIndexed && allStoredMatchFP {
			nextProjCache = prevCache.projCache.Clone()
		} else {
			nextProjCache = provider.NewProjectionCache()
		}
	}

	filesChanged := !hasCache || pctx.Force || !slices.Equal(prevCache.files, group.Files) || prevCache.dbStamp != dbStamp || forkChanged || !ownerIndexed || !allStoredMatchFP || len(removedSources) > 0
	anyChanged, anyRewritten, allContinued := filesChanged || pctx.Force, pctx.Force || forkChanged, hasCache && !filesChanged && !pctx.Force
	nextReducers := make(map[string]*rolloutReducer, len(group.Files))
	baseRevs := make(map[string]store.SourceBase, len(group.Files))
	sources := make([]store.SourceFile, 0, len(group.Files))
	finalizedTurns := make(map[string]int, len(group.Files))
	var totalBytes int64

	for _, path := range group.Files {
		if err := ctx.Err(); err != nil {
			return scan.ParseResult{}, err
		}
		info, err := provider.VerifyReadableRegular(path)
		if err != nil {
			(provider.ReadFailure{Path: path, Category: "read"}).Log(ctx, p.Agent())
			return scan.ParseResult{OwnerID: group.OwnerID, Blocked: true, ParseError: "One or more Codex rollouts could not be read"}, nil
		}
		fileID := rolloutFileID(path)
		var prevRed *rolloutReducer
		if hasCache && !pctx.Force && !forkChanged {
			prevRed = prevCache.reducers[path]
		}
		if allContinued {
			if ex, ok := storedByID[fileID]; prevRed == nil || !ok || ex.Revision < 1 || ex.Generation != prevRed.generation {
				allContinued = false
			} else {
				baseRevs[fileID] = store.SourceBase{Generation: ex.Generation, Revision: ex.Revision}
			}
		}
		modNS, idStr := store.TimeToUnixNano(info.ModTime()), scan.FileIdentity(info)
		if prevRed != nil && prevRed.state.Identity == idStr && prevRed.state.Size == info.Size() && prevRed.modifiedNS == modNS {
			nextReducers[path] = prevRed
			tid := prevRed.effectiveThreadID()
			if cur, exists := finalizedTurns[tid]; !exists || len(prevRed.order) < cur {
				finalizedTurns[tid] = len(prevRed.order)
			}
			sf := prevRed.sourceFile()
			sf.Fingerprint = expectedFP
			sources = append(sources, sf)
			totalBytes += prevRed.approxBytes
			continue
		}

		anyChanged = true
		red, rewritten, parseErr := p.parseRolloutFile(ctx, sr, path, fileID, prevRed, storedByID[fileID])
		if parseErr != nil {
			if errors.Is(parseErr, provider.ErrUnsupportedFormat) {
				(provider.ReadFailure{Path: path, Category: "unsupported"}).Log(ctx, p.Agent())
				return scan.ParseResult{
					OwnerID: group.OwnerID,
					Write: &store.SessionWrite{
						OwnerID: group.OwnerID, RemoveOwner: true,
						Sources: []store.SourceFile{{
							LogicalID: fileID, Path: path, Format: rolloutFormat(path),
							Generation: max(int64(1), storedByID[fileID].Generation), Identity: idStr,
							Size: info.Size(), ModifiedNS: modNS, Fingerprint: expectedFP, ParseError: parseErr.Error(),
						}},
					},
					ParseError: parseErr.Error(),
				}, nil
			}
			(provider.ReadFailure{Path: path, Category: "read"}).Log(ctx, p.Agent())
			return scan.ParseResult{OwnerID: group.OwnerID, Blocked: true, ParseError: parseErr.Error()}, nil
		}
		if rewritten {
			anyRewritten, allContinued = true, false
		}
		nextReducers[path] = red
		tid := red.effectiveThreadID()
		if limit := min(max(0, len(red.order)-1), red.earliestMutatedTurn); true {
			if cur, exists := finalizedTurns[tid]; !exists || limit < cur {
				finalizedTurns[tid] = limit
			}
		}
		sf := red.sourceFile()
		sf.Fingerprint = expectedFP
		sources = append(sources, sf)
		totalBytes += red.approxBytes
	}
	if !anyChanged {
		return scan.ParseResult{OwnerID: group.OwnerID, Unchanged: true}, nil
	}

	session, memberThreads := p.assembleComponent(group.Key, group.Files, nextReducers, dbThreads)
	if session == nil {
		for i := range sources {
			sources[i].Fingerprint = expectedEmptyFP
		}
		return scan.ParseResult{Write: &store.SessionWrite{OwnerID: group.OwnerID, Sources: sources, RemovedSources: removedSources}}, nil
	}

	var absorbedOwners []string
	var removedOwners []string
	seenRemoved := make(map[string]bool)
	if len(memberThreads) > 1 {
		for _, tid := range memberThreads {
			if tid == group.Key {
				continue
			}
			if oldOwner := "codex:" + provider.NativeKey(tid); !seenRemoved[oldOwner] && p.store.OwnerExists(ctx, oldOwner) {
				seenRemoved[oldOwner] = true
				absorbedOwners = append(absorbedOwners, oldOwner)
				removedOwners = append(removedOwners, oldOwner)
			}
		}
		slices.Sort(absorbedOwners)
	}
	for _, sf := range storedByID {
		if sf.NativeID == "" {
			continue
		}
		if fp, ok := decodeCodexFP(sf.Fingerprint); ok && fp.RootID != "" && fp.RootID != sf.NativeID {
			continue
		}
		oldOwner := "codex:" + provider.NativeKey(sf.NativeID)
		if oldOwner == group.OwnerID || seenRemoved[oldOwner] {
			continue
		}
		if p.store.OwnerExists(ctx, oldOwner) {
			seenRemoved[oldOwner] = true
			removedOwners = append(removedOwners, oldOwner)
		}
	}
	slices.Sort(removedOwners)
	if wantCache && (anyRewritten || len(removedSources) > 0 || len(removedOwners) > 0 || filesChanged) {
		nextProjCache = provider.NewProjectionCache()
	}

	write, pendingMedia, err := provider.ProjectSessionWithCache(session, p.store.ChannelScope(), pctx.NeedSnapshots, nextProjCache, finalizedTurns)
	if err != nil {
		return scan.ParseResult{}, err
	}
	if len(write.Messages) == 0 {
		for i := range sources {
			sources[i].Fingerprint = expectedEmptyFP
		}
	}
	write.Sources, write.RemovedSources = sources, removedSources
	write.AbsorbedOwners = absorbedOwners
	if allContinued && !anyRewritten && len(removedSources) == 0 && len(removedOwners) == 0 && len(baseRevs) == len(sources) {
		write.Incremental, write.BaseRevisions = true, baseRevs
	}

	var commitCache func()
	cacheBytes := max(int64(4096), totalBytes)
	absorbedThreads := slices.Clone(memberThreads)
	if pctx.Hot || (wantCache && p.lru.UsedBytes()+p.coldCacheSeen.Load()+cacheBytes <= defaultWarmCacheBytes) {
		nextCache := &groupCache{
			files:       slices.Clone(group.Files),
			dbStamp:     dbStamp,
			forkStamp:   forkStamp,
			fingerprint: expectedFP,
			reducers:    nextReducers,
			projCache:   nextProjCache,
		}
		isHot := pctx.Hot
		if !isHot {
			p.coldCacheSeen.Add(cacheBytes)
		}
		commitCache = func() {
			for _, tid := range absorbedThreads {
				if tid != group.Key {
					p.lru.Delete(tid)
				}
			}
			if isHot {
				p.lru.Put(group.Key, nextCache, cacheBytes)
			} else {
				p.lru.PutIfRoom(group.Key, nextCache, cacheBytes)
				p.coldCacheSeen.Add(-cacheBytes)
			}
		}
		if !pctx.DeferCacheCommit {
			commitCache()
		}
	} else if len(absorbedThreads) > 1 {
		commitCache = func() {
			for _, tid := range absorbedThreads {
				if tid != group.Key {
					p.lru.Delete(tid)
				}
			}
		}
		if !pctx.DeferCacheCommit {
			commitCache()
		}
	}
	return scan.ParseResult{OwnerID: write.OwnerID, Write: write, PendingMedia: pendingMedia, RemovedOwners: removedOwners, OnCommitted: commitCache}, nil
}

func (p *Provider) parseRolloutFile(ctx context.Context, sr *scan.StreamReader, path, fileID string, prevRed *rolloutReducer, stored store.SourceFile) (*rolloutReducer, bool, error) {
	lookup := func(parentID, childPath string) *parentCheckpoints {
		return p.lookupParentCheckpoints(ctx, parentID, childPath)
	}
	priorState, priorOrd, baseGen := scan.JSONLState{}, 0, int64(1)
	var red *rolloutReducer
	if prevRed != nil {
		priorState, priorOrd, baseGen = prevRed.state, prevRed.ordinal, prevRed.generation
		red = prevRed.cloneForAppend()
		red.lookupFork = lookup
	} else {
		if stored.Generation > 0 {
			baseGen = stored.Generation + 1
		}
		red = newRolloutReducer(path, fileID, rolloutFormat(path), baseGen, lookup)
	}
	rewritten := false
	res, err := sr.ReadStream(ctx, path, priorState, priorOrd, func(line scan.JSONLLine) error {
		if line.Ordinal == 1 && (red.ordinal > 0 || priorState.Offset > 0) {
			rewritten = true
			red.reset(baseGen + 1)
		}
		return red.Feed(line)
	})
	if err != nil {
		return nil, false, err
	}
	if res.Rewritten && !rewritten && priorState.Offset > 0 {
		red.reset(baseGen + 1)
	}
	red.state, red.modifiedNS = res.Next, store.TimeToUnixNano(res.ModifiedAt)
	return red, rewritten || res.Rewritten, nil
}

func (p *Provider) recoverPriorThread(ctx context.Context, path string) (string, string, string) {
	var tid, prevParent, prevRoot string
	p.metaMu.Lock()
	if hm, ok := p.headers[path]; ok {
		tid, prevParent = hm.threadID, hm.parent
	}
	prevRoot = p.fileToRoot[path]
	p.metaMu.Unlock()
	if p.store != nil {
		if sf, found, err := p.store.Source(ctx, rolloutFileID(path)); err == nil && found {
			tid = cmp.Or(tid, sf.NativeID)
			if fp, ok := decodeCodexFP(sf.Fingerprint); ok {
				prevRoot = cmp.Or(prevRoot, fp.RootID)
			}
		}
	}
	tid = cmp.Or(tid, fallbackThreadID(path))
	return tid, prevParent, prevRoot
}

func threadMetaEqual(a, b *threadMeta) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.threadID == b.threadID &&
		a.parent == b.parent &&
		a.forkedFrom == b.forkedFrom &&
		a.cwd == b.cwd &&
		a.title == b.title &&
		a.nickname == b.nickname &&
		a.role == b.role &&
		a.historyMode == b.historyMode &&
		a.sessionModel == b.sessionModel &&
		a.archived == b.archived &&
		a.subagent == b.subagent &&
		a.created.Equal(b.created) &&
		a.updated.Equal(b.updated)
}

func (p *Provider) computeGroupMetaStamp(ctx context.Context, rootID string, files []string, dbThreads map[string]*threadMeta) string {
	if len(dbThreads) == 0 {
		return ""
	}
	idSet := make(map[string]bool, len(files)+1)
	if rootID != "" {
		idSet[rootID] = true
	}
	for _, path := range files {
		p.metaMu.Lock()
		hm, ok := p.headers[path]
		p.metaMu.Unlock()
		if !ok {
			if info, err := provider.VerifyReadableRegular(path); err == nil {
				if readHM, herr := p.readHeaderCached(ctx, path, info); herr == nil {
					hm = readHM
					ok = true
				}
			}
		}
		if ok && hm.threadID != "" {
			idSet[hm.threadID] = true
		} else if tid := fallbackThreadID(path); tid != "" {
			idSet[tid] = true
		}
	}
	h := sha256.New()
	anyRow := false
	for _, tid := range slices.Sorted(maps.Keys(idSet)) {
		dm := dbThreads[tid]
		if dm == nil {
			continue
		}
		anyRow = true
		_, _ = io.WriteString(h, tid)
		_, _ = io.WriteString(h, "\x00")
		_, _ = io.WriteString(h, dm.parent)
		_, _ = io.WriteString(h, "\x00")
		_, _ = io.WriteString(h, dm.cwd)
		_, _ = io.WriteString(h, "\x00")
		_, _ = io.WriteString(h, dm.title)
		_, _ = io.WriteString(h, "\x00")
		_, _ = io.WriteString(h, dm.nickname)
		_, _ = io.WriteString(h, "\x00")
		_, _ = io.WriteString(h, dm.role)
		_, _ = io.WriteString(h, "\x00")
		_, _ = io.WriteString(h, dm.historyMode)
		_, _ = io.WriteString(h, "\x00")
		if dm.archived {
			_, _ = h.Write([]byte{'1'})
		} else {
			_, _ = h.Write([]byte{'0'})
		}
		if dm.subagent {
			_, _ = h.Write([]byte{'1'})
		} else {
			_, _ = h.Write([]byte{'0'})
		}
		_, _ = io.WriteString(h, "\x00")
		_, _ = io.WriteString(h, strconv.FormatInt(store.TimeToUnixNano(dm.created), 10))
		_, _ = io.WriteString(h, "\x00")
		_, _ = io.WriteString(h, strconv.FormatInt(store.TimeToUnixNano(dm.updated), 10))
		_, _ = io.WriteString(h, "\n")
	}
	if !anyRow {
		return ""
	}
	return hex.EncodeToString(h.Sum(nil))
}

func (p *Provider) computeForkStamp(ctx context.Context, files []string) string {
	deps := make(map[string]string)
	for _, path := range files {
		p.metaMu.Lock()
		hm, ok := p.headers[path]
		p.metaMu.Unlock()
		if !ok {
			if info, err := provider.VerifyReadableRegular(path); err == nil {
				if readHM, herr := p.readHeaderCached(ctx, path, info); herr == nil {
					hm = readHM
				}
			}
		}
		if hm.forkedFrom != "" {
			if _, exists := deps[hm.forkedFrom]; !exists {
				deps[hm.forkedFrom] = path
			}
		}
	}
	if len(deps) == 0 {
		return ""
	}
	var parts []string
	for _, parentID := range slices.Sorted(maps.Keys(deps)) {
		parentPath := p.findParentRollout(parentID, deps[parentID])
		if parentPath == "" {
			parts = append(parts, parentID+"=missing")
			continue
		}
		info, err := os.Stat(parentPath)
		if err != nil || !info.Mode().IsRegular() {
			parts = append(parts, parentID+"=missing")
			continue
		}
		parts = append(parts, fmt.Sprintf("%s=%s:%s:%d:%d",
			parentID, parentPath, scan.FileIdentity(info), info.Size(), store.TimeToUnixNano(info.ModTime()),
		))
	}
	return strings.Join(parts, "|")
}

func (p *Provider) checkUnchanged(ctx context.Context, group scan.Group, storedByID map[string]store.SourceFile, expectedFP, expectedEmptyFP string, ownerIndexed bool) (bool, bool) {
	if len(group.Files) == 0 || len(storedByID) != len(group.Files) {
		return false, false
	}
	for _, path := range group.Files {
		ex, ok := storedByID[rolloutFileID(path)]
		if !ok {
			return false, false
		}
		info, err := provider.VerifyReadableRegular(path)
		if err != nil {
			(provider.ReadFailure{Path: path, Category: "read"}).Log(ctx, p.Agent())
			return false, true
		}
		if ex.Path != path || ex.Identity != scan.FileIdentity(info) || ex.Size != info.Size() ||
			ex.ModifiedNS != store.TimeToUnixNano(info.ModTime()) {
			return false, false
		}
		switch {
		case ex.ParseError != "":
			if ex.Fingerprint != expectedFP {
				return false, false
			}
		case ownerIndexed:
			if ex.Fingerprint != expectedFP {
				return false, false
			}
		default:
			if ex.Fingerprint != expectedEmptyFP {
				return false, false
			}
		}
	}
	return true, false
}

func (p *Provider) assembleComponent(rootID string, files []string, reducers map[string]*rolloutReducer, dbThreads map[string]*threadMeta) (*provider.Session, []string) {
	type threadAgg struct {
		threadMeta
		single       *rolloutReducer
		sources      []store.SourceRef
		turns        map[string]*turnRecord
		order        []string
		outputs      *outputMaps
		anchors      map[string]threadAnchor
		itemPos      map[string]itemPos
		pendingUsage *provider.Usage
	}
	byThread := make(map[string]*threadAgg)
	getAgg := func(id string) *threadAgg {
		if a := byThread[id]; a != nil {
			return a
		}
		a := &threadAgg{threadID: id, anchors: make(map[string]threadAnchor)}
		if dm := dbThreads[id]; dm != nil {
			a.mergeFrom(*dm, true)
		}
		byThread[id] = a
		return a
	}
	mergeRolloutTurns := func(agg *threadAgg, red *rolloutReducer) {
		maps.Copy(agg.outputs.formatted, red.outputs.formatted)
		maps.Copy(agg.outputs.formattedRefs, red.outputs.formattedRefs)
		maps.Copy(agg.outputs.outputs, red.outputs.outputs)
		maps.Copy(agg.outputs.outputRefs, red.outputs.outputRefs)
		for _, turnID := range red.order {
			src := red.turns[turnID]
			dst := agg.turns[turnID]
			if dst == nil {
				dst = &turnRecord{
					ID: src.ID, Key: src.Key, Order: len(agg.order) + 1, Sources: slices.Clone(src.Sources),
					Started: src.Started, Completed: src.Completed,
					FirstEvent: src.FirstEvent, LastEvent: src.LastEvent,
					Model: src.Model, ResponseModel: src.ResponseModel, OldArchive: src.OldArchive,
				}
				agg.turns[turnID] = dst
				agg.order = append(agg.order, turnID)
			}
			applyStatus(dst, src.Status, src.StatusAt)
			dst.Started, dst.Completed = firstTime(dst.Started, src.Started), firstTime(dst.Completed, src.Completed)
			if !src.FirstEvent.IsZero() && (dst.FirstEvent.IsZero() || src.FirstEvent.Before(dst.FirstEvent)) {
				dst.FirstEvent = src.FirstEvent
			}
			if src.LastEvent.After(dst.LastEvent) {
				dst.LastEvent = src.LastEvent
			}
			dst.Model = cmp.Or(dst.Model, src.Model)
			dst.ResponseModel = cmp.Or(dst.ResponseModel, src.ResponseModel)
			dst.OldArchive = dst.OldArchive || src.OldArchive
			dst.Usage = addUsage(dst.Usage, src.Usage)
			for _, entry := range src.Items {
				insertTurnItem(agg.turns, agg.itemPos, dst, entry)
			}
		}
	}

	for _, path := range files {
		red := reducers[path]
		if red == nil {
			continue
		}
		agg := getAgg(red.effectiveThreadID())
		agg.sources = append(agg.sources, red.sessionRef())
		agg.mergeFrom(red.threadMeta, false)
		agg.pendingUsage = addUsage(agg.pendingUsage, red.pendingUsage)
		if agg.single == nil && agg.turns == nil {
			agg.single, agg.turns, agg.order, agg.outputs = red, red.turns, red.order, red.outputs
			continue
		}
		if agg.single != nil {
			first := agg.single
			agg.single = nil
			agg.turns, agg.order, agg.outputs, agg.itemPos = make(map[string]*turnRecord, len(first.turns)), nil, newOutputMaps(), make(map[string]itemPos)
			mergeRolloutTurns(agg, first)
		}
		mergeRolloutTurns(agg, red)
	}

	rootAgg := byThread[rootID]
	if rootAgg == nil || len(rootAgg.sources) == 0 {
		return nil, nil
	}

	buildThread := func(agg *threadAgg) (*provider.Thread, string) {
		ids := slices.Clone(agg.order)
		maxOrder := 0
		for _, id := range ids {
			if t := agg.turns[id]; t != nil && t.Order > maxOrder {
				maxOrder = t.Order
			}
		}
		sort.SliceStable(ids, func(i, j int) bool {
			l, r := agg.turns[ids[i]], agg.turns[ids[j]]
			ls, rs := firstTime(l.Started, l.FirstEvent), firstTime(r.Started, r.FirstEvent)
			if !ls.Equal(rs) {
				return ls.Before(rs)
			}
			return l.Order < r.Order
		})
		thread := &provider.Thread{
			SourceRefs: agg.sources, NativeID: agg.threadID,
			Name: cmp.Or(agg.nickname, agg.role, agg.title), CreatedAt: agg.created,
		}
		var firstTitle string
		for _, id := range ids {
			turn := agg.turns[id]
			turnNative := turnKey(agg.threadID, turn.Key)
			items := slices.Clone(turn.Items)
			sort.SliceStable(items, func(i, j int) bool {
				if items[i].Ordinal != items[j].Ordinal {
					return items[i].Ordinal < items[j].Ordinal
				}
				return cmp.Or(items[i].Step, items[i].ID) < cmp.Or(items[j].Step, items[j].ID)
			})
			var replyTo string
			for _, entry := range items {
				if entry.User && entry.Input {
					nativeID, text, anchorCopy := provider.ScopedKey(agg.threadID, entry.ID), userTextValue(entry.Payload), entry.Anchor
					thread.Inputs = append(thread.Inputs, provider.Input{
						IdentityRef: &anchorCopy, SourceRefs: []store.SourceRef{inputReference(entry.Ref)},
						NativeID: nativeID, Text: text, Time: firstTime(entry.Time, turn.Started),
						Media: userMediaValue(entry.Payload, nativeID), OldArchive: turn.OldArchive,
					})
					replyTo = nativeID
					if firstTitle == "" && text != "" {
						firstTitle = provider.FitText(provider.FirstLine(text), 200)
					}
				}
			}
			extractAnchors(agg.anchors, agg.outputs, turnNative, items)
			var blocks []provider.Block
			for _, entry := range items {
				if !entry.User && !isOutputOnly(entry) {
					if block, ok := convertItem(agg.outputs, entry); ok {
						blocks = append(blocks, block)
					}
				}
			}
			started := firstTime(turn.Started, firstItemTime(items), turn.FirstEvent)
			durStart := firstTime(turn.Started, turn.FirstEvent, firstItemTime(items))
			endAt := firstTime(turn.Completed, turn.LastEvent)
			var durationMS int64
			if !durStart.IsZero() && !endAt.IsZero() && endAt.After(durStart) {
				durationMS = endAt.Sub(durStart).Milliseconds()
			}
			usage := turn.Usage
			if agg.pendingUsage != nil && turn.Order == maxOrder {
				var merged *provider.Usage
				if usage != nil {
					cp := *usage
					merged = &cp
				}
				usage = addUsage(merged, agg.pendingUsage)
			}
			status := normalizeStatus(turn.Status)
			if status == provider.StatusRunning && turn.Order < maxOrder {
				status = provider.StatusInterrupted
				for i := range blocks {
					if t := blocks[i].Tool; t != nil && (t.Status == "running" || t.Status == "pending") {
						t.Status = provider.StatusInterrupted
					}
				}
			}
			thread.Turns = append(thread.Turns, provider.Turn{
				SourceRefs: turn.Sources, NativeID: turnNative, Time: started, StartedAt: started,
				DurationMS: durationMS, Model: cmp.Or(turn.Model, agg.sessionModel, turn.ResponseModel),
				Status: status, ReplyToNative: replyTo, InputMissing: replyTo == "",
				Usage: usage, OldArchive: turn.OldArchive, Blocks: blocks,
			})
		}
		if thread.CreatedAt.IsZero() && len(thread.Inputs) > 0 {
			thread.CreatedAt = thread.Inputs[0].Time
		}
		return thread, firstTitle
	}

	rootThread, firstTitle := buildThread(rootAgg)
	session := &provider.Session{
		SourceRefs: rootAgg.sources, Agent: p.Agent(), NativeID: rootID, CWD: rootAgg.cwd,
		Title:     cmp.Or(provider.FitText(rootAgg.title, 200), firstTitle),
		CreatedAt: rootAgg.created, UpdatedAt: rootAgg.updated,
		ParentSession: rootAgg.forkedFrom, IsFork: rootAgg.forkedFrom != "",
		OldArchive: rootAgg.archived, Extra: make(map[string]string),
		Threads: []*provider.Thread{rootThread},
	}
	if rootAgg.archived {
		session.Extra["archived"] = "true"
	}
	if rootAgg.historyMode != "" {
		session.Extra["historyMode"] = rootAgg.historyMode
	}

	visited := map[string]bool{rootID: true}
	memberIDs, queue := []string{rootID}, []string{rootID}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		var childIDs []string
		for id, agg := range byThread {
			if !visited[id] && agg.parent == cur && len(agg.sources) > 0 {
				childIDs = append(childIDs, id)
			}
		}
		slices.Sort(childIDs)
		for _, cid := range childIDs {
			visited[cid] = true
			memberIDs = append(memberIDs, cid)
			childThread, _ := buildThread(byThread[cid])
			childThread.ParentNativeID = cur
			if parentAgg := byThread[cur]; parentAgg == nil {
				childThread.OrphanReason = provider.OrphanParentMissing
			} else if anchor, ok := parentAgg.anchors[cid]; ok && anchor.Turn != "" {
				childThread.AnchorNativeID, childThread.Evidence = anchor.Turn, anchor.Evidence
			} else {
				childThread.OrphanReason = provider.OrphanParentUnscanned
			}
			session.Threads = append(session.Threads, childThread)
			queue = append(queue, cid)
		}
	}
	session.Content = provider.SessionContent(session)
	return session, memberIDs
}

func extractAnchors(anchors map[string]threadAnchor, outputs *outputMaps, turnNative string, items []itemEntry) {
	for _, entry := range items {
		p := entry.Payload
		if p == nil {
			continue
		}
		switch strings.ToLower(entry.Typ) {
		case "subagentactivity":
			child := cmp.Or(p.AgentThreadID, p.AgentThreadIDAlt)
			status := strings.ToLower(cmp.Or(p.Status, p.Kind))
			if child != "" && (status == "" || strings.Contains(status, "start")) {
				anchors[child] = threadAnchor{Turn: turnNative, Evidence: provider.EvidenceActivityStart}
			}
		case "collabagenttoolcall":
			if tool := strings.ToLower(p.Tool); tool == "" || strings.Contains(tool, "spawn") {
				for _, child := range p.ReceiverIDs {
					if child != "" {
						anchors[child] = threadAnchor{Turn: turnNative, Evidence: provider.EvidenceCollabAgent}
					}
				}
			}
		case "function_call", "custom_tool_call":
			if strings.ToLower(p.Name) == "spawn_agent" && outputs != nil {
				if child := agentIDFromOutput(outputs.outputs[p.CallID]); child != "" {
					anchors[child] = threadAnchor{Turn: turnNative, Evidence: provider.EvidenceSpawnResult}
				}
			}
		}
	}
}

func (p *Provider) lookupParentCheckpoints(ctx context.Context, parentID, childPath string) *parentCheckpoints {
	parentPath := p.findParentRollout(parentID, childPath)
	if parentPath == "" {
		return nil
	}
	info, err := provider.VerifyReadableRegular(parentPath)
	if err != nil {
		return nil
	}
	modNS := store.TimeToUnixNano(info.ModTime())
	p.metaMu.Lock()
	for _, entry := range p.forkCache {
		if entry.path == parentPath && entry.size == info.Size() && entry.modNS == modNS {
			p.metaMu.Unlock()
			return entry.data
		}
	}
	p.metaMu.Unlock()

	sr := scan.NewStreamReader()
	defer sr.Close()
	marks, totals, turns := make(map[cxCheckpoint]bool), make(map[tokenUsage]bool), make(map[string]bool)
	var lastTotal *tokenUsage
	recordTok := func(raw jsontext.Value) {
		if total, last := parseTokenInfo(raw); total != nil {
			totals[*total] = true
			cp := *total
			lastTotal = &cp
			if last != nil {
				marks[cxCheckpoint{*total, *last}] = true
			}
		}
	}
	if _, err := sr.ReadStream(ctx, parentPath, scan.JSONLState{}, 0, func(line scan.JSONLLine) error {
		if line.Skipped {
			return nil
		}
		var env rolloutEnvelope
		if json.Unmarshal(line.Value, &env) != nil {
			return nil
		}
		if env.TurnID != "" {
			turns[env.TurnID] = true
		}
		switch env.Type {
		case "turn_context":
			var tc struct {
				TurnID string `json:"turn_id"`
			}
			if json.Unmarshal(env.Payload, &tc) == nil && tc.TurnID != "" {
				turns[tc.TurnID] = true
			}
		case "token_usage_record":
			recordTok(env.Payload)
		case "event_msg":
			var ev struct {
				Type   string         `json:"type"`
				TurnID string         `json:"turn_id"`
				Info   jsontext.Value `json:"info"`
			}
			if json.Unmarshal(env.Payload, &ev) == nil {
				if ev.TurnID != "" {
					turns[ev.TurnID] = true
				}
				if ev.Type == "token_count" {
					recordTok(ev.Info)
				}
			}
		}
		return nil
	}); err != nil {
		return nil
	}
	res := &parentCheckpoints{marks: marks, totals: totals, turns: turns, lastTotal: lastTotal}
	p.metaMu.Lock()
	p.forkCache = append(p.forkCache, forkCacheEntry{path: parentPath, size: info.Size(), modNS: modNS, data: res})
	if len(p.forkCache) > maxForkParentCache {
		p.forkCache = append([]forkCacheEntry(nil), p.forkCache[len(p.forkCache)-maxForkParentCache:]...)
	}
	p.metaMu.Unlock()
	return res
}

func (p *Provider) findParentRollout(parentID, childPath string) string {
	if parentID == "" || strings.ContainsAny(parentID, `/\*?[`) {
		return ""
	}
	p.metaMu.Lock()
	cached := p.threadRolloutPath[parentID]
	p.metaMu.Unlock()
	if cached != "" && cached != childPath {
		if _, err := os.Stat(cached); err == nil {
			return cached
		}
	}
	name := "rollout-*-" + parentID + "*.jsonl*"
	match := func(pattern string) string {
		found, _ := filepath.Glob(pattern)
		slices.Sort(found)
		for _, path := range found {
			if path != childPath && isRolloutFile(filepath.Base(path)) {
				return path
			}
		}
		return ""
	}
	sessions := filepath.Join(p.root, "sessions")
	if at, ok := uuidV7Time(parentID); ok {
		for _, d := range []int{0, -1, 1} {
			day := at.AddDate(0, 0, d).Local()
			if hit := match(filepath.Join(sessions, day.Format("2006"), day.Format("01"), day.Format("02"), name)); hit != "" {
				return hit
			}
		}
	}
	return cmp.Or(match(filepath.Join(sessions, "*", "*", "*", name)), match(filepath.Join(sessions, name)), match(filepath.Join(p.root, "archived_sessions", name)))
}

func uuidV7Time(id string) (time.Time, bool) {
	h := strings.ReplaceAll(id, "-", "")
	if len(h) != 32 || h[12] != '7' {
		return time.Time{}, false
	}
	b, err := hex.DecodeString(h[:12])
	if err != nil {
		return time.Time{}, false
	}
	var ms int64
	for _, c := range b {
		ms = ms<<8 | int64(c)
	}
	return time.UnixMilli(ms), true
}

func (p *Provider) readHeaderCached(_ context.Context, path string, info os.FileInfo) (headerMeta, error) {
	idStr, modNS := scan.FileIdentity(info), store.TimeToUnixNano(info.ModTime())
	p.metaMu.Lock()
	if cached, ok := p.headers[path]; ok && cached.identity == idStr && cached.size == info.Size() && cached.modNS == modNS {
		p.metaMu.Unlock()
		return cached, nil
	}
	p.metaMu.Unlock()

	line, err := readFirstRolloutLine(path)
	if err != nil {
		return headerMeta{}, err
	}
	hm := headerMeta{identity: idStr, size: info.Size(), modNS: modNS}
	var env rolloutEnvelope
	if len(line) > 0 && json.Unmarshal(line, &env) == nil && env.Type == "session_meta" {
		var payload struct {
			ID           string         `json:"id"`
			SessionID    string         `json:"session_id"`
			ForkedFromID string         `json:"forked_from_id"`
			CWD          string         `json:"cwd"`
			Title        string         `json:"title"`
			Timestamp    string         `json:"timestamp"`
			Source       jsontext.Value `json:"source"`
			Parent       string         `json:"parent_thread_id"`
		}
		if json.Unmarshal(env.Payload, &payload) == nil {
			si := parseSource(payload.Source)
			hm.threadMeta = threadMeta{
				threadID: cmp.Or(payload.ID, payload.SessionID), forkedFrom: payload.ForkedFromID,
				cwd: payload.CWD, title: provider.FitText(payload.Title, 200),
				created: firstTime(provider.ParseTime(payload.Timestamp), provider.ParseTime(env.Timestamp)),
				parent:  cmp.Or(payload.Parent, si.parent), subagent: si.subagent,
			}
		}
	}
	hm.threadID = cmp.Or(hm.threadID, fallbackThreadID(path))
	p.metaMu.Lock()
	p.headers[path] = hm
	p.metaMu.Unlock()
	return hm, nil
}

func readFirstRolloutLine(path string) ([]byte, error) {
	f, err := scan.OpenRegularFile(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var r io.Reader = f
	if strings.HasSuffix(strings.ToLower(path), ".zst") {
		dec, err := zstd.NewReader(f, zstd.WithDecoderConcurrency(1), zstd.WithDecoderLowmem(true))
		if err != nil {
			return nil, err
		}
		defer dec.Close()
		r = dec
	}
	line, err := bufio.NewReaderSize(io.LimitReader(r, 1<<20), 16<<10).ReadBytes('\n')
	if err != nil && err != io.EOF {
		return nil, err
	}
	return line, nil
}

func (p *Provider) isStateDatabase(path string) bool {
	if filepath.Clean(filepath.Dir(path)) != filepath.Clean(p.root) {
		return false
	}
	name := filepath.Base(path)
	return strings.HasPrefix(name, "state") && strings.HasSuffix(name, ".sqlite")
}

func isRolloutFile(name string) bool {
	lower := strings.ToLower(name)
	return strings.HasSuffix(lower, ".jsonl") || strings.HasSuffix(lower, ".jsonl.zst")
}

func rolloutFormat(path string) string {
	if strings.HasSuffix(strings.ToLower(path), ".zst") {
		return "zstd"
	}
	return "jsonl"
}

func twinStemKey(path string) string { return filepath.Join(filepath.Dir(path), sourceFileKey(path)) }

func isOutputOnly(entry itemEntry) bool {
	return strings.EqualFold(entry.Typ, "function_call_output") || strings.EqualFold(entry.Typ, "custom_tool_call_output")
}

func databaseFingerprint(path string) string {
	parts := []string{path}
	for _, suffix := range []string{"", "-wal"} {
		if info, err := os.Stat(path + suffix); err == nil {
			parts = append(parts, scan.FileIdentity(info)+":"+info.ModTime().UTC().Format(time.RFC3339Nano)+":"+strconv.FormatInt(info.Size(), 10))
		}
	}
	return strings.Join(parts, "|")
}

func firstItemTime(items []itemEntry) time.Time {
	for _, entry := range items {
		if !entry.Time.IsZero() {
			return entry.Time
		}
	}
	return time.Time{}
}

func firstTime(values ...time.Time) time.Time {
	for _, value := range values {
		if !value.IsZero() {
			return value
		}
	}
	return time.Time{}
}

func parseMillisCol(value string) time.Time {
	parsed, _ := strconv.ParseInt(strings.TrimSpace(value), 10, 64)
	return provider.ParseMillis(parsed)
}

func parseEpochCol(value string) time.Time {
	value = strings.TrimSpace(value)
	if value == "" {
		return time.Time{}
	}
	if parsed, err := strconv.ParseInt(value, 10, 64); err == nil {
		switch {
		case parsed <= 0:
			return time.Time{}
		case parsed < 1e11:
			return provider.ParseUnixSeconds(parsed)
		case parsed < 1e14:
			return provider.ParseMillis(parsed)
		case parsed < 1e17:
			return time.UnixMicro(parsed).UTC()
		default:
			return time.Unix(0, parsed).UTC()
		}
	}
	return provider.ParseTime(value)
}
