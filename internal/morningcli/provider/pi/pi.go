// Package pi parses Pi coding agent session trees and pi-subagents as read-only data using a single unified reducer (C11).
package pi

import (
	"bytes"
	"cmp"
	"context"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/vibeidle/morning/internal/morningcli/provider"
	"github.com/vibeidle/morning/internal/morningcli/scan"
	"github.com/vibeidle/morning/internal/morningcli/store"
	"github.com/vibeidle/morning/internal/morningcli/wsl"
)

const defaultWarmCacheBytes = 24 << 20 // 24 MiB ByteLRU warm reducer cache (C6)

type groupCache struct {
	files     []string
	reducers  map[string]*fileReducer
	projCache *provider.ProjectionCache
}

type piCandidate struct {
	group     scan.Group
	totalSize int64
}

func betterPiCandidate(a, b piCandidate) bool {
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

// Provider reads PI_CODING_AGENT_SESSION_DIR, PI_CODING_AGENT_DIR/sessions, or ~/.pi/agent/sessions.
type Provider struct {
	root          string
	store         *store.Store
	lru           *scan.ByteLRU[string, *groupCache]
	coldCacheSeen atomic.Int64
	linkMu        sync.Mutex
	childToRoot   map[string]string
	ownerToRoots  map[string][]string
}

var (
	_ scan.Provider       = (*Provider)(nil)
	_ provider.BodyReader = (*Provider)(nil)
)

// DefaultRoot resolves PI_CODING_AGENT_SESSION_DIR, PI_CODING_AGENT_DIR/sessions, or ~/.pi/agent/sessions without creating directories.
func DefaultRoot() string {
	if explicit := provider.EnvRoot([]string{"PI_CODING_AGENT_SESSION_DIR"}, nil); explicit != "" {
		return explicit
	}
	if base := provider.EnvRoot([]string{"PI_CODING_AGENT_DIR"}, nil); base != "" {
		return filepath.Join(base, "sessions")
	}
	return provider.JoinHome(".pi", "agent", "sessions")
}

// New creates a provider when the default directory exists.
func New(st *store.Store) (*Provider, bool) {
	if root := DefaultRoot(); root != "" && provider.Exists(root) {
		return NewAt(root, st), true
	}
	return nil, false
}

// NewAt creates a Pi provider rooted at root.
func NewAt(root string, st *store.Store) *Provider {
	return &Provider{
		root: root, store: st,
		lru:          scan.NewByteLRU[string, *groupCache](defaultWarmCacheBytes),
		childToRoot:  make(map[string]string),
		ownerToRoots: make(map[string][]string),
	}
}

func (p *Provider) Agent() string         { return "pi" }
func (p *Provider) Root() string          { return p.root }
func (p *Provider) WatchPaths() []string  { return []string{p.root} }
func (p *Provider) EvictGroup(key string) { p.lru.Delete(key) }

func (p *Provider) blocked(ctx context.Context, ownerID, path, category, msg string) scan.ParseResult {
	(provider.ReadFailure{Path: path, Category: category}).Log(ctx, p.Agent())
	return scan.ParseResult{OwnerID: ownerID, Blocked: true, ParseError: msg}
}

// Discover performs Stage 1 stdlib discovery (C1), isolating unreadable sibling dirs (M6)
// and grouping any pi-subagents child files with their parent session.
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

	type groupBuild struct {
		rootPath, blockErr string
		hasRoot, blocked   bool
		files              []string
		modTime            time.Time
		totalSize          int64
	}
	type subFile struct {
		path, parent string
		modTime      time.Time
		size         int64
	}
	byRoot := make(map[string]*groupBuild)
	getGroup := func(rp string) *groupBuild {
		if byRoot[rp] == nil {
			byRoot[rp] = &groupBuild{rootPath: rp}
		}
		return byRoot[rp]
	}
	addFile := func(g *groupBuild, path string, mt time.Time, size int64) {
		g.files = append(g.files, path)
		g.totalSize += size
		if mt.After(g.modTime) {
			g.modTime = mt
		}
	}

	p.linkMu.Lock()
	prevChildToRoot := maps.Clone(p.childToRoot)
	p.linkMu.Unlock()

	storedByPath := make(map[string]store.SourceFile)
	storedRootByLogical := make(map[string]string)
	if p.store != nil {
		_ = p.store.WalkSources(ctx, func(sf store.SourceFile) error {
			if sf.Format == "dir" || sf.Path == "" {
				return nil
			}
			storedByPath[sf.Path] = sf
			if !strings.Contains(sf.LogicalID, "/") {
				storedRootByLogical[sf.LogicalID] = sf.Path
			}
			return nil
		})
	}
	storedParentOf := func(path string) string {
		sf, ok := storedByPath[path]
		if !ok {
			return ""
		}
		if prefix, _, hasSlash := strings.Cut(sf.LogicalID, "/"); hasSlash {
			return storedRootByLogical[prefix]
		}
		return ""
	}

	var subs []subFile
	byBase, byID := make(map[string]string), make(map[string]string)

	err := filepath.WalkDir(p.root, func(path string, d fs.DirEntry, walkErr error) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if walkErr != nil {
			if wsl.IsUnavailableUNCError(path, walkErr) {
				return walkErr
			}
			if os.IsNotExist(walkErr) {
				return nil
			}
			(provider.ReadFailure{Path: path, Category: "read"}).Log(ctx, p.Agent())
			if parent := nestedParentRoot(path); parent != "" {
				if _, serr := os.Stat(parent); serr == nil {
					g := getGroup(parent)
					g.blocked, g.blockErr = true, "subagents directory unreadable"
					return nil
				}
			}
			res.UnreadableDirs = append(res.UnreadableDirs, path)
			return nil
		}
		if unc && d.Type()&(fs.ModeSymlink|fs.ModeIrregular) != 0 {
			return nil
		}
		if d.IsDir() || !strings.HasSuffix(d.Name(), ".jsonl") {
			return nil
		}
		var info os.FileInfo
		var ierr error
		if d.Type()&fs.ModeSymlink != 0 {
			info, ierr = os.Stat(path)
		} else {
			info, ierr = d.Info()
		}
		if wsl.IsUnavailableUNCError(path, ierr) {
			return ierr
		}
		if (ierr != nil && !os.IsNotExist(ierr)) || (ierr == nil && (info == nil || !info.Mode().IsRegular())) {
			parent := cmp.Or(nestedParentRoot(filepath.Dir(path)), prevChildToRoot[path], storedParentOf(path))
			if parent != "" {
				g := getGroup(parent)
				g.blocked, g.blockErr = true, "A Pi session could not be read"
				(provider.ReadFailure{Path: path, Category: "read"}).Log(ctx, p.Agent())
				return nil
			}
			if _, wasIndexed := storedByPath[path]; wasIndexed || (ierr != nil && d.Type()&fs.ModeSymlink == 0) {
				g := getGroup(path)
				g.blocked, g.blockErr = true, "A Pi session could not be read"
				(provider.ReadFailure{Path: path, Category: "read"}).Log(ctx, p.Agent())
			}
			return nil
		}
		if info == nil || !info.Mode().IsRegular() {
			return nil
		}
		rel, _ := filepath.Rel(p.root, path)
		if hasSubagentSegment(rel) {
			subs = append(subs, subFile{path: path, parent: nestedParentRoot(filepath.Dir(path)), modTime: info.ModTime(), size: info.Size()})
			return nil
		}
		g := getGroup(path)
		g.hasRoot = true
		addFile(g, path, info.ModTime(), info.Size())
		byBase[filepath.Base(path)], byID[sessionID("", path)] = path, path
		return nil
	})
	if err != nil {
		return res, err
	}

	childMap := make(map[string]string, len(subs))
	var unlinked []subFile
	for _, sf := range subs {
		parent := ""
		if sf.parent != "" && byRoot[sf.parent] != nil && byRoot[sf.parent].hasRoot {
			parent = sf.parent
		} else {
			var hdr sessionHeader
			_ = provider.ReadFirstJSONLine(ctx, sf.path, &hdr)
			if byRoot[hdr.ParentSession] != nil {
				parent = hdr.ParentSession
			} else if hdr.ParentSession != "" {
				parent = cmp.Or(byBase[filepath.Base(hdr.ParentSession)], byID[sessionID("", hdr.ParentSession)])
			}
			parent = cmp.Or(parent, byID[hdr.ParentSessionID])
		}
		if parent != "" {
			addFile(byRoot[parent], sf.path, sf.modTime, sf.size)
			childMap[sf.path] = parent
		} else {
			unlinked = append(unlinked, sf)
		}
	}
	if len(unlinked) > 0 {
		var roots []string
		for rp, g := range byRoot {
			if g.hasRoot {
				roots = append(roots, rp)
			}
		}
		slices.Sort(roots)
		for _, sf := range unlinked {
			if parent := findReferencingRoot(roots, sf.path); parent != "" {
				addFile(byRoot[parent], sf.path, sf.modTime, sf.size)
				childMap[sf.path] = parent
			} else {
				res.OrphanReasons[sessionID("", sf.path)] = provider.OrphanParentMissing
			}
		}
	}

	bestByOwner := make(map[string]piCandidate, len(byRoot))
	ownerRoots := make(map[string][]string, len(byRoot))
	for _, g := range byRoot {
		if !g.hasRoot && !g.blocked {
			continue
		}
		slices.Sort(g.files)
		ownerID := "pi:" + provider.NativeKey(sessionID("", g.rootPath))
		if sf, ok := storedByPath[g.rootPath]; ok && sf.NativeID != "" {
			ownerID = "pi:" + provider.NativeKey(sf.NativeID)
		}
		ownerRoots[ownerID] = append(ownerRoots[ownerID], g.rootPath)
		cand := piCandidate{
			group: scan.Group{
				Key: g.rootPath, OwnerID: ownerID,
				ModTime: g.modTime, Files: g.files, Blocked: g.blocked, BlockErr: g.blockErr,
			},
			totalSize: g.totalSize,
		}
		if prev, exists := bestByOwner[ownerID]; !exists || betterPiCandidate(cand, prev) {
			bestByOwner[ownerID] = cand
		}
	}
	for oid := range ownerRoots {
		slices.Sort(ownerRoots[oid])
	}
	p.linkMu.Lock()
	p.childToRoot = childMap
	p.ownerToRoots = ownerRoots
	p.linkMu.Unlock()

	for _, ownerID := range slices.Sorted(maps.Keys(bestByOwner)) {
		res.Groups = append(res.Groups, bestByOwner[ownerID].group)
	}
	return res, nil
}

