package scan

import (
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/vibeidle/morning/internal/morningcli/wsl"
)

const (
	// ActiveInterval is the 2s hot-set polling interval.
	ActiveInterval = 2 * time.Second
	// DiscoveryInterval is the 30s full-tree Lstat sync interval (M12: no quiet-dir mtime skipping).
	DiscoveryInterval = 30 * time.Second
	// HotWindow defines the 15-minute recency window for the 2s hot polling set.
	HotWindow = 15 * time.Minute
)

type fileMeta struct {
	identity sourceIdentity
	modified time.Time
	size     int64
	mode     os.FileMode
	exists   bool
}

func metaOf(info os.FileInfo) fileMeta {
	if info == nil {
		return fileMeta{}
	}
	return fileMeta{
		identity: sourceIdentityOf(info),
		modified: info.ModTime(),
		size:     info.Size(),
		mode:     info.Mode(),
		exists:   true,
	}
}

func sameFileMeta(a, b fileMeta) bool {
	if !a.exists || !b.exists {
		return a.exists == b.exists
	}
	return a.identity.same(b.identity) && a.size == b.size && a.modified.Equal(b.modified) && a.mode == b.mode
}

// WatchFilter optionally narrows which subdirectories Watcher descends into and which regular files it records.
// Returning false from WatchDir prunes the entire directory subtree (fs.SkipDir) without recording or Lstat'ing its children.
// Returning false from WatchFile skips tracking that regular file.
// Returning true from PinHotDir keeps a watched directory in the 2s hot polling set even after HotWindow elapses,
// enabling fast new-child discovery without adding overlapping watch roots.
// Providers that do not implement WatchFilter watch all subdirectories and regular files.
type WatchFilter interface {
	WatchDir(root, dir string) bool
	WatchFile(root, file string) bool
	PinHotDir(root, dir string) bool
}

// Watcher implements dual-cadence change detection using pure Go stdlib os.ReadDir/WalkDir + Lstat (C1 + M12):
// - Sync() (every 30s): Lstats EVERY regular file across all roots (never skips quiet dirs by parent mtime).
// - PollHot() (every 2s): stats only the hot set (files modified in last 15 min + pinned DBs + watched dirs).
type Watcher struct {
	roots            func() []string
	now              func() time.Time
	filter           WatchFilter
	files            map[string]fileMeta
	dirs             map[string]fileMeta
	pinned           map[string]fileMeta
	hot              map[string]fileMeta
	observed         map[string]time.Time
	pendingReconcile bool
}

// NewWatcher creates a stdlib Watcher for a root-path provider function.
func NewWatcher(roots func() []string, now func() time.Time) *Watcher {
	if now == nil {
		now = time.Now
	}
	return &Watcher{
		roots:    roots,
		now:      now,
		files:    make(map[string]fileMeta),
		dirs:     make(map[string]fileMeta),
		pinned:   make(map[string]fileMeta),
		hot:      make(map[string]fileMeta),
		observed: make(map[string]time.Time),
	}
}

// WithFilter attaches an optional WatchFilter to prune irrelevant directory subtrees and files during Sync.
func (w *Watcher) WithFilter(filter WatchFilter) *Watcher {
	w.filter = filter
	return w
}

// TrackedPaths returns sorted snapshots of the directories and regular files currently tracked by Watcher.
func (w *Watcher) TrackedPaths() (dirs []string, files []string) {
	dirs = make([]string, 0, len(w.dirs))
	for p := range w.dirs {
		dirs = append(dirs, p)
	}
	slices.Sort(dirs)
	files = make([]string, 0, len(w.files))
	for p := range w.files {
		files = append(files, p)
	}
	slices.Sort(files)
	return dirs, files
}

// ConsumeReconcile reports and clears whether a previous Sync observed deleted files or removed directories
// requiring full-tree owner reconciliation (M6).
func (w *Watcher) ConsumeReconcile() bool {
	v := w.pendingReconcile
	w.pendingReconcile = false
	return v
}

