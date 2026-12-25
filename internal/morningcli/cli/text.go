package cli

import (
	"fmt"
	"io"
	"strings"
	"time"
	"unicode"
)

const (
	// nameColumns limits name display width in lists; IDs are never truncated.
	nameColumns = 40
	// sessionPreviewChars limits body preview characters in session lists.
	sessionPreviewChars = 300
	// toolOutputLines and toolOutputBytes limit tool step input/output; the first limit reached applies.
	toolOutputLines = 20
	toolOutputBytes = 4096
	// ellipsis is the shared truncation marker in human-readable output; --json always preserves complete values.
	ellipsis = "..."

	dayLayout      = "2006-01-02"
	clockLayout    = "15:04:05"
	dateTimeLayout = "2006-01-02 15:04:05"
)

// nowFunc is the clock used to time running turns; tests replace it with a fixed time.
var nowFunc = time.Now

// escapeLine escapes one line like escapeText but preserves tabs, keeping code and tool output from becoming \x09.
func escapeLine(value string) string {
	parts := strings.Split(value, "\t")
	for i, part := range parts {
		parts[i] = escapeText(part)
	}
	return strings.Join(parts, "\t")
}

// textLines splits and escapes text line by line; newlines remain line boundaries instead of appearing as \x0a.
func textLines(text string) []string {
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	for i, line := range lines {
		lines[i] = escapeLine(line)
	}
	return lines
}

// writeBody writes the body line by line unchanged; an empty body writes no lines.
func writeBody(w io.Writer, text string) error {
	if text == "" {
		return nil
	}
	for _, line := range textLines(text) {
		if _, err := fmt.Fprintln(w, line); err != nil {
			return err
		}
	}
	return nil
}

// singleLine collapses newlines and consecutive whitespace into one space for names in heading lines.
func singleLine(value string) string {
	return strings.Join(strings.Fields(value), " ")
}

// displayWidth returns terminal column width: East Asian wide characters occupy 2 columns and combining marks occupy 0.
func displayWidth(value string) int {
	width := 0
	for _, r := range value {
		width += runeWidth(r)
	}
	return width
}

// truncateWidth truncates by display width and appends ...; the marker occupies 3 columns and the result does not exceed columns.
func truncateWidth(value string, columns int) string {
	if displayWidth(value) <= columns {
		return value
	}
	limit := columns - displayWidth(ellipsis)
	var builder strings.Builder
	used := 0
	for _, r := range value {
		width := runeWidth(r)
		if used+width > limit {
			break
		}
		builder.WriteRune(r)
		used += width
	}
	return builder.String() + ellipsis
}

func runeWidth(r rune) int {
	switch {
	case unicode.Is(unicode.Mn, r), unicode.Is(unicode.Me, r), unicode.Is(unicode.Cf, r):
		return 0
	case isWide(r):
		return 2
	default:
		return 1
	}
}

// wideRanges contains the main East Asian Wide/Fullwidth ranges and common emoji ranges.
var wideRanges = [][2]rune{
	{0x1100, 0x115F}, {0x231A, 0x231B}, {0x2329, 0x232A}, {0x23E9, 0x23EC}, {0x23F0, 0x23F0},
	{0x23F3, 0x23F3}, {0x25FD, 0x25FE}, {0x2614, 0x2615}, {0x2648, 0x2653}, {0x267F, 0x267F},
	{0x2693, 0x2693}, {0x26A1, 0x26A1}, {0x26AA, 0x26AB}, {0x26BD, 0x26BE}, {0x26C4, 0x26C5},
	{0x26CE, 0x26CE}, {0x26D4, 0x26D4}, {0x26EA, 0x26EA}, {0x26F2, 0x26F3}, {0x26F5, 0x26F5},
	{0x26FA, 0x26FA}, {0x26FD, 0x26FD}, {0x2705, 0x2705}, {0x270A, 0x270B}, {0x2728, 0x2728},
	{0x274C, 0x274C}, {0x274E, 0x274E}, {0x2753, 0x2755}, {0x2757, 0x2757}, {0x2795, 0x2797},
	{0x27B0, 0x27B0}, {0x27BF, 0x27BF}, {0x2B1B, 0x2B1C}, {0x2B50, 0x2B50}, {0x2B55, 0x2B55},
	{0x2E80, 0x303E}, {0x3041, 0x33FF}, {0x3400, 0x4DBF}, {0x4E00, 0x9FFF}, {0xA000, 0xA4CF},
	{0xA960, 0xA97F}, {0xAC00, 0xD7A3}, {0xF900, 0xFAFF}, {0xFE10, 0xFE19}, {0xFE30, 0xFE6F},
	{0xFF00, 0xFF60}, {0xFFE0, 0xFFE6}, {0x1F300, 0x1F64F}, {0x1F680, 0x1F6FF}, {0x1F900, 0x1F9FF},
	{0x20000, 0x2FFFD}, {0x30000, 0x3FFFD},
}

func isWide(r rune) bool {
	for _, span := range wideRanges {
		if r >= span[0] && r <= span[1] {
			return true
		}
	}
	return false
}

// clockTime is the local hours, minutes, and seconds used in lists.
func clockTime(t time.Time) string {
	return t.Local().Format(clockLayout)
}

// dateTime is the full local time for details; a zero value returns an empty string so the field is omitted.
func dateTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.Local().Format(dateTimeLayout)
}

// dayGroups emits a YYYY-MM-DD date line when a list crosses days; unknown times do not start a new group.
type dayGroups struct {
	last string
}

func (g *dayGroups) next(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	day := t.Local().Format(dayLayout)
	if day == g.last {
		return ""
	}
	g.last = day
	return day
}

// recordHeader creates a [tag]Name(ID) heading, preserving the full ID for direct use in the next command.
func recordHeader(tag, name, id string) string {
	var builder strings.Builder
	if tag != "" {
		builder.WriteString("[" + escapeText(tag) + "]")
	}
	builder.WriteString(escapeText(name))
	builder.WriteString("(" + escapeText(id) + ")")
	return builder.String()
}

type field struct {
	label string
	value string
}

// writeFields writes nonempty fields left-aligned as "key:", without leading indentation.
func writeFields(w io.Writer, fields []field) error {
	for _, item := range fields {
		if err := writeField(w, item.label, item.value); err != nil {
			return err
		}
	}
	return nil
}

// writeField writes one field, aligning continuation lines with the first value line and omitting empty values.
func writeField(w io.Writer, label, value string) error {
	if value == "" {
		return nil
	}
	key := fmt.Sprintf("%-15s ", label+":")
	indent := strings.Repeat(" ", len(key))
	for i, line := range textLines(value) {
		prefix := indent
		if i == 0 {
			prefix = key
		}
		text := prefix + line
		if line == "" {
			text = strings.TrimRight(prefix, " ")
		}
		if _, err := fmt.Fprintln(w, text); err != nil {
			return err
		}
	}
	return nil
}

// pairsLine lays out a list record's key fields on one line as "key: value  key: value", omitting empty values.
func pairsLine(fields ...field) string {
	parts := make([]string, 0, len(fields))
	for _, item := range fields {
		if item.value == "" {
			continue
		}
		parts = append(parts, item.label+": "+escapeText(singleLine(item.value)))
	}
	return strings.Join(parts, "  ")
}

// writePairs writes the key fields line only when fields exist.
func writePairs(w io.Writer, fields ...field) error {
	line := pairsLine(fields...)
	if line == "" {
		return nil
	}
	_, err := fmt.Fprintln(w, line)
	return err
}
