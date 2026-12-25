package script

import (
	"strings"

	"github.com/vibeidle/morning/pkg/errors"
)

// ExtractCodeBlock extracts the first fenced JS/TS code block (ts, typescript, js, javascript) from a Markdown document.
func ExtractCodeBlock(markdown string) (code string, filename string, err error) {
	lines := strings.Split(strings.ReplaceAll(markdown, "\r\n", "\n"), "\n")
	for i := 0; i < len(lines); i++ {
		trimmed := strings.TrimLeft(lines[i], " ")
		indent := len(lines[i]) - len(trimmed)
		if indent > 3 || len(trimmed) < 3 {
			continue
		}
		fenceChar := trimmed[0]
		if fenceChar != '`' && fenceChar != '~' {
			continue
		}
		fenceLen := 0
		for fenceLen < len(trimmed) && trimmed[fenceLen] == fenceChar {
			fenceLen++
		}
		if fenceLen < 3 {
			continue
		}
		info := strings.TrimSpace(trimmed[fenceLen:])
		if fenceChar == '`' && strings.ContainsRune(info, '`') {
			continue
		}
		lang := strings.ToLower(info)
		if idx := strings.IndexAny(lang, " \t"); idx >= 0 {
			lang = lang[:idx]
		}
		var ext string
		switch lang {
		case "ts", "typescript":
			ext = "script.ts"
		case "js", "javascript":
			ext = "script.js"
		default:
			for i++; i < len(lines); i++ {
				if isClosingFence(lines[i], fenceChar, fenceLen) {
					break
				}
			}
			continue
		}
		var body []string
		closed := false
		for i++; i < len(lines); i++ {
			if isClosingFence(lines[i], fenceChar, fenceLen) {
				closed = true
				break
			}
			body = append(body, lines[i])
		}
		if !closed {
			return "", "", errors.ErrInvalidArgument.New("Unclosed script code block in document")
		}
		extracted := strings.Join(body, "\n")
		if strings.TrimSpace(extracted) == "" {
			return "", "", errors.ErrInvalidArgument.New("Script code block in document is empty")
		}
		return extracted, ext, nil
	}
	return "", "", errors.ErrInvalidArgument.New("Script document must contain a fenced ts or js code block")
}

func isClosingFence(line string, fenceChar byte, minLen int) bool {
	trimmed := strings.TrimLeft(line, " ")
	if len(line)-len(trimmed) > 3 || len(trimmed) < minLen {
		return false
	}
	count := 0
	for count < len(trimmed) && trimmed[count] == fenceChar {
		count++
	}
	if count < minLen {
		return false
	}
	return strings.TrimSpace(trimmed[count:]) == ""
}