// DiscoverPlaceholder builds a lightweight Stage 1 'indexing' placeholder from the first JSON header line.
func (p *Provider) DiscoverPlaceholder(ctx context.Context, group scan.Group) *store.SessionPlaceholder {
	var hdr sessionHeader
	if group.Blocked || group.Key == "" || provider.ReadFirstJSONLine(ctx, group.Key, &hdr) != nil || !hdr.supported() {
		return nil
	}
	nativeID := sessionID(hdr.ID, group.Key)
	return &store.SessionPlaceholder{
		ID: "pi:" + provider.NativeKey(nativeID), NativeID: nativeID,
		CWD: provider.DisplayText(hdr.CWD), LastMessageTime: group.ModTime.UTC(),
		Payload: provider.BuildPlaceholderPayload(p.Agent(), nativeID, hdr.CWD, "", provider.ParseTime(hdr.Timestamp), group.ModTime.UTC()),
	}
}

// ResolveFiles maps hot-polled dirty file paths to affected Pi session groups.
func (p *Provider) ResolveFiles(ctx context.Context, paths []string) ([]scan.Group, error) {
	cleanRoot, resolvedRoot, sep := filepath.Clean(p.root), "", string(filepath.Separator)
	if r, err := filepath.EvalSymlinks(cleanRoot); err == nil && filepath.Clean(r) != cleanRoot {
		resolvedRoot = filepath.Clean(r)
	}
	p.linkMu.Lock()
	childMap := maps.Clone(p.childToRoot)
	ownerRoots := make(map[string][]string, len(p.ownerToRoots))
	for k, v := range p.ownerToRoots {
		ownerRoots[k] = slices.Clone(v)
	}
	p.linkMu.Unlock()

	roots := make(map[string]bool)
	for _, hint := range paths {
		target := filepath.Clean(hint)
		if !strings.HasSuffix(target, ".jsonl") {
			continue
		}
		if resolvedRoot != "" {
			if rel, err := filepath.Rel(resolvedRoot, target); err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+sep) {
				target = filepath.Join(cleanRoot, rel)
			}
		}
		rel, err := filepath.Rel(cleanRoot, target)
		if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+sep) {
			continue
		}
		if parent := cmp.Or(childMap[target], nestedParentRoot(filepath.Dir(target))); parent != "" {
			if _, serr := os.Stat(parent); serr == nil {
				roots[parent] = true
				continue
			}
		}
		if hasSubagentSegment(rel) {
			disc, derr := p.Discover(ctx)
			return disc.Groups, derr
		}
		roots[target] = true
	}

	byOwner := make(map[string]map[string]bool)
	addCandidate := func(ownerID, rp string) {
		if byOwner[ownerID] == nil {
			byOwner[ownerID] = make(map[string]bool)
		}
		byOwner[ownerID][rp] = true
	}
	for _, rp := range slices.Sorted(maps.Keys(roots)) {
		ownerID := p.ownerIDForRoot(ctx, rp)
		addCandidate(ownerID, rp)
		for _, sibling := range ownerRoots[ownerID] {
			addCandidate(ownerID, sibling)
		}
		if p.store != nil {
			if sf, found, err := p.store.Source(ctx, logicalFileID(rp, rp)); err == nil && found && sf.Path != "" {
				addCandidate(ownerID, sf.Path)
			}
		}
	}

	var groups []scan.Group
	for _, ownerID := range slices.Sorted(maps.Keys(byOwner)) {
		var best piCandidate
		hasBest := false
		var alive []string
		for _, rp := range slices.Sorted(maps.Keys(byOwner[ownerID])) {
			cand, ok := p.inspectGroupCandidate(ctx, rp)
			if !ok {
				continue
			}
			alive = append(alive, rp)
			if !hasBest || betterPiCandidate(cand, best) {
				best, hasBest = cand, true
			}
		}
		p.linkMu.Lock()
		if len(alive) > 0 {
			p.ownerToRoots[ownerID] = alive
		} else {
			delete(p.ownerToRoots, ownerID)
		}
		if hasBest {
			for ch, r := range p.childToRoot {
				if r == best.group.Key && !slices.Contains(best.group.Files, ch) {
					delete(p.childToRoot, ch)
				}
			}
			for _, f := range best.group.Files {
				if f != best.group.Key {
					p.childToRoot[f] = best.group.Key
				}
			}
		}
		p.linkMu.Unlock()
		if hasBest {
			groups = append(groups, best.group)
		}
	}
	return groups, nil
}

