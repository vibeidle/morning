package main

import (
	"bytes"
	"encoding/json/v2"
	"errors"
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

func checkPackagePolicy(root string) error {
	manifests, err := filepath.Glob(filepath.Join(root, "plugins", "*", "plugin.json"))
	if err != nil {
		return err
	}
	var names []string
	packages := map[string]bool{}
	for _, file := range manifests {
		if filepath.Base(filepath.Dir(file)) == "shared" {
			continue
		}
		data, err := os.ReadFile(file)
		if err != nil {
			return err
		}
		var manifest struct {
			Name  string         `json:"name"`
			Tools map[string]any `json:"tools"`
		}
		if err := json.Unmarshal(data, &manifest); err != nil {
			return err
		}
		if manifest.Name != "" {
			packages[manifest.Name] = true
			for name := range manifest.Tools {
				names = append(names, regexp.QuoteMeta(manifest.Name+"."+name))
			}
		}
	}
	if len(packages) == 0 && len(names) == 0 {
		return nil
	}
	slices.Sort(names)
	var methods *regexp.Regexp
	if len(names) > 0 {
		methods = regexp.MustCompile(`(?:^|[^a-zA-Z0-9_.-])(?:` + strings.Join(names, "|") + `)(?:$|[^a-zA-Z0-9_-])`)
	}
	var problems []error
	for _, directory := range []string{"internal/morning", "internal/script", "internal/desktop"} {
		err := filepath.WalkDir(filepath.Join(root, directory), func(file string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.IsDir() {
				if slices.Contains([]string{"testdata", "fixtures", "vendor", "node_modules"}, entry.Name()) {
					return fs.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(file, ".go") || strings.HasSuffix(file, "_test.go") {
				return nil
			}
			rel, err := filepath.Rel(root, file)
			if err != nil {
				return err
			}
			rel = filepath.ToSlash(rel)
			set := token.NewFileSet()
			code, err := parser.ParseFile(set, file, nil, parser.ParseComments|parser.SkipObjectResolution)
			if err != nil {
				return err
			}
			if ast.IsGenerated(code) {
				return nil
			}
			for _, decl := range code.Decls {
				if directory == "internal/desktop" && !desktopHostDeclaration(decl) {
					continue
				}
				ast.Inspect(decl, func(node ast.Node) bool {
					owner := ""
					switch expr := node.(type) {
					case *ast.BasicLit:
						if expr.Kind != token.STRING {
							break
						}
						value, err := strconv.Unquote(expr.Value)
						if err != nil {
							break
						}
						if packages[value] || methods != nil && methods.MatchString(value) {
							owner = "installed package declaration or package code"
						}
						for pkg := range packages {
							if strings.Contains(value, "/"+pkg+"/") || value == "/"+pkg || value == pkg+"." {
								owner = "package pool binding or package code"
							}
						}
					}
					if owner != "" {
						var expression bytes.Buffer
						_ = format.Node(&expression, set, node)
						problems = append(problems, fmt.Errorf("%s:%d: %s belongs to %s", rel, set.Position(node.Pos()).Line, expression.String(), owner))
					}
					return true
				})
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
	return errors.Join(problems...)
}

func desktopHostDeclaration(decl ast.Decl) bool {
	fn, ok := decl.(*ast.FuncDecl)
	if !ok {
		return false
	}
	name := strings.ToLower(fn.Name.Name)
	return strings.Contains(name, "dispatch") || strings.Contains(name, "uri") || strings.Contains(name, "link")
}
