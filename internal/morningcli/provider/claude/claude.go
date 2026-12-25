// Package claude imports Claude Code JSONL history and subagents as read-only data using a single unified reducer (C11).
package claude

import (
	"cmp"
	"context"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/vibeidle/morning/internal/morningcli/provider"
	"github.com/vibeidle/morning/internal/morningcli/scan"
	"github.com/vibeidle/morning/internal/morningcli/store"
	"github.com/vibeidle/morning/internal/morningcli/wsl"
)

const defaultWarmCacheBytes = 24 << 20 // 24 MiB simple ByteLRU warm reducer cache (C6)

type groupCache struct {
	files     []string
	empty     bool
	reducers  map[string]*fileReducer
	projCache *provider.ProjectionCache
}

func claudeFingerprint(metaStamp string, empty bool) string {
	if empty {
		if metaStamp == "" {
			return "empty"
		}
		return "empty|" + metaStamp
	}
	return "indexed|" + metaStamp
}

// Provider reads Claude Code project history under CLAUDE_CONFIG_DIR or ~/.claude.
type Provider struct {
	root  string
	store *store.Store
	lru   *scan.ByteLRU[string, *groupCache]

	watchMu           sync.Mutex
	subagentLinksInit bool
	subagentLinks     map[string][]string
}

var (
	_ scan.Provider       = (*Provider)(nil)
	_ provider.BodyReader = (*Provider)(nil)
)

// DefaultRoot resolves CLAUDE_CONFIG_DIR or ~/.claude without creating directories.
func DefaultRoot() string {
	return provider.EnvRoot([]string{"CLAUDE_CONFIG_DIR"}, func() string { return provider.JoinHome(".claude") })
}

// New uses CLAUDE_CONFIG_DIR (default ~/.claude) and returns nil and false if absent.
func New(st *store.Store) (*Provider, bool) {
	root := DefaultRoot()
	if root == "" || !provider.Exists(root) {
		return nil, false
	}
	return NewAt(root, st), true
}

// NewAt creates a Claude provider rooted at root.
func NewAt(root string, st *store.Store) *Provider {
	return &Provider{
		root:          root,
		store:         st,
		lru:           scan.NewByteLRU[string, *groupCache](defaultWarmCacheBytes),
		subagentLinks: make(map[string][]string),
	}
}

// Agent returns the source name.
func (p *Provider) Agent() string { return "claude" }

// Root returns the configuration directory scanned.
func (p *Provider) Root() string { return p.root }

// EvictGroup drops warm reducer cache for a group key.
func (p *Provider) EvictGroup(key string) {
	p.lru.Delete(key)
}

// WatchPaths returns <root>/projects plus any external target directories backing symlinked subagents dirs.
func (p *Provider) WatchPaths() []string {
	projects := filepath.Join(p.root, "projects")
	p.watchMu.Lock()
	init := p.subagentLinksInit
	p.watchMu.Unlock()
	if !init {
		p.refreshSubagentLinks()
	}
	paths := []string{projects}
	p.watchMu.Lock()
	targets := slices.Sorted(maps.Keys(p.subagentLinks))
	p.watchMu.Unlock()
	cleanProjects := filepath.Clean(projects)
	if resolved, err := filepath.EvalSymlinks(projects); err == nil {
		cleanProjects = filepath.Clean(resolved)
	}
	sep := string(filepath.Separator)
	for _, target := range targets {
		rel, err := filepath.Rel(cleanProjects, target)
		if err == nil && (rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+sep))) {
			continue
		}
		paths = append(paths, target)
	}
	return paths
}

