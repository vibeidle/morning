package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"path"
	"slices"
	"sort"
	"strings"
)

// changeSet contains paths changed in one comparison; sources is only for displaying origin reasons.
// Package selection depends only on paths, which tests can construct directly to replay historical commits.
type changeSet struct {
	paths   []string
	sources map[string][]string
}

// graph is the current working tree's reverse dependency graph, containing only actual packages in this module.
// Packages and files use repository-relative slash paths rather than absolute filesystem paths,
// avoiding path handling differences across temporary clones, symlinks, and fixture directories.
type graph struct {
	module   string
	packages map[string]*graphPackage // import path -> package
	dirs     map[string]string        // repository-relative package directory -> import path
	files    map[string]graphFile     // repository-relative file -> owner
	reverse  map[string][]string      // import path -> dependent packages
}

// graphPackage describes an actual package in the graph.
type graphPackage struct {
	relDir   string   // Repository-relative directory; the root package is ".".
	deps     []string // Union of Imports, TestImports, and XTestImports.
	testDeps []string // Direct test file imports, used to select integration packages by dependency.
	prodDeps []string // Transitive production dependencies, excluding dependencies used only by tests.
	hasTests bool     // Whether internal or external test files exist.
}

// fileRole describes which compilation unit a file participates in.
type fileRole int

const (
	roleProduction fileRole = iota // Ordinary source file or embed input.
	roleTest                       // _test.go, test embeds, and package data files.
	roleOtherGOOS                  // Only active on other platforms, so the local graph cannot assign ownership.
)

// graphFile records a file's owning package and role.
type graphFile struct {
	pkg  string
	role fileRole
}

// goListPackage contains the go list -json fields used by test-runner.
type goListPackage struct {
	Dir        string
	ImportPath string
	ForTest    string
	Module     *struct {
		Path string
		Main bool
	}
	Imports         []string
	Deps            []string
	TestImports     []string
	XTestImports    []string
	GoFiles         []string
	CgoFiles        []string
	TestGoFiles     []string
	XTestGoFiles    []string
	IgnoredGoFiles  []string
	EmbedFiles      []string
	TestEmbedFiles  []string
	XTestEmbedFiles []string
}

// loadGraph builds the current working tree's graph and reverse edges with one go list -deps -test -json call.
func loadGraph(root string) (*graph, error) {
	raw, err := goList(root)
	if err != nil {
		return nil, err
	}
	listed, err := decodeGoList(raw)
	if err != nil {
		return nil, err
	}
	module, err := mainModule(listed)
	if err != nil {
		return nil, err
	}
	g := &graph{
		module:   module,
		packages: make(map[string]*graphPackage),
		dirs:     make(map[string]string),
		files:    make(map[string]graphFile),
		reverse:  make(map[string][]string),
	}
	for _, pkg := range listed {
		if !pkg.isRealPackage(module) {
			continue
		}
		rel, ok := relDir(module, pkg.ImportPath)
		if !ok {
			continue
		}
		g.packages[pkg.ImportPath] = &graphPackage{
			relDir:   rel,
			deps:     union(pkg.Imports, pkg.TestImports, pkg.XTestImports),
			hasTests: len(pkg.TestGoFiles)+len(pkg.XTestGoFiles) > 0,
			testDeps: union(pkg.TestImports, pkg.XTestImports),
			prodDeps: pkg.Deps,
		}
		if _, ok := g.dirs[rel]; !ok {
			g.dirs[rel] = pkg.ImportPath
		}
	}
	for importPath, pkg := range g.packages {
		for _, dep := range pkg.deps {
			if _, ok := g.packages[dep]; ok {
				g.reverse[dep] = append(g.reverse[dep], importPath)
			}
		}
	}
	for dep, dependents := range g.reverse {
		g.reverse[dep] = sortedUnique(dependents)
	}
	for _, pkg := range listed {
		if !pkg.isRealPackage(module) {
			continue
		}
		rel, ok := relDir(module, pkg.ImportPath)
		if !ok {
			continue
		}
		g.addFiles(rel, pkg.ImportPath, pkg.GoFiles, roleProduction)
		g.addFiles(rel, pkg.ImportPath, pkg.EmbedFiles, roleProduction)
		g.addFiles(rel, pkg.ImportPath, pkg.TestGoFiles, roleTest)
		g.addFiles(rel, pkg.ImportPath, pkg.XTestGoFiles, roleTest)
		g.addFiles(rel, pkg.ImportPath, pkg.TestEmbedFiles, roleTest)
		g.addFiles(rel, pkg.ImportPath, pkg.XTestEmbedFiles, roleTest)
		g.addFiles(rel, pkg.ImportPath, pkg.IgnoredGoFiles, roleOtherGOOS)
	}
	return g, nil
}

