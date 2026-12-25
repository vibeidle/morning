package agy

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	json "encoding/json/v2"
	"fmt"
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

const defaultWarmCacheBytes = 24 << 20

type convCandidate struct {
	convID   string
	rootDir  string
	tier     int
	ready    bool
	files    []string
	modTime  time.Time
	blocked  bool
	blockErr string
}

type convMember struct {
	convID   string
	parentID string
	depth    int
	rootDir  string
	files    []string
	summary  summaryRow
}

type groupPlan struct {
	rootID      string
	ownerID     string
	rootDir     string
	members     []convMember
	files       []string
	modTime     time.Time
	atomicGroup string
	blocked     bool
	blockErr    string
}

type groupCache struct {
	files       []string
	fingerprint string
	metaStamp   string
	reducers    map[string]*convReducer
	projCache   *provider.ProjectionCache
}

type agySourceFP struct {
	Owner     string   `json:"o"`
	RootID    string   `json:"r"`
	RootDir   string   `json:"d"`
	Files     []string `json:"f"`
	MetaStamp string   `json:"m,omitempty"`
	Empty     bool     `json:"e,omitempty"`
}

func encodeAgyFP(ownerID, rootID, rootDir string, files []string, metaStamp string, empty bool) string {
	fids := make([]string, len(files))
	for i, p := range files {
		fids[i] = transcriptFileID(p)
	}
	slices.Sort(fids)
	raw, _ := json.Marshal(agySourceFP{
		Owner:     ownerID,
		RootID:    rootID,
		RootDir:   rootDir,
		Files:     fids,
		MetaStamp: metaStamp,
		Empty:     empty,
	})
	return string(raw)
}

func decodeAgyFP(raw string) (agySourceFP, bool) {
	if !strings.HasPrefix(raw, "{") {
		return agySourceFP{}, false
	}
	var fp agySourceFP
	if json.Unmarshal([]byte(raw), &fp) != nil {
		return agySourceFP{}, false
	}
	return fp, true
}

func transcriptFileID(path string) string {
	sum := sha256.Sum256([]byte(filepath.Clean(path)))
	return "agy:" + hex.EncodeToString(sum[:16])
}

type summaryCacheEntry struct {
	stamp    string
	rows     map[string]summaryRow
	children map[string][]string
}

type watchRootKind uint8

const (
	watchRootData watchRootKind = iota + 1
	watchRootSlotsParent
	watchRootBrain
	watchRootConversations
)

// Provider reads Antigravity conversations across configured or default data roots.
type Provider struct {
	roots            []string
	store            *store.Store
	lru              *scan.ByteLRU[string, *groupCache]
	coldCacheSeen    atomic.Int64
	encryptedSkipped atomic.Int64
	watchKinds       atomic.Pointer[map[string]watchRootKind]

	metaMu                 sync.Mutex
	summaryCache           map[string]summaryCacheEntry
	summariesBlockedRoots  map[string]bool
	blockedBySummariesRoot map[string]map[string]bool
	plansByRoot            map[string]*groupPlan
	convToRoot             map[string]string
	fileToRoot             map[string]string
}

var (
	_ scan.Provider       = (*Provider)(nil)
	_ scan.WatchFilter    = (*Provider)(nil)
	_ provider.BodyReader = (*Provider)(nil)
)

// New creates an Antigravity provider when at least one default/configured root exists on disk.
func New(st *store.Store) (*Provider, bool) {
	roots := DefaultRoots()
	if slices.ContainsFunc(roots, provider.Exists) {
		return NewAt(nil, st), true
	}
	return nil, false
}

// NewAt creates an Antigravity provider scanning explicit roots (or dynamic DefaultRoots when roots is empty).
func NewAt(roots []string, st *store.Store) *Provider {
	return &Provider{
		roots:                  cleanRoots(roots),
		store:                  st,
		lru:                    scan.NewByteLRU[string, *groupCache](defaultWarmCacheBytes),
		summaryCache:           make(map[string]summaryCacheEntry),
		summariesBlockedRoots:  make(map[string]bool),
		blockedBySummariesRoot: make(map[string]map[string]bool),
		plansByRoot:            make(map[string]*groupPlan),
		convToRoot:             make(map[string]string),
		fileToRoot:             make(map[string]string),
	}
}

func (p *Provider) Agent() string           { return "agy" }
func (p *Provider) EvictGroup(key string)   { p.lru.Delete(key) }
func (p *Provider) EncryptedSkipped() int64 { return p.encryptedSkipped.Load() }

func (p *Provider) resolveRoots() []string {
	if len(p.roots) > 0 {
		return slices.Clone(p.roots)
	}
	return DefaultRoots()
}

// WatchPaths returns directory roots (skipping child dirs only when the default orca/agy-sessions parent root
// is active and traverses them via WatchFilter), and pins conversation_summaries.db (and its -wal) plus active
// conversations/<id>.db (and their -wal) into the 2s hot polling set.
func (p *Provider) WatchPaths() []string {
	seen := make(map[string]bool)
	kinds := make(map[string]watchRootKind)
	var out []string
	var slotsParent string

	addFile := func(path string) {
		if path == "" {
			return
		}
		c := filepath.Clean(path)
		if !seen[c] {
			seen[c] = true
			out = append(out, c)
		}
	}
	isCoveredBySlotsParent := func(c string) bool {
		if slotsParent == "" {
			return false
		}
		if c == slotsParent {
			return true
		}
		rel, err := filepath.Rel(slotsParent, c)
		if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return false
		}
		parts := strings.Split(filepath.ToSlash(rel), "/")
		if len(parts) == 1 {
			return isHex32(parts[0])
		}
		return isHex32(parts[0]) && matchDataRootDir(parts[1:])
	}
	addDir := func(path string, kind watchRootKind) {
		if path == "" {
			return
		}
		c := filepath.Clean(path)
		if seen[c] || (kind != watchRootSlotsParent && isCoveredBySlotsParent(c)) {
			return
		}
		seen[c] = true
		kinds[c] = kind
		out = append(out, c)
	}

	if len(p.roots) == 0 {
		if slots := orcaSlotsParentDir(); slots != "" && provider.Exists(slots) {
			slotsParent = filepath.Clean(slots)
			addDir(slotsParent, watchRootSlotsParent)
		}
	}
	cutoff := time.Now().Add(-scan.HotWindow)
	for _, root := range p.resolveRoots() {
		brain := filepath.Join(root, "brain")
		convs := filepath.Join(root, "conversations")
		brainOK, _ := checkChildDir(brain)
		convsOK, _ := checkChildDir(convs)
		if brainOK {
			addDir(brain, watchRootBrain)
		}
		if convsOK {
			addDir(convs, watchRootConversations)
		}
		if !brainOK && !convsOK {
			addDir(root, watchRootData)
		}
		sumDB := filepath.Join(root, "conversation_summaries.db")
		if info, err := os.Stat(sumDB); err == nil && info.Mode().IsRegular() {
			addFile(sumDB)
		}
		if convsOK {
			if entries, err := os.ReadDir(convs); err == nil {
				for _, e := range entries {
					name := e.Name()
					if e.IsDir() || !strings.HasSuffix(name, ".db") || strings.HasSuffix(name, ".db.migrating") {
						continue
					}
					dbPath := filepath.Join(convs, name)
					_, mod := dbAndWALStamp(dbPath)
					if !mod.Before(cutoff) {
						addFile(dbPath)
					}
				}
			}
		}
	}
	p.metaMu.Lock()
	convsOKCache := make(map[string]bool)
	for _, plan := range p.plansByRoot {
		if plan.modTime.Before(cutoff) {
			continue
		}
		for _, m := range plan.members {
			convsDir := filepath.Join(m.rootDir, "conversations")
			ok, cached := convsOKCache[convsDir]
			if !cached {
				ok, _ = checkChildDir(convsDir)
				convsOKCache[convsDir] = ok
			}
			if !ok {
				continue
			}
			dbPath := filepath.Join(convsDir, m.convID+".db")
			if info, err := os.Stat(dbPath); err == nil && info.Mode().IsRegular() {
				addFile(dbPath)
			}
		}
	}
	p.metaMu.Unlock()
	p.watchKinds.Store(&kinds)
	return out
}