// Sync performs a full stdlib walk + Lstat of all files (M12), returning whether anything changed and any dirty paths.
// Tolerates root symlinks while keeping logical root paths consistent (M6), never follows child directory symlinks,
// skips FIFOs/devices, and isolates unreadable dirs.
func (w *Watcher) Sync() (bool, []string) {
	allFiles := make(map[string]fileMeta, len(w.files))
	allDirs := make(map[string]fileMeta, len(w.dirs))
	pinned := make(map[string]fileMeta, len(w.pinned))
	hot := make(map[string]fileMeta, len(w.hot))
	now := w.now()
	cutoff := now.Add(-HotWindow)
	var dirty []string

	recordFile := func(path string, meta fileMeta) {
		allFiles[path] = meta
		prev, existed := w.files[path]
		if !existed || !sameFileMeta(prev, meta) {
			w.observed[path] = now
			dirty = append(dirty, path)
		}
		if !meta.modified.Before(cutoff) || !w.observed[path].Before(cutoff) {
			hot[path] = meta
		}
	}

	for _, root := range w.roots() {
		if root == "" {
			continue
		}
		root = filepath.Clean(root)
		info, err := os.Lstat(root)
		if wsl.IsUnavailableUNCError(root, err) {
			if prev, ok := w.dirs[root]; ok {
				allDirs[root] = prev
			}
			continue
		}
		if os.IsNotExist(err) {
			allDirs[root] = fileMeta{}
			hot[root] = fileMeta{}
			continue
		}
		if err != nil {
			allDirs[root] = fileMeta{}
			hot[root] = fileMeta{}
			continue
		}
		walkRoot := root
		if info.Mode()&os.ModeSymlink != 0 {
			targetInfo, statErr := os.Stat(root)
			if statErr != nil {
				continue
			}
			info = targetInfo
			if info.IsDir() {
				if resolved, evalErr := filepath.EvalSymlinks(root); evalErr == nil {
					walkRoot = filepath.Clean(resolved)
				}
			}
		}
		if info.Mode().IsRegular() {
			meta := metaOf(info)
			pinned[root] = meta
			hot[root] = meta
			recordFile(root, meta)
			wal := root + "-wal"
			walInfo, walErr := os.Lstat(wal)
			if walErr == nil && walInfo.Mode()&os.ModeSymlink != 0 {
				walInfo, walErr = os.Stat(wal)
			}
			var walMeta fileMeta
			if walErr == nil && walInfo != nil && walInfo.Mode().IsRegular() {
				walMeta = metaOf(walInfo)
			}
			pinned[wal] = walMeta
			hot[wal] = walMeta
			continue
		}
		if !info.IsDir() {
			continue
		}
		rootMeta := metaOf(info)
		allDirs[root] = rootMeta
		hot[root] = rootMeta

		_ = filepath.WalkDir(walkRoot, func(path string, entry fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				if entry != nil && entry.IsDir() {
					return fs.SkipDir
				}
				return nil
			}
			if path == walkRoot {
				return nil
			}
			logicalPath := path
			if walkRoot != root {
				if rel, relErr := filepath.Rel(walkRoot, path); relErr == nil && rel != "." {
					logicalPath = filepath.Join(root, rel)
				}
			}
			if w.filter != nil {
				if entry.IsDir() && !w.filter.WatchDir(root, logicalPath) {
					return fs.SkipDir
				}
				if entry.Type().IsRegular() && !w.filter.WatchFile(root, logicalPath) {
					return nil
				}
			}
			linfo, lerr := os.Lstat(path)
			if lerr != nil {
				return nil
			}
			if linfo.Mode()&os.ModeSymlink != 0 {
				tinfo, serr := os.Stat(path)
				if serr == nil && tinfo.Mode().IsRegular() {
					if w.filter == nil || w.filter.WatchFile(root, logicalPath) {
						recordFile(logicalPath, metaOf(tinfo))
					}
				}
				return nil
			}
			if linfo.IsDir() {
				if w.filter != nil && !w.filter.WatchDir(root, logicalPath) {
					return fs.SkipDir
				}
				dmeta := metaOf(linfo)
				allDirs[logicalPath] = dmeta
				if prev, ok := w.dirs[logicalPath]; !ok || !sameFileMeta(prev, dmeta) {
					w.observed[logicalPath] = now
				}
				pinnedHot := w.filter != nil && w.filter.PinHotDir(root, logicalPath)
				if pinnedHot || !dmeta.modified.Before(cutoff) || !w.observed[logicalPath].Before(cutoff) {
					hot[logicalPath] = dmeta
				}
				return nil
			}
			if linfo.Mode().IsRegular() {
				if w.filter == nil || w.filter.WatchFile(root, logicalPath) {
					recordFile(logicalPath, metaOf(linfo))
				}
			}
			return nil
		})
	}

	hadDeletions := false
	for path, prev := range w.files {
		if _, ok := allFiles[path]; !ok {
			if prev.exists {
				hadDeletions = true
			}
			dirty = append(dirty, path)
		}
	}
	for path, prev := range w.dirs {
		if next, ok := allDirs[path]; !ok || (prev.exists && !next.exists) {
			if prev.exists {
				hadDeletions = true
			}
		}
	}
	if hadDeletions {
		w.pendingReconcile = true
	}
	changed := len(dirty) > 0 || !sameMetaMap(w.dirs, allDirs) || !sameMetaMap(w.pinned, pinned)
	w.files, w.dirs, w.pinned, w.hot = allFiles, allDirs, pinned, hot
	for path, at := range w.observed {
		if at.Before(cutoff) {
			delete(w.observed, path)
		}
	}
	slices.Sort(dirty)
	dirty = slices.Compact(dirty)
	return changed, dirty
}