func (g *graph) addFiles(relDir, importPath string, names []string, role fileRole) {
	for _, name := range names {
		file := path.Join(relDir, name)
		if _, ok := g.files[file]; ok {
			continue
		}
		g.files[file] = graphFile{pkg: importPath, role: role}
	}
}

// goList reads only the current platform's package graph, not historical checkouts.
func goList(root string) ([]byte, error) {
	cmd := exec.Command("go", "list", "-deps", "-test", "-json", "./...")
	cmd.Dir = root
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		detail := strings.TrimSpace(stderr.String())
		if detail == "" {
			detail = err.Error()
		}
		return nil, fmt.Errorf("go list -deps -test -json ./...: %s", detail)
	}
	return stdout.Bytes(), nil
}

// decodeGoList decodes consecutive JSON objects rather than treating them as an array.
func decodeGoList(raw []byte) ([]*goListPackage, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	var listed []*goListPackage
	for {
		var pkg goListPackage
		err := decoder.Decode(&pkg)
		if errors.Is(err, io.EOF) {
			return listed, nil
		}
		if err != nil {
			return nil, fmt.Errorf("decode go list output: %w", err)
		}
		listed = append(listed, &pkg)
	}
}

// mainModule gets the main module path; absence means go list output is unusable.
func mainModule(listed []*goListPackage) (string, error) {
	for _, pkg := range listed {
		if pkg.Module != nil && pkg.Module.Main {
			return pkg.Module.Path, nil
		}
	}
	return "", errors.New("go list reported no package from the main module")
}

// isRealPackage excludes other modules' packages, test-augmented packages, and synthetic .test main programs.
func (pkg *goListPackage) isRealPackage(module string) bool {
	if pkg.Module == nil || !pkg.Module.Main || pkg.Module.Path != module {
		return false
	}
	if pkg.ForTest != "" || strings.HasSuffix(pkg.ImportPath, ".test") {
		return false
	}
	return true
}

// relDir converts this module's import paths to repository-relative directories.
func relDir(module, importPath string) (string, bool) {
	if importPath == module {
		return ".", true
	}
	rel, ok := strings.CutPrefix(importPath, module+"/")
	if !ok || rel == "" {
		return "", false
	}
	return rel, true
}

func (g *graph) importPath(rel string) string {
	if rel == "." {
		return g.module
	}
	return g.module + "/" + rel
}

// hasPackage reports whether a repository-relative directory corresponds to a package in the current graph.
func (g *graph) hasPackage(rel string) bool {
	_, ok := g.packages[g.importPath(rel)]
	return ok
}

// underPrefix expands a repository-relative prefix to actual packages in the current graph, for adding a subtree's actual packages.
func (g *graph) underPrefix(rel string) []string {
	var out []string
	for importPath, pkg := range g.packages {
		if pkg.relDir == rel || strings.HasPrefix(pkg.relDir, rel+"/") {
			out = append(out, importPath)
		}
	}
	return sortedUnique(out)
}

// reverseClosure computes transitive reverse dependencies for production changes and records the seed introducing each package.
func (g *graph) reverseClosure(seeds []string) ([]string, map[string]string) {
	origin := make(map[string]string, len(seeds))
	queue := make([]string, 0, len(seeds))
	for _, seed := range seeds {
		origin[seed] = seed
		queue = append(queue, seed)
	}
	for len(queue) > 0 {
		current := queue[0]
		queue = queue[1:]
		for _, dependent := range g.reverse[current] {
			if _, seen := origin[dependent]; seen {
				continue
			}
			origin[dependent] = origin[current]
			queue = append(queue, dependent)
		}
	}
	return sortedKeys(origin), origin
}