// Discover performs Stage 1 stdlib discovery, grouping <sessionUUID>.jsonl + <sessionUUID>/subagents/agent-*.jsonl,
// isolating unreadable sibling project dirs, and enforcing group-level failure isolation (M6).
func (p *Provider) Discover(ctx context.Context) (scan.DiscoveryResult, error) {
	var res scan.DiscoveryResult
	res.OrphanReasons = make(map[string]string)
	links := make(map[string][]string)
	unc := wsl.IsUNCPath(p.root)

	projects := filepath.Join(p.root, "projects")
	projEntries, err := os.ReadDir(projects)
	if err != nil {
		if wsl.IsUnavailableUNCError(projects, err) {
			return res, err
		}
		if os.IsNotExist(err) {
			p.setSubagentLinks(links)
			return res, nil
		}
		return res, err
	}

	type groupBuild struct {
		rootPath  string
		hasRoot   bool
		files     []string
		modTime   time.Time
		totalSize int64
		blocked   bool
		blockErr  string
	}
	byRoot := make(map[string]*groupBuild)
	getGroup := func(rootPath string) *groupBuild {
		g := byRoot[rootPath]
		if g == nil {
			g = &groupBuild{rootPath: rootPath}
			byRoot[rootPath] = g
		}
		return g
	}

	for _, proj := range projEntries {
		if err := ctx.Err(); err != nil {
			return res, err
		}
		if unc && proj.Type()&(fs.ModeSymlink|fs.ModeIrregular) != 0 {
			continue
		}
		if !proj.IsDir() {
			continue
		}
		projDir := filepath.Join(projects, proj.Name())
		entries, err := os.ReadDir(projDir)
		if err != nil {
			if wsl.IsUnavailableUNCError(projDir, err) {
				return res, err
			}
			if os.IsNotExist(err) {
				continue
			}
			res.UnreadableDirs = append(res.UnreadableDirs, projDir)
			(provider.ReadFailure{Path: projDir, Category: "read"}).Log(ctx, p.Agent())
			continue
		}

		for _, item := range entries {
			if unc && item.Type()&(fs.ModeSymlink|fs.ModeIrregular) != 0 {
				continue
			}
			itemPath := filepath.Join(projDir, item.Name())
			if item.IsDir() {
				subDir := filepath.Join(itemPath, "subagents")
				recordSubagentLink(links, subDir)
				subFiles, subMod, subSize, subBlocked, subErr, fatalErr := p.scanSubagentsDir(ctx, subDir)
				if fatalErr != nil {
					return res, fatalErr
				}
				if subBlocked {
					g := getGroup(itemPath + ".jsonl")
					g.blocked = true
					g.blockErr = subErr
					continue
				}
				if len(subFiles) > 0 {
					g := getGroup(itemPath + ".jsonl")
					g.files = append(g.files, subFiles...)
					g.totalSize += subSize
					if subMod.After(g.modTime) {
						g.modTime = subMod
					}
				}
				continue
			}

			if !strings.HasSuffix(item.Name(), ".jsonl") {
				continue
			}
			info, ok, statErr := regularFileStat(itemPath, item)
			if statErr != nil {
				if wsl.IsUnavailableUNCError(itemPath, statErr) {
					return res, statErr
				}
				g := getGroup(itemPath)
				g.blocked = true
				g.blockErr = "root transcript unreadable"
				(provider.ReadFailure{Path: itemPath, Category: "read"}).Log(ctx, p.Agent())
				continue
			}
			if !ok {
				continue
			}
			g := getGroup(itemPath)
			g.hasRoot = true
			g.files = append(g.files, itemPath)
			g.totalSize += info.Size()
			if info.ModTime().After(g.modTime) {
				g.modTime = info.ModTime()
			}
		}
	}

	p.setSubagentLinks(links)

	bestByOwner := make(map[string]claudeCandidate, len(byRoot))
	for _, g := range byRoot {
		if !g.hasRoot && !g.blocked {
			for _, subPath := range g.files {
				base := strings.TrimSuffix(filepath.Base(subPath), ".jsonl")
				nativeID := strings.TrimPrefix(base, "agent-")
				res.OrphanReasons[nativeID] = provider.OrphanParentMissing
			}
			continue
		}
		slices.Sort(g.files)
		baseID := strings.TrimSuffix(filepath.Base(g.rootPath), ".jsonl")
		ownerID := "claude:" + provider.NativeKey(baseID)
		cand := claudeCandidate{
			group: scan.Group{
				Key:      g.rootPath,
				OwnerID:  ownerID,
				ModTime:  g.modTime,
				Files:    g.files,
				Blocked:  g.blocked,
				BlockErr: g.blockErr,
			},
			totalSize: g.totalSize,
		}
		if prev, exists := bestByOwner[ownerID]; !exists || betterClaudeCandidate(cand, prev) {
			bestByOwner[ownerID] = cand
		}
	}
	for _, ownerID := range slices.Sorted(maps.Keys(bestByOwner)) {
		res.Groups = append(res.Groups, bestByOwner[ownerID].group)
	}
	return res, nil
}

// DiscoverPlaceholder constructs a lightweight Stage 1 'indexing' placeholder from the root JSONL header.
func (p *Provider) DiscoverPlaceholder(ctx context.Context, group scan.Group) *store.SessionPlaceholder {
	if group.Blocked || group.Key == "" {
		return nil
	}
	var header envelope
	_ = provider.ReadFirstJSONLine(ctx, group.Key, &header)
	baseID := strings.TrimSuffix(filepath.Base(group.Key), ".jsonl")
	nativeID := cmp.Or(header.SessionID, baseID)
	ownerID := "claude:" + provider.NativeKey(nativeID)
	title := cmp.Or(header.CustomTitle, header.AITitle)
	createdAt := provider.ParseTime(header.Timestamp)
	updatedAt := group.ModTime.UTC()
	return &store.SessionPlaceholder{
		ID:              ownerID,
		NativeID:        nativeID,
		CWD:             provider.DisplayText(header.CWD),
		LastMessageTime: updatedAt,
		Payload:         provider.BuildPlaceholderPayload(p.Agent(), nativeID, header.CWD, title, createdAt, updatedAt),
	}
}