// ResolveOwner maps a single ownerID ("pi:<sessionID>") directly to its Group for single-session Refresh.
func (p *Provider) ResolveOwner(ctx context.Context, ownerID string) (scan.Group, bool, error) {
	nativeKey := strings.TrimPrefix(ownerID, "pi:")
	candSet := make(map[string]bool)
	p.linkMu.Lock()
	for _, rp := range p.ownerToRoots[ownerID] {
		candSet[rp] = true
	}
	p.linkMu.Unlock()
	_ = p.store.WalkSources(ctx, func(sf store.SourceFile) error {
		if sf.Format != "dir" && !strings.Contains(sf.LogicalID, "/") && provider.NativeKey(sf.NativeID) == nativeKey && sf.Path != "" {
			candSet[sf.Path] = true
		}
		return nil
	})
	var best piCandidate
	hasBest := false
	for _, rp := range slices.Sorted(maps.Keys(candSet)) {
		if cand, ok := p.inspectGroupCandidate(ctx, rp); ok {
			if !hasBest || betterPiCandidate(cand, best) {
				best, hasBest = cand, true
			}
		}
	}
	if hasBest {
		return best.group, true, nil
	}
	disc, err := p.Discover(ctx)
	if err != nil {
		return scan.Group{}, false, err
	}
	for _, g := range disc.Groups {
		if g.OwnerID == ownerID {
			return g, true, nil
		}
	}
	for _, g := range disc.Groups {
		if g.Blocked || g.Key == "" {
			continue
		}
		var hdr sessionHeader
		if provider.ReadFirstJSONLine(ctx, g.Key, &hdr) == nil && hdr.supported() &&
			provider.NativeKey(sessionID(hdr.ID, g.Key)) == nativeKey {
			return g, true, nil
		}
	}
	if len(disc.UnreadableDirs) > 0 {
		return scan.Group{}, false, fmt.Errorf("pi: one or more session directories could not be read")
	}
	return scan.Group{}, false, nil
}