// pathClass is a changed path's classification during package selection.
type pathClass struct {
	pkg      string // Owning package; empty when the current graph cannot find an owner.
	testOnly bool   // Affects only this package's tests.
	platform bool   // Compiled only under other GOOS/GOARCH combinations.
	// lostPackage marks a Go path whose owning package is no longer in the current graph.
	// Lost ownership is independent of supplemental path rule matches: rules only indicate which consumers a path might affect,
	// but cannot prove which consumers a vanished package still has, so a conservative fallback is required immediately.
	lostPackage bool
}

// classify assigns a changed path to a package and role.
// Only explicit test inputs (_test.go, test embeds, testdata/**) count as test-local inputs;
// file ownership in the current graph comes from go list, with embed inputs treated as production inputs.
// Do not guess ownership for paths that are neither current build inputs nor documentation; callers apply rules or a conservative fallback.
func (g *graph) classify(file string) pathClass {
	if known, ok := g.files[file]; ok {
		return pathClass{pkg: known.pkg, testOnly: known.role == roleTest, platform: known.role == roleOtherGOOS}
	}
	if strings.HasPrefix(file, "scripts/") && manualOnly(file) {
		return pathClass{}
	}
	if pkg, ok := g.dirs[path.Dir(file)]; ok {
		switch {
		case strings.HasSuffix(file, "_test.go"):
			return pathClass{pkg: pkg, testOnly: true}
		case strings.HasSuffix(file, ".go"):
			// If the directory still has a package, added or deleted ordinary source files belong to it.
			return pathClass{pkg: pkg}
		case strings.HasSuffix(file, ".md"):
			// Documentation in a package directory is not compiled and is treated as test-local input.
			return pathClass{pkg: pkg, testOnly: true}
		}
		// Other non-Go files in a package directory are neither current embed inputs nor test data:
		// the current graph cannot prove which consumers read them, so they cannot default to test-local inputs.
		return pathClass{}
	}
	if pkg, ok := g.testdataOwner(file); ok {
		return pathClass{pkg: pkg, testOnly: true}
	}
	if strings.HasSuffix(file, ".go") {
		return pathClass{lostPackage: true}
	}
	return pathClass{}
}

// testdataOwner assigns testdata/** to the nearest ancestor directory with a Go package.
func (g *graph) testdataOwner(file string) (string, bool) {
	if !slices.Contains(strings.Split(path.Dir(file), "/"), "testdata") {
		return "", false
	}
	for dir := path.Dir(file); dir != "." && dir != "/"; dir = path.Dir(dir) {
		if pkg, ok := g.dirs[dir]; ok {
			return pkg, true
		}
	}
	if pkg, ok := g.dirs["."]; ok {
		return pkg, true
	}
	return "", false
}

// plan is one package selection result: Go packages, extra checks, and reasons.
type plan struct {
	baseRef   string
	mergeBase string
	module    string
	changed   []string
	sources   map[string][]string
	all       bool
	allWhy    string
	// incomplete means fallback to all packages because complete selection is impossible, such as unknown input, entire package deletion, or go list failure,
	// rather than a deliberate all-package path rule; the command uses this to exit nonzero.
	incomplete  bool
	packages    []string
	noTests     map[string]bool
	swagger     bool
	web         bool
	integration bool
	postgres    bool
	manual      bool
	// e2e lists browser E2E database variants in fixed sqlite, postgres order; empty means no E2E.
	// sqlite is the baseline; postgres is added only for database or sync path changes, with both using the same cases.
	e2e      []string
	pkgWhy   map[string]string
	checkWhy map[string]string
	reasons  []reason
}

// Browser E2E database variant names, also used as E2E_DATABASE values by scripts/web-e2e.sh.
const (
	e2eSQLite   = "sqlite"
	e2ePostgres = "postgres"
)

