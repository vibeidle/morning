// Package agy reads Antigravity (agy CLI, ACP, Desktop App Stable, and Orca-managed) local history
// as read-only data using a single unified reducer (C11), 4-tier transcript priority,
// zero-write SQLite protobuf supplements (M4/M9), and same-root single-source isolation (M8).
package agy

import (
	"cmp"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/vibeidle/morning/internal/morningcli/provider"
	"github.com/vibeidle/morning/internal/morningcli/scan"
	"github.com/vibeidle/morning/internal/morningcli/wsl"
)

// EnvRoots is the single environment variable override for Antigravity data roots (D5/C10),
// split by os.PathListSeparator.
const EnvRoots = "MORNING_ANTIGRAVITY_ROOTS"

// DefaultRoots resolves Antigravity data roots from MORNING_ANTIGRAVITY_ROOTS when set,
// or from the 4 verified default root families (CLI, ACP, Desktop App Stable, and Orca managed roots).
func DefaultRoots() []string {
	if raw := strings.TrimSpace(provider.EnvRoot([]string{EnvRoots}, nil)); raw != "" {
		return cleanRoots(filepath.SplitList(raw))
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return nil
	}
	roots := []string{
		filepath.Join(home, ".gemini", "antigravity-cli"),
		filepath.Join(home, ".gemini", "antigravity-acp"),
		filepath.Join(home, ".gemini", "antigravity"),
	}
	if orca := orcaUserDataDir(home); orca != "" {
		roots = append(roots,
			filepath.Join(orca, "antigravity-agy-chat", "antigravity-acp"),
			filepath.Join(orca, "antigravity-chat", "antigravity-acp"),
		)
		slotsDir := filepath.Join(orca, "agy-sessions")
		if entries, err := os.ReadDir(slotsDir); err == nil {
			var slots []string
			for _, e := range entries {
				if e.IsDir() && isHex32(e.Name()) {
					slots = append(slots, filepath.Join(slotsDir, e.Name()))
				}
			}
			slices.Sort(slots)
			roots = append(roots, slots...)
		}
	}
	return cleanRoots(roots)
}

// DefaultRoot returns the first existing configured/default Antigravity root, or the primary default root
// when none exists yet (for ProbeSource).
func DefaultRoot() string {
	roots := DefaultRoots()
	for _, r := range roots {
		if wsl.IsUNCPath(r) {
			continue
		}
		if info, err := os.Stat(r); err == nil && info.IsDir() {
			return r
		}
	}
	if len(roots) > 0 {
		return roots[0]
	}
	return ""
}

func orcaUserDataDir(home string) string {
	if home == "" {
		return ""
	}
	if runtime.GOOS == "darwin" {
		return filepath.Join(home, "Library", "Application Support", "orca")
	}
	if xdg := strings.TrimSpace(provider.EnvRoot([]string{"XDG_CONFIG_HOME"}, nil)); xdg != "" {
		return filepath.Join(xdg, "orca")
	}
	return filepath.Join(home, ".config", "orca")
}

func orcaSlotsParentDir() string {
	if strings.TrimSpace(provider.EnvRoot([]string{EnvRoots}, nil)) != "" {
		return ""
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ""
	}
	if orca := orcaUserDataDir(home); orca != "" {
		return filepath.Join(orca, "agy-sessions")
	}
	return ""
}

func cleanRoots(raw []string) []string {
	seen := make(map[string]bool, len(raw))
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		cleaned := filepath.Clean(item)
		if seen[cleaned] {
			continue
		}
		seen[cleaned] = true
		out = append(out, cleaned)
	}
	return out
}