func (p *Provider) ownerIDForRoot(ctx context.Context, rootPath string) string {
	ownerID := "pi:" + provider.NativeKey(sessionID("", rootPath))
	if p.store != nil {
		if sf, found, err := p.store.Source(ctx, logicalFileID(rootPath, rootPath)); err == nil && found && sf.NativeID != "" {
			ownerID = "pi:" + provider.NativeKey(sf.NativeID)
		}
	}
	return ownerID
}

func (p *Provider) inspectGroupCandidate(ctx context.Context, rootPath string) (piCandidate, bool) {
	ownerID := p.ownerIDForRoot(ctx, rootPath)
	info, err := os.Stat(rootPath)
	if provider.IsNotExist(rootPath, err) {
		return piCandidate{}, false
	}
	if err != nil || !info.Mode().IsRegular() {
		return piCandidate{
			group: scan.Group{Key: rootPath, OwnerID: ownerID, Blocked: true, BlockErr: "root transcript unreadable"},
		}, true
	}
	files, modTime, totalSize, blocked, blockErr := []string{rootPath}, info.ModTime(), info.Size(), false, ""
	addChild := func(cp string) {
		if slices.Contains(files, cp) {
			return
		}
		cinfo, cerr := os.Stat(cp)
		if provider.IsNotExist(cp, cerr) {
			return
		}
		if cerr != nil || !cinfo.Mode().IsRegular() {
			blocked, blockErr = true, "subagent file unreadable"
			return
		}
		files = append(files, cp)
		totalSize += cinfo.Size()
		if cinfo.ModTime().After(modTime) {
			modTime = cinfo.ModTime()
		}
	}
	baseDir := strings.TrimSuffix(rootPath, ".jsonl")
	for _, dirName := range []string{"subagents", "pi-subagents"} {
		subDir := filepath.Join(baseDir, dirName)
		if entries, serr := os.ReadDir(subDir); serr == nil {
			for _, e := range entries {
				if !e.IsDir() && strings.HasSuffix(e.Name(), ".jsonl") {
					addChild(filepath.Join(subDir, e.Name()))
				}
			}
		} else if !provider.IsNotExist(subDir, serr) {
			blocked, blockErr = true, "subagents directory unreadable"
		}
	}
	p.linkMu.Lock()
	for ch, r := range p.childToRoot {
		if r == rootPath {
			addChild(ch)
		}
	}
	p.linkMu.Unlock()
	slices.Sort(files)
	return piCandidate{
		group: scan.Group{
			Key: rootPath, OwnerID: ownerID,
			ModTime: modTime, Files: files, Blocked: blocked, BlockErr: blockErr,
		},
		totalSize: totalSize,
	}, true
}