// reason is a displayable selection reason whose scope is all, check, pkg, or path.
type reason struct {
	scope   string
	subject string
	text    string
}

func newPlan(baseRef, mergeBase, module string, changes changeSet) *plan {
	p := &plan{
		baseRef:   baseRef,
		mergeBase: mergeBase,
		module:    module,
		changed:   sortedUnique(changes.paths),
		sources:   changes.sources,
		noTests:   make(map[string]bool),
		pkgWhy:    make(map[string]string),
		checkWhy:  make(map[string]string),
	}
	return p
}

// selectPlan computes a plan from changed paths; changeSet.paths uses repository-relative slash-separated paths.
func selectPlan(g *graph, changes changeSet, baseRef, mergeBase string) *plan {
	p := newPlan(baseRef, mergeBase, g.module, changes)
	production := make(map[string]string, len(p.changed))
	tests := make(map[string]string, len(p.changed))
	targets := make(map[string]string)

	for _, file := range p.changed {
		class := g.classify(file)
		switch {
		case class.platform:
			p.fallbackAll("path " + file + ": built only for another GOOS/GOARCH, the local graph cannot verify it")
		case class.lostPackage:
			p.fallbackAll("path " + file + ": it is a Go file whose package is gone from the current graph, so the dependents of the deleted package cannot be enumerated")
		case class.pkg != "" && class.testOnly:
			if _, ok := tests[class.pkg]; !ok {
				tests[class.pkg] = file
			}
		case class.pkg != "":
			if _, ok := production[class.pkg]; !ok {
				production[class.pkg] = file
			}
		}
		known := class.pkg != ""
		for _, rule := range pathRules {
			if !rule.match(file) {
				continue
			}
			known = true
			if rule.productionOnly && class.testOnly {
				continue
			}
			p.applyRule(g, file, rule, targets)
		}
		if !known {
			p.fallbackAll("path " + file + ": no package in the current graph owns it and no path rule covers it")
		}
	}

	// Register production seeds before test-only seeds: when a package has both production and test changes,
	// the main reason in the human-readable plan must come from production changes.
	for _, importPath := range sortedKeys(production) {
		p.notePackage(importPath, "production change in "+production[importPath])
	}
	for _, importPath := range sortedKeys(tests) {
		p.notePackage(importPath, "test-only change in "+tests[importPath])
	}

	closure, origin := g.reverseClosure(sortedKeys(production))
	for _, importPath := range closure {
		if _, isSeed := production[importPath]; isSeed {
			continue
		}
		p.notePackage(importPath, "depends on the production change in "+g.relative(origin[importPath]))
	}
	if slices.Contains(closure, g.importPath("internal/morning/http")) {
		p.requireCheck("swagger", "the production change reaches internal/morning/http, whose spec is generated from these packages")
		p.requireCheck("web", "the generated OpenAPI types feed the console")
		p.addTarget(g, targets, "internal/morning/docs", "generated OpenAPI documents")
		p.addTarget(g, targets, "internal/morning/http", "HTTP handlers reached by the change")
	}
	if slices.Contains(closure, g.importPath("cmd/morning")) {
		p.requireCheck("integration", "integration rebuilds cmd/morning at run time and talks to it over HTTP")
		p.addTarget(g, targets, "internal/morningcli/integration", "the change reaches the command that integration builds")
	}

	if p.all {
		p.packages = nil
		return p
	}
	selected := make(map[string]bool, len(closure)+len(tests)+len(targets))
	for _, importPath := range closure {
		selected[importPath] = true
	}
	for importPath := range tests {
		selected[importPath] = true
	}
	for importPath := range targets {
		selected[importPath] = true
	}
	p.packages = sortedKeys(selected)
	for _, importPath := range p.packages {
		p.noTests[importPath] = g.packages[importPath] != nil && !g.packages[importPath].hasTests
	}
	return p
}

