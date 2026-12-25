package cli

import (
	"net/http"
	"strings"

	"github.com/vibeidle/morning/internal/morningcli/ipc"
	"github.com/vibeidle/morning/internal/morningcli/route"
	"github.com/vibeidle/morning/pkg/errors"
)

// Human-readable mode rewrites diagnostics by the daemon envelope's HTTP category; --json keeps the original envelope and contract.
var (
	errRouteNotFound = errors.Define(
		"morningcli.not_found",
		errors.NotFound,
		"The requested record was not found",
		"",
	)
	errRouteUnsupported = errors.Define(
		"morningcli.unsupported",
		errors.Unavailable,
		"The source does not support this operation",
		"",
	)
)

// routeFailure maps daemon 404/501 failures to not found / unsupported without retry hints,
// and gives resource-specific commands to check IDs; other failures pass through unchanged.
func routeFailure(invocation route.Invocation, envelope *ipc.Envelope, err error) error {
	if envelope == nil {
		return err
	}
	message := strings.TrimSpace(envelope.Message)
	switch envelope.Code {
	case http.StatusNotFound:
		if strings.Contains(strings.ToLower(message), "tool not found") {
			return errRouteUnsupported.New("The Channel does not provide the tool for this path")
		}
		failure := errRouteNotFound.New(message)
		if hint := notFoundHint(invocation); hint != "" {
			return &hintedError{err: failure, hint: hint}
		}
		return failure
	case http.StatusNotImplemented:
		return errRouteUnsupported.New(message)
	}
	return err
}

// notFoundHint provides a command to list the parent resource for checking IDs.
func notFoundHint(invocation route.Invocation) string {
	r := invocation.Route
	ids := r.IDs
	switch r.Resource {
	case route.ResourceSession:
		return "List sessions to verify the ID: " + copyableCommand(r.ChannelID, nil, word("session"))
	case route.ResourceMessage, route.ResourceSubmessage, route.ResourceSubsession:
		if len(ids) > 0 {
			return "List messages to verify the IDs: " + copyableCommand(r.ChannelID, nil, word("session"), idPart(ids[0]), word("message"))
		}
	case route.ResourceChannel:
		return "List channels to verify the ID: morning channel"
	case route.ResourceContact, route.ResourceGroup, route.ResourceTool:
		if r.ChannelID != "" {
			return "List the directory to verify the ID: " + copyableCommand(r.ChannelID, nil, word(r.Resource))
		}
	case route.ResourceMember:
		if r.ChannelID != "" {
			return "List groups to verify the ID: " + copyableCommand(r.ChannelID, nil, word("group"))
		}
	}
	return ""
}

// hintedError adds a concrete next step for rendering; Describe reads the inner definition, then replaces its hint.
type hintedError struct {
	err  error
	hint string
}

func (e *hintedError) Error() string { return e.err.Error() }
func (e *hintedError) Unwrap() error { return e.err }

// describeText renders diagnostic text; hintedError's hint overrides the definition's generic hint.
func describeText(err error) string {
	report := errors.Describe(err)
	if hinted, ok := errors.AsType[*hintedError](err); ok && report != nil {
		copied := *report
		copied.Hint = hinted.hint
		return copied.Text()
	}
	return report.Text()
}

// ErrUnimplementedAction explicitly rejects the currently unimplemented create/send/cancel actions; callers exit with code 2.
var ErrUnimplementedAction = errors.Define(
	"morningcli.action_not_implemented",
	errors.Unavailable,
	"Operation is not implemented in this build",
	"This operation is not yet supported; run morning --help for supported commands.",
)
