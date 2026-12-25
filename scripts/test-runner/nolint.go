package main

import (
	"bytes"
	"encoding/json/v2"
	"errors"
	"fmt"
	"go/scanner"
	"go/token"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

func checkNolintNames(config io.Reader) error {
	var linters struct {
		Enabled []struct {
			Name string `json:"name"`
		}
	}
	if err := json.UnmarshalRead(config, &linters); err != nil {
		return fmt.Errorf("read golangci-lint linters: %w", err)
	}
	enabled := make(map[string]bool, len(linters.Enabled))
	for _, linter := range linters.Enabled {
		enabled[linter.Name] = true
	}
	command := exec.Command("go", "list", "-find", "-json=Dir,GoFiles,CgoFiles,TestGoFiles,XTestGoFiles", "./...")
	command.Stderr = os.Stderr
	output, err := command.Output()
	if err != nil {
		return fmt.Errorf("list Go source files: %w", err)
	}
	packages, err := decodeGoList(output)
	if err != nil {
		return err
	}
	root, err := os.Getwd()
	if err != nil {
		return err
	}
	var failures []error
	for _, pkg := range packages {
		dir, err := filepath.Rel(root, pkg.Dir)
		if err != nil {
			return err
		}
		for _, name := range slices.Concat(pkg.GoFiles, pkg.CgoFiles, pkg.TestGoFiles, pkg.XTestGoFiles) {
			path := filepath.Join(dir, name)
			source, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			failures = append(failures, unusedNolintNames(path, source, enabled)...)
		}
	}
	return errors.Join(failures...)
}

var namedNolint = regexp.MustCompile(`^//nolint:\s*([\w-]+(?:\s*,\s*[\w-]+)*)\s*(?://|$)`)

func unusedNolintNames(path string, source []byte, enabled map[string]bool) []error {
	if !bytes.Contains(source, []byte("//nolint:")) {
		return nil
	}
	file := token.NewFileSet().AddFile(path, -1, len(source))
	var lexer scanner.Scanner
	lexer.Init(file, source, nil, scanner.ScanComments)
	var failures []error
	for {
		pos, kind, text := lexer.Scan()
		if kind == token.EOF {
			return failures
		}
		if kind != token.COMMENT {
			continue
		}
		match := namedNolint.FindStringSubmatch(text)
		if match == nil {
			continue
		}
		for raw := range strings.SplitSeq(match[1], ",") {
			name := strings.TrimSpace(raw)
			if !enabled[name] {
				failures = append(failures, fmt.Errorf("%s: remove unused //nolint name %q: golangci-lint does not enable it (nolint-names)", file.PositionFor(pos, false), name))
			}
		}
	}
}