// applyRule merges a path rule's effects into the plan.
func (p *plan) applyRule(g *graph, file string, rule pathRule, targets map[string]string) {
	why := "path " + file + ": " + rule.effect.why
	if rule.effect.all {
		p.allPackages(why)
		return
	}
	if rule.effect.swagger {
		p.requireCheck("swagger", why)
	}
	if rule.effect.web {
		p.requireCheck("web", why)
	}
	if rule.effect.integration {
		p.requireCheck("integration", why)
	}
	if rule.effect.postgres {
		p.postgres = true
		if !g.classify(file).testOnly {
			p.requireE2E(e2eSQLite, e2ePostgres)
		}
	}
	p.manual = p.manual || rule.effect.manual
	for _, rel := range rule.effect.packages {
		p.addTarget(g, targets, rel, why)
	}
	for _, rel := range rule.effect.prefixes {
		matches := g.underPrefix(rel)
		if len(matches) == 0 {
			p.fallbackAll("path " + file + ": path rule target " + rel + "/... matches no package in the current graph")
			return
		}
		for _, importPath := range matches {
			p.noteTarget(targets, importPath, why)
		}
	}
	p.addReason("path", file, why)
}

// addTarget adds a supplemental target package, conservatively falling back to all packages if the target has vanished from the current graph.
func (p *plan) addTarget(g *graph, targets map[string]string, rel, why string) {
	importPath := g.importPath(rel)
	if !g.hasPackage(rel) {
		p.fallbackAll("path rule target " + rel + " does not exist in the current package graph")
		return
	}
	p.noteTarget(targets, importPath, why)
}

func (p *plan) noteTarget(targets map[string]string, importPath, why string) {
	if _, ok := targets[importPath]; ok {
		return
	}
	targets[importPath] = why
	p.notePackage(importPath, why)
}

// fallbackAll selects all packages because complete selection is impossible; a conservative plan is available, but the result is incomplete.
func (p *plan) fallbackAll(why string) {
	p.incomplete = true
	p.allPackages(why)
}

// allPackages enables the all-packages flag and extra checks together.
func (p *plan) allPackages(why string) {
	p.all = true
	if p.allWhy == "" {
		p.allWhy = why
	} else {
		p.allWhy += "; " + why
	}
	p.addReason("all", "packages", why)
	p.requireCheck("swagger", "the plan runs every package in the module")
	p.requireCheck("web", "the plan runs every package in the module")
	p.requireCheck("integration", "the plan runs every package in the module")
	// Selecting all Go packages does not imply database path changes; path rules still determine PostgreSQL E2E.
	p.requireE2E(e2eSQLite)
}

// requireE2E registers a browser E2E database variant without duplicates and with fixed output order.
func (p *plan) requireE2E(variants ...string) {
	for _, variant := range variants {
		if !slices.Contains(p.e2e, variant) {
			p.e2e = append(p.e2e, variant)
		}
	}
	slices.SortFunc(p.e2e, func(a, b string) int { return e2eRank(a) - e2eRank(b) })
}

// e2eRank fixes variant display order: baseline SQLite first, additional PostgreSQL second.
func e2eRank(variant string) int {
	if variant == e2ePostgres {
		return 1
	}
	return 0
}

func (p *plan) requireCheck(name, why string) {
	switch name {
	case "swagger":
		p.swagger = true
	case "web":
		p.web = true
		// Console and API changes require at least baseline SQLite; only postgres rules add the PostgreSQL variant.
		p.requireE2E(e2eSQLite)
	case "integration":
		p.integration = true
	}
	if _, ok := p.checkWhy[name]; !ok {
		p.checkWhy[name] = why
	}
	p.addReason("check", name, why)
}

func (p *plan) notePackage(importPath, why string) {
	if _, ok := p.pkgWhy[importPath]; !ok {
		p.pkgWhy[importPath] = why
	}
	p.addReason("pkg", importPath, why)
}

// addReason deduplicates and removes control characters so -z records contain no extra tabs or newlines.
func (p *plan) addReason(scope, subject, text string) {
	text = strings.NewReplacer("\n", " ", "\r", " ", "\t", " ").Replace(text)
	for _, existing := range p.reasons {
		if existing.scope == scope && existing.subject == subject && existing.text == text {
			return
		}
	}
	p.reasons = append(p.reasons, reason{scope: scope, subject: subject, text: text})
}