// ResolveFiles maps changed file paths (from 2s hot polling) directly to affected Claude session groups.
// Normalizes physical paths back to logical <root>/projects when projects/ is a symlink (M6).
func (p *Provider) ResolveFiles(ctx context.Context, paths []string) ([]scan.Group, error) {
	projects := filepath.Clean(filepath.Join(p.root, "projects"))
	projectsResolved := ""
	if resolved, err := filepath.EvalSymlinks(projects); err == nil {
		if clean := filepath.Clean(resolved); clean != projects {
			projectsResolved = clean
		}
	}
	sep := string(filepath.Separator)
	roots := make(map[string]bool)
	for _, hint := range p.expandSubagentHints(paths) {
		target := filepath.Clean(hint)
		if before, ok := strings.CutSuffix(target, ".meta.json"); ok {
			target = before + ".jsonl"
		}
		if !strings.HasSuffix(target, ".jsonl") {
			continue
		}
		if projectsResolved != "" {
			if rel, err := filepath.Rel(projectsResolved, target); err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+sep) {
				target = filepath.Join(projects, rel)
			}
		}
		rel, err := filepath.Rel(projects, target)
		if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+sep) {
			continue
		}
		root := rootSessionFile(target)
		if filepath.Clean(filepath.Dir(filepath.Dir(root))) != projects {
			continue
		}
		roots[root] = true
	}
	if len(roots) == 0 {
		return nil, nil
	}
	byBaseID := make(map[string][]string, len(roots))
	for _, root := range slices.Sorted(maps.Keys(roots)) {
		baseID := strings.TrimSuffix(filepath.Base(root), ".jsonl")
		byBaseID[baseID] = append(byBaseID[baseID], root)
	}
	groups := make([]scan.Group, 0, len(byBaseID))
	for _, baseID := range slices.Sorted(maps.Keys(byBaseID)) {
		g, exists, err := p.resolveAuthoritativeByBaseID(ctx, baseID, byBaseID[baseID]...)
		if err != nil {
			return nil, err
		}
		if exists {
			groups = append(groups, g)
		}
	}
	return groups, nil
}

// ResolveOwner maps a single ownerID ("claude:<sessionUUID>") directly to its Group for single-session Refresh (Section 0.3 #6).
// Propagates permission/read errors (e.g. EACCES after dir rename) so unreadable dirs never trigger owner deletion (M9).
func (p *Provider) ResolveOwner(ctx context.Context, ownerID string) (scan.Group, bool, error) {
	nativeKey := strings.TrimPrefix(ownerID, "claude:")
	var extraRoots []string
	if sf, found, err := p.store.Source(ctx, nativeKey); err == nil && found && sf.Path != "" {
		extraRoots = append(extraRoots, rootSessionFile(sf.Path))
	}
	return p.resolveAuthoritativeByBaseID(ctx, nativeKey, extraRoots...)
}

type claudeCandidate struct {
	group     scan.Group
	totalSize int64
}

func betterClaudeCandidate(a, b claudeCandidate) bool {
	if a.group.Blocked != b.group.Blocked {
		return !a.group.Blocked
	}
	if a.totalSize != b.totalSize {
		return a.totalSize > b.totalSize
	}
	if !a.group.ModTime.Equal(b.group.ModTime) {
		return a.group.ModTime.After(b.group.ModTime)
	}
	return a.group.Key < b.group.Key
}

// resolveAuthoritativeByBaseID selects the single deterministic authoritative file for one Claude session baseID
// across all project directories, matching Discover's selection rule (G3).
func (p *Provider) resolveAuthoritativeByBaseID(ctx context.Context, baseID string, extraRoots ...string) (scan.Group, bool, error) {
	seen := make(map[string]bool)
	var best claudeCandidate
	hasBest := false
	var readErr error
	consider := func(rootPath string) error {
		clean := filepath.Clean(rootPath)
		if clean == "" || clean == "." || seen[clean] {
			return nil
		}
		seen[clean] = true
		cand, exists, err := p.inspectGroupCandidate(ctx, clean)
		if err != nil {
			return err
		}
		if !exists {
			return nil
		}
		if !hasBest || betterClaudeCandidate(cand, best) {
			best, hasBest = cand, true
		}
		return nil
	}

	projects := filepath.Join(p.root, "projects")
	projEntries, err := os.ReadDir(projects)
	if err != nil {
		if !provider.IsNotExist(projects, err) {
			return scan.Group{}, false, err
		}
	} else {
		for _, proj := range projEntries {
			if !proj.IsDir() {
				if proj.Type()&fs.ModeSymlink == 0 {
					continue
				}
				tinfo, serr := os.Stat(filepath.Join(projects, proj.Name()))
				if serr != nil || !tinfo.IsDir() {
					continue
				}
			}
			candidate := filepath.Join(projects, proj.Name(), baseID+".jsonl")
			if _, statErr := os.Stat(candidate); statErr == nil {
				if cerr := consider(candidate); cerr != nil {
					return scan.Group{}, false, cerr
				}
			} else if !provider.IsNotExist(candidate, statErr) && readErr == nil {
				readErr = statErr
			}
		}
	}
	for _, extra := range extraRoots {
		if cerr := consider(extra); cerr != nil {
			return scan.Group{}, false, cerr
		}
	}
	if hasBest {
		return best.group, true, nil
	}
	if readErr != nil {
		return scan.Group{}, false, readErr
	}
	return scan.Group{}, false, nil
}

