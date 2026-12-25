package plugin

import (
	"context"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"
	"sync"
	"unicode"

	"github.com/evanw/esbuild/pkg/api"

	"github.com/vibeidle/morning/internal/morning/model"
	runtime "github.com/vibeidle/morning/internal/script"
	"github.com/vibeidle/morning/pkg/errors"
)

type backendBundleResult struct {
	codes          map[string]string
	serverHandlers map[string]model.PluginUIServerHandler
	deps           map[string]bool
}

// bundleFunctions never delegates imports to the host filesystem or npm resolver.
func bundleFunctions(ctx context.Context, b model.PluginBundle) (map[string]string, error) {
	res, err := bundleBackend(ctx, b)
	return res.codes, err
}

// backendDependencyFiles returns the exact set of package-relative files used by backend scripts,
// hooks, ui.server, automation scripts/souls, skills, and templates (including all transitive esbuild-resolved imports).
func backendDependencyFiles(ctx context.Context, b model.PluginBundle) (map[string]bool, error) {
	res, err := bundleBackend(ctx, b)
	return res.deps, err
}

// hasStarExport performs a comment- and string-aware scan for `export *` statements in a JS/TS source file.
func hasStarExport(src string) bool {
	n := len(src)
	i := 0
	prevIdent := ""
	for i < n {
		c := src[i]
		if c == ' ' || c == '\t' || c == '\r' || c == '\n' {
			i++
			continue
		}
		if c == '/' && i+1 < n && src[i+1] == '/' {
			i += 2
			for i < n && src[i] != '\n' {
				i++
			}
			continue
		}
		if c == '/' && i+1 < n && src[i+1] == '*' {
			i += 2
			for i+1 < n && !(src[i] == '*' && src[i+1] == '/') {
				i++
			}
			i += 2
			continue
		}
		if c == '\'' || c == '"' || c == '`' {
			quote := c
			i++
			for i < n && src[i] != quote {
				if src[i] == '\\' && i+1 < n {
					i += 2
					continue
				}
				i++
			}
			if i < n {
				i++
			}
			prevIdent = ""
			continue
		}
		if c == '*' && prevIdent == "export" {
			return true
		}
		if unicode.IsLetter(rune(c)) || c == '_' || c == '$' {
			start := i
			i++
			for i < n && (unicode.IsLetter(rune(src[i])) || unicode.IsDigit(rune(src[i])) || src[i] == '_' || src[i] == '$') {
				i++
			}
			prevIdent = src[start:i]
			continue
		}
		prevIdent = ""
		i++
	}
	return false
}

func buildPackageJS(b model.PluginBundle, entry string, deps map[string]bool) (string, error) {
	var depsMu sync.Mutex
	result := api.Build(api.BuildOptions{
		EntryPoints:   []string{entry},
		Bundle:        true,
		Write:         false,
		Format:        api.FormatESModule,
		Platform:      api.PlatformNeutral,
		Target:        api.ES2022,
		LogLevel:      api.LogLevelSilent,
		LegalComments: api.LegalCommentsNone,
		Plugins: []api.Plugin{{Name: "package", Setup: func(build api.PluginBuild) {
			build.OnResolve(api.OnResolveOptions{Filter: ".*"}, func(a api.OnResolveArgs) (api.OnResolveResult, error) {
				name := a.Path
				if a.Kind != api.ResolveEntryPoint {
					if !strings.HasPrefix(name, "./") && !strings.HasPrefix(name, "../") {
						return api.OnResolveResult{}, fmt.Errorf("bare import is not supported: %s", name)
					}
					name = path.Join(path.Dir(a.Importer), name)
				}
				if !validPath(name) {
					return api.OnResolveResult{}, fmt.Errorf("import escapes package: %s", a.Path)
				}
				for _, candidate := range []string{name, name + ".ts", name + ".js", name + ".json", path.Join(name, "index.ts"), path.Join(name, "index.js")} {
					if _, ok := b.Files[candidate]; ok {
						depsMu.Lock()
						deps[candidate] = true
						depsMu.Unlock()
						return api.OnResolveResult{Path: candidate, Namespace: "package"}, nil
					}
				}
				return api.OnResolveResult{}, fmt.Errorf("missing package import: %s", a.Path)
			})
			build.OnLoad(api.OnLoadOptions{Filter: ".*", Namespace: "package"}, func(a api.OnLoadArgs) (api.OnLoadResult, error) {
				loader := api.LoaderJS
				switch path.Ext(a.Path) {
				case ".ts":
					loader = api.LoaderTS
				case ".json", ".data":
					loader = api.LoaderJSON
				}
				source := string(b.Files[a.Path])
				return api.OnLoadResult{Contents: &source, Loader: loader}, nil
			})
		}}},
	})
	if len(result.Errors) > 0 {
		return "", errors.ErrInvalidArgument.New("Cannot bundle " + entry + ": " + formatBackendEsbuildError(result.Errors[0]))
	}
	return string(result.OutputFiles[0].Contents), nil
}

