package channel

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"

	"github.com/rs/zerolog"
)

// childStderr retains only a bounded candidate line; mu synchronizes writes, flush, and diagnostic reads across goroutines.
type childStderr struct {
	mu        sync.Mutex
	ctx       context.Context
	channel   string
	output    io.Writer
	line      []byte
	oversized bool
	failure   string
	redact    *strings.Replacer
}

// childRedactor replaces the longest overlapping credential first and does not rescan replacement text.
func childRedactor(env []string) *strings.Replacer {
	var values []string
	for _, entry := range env {
		_, value, _ := strings.Cut(entry, "=")
		if value != "" {
			values = append(values, value)
			for part := range strings.SplitSeq(value, "\n") {
				if part != "" {
					values = append(values, part)
				}
			}
			if encoded, err := json.Marshal(value); err == nil {
				values = append(values, string(encoded[1:len(encoded)-1]))
			}
			if encoded, err := json.Marshal(value, jsontext.EscapeForHTML(true), jsontext.EscapeForJS(true)); err == nil {
				values = append(values, string(encoded[1:len(encoded)-1]))
			}
		}
	}
	if len(values) == 0 {
		return nil
	}
	slices.SortFunc(values, func(a, b string) int { return len(b) - len(a) })
	pairs := make([]string, 0, len(values)*2)
	for _, value := range values {
		pairs = append(pairs, value, "[redacted]")
	}
	return strings.NewReplacer(pairs...)
}

// Write omits oversized lines when redacting so a split credential cannot leak across log records.
func (w *childStderr) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	n := len(p)
	for len(p) > 0 {
		part, rest, newline := bytes.Cut(p, []byte{'\n'})
		if w.oversized && w.redact != nil {
			part = nil
		}
		for len(part) > 0 {
			size := min(len(part), 4097-len(w.line))
			w.line = append(w.line, part[:size]...)
			part = part[size:]
			if len(w.line) > 4096 {
				w.oversized = true
				if w.redact == nil {
					w.logLocked()
				} else {
					w.line = []byte("[oversized stderr omitted]")
					w.logLocked()
					part = nil
				}
				w.line = nil
			}
		}
		if newline {
			if len(w.line) == 0 && !w.oversized {
				w.logLocked()
			}
			w.flushLocked()
			p = rest
		} else {
			break
		}
	}
	return n, nil
}

// logLocked redacts decoded JSON strings without modifying the original line used for diagnostics.
func (w *childStderr) logLocked() {
	text := string(w.line)
	if w.redact != nil {
		value := jsontext.Value(bytes.Clone(w.line))
		if value.Compact(jsontext.PreserveRawStrings(false)) == nil {
			text = string(value)
		}
		text = w.redact.Replace(text)
	}
	text = fmt.Sprintf("Channel %s: %s", w.channel, text)
	zerolog.Ctx(w.ctx).Info().Msg(text)
	if w.output != nil {
		_, _ = fmt.Fprintln(w.output, text)
	}
}

func (w *childStderr) flush() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.flushLocked()
}

func (w *childStderr) flushLocked() {
	if len(w.line) > 0 {
		w.logLocked()
		if !w.oversized {
			var value map[string]string
			if json.Unmarshal(w.line, &value) == nil && len(value) == 2 && value["code"] != "" && value["message"] != "" {
				w.failure = value["code"] + ": " + value["message"]
				if w.redact != nil {
					w.failure = w.redact.Replace(w.failure)
				}
			}
		}
	}
	w.line = nil
	w.oversized = false
}

// Failure returns the latest redacted structured exit diagnostic safely across goroutines.
func (w *childStderr) Failure() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.failure
}