func (p *Provider) scanSubagentsDir(ctx context.Context, subDir string) (files []string, modTime time.Time, totalSize int64, blocked bool, blockErr string, fatalErr error) {
	unc := wsl.IsUNCPath(subDir)
	subEntries, subErr := os.ReadDir(subDir)
	if subErr != nil {
		if wsl.IsUnavailableUNCError(subDir, subErr) {
			return nil, time.Time{}, 0, false, "", subErr
		}
		if os.IsNotExist(subErr) {
			return nil, time.Time{}, 0, false, "", nil
		}
		(provider.ReadFailure{Path: subDir, Category: "read"}).Log(ctx, p.Agent())
		return nil, time.Time{}, 0, true, "subagents directory unreadable", nil
	}
	for _, child := range subEntries {
		if unc && child.Type()&(fs.ModeSymlink|fs.ModeIrregular) != 0 {
			continue
		}
		if child.IsDir() || !strings.HasPrefix(child.Name(), "agent-") || !strings.HasSuffix(child.Name(), ".jsonl") {
			continue
		}
		childPath := filepath.Join(subDir, child.Name())
		cinfo, ok, statErr := regularFileStat(childPath, child)
		if statErr != nil {
			if wsl.IsUnavailableUNCError(childPath, statErr) {
				return nil, time.Time{}, 0, false, "", statErr
			}
			(provider.ReadFailure{Path: childPath, Category: "read"}).Log(ctx, p.Agent())
			return nil, time.Time{}, 0, true, "subagent file unreadable", nil
		}
		if !ok {
			continue
		}
		files = append(files, childPath)
		totalSize += cinfo.Size()
		if cinfo.ModTime().After(modTime) {
			modTime = cinfo.ModTime()
		}
	}
	return files, modTime, totalSize, false, "", nil
}

func (p *Provider) inspectGroupCandidate(ctx context.Context, rootPath string) (claudeCandidate, bool, error) {
	info, err := os.Stat(rootPath)
	if wsl.IsUnavailableUNCError(rootPath, err) {
		return claudeCandidate{}, false, err
	}
	if os.IsNotExist(err) {
		return claudeCandidate{}, false, nil
	}
	if err != nil {
		baseID := strings.TrimSuffix(filepath.Base(rootPath), ".jsonl")
		return claudeCandidate{
			group: scan.Group{
				Key:      rootPath,
				OwnerID:  "claude:" + provider.NativeKey(baseID),
				Blocked:  true,
				BlockErr: "root transcript unreadable",
			},
		}, true, nil
	}
	if !info.Mode().IsRegular() {
		return claudeCandidate{}, false, nil
	}
	files := []string{rootPath}
	modTime := info.ModTime()
	totalSize := info.Size()

	subDir := filepath.Join(strings.TrimSuffix(rootPath, ".jsonl"), "subagents")
	subFiles, subMod, subSize, blocked, blockErr, fatalErr := p.scanSubagentsDir(ctx, subDir)
	if fatalErr != nil {
		return claudeCandidate{}, false, fatalErr
	}
	files = append(files, subFiles...)
	totalSize += subSize
	if subMod.After(modTime) {
		modTime = subMod
	}
	slices.Sort(files)
	baseID := strings.TrimSuffix(filepath.Base(rootPath), ".jsonl")
	return claudeCandidate{
		group: scan.Group{
			Key:      rootPath,
			OwnerID:  "claude:" + provider.NativeKey(baseID),
			ModTime:  modTime,
			Files:    files,
			Blocked:  blocked,
			BlockErr: blockErr,
		},
		totalSize: totalSize,
	}, true, nil
}

