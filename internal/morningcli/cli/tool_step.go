package cli

import (
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"fmt"
	"io"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/vibeidle/morning/pkg/channel/content"
	channelmodel "github.com/vibeidle/morning/pkg/channel/model"
)

// toolStep is a display subset of tool block data, with the same fields as BlockData in the Web assistant-turn.tsx.
// Read keys individually: a malformed key is dropped without discarding the entire block.
type toolStep struct {
	Name      string
	Kind      string
	Title     string
	Error     string
	Output    *string
	Arguments jsontext.Value
	Truncated bool
}

func decodeToolStep(raw jsontext.Value) toolStep {
	var step toolStep
	var fields map[string]jsontext.Value
	if len(raw) == 0 || json.Unmarshal(raw, &fields) != nil {
		return step
	}
	text := func(key string) (string, bool) {
		value, ok := fields[key]
		if !ok {
			return "", false
		}
		var s string
		if json.Unmarshal(value, &s) != nil {
			return "", false
		}
		return s, true
	}
	flag := func(key string) bool {
		var b bool
		value, ok := fields[key]
		return ok && json.Unmarshal(value, &b) == nil && b
	}
	step.Name, _ = text("name")
	step.Kind, _ = text("kind")
	step.Title, _ = text("title")
	step.Error, _ = text("error")
	if output, ok := text("output"); ok {
		step.Output = &output
	}
	step.Arguments = fields["arguments"]
	step.Truncated = flag("argumentsTruncated") || flag("outputTruncated")
	return step
}

func renderSubmessages(w io.Writer, items []channelmodel.Submessage) error {
	if len(items) == 0 {
		_, err := fmt.Fprintln(w, "No submessages.")
		return err
	}
	var days dayGroups
	for index, item := range items {
		if index > 0 {
			if _, err := fmt.Fprintln(w); err != nil {
				return err
			}
		}
		if day := days.next(item.Time); day != "" {
			if _, err := fmt.Fprintln(w, day); err != nil {
				return err
			}
		}
		if err := renderSubmessage(w, item); err != nil {
			return err
		}
	}
	return nil
}

// renderSubmessage writes a heading with position, time, and type, followed by the body; it never writes raw data JSON.
// IM subitems such as inline forwards use the ordinary message renderer.
func renderSubmessage(w io.Writer, item channelmodel.Submessage) error {
	parts := []string{"#" + strconv.FormatInt(item.Position, 10)}
	if !item.Time.IsZero() {
		parts = append(parts, clockTime(item.Time))
	}
	switch item.Type {
	case "tool":
		step := decodeToolStep(item.Data)
		name := singleLine(step.Name)
		if name == "" {
			name = "Tool"
		}
		parts = append(parts, toolKindOf(step.Kind), escapeText(name))
		if item.Status != "" {
			parts = append(parts, escapeText(item.Status))
		}
		if _, err := fmt.Fprintln(w, strings.Join(parts, "  ")); err != nil {
			return err
		}
		return renderToolStep(w, item, step)
	case "text", "reasoning", "compaction", "notice":
		parts = append(parts, item.Type)
		if item.Status != "" && item.Status != "succeeded" {
			parts = append(parts, escapeText(item.Status))
		}
		if _, err := fmt.Fprintln(w, strings.Join(parts, "  ")); err != nil {
			return err
		}
		body := item.Content
		if body == "" {
			switch item.Type {
			case "reasoning":
				body = "Reasoning (content unavailable)"
			case "compaction":
				body = "Context compacted"
			}
		}
		return writeBody(w, body)
	default:
		parts = append(parts, escapeText(item.Type))
		if sender := senderLabel(item.SenderName, item.SenderID, false); sender != "" {
			parts = append(parts, escapeText(sender))
		}
		if _, err := fmt.Fprintln(w, strings.Join(parts, "  ")); err != nil {
			return err
		}
		message := channelmodel.Message{
			Type:        item.Type,
			Content:     item.Content,
			Media:       item.Media,
			Mentions:    item.Mentions,
			Submessages: item.Submessages,
		}
		return writeBody(w, content.Render(message, messagePayload(item.Payload)))
	}
}