// ParseGroup parses one Pi session group purely in memory using the single unified reducer (C11).
func (p *Provider) ParseGroup(ctx context.Context, group scan.Group, pctx *scan.ParseContext) (scan.ParseResult, error) {
	rootLogicalID := logicalFileID(group.Key, group.Key)
	storedFiles, storedErr := p.store.SourcesByPrefix(ctx, rootLogicalID)
	storedByID := make(map[string]store.SourceFile, len(storedFiles))
	for _, sf := range storedFiles {
		storedByID[sf.LogicalID] = sf
	}
	priorOwnerID := ""
	if rootSF, ok := storedByID[rootLogicalID]; ok && rootSF.NativeID != "" {
		priorOwnerID = "pi:" + provider.NativeKey(rootSF.NativeID)
	}
	realOwnerID := cmp.Or(priorOwnerID, group.OwnerID)
	if group.Blocked {
		return scan.ParseResult{OwnerID: realOwnerID, Blocked: true, ParseError: group.BlockErr}, nil
	}
	if len(group.Files) == 0 {
		return scan.ParseResult{OwnerID: realOwnerID, Unchanged: true}, nil
	}
	if pctx == nil {
		pctx = &scan.ParseContext{}
	}
	sr := pctx.Reader
	if sr == nil {
		sr = scan.NewStreamReader()
		defer sr.Close()
	}

	var activeRefIDs []string
	ownerIndexed := false
	if p.store != nil {
		if refs, indexed, err := p.store.SessionSourceFileIDs(ctx, realOwnerID); err == nil {
			activeRefIDs, ownerIndexed = refs, indexed
		}
	}
	ownerRefMatches := !ownerIndexed || slices.Contains(activeRefIDs, rootLogicalID)

	var prevCache *groupCache
	hasCache := false
	if !pctx.Force {
		if prevCache, hasCache = p.lru.Get(group.Key); !hasCache && storedErr == nil {
			if ownerRefMatches {
				if unchanged, blocked := p.checkUnchanged(ctx, group, storedByID, realOwnerID); blocked {
					return scan.ParseResult{OwnerID: realOwnerID, Blocked: true, ParseError: "A Pi session could not be read"}, nil
				} else if unchanged {
					return scan.ParseResult{OwnerID: realOwnerID, Unchanged: true}, nil
				}
			}
		}
	}

	storedMatch := storedErr == nil && len(storedByID) == len(group.Files) && ownerRefMatches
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
	if hasCache && !pctx.Force {
		if rootRed := prevCache.reducers[group.Key]; rootRed != nil && (len(rootRed.turns) > 0 || len(rootRed.inputs) > 0) {
			cachedOwner := "pi:" + provider.NativeKey(rootRed.nativeID())
			if !p.store.OwnerIndexed(ctx, cachedOwner) {
				cachedOwnerMissing = true
			}
		}
	}

	wantCache := pctx.Hot || hasCache || (p.lru.UsedBytes()+p.coldCacheSeen.Load()) < defaultWarmCacheBytes
	var nextProjCache *provider.ProjectionCache
	if wantCache {
		if hasCache && !pctx.Force && prevCache.projCache != nil && storedMatch && !cachedOwnerMissing {
			nextProjCache = prevCache.projCache.Clone()
		} else {
			nextProjCache = provider.NewProjectionCache()
		}
	}

	filesChanged := !hasCache || pctx.Force || !slices.Equal(prevCache.files, group.Files) || !storedMatch || cachedOwnerMissing
	anyChanged, anyRewritten, anySwitched := filesChanged || pctx.Force, pctx.Force, false
	allContinued := storedErr == nil && hasCache && !filesChanged && !pctx.Force
	nextReducers := make(map[string]*fileReducer, len(group.Files))
	baseRevs := make(map[string]store.SourceBase, len(group.Files))
	sources := make([]store.SourceFile, 0, len(group.Files))
	newIDs, snaps, finalizedTurns := make(map[string]bool, len(group.Files)), make(map[string]*fileReducer, len(group.Files)), make(map[string]int, len(group.Files))
	var totalBytes int64

	for _, path := range group.Files {
		if err := ctx.Err(); err != nil {
			return scan.ParseResult{}, err
		}
		info, err := provider.VerifyReadableRegular(path)
		if err != nil {
			return p.blocked(ctx, realOwnerID, path, "read", "A Pi session could not be read"), nil
		}
		fileID := logicalFileID(group.Key, path)
		newIDs[fileID] = true
		var prevRed *fileReducer
		if hasCache && !pctx.Force {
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
			snap := prevRed.snapshot()
			snaps[path], finalizedTurns[snap.nativeID()] = snap, len(prevRed.turns)
			sources = append(sources, prevRed.sourceFile(snap.nativeID()))
			totalBytes += prevRed.approxBytes
			continue
		}

		anyChanged = true
		red, rewritten, switched, blockRes := p.parseMemberFile(ctx, sr, realOwnerID, path, fileID, path == group.Key, prevRed, storedByID[fileID])
		if blockRes != nil {
			return *blockRes, nil
		}
		if rewritten {
			anyRewritten, allContinued = true, false
		}
		anySwitched = anySwitched || switched
		nextReducers[path] = red
		snap := red.snapshot()
		snaps[path], finalizedTurns[snap.nativeID()] = snap, min(len(red.turns), red.earliestMutatedTurn)
		sources = append(sources, red.sourceFile(snap.nativeID()))
		totalBytes += red.approxBytes
	}
	if !anyChanged {
		ownerID := realOwnerID
		if rootRed := nextReducers[group.Key]; rootRed != nil {
			ownerID = "pi:" + provider.NativeKey(rootRed.nativeID())
		}
		return scan.ParseResult{OwnerID: ownerID, Unchanged: true}, nil
	}

	var removedSources []string
	for lid, sf := range storedByID {
		if newIDs[lid] {
			continue
		}
		if sf.Path != "" {
			if _, lerr := os.Lstat(sf.Path); !provider.IsNotExist(sf.Path, lerr) {
				if lerr != nil {
					return p.blocked(ctx, realOwnerID, sf.Path, "read", "A Pi session could not be read"), nil
				}
				if _, verr := provider.VerifyReadableRegular(sf.Path); verr != nil {
					return p.blocked(ctx, realOwnerID, sf.Path, "read", "A Pi session could not be read"), nil
				}
			}
		}
		removedSources = append(removedSources, lid)
	}
	slices.Sort(removedSources)
	if wantCache && (anyRewritten || len(removedSources) > 0 || (filesChanged && snaps[group.Key] != nil && len(snaps[group.Key].toolRollups) > 0)) {
		nextProjCache = provider.NewProjectionCache()
	}

	session := p.assembleGroup(group.Key, snaps, anySwitched)
	if session == nil {
		return scan.ParseResult{OwnerID: realOwnerID, Write: &store.SessionWrite{OwnerID: realOwnerID, Sources: sources, RemovedSources: removedSources}}, nil
	}
	newOwnerID := "pi:" + provider.NativeKey(session.NativeID)
	var removedOwners []string
	if priorOwnerID != "" && priorOwnerID != newOwnerID {
		if wantCache {
			nextProjCache = provider.NewProjectionCache()
		}
		if p.store.OwnerExists(ctx, priorOwnerID) {
			removedOwners = []string{priorOwnerID}
		}
	}
	write, pendingMedia, err := provider.ProjectSessionWithCache(session, p.store.ChannelScope(), pctx.NeedSnapshots, nextProjCache, finalizedTurns)
	if err != nil {
		return scan.ParseResult{}, err
	}
	write.Sources, write.RemovedSources = sources, removedSources
	if allContinued && !anyRewritten && !anySwitched && len(removedSources) == 0 && len(removedOwners) == 0 && len(baseRevs) == len(sources) {
		write.Incremental, write.BaseRevisions = true, baseRevs
	}

	var commitCache func()
	cacheBytes := max(int64(4096), totalBytes)
	if pctx.Hot || (wantCache && p.lru.UsedBytes()+p.coldCacheSeen.Load()+cacheBytes <= defaultWarmCacheBytes) {
		nextCache := &groupCache{files: slices.Clone(group.Files), reducers: nextReducers, projCache: nextProjCache}
		isHot := pctx.Hot
		if !isHot {
			p.coldCacheSeen.Add(cacheBytes)
		}
		commitCache = func() {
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
	}
	return scan.ParseResult{OwnerID: write.OwnerID, Write: write, PendingMedia: pendingMedia, RemovedOwners: removedOwners, OnCommitted: commitCache}, nil
}

func (p *Provider) parseMemberFile(ctx context.Context, sr *scan.StreamReader, ownerID, path, fileID string, isRoot bool, prevRed *fileReducer, stored store.SourceFile) (*fileReducer, bool, bool, *scan.ParseResult) {
	priorLeaf, priorState, priorOrd, baseGen := stored.Fingerprint, scan.JSONLState{}, 0, int64(1)
	var red *fileReducer
	if prevRed != nil {
		priorLeaf, priorState, priorOrd, baseGen = prevRed.leaf, prevRed.state, prevRed.ordinal, prevRed.generation
		red = prevRed.cloneForAppend()
	} else {
		if stored.Generation > 0 {
			baseGen = stored.Generation + 1
		}
		red = newFileReducer(path, fileID, baseGen, isRoot)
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
		b := p.blocked(ctx, ownerID, path, "read", "A Pi session could not be read")
		return nil, false, false, &b
	}
	if res.Rewritten && !rewritten && (red.ordinal > 0 || priorState.Offset > 0) {
		red.reset(baseGen + 1)
	}
	rewritten = rewritten || res.Rewritten
	if red.ordinal > 0 && !red.header.supported() {
		b := p.blocked(ctx, ownerID, path, "unsupported", "Pi history requires a version 2 or 3 session header")
		return nil, false, false, &b
	}

	switched := false
	if red.branched {
		chain, complete := ancestry(red.nodes, red.leaf)
		if !complete {
			b := p.blocked(ctx, ownerID, path, "ancestry", "A Pi session has an incomplete ancestry chain")
			return nil, false, false, &b
		}
		switched = priorLeaf != "" && priorLeaf != red.leaf && !slices.Contains(chain, priorLeaf)
		nextGen := red.generation
		if !rewritten && prevRed != nil {
			nextGen = baseGen + 1
		}
		rebuilt, rbRes, rbErr := replayActiveChain(ctx, sr, path, fileID, nextGen, isRoot, chain)
		if rbErr != nil {
			b := p.blocked(ctx, ownerID, path, "read", "A Pi session could not be read")
			return nil, false, false, &b
		}
		if !rebuilt.header.supported() {
			b := p.blocked(ctx, ownerID, path, "unsupported", "Pi history requires a version 2 or 3 session header")
			return nil, false, false, &b
		}
		red, res, rewritten = rebuilt, rbRes, true
	} else if priorLeaf != "" && priorLeaf != red.leaf && rewritten && !red.hasNode(priorLeaf) {
		switched = true
	}
	red.state, red.modifiedNS = res.Next, store.TimeToUnixNano(res.ModifiedAt)
	return red, rewritten, switched, nil
}

func (p *Provider) checkUnchanged(ctx context.Context, group scan.Group, storedByID map[string]store.SourceFile, ownerID string) (bool, bool) {
	if len(group.Files) == 0 || len(storedByID) != len(group.Files) {
		return false, false
	}
	rootID := logicalFileID(group.Key, group.Key)
	if rootSF, ok := storedByID[rootID]; ok && rootSF.Fingerprint != "" && !p.store.OwnerIndexed(ctx, ownerID) {
		return false, false
	}
	for _, path := range group.Files {
		ex, ok := storedByID[logicalFileID(group.Key, path)]
		if !ok {
			return false, false
		}
		info, err := provider.VerifyReadableRegular(path)
		if err != nil {
			(provider.ReadFailure{Path: path, Category: "read"}).Log(ctx, p.Agent())
			return false, true
		}
		if ex.Path != path || ex.Identity != scan.FileIdentity(info) || ex.Size != info.Size() || ex.ModifiedNS != store.TimeToUnixNano(info.ModTime()) {
			return false, false
		}
	}
	return true, false
}

func (p *Provider) assembleGroup(rootPath string, snaps map[string]*fileReducer, switched bool) *provider.Session {
	root := snaps[rootPath]
	if root == nil || !root.hasHeader || !root.header.supported() {
		return nil
	}
	rootID := root.nativeID()
	var children []*fileReducer
	for path, s := range snaps {
		if path != rootPath && s.hasHeader && s.header.supported() {
			children = append(children, s)
		}
	}
	slices.SortFunc(children, func(a, b *fileReducer) int { return cmp.Compare(a.nativeID(), b.nativeID()) })

	childFiles, childIDs, anchoredCalls := make(map[string]bool), make(map[string]bool), make(map[string]bool)
	for _, ch := range children {
		childFiles[filepath.Clean(ch.path)], childFiles[filepath.Base(ch.path)], childIDs[ch.nativeID()] = true, true, true
	}

	var subThreads []*provider.Thread
	for _, ch := range children {
		cid, cp, cb := ch.nativeID(), filepath.Clean(ch.path), filepath.Base(ch.path)
		anchor, evidence, name, reason := "", provider.EvidenceSpawnResult, cmp.Or(ch.header.Agent, ch.title, cid), ""
		for _, link := range root.spawnLinks {
			if (link.SessionFile != "" && (filepath.Clean(link.SessionFile) == cp || filepath.Base(link.SessionFile) == cb)) ||
				(link.SessionID != "" && link.SessionID == cid) {
				anchor, name = link.TurnNativeID, cmp.Or(link.Agent, name)
				if link.CallID != "" {
					anchoredCalls[link.CallID] = true
				}
				break
			}
		}
		if anchor == "" {
			if callID := cmp.Or(ch.header.ParentToolCallID, ch.header.ToolCallID); callID != "" {
				evidence = provider.EvidenceMetaToolUse
				if turnID := root.turnIDForCall(callID); turnID != "" {
					anchor, anchoredCalls[callID] = turnID, true
				} else {
					reason = provider.OrphanParentUnscanned
				}
			} else {
				reason = provider.OrphanLinkMissing
			}
		}
		subThreads = append(subThreads, &provider.Thread{
			SourceRefs: []store.SourceRef{ch.sessionRef(cid)}, NativeID: cid, ParentNativeID: rootID,
			Name: name, AnchorNativeID: anchor, Evidence: evidence, OrphanReason: reason,
			CreatedAt: provider.ParseTime(ch.header.Timestamp), Inputs: ch.inputs, Turns: ch.turns,
		})
	}

	rootTurns := slices.Clone(root.turns)
	if len(root.toolRollups) > 0 {
		idxByID := make(map[string]int, len(rootTurns))
		for i := range rootTurns {
			idxByID[rootTurns[i].NativeID] = i
		}
		for _, ru := range root.toolRollups {
			dedicated := (ru.SessionFile != "" && (childFiles[filepath.Clean(ru.SessionFile)] || childFiles[filepath.Base(ru.SessionFile)])) ||
				(ru.SessionID != "" && childIDs[ru.SessionID]) ||
				(ru.SessionFile == "" && ru.SessionID == "" && anchoredCalls[ru.CallID])
			if dedicated {
				continue
			}
			if idx, ok := idxByID[ru.TurnNativeID]; ok {
				if rootTurns[idx].Usage != nil {
					cp := *rootTurns[idx].Usage
					rootTurns[idx].Usage = &cp
				}
				rootTurns[idx].Usage = addUsage(rootTurns[idx].Usage, &ru.Usage)
			}
		}
	}

	rootRef := root.sessionRef(rootID)
	session := &provider.Session{
		SourceRefs: []store.SourceRef{rootRef}, Agent: p.Agent(), NativeID: rootID,
		CWD: root.header.CWD, Title: provider.FitText(root.title, 200), Content: root.preview,
		CreatedAt: provider.ParseTime(root.header.Timestamp), UpdatedAt: root.updatedAt,
		ParentSession: root.header.ParentSession, IsFork: root.header.ParentSession != "", OldArchive: switched,
		Threads: []*provider.Thread{{
			SourceRefs: []store.SourceRef{rootRef}, NativeID: rootID,
			CreatedAt: provider.ParseTime(root.header.Timestamp), Inputs: root.inputs, Turns: rootTurns,
		}},
	}
	session.Threads = append(session.Threads, subThreads...)
	return session
}

func logicalFileID(rootPath, path string) string {
	if rootPath == path {
		return filepath.Base(rootPath)
	}
	return filepath.Base(rootPath) + "/" + filepath.Base(path)
}

func isSubagentDir(name string) bool { return name == "subagents" || name == "pi-subagents" }

func hasSubagentSegment(rel string) bool {
	for seg := range strings.SplitSeq(filepath.ToSlash(rel), "/") {
		if isSubagentDir(seg) {
			return true
		}
	}
	return false
}

func nestedParentRoot(dir string) string {
	if isSubagentDir(filepath.Base(dir)) {
		return filepath.Dir(dir) + ".jsonl"
	}
	return ""
}

func findReferencingRoot(roots []string, childPath string) string {
	base, id := []byte(filepath.Base(childPath)), []byte(sessionID("", childPath))
	for _, rp := range roots {
		f, err := scan.OpenRegularFile(rp)
		if err != nil {
			continue
		}
		data, err := io.ReadAll(io.LimitReader(f, 32<<20))
		_ = f.Close()
		if err == nil && (bytes.Contains(data, base) || (len(id) > 0 && bytes.Contains(data, id))) {
			return rp
		}
	}
	return ""
}