func (p *Provider) classifyWatchRoot(root string) watchRootKind {
	c := filepath.Clean(root)
	if m := p.watchKinds.Load(); m != nil {
		if k, ok := (*m)[c]; ok {
			return k
		}
	}
	if len(p.roots) == 0 {
		if slots := orcaSlotsParentDir(); slots != "" && c == filepath.Clean(slots) {
			return watchRootSlotsParent
		}
	}
	if slices.Contains(p.roots, c) {
		return watchRootData
	}
	switch filepath.Base(c) {
	case "brain":
		return watchRootBrain
	case "conversations":
		return watchRootConversations
	default:
		return watchRootData
	}
}

// WatchDir prunes Antigravity watch walks to only the transcript and metadata directory hierarchy,
// skipping steps/, scratch/, artifacts/, cache/, code_tracker/, and non-32-hex slot directories.
func (p *Provider) WatchDir(root, dir string) bool {
	rel, err := filepath.Rel(filepath.Clean(root), filepath.Clean(dir))
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	parts := strings.Split(filepath.ToSlash(rel), "/")
	switch p.classifyWatchRoot(root) {
	case watchRootSlotsParent:
		if len(parts) == 1 {
			return isHex32(parts[0])
		}
		return isHex32(parts[0]) && matchDataRootDir(parts[1:])
	case watchRootBrain:
		return matchBrainDir(parts)
	case watchRootConversations:
		return false
	default:
		return matchDataRootDir(parts)
	}
}

// PinHotDir keeps Orca slot brain/ directories (and slot dirs without a brain/ subdir yet) in the 2s hot
// polling set even after HotWindow elapses, so brand-new conversations in idle slots are still discovered
// in 2s without double-walking or tracking steps/scratch.
func (p *Provider) PinHotDir(root, dir string) bool {
	if p.classifyWatchRoot(root) != watchRootSlotsParent {
		return false
	}
	rel, err := filepath.Rel(filepath.Clean(root), filepath.Clean(dir))
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	parts := strings.Split(filepath.ToSlash(rel), "/")
	if len(parts) == 2 && isHex32(parts[0]) && parts[1] == "brain" {
		return true
	}
	if len(parts) == 1 && isHex32(parts[0]) {
		ok, _ := checkChildDir(filepath.Join(dir, "brain"))
		return !ok
	}
	return false
}

// WatchFile restricts Antigravity watch tracking strictly to transcript JSONL files, chunk JSONLs,
// conversation DB/WAL/meta files, and conversation_summaries DB/WAL files.
func (p *Provider) WatchFile(root, file string) bool {
	rel, err := filepath.Rel(filepath.Clean(root), filepath.Clean(file))
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	parts := strings.Split(filepath.ToSlash(rel), "/")
	switch p.classifyWatchRoot(root) {
	case watchRootSlotsParent:
		return len(parts) >= 2 && isHex32(parts[0]) && matchDataRootFile(parts[1:])
	case watchRootBrain:
		return matchBrainFile(parts)
	case watchRootConversations:
		return matchConversationsFile(parts)
	default:
		return matchDataRootFile(parts)
	}
}

func matchDataRootDir(parts []string) bool {
	if len(parts) == 0 {
		return false
	}
	switch parts[0] {
	case "brain":
		if len(parts) == 1 {
			return true
		}
		return matchBrainDir(parts[1:])
	case "conversations":
		return len(parts) == 1
	default:
		return false
	}
}

func matchBrainDir(parts []string) bool {
	switch len(parts) {
	case 1:
		return isSafeConvID(parts[0])
	case 2:
		return isSafeConvID(parts[0]) && parts[1] == ".system_generated"
	case 3:
		return isSafeConvID(parts[0]) && parts[1] == ".system_generated" && parts[2] == "logs"
	case 4:
		return isSafeConvID(parts[0]) && parts[1] == ".system_generated" && parts[2] == "logs" && parts[3] == "chunks"
	case 5:
		return isSafeConvID(parts[0]) && parts[1] == ".system_generated" && parts[2] == "logs" && parts[3] == "chunks" &&
			(parts[4] == "transcript" || parts[4] == "transcript_full")
	default:
		return false
	}
}

func matchDataRootFile(parts []string) bool {
	if len(parts) == 1 {
		return parts[0] == "conversation_summaries.db" || parts[0] == "conversation_summaries.db-wal"
	}
	if len(parts) < 2 {
		return false
	}
	switch parts[0] {
	case "brain":
		return matchBrainFile(parts[1:])
	case "conversations":
		return matchConversationsFile(parts[1:])
	default:
		return false
	}
}

func matchBrainFile(parts []string) bool {
	switch len(parts) {
	case 4:
		return isSafeConvID(parts[0]) && parts[1] == ".system_generated" && parts[2] == "logs" &&
			(parts[3] == "transcript.jsonl" || parts[3] == "transcript_full.jsonl")
	case 6:
		return isSafeConvID(parts[0]) && parts[1] == ".system_generated" && parts[2] == "logs" && parts[3] == "chunks" &&
			(parts[4] == "transcript" || parts[4] == "transcript_full") && isChunkJSONLName(parts[5])
	default:
		return false
	}
}

func matchConversationsFile(parts []string) bool {
	if len(parts) != 1 {
		return false
	}
	name := parts[0]
	if strings.HasSuffix(name, ".db.migrating") {
		return false
	}
	if id, ok := strings.CutSuffix(name, ".db"); ok {
		return isSafeConvID(id)
	}
	if id, ok := strings.CutSuffix(name, ".db-wal"); ok {
		return isSafeConvID(id)
	}
	if id, ok := strings.CutSuffix(name, ".meta"); ok {
		return isSafeConvID(id)
	}
	return false
}

func isChunkJSONLName(name string) bool {
	return len(name) > len(".jsonl") && strings.HasSuffix(strings.ToLower(name), ".jsonl")
}

func (p *Provider) recordSummariesBlocked(rootDir string, convIDs ...string) {
	if rootDir == "" {
		return
	}
	p.metaMu.Lock()
	p.summariesBlockedRoots[rootDir] = true
	if len(convIDs) > 0 {
		set := p.blockedBySummariesRoot[rootDir]
		if set == nil {
			set = make(map[string]bool, len(convIDs))
			p.blockedBySummariesRoot[rootDir] = set
		}
		for _, cid := range convIDs {
			if cid != "" && isSafeConvID(cid) {
				set[cid] = true
			}
		}
	}
	p.metaMu.Unlock()
}

func (p *Provider) clearSummariesBlockedConv(rootDir, convID string) {
	if rootDir == "" || convID == "" {
		return
	}
	p.metaMu.Lock()
	if set := p.blockedBySummariesRoot[rootDir]; set != nil {
		delete(set, convID)
		if len(set) == 0 {
			delete(p.blockedBySummariesRoot, rootDir)
		}
	}
	p.metaMu.Unlock()
}

func (p *Provider) refreshSummaries(ctx context.Context, rootDir string) (map[string]summaryRow, map[string][]string, string, error) {
	sumDB := filepath.Join(rootDir, "conversation_summaries.db")
	stamp, _ := dbAndWALStamp(sumDB)
	p.metaMu.Lock()
	cached, ok := p.summaryCache[rootDir]
	wasBlocked := p.summariesBlockedRoots[rootDir]
	p.metaMu.Unlock()
	if ok && !wasBlocked && cached.stamp == stamp {
		return cached.rows, cached.children, stamp, nil
	}
	rows, err := loadSummariesDB(ctx, rootDir)
	if err != nil {
		p.recordSummariesBlocked(rootDir)
		(provider.ReadFailure{Path: sumDB, Category: "database"}).Log(ctx, p.Agent())
		return nil, nil, stamp, err
	}
	children := buildSummaryChildren(rows)
	p.metaMu.Lock()
	p.summaryCache[rootDir] = summaryCacheEntry{stamp: stamp, rows: rows, children: children}
	delete(p.summariesBlockedRoots, rootDir)
	p.metaMu.Unlock()
	return rows, children, stamp, nil
}