func bundleBackend(ctx context.Context, b model.PluginBundle) (backendBundleResult, error) {
	res := backendBundleResult{
		codes: map[string]string{},
		deps:  map[string]bool{},
	}
	for _, sk := range b.Manifest.Skills {
		if sk.File != "" {
			res.deps[sk.File] = true
		}
	}
	for _, tpl := range b.Manifest.Templates {
		if tpl != "" {
			res.deps[tpl] = true
		}
	}
	defaultEntries := make([]string, 0, len(b.Manifest.Tools)+len(b.Manifest.Hooks))
	for _, name := range slices.Sorted(maps.Keys(b.Manifest.Tools)) {
		t := b.Manifest.Tools[name]
		if t.Script != "" {
			defaultEntries = append(defaultEntries, t.Script)
			res.deps[t.Script] = true
		}
	}
	for _, point := range slices.Sorted(maps.Keys(b.Manifest.Hooks)) {
		hook := b.Manifest.Hooks[point]
		if hook.Script != "" {
			defaultEntries = append(defaultEntries, hook.Script)
			res.deps[hook.Script] = true
		}
	}
	if b.Manifest.Automation != nil {
		for _, bot := range b.Manifest.Automation.Bots {
			if bot.Soul != "" {
				res.deps[bot.Soul] = true
			}
		}
		for _, rule := range b.Manifest.Automation.Rules {
			if rule.Action.Kind == "script" && rule.Action.Script != "" {
				defaultEntries = append(defaultEntries, rule.Action.Script)
				res.deps[rule.Action.Script] = true
			}
		}
	}
	for _, entry := range defaultEntries {
		if _, ok := res.codes[entry]; ok {
			continue
		}
		if err := ctx.Err(); err != nil {
			return res, err
		}
		code, err := buildPackageJS(b, entry, res.deps)
		if err != nil {
			return res, err
		}
		if err := runtime.ValidateSource(ctx, entry, code); err != nil {
			return res, err
		}
		res.codes[entry] = code
	}

	if b.Manifest.UI != nil && b.Manifest.UI.Server != nil && b.Manifest.UI.Server.Entry != "" {
		serverEntry := b.Manifest.UI.Server.Entry
		res.deps[serverEntry] = true
		if err := ctx.Err(); err != nil {
			return res, err
		}
		if hasStarExport(string(b.Files[serverEntry])) {
			return res, errors.ErrInvalidArgument.New(serverEntry + ": ui.server forbids export * re-exports; export handlers explicitly")
		}
		code, ok := res.codes[serverEntry]
		if !ok {
			var err error
			code, err = buildPackageJS(b, serverEntry, res.deps)
			if err != nil {
				return res, err
			}
			res.codes[serverEntry] = code
		}
		exports, err := runtime.ValidateServerSource(ctx, serverEntry, code)
		if err != nil {
			return res, err
		}
		handlers := make(map[string]model.PluginUIServerHandler, len(exports))
		for _, expName := range exports {
			if !ValidServerExportName(expName) {
				return res, errors.ErrInvalidArgument.New(serverEntry + ": Invalid ui.server export name: " + expName)
			}
			handlers[expName] = model.PluginUIServerHandler{}
		}
		for declaredName, meta := range b.Manifest.UI.Server.Handlers {
			if _, exists := handlers[declaredName]; !exists {
				return res, errors.ErrInvalidArgument.New("ui.server.handlers references undeclared export: " + declaredName)
			}
			handlers[declaredName] = meta
		}
		for _, act := range b.Manifest.UI.Actions {
			if act.Run != "" {
				if _, exists := handlers[act.Run]; !exists {
					return res, errors.ErrInvalidArgument.New("ui.actions run target not exported by ui.server: " + act.Run)
				}
			}
		}
		res.serverHandlers = handlers
	}
	return res, nil
}