// ParseGroup parses one Claude session group purely in memory using the single unified reducer (C11).
// Pure trailing appends continue from warm ByteLRU reducer + projection cache (< 2 ms); non-tail edits, Force refreshes,
// or cache misses reparse from offset 0 with the exact same reducer. Any member or metadata read error returns Blocked=true (M6/M7).
// Committed LRU state is NEVER mutated in-place; when pctx.DeferCacheCommit is true, LRU installation runs in OnCommitted (M3/M5).
func (p *Provider) ParseGroup(ctx context.Context, group scan.Group, pctx *scan.ParseContext) (scan.ParseResult, error) {
	if group.Blocked {
		return scan.ParseResult{Blocked: true, ParseError: group.BlockErr}, nil
	}
	if len(group.Files) == 0 {
		return scan.ParseResult{Unchanged: true}, nil
	}
	if pctx == nil {
		pctx = &scan.ParseContext{}
	}
	sr := pctx.Reader
	if sr == nil {
		sr = scan.NewStreamReader()
		defer sr.Close()
	}

	rootFileID := logicalFileID(group.Key, group.Key)
	storedFiles, storedErr := p.store.SourcesByPrefix(ctx, rootFileID)
	storedByID := make(map[string]store.SourceFile, len(storedFiles))
	if storedErr == nil {
		for _, sf := range storedFiles {
			storedByID[sf.LogicalID] = sf
		}
	}
	priorOwnerID := ""
	if rootSF, ok := storedByID[rootFileID]; ok && rootSF.NativeID != "" {
		priorOwnerID = "claude:" + provider.NativeKey(rootSF.NativeID)
	}
	effectiveOwnerID := cmp.Or(priorOwnerID, group.OwnerID)
	ownerIndexed := p.store.OwnerIndexed(ctx, effectiveOwnerID)

	var prevCache *groupCache
	hasCache := false
	if !pctx.Force {
		prevCache, hasCache = p.lru.Get(group.Key)
		if !hasCache && storedErr == nil {
			unchanged, blocked := p.checkGroupUnchangedInStore(ctx, group, storedByID, ownerIndexed)
			if blocked {
				return scan.ParseResult{Blocked: true, ParseError: "One or more Claude transcripts could not be read"}, nil
			}
			if unchanged {
				return scan.ParseResult{OwnerID: effectiveOwnerID, Unchanged: true}, nil
			}
		}
	}

	storedMatch := storedErr == nil && len(storedByID) == len(group.Files)
	if storedMatch {
		for _, path := range group.Files {
			sf, ok := storedByID[logicalFileID(group.Key, path)]
			if !ok || sf.Path != path {
				storedMatch = false
				break
			}
		}
	}
	cachedOwnerMissing := false
	if hasCache && !pctx.Force && !prevCache.empty {
		cachedOwner := effectiveOwnerID
		if rootRed := prevCache.reducers[group.Key]; rootRed != nil && rootRed.t.NativeID != "" {
			cachedOwner = "claude:" + provider.NativeKey(rootRed.t.NativeID)
		}
		if !p.store.OwnerIndexed(ctx, cachedOwner) {
			cachedOwnerMissing = true
		}
	}

	nextReducers := make(map[string]*fileReducer, len(group.Files))
	var nextProjCache *provider.ProjectionCache
	if hasCache && !pctx.Force && prevCache.projCache != nil && storedMatch && !cachedOwnerMissing {
		nextProjCache = prevCache.projCache.Clone()
	} else {
		nextProjCache = provider.NewProjectionCache()
	}

	filesChanged := !hasCache || pctx.Force || !slices.Equal(prevCache.files, group.Files) || !storedMatch || cachedOwnerMissing
	anyMemberChanged := filesChanged || pctx.Force
	anyRewritten := pctx.Force
	allContinued := storedErr == nil && hasCache && !filesChanged && !pctx.Force
	baseRevisions := make(map[string]store.SourceBase, len(group.Files))

	sources := make([]store.SourceFile, 0, len(group.Files))
	newSourceIDs := make(map[string]bool, len(group.Files))
	transcripts := make(map[string]*transcript, len(group.Files))
	finalizedTurns := make(map[string]int, len(group.Files))
	var totalBytes int64

	for _, path := range group.Files {
		if err := ctx.Err(); err != nil {
			return scan.ParseResult{}, err
		}
		info, err := provider.VerifyReadableRegular(path)
		if err != nil {
			(provider.ReadFailure{Path: path, Category: "read"}).Log(ctx, p.Agent())
			return scan.ParseResult{Blocked: true, ParseError: "A Claude transcript could not be read"}, nil
		}
		metaStamp, metaErr := fileMetaStamp(strings.TrimSuffix(path, ".jsonl") + ".meta.json")
		if metaErr != nil {
			(provider.ReadFailure{Path: path, Category: "read"}).Log(ctx, p.Agent())
			return scan.ParseResult{Blocked: true, ParseError: "A Claude subagent metadata file could not be read"}, nil
		}

		fileID := logicalFileID(group.Key, path)
		newSourceIDs[fileID] = true
		var prevRed *fileReducer
		if hasCache && !pctx.Force {
			prevRed = prevCache.reducers[path]
		}
		if allContinued {
			existing, found := storedByID[fileID]
			if prevRed == nil || !found || existing.Revision < 1 || existing.Generation != prevRed.generation {
				allContinued = false
			} else {
				baseRevisions[fileID] = store.SourceBase{
					Generation: existing.Generation,
					Revision:   existing.Revision,
				}
			}
		}
		modNS := store.TimeToUnixNano(info.ModTime())
		idStr := scan.FileIdentity(info)

		if prevRed != nil && prevRed.state.Identity == idStr && prevRed.state.Size == info.Size() && prevRed.modifiedNS == modNS && prevRed.metaStamp == metaStamp {
			nextReducers[path] = prevRed
			snap := prevRed.Snapshot()
			transcripts[path] = snap
			finalizedTurns[snap.NativeID] = len(prevRed.t.Turns)
			sources = append(sources, reducerSourceFile(prevRed, snap))
			totalBytes += prevRed.approxBytes
			continue
		}

		anyMemberChanged = true
		priorState := scan.JSONLState{}
		priorOrd := 0
		baseGen := int64(1)
		var red *fileReducer
		if prevRed != nil {
			priorState = prevRed.state
			priorOrd = prevRed.ordinal
			baseGen = prevRed.generation
			red = prevRed.cloneForAppend()
		} else {
			if existing, found := storedByID[fileID]; found {
				baseGen = existing.Generation + 1
			}
			red = newFileReducer(path, fileID, baseGen)
		}

		nextMeta, readMetaErr := readMeta(path)
		if readMetaErr != nil {
			(provider.ReadFailure{Path: strings.TrimSuffix(path, ".jsonl") + ".meta.json", Category: "read"}).Log(ctx, p.Agent())
			return scan.ParseResult{Blocked: true, ParseError: "A Claude subagent metadata file could not be read"}, nil
		}

		rewrittenThisRead := false
		res, readErr := sr.ReadStream(ctx, path, priorState, priorOrd, func(line scan.JSONLLine) error {
			if line.Ordinal == 1 && (red.ordinal > 0 || priorState.Offset > 0) {
				rewrittenThisRead = true
				red.reset(baseGen + 1)
			}
			return red.Feed(line)
		})
		if readErr != nil {
			(provider.ReadFailure{Path: path, Category: "read"}).Log(ctx, p.Agent())
			return scan.ParseResult{Blocked: true, ParseError: "One or more Claude transcripts could not be read"}, nil
		}
		if res.Rewritten && !rewrittenThisRead && (red.ordinal > 0 || priorState.Offset > 0) {
			red.reset(baseGen + 1)
		}
		if rewrittenThisRead || res.Rewritten {
			anyRewritten = true
			allContinued = false
		}

		red.state = res.Next
		red.modifiedNS = store.TimeToUnixNano(res.ModifiedAt)
		red.metaStamp = metaStamp
		red.t.Meta = nextMeta
		nextReducers[path] = red

		snap := red.Snapshot()
		transcripts[path] = snap
		finalizedTurns[snap.NativeID] = len(red.t.Turns)
		sources = append(sources, reducerSourceFile(red, snap))
		totalBytes += red.approxBytes
	}

	if !anyMemberChanged {
		ownerID := group.OwnerID
		if rootRed := nextReducers[group.Key]; rootRed != nil && rootRed.t.NativeID != "" {
			ownerID = "claude:" + provider.NativeKey(rootRed.t.NativeID)
		}
		return scan.ParseResult{OwnerID: ownerID, Unchanged: true}, nil
	}

	if hasCycle(transcripts) {
		(provider.ReadFailure{Path: group.Key, Category: "ancestry"}).Log(ctx, p.Agent())
		return scan.ParseResult{Blocked: true, ParseError: "A Claude subagent ancestry is cyclic"}, nil
	}

	// M8-2: collect any previously stored child member source_files rows that were deleted from disk.
	var removedSources []string
	for lid := range storedByID {
		if !newSourceIDs[lid] {
			removedSources = append(removedSources, lid)
		}
	}
	slices.Sort(removedSources)

	if anyRewritten || len(removedSources) > 0 {
		nextProjCache = provider.NewProjectionCache()
	}

	session := p.assembleGroup(transcripts)
	if session == nil {
		for i := range sources {
			if red := nextReducers[sources[i].Path]; red != nil {
				sources[i].Fingerprint = claudeFingerprint(red.metaStamp, true)
			}
		}
		ownerID := cmp.Or(priorOwnerID, group.OwnerID)
		return scan.ParseResult{
			OwnerID: ownerID,
			Write: &store.SessionWrite{
				OwnerID:        ownerID,
				Sources:        sources,
				RemovedSources: removedSources,
			},
		}, nil
	}

	newOwnerID := "claude:" + provider.NativeKey(session.NativeID)
	var removedOwners []string
	if priorOwnerID != "" && priorOwnerID != newOwnerID {
		nextProjCache = provider.NewProjectionCache()
		if p.store.OwnerExists(ctx, priorOwnerID) {
			removedOwners = []string{priorOwnerID}
		}
	}

	write, pendingMedia, err := provider.ProjectSessionWithCache(session, p.store.ChannelScope(), pctx.NeedSnapshots, nextProjCache, finalizedTurns)
	if err != nil {
		return scan.ParseResult{}, err
	}
	isEmpty := len(write.Messages) == 0
	for i := range sources {
		if red := nextReducers[sources[i].Path]; red != nil {
			sources[i].Fingerprint = claudeFingerprint(red.metaStamp, isEmpty)
		}
	}
	write.Sources = sources
	write.RemovedSources = removedSources
	if allContinued && !anyRewritten && len(removedSources) == 0 && len(removedOwners) == 0 && len(baseRevisions) == len(sources) {
		write.Incremental = true
		write.BaseRevisions = baseRevisions
	}

	nextCache := &groupCache{
		files:     slices.Clone(group.Files),
		empty:     isEmpty,
		reducers:  nextReducers,
		projCache: nextProjCache,
	}
	cacheBytes := max(int64(4096), totalBytes)
	isHot := pctx.Hot
	commitCache := func() {
		if isHot {
			p.lru.Put(group.Key, nextCache, cacheBytes)
		} else {
			p.lru.PutIfRoom(group.Key, nextCache, cacheBytes)
		}
	}
	if !pctx.DeferCacheCommit {
		commitCache()
	}

	return scan.ParseResult{
		OwnerID:       write.OwnerID,
		Write:         write,
		PendingMedia:  pendingMedia,
		RemovedOwners: removedOwners,
		OnCommitted:   commitCache,
	}, nil
}