// Discover performs Stage 1 discovery across all roots:
//   - Selects ONE authoritative root per conversationID (M8: transcript tier + latest composite mtime).
//   - Skips encrypted .db-only conversations without transcripts (C10: counter only, no notice block).
//   - Resolves parent_conversation_id strictly within the same root (M8) into connected-component Groups.
//   - Finalizes and sorts all immutable group plans BEFORE publishing them (M5).
func (p *Provider) Discover(ctx context.Context) (scan.DiscoveryResult, error) {
	p.coldCacheSeen.Store(0)
	res := scan.DiscoveryResult{OrphanReasons: make(map[string]string)}
	roots := p.resolveRoots()
	summariesByRoot := make(map[string]map[string]summaryRow, len(roots))
	bestByID := make(map[string]*convCandidate)
	var encryptedCount int64

	for _, rootDir := range roots {
		if err := ctx.Err(); err != nil {
			return res, err
		}
		if _, err := os.Stat(rootDir); err != nil {
			if wsl.IsUnavailableUNCError(rootDir, err) {
				return res, err
			}
			if os.IsNotExist(err) {
				continue
			}
			res.UnreadableDirs = append(res.UnreadableDirs, rootDir)
			(provider.ReadFailure{Path: rootDir, Category: "read"}).Log(ctx, p.Agent())
			continue
		}
		summaries, _, _, sumErr := p.refreshSummaries(ctx, rootDir)
		rootBlocked := false
		if sumErr != nil {
			rootBlocked = true
			summaries = map[string]summaryRow{}
			res.UnreadableDirs = append(res.UnreadableDirs, filepath.Join(rootDir, "conversation_summaries.db"))
		} else {
			p.metaMu.Lock()
			delete(p.blockedBySummariesRoot, rootDir)
			p.metaMu.Unlock()
		}
		summariesByRoot[rootDir] = summaries

		brainDir := filepath.Join(rootDir, "brain")
		brainOK, brainCheckErr := checkChildDir(brainDir)
		if brainCheckErr != nil {
			res.UnreadableDirs = append(res.UnreadableDirs, brainDir)
			(provider.ReadFailure{Path: brainDir, Category: "read"}).Log(ctx, p.Agent())
		}
		seenTranscript := make(map[string]bool)
		if brainOK {
			brainEntries, berr := os.ReadDir(brainDir)
			if berr != nil && wsl.IsUnavailableUNCError(brainDir, berr) {
				return res, berr
			}
			if berr != nil && !os.IsNotExist(berr) {
				res.UnreadableDirs = append(res.UnreadableDirs, brainDir)
				(provider.ReadFailure{Path: brainDir, Category: "read"}).Log(ctx, p.Agent())
			}
			for _, e := range brainEntries {
				if !e.IsDir() || !isSafeConvID(e.Name()) {
					continue
				}
				convID := e.Name()
				convDir := filepath.Join(brainDir, convID)
				tier, files, ready, blocked, blockErr := discoverTranscriptFiles(convDir)
				if !blocked && len(files) == 0 {
					continue
				}
				if rootBlocked {
					blocked = true
					blockErr = cmp.Or(blockErr, "Antigravity conversation summaries could not be read")
					p.recordSummariesBlocked(rootDir, convID)
				}
				seenTranscript[convID] = true
				modTime := compositeModTime(rootDir, convID, files, summaries[convID].LastMod)
				cand := &convCandidate{
					convID:   convID,
					rootDir:  rootDir,
					tier:     tier,
					ready:    ready,
					files:    files,
					modTime:  modTime,
					blocked:  blocked,
					blockErr: blockErr,
				}
				if prev, exists := bestByID[convID]; !exists || betterCandidate(cand, prev) {
					bestByID[convID] = cand
				}
			}
		}

		convsDir := filepath.Join(rootDir, "conversations")
		if convsOK, cerr := checkChildDir(convsDir); cerr == nil && convsOK {
			if entries, rerr := os.ReadDir(convsDir); rerr == nil {
				for _, e := range entries {
					name := e.Name()
					if e.IsDir() || !strings.HasSuffix(name, ".db") || strings.HasSuffix(name, ".db.migrating") {
						continue
					}
					convID := strings.TrimSuffix(name, ".db")
					if isSafeConvID(convID) && !seenTranscript[convID] {
						encryptedCount++
					}
				}
			}
		}
	}
	p.encryptedSkipped.Store(encryptedCount)

	plans, convToRoot, fileToRoot := buildImmutablePlans(bestByID, summariesByRoot)
	p.assignAtomicHandoffs(ctx, plans)
	res.Groups = plansToGroups(plans)

	p.metaMu.Lock()
	p.plansByRoot = plans
	p.convToRoot = convToRoot
	p.fileToRoot = fileToRoot
	p.metaMu.Unlock()

	return res, nil
}

// buildImmutablePlans constructs and completely sorts all groupPlans before they are published (M5).
func buildImmutablePlans(
	bestByID map[string]*convCandidate,
	summariesByRoot map[string]map[string]summaryRow,
) (plans map[string]*groupPlan, convToRoot map[string]string, fileToRoot map[string]string) {
	byRootAndID := make(map[string]map[string]*convCandidate)
	for _, cand := range bestByID {
		m := byRootAndID[cand.rootDir]
		if m == nil {
			m = make(map[string]*convCandidate)
			byRootAndID[cand.rootDir] = m
		}
		m[cand.convID] = cand
	}

	plans = make(map[string]*groupPlan)
	convToRoot = make(map[string]string)
	fileToRoot = make(map[string]string)

	for _, rootDir := range slices.Sorted(maps.Keys(byRootAndID)) {
		cands := byRootAndID[rootDir]
		summaries := summariesByRoot[rootDir]
		for _, convID := range slices.Sorted(maps.Keys(cands)) {
			cand := cands[convID]
			rootID, depth, parentID := resolveSameRootAncestor(convID, cands, summaries)
			plan := plans[rootID]
			if plan == nil {
				plan = &groupPlan{
					rootID:  rootID,
					ownerID: "agy:" + provider.NativeKey(rootID),
					rootDir: rootDir,
				}
				plans[rootID] = plan
			}
			member := convMember{
				convID:   convID,
				parentID: parentID,
				depth:    depth,
				rootDir:  rootDir,
				files:    slices.Clone(cand.files),
				summary:  summaries[convID],
			}
			plan.members = append(plan.members, member)
			if cand.modTime.After(plan.modTime) {
				plan.modTime = cand.modTime
			}
			if cand.blocked {
				plan.blocked = true
				plan.blockErr = cmp.Or(plan.blockErr, cand.blockErr)
			}
			convToRoot[convID] = rootID
			for _, f := range cand.files {
				fileToRoot[filepath.Clean(f)] = rootID
			}
		}
	}

	for _, plan := range plans {
		finalizePlan(plan)
	}
	return plans, convToRoot, fileToRoot
}

func finalizePlan(plan *groupPlan) {
	slices.SortFunc(plan.members, func(a, b convMember) int {
		return cmp.Or(cmp.Compare(a.depth, b.depth), strings.Compare(a.convID, b.convID))
	})
	var files []string
	for _, m := range plan.members {
		files = append(files, m.files...)
	}
	plan.files = files
}

func plansToGroups(plans map[string]*groupPlan) []scan.Group {
	groups := make([]scan.Group, 0, len(plans))
	for _, plan := range plans {
		groups = append(groups, plan.toGroup())
	}
	slices.SortFunc(groups, func(a, b scan.Group) int {
		if !a.ModTime.Equal(b.ModTime) {
			if a.ModTime.After(b.ModTime) {
				return -1
			}
			return 1
		}
		return strings.Compare(a.Key, b.Key)
	})
	return groups
}

func (pl *groupPlan) protectedOwners() []string {
	if pl == nil || len(pl.members) <= 1 {
		return nil
	}
	out := make([]string, 0, len(pl.members)-1)
	for _, m := range pl.members {
		if m.convID == pl.rootID {
			continue
		}
		out = append(out, "agy:"+provider.NativeKey(m.convID))
	}
	slices.Sort(out)
	return out
}

