package cli

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"
	"unicode"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morningcli/ipc"
	"github.com/vibeidle/morning/internal/morningcli/platform"
	"github.com/vibeidle/morning/internal/morningcli/route"
	"github.com/vibeidle/morning/pkg/errors"
)

// RenderLocalAgents formats the managed local coding agents list for terminal or JSON output.
func RenderLocalAgents(w io.Writer, items []platform.LocalAgent, jsonOutput bool) error {
	if jsonOutput {
		return WriteContainer(w, map[string]any{"items": items}, "")
	}
	for _, item := range items {
		state := "disabled"
		if item.Enabled {
			state = item.ProcessState
		}
		detected := "not detected"
		if item.Available {
			detected = item.SourcePath
		}
		line := fmt.Sprintf("%-11s %-8s enabled=%v online=%v state=%s source=%s",
			escapeText(item.Title), escapeText(item.Agent), item.Enabled, item.Online, escapeText(state), escapeText(detected))
		if item.ProcessError != "" {
			line += " error=" + escapeText(item.ProcessError)
		}
		if _, err := fmt.Fprintln(w, line); err != nil {
			return err
		}
	}
	return nil
}

// writePathHelp writes usage, available flags, and direct child paths for a reachable path.
func writePathHelp(w io.Writer, help route.Help) error {
	if _, err := fmt.Fprintf(w, "Usage:\n  %s [flags]\n", help.Usage); err != nil {
		return err
	}
	if len(help.Flags) > 0 {
		if _, err := fmt.Fprint(w, "\nAvailable flags:\n"); err != nil {
			return err
		}
		for _, flag := range help.Flags {
			name := "--" + flag.Name
			if flag.Shorthand != "" {
				name = "-" + flag.Shorthand + ", --" + flag.Name
			}
			if flag.Type != "" {
				name += " " + flag.Type
			}
			if _, err := fmt.Fprintf(w, "  %-22s %s\n", name, flag.Usage); err != nil {
				return err
			}
		}
	}
	if len(help.Children) > 0 {
		if _, err := fmt.Fprint(w, "\nNext paths:\n"); err != nil {
			return err
		}
		for _, child := range help.Children {
			if _, err := fmt.Fprintf(w, "  %s\n", child); err != nil {
				return err
			}
		}
	}
	return nil
}

// RenderStatus defaults to human-readable sections; --json writes a single envelope.
func RenderStatus(w io.Writer, status *ipc.Status, jsonOutput bool) error {
	if jsonOutput {
		return WriteContainer(w, status, "")
	}
	daemon := status.Daemon
	if _, err := fmt.Fprintf(w, "daemon      %s pid=%d home=%s started=%s version=%s\n",
		escapeText(daemon.State), daemon.PID, escapeText(daemon.Home),
		escapeText(localTime(daemon.StartedAt)), escapeText(daemon.Version)); err != nil {
		return err
	}
	index := status.Index
	if p := index.Progress; p != nil {
		index.State += fmt.Sprintf(" indexed=%d discovered=%d", p.Indexed, p.Discovered)
		if !p.OldestIndexedAt.IsZero() {
			index.State += " oldestIndexedAt=" + p.OldestIndexedAt.Local().Format(time.RFC3339)
		}
	}
	if err := writeComponent(w, "index", index); err != nil {
		return err
	}
	agents := status.Agents.State
	if len(status.Agents.Providers) > 0 {
		names := make([]string, 0, len(status.Agents.Providers))
		for _, provider := range status.Agents.Providers {
			names = append(names, escapeText(provider))
		}
		agents += " providers=" + strings.Join(names, ",")
	}
	if err := writeLine(w, "agents", agents, status.Agents.Detail); err != nil {
		return err
	}
	if err := writeComponent(w, "channel", status.Channel); err != nil {
		return err
	}
	if err := writeComponent(w, "platform", status.Platform); err != nil {
		return err
	}
	return writeLine(w, "diagnostics", diagnosticsText(status.Diagnostics), "")
}

func writeComponent(w io.Writer, label string, component ipc.ComponentStatus) error {
	return writeLine(w, label, component.State, component.Detail)
}