// checkGroupUnchangedInStore compares the COMPLETE member set on disk against stored source_files for this owner (M8-2),
// verifies that non-empty sessions are still indexed (G2), and verifies readability of every member and metadata file (M7).
func (p *Provider) checkGroupUnchangedInStore(ctx context.Context, group scan.Group, storedByID map[string]store.SourceFile, ownerIndexed bool) (unchanged bool, blocked bool) {
	if len(group.Files) == 0 || len(storedByID) != len(group.Files) {
		return false, false
	}
	for _, path := range group.Files {
		fileID := logicalFileID(group.Key, path)
		existing, found := storedByID[fileID]
		if !found {
			return false, false
		}
		info, err := provider.VerifyReadableRegular(path)
		if err != nil {
			(provider.ReadFailure{Path: path, Category: "read"}).Log(ctx, p.Agent())
			return false, true
		}
		metaStamp, metaErr := fileMetaStamp(strings.TrimSuffix(path, ".jsonl") + ".meta.json")
		if metaErr != nil {
			(provider.ReadFailure{Path: strings.TrimSuffix(path, ".jsonl") + ".meta.json", Category: "read"}).Log(ctx, p.Agent())
			return false, true
		}
		if existing.Path != path ||
			existing.Identity != scan.FileIdentity(info) ||
			existing.Size != info.Size() ||
			existing.ModifiedNS != store.TimeToUnixNano(info.ModTime()) ||
			existing.Fingerprint != claudeFingerprint(metaStamp, !ownerIndexed) {
			return false, false
		}
	}
	return true, false
}