func (p *Provider) assignAtomicHandoffs(ctx context.Context, plans map[string]*groupPlan) {
	if len(plans) < 2 {
		return
	}
	convToNewRoot := make(map[string]string, len(plans)*2)
	parent := make(map[string]string, len(plans))
	for rootID, plan := range plans {
		parent[rootID] = rootID
		for _, m := range plan.members {
			convToNewRoot[m.convID] = rootID
		}
	}
	find := func(x string) string {
		for parent[x] != x {
			parent[x] = parent[parent[x]]
			x = parent[x]
		}
		return x
	}
	union := func(a, b string) {
		ra, rb := find(a), find(b)
		if ra == rb {
			return
		}
		if ra < rb {
			parent[rb] = ra
		} else {
			parent[ra] = rb
		}
	}

	if p.store != nil {
		if subOwners, err := p.store.SubsessionOwnerNatives(ctx); err == nil {
			for subID, oldOwnerRoot := range subOwners {
				newRoot, ok := convToNewRoot[subID]
				if !ok || newRoot == oldOwnerRoot {
					continue
				}
				if _, oldExists := plans[oldOwnerRoot]; oldExists {
					union(newRoot, oldOwnerRoot)
				}
			}
		}
	} else {
		p.metaMu.Lock()
		for convID, newRoot := range convToNewRoot {
			if oldRoot := p.convToRoot[convID]; oldRoot != "" && oldRoot != newRoot {
				if _, oldExists := plans[oldRoot]; oldExists {
					union(newRoot, oldRoot)
				}
			}
		}
		p.metaMu.Unlock()
	}

	compMembers := make(map[string][]string)
	for rootID := range plans {
		r := find(rootID)
		compMembers[r] = append(compMembers[r], rootID)
	}
	for r, members := range compMembers {
		if len(members) < 2 {
			continue
		}
		tag := "handoff:" + r
		for _, rootID := range members {
			plans[rootID].atomicGroup = tag
		}
	}
}

func (pl *groupPlan) toGroup() scan.Group {
	metaFiles := make([]string, 0, len(pl.members)*2+1)
	metaFiles = append(metaFiles, filepath.Join(pl.rootDir, "conversation_summaries.db"))
	for _, m := range pl.members {
		metaFiles = append(metaFiles,
			filepath.Join(m.rootDir, "conversations", m.convID+".db"),
			filepath.Join(m.rootDir, "conversations", m.convID+".meta"),
		)
	}
	return scan.Group{
		Key:             pl.rootID,
		OwnerID:         pl.ownerID,
		ModTime:         pl.modTime,
		Files:           slices.Clone(pl.files),
		MetaFiles:       metaFiles,
		ProtectedOwners: pl.protectedOwners(),
		AtomicGroup:     pl.atomicGroup,
		Blocked:         pl.blocked,
		BlockErr:        pl.blockErr,
		Payload:         pl,
	}
}

func betterCandidate(a, b *convCandidate) bool {
	if a.blocked != b.blocked {
		return !a.blocked
	}
	if a.ready != b.ready {
		return a.ready
	}
	if a.tier != b.tier {
		return a.tier < b.tier
	}
	if !a.modTime.Equal(b.modTime) {
		return a.modTime.After(b.modTime)
	}
	return a.rootDir < b.rootDir
}

func compositeModTime(rootDir, convID string, files []string, summaryMod time.Time) time.Time {
	maxMod := summaryMod
	for _, f := range files {
		if info, err := os.Stat(f); err == nil && info.ModTime().After(maxMod) {
			maxMod = info.ModTime()
		}
	}
	if _, dbMod := convDBAndWALStamp(rootDir, convID); dbMod.After(maxMod) {
		maxMod = dbMod
	}
	if _, metaMod := convMetaStamp(rootDir, convID); metaMod.After(maxMod) {
		maxMod = metaMod
	}
	return maxMod
}

// resolveSameRootAncestor walks parent_conversation_id strictly within cands (same root, cycle-guarded, M8).
func resolveSameRootAncestor(convID string, cands map[string]*convCandidate, summaries map[string]summaryRow) (rootID string, depth int, directParent string) {
	cur := convID
	visited := map[string]bool{convID: true}
	for step := range 64 {
		p := summaries[cur].Parent
		if p == "" || !isSafeConvID(p) || cands[p] == nil {
			break
		}
		if visited[p] {
			return convID, 0, ""
		}
		visited[p] = true
		if step == 0 {
			directParent = p
		}
		cur = p
		depth++
	}
	return cur, depth, directParent
}

// DiscoverPlaceholder creates a lightweight Stage 1 placeholder for progressive UI visibility.
func (p *Provider) DiscoverPlaceholder(_ context.Context, group scan.Group) *store.SessionPlaceholder {
	plan, _ := group.Payload.(*groupPlan)
	if plan == nil {
		p.metaMu.Lock()
		plan = p.plansByRoot[group.Key]
		p.metaMu.Unlock()
	}
	title, cwd := "", ""
	if plan != nil && len(plan.members) > 0 {
		root := plan.members[0]
		title = provider.FitText(cmp.Or(root.summary.Title, root.summary.Preview), 200)
		cwd = root.summary.CWD
	}
	payload, _ := json.Marshal(map[string]any{
		"agent":           "agy",
		"nativeSessionID": group.Key,
		"title":           title,
		"cwd":             cwd,
		"updatedAt":       group.ModTime.UTC().Format(time.RFC3339),
	})
	return &store.SessionPlaceholder{
		ID:              group.OwnerID,
		NativeID:        group.Key,
		CWD:             cwd,
		LastMessageTime: group.ModTime,
		Payload:         payload,
	}
}

// ResolveFiles maps dirty transcript, conversation .db/.db-wal/.meta, or conversation_summaries.db{,-wal}
// paths directly to their affected root Groups WITHOUT walking unrelated sessions (M11),
// updating both the new group and any old group losing a member on authoritative root switches (M2).
func (p *Provider) ResolveFiles(ctx context.Context, paths []string) ([]scan.Group, error) {
	if len(paths) == 0 {
		return nil, nil
	}
	seedSet := make(map[string]bool)
	var seeds []string
	addSeed := func(cid string) {
		if cid != "" && isSafeConvID(cid) && !seedSet[cid] {
			seedSet[cid] = true
			seeds = append(seeds, cid)
		}
	}

	var blockedGroups []scan.Group
	blockedSeen := make(map[string]bool)

	for _, raw := range paths {
		cleaned := filepath.Clean(raw)
		base := filepath.Base(cleaned)
		if base == "conversation_summaries.db" || base == "conversation_summaries.db-wal" {
			rootDir := filepath.Dir(cleaned)
			p.metaMu.Lock()
			prevEntry, hadPrev := p.summaryCache[rootDir]
			wasBlocked := p.summariesBlockedRoots[rootDir]
			blockedConvs := maps.Clone(p.blockedBySummariesRoot[rootDir])
			var rootCachedPlans []*groupPlan
			for _, pl := range p.plansByRoot {
				if pl.rootDir == rootDir {
					rootCachedPlans = append(rootCachedPlans, pl)
				}
			}
			p.metaMu.Unlock()

			newRows, newChildren, _, err := p.refreshSummaries(ctx, rootDir)
			if err != nil {
				for _, pl := range rootCachedPlans {
					for _, m := range pl.members {
						p.recordSummariesBlocked(rootDir, m.convID)
					}
					if blockedSeen[pl.rootID] {
						continue
					}
					blockedSeen[pl.rootID] = true
					g := pl.toGroup()
					g.Blocked = true
					g.BlockErr = "Antigravity conversation summaries could not be read"
					blockedGroups = append(blockedGroups, g)
				}
				continue
			}
			if wasBlocked || len(blockedConvs) > 0 {
				p.metaMu.Lock()
				delete(p.blockedBySummariesRoot, rootDir)
				p.metaMu.Unlock()
				for cid := range blockedConvs {
					addSeed(cid)
				}
				for _, pl := range rootCachedPlans {
					if pl.blocked {
						for _, m := range pl.members {
							addSeed(m.convID)
						}
					}
				}
			}
			if !hadPrev {
				if len(rootCachedPlans) > 0 {
					for _, pl := range rootCachedPlans {
						for _, m := range pl.members {
							addSeed(m.convID)
						}
					}
				} else {
					for cid := range newRows {
						addSeed(cid)
					}
				}
				continue
			}
			cwdChanged := make(map[string]bool)
			for cid, oldRow := range prevEntry.rows {
				newRow, ok := newRows[cid]
				if !ok || oldRow != newRow {
					addSeed(cid)
					if oldRow.Parent != "" {
						addSeed(oldRow.Parent)
					}
					if ok && newRow.Parent != "" {
						addSeed(newRow.Parent)
					}
					if !ok || oldRow.CWD != newRow.CWD || oldRow.Parent != newRow.Parent {
						cwdChanged[cid] = true
					}
				}
			}
			for cid, newRow := range newRows {
				if _, existed := prevEntry.rows[cid]; !existed {
					addSeed(cid)
					if newRow.Parent != "" {
						addSeed(newRow.Parent)
					}
					cwdChanged[cid] = true
				}
			}
			var descQ []string
			for cid := range cwdChanged {
				descQ = append(descQ, cid)
			}
			descVisited := make(map[string]bool, len(descQ))
			for len(descQ) > 0 {
				cur := descQ[0]
				descQ = descQ[1:]
				if descVisited[cur] {
					continue
				}
				descVisited[cur] = true
				for _, ch := range newChildren[cur] {
					addSeed(ch)
					if !descVisited[ch] {
						descQ = append(descQ, ch)
					}
				}
				for _, ch := range prevEntry.children[cur] {
					addSeed(ch)
					if !descVisited[ch] {
						descQ = append(descQ, ch)
					}
				}
			}
			continue
		}

		if filepath.Base(filepath.Dir(cleaned)) == "conversations" {
			if strings.HasSuffix(base, ".db.migrating") {
				continue
			}
			convID := base
			for _, suf := range []string{".db-wal", ".db", ".meta"} {
				if cut, ok := strings.CutSuffix(convID, suf); ok {
					convID = cut
					break
				}
			}
			addSeed(convID)
			continue
		}
		if convID := convIDFromBrainPath(cleaned); convID != "" {
			addSeed(convID)
			continue
		}
		p.metaMu.Lock()
		if rootID, ok := p.fileToRoot[cleaned]; ok {
			addSeed(rootID)
		}
		p.metaMu.Unlock()
	}

	if len(seeds) == 0 {
		return blockedGroups, nil
	}
	groups, _, err := p.resolveTargetedConvs(ctx, seeds)
	if err != nil {
		return nil, err
	}
	for _, g := range blockedGroups {
		if !slices.ContainsFunc(groups, func(x scan.Group) bool { return x.Key == g.Key }) {
			groups = append(groups, g)
		}
	}
	return groups, nil
}