// renderToolStep writes a summary (command, path, or query), then the result, matching Web ToolLine input/output/errors.
// Without a summary it shows the arguments as text or indented JSON instead.
func renderToolStep(w io.Writer, item channelmodel.Submessage, step toolStep) error {
	summary := toolSummary(toolKindOf(step.Kind), step)
	if summary == "" {
		summary = argumentText(step.Arguments)
	}
	if err := writeBody(w, clipOutput(summary)); err != nil {
		return err
	}
	switch {
	case step.Error != "":
		if err := writeBody(w, clipOutput("Error: "+step.Error)); err != nil {
			return err
		}
	case step.Output != nil:
		output := clipOutput(*step.Output)
		if output == "" {
			output = "(empty)"
		}
		if err := writeBody(w, output); err != nil {
			return err
		}
	case item.Status == "pending" || item.Status == "running":
		if _, err := fmt.Fprintln(w, "Waiting for result…"); err != nil {
			return err
		}
	}
	if step.Truncated || item.Truncated {
		if _, err := fmt.Fprintln(w, "Truncated; only the beginning is shown"); err != nil {
			return err
		}
	}
	return nil
}

// toolSummary extracts a one-line summary from arguments by category, falling back to the source title used by the Web.
func toolSummary(kind string, step toolStep) string {
	args := argumentObject(step.Arguments)
	var summary string
	switch kind {
	case "command":
		if command := pickArgument(args, "command", "cmd"); command != "" {
			summary = "$ " + command
		}
	case "read", "edit":
		summary = pickArgument(args, "file_path", "filePath", "path", "notebook_path")
	case "search":
		summary = pickArgument(args, "pattern", "query", "glob")
		if path := pickArgument(args, "path"); summary != "" && path != "" {
			summary += "  " + path
		}
	case "web":
		summary = pickArgument(args, "url", "query")
	default:
		summary = pickArgument(args, "description")
	}
	if summary == "" {
		summary = step.Title
	}
	return summary
}

func argumentObject(raw jsontext.Value) map[string]jsontext.Value {
	if raw.Kind() != '{' {
		return nil
	}
	var object map[string]jsontext.Value
	if json.Unmarshal(raw, &object) != nil {
		return nil
	}
	return object
}

// pickArgument returns the first nonempty string argument; string arrays (argv) are joined with spaces.
func pickArgument(args map[string]jsontext.Value, keys ...string) string {
	for _, key := range keys {
		value, ok := args[key]
		if !ok {
			continue
		}
		switch value.Kind() {
		case '"':
			var text string
			if json.Unmarshal(value, &text) == nil && strings.TrimSpace(text) != "" {
				return text
			}
		case '[':
			var list []string
			if json.Unmarshal(value, &list) == nil && len(list) > 0 {
				return strings.Join(list, " ")
			}
		}
	}
	return ""
}

// argumentText matches the Web argumentText: strings pass through unchanged and other values become indented JSON.
func argumentText(raw jsontext.Value) string {
	if len(raw) == 0 || raw.Kind() == 'n' {
		return ""
	}
	if raw.Kind() == '"' {
		var text string
		if json.Unmarshal(raw, &text) == nil {
			return text
		}
	}
	return indentJSON(raw)
}

// indentJSON indents JSON with two spaces, returning it unchanged if formatting fails.
func indentJSON(raw jsontext.Value) string {
	value := append(jsontext.Value(nil), raw...)
	if err := value.Indent(jsontext.WithIndent("  ")); err != nil {
		return string(raw)
	}
	return string(value)
}

// clipOutput is the sole long-text truncation for tool steps, limiting output to toolOutputLines lines or toolOutputBytes bytes,
// whichever is reached first, and marking truncation with ... on its own line.
func clipOutput(text string) string {
	text = strings.TrimRight(text, "\r\n")
	clipped := false
	lines := 0
	for i := 0; i < len(text); i++ {
		if text[i] == '\n' {
			lines++
			if lines == toolOutputLines {
				text = text[:i]
				clipped = true
				break
			}
		}
	}
	if len(text) > toolOutputBytes {
		cut := toolOutputBytes
		for cut > 0 && !utf8.RuneStart(text[cut]) {
			cut--
		}
		text = text[:cut]
		clipped = true
	}
	if clipped {
		text = strings.TrimRight(text, "\r\n") + "\n" + ellipsis
	}
	return text
}
