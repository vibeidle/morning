package main

import (
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/scanner"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

func checkRepositoryLanguage(root string) error {
	tracked, err := gitOutput(root, "ls-files", "-z")
	if err != nil {
		return err
	}
	var failures []error
	for _, path := range splitNUL(tracked) {
		if languageExcluded(path) {
			continue
		}
		source, err := os.ReadFile(filepath.Join(root, path))
		if errors.Is(err, os.ErrNotExist) {
			// Tracked deletions have no remaining content.
			continue
		}
		if err != nil {
			return err
		}
		failures = append(failures, checkLanguageFile(path, source)...)
	}
	return errors.Join(failures...)
}

func languageExcluded(path string) bool {
	return excludedSource(path) || path == "README.zh-CN.md" || filepath.Base(path) == "openapi.json" || nativeTranslation(path)
}

func excludedSource(path string) bool {
	for part := range strings.SplitSeq(path, "/") {
		if part == "testdata" || part == "vendor" || part == "node_modules" {
			return true
		}
	}
	return path == "web/src/lib/schema.d.ts" || path == "internal/base/scalar/scalar.js"
}

// nativeTranslation reports a translated catalog of the native UI; the
// English source catalog stays checked.
func nativeTranslation(path string) bool {
	dir, name := filepath.Split(path)
	return dir == "internal/desktop/locales/" && filepath.Ext(name) == ".json" && name != "en.json"
}

func checkLanguageFile(path string, source []byte) []error {
	if languageExcluded(path) {
		return nil
	}
	var failures []error
	report := func(text string, line int, kind string) {
		for part := range strings.SplitSeq(text, "\n") {
			if strings.ContainsFunc(part, func(r rune) bool { return unicode.Is(unicode.Han, r) }) {
				failures = append(failures, fmt.Errorf("%s:%d: Han characters in %s", path, line, kind))
			}
			line++
		}
	}
	switch filepath.Ext(path) {
	case ".go":
		scanGoText(path, source, func(kind token.Token, text string, line int) {
			if kind == token.COMMENT {
				report(text, line, "Go comment")
			} else if kind == token.STRING && !strings.HasSuffix(path, "_test.go") && path != "pkg/channel/content/labels.go" {
				report(text, line, "Go string literal")
			}
		})
	case ".md":
		report(markdownProse(string(source)), 1, "Markdown prose")
	case ".ts", ".tsx", ".js", ".mjs", ".cjs":
		javascript := strings.HasSuffix(path, ".js") || strings.HasSuffix(path, ".mjs") || strings.HasSuffix(path, ".cjs")
		if javascript || strings.HasPrefix(path, "web/") {
			kind := "TypeScript comment"
			if javascript {
				kind = "JavaScript comment"
			}
			scanTypeScriptComments(string(source), strings.HasSuffix(path, ".tsx"), func(text string, line int) {
				report(text, line, kind)
			})
		}
	case ".html", ".svg", ".css":
		// UI literals and assets are outside this language round.
	default:
		if utf8.Valid(source) {
			report(string(source), 1, "script or configuration")
		}
	}
	return failures
}

func scanGoText(path string, source []byte, report func(token.Token, string, int)) {
	files := token.NewFileSet()
	parsed, _ := parser.ParseFile(files, path, source, parser.PackageClauseOnly|parser.ParseComments)
	if parsed != nil && ast.IsGenerated(parsed) {
		return
	}
	var scan scanner.Scanner
	file := files.AddFile(path, -1, len(source))
	scan.Init(file, source, nil, scanner.ScanComments)
	for {
		pos, kind, text := scan.Scan()
		switch kind {
		case token.EOF:
			return
		case token.COMMENT, token.STRING:
			report(kind, text, file.PositionFor(pos, false).Line)
		}
	}
}

// Preserve newlines when hiding code so diagnostics retain source line numbers.
func hideLanguageText(text string) string {
	return strings.Map(func(r rune) rune {
		if r == '\n' {
			return r
		}
		return ' '
	}, text)
}

var markdownListMarker = regexp.MustCompile(`^(?:[-+*]|[0-9]{1,9}[.)])[ \t]+`)
var markdownBlockBoundary = regexp.MustCompile(`^(?:#{1,6}(?:[ \t]|$)|(?:[-*_][ \t]*){3,}$|=+[ \t]*$|[|])`)
var markdownHTMLTag = regexp.MustCompile(`(?i)^</?([a-z][a-z0-9-]*)(?:[ \t/>]|$)`)

// Container prefixes affect fences, but stay in the output to preserve diagnostics.
func markdownContent(line string) (text string, quotes, indent int, list bool) {
	text = strings.TrimLeft(line, " \t")
	for strings.HasPrefix(text, ">") {
		quotes++
		line = strings.TrimPrefix(text, ">")
		line = strings.TrimPrefix(line, " ")
		text = strings.TrimLeft(line, " \t")
	}
	indent = len(line) - len(text)
	if marker := markdownListMarker.FindString(text); marker != "" {
		text = text[len(marker):]
		indent += len(marker)
		list = true
	}
	return
}

func markdownProse(source string) string {
	lines := strings.Split(source, "\n")
	var fence byte
	fenceSize, fenceQuotes, fenceIndent := 0, 0, 0
	htmlEnd := ""
	paragraph, previousQuotes, listIndent := 0, 0, 0
	flush := func(end int) {
		if end > paragraph {
			copy(lines[paragraph:end], strings.Split(markdownInlineProse(strings.Join(lines[paragraph:end], "\n")), "\n"))
		}
		paragraph = end
	}
	for i, line := range lines {
		trimmed, quotes, indent, list := markdownContent(line)
		blank := strings.TrimSpace(trimmed) == ""
		boundary := markdownBlockBoundary.MatchString(trimmed)
		if blank || boundary || list || quotes != previousQuotes {
			flush(i)
		}
		if quotes != previousQuotes || (!blank && indent < listIndent) {
			listIndent = 0
		}
		previousQuotes = quotes
		marker, size := markdownFence(trimmed)
		if fence != 0 && (quotes < fenceQuotes || (!blank && indent < fenceIndent) || (list && indent <= fenceIndent)) {
			fence = 0
		}
		if fence != 0 {
			lines[i] = hideLanguageText(line)
			paragraph = i + 1
			if quotes == fenceQuotes && !list && marker == fence && size >= fenceSize && strings.TrimSpace(trimmed[size:]) == "" {
				fence = 0
			}
			continue
		}
		if list {
			listIndent = indent
		}
		if htmlEnd == "\n" && blank {
			htmlEnd = ""
		}
		if htmlEnd == "" {
			switch {
			case strings.Contains(markdownInlineProse(trimmed), "<!--"):
				htmlEnd = "-->"
				lines[i] = markdownInlineProse(line)
			case strings.HasPrefix(trimmed, "<?"):
				htmlEnd = "?>"
			case strings.HasPrefix(trimmed, "<![CDATA["):
				htmlEnd = "]]>"
			case strings.HasPrefix(trimmed, "<!"):
				htmlEnd = ">"
			default:
				if tag := markdownHTMLTag.FindStringSubmatch(trimmed); tag != nil {
					switch strings.ToLower(tag[1]) {
					case "script", "pre", "style", "textarea":
						htmlEnd = "</" + strings.ToLower(tag[1]) + ">"
					default:
						htmlEnd = "\n"
					}
				}
			}
		}
		if htmlEnd != "" {
			flush(i)
			paragraph = i + 1
			if htmlEnd != "\n" && strings.Contains(strings.ToLower(lines[i]), htmlEnd) {
				htmlEnd = ""
			}
			continue
		}
		if size >= 3 && (marker != '`' || !strings.ContainsRune(trimmed[size:], '`')) {
			flush(i)
			fence, fenceSize, fenceQuotes = marker, size, quotes
			fenceIndent = listIndent
			lines[i] = hideLanguageText(line)
			paragraph = i + 1
			continue
		}
		if blank || boundary {
			flush(i + 1)
		}
	}
	flush(len(lines))
	return strings.Join(lines, "\n")
}

func markdownInlineProse(text string) string {
	var out strings.Builder
	for i := 0; i < len(text); {
		if strings.HasPrefix(text[i:], "<!--") {
			end := len(text)
			if close := strings.Index(text[i+4:], "-->"); close >= 0 {
				end = i + 4 + close + 3
			}
			out.WriteString(text[i:end])
			i = end
			continue
		}
		if text[i] == '\\' && i+1 < len(text) {
			out.WriteString(text[i : i+2])
			i += 2
			continue
		}
		if text[i] != '`' {
			out.WriteByte(text[i])
			i++
			continue
		}
		end := i
		for end < len(text) && text[end] == '`' {
			end++
		}
		close := end
		for close < len(text) {
			next := strings.IndexByte(text[close:], '`')
			if next < 0 {
				close = len(text)
				break
			}
			close += next
			run := close
			for run < len(text) && text[run] == '`' {
				run++
			}
			if run-close == end-i {
				break
			}
			close = run
		}
		if close == len(text) {
			out.WriteString(text[i:end])
			i = end
			continue
		}
		close += end - i
		out.WriteString(hideLanguageText(text[i:close]))
		i = close
	}
	return out.String()
}

func markdownFence(line string) (byte, int) {
	if len(line) == 0 || (line[0] != '`' && line[0] != '~') {
		return 0, 0
	}
	n := 0
	for n < len(line) && line[n] == line[0] {
		n++
	}
	return line[0], n
}
