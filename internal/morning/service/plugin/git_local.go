package plugin

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/plugin/scan"
	"github.com/vibeidle/morning/pkg/errors"
)

func gitExecutable() (string, bool) {
	p, err := exec.LookPath("git")
	if err != nil || p == "" {
		return "", false
	}
	return p, true
}

func gitCommandEnv() []string {
	baseEnv := make([]string, 0, len(os.Environ())+7)
	for _, entry := range os.Environ() {
		if strings.HasPrefix(entry, "GIT_") {
			continue
		}
		baseEnv = append(baseEnv, entry)
	}
	return append(baseEnv,
		"GIT_TERMINAL_PROMPT=0",
		"GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_CONFIG_SYSTEM=/dev/null",
		"GIT_AUTHOR_NAME=Morning",
		"GIT_AUTHOR_EMAIL=morning@local",
		"GIT_COMMITTER_NAME=Morning",
		"GIT_COMMITTER_EMAIL=morning@local",
	)
}

func runGit(ctx context.Context, gitBin, dir string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, gitBin, args...)
	cmd.Dir = dir
	cmd.Env = gitCommandEnv()
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return stdout.Bytes(), errors.ErrInternal.Wrap(err, "git "+strings.Join(args, " ")+": "+msg)
	}
	return stdout.Bytes(), nil
}

func runGitLiteral(ctx context.Context, gitBin, dir string, args ...string) ([]byte, error) {
	full := make([]string, 0, len(args)+1)
	full = append(full, "--literal-pathspecs")
	full = append(full, args...)
	return runGit(ctx, gitBin, dir, full...)
}

func hasGitDir(dir string) bool {
	info, err := os.Stat(filepath.Join(dir, ".git"))
	return err == nil && info.IsDir()
}

func gitIsTrackedPath(ctx context.Context, gitBin, dir, relPath string) bool {
	_, err := runGitLiteral(ctx, gitBin, dir, "ls-files", "--error-unmatch", "--", relPath)
	return err == nil
}

func ensureGitInfoExclude(dir, entry string) error {
	infoDir := filepath.Join(dir, ".git", "info")
	if err := os.MkdirAll(infoDir, 0755); err != nil {
		return err
	}
	excludePath := filepath.Join(infoDir, "exclude")
	existing, err := os.ReadFile(excludePath)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	for line := range strings.SplitSeq(string(existing), "\n") {
		if strings.TrimRight(line, "\r") == entry {
			return nil
		}
	}
	var buf bytes.Buffer
	buf.Write(existing)
	if len(existing) > 0 && existing[len(existing)-1] != '\n' {
		buf.WriteByte('\n')
	}
	buf.WriteString(entry)
	buf.WriteByte('\n')
	return os.WriteFile(excludePath, buf.Bytes(), 0644)
}

// gitInitAndCommit initializes a local git repository and creates the initial commit when git is installed.
// When git is not available on the host, it returns nil silently (Gap 1).
func gitInitAndCommit(ctx context.Context, dir string, b model.PluginBundle, message string) error {
	gitBin, ok := gitExecutable()
	if !ok {
		return nil
	}
	hadGit := hasGitDir(dir)
	cleanupOnErr := func(err error) error {
		if err != nil && !hadGit {
			_ = os.RemoveAll(filepath.Join(dir, ".git"))
		}
		return err
	}
	if !hadGit {
		if _, err := runGit(ctx, gitBin, dir, "init"); err != nil {
			return cleanupOnErr(err)
		}
	}
	if err := ensureGitInfoExclude(dir, dirMetaFileName); err != nil {
		return cleanupOnErr(err)
	}
	paths := make([]string, 0, len(b.Files)+1)
	paths = append(paths, "plugin.json")
	for _, p := range slices.Sorted(maps.Keys(b.Files)) {
		if !scan.IsIgnoredPackagePath(p) {
			paths = append(paths, p)
		}
	}
	addArgs := append([]string{"add", "--"}, paths...)
	if _, err := runGitLiteral(ctx, gitBin, dir, addArgs...); err != nil {
		return cleanupOnErr(err)
	}
	if strings.TrimSpace(message) == "" {
		message = "Initial plugin commit"
	}
	_, err := runGit(ctx, gitBin, dir, "commit", "-m", message, "--allow-empty")
	return cleanupOnErr(err)
}

