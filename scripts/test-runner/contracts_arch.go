package main

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

var stackCapturingErrorDefs = map[string]bool{
	"ErrInternal":         true,
	"ErrUnavailable":      true,
	"ErrUpstream":         true,
	"ErrDeadlineExceeded": true,
	"ErrUpstreamTimeout":  true,
}

var canonicalGORMTypes = map[string]bool{
	"text":    true,
	"boolean": true,
	"bigint":  true,
	"time":    true,
	"json":    true,
}

type legacyColumnKey struct {
	modelName string
	fieldName string
}

type legacyColumnSpec struct {
	columnName string
	gormType   string
}

// legacyPhysicalColumns locks the 9 coordinator-approved historical varchar/integer
// physical columns by exact (StructName, FieldName) -> (ColumnName, GormType).
var legacyPhysicalColumns = map[legacyColumnKey]legacyColumnSpec{
	{"APIKey", "Key"}:             {columnName: "key", gormType: "varchar(100)"},
	{"File", "ID"}:                {columnName: "id", gormType: "varchar(32)"},
	{"File", "ChannelID"}:         {columnName: "channel_id", gormType: "varchar(100)"},
	{"File", "Status"}:            {columnName: "status", gormType: "integer"},
	{"FileStorage", "FileID"}:     {columnName: "file_id", gormType: "varchar(32)"},
	{"Storage", "ID"}:             {columnName: "id", gormType: "varchar(64)"},
	{"Setting", "Key"}:            {columnName: "key", gormType: "varchar(100)"},
	{"Setting", "Description"}:    {columnName: "description", gormType: "varchar(500)"},
	{"WebhookCall", "StatusCode"}: {columnName: "status_code", gormType: "integer"},
}