func convIDFromBrainPath(path string) string {
	parts := strings.Split(filepath.ToSlash(filepath.Clean(path)), "/")
	for i := len(parts) - 2; i >= 0; i-- {
		if parts[i] == "brain" && i+1 < len(parts) && isSafeConvID(parts[i+1]) {
			return parts[i+1]
		}
	}
	return ""
}

func decodeOwnerConvID(ownerID string) (string, bool) {
	key, ok := strings.CutPrefix(ownerID, "agy:")
	if !ok || key == "" {
		return "", false
	}
	if enc, hasPrefix := strings.CutPrefix(key, "~b."); hasPrefix {
		raw, err := base64.RawURLEncoding.DecodeString(enc)
		if err != nil {
			return "", false
		}
		s := string(raw)
		return s, isSafeConvID(s)
	}
	return key, isSafeConvID(key)
}

// ResolveOwner resolves ONLY the target single session group for targeted ErrSourceChanged refresh
// without walking unrelated sessions (Section 0.3 #6, M11).
func (p *Provider) ResolveOwner(ctx context.Context, ownerID string) (scan.Group, bool, error) {
	var targetConvID string
	p.metaMu.Lock()
	for _, pl := range p.plansByRoot {
		if pl.ownerID == ownerID {
			targetConvID = pl.rootID
			break
		}
	}
	p.metaMu.Unlock()
	if targetConvID == "" {
		if cid, ok := decodeOwnerConvID(ownerID); ok {
			targetConvID = cid
		} else if p.store != nil {
			if nid, found, err := p.store.SessionNativeID(ctx, ownerID); err == nil && found && isSafeConvID(nid) {
				targetConvID = nid
			}
		}
	}
	if targetConvID == "" {
		return scan.Group{}, false, nil
	}

	groups, hadDirErr, err := p.resolveTargetedConvs(ctx, []string{targetConvID})
	if err != nil {
		return scan.Group{}, false, err
	}
	for _, g := range groups {
		if g.OwnerID == ownerID {
			if g.AtomicGroup != "" {
				for _, other := range groups {
					if other.AtomicGroup == g.AtomicGroup && other.Key != g.Key {
						g.AtomicPeers = append(g.AtomicPeers, other)
						if other.Blocked && !g.Blocked {
							g.Blocked = true
							g.BlockErr = cmp.Or(g.BlockErr, other.BlockErr)
						}
					}
				}
			}
			return g, true, nil
		}
	}
	if hadDirErr {
		return scan.Group{}, false, fmt.Errorf("agy: one or more data directories could not be read")
	}
	return scan.Group{}, false, nil
}

// inspectConvInRoot inspects a single conversation inside one root without scanning sibling directories (M6/M11).
func (p *Provider) inspectConvInRoot(rootDir, convID string, summaries map[string]summaryRow, rootBlocked bool) (*convCandidate, bool, error) {
	if _, err := os.Stat(rootDir); err != nil {
		if provider.IsNotExist(rootDir, err) {
			return nil, false, nil
		}
		return nil, false, err
	}
	brainDir := filepath.Join(rootDir, "brain")
	brainOK, berr := checkChildDir(brainDir)
	if berr != nil {
		return nil, false, berr
	}
	if !brainOK {
		return nil, false, nil
	}
	convDir := filepath.Join(brainDir, convID)
	tier, files, ready, blocked, blockErr := discoverTranscriptFiles(convDir)
	if !blocked && len(files) == 0 {
		return nil, false, nil
	}
	if rootBlocked {
		blocked = true
		blockErr = cmp.Or(blockErr, "Antigravity conversation summaries could not be read")
	}
	modTime := compositeModTime(rootDir, convID, files, summaries[convID].LastMod)
	return &convCandidate{
		convID:   convID,
		rootDir:  rootDir,
		tier:     tier,
		ready:    ready,
		files:    files,
		modTime:  modTime,
		blocked:  blocked,
		blockErr: blockErr,
	}, true, nil
}