func reducerSourceFile(red *fileReducer, snap *transcript) store.SourceFile {
	return store.SourceFile{
		LogicalID:      red.fileID,
		Path:           red.path,
		Format:         "jsonl",
		NativeID:       snap.NativeID,
		Generation:     red.generation,
		Identity:       red.state.Identity,
		Size:           red.state.Size,
		ModifiedNS:     red.modifiedNS,
		AcceptedOffset: red.state.Offset,
		HeadTailHash:   red.state.HeadTailHash,
		Fingerprint:    claudeFingerprint(red.metaStamp, false),
		SkippedRecords: red.skippedRecords,
		ParseError:     red.parseError,
	}
}

func (p *Provider) assembleGroup(transcripts map[string]*transcript) *provider.Session {
	anchors := make(map[string]string)
	uuidAnchors := make(map[string]string)
	var root *transcript
	var children []*transcript
	for _, item := range transcripts {
		maps.Copy(anchors, item.Anchors)
		maps.Copy(uuidAnchors, item.UUIDAnchors)
		if item.IsRoot {
			root = item
		} else {
			children = append(children, item)
		}
	}
	if root == nil {
		return nil
	}

	session := &provider.Session{
		SourceRefs: []store.SourceRef{root.Source},
		Agent:      p.Agent(),
		NativeID:   root.NativeID,
		CWD:        root.CWD,
		Title:      provider.FitText(root.Title, 200),
		CreatedAt:  root.FirstTime,
		UpdatedAt:  root.LastTime,
		Content:    root.Preview,
		Threads: []*provider.Thread{{
			SourceRefs: []store.SourceRef{root.Source},
			NativeID:   root.NativeID,
			Inputs:     root.Inputs,
			Turns:      root.Turns,
		}},
	}

	slices.SortFunc(children, func(a, b *transcript) int { return cmp.Compare(a.NativeID, b.NativeID) })
	for _, item := range children {
		meta := item.Meta
		parent := meta.ParentAgentID
		if parent == "" {
			parent = session.NativeID
		}
		reason := ""
		anchor := ""
		evidence := provider.EvidenceMetaToolUse
		if meta.ToolUseID != "" {
			anchor = anchors[meta.ToolUseID]
			if anchor == "" {
				reason = provider.OrphanParentUnscanned
			}
		} else if item.ParentUUID != "" && uuidAnchors[item.ParentUUID] != "" {
			anchor = uuidAnchors[item.ParentUUID]
		} else {
			reason = provider.OrphanLinkMissing
		}
		if parent != "" && parent != session.NativeID && !hasChild(children, parent) {
			parent = ""
		}
		session.Threads = append(session.Threads, &provider.Thread{
			SourceRefs:     []store.SourceRef{item.Source},
			NativeID:       item.NativeID,
			ParentNativeID: parent,
			Name:           cmp.Or(meta.Description, meta.AgentType),
			AnchorNativeID: anchor,
			Evidence:       evidence,
			OrphanReason:   reason,
			CreatedAt:      item.FirstTime,
			Inputs:         item.Inputs,
			Turns:          item.Turns,
		})
	}
	return session
}