func isHex32(name string) bool {
	if len(name) != 32 {
		return false
	}
	for i := range len(name) {
		c := name[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

func isSafeConvID(id string) bool {
	if id == "" || len(id) > 256 || id == "." || id == ".." {
		return false
	}
	return !strings.ContainsAny(id, `/\`)
}

// checkChildDir verifies with os.Lstat that path is an existing non-symlink directory (M6).
// Symlinks and non-directories return (false, nil) so discovery never follows child directory symlinks.
func checkChildDir(path string) (bool, error) {
	info, err := os.Lstat(path)
	if err != nil {
		if provider.IsNotExist(path, err) {
			return false, nil
		}
		return false, err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return false, nil
	}
	return true, nil
}

// filesHaveCompleteLine reports whether at least one file in files contains a non-whitespace
// newline-terminated line, using non-blocking regular-file opens (M4).
func filesHaveCompleteLine(files []string) (bool, error) {
	var buf [8192]byte
	for _, p := range files {
		f, err := scan.OpenRegularFile(p)
		if err != nil {
			return false, err
		}
		hasContent := false
		foundLine := false
		for {
			n, rerr := f.Read(buf[:])
			for i := range n {
				b := buf[i]
				if b == '\n' {
					if hasContent {
						foundLine = true
						break
					}
					continue
				}
				if b != ' ' && b != '\t' && b != '\r' {
					hasContent = true
				}
			}
			if foundLine {
				break
			}
			if rerr != nil {
				if rerr == io.EOF {
					break
				}
				_ = f.Close()
				return false, rerr
			}
		}
		_ = f.Close()
		if foundLine {
			return true, nil
		}
	}
	return false, nil
}

// discoverTranscriptFiles selects the highest-priority ready transcript source for one brain/<convID> directory:
//  1. .system_generated/logs/transcript_full.jsonl
//  2. .system_generated/logs/chunks/transcript_full/*.jsonl (natural numeric sort)
//  3. .system_generated/logs/transcript.jsonl
//  4. .system_generated/logs/chunks/transcript/*.jsonl (natural numeric sort)
//
// Child directories are verified with os.Lstat (never following symlinks, M6). If a higher-tier file only
// contains an incomplete half-line (no complete newline-terminated record), lower tiers are checked so an
// existing readable session is preserved until the higher-tier file has at least one complete record (M4).
func discoverTranscriptFiles(convDir string) (tier int, files []string, ready bool, blocked bool, blockErr string) {
	for _, dir := range []string{
		convDir,
		filepath.Join(convDir, ".system_generated"),
		filepath.Join(convDir, ".system_generated", "logs"),
	} {
		ok, err := checkChildDir(dir)
		if err != nil {
			return 0, nil, false, true, "Antigravity logs directory could not be read"
		}
		if !ok {
			return 0, nil, false, false, ""
		}
	}
	logsDir := filepath.Join(convDir, ".system_generated", "logs")

	checkMono := func(name string) (string, bool, bool, string) {
		p := filepath.Join(logsDir, name)
		info, err := os.Lstat(p)
		if provider.IsNotExist(p, err) {
			return "", false, false, ""
		}
		if err != nil {
			return "", false, true, "Antigravity transcript could not be inspected"
		}
		if info.Mode()&os.ModeSymlink != 0 {
			info, err = os.Stat(p)
			if err != nil {
				return "", false, true, "Antigravity transcript symlink could not be read"
			}
		}
		if !info.Mode().IsRegular() {
			return "", false, true, "Antigravity transcript is not a regular file"
		}
		return p, true, false, ""
	}

	checkChunks := func(kind string) ([]string, bool, string) {
		chunksRoot := filepath.Join(logsDir, "chunks")
		ok, err := checkChildDir(chunksRoot)
		if err != nil {
			return nil, true, "Antigravity transcript chunks directory could not be read"
		}
		if !ok {
			return nil, false, ""
		}
		dir := filepath.Join(chunksRoot, kind)
		ok, err = checkChildDir(dir)
		if err != nil {
			return nil, true, "Antigravity transcript chunks directory could not be read"
		}
		if !ok {
			return nil, false, ""
		}
		entries, err := os.ReadDir(dir)
		if provider.IsNotExist(dir, err) {
			return nil, false, ""
		}
		if err != nil {
			return nil, true, "Antigravity transcript chunks directory could not be read"
		}
		var names []string
		for _, e := range entries {
			name := e.Name()
			if len(name) <= len(".jsonl") || !strings.HasSuffix(strings.ToLower(name), ".jsonl") {
				continue
			}
			p := filepath.Join(dir, name)
			info, lerr := os.Lstat(p)
			if lerr != nil {
				return nil, true, "Antigravity transcript chunk could not be inspected"
			}
			if info.Mode()&os.ModeSymlink != 0 {
				info, lerr = os.Stat(p)
				if lerr != nil {
					return nil, true, "Antigravity transcript chunk symlink could not be read"
				}
			}
			if !info.Mode().IsRegular() {
				return nil, true, "Antigravity transcript chunk is not a regular file"
			}
			names = append(names, name)
		}
		if len(names) == 0 {
			return nil, false, ""
		}
		slices.SortFunc(names, compareNatural)
		out := make([]string, len(names))
		for i, name := range names {
			out[i] = filepath.Join(dir, name)
		}
		return out, false, ""
	}

	var fallbackTier int
	var fallbackFiles []string
	consider := func(t int, fs []string) (done bool, blk bool, berr string) {
		if len(fs) == 0 {
			return false, false, ""
		}
		complete, err := filesHaveCompleteLine(fs)
		if err != nil {
			return false, true, "One or more Antigravity transcripts could not be read"
		}
		if complete {
			return true, false, ""
		}
		if fallbackTier == 0 {
			fallbackTier, fallbackFiles = t, fs
		}
		return false, false, ""
	}

	if p, ok, blk, berr := checkMono("transcript_full.jsonl"); blk {
		return 0, nil, false, true, berr
	} else if ok {
		fs := []string{p}
		if done, blk, berr := consider(1, fs); blk {
			return 0, nil, false, true, berr
		} else if done {
			return 1, fs, true, false, ""
		}
	}
	if fs, blk, berr := checkChunks("transcript_full"); blk {
		return 0, nil, false, true, berr
	} else if len(fs) > 0 {
		if done, blk, berr := consider(2, fs); blk {
			return 0, nil, false, true, berr
		} else if done {
			return 2, fs, true, false, ""
		}
	}
	if p, ok, blk, berr := checkMono("transcript.jsonl"); blk {
		return 0, nil, false, true, berr
	} else if ok {
		fs := []string{p}
		if done, blk, berr := consider(3, fs); blk {
			return 0, nil, false, true, berr
		} else if done {
			return 3, fs, true, false, ""
		}
	}
	if fs, blk, berr := checkChunks("transcript"); blk {
		return 0, nil, false, true, berr
	} else if len(fs) > 0 {
		if done, blk, berr := consider(4, fs); blk {
			return 0, nil, false, true, berr
		} else if done {
			return 4, fs, true, false, ""
		}
	}
	if fallbackTier != 0 {
		return fallbackTier, fallbackFiles, false, false, ""
	}
	return 0, nil, false, false, ""
}

// compareNatural orders filenames with numeric runs compared by numeric value so chunk_2 < chunk_10.
func compareNatural(a, b string) int {
	ia, ib := 0, 0
	for ia < len(a) && ib < len(b) {
		da := a[ia] >= '0' && a[ia] <= '9'
		db := b[ib] >= '0' && b[ib] <= '9'
		if da && db {
			ea, eb := ia, ib
			for ea < len(a) && a[ea] >= '0' && a[ea] <= '9' {
				ea++
			}
			for eb < len(b) && b[eb] >= '0' && b[eb] <= '9' {
				eb++
			}
			na := strings.TrimLeft(a[ia:ea], "0")
			nb := strings.TrimLeft(b[ib:eb], "0")
			if c := cmp.Compare(len(na), len(nb)); c != 0 {
				return c
			}
			if c := strings.Compare(na, nb); c != 0 {
				return c
			}
			ia, ib = ea, eb
			continue
		}
		if a[ia] != b[ib] {
			return cmp.Compare(a[ia], b[ib])
		}
		ia++
		ib++
	}
	return cmp.Or(cmp.Compare(len(a)-ia, len(b)-ib), strings.Compare(a, b))
}