// resolveTargetedConvs resolves ONLY the connected components touching seedConvIDs across configured roots,
// never calling os.ReadDir on brain/ or conversations/ (M11), and returning BOTH new and losing old groups
// on authoritative root switches (M2) with finalized immutable groupPlan snapshots (M5).
func (p *Provider) resolveTargetedConvs(ctx context.Context, seedConvIDs []string) ([]scan.Group, bool, error) {
	roots := p.resolveRoots()
	summariesByRoot := make(map[string]map[string]summaryRow, len(roots))
	childrenByRoot := make(map[string]map[string][]string, len(roots))
	rootBlocked := make(map[string]bool, len(roots))
	hadDirErr := false

	for _, rootDir := range roots {
		if err := ctx.Err(); err != nil {
			return nil, false, err
		}
		if _, err := os.Stat(rootDir); err != nil {
			if !provider.IsNotExist(rootDir, err) {
				hadDirErr = true
			}
			continue
		}
		rows, children, _, err := p.refreshSummaries(ctx, rootDir)
		if err != nil {
			rootBlocked[rootDir] = true
			summariesByRoot[rootDir] = map[string]summaryRow{}
			childrenByRoot[rootDir] = map[string][]string{}
		} else {
			summariesByRoot[rootDir] = rows
			childrenByRoot[rootDir] = children
		}
	}

	queued := make(map[string]bool, len(seedConvIDs)*2)
	var queue []string
	enqueue := func(cid string) {
		if cid != "" && isSafeConvID(cid) && !queued[cid] {
			queued[cid] = true
			queue = append(queue, cid)
		}
	}

	touchedOldRoots := make(map[string]bool)
	oldRootDirByConv := make(map[string]string)

	p.metaMu.Lock()
	for _, cid := range seedConvIDs {
		enqueue(cid)
		if oldRoot := p.convToRoot[cid]; oldRoot != "" {
			touchedOldRoots[oldRoot] = true
			if pl := p.plansByRoot[oldRoot]; pl != nil {
				for _, m := range pl.members {
					oldRootDirByConv[m.convID] = m.rootDir
					enqueue(m.convID)
				}
			}
		}
	}
	p.metaMu.Unlock()

	bestByID := make(map[string]*convCandidate)
	visited := make(map[string]bool)

	for len(queue) > 0 {
		if err := ctx.Err(); err != nil {
			return nil, hadDirErr, err
		}
		cid := queue[0]
		queue = queue[1:]
		if visited[cid] {
			continue
		}
		visited[cid] = true

		p.metaMu.Lock()
		if oldRoot := p.convToRoot[cid]; oldRoot != "" && !touchedOldRoots[oldRoot] {
			touchedOldRoots[oldRoot] = true
			if pl := p.plansByRoot[oldRoot]; pl != nil {
				for _, m := range pl.members {
					oldRootDirByConv[m.convID] = m.rootDir
					enqueue(m.convID)
				}
			}
		}
		p.metaMu.Unlock()

		if p.store != nil {
			if _, parentNative, found, err := p.store.SubsessionOwner(ctx, cid); err == nil && found && isSafeConvID(parentNative) {
				enqueue(parentNative)
				if subs, serr := p.store.SessionSubsessionNativeIDs(ctx, "agy:"+provider.NativeKey(parentNative)); serr == nil {
					for _, sid := range subs {
						enqueue(sid)
					}
				}
			}
			if subs, err := p.store.SessionSubsessionNativeIDs(ctx, "agy:"+provider.NativeKey(cid)); err == nil {
				for _, sid := range subs {
					enqueue(sid)
				}
			}
		}

		var best *convCandidate
		for _, rootDir := range roots {
			summaries, ok := summariesByRoot[rootDir]
			if !ok {
				continue
			}
			cand, found, err := p.inspectConvInRoot(rootDir, cid, summaries, rootBlocked[rootDir])
			if err != nil {
				hadDirErr = true
				continue
			}
			if !found {
				continue
			}
			if rootBlocked[rootDir] {
				p.recordSummariesBlocked(rootDir, cid)
			}
			if best == nil || betterCandidate(cand, best) {
				best = cand
			}
		}
		if best != nil {
			bestByID[cid] = best
			if !best.blocked && !rootBlocked[best.rootDir] {
				p.clearSummariesBlockedConv(best.rootDir, cid)
			}
			if row := summariesByRoot[best.rootDir][cid]; row.Parent != "" {
				enqueue(row.Parent)
			}
			for _, ch := range childrenByRoot[best.rootDir][cid] {
				enqueue(ch)
			}
		}
		if oldDir := oldRootDirByConv[cid]; oldDir != "" && (best == nil || best.rootDir != oldDir) {
			if rootBlocked[oldDir] {
				p.recordSummariesBlocked(oldDir, cid)
			}
			if row := summariesByRoot[oldDir][cid]; row.Parent != "" {
				enqueue(row.Parent)
			}
			for _, ch := range childrenByRoot[oldDir][cid] {
				enqueue(ch)
			}
		}
	}

	newPlans, newConvToRoot, newFileToRoot := buildImmutablePlans(bestByID, summariesByRoot)
	p.assignAtomicHandoffs(ctx, newPlans)

	p.metaMu.Lock()
	for oldRoot := range touchedOldRoots {
		if oldPlan := p.plansByRoot[oldRoot]; oldPlan != nil {
			for _, m := range oldPlan.members {
				if p.convToRoot[m.convID] == oldRoot {
					delete(p.convToRoot, m.convID)
				}
			}
			for _, f := range oldPlan.files {
				c := filepath.Clean(f)
				if p.fileToRoot[c] == oldRoot {
					delete(p.fileToRoot, c)
				}
			}
			delete(p.plansByRoot, oldRoot)
		}
	}
	maps.Copy(p.plansByRoot, newPlans)
	maps.Copy(p.convToRoot, newConvToRoot)
	maps.Copy(p.fileToRoot, newFileToRoot)
	p.metaMu.Unlock()

	return plansToGroups(newPlans), hadDirErr, nil
}