func writeLine(w io.Writer, label, state, detail string) error {
	line := fmt.Sprintf("%-11s %s", label, escapeText(state))
	if detail != "" {
		line += " (" + escapeText(detail) + ")"
	}
	_, err := fmt.Fprintln(w, line)
	return err
}

func diagnosticsText(diagnostics ipc.Diagnostics) string {
	var parts []string
	appendCount := func(name string, value *int) {
		if value != nil {
			parts = append(parts, fmt.Sprintf("%s=%d", name, *value))
		}
	}
	appendCount("orphans", diagnostics.Orphans)
	appendCount("parseFailures", diagnostics.ParseFailures)
	appendCount("staleSources", diagnostics.StaleSources)
	appendCount("skippedRecords", diagnostics.SkippedRecords)
	appendCount("recordTooLarge", diagnostics.RecordTooLarge)
	if len(diagnostics.OrphanReasons) > 0 {
		names := make([]string, 0, len(diagnostics.OrphanReasons))
		for reason := range diagnostics.OrphanReasons {
			names = append(names, reason)
		}
		sort.Strings(names)
		reasons := make([]string, 0, len(names))
		for _, reason := range names {
			reasons = append(reasons, fmt.Sprintf("%s:%d", escapeText(reason), diagnostics.OrphanReasons[reason]))
		}
		parts = append(parts, "orphanReasons="+strings.Join(reasons, ","))
	}
	if len(parts) == 0 {
		return "unknown"
	}
	return strings.Join(parts, " ")
}

type jsonEnvelope struct {
	Code    string         `json:"code"`
	Data    jsontext.Value `json:"data,omitempty"`
	Message string         `json:"message,omitempty"`
}

// WriteContainer writes a success envelope, omitting empty data and message fields.
func WriteContainer(w io.Writer, data any, message string) error {
	envelope := jsonEnvelope{Code: "ok", Message: message}
	if data != nil {
		raw, err := json.Marshal(data, base.LocalTimes)
		if err != nil {
			return err
		}
		envelope.Data = raw
	}
	return writeJSONEnvelope(w, envelope)
}

// WriteFailure preserves a single failure envelope in --json mode; the caller still writes diagnostics to stderr.
func WriteFailure(w io.Writer, err error) {
	WriteFailureData(w, err, nil)
}

// WriteFailureData preserves a single failure envelope with optional structured data in --json mode.
func WriteFailureData(w io.Writer, err error, data any) {
	report := errors.Describe(err)
	if report == nil {
		return
	}
	message := report.Message
	if report.Detail != "" {
		message += ": " + report.Detail
	}
	envelope := jsonEnvelope{Code: report.Code, Message: message}
	if data != nil {
		if raw, marshalErr := json.Marshal(data, base.LocalTimes); marshalErr == nil {
			envelope.Data = raw
		}
	}
	_ = writeJSONEnvelope(w, envelope)
}

func writeEnvelope(w io.Writer, envelope ipc.Envelope) error {
	code := "ok"
	if envelope.Code != ipc.CodeOK {
		code = envelope.ErrorCode
		if code == "" {
			code = "common.internal"
		}
	}
	return writeJSONEnvelope(w, jsonEnvelope{Code: code, Data: envelope.Data, Message: envelope.Message})
}

func writeJSONEnvelope(w io.Writer, envelope jsonEnvelope) error {
	raw, err := json.Marshal(envelope)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(w, string(raw))
	return err
}

// escapeText escapes terminal control characters so source data cannot alter terminal state.
func escapeText(value string) string {
	var builder strings.Builder
	for _, r := range value {
		switch {
		case r == '\\':
			builder.WriteString(`\\`)
		case r >= 0x20 && r < 0x7f:
			builder.WriteRune(r)
		case r > 0x7f && !unicode.IsControl(r):
			builder.WriteRune(r)
		case r <= 0xff:
			fmt.Fprintf(&builder, `\x%02x`, r)
		default:
			fmt.Fprintf(&builder, `\u%04x`, r)
		}
	}
	return builder.String()
}
