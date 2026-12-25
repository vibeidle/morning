package main

import (
	"encoding/json/v2"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// checkRuntimeFilePermissions enforces the world-readable runtime permission contract (0755/0644/0666)
// across production Go sources, allowing restrictive 0600/0700 modes only in the build-time release key tool.
func checkRuntimeFilePermissions(root string) error {
	var problems []error
	for _, dir := range []string{"cmd", "internal", "pkg"} {
		baseDir := filepath.Join(root, dir)
		if _, err := os.Stat(baseDir); err != nil {
			continue
		}
		err := filepath.WalkDir(baseDir, func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.IsDir() {
				if slices.Contains([]string{"testdata", "fixtures", "vendor", "node_modules"}, entry.Name()) {
					return fs.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			rel, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			rel = filepath.ToSlash(rel)
			if rel == "internal/update/release/main.go" ||
				strings.HasPrefix(rel, "internal/testutil/") ||
				strings.HasPrefix(rel, "pkg/database/databasetest/") ||
				strings.Contains(rel, "/querytest/") ||
				strings.Contains(rel, "/dbtest/") ||
				strings.Contains(rel, "/channeltest/") {
				return nil
			}
			fset := token.NewFileSet()
			file, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
			if err != nil {
				return err
			}
			if ast.IsGenerated(file) {
				return nil
			}
			ast.Inspect(file, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				var modeIdx int
				switch sel.Sel.Name {
				case "Mkdir", "MkdirAll", "Chmod", "Mkfifo":
					modeIdx = 1
				case "WriteFile", "OpenFile":
					modeIdx = 2
				default:
					return true
				}
				if len(call.Args) <= modeIdx {
					return true
				}
				lit, ok := call.Args[modeIdx].(*ast.BasicLit)
				if !ok || lit.Kind != token.INT {
					return true
				}
				mode, err := strconv.ParseUint(lit.Value, 0, 32)
				if err != nil {
					return true
				}
				if mode == 0o600 || mode == 0o700 {
					problems = append(problems, fmt.Errorf("%s:%d: restrictive runtime permission %s in %s; use 0644/0755 per runtime permission contract (0755 dirs, 0644 files, 0666 sockets)", rel, fset.Position(lit.Pos()).Line, lit.Value, sel.Sel.Name))
				}
				return true
			})
			return nil
		})
		if err != nil {
			return err
		}
	}
	return errors.Join(problems...)
}

// checkMorning20OpenAPIContract guards against regressions of removed 1.x view session routes and plugin permissions.
func checkMorning20OpenAPIContract(root string) error {
	raw, err := os.ReadFile(filepath.Join(root, applicationSpec))
	if err != nil {
		return err
	}
	var spec struct {
		Paths      map[string]any `json:"paths"`
		Components struct {
			Schemas map[string]struct {
				Properties map[string]any `json:"properties"`
			} `json:"schemas"`
		} `json:"components"`
	}
	if err := json.Unmarshal(raw, &spec); err != nil {
		return err
	}
	var problems []error
	for p := range spec.Paths {
		if strings.Contains(p, "/plugin-views") {
			problems = append(problems, fmt.Errorf("retired stateful plugin-views route %q must not reappear", p))
		}
	}
	if pluginResp, ok := spec.Components.Schemas["http.PluginResp"]; ok {
		for _, retired := range []string{"execution", "exec", "surfaces", "acceptedBindings"} {
			if _, exists := pluginResp.Properties[retired]; exists {
				problems = append(problems, fmt.Errorf("retired v1 field http.PluginResp.%s must not reappear", retired))
			}
		}
	}
	return errors.Join(problems...)
}