// ParseGroup parses one same-root Antigravity session group (root + descendant subagents) into 1 owner,
// enforcing M4 zero-write SQLite reads, M5 immutable group snapshots, M6 group failure isolation,
// M8 deterministic IDs, M9 fusion/dedup, and C11 single unified reducer equivalence.
func (p *Provider) ParseGroup(ctx context.Context, group scan.Group, pctx *scan.ParseContext) (scan.ParseResult, error) {
	if group.Blocked {
		return scan.ParseResult{
			OwnerID:         group.OwnerID,
			Blocked:         true,
			ParseError:      group.BlockErr,
			ProtectedOwners: slices.Clone(group.ProtectedOwners),
		}, nil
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

	plan, _ := group.Payload.(*groupPlan)
	if plan == nil {
		p.metaMu.Lock()
		plan = p.plansByRoot[group.Key]
		p.metaMu.Unlock()
	}
	if plan == nil {
		resolved, found, err := p.ResolveOwner(ctx, group.OwnerID)
		if err != nil {
			return scan.ParseResult{}, err
		}
		if !found {
			return scan.ParseResult{OwnerID: group.OwnerID, Unchanged: true}, nil
		}
		if resolved.Blocked {
			return scan.ParseResult{
				OwnerID:         group.OwnerID,
				Blocked:         true,
				ParseError:      resolved.BlockErr,
				ProtectedOwners: resolved.ProtectedOwners,
			}, nil
		}
		plan, _ = resolved.Payload.(*groupPlan)
		if plan == nil {
			return scan.ParseResult{OwnerID: group.OwnerID, Unchanged: true}, nil
		}
	}

	protected := plan.protectedOwners()
	for _, id := range group.ProtectedOwners {
		if id != "" && id != plan.ownerID && !slices.Contains(protected, id) {
			protected = append(protected, id)
		}
	}
	blockedRes := func(msg string) scan.ParseResult {
		return scan.ParseResult{
			OwnerID:         plan.ownerID,
			Blocked:         true,
			ParseError:      msg,
			ProtectedOwners: protected,
		}
	}

	groupFiles := plan.files
	if len(groupFiles) == 0 {
		return scan.ParseResult{OwnerID: plan.ownerID, Unchanged: true}, nil
	}

	summaries, _, _, sumErr := p.refreshSummaries(ctx, plan.rootDir)
	if sumErr != nil {
		for _, m := range plan.members {
			p.recordSummariesBlocked(plan.rootDir, m.convID)
		}
		return blockedRes("Antigravity conversation summaries could not be read"), nil
	}
	metaStamp := computeGroupMetaStamp(plan, summaries)
	expectedFP := encodeAgyFP(plan.ownerID, plan.rootID, plan.rootDir, groupFiles, metaStamp, false)
	expectedEmptyFP := encodeAgyFP(plan.ownerID, plan.rootID, plan.rootDir, groupFiles, metaStamp, true)

	storedByID := make(map[string]store.SourceFile, len(groupFiles))
	currentIDs := make(map[string]bool, len(groupFiles))
	sortedCurrentIDs := make([]string, 0, len(groupFiles))
	for _, path := range groupFiles {
		fid := transcriptFileID(path)
		if !currentIDs[fid] {
			currentIDs[fid] = true
			sortedCurrentIDs = append(sortedCurrentIDs, fid)
		}
		if p.store != nil {
			if sf, found, err := p.store.Source(ctx, fid); err == nil && found {
				storedByID[fid] = sf
			}
		}
	}
	slices.Sort(sortedCurrentIDs)

	var activeRefIDs []string
	ownerIndexed := false
	if p.store != nil {
		if refs, indexed, err := p.store.SessionSourceFileIDs(ctx, plan.ownerID); err == nil {
			activeRefIDs = refs
			ownerIndexed = indexed
		}
	}

	prevCache, hasCache := p.lru.Get(plan.rootID)
	if pctx.Force {
		hasCache, prevCache = false, nil
	}

	var removedSources []string
	prevMemberIDs := make(map[string]bool)
	for _, oid := range activeRefIDs {
		if !currentIDs[oid] {
			prevMemberIDs[oid] = true
		}
	}
	if hasCache {
		for _, oldPath := range prevCache.files {
			if oid := transcriptFileID(oldPath); !currentIDs[oid] {
				prevMemberIDs[oid] = true
			}
		}
	}
	for _, sf := range storedByID {
		if fp, ok := decodeAgyFP(sf.Fingerprint); ok && fp.Owner == plan.ownerID {
			for _, oid := range fp.Files {
				if !currentIDs[oid] {
					prevMemberIDs[oid] = true
				}
			}
		}
	}
	for oid := range prevMemberIDs {
		if p.store == nil {
			removedSources = append(removedSources, oid)
			continue
		}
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
			return blockedRes("One or more Antigravity transcripts could not be read"), nil
		}
		if _, verr := provider.VerifyReadableRegular(prevSF.Path); verr != nil {
			(provider.ReadFailure{Path: prevSF.Path, Category: "read"}).Log(ctx, p.Agent())
			return blockedRes("One or more Antigravity transcripts could not be read"), nil
		}
		removedSources = append(removedSources, oid)
	}
	slices.Sort(removedSources)

	if !pctx.Force && !hasCache && len(storedByID) == len(groupFiles) && len(removedSources) == 0 {
		if unchanged, blocked := p.checkUnchanged(ctx, groupFiles, storedByID, expectedFP, expectedEmptyFP, ownerIndexed, activeRefIDs, sortedCurrentIDs); blocked {
			return blockedRes("One or more Antigravity transcripts could not be read"), nil
		} else if unchanged {
			return scan.ParseResult{OwnerID: plan.ownerID, Unchanged: true}, nil
		}
	}

	allStoredMatchFP := len(storedByID) == len(groupFiles) && (!ownerIndexed || slices.Equal(activeRefIDs, sortedCurrentIDs))
	if allStoredMatchFP {
		for _, path := range groupFiles {
			if storedByID[transcriptFileID(path)].Fingerprint != expectedFP {
				allStoredMatchFP = false
				break
			}
		}
	}

	metaChanged := !hasCache || pctx.Force || prevCache.metaStamp != metaStamp
	filesChanged := !hasCache || pctx.Force || !slices.Equal(prevCache.files, groupFiles) || metaChanged || !ownerIndexed || !allStoredMatchFP || len(removedSources) > 0
	anyChanged, anyRewritten := filesChanged || pctx.Force, pctx.Force
	allContinued := hasCache && !filesChanged && !pctx.Force

	wantCache := pctx.Hot || hasCache || (p.lru.UsedBytes()+p.coldCacheSeen.Load()) < defaultWarmCacheBytes
	var nextProjCache *provider.ProjectionCache
	if wantCache {
		if hasCache && !pctx.Force && prevCache.projCache != nil && prevCache.fingerprint == expectedFP && ownerIndexed && allStoredMatchFP {
			nextProjCache = prevCache.projCache.Clone()
		} else {
			nextProjCache = provider.NewProjectionCache()
		}
	}

	nextReducers := make(map[string]*convReducer, len(plan.members))
	baseRevs := make(map[string]store.SourceBase, len(groupFiles))
	var sources []store.SourceFile
	var totalBytes int64

	for _, member := range plan.members {
		if err := ctx.Err(); err != nil {
			return scan.ParseResult{}, err
		}
		var prevRed *convReducer
		if hasCache && !pctx.Force {
			prevRed = prevCache.reducers[member.convID]
		}
		red, changed, rewritten, blocked, parseErr := p.parseConvFiles(ctx, sr, member, prevRed, storedByID, &allContinued, baseRevs)
		if blocked {
			return blockedRes(parseErr), nil
		}
		if changed {
			anyChanged = true
		}
		if rewritten {
			anyRewritten, allContinued = true, false
		}
		nextReducers[member.convID] = red
		sources = append(sources, red.sourceFiles(expectedFP)...)
		totalBytes += red.approxBytes
	}
	if !anyChanged {
		return scan.ParseResult{OwnerID: plan.ownerID, Unchanged: true}, nil
	}

	dbByConv := make(map[string]*convDBData, len(plan.members))
	for _, m := range plan.members {
		dbPath := filepath.Join(m.rootDir, "conversations", m.convID+".db")
		data, dbErr := readConversationDB(ctx, dbPath)
		if dbErr != nil {
			(provider.ReadFailure{Path: dbPath, Category: "database"}).Log(ctx, p.Agent())
			return blockedRes("One or more Antigravity conversation databases could not be read"), nil
		}
		if data != nil {
			dbByConv[m.convID] = data
		}
	}
	dedupGroupResponses(plan.rootID, plan.members, nextReducers, dbByConv)

	session := p.assembleSession(plan, nextReducers, dbByConv, summaries)
	if session == nil {
		for i := range sources {
			sources[i].Fingerprint = expectedEmptyFP
		}
		return scan.ParseResult{Write: &store.SessionWrite{OwnerID: plan.ownerID, Sources: sources, RemovedSources: removedSources}}, nil
	}

	var absorbedOwners, removedOwners []string
	if p.store != nil {
		absorbedSet := make(map[string]bool)
		addAbsorbed := func(id string) {
			if id != "" && id != plan.ownerID && !absorbedSet[id] {
				absorbedSet[id] = true
				absorbedOwners = append(absorbedOwners, id)
			}
		}
		for _, m := range plan.members {
			if m.convID != plan.rootID {
				oldOwner := "agy:" + provider.NativeKey(m.convID)
				if p.store.OwnerExists(ctx, oldOwner) {
					addAbsorbed(oldOwner)
					removedOwners = append(removedOwners, oldOwner)
				}
			}
			if prevOwner, _, found, err := p.store.SubsessionOwner(ctx, m.convID); err == nil && found {
				addAbsorbed(prevOwner)
			}
		}
		slices.Sort(absorbedOwners)
		slices.Sort(removedOwners)
	}
	if wantCache && (anyRewritten || len(removedSources) > 0 || len(removedOwners) > 0 || len(absorbedOwners) > 0 || filesChanged) {
		nextProjCache = provider.NewProjectionCache()
	}

	scope := ""
	if p.store != nil {
		scope = p.store.ChannelScope()
	}
	write, pendingMedia, err := provider.ProjectSessionWithCache(session, scope, pctx.NeedSnapshots, nextProjCache, nil)
	if err != nil {
		return scan.ParseResult{}, err
	}
	if len(write.Messages) == 0 {
		for i := range sources {
			sources[i].Fingerprint = expectedEmptyFP
		}
	}
	write.Sources, write.RemovedSources, write.AbsorbedOwners = sources, removedSources, absorbedOwners
	if allContinued && !anyRewritten && len(removedSources) == 0 && len(removedOwners) == 0 && len(absorbedOwners) == 0 && len(baseRevs) == len(sources) {
		write.Incremental, write.BaseRevisions = true, baseRevs
	}

	var commitCache func()
	cacheBytes := max(int64(4096), totalBytes)
	memberIDs := make([]string, len(plan.members))
	for i, m := range plan.members {
		memberIDs[i] = m.convID
	}
	if pctx.Hot || (wantCache && p.lru.UsedBytes()+p.coldCacheSeen.Load()+cacheBytes <= defaultWarmCacheBytes) {
		nextCache := &groupCache{
			files:       slices.Clone(groupFiles),
			fingerprint: expectedFP,
			metaStamp:   metaStamp,
			reducers:    nextReducers,
			projCache:   nextProjCache,
		}
		isHot := pctx.Hot
		if !isHot {
			p.coldCacheSeen.Add(cacheBytes)
		}
		commitCache = func() {
			for _, id := range memberIDs {
				if id != plan.rootID {
					p.lru.Delete(id)
				}
			}
			if isHot {
				p.lru.Put(plan.rootID, nextCache, cacheBytes)
			} else {
				p.lru.PutIfRoom(plan.rootID, nextCache, cacheBytes)
				p.coldCacheSeen.Add(-cacheBytes)
			}
		}
		if !pctx.DeferCacheCommit {
			commitCache()
		}
	}
	return scan.ParseResult{
		OwnerID:         write.OwnerID,
		Write:           write,
		PendingMedia:    pendingMedia,
		RemovedOwners:   removedOwners,
		ProtectedOwners: protected,
		OnCommitted:     commitCache,
	}, nil
}