func formatBackendEsbuildError(msg api.Message) string {
	if msg.Location != nil && msg.Location.Line > 0 {
		file := strings.TrimPrefix(msg.Location.File, "package:")
		if file != "" {
			return fmt.Sprintf("%s:%d:%d: %s", file, msg.Location.Line, msg.Location.Column+1, msg.Text)
		}
	}
	return msg.Text
}

func uiScriptLoader(filePath string) api.Loader {
	switch strings.ToLower(path.Ext(filePath)) {
	case ".ts":
		return api.LoaderTS
	case ".tsx":
		return api.LoaderTSX
	case ".jsx":
		return api.LoaderJSX
	case ".css":
		return api.LoaderCSS
	case ".json", ".data":
		return api.LoaderJSON
	case ".svg", ".png", ".jpg", ".jpeg", ".gif", ".webp", ".woff", ".woff2":
		return api.LoaderDataURL
	default:
		return api.LoaderJS
	}
}

// uiScriptDependencyFiles collects package-relative files transitively imported by a JS/TS/JSX/TSX UI entry.
func uiScriptDependencyFiles(b model.PluginBundle, entryPath string) map[string]bool {
	deps := map[string]bool{}
	var depsMu sync.Mutex
	result := api.Build(api.BuildOptions{
		EntryPoints:     []string{entryPath},
		Bundle:          true,
		Write:           false,
		Format:          api.FormatESModule,
		Platform:        api.PlatformBrowser,
		Target:          api.ES2022,
		JSX:             api.JSXAutomatic,
		JSXImportSource: "preact",
		LogLevel:        api.LogLevelSilent,
		Outdir:          "/out",
		Plugins: []api.Plugin{{Name: "ui-deps", Setup: func(build api.PluginBuild) {
			build.OnResolve(api.OnResolveOptions{Filter: ".*"}, func(a api.OnResolveArgs) (api.OnResolveResult, error) {
				if a.Kind == api.ResolveEntryPoint {
					depsMu.Lock()
					deps[entryPath] = true
					depsMu.Unlock()
					return api.OnResolveResult{Path: entryPath, Namespace: "package"}, nil
				}
				if !strings.HasPrefix(a.Path, "./") && !strings.HasPrefix(a.Path, "../") {
					return api.OnResolveResult{External: true}, nil
				}
				name := path.Join(path.Dir(a.Importer), a.Path)
				if !validPath(name) {
					return api.OnResolveResult{}, fmt.Errorf("import escapes package: %s", a.Path)
				}
				candidates := []string{
					name,
					name + ".ts",
					name + ".tsx",
					name + ".js",
					name + ".jsx",
					name + ".mjs",
					name + ".cjs",
					name + ".css",
					name + ".json",
					path.Join(name, "index.ts"),
					path.Join(name, "index.tsx"),
					path.Join(name, "index.js"),
					path.Join(name, "index.jsx"),
					path.Join(name, "index.mjs"),
				}
				for _, candidate := range candidates {
					if _, ok := b.Files[candidate]; ok {
						depsMu.Lock()
						deps[candidate] = true
						depsMu.Unlock()
						return api.OnResolveResult{Path: candidate, Namespace: "package"}, nil
					}
				}
				return api.OnResolveResult{}, fmt.Errorf("missing UI package import: %s", a.Path)
			})
			build.OnLoad(api.OnLoadOptions{Filter: ".*", Namespace: "package"}, func(a api.OnLoadArgs) (api.OnLoadResult, error) {
				source := string(b.Files[a.Path])
				return api.OnLoadResult{Contents: &source, Loader: uiScriptLoader(a.Path)}, nil
			})
		}}},
	})
	if len(result.Errors) > 0 {
		return nil
	}
	return deps
}