// PollHot checks only the 2s hot set (recent 15m files + pinned DBs + hot dirs).
// Returns ModeDiscovery if any watched directory, pinned root, or file disappearance occurred WITHOUT
// consuming/overwriting file snapshots so the subsequent Sync() sees all concurrent edits and deletions (M6).
func (w *Watcher) PollHot() (Mode, []string) {
	mode := Mode(0)
	var dirty []string
	updates := make(map[string]fileMeta)
	now := w.now()

	for path, prev := range w.hot {
		info, err := os.Stat(path)
		statErr := err != nil && (!os.IsNotExist(err) || wsl.IsUnavailableUNCError(path, err))
		next := metaOf(info)
		if statErr || !sameFileMeta(prev, next) {
			_, isDir := w.dirs[path]
			_, isPinned := w.pinned[path]
			pinnedTransition := isPinned && !strings.HasSuffix(path, "-wal") && prev.exists != next.exists
			fileDisappeared := !isDir && prev.exists && !next.exists
			if isDir || statErr || pinnedTransition || fileDisappeared {
				mode = ModeDiscovery
			} else {
				if mode == 0 {
					mode = ModeActive
				}
				dirty = append(dirty, path)
			}
			updates[path] = next
		}
	}
	if mode == ModeDiscovery {
		return ModeDiscovery, nil
	}
	if mode != ModeActive || len(dirty) == 0 {
		return 0, nil
	}
	for path, next := range updates {
		w.observed[path] = now
		w.hot[path] = next
		if _, isPinned := w.pinned[path]; isPinned {
			w.pinned[path] = next
		}
		if _, isFile := w.files[path]; isFile {
			w.files[path] = next
		}
	}
	slices.Sort(dirty)
	dirty = slices.Compact(dirty)
	return mode, dirty
}

func sameMetaMap(a, b map[string]fileMeta) bool {
	if len(a) != len(b) {
		return false
	}
	for k, va := range a {
		vb, ok := b[k]
		if !ok || !sameFileMeta(va, vb) {
			return false
		}
	}
	return true
}