// gitCommitChangedPaths incrementally commits only the literal non-ignored paths modified by an edit,
// preserving tracked ignored files (.gitignore) and unrelated user-staged index entries.
// When git is not installed or dir is not a git repo, it returns nil silently.
func gitCommitChangedPaths(ctx context.Context, dir string, newBundle model.PluginBundle, changedPaths []string, message string) error {
	gitBin, ok := gitExecutable()
	if !ok || !hasGitDir(dir) {
		return nil
	}
	commitPaths := make([]string, 0, len(changedPaths))
	newlyIntended := make([]string, 0)
	seen := map[string]bool{}
	for _, p := range changedPaths {
		if p == "" || seen[p] || scan.IsIgnoredPackagePath(p) {
			continue
		}
		seen[p] = true
		existsInNew := p == "plugin.json"
		if !existsInNew {
			_, existsInNew = newBundle.Files[p]
		}
		tracked := gitIsTrackedPath(ctx, gitBin, dir, p)
		if existsInNew {
			if !tracked {
				if _, err := runGitLiteral(ctx, gitBin, dir, "add", "-N", "--", p); err != nil {
					cleanupIntentAdd(dir, gitBin, newlyIntended)
					return err
				}
				newlyIntended = append(newlyIntended, p)
			}
			commitPaths = append(commitPaths, p)
		} else if tracked {
			commitPaths = append(commitPaths, p)
		}
	}
	if len(commitPaths) == 0 {
		return nil
	}
	statusArgs := append([]string{"status", "--porcelain", "--"}, commitPaths...)
	out, err := runGitLiteral(ctx, gitBin, dir, statusArgs...)
	if err != nil {
		cleanupIntentAdd(dir, gitBin, newlyIntended)
		return err
	}
	if len(bytes.TrimSpace(out)) == 0 {
		return nil
	}
	if strings.TrimSpace(message) == "" {
		message = "Update plugin"
	}
	commitArgs := append([]string{"commit", "--only", "-m", message, "--"}, commitPaths...)
	if _, err := runGitLiteral(ctx, gitBin, dir, commitArgs...); err != nil {
		cleanupIntentAdd(dir, gitBin, newlyIntended)
		return err
	}
	return nil
}

func cleanupIntentAdd(dir, gitBin string, paths []string) {
	if len(paths) == 0 {
		return
	}
	args := append([]string{"rm", "--cached", "--ignore-unmatch", "--"}, paths...)
	_, _ = runGitLiteral(context.Background(), gitBin, dir, args...)
}

// gitCanUndo reports whether dir is a git repository with at least two commits so HEAD~1 exists.
func gitCanUndo(ctx context.Context, dir string) bool {
	gitBin, ok := gitExecutable()
	if !ok || !hasGitDir(dir) {
		return false
	}
	out, err := runGit(ctx, gitBin, dir, "rev-list", "--count", "HEAD")
	if err != nil {
		return false
	}
	n, err := strconv.Atoi(strings.TrimSpace(string(out)))
	return err == nil && n >= 2
}

func gitRevParseHead(ctx context.Context, gitBin, dir string) (string, error) {
	out, err := runGit(ctx, gitBin, dir, "rev-parse", "HEAD")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

// gitShowFileAtRef returns the blob content of relPath at ref and whether the path existed in that commit.
func gitShowFileAtRef(ctx context.Context, gitBin, dir, ref, relPath string) ([]byte, bool, error) {
	lsOut, err := runGitLiteral(ctx, gitBin, dir, "ls-tree", "-z", ref, "--", relPath)
	if err != nil {
		return nil, false, err
	}
	if len(bytes.TrimSpace(lsOut)) == 0 {
		return nil, false, nil
	}
	data, err := runGit(ctx, gitBin, dir, "show", ref+":"+relPath)
	if err != nil {
		return nil, false, err
	}
	return data, true, nil
}

// gitShowIndexFile returns the staged blob content of relPath in the index and whether it is tracked in the index.
func gitShowIndexFile(ctx context.Context, gitBin, dir, relPath string) ([]byte, bool, error) {
	if !gitIsTrackedPath(ctx, gitBin, dir, relPath) {
		return nil, false, nil
	}
	data, err := runGit(ctx, gitBin, dir, "show", ":"+relPath)
	if err != nil {
		return nil, false, err
	}
	return data, true, nil
}

// gitLastCommitNonIgnoredPaths returns the sorted non-ignored paths modified, added, or deleted between HEAD~1 and HEAD.
func gitLastCommitNonIgnoredPaths(ctx context.Context, gitBin, dir string) ([]string, error) {
	out, err := runGit(ctx, gitBin, dir, "diff-tree", "--no-commit-id", "--name-only", "-r", "-z", "HEAD~1", "HEAD")
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var paths []string
	for raw := range bytes.SplitSeq(out, []byte{0}) {
		p := string(raw)
		if p == "" || seen[p] || scan.IsIgnoredPackagePath(p) {
			continue
		}
		if p != "plugin.json" && !validPath(p) {
			return nil, errors.ErrInvalidArgument.New("Invalid path in git history: " + p)
		}
		seen[p] = true
		paths = append(paths, p)
	}
	slices.Sort(paths)
	return paths, nil
}

func marshalManifestForDisk(m model.PluginManifest) ([]byte, error) {
	return json.Marshal(m, json.Deterministic(true))
}
