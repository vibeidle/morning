package main

import (
	_ "embed"
	"errors"
	"fmt"
	"go/ast"
	"go/build/constraint"
	"go/doc"
	"go/parser"
	"go/token"
	"os"
	"regexp"
	"slices"
	"strings"
)

//go:embed body-comment-annotation.txt
var bodyCommentAnnotation string

const bodyCommentFix = "Remove the body comment. Express the behavior in code or a test, or document the contract on its owning declaration."
const floatingCommentFix = "Remove the free-floating comment or document the contract on its owning declaration or package."

var (
	docAnnotation = regexp.MustCompile(`(?i)^(?:` + strings.Join(strings.Fields(bodyCommentAnnotation), "|") + `)(?:\s|$)`)
	goDirective   = regexp.MustCompile(`^(?://(?:go:[a-z][\w-]*\b|lint:(?:file-)?ignore\s|line )|/\*line )`)
	licenseHeader = regexp.MustCompile(`(?im)^[\t *!]*(?:copyright\b|SPDX-(?:License-Identifier|FileCopyrightText):|licensed (?:under|to)\b|permission is hereby granted\b)`)
)

func checkGoBodyComments(dirs []string) error {
	paths, err := gitOutput(".", append([]string{"ls-files", "-z", "--cached", "--others", "--exclude-standard", "--"}, dirs...)...)
	if err != nil {
		return err
	}
	var failures []error
	for _, path := range splitNUL(paths) {
		if !goBodyCommentSource(path) {
			continue
		}
		if err := goBodyComments(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

func goBodyCommentSource(path string) bool {
	rooted := "/" + path
	if !strings.HasSuffix(path, ".go") || strings.Contains(rooted, "/testdata/") || strings.Contains(rooted, "/vendor/") {
		return false
	}
	if testGoSource(path) {
		return true
	}
	root, _, _ := strings.Cut(path, "/")
	return slices.Contains([]string{"cmd", "internal", "pkg", "plugins"}, root) || strings.HasPrefix(path, "scripts/upgrade/")
}

func testGoSource(path string) bool {
	return strings.HasSuffix(path, "_test.go") || strings.HasPrefix(path, "internal/testutil/") || strings.HasPrefix(path, "internal/morningcli/integration/")
}

func goBodyComments(path string) error {
	positions := token.NewFileSet()
	file, err := parser.ParseFile(positions, path, nil, parser.ParseComments|parser.SkipObjectResolution)
	if err != nil || ast.IsGenerated(file) {
		return err
	}
	var bodies []*ast.BlockStmt
	attached := map[*ast.CommentGroup]bool{}
	if strings.HasSuffix(path, "_test.go") {
		allowExampleOutputs(file, attached)
	}
	for node := range ast.Preorder(file) {
		switch node := node.(type) {
		case *ast.FuncDecl:
			if node.Body != nil {
				bodies = append(bodies, node.Body)
			}
		case *ast.FuncLit:
			bodies = append(bodies, node.Body)
		case *ast.CommentGroup:
			attached[node] = true
		}
	}
	var failures []error
	for _, group := range file.Comments {
		if attached[group] || group.Pos() < file.Package && licenseHeader.MatchString(group.Text()) {
			continue
		}
		fix := floatingCommentFix
		if slices.ContainsFunc(bodies, func(body *ast.BlockStmt) bool { return body.Lbrace < group.Pos() && group.End() <= body.Rbrace }) {
			fix = bodyCommentFix
		} else if testGoSource(path) {
			continue
		}
		for _, comment := range group.List {
			text := strings.TrimLeft(strings.TrimSuffix(comment.Text[2:], "*/"), " \t\r\n*!")
			if goDirective.MatchString(comment.Text) || namedNolint.MatchString(comment.Text) || docAnnotation.MatchString(text) || comment.Pos() < file.Package && constraint.IsPlusBuild(comment.Text) {
				continue
			}
			failures = append(failures, fmt.Errorf("%s: %s", positions.PositionFor(comment.Pos(), false), fix))
		}
	}
	return errors.Join(failures...)
}

func allowExampleOutputs(file *ast.File, allowed map[*ast.CommentGroup]bool) {
	outputs := map[string]bool{}
	for _, example := range doc.Examples(file) {
		outputs["Example"+example.Name] = example.Output != "" || example.EmptyOutput
	}
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Body == nil || fn.Recv != nil || !outputs[fn.Name.Name] {
			continue
		}
		for _, group := range slices.Backward(file.Comments) {
			if fn.Body.Pos() < group.Pos() && group.End() < fn.Body.End() {
				allowed[group] = true
				break
			}
		}
	}
}