func readModulePath(root string) (string, error) {
	f, err := os.Open(filepath.Join(root, "go.mod"))
	if err != nil {
		return "", err
	}
	defer f.Close()
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if rest, ok := strings.CutPrefix(line, "module "); ok {
			if mod := strings.Fields(rest); len(mod) > 0 {
				return strings.Trim(mod[0], `"`), nil
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return "", err
	}
	return "", fmt.Errorf("go.mod: missing module directive")
}

func isBuildIgnored(file *ast.File) bool {
	for _, group := range file.Comments {
		if group.Pos() > file.Package {
			break
		}
		for _, comment := range group.List {
			text := strings.TrimSpace(comment.Text)
			if text == "//go:build ignore" || text == "// +build ignore" {
				return true
			}
		}
	}
	return false
}

func walkArchGoFiles(root string, dirs []string, includeTests bool, mode parser.Mode, fn func(rel string, fset *token.FileSet, file *ast.File) error) error {
	for _, dir := range dirs {
		start := filepath.Join(root, filepath.FromSlash(dir))
		if _, err := os.Stat(start); os.IsNotExist(err) {
			continue
		} else if err != nil {
			return err
		}
		err := filepath.WalkDir(start, func(filePath string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			rel, err := filepath.Rel(root, filePath)
			if err != nil {
				return err
			}
			rel = filepath.ToSlash(rel)
			if entry.IsDir() {
				if rel == "web" || slices.Contains([]string{"testdata", "fixtures", "vendor", "node_modules", ".git"}, entry.Name()) {
					return fs.SkipDir
				}
				return nil
			}
			name := entry.Name()
			if !strings.HasSuffix(name, ".go") {
				return nil
			}
			if !includeTests && strings.HasSuffix(name, "_test.go") {
				return nil
			}
			fset := token.NewFileSet()
			parsed, err := parser.ParseFile(fset, filePath, nil, mode|parser.ParseComments|parser.SkipObjectResolution)
			if err != nil {
				return err
			}
			if ast.IsGenerated(parsed) || isBuildIgnored(parsed) {
				return nil
			}
			return fn(rel, fset, parsed)
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// checkServicePeerImports enforces C-DEP-05: internal/morning/service/<A>/** must not import
// any peer service/<B> (<B> != <A>), while still permitting imports of own subpackages.
func checkServicePeerImports(root string) error {
	modulePath, err := readModulePath(root)
	if err != nil {
		return err
	}
	serviceImportPrefix := modulePath + "/internal/morning/service/"
	var problems []error
	err = walkArchGoFiles(root, []string{"internal/morning/service"}, false, parser.ImportsOnly, func(rel string, fset *token.FileSet, file *ast.File) error {
		rest, ok := strings.CutPrefix(rel, "internal/morning/service/")
		if !ok {
			return nil
		}
		domain, _, hasSlash := strings.Cut(rest, "/")
		if !hasSlash || domain == "" {
			return nil
		}
		for _, imp := range file.Imports {
			target, err := strconv.Unquote(imp.Path.Value)
			if err != nil {
				continue
			}
			targetRest, ok := strings.CutPrefix(target, serviceImportPrefix)
			if !ok {
				continue
			}
			targetDomain, _, _ := strings.Cut(targetRest, "/")
			if targetDomain != "" && targetDomain != domain {
				problems = append(problems, fmt.Errorf("%s:%d: service/%s must not import peer service/%s (%s) (C-DEP-05)", rel, fset.Position(imp.Pos()).Line, domain, targetDomain, target))
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	return errors.Join(problems...)
}

// checkNoOrphanFoundationPackages verifies that every pkg/* and internal/base/* package
// is reachable from cmd/morning or pkg/channel/... in the production import graph
// (test-harness packages importing "testing" must be imported by at least one test file).
func checkNoOrphanFoundationPackages(root string) error {
	modulePath, err := readModulePath(root)
	if err != nil {
		return err
	}
	modPrefix := modulePath + "/"
	prodPkgs := map[string]bool{}
	pkgFile := map[string]string{}
	prodImports := map[string]map[string]bool{}
	importsTesting := map[string]bool{}
	testImporters := map[string]bool{}

	err = walkArchGoFiles(root, []string{"cmd", "internal", "pkg", "plugins"}, true, parser.ImportsOnly, func(rel string, _ *token.FileSet, file *ast.File) error {
		dir := path.Dir(rel)
		if dir == "." {
			return nil
		}
		pkgPath := modPrefix + dir
		isTest := strings.HasSuffix(rel, "_test.go")
		if !isTest {
			prodPkgs[pkgPath] = true
			if prev, exists := pkgFile[pkgPath]; !exists || rel < prev {
				pkgFile[pkgPath] = rel
			}
			if prodImports[pkgPath] == nil {
				prodImports[pkgPath] = map[string]bool{}
			}
		}
		for _, imp := range file.Imports {
			target, err := strconv.Unquote(imp.Path.Value)
			if err != nil {
				continue
			}
			if isTest {
				if strings.HasPrefix(target, modPrefix) {
					testImporters[target] = true
				}
				continue
			}
			if target == "testing" {
				importsTesting[pkgPath] = true
			}
			if strings.HasPrefix(target, modPrefix) {
				prodImports[pkgPath][target] = true
			}
		}
		return nil
	})
	if err != nil {
		return err
	}

	reachable := map[string]bool{}
	var queue []string
	enqueue := func(pkg string) {
		if !prodPkgs[pkg] || reachable[pkg] {
			return
		}
		reachable[pkg] = true
		queue = append(queue, pkg)
	}
	enqueue(modPrefix + "cmd/morning")
	channelRoot := modPrefix + "pkg/channel"
	for pkg := range prodPkgs {
		if pkg == channelRoot || strings.HasPrefix(pkg, channelRoot+"/") {
			enqueue(pkg)
		}
	}
	for len(queue) > 0 {
		curr := queue[0]
		queue = queue[1:]
		for next := range prodImports[curr] {
			enqueue(next)
		}
	}

	var pkgs []string
	for pkg := range prodPkgs {
		if strings.HasPrefix(pkg, modPrefix+"pkg/") || strings.HasPrefix(pkg, modPrefix+"internal/base/") {
			pkgs = append(pkgs, pkg)
		}
	}
	slices.Sort(pkgs)

	var problems []error
	for _, pkg := range pkgs {
		if reachable[pkg] {
			continue
		}
		if importsTesting[pkg] && testImporters[pkg] {
			continue
		}
		relPkg := strings.TrimPrefix(pkg, modPrefix)
		problems = append(problems, fmt.Errorf("%s:1: orphan foundation package %s is unreachable from cmd/morning or pkg/channel", pkgFile[pkg], relPkg))
	}
	return errors.Join(problems...)
}

func unwrapParens(expr ast.Expr) ast.Expr {
	for {
		p, ok := expr.(*ast.ParenExpr)
		if !ok {
			return expr
		}
		expr = p.X
	}
}

// checkNoPackageLevelErrorConstructors enforces C-ERR-04 / C-ERR-13:
// internal/** and scripts/upgrade/** top-level var declarations (including immediately invoked
// closures) must not call any errors.Err*.New/Newf/Wrap; pkg/** top-level var declarations
// must not call stack-capturing definitions at init() time.
func checkNoPackageLevelErrorConstructors(root string) error {
	modulePath, err := readModulePath(root)
	if err != nil {
		return err
	}
	errorsImport := modulePath + "/pkg/errors"
	var problems []error
	err = walkArchGoFiles(root, []string{"internal", "pkg", "scripts/upgrade"}, false, 0, func(rel string, fset *token.FileSet, file *ast.File) error {
		aliases := map[string]bool{}
		for _, imp := range file.Imports {
			target, err := strconv.Unquote(imp.Path.Value)
			if err != nil || target != errorsImport {
				continue
			}
			if imp.Name == nil {
				aliases["errors"] = true
			} else if imp.Name.Name != "_" && imp.Name.Name != "." {
				aliases[imp.Name.Name] = true
			}
		}
		isErrorsPkg := path.Dir(rel) == "pkg/errors"
		if len(aliases) == 0 && !isErrorsPkg {
			return nil
		}
		forbidAll := !strings.HasPrefix(rel, "pkg/")
		for _, decl := range file.Decls {
			gen, ok := decl.(*ast.GenDecl)
			if !ok || gen.Tok != token.VAR {
				continue
			}
			for _, spec := range gen.Specs {
				vs, ok := spec.(*ast.ValueSpec)
				if !ok {
					continue
				}
				for _, val := range vs.Values {
					immediateFuncs := map[*ast.FuncLit]bool{}
					ast.Inspect(val, func(node ast.Node) bool {
						switch n := node.(type) {
						case *ast.CallExpr:
							if fnLit, ok := unwrapParens(n.Fun).(*ast.FuncLit); ok {
								immediateFuncs[fnLit] = true
							}
							sel, ok := n.Fun.(*ast.SelectorExpr)
							if !ok {
								return true
							}
							method := sel.Sel.Name
							if method != "New" && method != "Newf" && method != "Wrap" {
								return true
							}
							var defName string
							switch recv := sel.X.(type) {
							case *ast.SelectorExpr:
								if pkgID, ok := recv.X.(*ast.Ident); ok && aliases[pkgID.Name] && strings.HasPrefix(recv.Sel.Name, "Err") {
									defName = recv.Sel.Name
								}
							case *ast.Ident:
								if isErrorsPkg && strings.HasPrefix(recv.Name, "Err") {
									defName = recv.Name
								}
							}
							if defName == "" {
								return true
							}
							if forbidAll || stackCapturingErrorDefs[defName] {
								problems = append(problems, fmt.Errorf("%s:%d: package-level var must not call %s.%s (avoid init()-time error construction / fake stack; C-ERR-04 / C-ERR-13)", rel, fset.Position(n.Pos()).Line, defName, method))
							}
							return true
						case *ast.FuncLit:
							return immediateFuncs[n]
						}
						return true
					})
				}
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	return errors.Join(problems...)
}

// checkNoAnonymousStructEmbedding rejects anonymous embedded fields in internal/morning/model,
// channel wire models, exported HTTP/Channel wire envelopes and DTOs (internal/morning/http,
// internal/base/http, pkg/channel/http), and any *Req/*Resp/*Query DTOs.
func checkNoAnonymousStructEmbedding(root string) error {
	var problems []error
	var inspectStruct func(rel, owner string, fset *token.FileSet, st *ast.StructType)
	inspectStruct = func(rel, owner string, fset *token.FileSet, st *ast.StructType) {
		if st == nil || st.Fields == nil {
			return
		}
		for _, field := range st.Fields.List {
			if len(field.Names) == 0 {
				var buf bytes.Buffer
				_ = format.Node(&buf, fset, field.Type)
				problems = append(problems, fmt.Errorf("%s:%d: %s must not use anonymous struct embedding (%s)", rel, fset.Position(field.Pos()).Line, owner, buf.String()))
				continue
			}
			if nested, ok := field.Type.(*ast.StructType); ok {
				inspectStruct(rel, owner+"."+field.Names[0].Name, fset, nested)
			}
		}
	}

	err := walkArchGoFiles(root, []string{"internal", "pkg"}, false, 0, func(rel string, fset *token.FileSet, file *ast.File) error {
		inModel := strings.HasPrefix(rel, "internal/morning/model/") ||
			strings.HasPrefix(rel, "internal/base/channelclient/") ||
			strings.HasPrefix(rel, "pkg/channel/model/")
		inWireHTTP := strings.HasPrefix(rel, "internal/morning/http/") ||
			strings.HasPrefix(rel, "internal/base/http/") ||
			strings.HasPrefix(rel, "pkg/channel/http/")
		for _, decl := range file.Decls {
			gen, ok := decl.(*ast.GenDecl)
			if !ok || gen.Tok != token.TYPE {
				continue
			}
			for _, spec := range gen.Specs {
				ts, ok := spec.(*ast.TypeSpec)
				if !ok {
					continue
				}
				st, ok := ts.Type.(*ast.StructType)
				if !ok {
					continue
				}
				name := ts.Name.Name
				isWireDTO := strings.HasSuffix(name, "Req") || strings.HasSuffix(name, "Resp") || strings.HasSuffix(name, "Query")
				if inModel || (inWireHTTP && ts.Name.IsExported()) || isWireDTO {
					inspectStruct(rel, name, fset, st)
				}
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	return errors.Join(problems...)
}

// checkNoDialectInServices keeps physical SQL dialects encapsulated in internal/morning/db.
func checkNoDialectInServices(root string) error {
	var problems []error
	err := walkArchGoFiles(root, []string{"internal/morning/service"}, false, 0, func(rel string, fset *token.FileSet, file *ast.File) error {
		for _, decl := range file.Decls {
			if gen, ok := decl.(*ast.GenDecl); ok && gen.Tok == token.IMPORT {
				continue
			}
			ast.Inspect(decl, func(node ast.Node) bool {
				switch n := node.(type) {
				case *ast.BasicLit:
					if n.Kind != token.STRING {
						return true
					}
					val, err := strconv.Unquote(n.Value)
					if err != nil {
						return true
					}
					if val == "postgres" || val == "sqlite" {
						problems = append(problems, fmt.Errorf("%s:%d: service layer must not branch on SQL dialect literal %q", rel, fset.Position(n.Pos()).Line, val))
					}
				case *ast.Ident:
					switch n.Name {
					case "Dialector", "WorkspaceDialect", "WorkspaceDDL":
						problems = append(problems, fmt.Errorf("%s:%d: service layer must not reference SQL dialect symbol %s", rel, fset.Position(n.Pos()).Line, n.Name))
					}
				}
				return true
			})
		}
		return nil
	})
	if err != nil {
		return err
	}
	return errors.Join(problems...)
}

func isBareTimeNow(expr ast.Expr, timeAliases map[string]bool) bool {
	for {
		switch e := expr.(type) {
		case *ast.ParenExpr:
			expr = e.X
		case *ast.UnaryExpr:
			expr = e.X
		case *ast.CallExpr:
			sel, ok := e.Fun.(*ast.SelectorExpr)
			if !ok {
				return false
			}
			if pkg, ok := sel.X.(*ast.Ident); ok && timeAliases[pkg.Name] && sel.Sel.Name == "Now" {
				return true
			}
			expr = sel.X
		default:
			return false
		}
	}
}

type parsedModelStruct struct {
	rel  string
	fset *token.FileSet
	st   *ast.StructType
}

// checkPersistedModelTimeAndTags verifies:
//  1. Persisted model composite literals assigning CreatedAt/UpdatedAt wrap time.Now()
//     (under any import alias of stdlib "time") with sqltype.NormalizeTime.
//  2. Persisted models registered in internal/morning/db AutoMigrate declare json and
//     gorm:"column:...;type:..." tags (exempting integer autoIncrement primary keys only when
//     type: is omitted, requiring json tags on embedded container fields, rejecting unrecognized
//     AutoMigrate arguments, and allowlisting the 9 approved historical columns by exact 4-tuple).
func checkPersistedModelTimeAndTags(root string) error {
	modulePath, err := readModulePath(root)
	if err != nil {
		return err
	}
	modPrefix := modulePath + "/"
	morningModelPkg := modPrefix + "internal/morning/model"
	var problems []error

	migrated := map[string]bool{}
	dbDir := filepath.Join(root, "internal", "morning", "db")
	hasDBDir := false
	if info, statErr := os.Stat(dbDir); statErr == nil && info.IsDir() {
		hasDBDir = true
	}
	if hasDBDir {
		err = walkArchGoFiles(root, []string{"internal/morning/db"}, false, 0, func(rel string, fset *token.FileSet, file *ast.File) error {
			modelAliases := importAliasesFor(file, morningModelPkg, "model")
			for _, decl := range file.Decls {
				ast.Inspect(decl, func(node ast.Node) bool {
					call, ok := node.(*ast.CallExpr)
					if !ok {
						return true
					}
					sel, ok := call.Fun.(*ast.SelectorExpr)
					if !ok || sel.Sel.Name != "AutoMigrate" {
						return true
					}
					if len(call.Args) == 0 {
						problems = append(problems, fmt.Errorf("%s:%d: AutoMigrate call has no model arguments", rel, fset.Position(call.Pos()).Line))
						return true
					}
					start := 0
					if !isGORMDBChain(sel.X) && len(call.Args) >= 2 && isContextArg(call.Args[0]) {
						start = 1
					}
					for _, arg := range call.Args[start:] {
						if name := extractModelTypeName(arg, modelAliases); name != "" {
							migrated[name] = true
						} else {
							var buf bytes.Buffer
							_ = format.Node(&buf, fset, arg)
							problems = append(problems, fmt.Errorf("%s:%d: unrecognized AutoMigrate model argument %s", rel, fset.Position(arg.Pos()).Line, buf.String()))
						}
					}
					return true
				})
			}
			return nil
		})
		if err != nil {
			return err
		}
		if len(migrated) == 0 {
			problems = append(problems, fmt.Errorf("internal/morning/db: no models discovered in AutoMigrate calls"))
		}
	}

	persistedModels := map[string]map[string]bool{}
	addPersistedModel := func(pkgPath, name string) {
		if persistedModels[pkgPath] == nil {
			persistedModels[pkgPath] = map[string]bool{}
		}
		persistedModels[pkgPath][name] = true
	}
	for name := range migrated {
		addPersistedModel(morningModelPkg, name)
	}
	err = walkArchGoFiles(root, []string{"internal"}, false, 0, func(rel string, _ *token.FileSet, file *ast.File) error {
		pkgPath := modPrefix + path.Dir(rel)
		for _, decl := range file.Decls {
			gen, ok := decl.(*ast.GenDecl)
			if !ok || gen.Tok != token.TYPE {
				continue
			}
			for _, spec := range gen.Specs {
				ts, ok := spec.(*ast.TypeSpec)
				if !ok {
					continue
				}
				st, ok := ts.Type.(*ast.StructType)
				if !ok {
					continue
				}
				if hasPersistedGORMColumn(st) {
					addPersistedModel(pkgPath, ts.Name.Name)
				}
			}
		}
		return nil
	})
	if err != nil {
		return err
	}

	err = walkArchGoFiles(root, []string{"internal", "cmd", "scripts/upgrade"}, false, 0, func(rel string, fset *token.FileSet, file *ast.File) error {
		timeAliases := importAliasesFor(file, "time", "time")
		if len(timeAliases) == 0 {
			return nil
		}
		currPkg := modPrefix + path.Dir(rel)
		pkgAliases := moduleImportAliases(file, modPrefix)
		var inspectExpr func(expr ast.Expr, expectedPkg, expectedType string)
		inspectExpr = func(expr ast.Expr, expectedPkg, expectedType string) {
			if expr == nil {
				return
			}
			ast.Inspect(expr, func(node ast.Node) bool {
				lit, ok := node.(*ast.CompositeLit)
				if !ok {
					return true
				}
				var targetPkg, typeName string
				switch t := unwrapParens(lit.Type).(type) {
				case nil:
					targetPkg, typeName = expectedPkg, expectedType
				case *ast.ArrayType:
					elemPkg, elemName := resolveCompositeType(unwrapPointer(t.Elt), currPkg, pkgAliases)
					for _, elt := range lit.Elts {
						if kv, ok := elt.(*ast.KeyValueExpr); ok {
							inspectExpr(kv.Key, "", "")
							inspectExpr(kv.Value, elemPkg, elemName)
						} else {
							inspectExpr(elt, elemPkg, elemName)
						}
					}
					return false
				case *ast.MapType:
					valPkg, valName := resolveCompositeType(unwrapPointer(t.Value), currPkg, pkgAliases)
					for _, elt := range lit.Elts {
						if kv, ok := elt.(*ast.KeyValueExpr); ok {
							inspectExpr(kv.Key, "", "")
							inspectExpr(kv.Value, valPkg, valName)
						} else {
							inspectExpr(elt, valPkg, valName)
						}
					}
					return false
				default:
					targetPkg, typeName = resolveCompositeType(t, currPkg, pkgAliases)
				}
				if typeName != "" && persistedModels[targetPkg][typeName] {
					for _, elt := range lit.Elts {
						kv, ok := elt.(*ast.KeyValueExpr)
						if !ok {
							continue
						}
						key, ok := kv.Key.(*ast.Ident)
						if !ok || (key.Name != "CreatedAt" && key.Name != "UpdatedAt") {
							continue
						}
						if isBareTimeNow(kv.Value, timeAliases) {
							problems = append(problems, fmt.Errorf("%s:%d: %s.%s must wrap time.Now() with sqltype.NormalizeTime", rel, fset.Position(kv.Pos()).Line, typeName, key.Name))
						}
					}
				}
				for _, elt := range lit.Elts {
					if kv, ok := elt.(*ast.KeyValueExpr); ok {
						inspectExpr(kv.Key, "", "")
						inspectExpr(kv.Value, "", "")
					} else {
						inspectExpr(elt, "", "")
					}
				}
				return false
			})
		}
		for _, decl := range file.Decls {
			ast.Inspect(decl, func(node ast.Node) bool {
				lit, ok := node.(*ast.CompositeLit)
				if !ok {
					return true
				}
				inspectExpr(lit, "", "")
				return false
			})
		}
		return nil
	})
	if err != nil {
		return err
	}

	if len(migrated) > 0 {
		structs := map[string]parsedModelStruct{}
		err = walkArchGoFiles(root, []string{"internal/morning/model"}, false, 0, func(rel string, fset *token.FileSet, file *ast.File) error {
			for _, decl := range file.Decls {
				gen, ok := decl.(*ast.GenDecl)
				if !ok || gen.Tok != token.TYPE {
					continue
				}
				for _, spec := range gen.Specs {
					ts, ok := spec.(*ast.TypeSpec)
					if !ok {
						continue
					}
					st, ok := ts.Type.(*ast.StructType)
					if !ok {
						continue
					}
					structs[ts.Name.Name] = parsedModelStruct{rel: rel, fset: fset, st: st}
				}
			}
			return nil
		})
		if err != nil {
			return err
		}

		var modelNames []string
		for name := range migrated {
			modelNames = append(modelNames, name)
		}
		slices.Sort(modelNames)

		var validateStruct func(modelName string, visited map[string]bool)
		validateStruct = func(modelName string, visited map[string]bool) {
			if visited[modelName] {
				return
			}
			visited[modelName] = true
			ms, ok := structs[modelName]
			if !ok {
				problems = append(problems, fmt.Errorf("internal/morning/model: migrated model %s definition not found", modelName))
				return
			}
			for _, field := range ms.st.Fields.List {
				if len(field.Names) == 0 {
					continue
				}
				line := ms.fset.Position(field.Pos()).Line
				var tag reflect.StructTag
				if field.Tag != nil {
					if raw, err := strconv.Unquote(field.Tag.Value); err == nil {
						tag = reflect.StructTag(raw)
					}
				}
				gormTag := tag.Get("gorm")
				if gormTag == "-" {
					continue
				}
				parts := splitGORMTag(gormTag)
				if isEmbeddedGORM(parts) {
					for _, nameIdent := range field.Names {
						if nameIdent.IsExported() && tag.Get("json") == "" {
							problems = append(problems, fmt.Errorf("%s:%d: persisted embedded field %s.%s is missing a json tag", ms.rel, line, modelName, nameIdent.Name))
						}
					}
					if target := identTypeName(field.Type); target != "" {
						validateStruct(target, visited)
					}
					continue
				}
				for _, nameIdent := range field.Names {
					if !nameIdent.IsExported() {
						continue
					}
					fieldName := nameIdent.Name
					fullName := modelName + "." + fieldName
					if tag.Get("json") == "" {
						problems = append(problems, fmt.Errorf("%s:%d: persisted model field %s is missing a json tag", ms.rel, line, fullName))
					}
					if gormTag == "" {
						problems = append(problems, fmt.Errorf("%s:%d: persisted model field %s is missing a gorm tag", ms.rel, line, fullName))
						continue
					}
					var hasPrimaryKey, hasAutoInc bool
					var colName, colType string
					for _, part := range parts {
						switch {
						case strings.HasPrefix(part, "column:") && len(part) > len("column:"):
							colName = strings.TrimSpace(strings.TrimPrefix(part, "column:"))
						case strings.HasPrefix(part, "type:") && len(part) > len("type:"):
							colType = strings.TrimSpace(strings.TrimPrefix(part, "type:"))
						case part == "primaryKey":
							hasPrimaryKey = true
						case part == "autoIncrement" || part == "autoIncrement:true":
							hasAutoInc = true
						}
					}
					if colName == "" {
						problems = append(problems, fmt.Errorf("%s:%d: persisted model field %s gorm tag %q is missing column:<name>", ms.rel, line, fullName, gormTag))
					}
					if locked, isLegacy := legacyPhysicalColumns[legacyColumnKey{modelName, fieldName}]; isLegacy {
						if colName != locked.columnName || colType != locked.gormType {
							problems = append(problems, fmt.Errorf("%s:%d: locked legacy column %s must keep column:%s;type:%s (got column:%s;type:%s)", ms.rel, line, fullName, locked.columnName, locked.gormType, colName, colType))
						}
						continue
					}
					if hasPrimaryKey && hasAutoInc {
						if !isIntegerType(field.Type) {
							problems = append(problems, fmt.Errorf("%s:%d: autoIncrement primary key %s must use an integer Go type", ms.rel, line, fullName))
						}
						if colType != "" {
							problems = append(problems, fmt.Errorf("%s:%d: autoIncrement primary key %s must omit explicit gorm type: (got type:%s)", ms.rel, line, fullName, colType))
						}
						continue
					}
					if colType == "" {
						problems = append(problems, fmt.Errorf("%s:%d: persisted model field %s gorm tag %q is missing type:<canonical>", ms.rel, line, fullName, gormTag))
						continue
					}
					if !canonicalGORMTypes[colType] {
						problems = append(problems, fmt.Errorf("%s:%d: persisted model field %s (column %q) uses non-canonical gorm type %q (allowed: text, boolean, bigint, time, json)", ms.rel, line, fullName, colName, colType))
					}
				}
			}
		}

		for _, name := range modelNames {
			validateStruct(name, map[string]bool{})
		}
	}

	return errors.Join(problems...)
}

func importAliasesFor(file *ast.File, targetImport, defaultAlias string) map[string]bool {
	aliases := map[string]bool{}
	for _, imp := range file.Imports {
		target, err := strconv.Unquote(imp.Path.Value)
		if err != nil || target != targetImport {
			continue
		}
		if imp.Name == nil {
			aliases[defaultAlias] = true
		} else if imp.Name.Name != "_" && imp.Name.Name != "." {
			aliases[imp.Name.Name] = true
		}
	}
	return aliases
}

func moduleImportAliases(file *ast.File, modPrefix string) map[string]string {
	aliases := map[string]string{}
	for _, imp := range file.Imports {
		target, err := strconv.Unquote(imp.Path.Value)
		if err != nil || !strings.HasPrefix(target, modPrefix) {
			continue
		}
		if imp.Name == nil {
			aliases[path.Base(target)] = target
		} else if imp.Name.Name != "_" && imp.Name.Name != "." {
			aliases[imp.Name.Name] = target
		}
	}
	return aliases
}

func resolveCompositeType(expr ast.Expr, currPkg string, pkgAliases map[string]string) (string, string) {
	switch e := unwrapParens(expr).(type) {
	case *ast.Ident:
		return currPkg, e.Name
	case *ast.SelectorExpr:
		if pkgID, ok := e.X.(*ast.Ident); ok {
			if target, found := pkgAliases[pkgID.Name]; found {
				return target, e.Sel.Name
			}
		}
	}
	return "", ""
}

func hasPersistedGORMColumn(st *ast.StructType) bool {
	if st == nil || st.Fields == nil {
		return false
	}
	for _, field := range st.Fields.List {
		if field.Tag == nil {
			continue
		}
		raw, err := strconv.Unquote(field.Tag.Value)
		if err != nil {
			continue
		}
		gormTag := reflect.StructTag(raw).Get("gorm")
		if gormTag == "" || gormTag == "-" {
			continue
		}
		for _, part := range splitGORMTag(gormTag) {
			if strings.HasPrefix(part, "column:") && len(part) > len("column:") {
				return true
			}
		}
	}
	return false
}

func isIntegerType(expr ast.Expr) bool {
	id, ok := unwrapParens(expr).(*ast.Ident)
	if !ok {
		return false
	}
	switch id.Name {
	case "int", "int8", "int16", "int32", "int64", "uint", "uint8", "uint16", "uint32", "uint64":
		return true
	}
	return false
}

func extractModelTypeName(expr ast.Expr, modelAliases map[string]bool) string {
	switch e := unwrapParens(expr).(type) {
	case *ast.UnaryExpr:
		if e.Op == token.AND {
			return extractModelTypeName(e.X, modelAliases)
		}
	case *ast.CompositeLit:
		return extractModelSelector(e.Type, modelAliases)
	case *ast.CallExpr:
		if id, ok := unwrapParens(e.Fun).(*ast.Ident); ok && id.Name == "new" && len(e.Args) == 1 {
			if name := extractModelSelector(e.Args[0], modelAliases); name != "" {
				return name
			}
			return extractModelTypeName(e.Args[0], modelAliases)
		}
		if star, ok := unwrapParens(e.Fun).(*ast.StarExpr); ok && len(e.Args) == 1 {
			return extractModelSelector(star.X, modelAliases)
		}
	}
	return ""
}

func extractModelSelector(expr ast.Expr, modelAliases map[string]bool) string {
	sel, ok := unwrapParens(expr).(*ast.SelectorExpr)
	if !ok {
		return ""
	}
	if pkg, ok := sel.X.(*ast.Ident); ok && modelAliases[pkg.Name] {
		return sel.Sel.Name
	}
	return ""
}

func identTypeName(expr ast.Expr) string {
	switch e := expr.(type) {
	case *ast.Ident:
		return e.Name
	case *ast.StarExpr:
		return identTypeName(e.X)
	}
	return ""
}

func splitGORMTag(tag string) []string {
	var parts []string
	for part := range strings.SplitSeq(tag, ";") {
		if trimmed := strings.TrimSpace(part); trimmed != "" {
			parts = append(parts, trimmed)
		}
	}
	return parts
}

func isEmbeddedGORM(parts []string) bool {
	for _, part := range parts {
		if part == "embedded" || strings.HasPrefix(part, "embeddedPrefix:") {
			return true
		}
	}
	return false
}

// checkNoRawErrorLogField enforces C-ERR-11 by rejecting production .Str("error", ...)
// log field calls in favor of xlog.WithError (forbidigo with analyze-types:true cannot inspect call arguments).
func checkNoRawErrorLogField(root string) error {
	var problems []error
	err := walkArchGoFiles(root, []string{"cmd", "internal", "pkg", "plugins", "scripts/upgrade"}, false, 0, func(rel string, fset *token.FileSet, file *ast.File) error {
		for _, decl := range file.Decls {
			ast.Inspect(decl, func(node ast.Node) bool {
				call, ok := node.(*ast.CallExpr)
				if !ok || len(call.Args) != 2 {
					return true
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				if !ok || sel.Sel.Name != "Str" {
					return true
				}
				lit, ok := call.Args[0].(*ast.BasicLit)
				if !ok || lit.Kind != token.STRING {
					return true
				}
				key, err := strconv.Unquote(lit.Value)
				if err != nil || key != "error" {
					return true
				}
				problems = append(problems, fmt.Errorf("%s:%d: use xlog.WithError(event, err) instead of .Str(\"error\", ...) (C-ERR-11)", rel, fset.Position(call.Pos()).Line))
				return true
			})
		}
		return nil
	})
	if err != nil {
		return err
	}
	return errors.Join(problems...)
}

func unwrapPointer(expr ast.Expr) ast.Expr {
	for {
		expr = unwrapParens(expr)
		star, ok := expr.(*ast.StarExpr)
		if !ok {
			return expr
		}
		expr = star.X
	}
}

func isGORMDBChain(expr ast.Expr) bool {
	call, ok := unwrapParens(expr).(*ast.CallExpr)
	if !ok {
		return false
	}
	sel, ok := unwrapParens(call.Fun).(*ast.SelectorExpr)
	if !ok {
		return false
	}
	switch sel.Sel.Name {
	case "WithContext", "Write", "Read", "Session", "Begin", "Debug", "Unscoped":
		return true
	}
	return false
}

func isContextArg(expr ast.Expr) bool {
	switch e := unwrapParens(expr).(type) {
	case *ast.Ident:
		return e.Name == "ctx" || strings.HasSuffix(e.Name, "Ctx") || strings.HasSuffix(e.Name, "Context")
	case *ast.CallExpr:
		sel, ok := unwrapParens(e.Fun).(*ast.SelectorExpr)
		if !ok {
			return false
		}
		if pkg, ok := sel.X.(*ast.Ident); ok && pkg.Name == "context" {
			return true
		}
		return sel.Sel.Name == "Context" || sel.Sel.Name == "Ctx"
	}
	return false
}

func checkUpgradeEnvCalls(root string) error {
	var problems []error
	err := walkArchGoFiles(root, []string{"scripts/upgrade"}, false, 0, func(rel string, fset *token.FileSet, file *ast.File) error {
		osAliases := importAliasesFor(file, "os", "os")
		if len(osAliases) == 0 {
			return nil
		}
		for _, decl := range file.Decls {
			ast.Inspect(decl, func(node ast.Node) bool {
				call, ok := node.(*ast.CallExpr)
				if !ok {
					return true
				}
				sel, ok := unwrapParens(call.Fun).(*ast.SelectorExpr)
				if !ok {
					return true
				}
				pkg, ok := sel.X.(*ast.Ident)
				if !ok || !osAliases[pkg.Name] {
					return true
				}
				if sel.Sel.Name != "Getenv" && sel.Sel.Name != "LookupEnv" {
					return true
				}
				if sel.Sel.Name == "Getenv" && len(call.Args) == 1 && isApprovedUpgradeEnvField(call.Args[0]) {
					return true
				}
				var buf bytes.Buffer
				_ = format.Node(&buf, fset, call)
				problems = append(problems, fmt.Errorf("%s:%d: unapproved environment call %s in scripts/upgrade", rel, fset.Position(call.Pos()).Line, buf.String()))
				return true
			})
		}
		return nil
	})
	if err != nil {
		return err
	}
	return errors.Join(problems...)
}

func isApprovedUpgradeEnvField(expr ast.Expr) bool {
	sel, ok := unwrapParens(expr).(*ast.SelectorExpr)
	if !ok {
		return false
	}
	switch sel.Sel.Name {
	case "PostgresEnv", "RestoreEnv", "AdminKeyEnv":
		return true
	}
	return false
}

// checkNoErrorTextComparison enforces C-ERR-04 by rejecting error text comparisons in production Go.
func checkNoErrorTextComparison(root string) error {
	var problems []error
	err := walkArchGoFiles(root, []string{"cmd", "internal", "pkg"}, false, 0, func(rel string, fset *token.FileSet, file *ast.File) error {
		if rel == "pkg/database/sqlite/error_translator.go" {
			return nil
		}
		stringsAliases := importAliasesFor(file, "strings", "strings")
		regexpAliases := importAliasesFor(file, "regexp", "regexp")
		for _, decl := range file.Decls {
			ast.Inspect(decl, func(node ast.Node) bool {
				switch n := node.(type) {
				case *ast.BinaryExpr:
					if (n.Op == token.EQL || n.Op == token.NEQ) && (isErrorStringCall(n.X) || isErrorStringCall(n.Y)) {
						problems = append(problems, fmt.Errorf("%s:%d: do not compare error text with %s; use errors.Is/AsType (C-ERR-04)", rel, fset.Position(n.Pos()).Line, n.Op))
					}
				case *ast.CallExpr:
					sel, ok := unwrapParens(n.Fun).(*ast.SelectorExpr)
					if !ok || !anyErrorStringArg(n.Args) {
						return true
					}
					if pkg, ok := unwrapParens(sel.X).(*ast.Ident); ok {
						if stringsAliases[pkg.Name] {
							switch sel.Sel.Name {
							case "Contains", "HasPrefix", "HasSuffix", "EqualFold":
								problems = append(problems, fmt.Errorf("%s:%d: do not inspect error text with %s.%s; use errors.Is/AsType (C-ERR-04)", rel, fset.Position(n.Pos()).Line, pkg.Name, sel.Sel.Name))
								return true
							}
						}
						if regexpAliases[pkg.Name] {
							problems = append(problems, fmt.Errorf("%s:%d: do not match error text with %s.%s; use errors.Is/AsType (C-ERR-04)", rel, fset.Position(n.Pos()).Line, pkg.Name, sel.Sel.Name))
							return true
						}
					}
					if strings.HasPrefix(sel.Sel.Name, "MatchString") || strings.HasPrefix(sel.Sel.Name, "FindString") {
						problems = append(problems, fmt.Errorf("%s:%d: do not match error text with .%s; use errors.Is/AsType (C-ERR-04)", rel, fset.Position(n.Pos()).Line, sel.Sel.Name))
					}
				}
				return true
			})
		}
		return nil
	})
	if err != nil {
		return err
	}
	return errors.Join(problems...)
}

func isErrorStringCall(expr ast.Expr) bool {
	call, ok := unwrapParens(expr).(*ast.CallExpr)
	if !ok || len(call.Args) != 0 {
		return false
	}
	sel, ok := unwrapParens(call.Fun).(*ast.SelectorExpr)
	return ok && sel.Sel.Name == "Error"
}

func anyErrorStringArg(args []ast.Expr) bool {
	return slices.ContainsFunc(args, isErrorStringCall)
}

// checkPackageNamingAndForbiddenDirs enforces C-NAME-01 (no underscores in prod package names)
// and C-ERR-02 (no internal/errors, internal/common, or internal/base/errors directories).
func checkPackageNamingAndForbiddenDirs(root string) error {
	var problems []error
	err := walkArchGoFiles(root, []string{"cmd", "internal", "pkg"}, false, parser.PackageClauseOnly, func(rel string, _ *token.FileSet, file *ast.File) error {
		if strings.Contains(file.Name.Name, "_") {
			problems = append(problems, fmt.Errorf("%s:1: production Go package name %q must not contain underscores (C-NAME-01)", rel, file.Name.Name))
		}
		return nil
	})
	if err != nil {
		return err
	}
	for _, forbidden := range []string{"internal/errors", "internal/common", "internal/base/errors"} {
		if _, statErr := os.Stat(filepath.Join(root, filepath.FromSlash(forbidden))); statErr == nil {
			problems = append(problems, fmt.Errorf("%s: forbidden package directory must not exist (C-ERR-02)", forbidden))
		} else if !os.IsNotExist(statErr) {
			return statErr
		}
	}
	return errors.Join(problems...)
}

// checkPackageDocComments requires every non-generated production package under cmd/, internal/,
// and pkg/ to have at least one file with a "// Package <name> " doc comment.
func checkPackageDocComments(root string) error {
	type pkgDocInfo struct {
		name      string
		firstFile string
		hasDoc    bool
	}
	dirs := map[string]*pkgDocInfo{}
	err := walkArchGoFiles(root, []string{"cmd", "internal", "pkg"}, false, parser.PackageClauseOnly, func(rel string, _ *token.FileSet, file *ast.File) error {
		dir := path.Dir(rel)
		info, ok := dirs[dir]
		if !ok {
			info = &pkgDocInfo{name: file.Name.Name, firstFile: rel}
			dirs[dir] = info
		} else if rel < info.firstFile {
			info.firstFile = rel
		}
		if file.Doc != nil && strings.HasPrefix(strings.TrimSpace(file.Doc.Text()), "Package "+file.Name.Name+" ") {
			info.hasDoc = true
		}
		return nil
	})
	if err != nil {
		return err
	}
	var sortedDirs []string
	for dir := range dirs {
		sortedDirs = append(sortedDirs, dir)
	}
	slices.Sort(sortedDirs)
	var problems []error
	for _, dir := range sortedDirs {
		info := dirs[dir]
		if !info.hasDoc {
			problems = append(problems, fmt.Errorf("%s:1: package %s in %s is missing a \"// Package %s ...\" doc comment", info.firstFile, info.name, dir, info.name))
		}
	}
	return errors.Join(problems...)
}

// rawDDLPersistedMorningModels lists persisted structs in internal/morning/model created by
// explicit SQL DDL (initBackupSubsessions) rather than GORM AutoMigrate.
var rawDDLPersistedMorningModels = map[string]bool{
	"Subsession": true,
}

// checkDatabaseInvariants enforces GORM model and transaction invariants:
// no soft-delete fields, no serializer tags or []byte JSON columns, explicit TableName() on all
// AutoMigrate models, no gorm tags on non-persisted internal/morning/model structs, no un-Selected
// struct-literal Updates in internal/**/db/**, and no root DB handle calls inside Transaction closures.
func checkDatabaseInvariants(root string) error {
	modulePath, err := readModulePath(root)
	if err != nil {
		return err
	}
	modPrefix := modulePath + "/"
	morningModelPkg := modPrefix + "internal/morning/model"
	var problems []error

	migratedByPkg := map[string]map[string]string{}
	addMigrated := func(pkgPath, name, loc string) {
		if migratedByPkg[pkgPath] == nil {
			migratedByPkg[pkgPath] = map[string]string{}
		}
		if _, exists := migratedByPkg[pkgPath][name]; !exists {
			migratedByPkg[pkgPath][name] = loc
		}
	}
	tableNamesByPkg := map[string]map[string]bool{}
	addTableName := func(pkgPath, name string) {
		if tableNamesByPkg[pkgPath] == nil {
			tableNamesByPkg[pkgPath] = map[string]bool{}
		}
		tableNamesByPkg[pkgPath][name] = true
	}
	morningStructs := map[string]parsedModelStruct{}

	err = walkArchGoFiles(root, []string{"internal"}, false, 0, func(rel string, fset *token.FileSet, file *ast.File) error {
		dir := path.Dir(rel)
		currPkg := modPrefix + dir
		pkgAliases := moduleImportAliases(file, modPrefix)
		isModelDir := dir == "model" || strings.HasSuffix(dir, "/model") || strings.Contains(dir, "/model/")
		isDBDir := dir == "db" || strings.HasSuffix(dir, "/db") || strings.Contains(dir, "/db/")

		for _, decl := range file.Decls {
			switch d := decl.(type) {
			case *ast.FuncDecl:
				if recvType := tableNameReceiver(d); recvType != "" {
					addTableName(currPkg, recvType)
				}
			case *ast.GenDecl:
				if d.Tok != token.TYPE {
					continue
				}
				for _, spec := range d.Specs {
					ts, ok := spec.(*ast.TypeSpec)
					if !ok {
						continue
					}
					st, ok := ts.Type.(*ast.StructType)
					if !ok {
						continue
					}
					if currPkg == morningModelPkg {
						morningStructs[ts.Name.Name] = parsedModelStruct{rel: rel, fset: fset, st: st}
					}
					if isModelDir {
						checkModelStructInvariants(rel, ts.Name.Name, fset, st, &problems)
					}
				}
			}
			ast.Inspect(decl, func(node ast.Node) bool {
				call, ok := node.(*ast.CallExpr)
				if !ok {
					return true
				}
				sel, ok := unwrapParens(call.Fun).(*ast.SelectorExpr)
				if !ok {
					return true
				}
				if sel.Sel.Name == "AutoMigrate" {
					start := 0
					if !isGORMDBChain(sel.X) && len(call.Args) >= 2 && isContextArg(call.Args[0]) {
						start = 1
					}
					for _, arg := range call.Args[start:] {
						if pkgPath, typeName := extractAutoMigrateTarget(arg, currPkg, pkgAliases); typeName != "" {
							addMigrated(pkgPath, typeName, fmt.Sprintf("%s:%d", rel, fset.Position(arg.Pos()).Line))
						}
					}
				}
				if isDBDir {
					if sel.Sel.Name == "Updates" && len(call.Args) == 1 && isLikelyStructUpdatesArg(call.Args[0]) && !chainContainsMethod(sel.X, "Select") {
						problems = append(problems, fmt.Errorf("%s:%d: .Updates() with struct argument requires explicit .Select(...) or map[string]any", rel, fset.Position(call.Pos()).Line))
					}
					if sel.Sel.Name == "Transaction" {
						for _, arg := range call.Args {
							if fnLit, ok := unwrapParens(arg).(*ast.FuncLit); ok {
								checkTransactionBody(rel, fset, fnLit, &problems)
							}
						}
					}
				}
				return true
			})
		}
		return nil
	})
	if err != nil {
		return err
	}

	var migratedPkgs []string
	for pkgPath := range migratedByPkg {
		migratedPkgs = append(migratedPkgs, pkgPath)
	}
	slices.Sort(migratedPkgs)
	for _, pkgPath := range migratedPkgs {
		var names []string
		for name := range migratedByPkg[pkgPath] {
			names = append(names, name)
		}
		slices.Sort(names)
		for _, name := range names {
			if !tableNamesByPkg[pkgPath][name] {
				problems = append(problems, fmt.Errorf("%s: AutoMigrate model %s.%s must declare an explicit TableName() string method", migratedByPkg[pkgPath][name], strings.TrimPrefix(pkgPath, modPrefix), name))
			}
		}
	}

	if len(morningStructs) > 0 && len(migratedByPkg[morningModelPkg]) > 0 {
		allowed := map[string]bool{}
		for name := range migratedByPkg[morningModelPkg] {
			allowed[name] = true
		}
		for name := range rawDDLPersistedMorningModels {
			allowed[name] = true
		}
		var expandEmbedded func(name string)
		expandEmbedded = func(name string) {
			ms, ok := morningStructs[name]
			if !ok || ms.st == nil || ms.st.Fields == nil {
				return
			}
			for _, field := range ms.st.Fields.List {
				if field.Tag == nil {
					continue
				}
				raw, err := strconv.Unquote(field.Tag.Value)
				if err != nil {
					continue
				}
				if isEmbeddedGORM(splitGORMTag(reflect.StructTag(raw).Get("gorm"))) {
					if target := identTypeName(field.Type); target != "" && !allowed[target] {
						allowed[target] = true
						expandEmbedded(target)
					}
				}
			}
		}
		var seeds []string
		for name := range allowed {
			seeds = append(seeds, name)
		}
		for _, name := range seeds {
			expandEmbedded(name)
		}

		var structNames []string
		for name := range morningStructs {
			structNames = append(structNames, name)
		}
		slices.Sort(structNames)
		for _, name := range structNames {
			if allowed[name] {
				continue
			}
			ms := morningStructs[name]
			if ms.st == nil || ms.st.Fields == nil {
				continue
			}
			for _, field := range ms.st.Fields.List {
				if field.Tag == nil {
					continue
				}
				raw, err := strconv.Unquote(field.Tag.Value)
				if err != nil {
					continue
				}
				if reflect.StructTag(raw).Get("gorm") != "" {
					problems = append(problems, fmt.Errorf("%s:%d: non-persisted struct %s must not declare gorm tags", ms.rel, ms.fset.Position(field.Pos()).Line, name))
					break
				}
			}
		}
	}

	return errors.Join(problems...)
}

func checkModelStructInvariants(rel, structName string, fset *token.FileSet, st *ast.StructType, problems *[]error) {
	if st == nil || st.Fields == nil {
		return
	}
	for _, field := range st.Fields.List {
		line := fset.Position(field.Pos()).Line
		for _, nameIdent := range field.Names {
			if nameIdent.Name == "DeletedAt" {
				*problems = append(*problems, fmt.Errorf("%s:%d: %s.DeletedAt soft-delete field is forbidden; use physical deletion", rel, line, structName))
			}
		}
		if isSoftDeleteType(field.Type) {
			*problems = append(*problems, fmt.Errorf("%s:%d: %s uses forbidden soft-delete type; use physical deletion", rel, line, structName))
		}
		if field.Tag == nil {
			continue
		}
		raw, err := strconv.Unquote(field.Tag.Value)
		if err != nil {
			continue
		}
		gormTag := reflect.StructTag(raw).Get("gorm")
		if gormTag == "" || gormTag == "-" {
			continue
		}
		for _, part := range splitGORMTag(gormTag) {
			lower := strings.ToLower(part)
			if strings.HasPrefix(lower, "serializer:") {
				*problems = append(*problems, fmt.Errorf("%s:%d: %s must not use gorm serializer tag %q", rel, line, structName, part))
			}
			if lower == "type:json" && isByteSliceType(field.Type) {
				*problems = append(*problems, fmt.Errorf("%s:%d: %s must use sqltype.JSON instead of []byte for type:json", rel, line, structName))
			}
		}
	}
}

func isSoftDeleteType(expr ast.Expr) bool {
	sel, ok := unwrapPointer(expr).(*ast.SelectorExpr)
	if !ok {
		return false
	}
	pkg, ok := unwrapParens(sel.X).(*ast.Ident)
	if !ok {
		return false
	}
	return (pkg.Name == "gorm" && sel.Sel.Name == "DeletedAt") || pkg.Name == "soft_delete"
}

func isByteSliceType(expr ast.Expr) bool {
	arr, ok := unwrapPointer(expr).(*ast.ArrayType)
	if !ok || arr.Len != nil {
		return false
	}
	id, ok := unwrapParens(arr.Elt).(*ast.Ident)
	return ok && id.Name == "byte"
}

func tableNameReceiver(fn *ast.FuncDecl) string {
	if fn.Recv == nil || len(fn.Recv.List) != 1 || fn.Name.Name != "TableName" {
		return ""
	}
	if fn.Type.Params != nil && len(fn.Type.Params.List) != 0 {
		return ""
	}
	if fn.Type.Results == nil || len(fn.Type.Results.List) != 1 {
		return ""
	}
	ret, ok := unwrapParens(fn.Type.Results.List[0].Type).(*ast.Ident)
	if !ok || ret.Name != "string" {
		return ""
	}
	id, ok := unwrapPointer(fn.Recv.List[0].Type).(*ast.Ident)
	if !ok {
		return ""
	}
	return id.Name
}

func extractAutoMigrateTarget(expr ast.Expr, currPkg string, pkgAliases map[string]string) (string, string) {
	switch e := unwrapParens(expr).(type) {
	case *ast.UnaryExpr:
		if e.Op == token.AND {
			return extractAutoMigrateTarget(e.X, currPkg, pkgAliases)
		}
	case *ast.CompositeLit:
		return resolveCompositeType(e.Type, currPkg, pkgAliases)
	case *ast.CallExpr:
		if id, ok := unwrapParens(e.Fun).(*ast.Ident); ok && id.Name == "new" && len(e.Args) == 1 {
			if pkgPath, name := resolveCompositeType(e.Args[0], currPkg, pkgAliases); name != "" {
				return pkgPath, name
			}
			return extractAutoMigrateTarget(e.Args[0], currPkg, pkgAliases)
		}
		if star, ok := unwrapParens(e.Fun).(*ast.StarExpr); ok && len(e.Args) == 1 {
			return resolveCompositeType(star.X, currPkg, pkgAliases)
		}
	}
	return "", ""
}

func isLikelyStructUpdatesArg(expr ast.Expr) bool {
	e := unwrapParens(expr)
	if u, ok := e.(*ast.UnaryExpr); ok && u.Op == token.AND {
		inner := unwrapParens(u.X)
		switch t := inner.(type) {
		case *ast.Ident, *ast.SelectorExpr:
			return true
		case *ast.CompositeLit:
			if t.Type == nil {
				return false
			}
			switch unwrapParens(t.Type).(type) {
			case *ast.MapType, *ast.ArrayType:
				return false
			}
			return true
		}
		return false
	}
	lit, ok := e.(*ast.CompositeLit)
	if !ok || lit.Type == nil {
		return false
	}
	switch unwrapParens(lit.Type).(type) {
	case *ast.MapType, *ast.ArrayType:
		return false
	}
	return true
}

func chainContainsMethod(expr ast.Expr, method string) bool {
	for expr != nil {
		call, ok := unwrapParens(expr).(*ast.CallExpr)
		if !ok {
			return false
		}
		sel, ok := unwrapParens(call.Fun).(*ast.SelectorExpr)
		if !ok {
			return false
		}
		if sel.Sel.Name == method {
			return true
		}
		expr = sel.X
	}
	return false
}

func checkTransactionBody(rel string, fset *token.FileSet, fnLit *ast.FuncLit, problems *[]error) {
	if fnLit.Body == nil {
		return
	}
	ast.Inspect(fnLit.Body, func(node ast.Node) bool {
		switch n := node.(type) {
		case *ast.CallExpr:
			sel, ok := unwrapParens(n.Fun).(*ast.SelectorExpr)
			if !ok || (sel.Sel.Name != "Write" && sel.Sel.Name != "Read") || len(n.Args) != 0 {
				return true
			}
			if isRootHandleExpr(sel.X) {
				var buf bytes.Buffer
				_ = format.Node(&buf, fset, n)
				*problems = append(*problems, fmt.Errorf("%s:%d: do not call root DB handle %s inside Transaction closure; use tx", rel, fset.Position(n.Pos()).Line, buf.String()))
			}
		case *ast.SelectorExpr:
			if n.Sel.Name != "write" && n.Sel.Name != "read" {
				return true
			}
			if _, ok := unwrapParens(n.X).(*ast.Ident); ok {
				var buf bytes.Buffer
				_ = format.Node(&buf, fset, n)
				*problems = append(*problems, fmt.Errorf("%s:%d: do not reference root DB handle %s inside Transaction closure; use tx", rel, fset.Position(n.Pos()).Line, buf.String()))
			}
		}
		return true
	})
}

func isRootHandleExpr(expr ast.Expr) bool {
	switch e := unwrapParens(expr).(type) {
	case *ast.SelectorExpr:
		return e.Sel.Name == "handle"
	case *ast.Ident:
		return e.Name == "h" || e.Name == "handle"
	}
	return false
}

// checkConfInvariants bans time.Duration struct fields and file/directory creation calls inside
// configuration packages (allowing only os.MkdirAll in pkg/confm/loader.go:EnsureDir).
func checkConfInvariants(root string) error {
	var problems []error
	err := walkArchGoFiles(root, []string{"internal/morning/conf", "internal/base/conf", "pkg/confm"}, false, 0, func(rel string, fset *token.FileSet, file *ast.File) error {
		timeAliases := importAliasesFor(file, "time", "time")
		osAliases := importAliasesFor(file, "os", "os")
		for _, decl := range file.Decls {
			if gen, ok := decl.(*ast.GenDecl); ok && gen.Tok == token.TYPE {
				for _, spec := range gen.Specs {
					ts, ok := spec.(*ast.TypeSpec)
					if !ok {
						continue
					}
					st, ok := ts.Type.(*ast.StructType)
					if !ok || st.Fields == nil {
						continue
					}
					for _, field := range st.Fields.List {
						if isTimeDurationType(field.Type, timeAliases) {
							problems = append(problems, fmt.Errorf("%s:%d: config struct %s must use scalar integer seconds/milliseconds instead of time.Duration", rel, fset.Position(field.Pos()).Line, ts.Name.Name))
						}
					}
				}
			}
			fnName := ""
			if fn, ok := decl.(*ast.FuncDecl); ok {
				fnName = fn.Name.Name
			}
			ast.Inspect(decl, func(node ast.Node) bool {
				call, ok := node.(*ast.CallExpr)
				if !ok {
					return true
				}
				sel, ok := unwrapParens(call.Fun).(*ast.SelectorExpr)
				if !ok {
					return true
				}
				pkg, ok := unwrapParens(sel.X).(*ast.Ident)
				if !ok || !osAliases[pkg.Name] {
					return true
				}
				switch sel.Sel.Name {
				case "WriteFile", "Create", "OpenFile", "Mkdir", "MkdirAll":
					if rel == "pkg/confm/loader.go" && fnName == "EnsureDir" && sel.Sel.Name == "MkdirAll" {
						return true
					}
					problems = append(problems, fmt.Errorf("%s:%d: configuration package must not call os.%s", rel, fset.Position(call.Pos()).Line, sel.Sel.Name))
				}
				return true
			})
		}
		return nil
	})
	if err != nil {
		return err
	}
	return errors.Join(problems...)
}

func isTimeDurationType(expr ast.Expr, timeAliases map[string]bool) bool {
	sel, ok := unwrapPointer(expr).(*ast.SelectorExpr)
	if !ok {
		return false
	}
	pkg, ok := unwrapParens(sel.X).(*ast.Ident)
	return ok && timeAliases[pkg.Name] && sel.Sel.Name == "Duration"
}

var forbiddenPkgIDPrefixes = map[string]bool{
	"ch": true, "ob": true, "file": true, "key": true,
	"node": true, "row": true, "field": true, "opt": true, "view": true,
	"mo": true, "call": true, "run": true, "task": true,
	"ent": true, "wh": true, "whc": true, "whd": true, "sk": true, "tl": true,
	"as": true, "ae": true, "sr": true, "tc": true, "cs": true, "cm": true,
}

// checkSharedIDContract verifies that every exported "type *ID string" in internal/base/model
// implements Validate() error and that pkg/id declares no business prefix constants.
func checkSharedIDContract(root string) error {
	var problems []error
	idTypes := map[string]string{}
	hasValidate := map[string]bool{}
	err := walkArchGoFiles(root, []string{"internal/base/model"}, false, 0, func(rel string, fset *token.FileSet, file *ast.File) error {
		for _, decl := range file.Decls {
			switch d := decl.(type) {
			case *ast.GenDecl:
				if d.Tok != token.TYPE {
					continue
				}
				for _, spec := range d.Specs {
					ts, ok := spec.(*ast.TypeSpec)
					if !ok || !ts.Name.IsExported() || !strings.HasSuffix(ts.Name.Name, "ID") {
						continue
					}
					if id, ok := unwrapParens(ts.Type).(*ast.Ident); ok && id.Name == "string" {
						idTypes[ts.Name.Name] = fmt.Sprintf("%s:%d", rel, fset.Position(ts.Pos()).Line)
					}
				}
			case *ast.FuncDecl:
				if recv := validateErrorReceiver(d); recv != "" {
					hasValidate[recv] = true
				}
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	var sortedIDs []string
	for name := range idTypes {
		sortedIDs = append(sortedIDs, name)
	}
	slices.Sort(sortedIDs)
	for _, name := range sortedIDs {
		if !hasValidate[name] {
			problems = append(problems, fmt.Errorf("%s: shared ID type %s must implement Validate() error", idTypes[name], name))
		}
	}

	err = walkArchGoFiles(root, []string{"pkg/id"}, false, 0, func(rel string, fset *token.FileSet, file *ast.File) error {
		for _, decl := range file.Decls {
			gen, ok := decl.(*ast.GenDecl)
			if !ok || gen.Tok != token.CONST {
				continue
			}
			for _, spec := range gen.Specs {
				vs, ok := spec.(*ast.ValueSpec)
				if !ok {
					continue
				}
				isPrefixTyped := false
				if id, ok := unwrapParens(vs.Type).(*ast.Ident); ok && id.Name == "Prefix" {
					isPrefixTyped = true
				}
				for i, name := range vs.Names {
					var val ast.Expr
					if i < len(vs.Values) {
						val = vs.Values[i]
					}
					if isPrefixTyped || isPrefixConversion(val) || isForbiddenBusinessPrefixLiteral(val) {
						problems = append(problems, fmt.Errorf("%s:%d: pkg/id must not declare business prefix constant %s", rel, fset.Position(name.Pos()).Line, name.Name))
					}
				}
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	return errors.Join(problems...)
}

func validateErrorReceiver(fn *ast.FuncDecl) string {
	if fn.Recv == nil || len(fn.Recv.List) != 1 || fn.Name.Name != "Validate" {
		return ""
	}
	if fn.Type.Params != nil && len(fn.Type.Params.List) != 0 {
		return ""
	}
	if fn.Type.Results == nil || len(fn.Type.Results.List) != 1 {
		return ""
	}
	ret, ok := unwrapParens(fn.Type.Results.List[0].Type).(*ast.Ident)
	if !ok || ret.Name != "error" {
		return ""
	}
	id, ok := unwrapPointer(fn.Recv.List[0].Type).(*ast.Ident)
	if !ok {
		return ""
	}
	return id.Name
}

func isPrefixConversion(expr ast.Expr) bool {
	call, ok := unwrapParens(expr).(*ast.CallExpr)
	if !ok {
		return false
	}
	id, ok := unwrapParens(call.Fun).(*ast.Ident)
	return ok && id.Name == "Prefix"
}

func isForbiddenBusinessPrefixLiteral(expr ast.Expr) bool {
	lit, ok := unwrapParens(expr).(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return false
	}
	val, err := strconv.Unquote(lit.Value)
	if err != nil {
		return false
	}
	return forbiddenPkgIDPrefixes[val]
}

var bash4Patterns = []struct {
	label string
	re    *regexp.Regexp
}{
	{"declare -A", regexp.MustCompile(`\bdeclare\s+-[A-Za-z]*A\b`)},
	{"mapfile", regexp.MustCompile(`\bmapfile\b`)},
	{"readarray", regexp.MustCompile(`\breadarray\b`)},
	{"|&", regexp.MustCompile(`\|&`)},
	{"&>>", regexp.MustCompile(`&>>`)},
	{"case modification (${var,,} or ${var^^})", regexp.MustCompile(`\$\{[^}]*(,,|\^\^)\}`)},
}

// checkBash32Compat scans scripts/*.sh for Bash 4+ syntax and verifies /bin/bash -n when present.
func checkBash32Compat(root string) error {
	scriptsDir := filepath.Join(root, "scripts")
	entries, err := os.ReadDir(scriptsDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	_, bashErr := os.Stat("/bin/bash")
	hasBinBash := bashErr == nil
	var problems []error
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".sh") {
			continue
		}
		rel := "scripts/" + entry.Name()
		fullPath := filepath.Join(scriptsDir, entry.Name())
		data, err := os.ReadFile(fullPath)
		if err != nil {
			return err
		}
		lines := strings.Split(string(data), "\n")
		for i, line := range lines {
			trimmed := strings.TrimSpace(line)
			if trimmed == "" || strings.HasPrefix(trimmed, "#") {
				continue
			}
			for _, pat := range bash4Patterns {
				if pat.re.MatchString(line) {
					problems = append(problems, fmt.Errorf("%s:%d: Bash 4+ syntax %q is incompatible with macOS Bash 3.2", rel, i+1, pat.label))
				}
			}
		}
		if hasBinBash {
			cmd := exec.Command("/bin/bash", "-n", fullPath)
			if out, err := cmd.CombinedOutput(); err != nil {
				problems = append(problems, fmt.Errorf("%s: /bin/bash -n failed: %s", rel, strings.TrimSpace(string(out))))
			}
		}
	}
	return errors.Join(problems...)
}

type dbParsedFile struct {
	rel           string
	fset          *token.FileSet
	file          *ast.File
	dbAliases     map[string]bool
	clauseAliases map[string]bool
	importAliases map[string]bool
}

type dbFuncInfo struct {
	file     dbParsedFile
	decl     *ast.FuncDecl
	key      string
	name     string
	isMethod bool
	params   []string
}

type backendTaintKind uint8

const (
	taintNone backendTaintKind = iota
	taintBackendBool
	taintBackendVal
)

// checkNoLockingDialectBranch rejects unnecessary PostgreSQL/SQLite backend checks in internal/**/db/**
// whose sole purpose is gating clause.Locking (pkg/database/sqlite strips clause.Locking transparently).
// Analysis runs package-wide to propagate backend-derived flags and values across same-package helper calls.
func checkNoLockingDialectBranch(root string) error {
	modulePath, err := readModulePath(root)
	if err != nil {
		return err
	}
	databaseImport := modulePath + "/pkg/database"
	const clauseImport = "gorm.io/gorm/clause"
	pkgFiles := map[string][]dbParsedFile{}
	err = walkArchGoFiles(root, []string{"internal"}, false, 0, func(rel string, fset *token.FileSet, file *ast.File) error {
		pkgDir := path.Dir(rel)
		if !slices.Contains(strings.Split(pkgDir, "/"), "db") {
			return nil
		}
		pkgFiles[pkgDir] = append(pkgFiles[pkgDir], dbParsedFile{
			rel:           rel,
			fset:          fset,
			file:          file,
			dbAliases:     importAliasesFor(file, databaseImport, "database"),
			clauseAliases: importAliasesFor(file, clauseImport, "clause"),
			importAliases: allFileImportAliases(file),
		})
		return nil
	})
	if err != nil {
		return err
	}

	var pkgDirs []string
	for dir := range pkgFiles {
		pkgDirs = append(pkgDirs, dir)
	}
	slices.Sort(pkgDirs)

	var problems []error
	for _, dir := range pkgDirs {
		files := pkgFiles[dir]
		slices.SortFunc(files, func(a, b dbParsedFile) int {
			return strings.Compare(a.rel, b.rel)
		})
		checkLockingDialectPackage(files, &problems)
	}
	return errors.Join(problems...)
}

func allFileImportAliases(file *ast.File) map[string]bool {
	aliases := map[string]bool{}
	for _, imp := range file.Imports {
		target, err := strconv.Unquote(imp.Path.Value)
		if err != nil {
			continue
		}
		if imp.Name != nil {
			if imp.Name.Name != "_" && imp.Name.Name != "." {
				aliases[imp.Name.Name] = true
			}
			continue
		}
		base := path.Base(target)
		if base != "" && base != "." && base != "/" {
			aliases[base] = true
		}
	}
	return aliases
}

func flattenParamNames(params *ast.FieldList) []string {
	if params == nil {
		return nil
	}
	var names []string
	for _, field := range params.List {
		if len(field.Names) == 0 {
			names = append(names, "")
			continue
		}
		for _, name := range field.Names {
			names = append(names, name.Name)
		}
	}
	return names
}

func dbFuncKey(decl *ast.FuncDecl) (string, bool) {
	if decl.Recv == nil || len(decl.Recv.List) == 0 {
		return "fn:" + decl.Name.Name, false
	}
	recvType := identTypeName(decl.Recv.List[0].Type)
	return "method:" + recvType + "." + decl.Name.Name, true
}

func checkLockingDialectPackage(files []dbParsedFile, problems *[]error) {
	hasAnyDB := false
	hasAnyClause := false
	var funcs []dbFuncInfo
	pkgFuncs := map[string]*dbFuncInfo{}
	pkgMethods := map[string][]*dbFuncInfo{}

	for _, pf := range files {
		if len(pf.dbAliases) > 0 {
			hasAnyDB = true
		}
		if len(pf.clauseAliases) > 0 {
			hasAnyClause = true
		}
		for _, decl := range pf.file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			key, isMethod := dbFuncKey(fn)
			funcs = append(funcs, dbFuncInfo{
				file:     pf,
				decl:     fn,
				key:      key,
				name:     fn.Name.Name,
				isMethod: isMethod,
				params:   flattenParamNames(fn.Type.Params),
			})
		}
	}
	if !hasAnyDB || !hasAnyClause {
		return
	}
	for i := range funcs {
		fn := &funcs[i]
		if fn.isMethod {
			pkgMethods[fn.name] = append(pkgMethods[fn.name], fn)
		} else {
			pkgFuncs[fn.name] = fn
		}
	}

	taintedParams := map[string]map[int]backendTaintKind{}
	returnTaints := map[string]backendTaintKind{}
	addParamTaint := func(calleeKey string, idx int, kind backendTaintKind) bool {
		if kind == taintNone {
			return false
		}
		if taintedParams[calleeKey] == nil {
			taintedParams[calleeKey] = map[int]backendTaintKind{}
		}
		if taintedParams[calleeKey][idx] == kind {
			return false
		}
		taintedParams[calleeKey][idx] = kind
		return true
	}

	resolveCallees := func(call *ast.CallExpr, importAliases map[string]bool) []*dbFuncInfo {
		switch fun := unwrapParens(call.Fun).(type) {
		case *ast.Ident:
			if target, ok := pkgFuncs[fun.Name]; ok {
				return []*dbFuncInfo{target}
			}
		case *ast.SelectorExpr:
			if id, ok := unwrapParens(fun.X).(*ast.Ident); ok && importAliases[id.Name] {
				return nil
			}
			if targets := pkgMethods[fun.Sel.Name]; len(targets) > 0 {
				return targets
			}
		}
		return nil
	}

	maxIters := len(funcs) + 2
	for range maxIters {
		changed := false
		for i := range funcs {
			fn := &funcs[i]
			boolVars, valVars := initialTaintedVars(fn, taintedParams[fn.key])
			record := makeLockingAssignRecorder(fn.file.dbAliases, fn.file.importAliases, boolVars, valVars, pkgFuncs, pkgMethods, returnTaints)
			ast.Inspect(fn.decl.Body, func(node ast.Node) bool {
				switch n := node.(type) {
				case *ast.AssignStmt, *ast.DeclStmt:
					record(n.(ast.Stmt))
				case *ast.IfStmt:
					if n.Init != nil {
						record(n.Init)
					}
				case *ast.SwitchStmt:
					if n.Init != nil {
						record(n.Init)
					}
				case *ast.ReturnStmt:
					if len(n.Results) == 1 {
						if hasBackendDialectCond(n.Results[0], fn.file.dbAliases, fn.file.importAliases, boolVars, pkgFuncs, pkgMethods, returnTaints) {
							if returnTaints[fn.key] != taintBackendBool {
								returnTaints[fn.key] = taintBackendBool
								changed = true
							}
						} else if isBackendCallExpr(n.Results[0], fn.file.importAliases, valVars, pkgFuncs, pkgMethods, returnTaints) {
							if returnTaints[fn.key] != taintBackendVal {
								returnTaints[fn.key] = taintBackendVal
								changed = true
							}
						}
					}
				case *ast.CallExpr:
					callees := resolveCallees(n, fn.file.importAliases)
					if len(callees) == 0 {
						return true
					}
					for argIdx, arg := range n.Args {
						kind := taintNone
						if hasBackendDialectCond(arg, fn.file.dbAliases, fn.file.importAliases, boolVars, pkgFuncs, pkgMethods, returnTaints) {
							kind = taintBackendBool
						} else if isBackendCallExpr(arg, fn.file.importAliases, valVars, pkgFuncs, pkgMethods, returnTaints) {
							kind = taintBackendVal
						}
						if kind == taintNone {
							continue
						}
						for _, callee := range callees {
							if argIdx < len(callee.params) && addParamTaint(callee.key, argIdx, kind) {
								changed = true
							}
						}
					}
				}
				return true
			})
		}
		if !changed {
			break
		}
	}

	for i := range funcs {
		fn := &funcs[i]
		if len(fn.file.clauseAliases) == 0 {
			continue
		}
		boolVars, valVars := initialTaintedVars(fn, taintedParams[fn.key])
		checkLockingDialectFuncBody(
			fn.file.rel,
			fn.file.fset,
			fn.decl.Body,
			fn.file.dbAliases,
			fn.file.clauseAliases,
			fn.file.importAliases,
			boolVars,
			valVars,
			pkgFuncs,
			pkgMethods,
			returnTaints,
			problems,
		)
	}
}

func initialTaintedVars(fn *dbFuncInfo, paramTaints map[int]backendTaintKind) (map[string]bool, map[string]bool) {
	boolVars := map[string]bool{}
	valVars := map[string]bool{}
	for idx, kind := range paramTaints {
		if idx < 0 || idx >= len(fn.params) {
			continue
		}
		name := fn.params[idx]
		if name == "" || name == "_" {
			continue
		}
		switch kind {
		case taintBackendBool:
			boolVars[name] = true
		case taintBackendVal:
			valVars[name] = true
		}
	}
	return boolVars, valVars
}

func makeLockingAssignRecorder(
	dbAliases, importAliases, backendBoolVars, backendValVars map[string]bool,
	pkgFuncs map[string]*dbFuncInfo,
	pkgMethods map[string][]*dbFuncInfo,
	returnTaints map[string]backendTaintKind,
) func(ast.Stmt) {
	return func(stmt ast.Stmt) {
		switch s := stmt.(type) {
		case *ast.AssignStmt:
			for i, lhs := range s.Lhs {
				if i >= len(s.Rhs) {
					break
				}
				id, ok := unwrapParens(lhs).(*ast.Ident)
				if !ok || id.Name == "_" {
					continue
				}
				rhs := s.Rhs[i]
				if hasBackendDialectCond(rhs, dbAliases, importAliases, backendBoolVars, pkgFuncs, pkgMethods, returnTaints) {
					backendBoolVars[id.Name] = true
				} else {
					delete(backendBoolVars, id.Name)
				}
				if isBackendCallExpr(rhs, importAliases, backendValVars, pkgFuncs, pkgMethods, returnTaints) {
					backendValVars[id.Name] = true
				} else {
					delete(backendValVars, id.Name)
				}
			}
		case *ast.DeclStmt:
			gen, ok := s.Decl.(*ast.GenDecl)
			if !ok || gen.Tok != token.VAR {
				return
			}
			for _, spec := range gen.Specs {
				vs, ok := spec.(*ast.ValueSpec)
				if !ok {
					continue
				}
				for i, name := range vs.Names {
					if i >= len(vs.Values) || name.Name == "_" {
						continue
					}
					if hasBackendDialectCond(vs.Values[i], dbAliases, importAliases, backendBoolVars, pkgFuncs, pkgMethods, returnTaints) {
						backendBoolVars[name.Name] = true
					}
					if isBackendCallExpr(vs.Values[i], importAliases, backendValVars, pkgFuncs, pkgMethods, returnTaints) {
						backendValVars[name.Name] = true
					}
				}
			}
		}
	}
}

func checkLockingDialectFuncBody(
	rel string,
	fset *token.FileSet,
	body *ast.BlockStmt,
	dbAliases, clauseAliases, importAliases, backendBoolVars, backendValVars map[string]bool,
	pkgFuncs map[string]*dbFuncInfo,
	pkgMethods map[string][]*dbFuncInfo,
	returnTaints map[string]backendTaintKind,
	problems *[]error,
) {
	recordAssign := makeLockingAssignRecorder(dbAliases, importAliases, backendBoolVars, backendValVars, pkgFuncs, pkgMethods, returnTaints)

	ast.Inspect(body, func(node ast.Node) bool {
		switch n := node.(type) {
		case *ast.AssignStmt, *ast.DeclStmt:
			recordAssign(n.(ast.Stmt))
		case *ast.IfStmt:
			if n.Init != nil {
				recordAssign(n.Init)
			}
			if !hasBackendDialectCond(n.Cond, dbAliases, importAliases, backendBoolVars, pkgFuncs, pkgMethods, returnTaints) {
				return true
			}
			flagged := false
			if n.Else == nil {
				flagged = stmtsOnlyGateLocking(n.Body.List, clauseAliases)
			} else if elseBlock, ok := n.Else.(*ast.BlockStmt); ok {
				bodyLocks := stmtsOnlyGateLocking(n.Body.List, clauseAliases)
				elseLocks := stmtsOnlyGateLocking(elseBlock.List, clauseAliases)
				if bodyLocks && !nodeContainsLocking(elseBlock, clauseAliases) && isSimpleLockingAlternative(elseBlock.List) {
					flagged = true
				} else if elseLocks && !nodeContainsLocking(n.Body, clauseAliases) && isSimpleLockingAlternative(n.Body.List) {
					flagged = true
				}
			}
			if flagged {
				*problems = append(*problems, fmt.Errorf("%s:%d: do not branch on Backend() solely to gate clause.Locking; pkg/database/sqlite strips clause.Locking transparently", rel, fset.Position(n.Pos()).Line))
			}
		case *ast.SwitchStmt:
			if n.Init != nil {
				recordAssign(n.Init)
			}
			if n.Tag == nil || !isBackendCallExpr(n.Tag, importAliases, backendValVars, pkgFuncs, pkgMethods, returnTaints) || n.Body == nil {
				return true
			}
			for _, raw := range n.Body.List {
				cc, ok := raw.(*ast.CaseClause)
				if !ok {
					continue
				}
				hasDialectCase := false
				for _, expr := range cc.List {
					if isDatabaseDialectConst(expr, dbAliases) {
						hasDialectCase = true
						break
					}
				}
				if hasDialectCase && stmtsOnlyGateLocking(cc.Body, clauseAliases) {
					*problems = append(*problems, fmt.Errorf("%s:%d: do not switch on Backend() solely to gate clause.Locking; pkg/database/sqlite strips clause.Locking transparently", rel, fset.Position(cc.Pos()).Line))
				}
			}
		}
		return true
	})
}

func callReturnTaint(
	call *ast.CallExpr,
	importAliases map[string]bool,
	pkgFuncs map[string]*dbFuncInfo,
	pkgMethods map[string][]*dbFuncInfo,
	returnTaints map[string]backendTaintKind,
) backendTaintKind {
	switch fun := unwrapParens(call.Fun).(type) {
	case *ast.Ident:
		if target, ok := pkgFuncs[fun.Name]; ok {
			return returnTaints[target.key]
		}
	case *ast.SelectorExpr:
		if id, ok := unwrapParens(fun.X).(*ast.Ident); ok && importAliases[id.Name] {
			return taintNone
		}
		for _, target := range pkgMethods[fun.Sel.Name] {
			if kind := returnTaints[target.key]; kind != taintNone {
				return kind
			}
		}
	}
	return taintNone
}

func isDatabaseDialectConst(expr ast.Expr, dbAliases map[string]bool) bool {
	sel, ok := unwrapParens(expr).(*ast.SelectorExpr)
	if !ok || (sel.Sel.Name != "PostgreSQL" && sel.Sel.Name != "SQLite") {
		return false
	}
	pkg, ok := unwrapParens(sel.X).(*ast.Ident)
	return ok && dbAliases[pkg.Name]
}

func isBackendCallExpr(
	expr ast.Expr,
	importAliases, backendValVars map[string]bool,
	pkgFuncs map[string]*dbFuncInfo,
	pkgMethods map[string][]*dbFuncInfo,
	returnTaints map[string]backendTaintKind,
) bool {
	switch e := unwrapParens(expr).(type) {
	case *ast.CallExpr:
		if callReturnTaint(e, importAliases, pkgFuncs, pkgMethods, returnTaints) == taintBackendVal {
			return true
		}
		sel, ok := unwrapParens(e.Fun).(*ast.SelectorExpr)
		return ok && sel.Sel.Name == "Backend" && len(e.Args) == 0
	case *ast.Ident:
		return backendValVars[e.Name]
	}
	return false
}

func hasBackendDialectCond(
	expr ast.Expr,
	dbAliases, importAliases, backendBoolVars map[string]bool,
	pkgFuncs map[string]*dbFuncInfo,
	pkgMethods map[string][]*dbFuncInfo,
	returnTaints map[string]backendTaintKind,
) bool {
	switch e := unwrapParens(expr).(type) {
	case *ast.Ident:
		return backendBoolVars[e.Name]
	case *ast.CallExpr:
		return callReturnTaint(e, importAliases, pkgFuncs, pkgMethods, returnTaints) == taintBackendBool
	case *ast.UnaryExpr:
		if e.Op == token.NOT {
			return hasBackendDialectCond(e.X, dbAliases, importAliases, backendBoolVars, pkgFuncs, pkgMethods, returnTaints)
		}
	case *ast.BinaryExpr:
		switch e.Op {
		case token.EQL, token.NEQ:
			return isDatabaseDialectConst(e.X, dbAliases) || isDatabaseDialectConst(e.Y, dbAliases)
		case token.LAND, token.LOR:
			return hasBackendDialectCond(e.X, dbAliases, importAliases, backendBoolVars, pkgFuncs, pkgMethods, returnTaints) ||
				hasBackendDialectCond(e.Y, dbAliases, importAliases, backendBoolVars, pkgFuncs, pkgMethods, returnTaints)
		}
	}
	return false
}

func nodeContainsLocking(node ast.Node, clauseAliases map[string]bool) bool {
	found := false
	ast.Inspect(node, func(n ast.Node) bool {
		if found {
			return false
		}
		sel, ok := n.(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != "Locking" {
			return true
		}
		if pkg, ok := unwrapParens(sel.X).(*ast.Ident); ok && clauseAliases[pkg.Name] {
			found = true
			return false
		}
		return true
	})
	return found
}

func stmtsOnlyGateLocking(stmts []ast.Stmt, clauseAliases map[string]bool) bool {
	if len(stmts) == 0 {
		return false
	}
	hasLocking := false
	for _, st := range stmts {
		if nodeContainsLocking(st, clauseAliases) {
			if !stmtOnlyUsesLocking(st, clauseAliases) {
				return false
			}
			hasLocking = true
			continue
		}
		if isSimpleErrCheckIf(st) {
			continue
		}
		return false
	}
	return hasLocking
}

func stmtOnlyUsesLocking(st ast.Stmt, clauseAliases map[string]bool) bool {
	if ifStmt, ok := st.(*ast.IfStmt); ok {
		if ifStmt.Else != nil || (!nodeContainsLocking(ifStmt.Init, clauseAliases) && !nodeContainsLocking(ifStmt.Cond, clauseAliases)) {
			return false
		}
		if !isSimpleErrCheckBody(ifStmt.Body) {
			return false
		}
	}
	ok := true
	ast.Inspect(st, func(node ast.Node) bool {
		if !ok {
			return false
		}
		fnLit, isFn := node.(*ast.FuncLit)
		if !isFn || fnLit.Body == nil {
			return true
		}
		if !stmtsOnlyGateLocking(fnLit.Body.List, clauseAliases) {
			ok = false
			return false
		}
		return false
	})
	return ok
}

func isSimpleErrCheckIf(st ast.Stmt) bool {
	ifStmt, ok := st.(*ast.IfStmt)
	if !ok || ifStmt.Init != nil || ifStmt.Else != nil {
		return false
	}
	bin, ok := unwrapParens(ifStmt.Cond).(*ast.BinaryExpr)
	if !ok || bin.Op != token.NEQ {
		return false
	}
	xID, xOK := unwrapParens(bin.X).(*ast.Ident)
	yID, yOK := unwrapParens(bin.Y).(*ast.Ident)
	if !((xOK && yOK) && ((xID.Name == "err" && yID.Name == "nil") || (xID.Name == "nil" && yID.Name == "err"))) {
		return false
	}
	return isSimpleErrCheckBody(ifStmt.Body)
}

func isSimpleErrCheckBody(body *ast.BlockStmt) bool {
	if body == nil || len(body.List) != 1 {
		return false
	}
	_, isReturn := body.List[0].(*ast.ReturnStmt)
	return isReturn
}

func isSimpleLockingAlternative(stmts []ast.Stmt) bool {
	if len(stmts) == 0 || len(stmts) > 2 {
		return false
	}
	if len(stmts) == 2 && !isSimpleErrCheckIf(stmts[1]) {
		return false
	}
	complex := false
	ast.Inspect(stmts[0], func(node ast.Node) bool {
		if fnLit, ok := node.(*ast.FuncLit); ok && fnLit.Body != nil && len(fnLit.Body.List) > 2 {
			complex = true
			return false
		}
		return true
	})
	return !complex
}
