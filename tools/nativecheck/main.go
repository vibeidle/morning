// Package main checks that internal/desktop creates no WebView and imports no mygo/ui.
package main

import (
	"go/ast"
	"go/types"
	"path/filepath"
	"strconv"
	"strings"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/multichecker"
)

const (
	desktop = "github.com/vibeidle/morning/internal/desktop"
	mygo    = "github.com/egoist/mygo"
	ui      = mygo + "/ui"
)

var owners = &analysis.Analyzer{
	Name: "nativeowners",
	Doc:  "check that internal/desktop creates no WebView and imports no mygo/ui",
	Run:  checkOwners,
}

func main() { multichecker.Main(owners) }

func checkOwners(pass *analysis.Pass) (any, error) {
	if pass.Pkg.Path() != desktop && !strings.HasPrefix(pass.Pkg.Path(), desktop+"/") {
		return nil, nil
	}
	for _, file := range pass.Files {
		path := pass.Pkg.Path() + "/" + filepath.Base(pass.Fset.PositionFor(file.Pos(), false).Filename)
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		for _, imp := range file.Imports {
			target, err := strconv.Unquote(imp.Path.Value)
			if err != nil {
				continue
			}
			if target == ui || strings.HasPrefix(target, ui+"/") {
				pass.Reportf(imp.Pos(), "native-ui: internal/desktop does not import github.com/egoist/mygo/ui; product screens and views belong to the Web console.")
			}
		}
		ast.Inspect(file, func(node ast.Node) bool {
			if id, ok := node.(*ast.Ident); ok {
				checkConstructor(pass, id)
			}
			return true
		})
	}
	return nil, nil
}

func checkConstructor(pass *analysis.Pass, id *ast.Ident) {
	fn, ok := pass.TypesInfo.Uses[id].(*types.Func)
	if !ok || fn.Pkg() == nil || (fn.Pkg().Path() != ui && fn.Pkg().Path() != mygo) {
		return
	}
	switch fn.FullName() {
	case "(*" + mygo + ".Window).NewWebView", ui + ".WebView":
		pass.Reportf(id.Pos(), "native-webview: internal/desktop creates no WebView; plugin and Channel views run in the Web console sandbox.")
	}
}