func (p *Provider) parseConvFiles(
	ctx context.Context,
	sr *scan.StreamReader,
	member convMember,
	prevRed *convReducer,
	storedByID map[string]store.SourceFile,
	allContinued *bool,
	baseRevs map[string]store.SourceBase,
) (red *convReducer, changed, rewritten, blocked bool, parseErr string) {
	infos := make([]os.FileInfo, len(member.files))
	for i, path := range member.files {
		info, err := provider.VerifyReadableRegular(path)
		if err != nil {
			(provider.ReadFailure{Path: path, Category: "read"}).Log(ctx, p.Agent())
			return nil, false, false, true, "One or more Antigravity transcripts could not be read"
		}
		infos[i] = info
	}

	canContinue := prevRed != nil && len(member.files) >= len(prevRed.files) &&
		slices.Equal(prevRed.files, member.files[:len(prevRed.files)])
	if canContinue {
		for i := 0; i < len(prevRed.files)-1; i++ {
			cs := prevRed.chunks[member.files[i]]
			info := infos[i]
			if cs == nil || cs.state.Identity != scan.FileIdentity(info) || cs.state.Size != info.Size() || cs.modifiedNS != store.TimeToUnixNano(info.ModTime()) {
				canContinue = false
				break
			}
		}
	}

	if canContinue {
		red = prevRed.cloneForAppend()
		red.files = slices.Clone(member.files)
		if len(member.files) > len(prevRed.files) {
			*allContinued = false
		}
	} else {
		red = newConvReducer(member.convID, member.files)
		*allContinued = false
		rewritten = prevRed != nil
	}

	for i, path := range member.files {
		info := infos[i]
		fileID := transcriptFileID(path)
		modNS, idStr := store.TimeToUnixNano(info.ModTime()), scan.FileIdentity(info)
		cs := red.chunks[path]
		if *allContinued {
			ex, ok := storedByID[fileID]
			if cs == nil || !ok || ex.Revision < 1 || ex.Generation != cs.generation {
				*allContinued = false
			} else {
				baseRevs[fileID] = store.SourceBase{Generation: ex.Generation, Revision: ex.Revision}
			}
		}
		if cs != nil && cs.state.Identity == idStr && cs.state.Size == info.Size() && cs.modifiedNS == modNS {
			continue
		}

		changed = true
		priorState, priorOrd, baseGen := scan.JSONLState{}, 0, int64(1)
		if cs != nil {
			priorState, priorOrd, baseGen = cs.state, cs.ordinal, cs.generation
		} else if ex, ok := storedByID[fileID]; ok && ex.Generation > 0 {
			if ex.Identity == idStr && ex.Size == info.Size() && ex.ModifiedNS == modNS {
				baseGen = ex.Generation
			} else {
				baseGen = ex.Generation + 1
			}
		}

		fileRewritten := false
		res, err := sr.ReadStream(ctx, path, priorState, priorOrd, func(line scan.JSONLLine) error {
			if line.Ordinal == 1 && (priorOrd > 0 || priorState.Offset > 0) {
				fileRewritten = true
				baseGen++
				red.reset(member.files)
			}
			overwritten, ferr := red.Feed(fileID, baseGen, line)
			if overwritten {
				*allContinued = false
			}
			return ferr
		})
		if err != nil {
			(provider.ReadFailure{Path: path, Category: "read"}).Log(ctx, p.Agent())
			return nil, false, false, true, err.Error()
		}
		if fileRewritten || (res.Rewritten && priorState.Offset > 0) {
			if !fileRewritten {
				baseGen++
				red.reset(member.files)
			}
			rewritten = true
			*allContinued = false
			if i > 0 {
				return p.parseConvFiles(ctx, sr, member, nil, storedByID, allContinued, baseRevs)
			}
		}
		prevSkip := 0
		if cs != nil && !fileRewritten && !res.Rewritten {
			prevSkip = cs.skippedRecords
		}
		red.chunks[path] = &chunkState{
			path:           path,
			fileID:         fileID,
			generation:     baseGen,
			state:          res.Next,
			modifiedNS:     store.TimeToUnixNano(res.ModifiedAt),
			ordinal:        res.Ordinal,
			skippedRecords: prevSkip + res.SkippedRecords,
			parseError:     res.ParseError,
		}
	}
	return red, changed, rewritten, false, ""
}

func (p *Provider) assembleSession(
	plan *groupPlan,
	reducers map[string]*convReducer,
	dbByConv map[string]*convDBData,
	summaries map[string]summaryRow,
) *provider.Session {
	threads := make([]*provider.Thread, 0, len(plan.members))
	byID := make(map[string]*provider.Thread, len(plan.members))
	var rootPrompt, rootPreview string
	var sessionFirst, sessionLast time.Time
	var allRefs []store.SourceRef

	for _, m := range plan.members {
		red := reducers[m.convID]
		if red == nil {
			continue
		}
		isSub := m.convID != plan.rootID
		th, prompt, preview, firstAt, lastAt := red.buildThread(dbByConv[m.convID], isSub)
		if isSub {
			th.ParentNativeID = cmp.Or(m.parentID, plan.rootID)
			th.Name = cmp.Or(summaries[m.convID].AgentName, summaries[m.convID].Title, m.convID)
		} else {
			rootPrompt, rootPreview = prompt, preview
		}
		if !firstAt.IsZero() && (sessionFirst.IsZero() || firstAt.Before(sessionFirst)) {
			sessionFirst = firstAt
		}
		if lastAt.After(sessionLast) {
			sessionLast = lastAt
		}
		allRefs = append(allRefs, th.SourceRefs...)
		threads = append(threads, th)
		byID[m.convID] = th
	}
	rootThread := byID[plan.rootID]
	if rootThread == nil {
		return nil
	}
	hasMessages := false
	for _, th := range threads {
		if len(th.Inputs) > 0 || len(th.Turns) > 0 {
			hasMessages = true
			break
		}
	}
	if !hasMessages {
		return nil
	}

	for _, th := range threads {
		if th.NativeID == plan.rootID {
			continue
		}
		parent := byID[th.ParentNativeID]
		if parent == nil {
			parent = rootThread
		}
		anchorID, evidence := findSubagentAnchor(parent, th.NativeID, th.CreatedAt)
		if anchorID != "" {
			th.AnchorNativeID = anchorID
			th.Evidence = evidence
		} else {
			th.OrphanReason = provider.OrphanLinkMissing
		}
	}

	rootSum := summaries[plan.rootID]
	cwd := cmp.Or(resolveSummaryCWD(summaries, plan.rootID), readMetaCWD(plan.rootDir, plan.rootID))
	title := provider.FitText(cmp.Or(rootSum.Title, rootSum.Preview, rootPrompt), 200)
	if sessionLast.IsZero() {
		sessionLast = rootSum.LastMod
	}
	if sessionFirst.IsZero() {
		sessionFirst = sessionLast
	}

	return &provider.Session{
		SourceRefs: allRefs,
		Agent:      "agy",
		NativeID:   plan.rootID,
		CWD:        cwd,
		Title:      title,
		Content:    cmp.Or(rootPreview, provider.FitText(rootSum.Preview, provider.SessionContentBytes)),
		CreatedAt:  sessionFirst,
		UpdatedAt:  sessionLast,
		Threads:    threads,
	}
}

func findSubagentAnchor(parent *provider.Thread, childID string, childCreated time.Time) (string, string) {
	if parent == nil || len(parent.Turns) == 0 {
		return "", ""
	}
	for i := range parent.Turns {
		for _, b := range parent.Turns[i].Blocks {
			if b.Tool != nil && (strings.Contains(b.Tool.Output, childID) || strings.Contains(b.Tool.Arguments, childID)) {
				return parent.Turns[i].NativeID, provider.EvidenceSpawnResult
			}
		}
	}
	if !childCreated.IsZero() {
		best := ""
		for i := range parent.Turns {
			t := parent.Turns[i].StartedAt
			if t.IsZero() {
				t = parent.Turns[i].Time
			}
			if !t.IsZero() && !t.After(childCreated) {
				best = parent.Turns[i].NativeID
			}
		}
		if best != "" {
			return best, provider.EvidenceActivityStart
		}
	}
	return parent.Turns[0].NativeID, provider.EvidenceActivityStart
}

func computeGroupMetaStamp(plan *groupPlan, summaries map[string]summaryRow) string {
	parts := make([]string, 0, len(plan.members))
	for _, m := range plan.members {
		dbStamp, _ := convDBAndWALStamp(m.rootDir, m.convID)
		metaStamp, _ := convMetaStamp(m.rootDir, m.convID)
		cwd := resolveSummaryCWD(summaries, m.convID)
		parts = append(parts, m.convID+"="+summaries[m.convID].digest()+"|"+cwd+"|"+dbStamp+"|"+metaStamp)
	}
	sum := sha256.Sum256([]byte(strings.Join(parts, "||")))
	return hex.EncodeToString(sum[:])
}

func (p *Provider) checkUnchanged(
	ctx context.Context,
	groupFiles []string,
	storedByID map[string]store.SourceFile,
	expectedFP, expectedEmptyFP string,
	ownerIndexed bool,
	activeRefIDs, sortedCurrentIDs []string,
) (bool, bool) {
	if len(groupFiles) == 0 || len(storedByID) != len(groupFiles) {
		return false, false
	}
	if ownerIndexed && !slices.Equal(activeRefIDs, sortedCurrentIDs) {
		return false, false
	}
	for _, path := range groupFiles {
		ex, ok := storedByID[transcriptFileID(path)]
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
		if ownerIndexed {
			if ex.Fingerprint != expectedFP {
				return false, false
			}
		} else if ex.Fingerprint != expectedEmptyFP {
			return false, false
		}
	}
	return true, false
}