func hasCycle(group map[string]*transcript) bool {
	parent := make(map[string]string, len(group))
	for _, item := range group {
		if item.IsRoot {
			continue
		}
		value := item.Meta.ParentAgentID
		if value == "" {
			value = item.RootNative
		}
		parent[item.NativeID] = value
	}
	for id := range parent {
		seen := make(map[string]bool)
		for cur := id; cur != ""; {
			if seen[cur] {
				return true
			}
			seen[cur] = true
			next, ok := parent[cur]
			if !ok {
				break
			}
			cur = next
		}
	}
	return false
}

func hasChild(list []*transcript, id string) bool {
	for _, item := range list {
		if item.NativeID == id {
			return true
		}
	}
	return false
}

func logicalFileID(rootPath, path string) string {
	id := strings.TrimSuffix(filepath.Base(rootPath), ".jsonl")
	if rootPath != path {
		id += "/" + filepath.Base(path)
	}
	return id
}

func rootSessionFile(path string) string {
	dir := filepath.Dir(path)
	if filepath.Base(dir) == "subagents" {
		return filepath.Dir(dir) + ".jsonl"
	}
	return path
}

func regularFileStat(path string, entry fs.DirEntry) (os.FileInfo, bool, error) {
	if entry.Type()&fs.ModeSymlink != 0 {
		info, err := os.Stat(path)
		if provider.IsNotExist(path, err) {
			return nil, false, nil
		}
		if err != nil {
			return nil, false, err
		}
		return info, info.Mode().IsRegular(), nil
	}
	if !entry.Type().IsRegular() {
		return nil, false, nil
	}
	info, err := entry.Info()
	if provider.IsNotExist(path, err) {
		return nil, false, nil
	}
	return info, err == nil, err
}

func fileMetaStamp(path string) (string, error) {
	info, err := os.Lstat(path)
	if provider.IsNotExist(path, err) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		info, err = os.Stat(path)
		if provider.IsNotExist(path, err) {
			return "", nil
		}
		if err != nil {
			return "", err
		}
	}
	if !info.Mode().IsRegular() {
		return "", nil
	}
	if _, err := provider.VerifyReadableRegular(path); err != nil {
		return "", err
	}
	return fmt.Sprintf("%s:%d:%d", scan.FileIdentity(info), info.Size(), store.TimeToUnixNano(info.ModTime())), nil
}

func (p *Provider) setSubagentLinks(links map[string][]string) {
	p.watchMu.Lock()
	defer p.watchMu.Unlock()
	p.subagentLinksInit = true
	p.subagentLinks = links
}

func recordSubagentLink(links map[string][]string, subagents string) {
	info, err := os.Lstat(subagents)
	if err != nil || info.Mode()&fs.ModeSymlink == 0 {
		return
	}
	target, err := filepath.EvalSymlinks(subagents)
	if err != nil {
		return
	}
	targetInfo, err := os.Stat(target)
	if err != nil || !targetInfo.IsDir() {
		return
	}
	target = filepath.Clean(target)
	if !slices.Contains(links[target], subagents) {
		links[target] = append(links[target], subagents)
		slices.Sort(links[target])
	}
}

func (p *Provider) refreshSubagentLinks() {
	links := make(map[string][]string)
	projects := filepath.Join(p.root, "projects")
	entries, err := os.ReadDir(projects)
	if err != nil {
		if provider.IsNotExist(projects, err) {
			p.setSubagentLinks(links)
		}
		return
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		dir := filepath.Join(projects, entry.Name())
		level, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, item := range level {
			if item.IsDir() {
				recordSubagentLink(links, filepath.Join(dir, item.Name(), "subagents"))
			}
		}
	}
	p.setSubagentLinks(links)
}

func (p *Provider) expandSubagentHints(hints []string) []string {
	p.watchMu.Lock()
	if len(p.subagentLinks) == 0 {
		p.watchMu.Unlock()
		return hints
	}
	links := make(map[string][]string, len(p.subagentLinks))
	for target, logicals := range p.subagentLinks {
		links[target] = slices.Clone(logicals)
	}
	p.watchMu.Unlock()

	sep := string(filepath.Separator)
	expanded := make([]string, 0, len(hints))
	for _, hint := range hints {
		expanded = append(expanded, hint)
		cleanHint := filepath.Clean(hint)
		for target, logicals := range links {
			rel, err := filepath.Rel(target, cleanHint)
			if err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+sep) {
				for _, logical := range logicals {
					expanded = append(expanded, filepath.Join(logical, rel))
				}
			}
		}
	}
	return expanded
}
