package chat

import (
	"strings"
	"unicode/utf8"
)

const (
	// titleRunes is the maximum character count for tool titles.
	titleRunes = 80
	// entryPage is the maximum entry count per Agent storage read.
	entryPage = 1000
)

// toolTitle takes the tool ID and the first line of arguments, truncated to 80 characters.
func toolTitle(id, args string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(args), "\n")
	title := id
	if line != "" && line != "{}" {
		title += " " + line
	}
	if utf8.RuneCountInString(title) > titleRunes {
		title = string([]rune(title)[:titleRunes-1]) + "…"
	}
	return title
}