// relative converts import paths to repository-relative paths for human-readable plans.
func (p *plan) relative(importPath string) string {
	if rel, ok := relDir(p.module, importPath); ok {
		return rel
	}
	return importPath
}

// relative lets selection reasons reference the dependency package.
func (g *graph) relative(importPath string) string {
	if rel, ok := relDir(g.module, importPath); ok {
		return rel
	}
	return importPath
}

func (p *plan) sortedReasons() []reason {
	out := append([]reason(nil), p.reasons...)
	sort.Slice(out, func(i, j int) bool {
		if out[i].scope != out[j].scope {
			return out[i].scope < out[j].scope
		}
		if out[i].subject != out[j].subject {
			return out[i].subject < out[j].subject
		}
		return out[i].text < out[j].text
	})
	return out
}

// collectChanges unions four sources: <base>...HEAD, staged, unstaged, and untracked changes.
func collectChanges(root, mergeBase string) (changeSet, error) {
	sources := []struct {
		name string
		args []string
	}{
		{"committed", []string{"diff", "--name-only", "-z", "--no-renames", mergeBase + "...HEAD"}},
		{"staged", []string{"diff", "--cached", "--name-only", "-z", "--no-renames"}},
		{"unstaged", []string{"diff", "--name-only", "-z", "--no-renames"}},
		{"untracked", []string{"ls-files", "--others", "--exclude-standard", "-z"}},
	}
	changes := changeSet{sources: make(map[string][]string)}
	for _, source := range sources {
		out, err := gitOutput(root, source.args...)
		if err != nil {
			return changeSet{}, fmt.Errorf("collect changed paths (%s): %w", source.name, err)
		}
		for _, file := range splitNUL(out) {
			changes.sources[file] = append(changes.sources[file], source.name)
		}
	}
	changes.paths = sortedKeys(changes.sources)
	return changes, nil
}

// splitNUL splits -z output on NUL without splitting spaces within paths.
func splitNUL(out []byte) []string {
	var files []string
	for field := range bytes.SplitSeq(out, []byte{0}) {
		if len(field) == 0 {
			continue
		}
		files = append(files, string(field))
	}
	return files
}

// gitRoot returns the current working tree root.
func gitRoot(dir string) (string, error) {
	out, err := gitOutput(dir, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", fmt.Errorf("not inside a Git work tree: %w", err)
	}
	root := strings.TrimSpace(string(out))
	if root == "" {
		return "", errors.New("git rev-parse --show-toplevel returned no path")
	}
	return root, nil
}

// gitMergeBase resolves the merge-base of base and HEAD without automatically fetching.
func gitMergeBase(root, base string) (string, error) {
	out, err := gitOutput(root, "merge-base", base, "HEAD")
	if err != nil {
		return "", err
	}
	sha := strings.TrimSpace(string(out))
	if sha == "" {
		return "", fmt.Errorf("no merge-base between %q and HEAD", base)
	}
	return sha, nil
}

func gitOutput(root string, args ...string) ([]byte, error) {
	fullArgs := append([]string{"-c", "core.fsmonitor=false", "-c", "core.untrackedcache=false"}, args...)
	cmd := exec.Command("git", fullArgs...)
	cmd.Dir = root
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		detail := strings.TrimSpace(stderr.String())
		if detail == "" {
			detail = err.Error()
		}
		return nil, fmt.Errorf("git %s: %s", strings.Join(args, " "), detail)
	}
	return stdout.Bytes(), nil
}

func sortedKeys[V any](items map[string]V) []string {
	out := make([]string, 0, len(items))
	for key := range items {
		out = append(out, key)
	}
	sort.Strings(out)
	return out
}

func sortedUnique(items []string) []string {
	seen := make(map[string]bool, len(items))
	out := make([]string, 0, len(items))
	for _, item := range items {
		if seen[item] {
			continue
		}
		seen[item] = true
		out = append(out, item)
	}
	sort.Strings(out)
	return out
}

func union(lists ...[]string) []string {
	var out []string
	for _, list := range lists {
		out = append(out, list...)
	}
	return sortedUnique(out)
}
