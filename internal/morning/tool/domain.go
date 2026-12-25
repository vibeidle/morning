package tool

import (
	"encoding/json/jsontext"
	"slices"
	"strings"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// builtin declares a <domain>.<action> catalog tool; the domain is the first name segment.
// management marks tools reachable only from the trusted global management entry.
func builtin(id, name, description string, readOnly, management bool, timeout int64, schema string, tags ...string) agenttool.ToolDefinition {
	domain, _, _ := strings.Cut(id, ".")
	return agenttool.ToolDefinition{Domain: domain, ID: id, Name: name, Description: description, Tags: tags, ManagementOnly: management, ReadOnly: readOnly, TimeoutSeconds: timeout, InputSchema: jsontext.Value(schema)}
}

// managementTool declares a global-management tool with the default timeout.
func managementTool(id, domain, name, description string, readOnly bool, schema string) agenttool.ToolDefinition {
	return agenttool.ToolDefinition{Domain: domain, ID: id, Name: name, Description: description, ManagementOnly: true, ReadOnly: readOnly, TimeoutSeconds: 15, InputSchema: jsontext.Value(schema)}
}

// object builds a closed object schema from comma-joined properties.
func object(properties string, required ...string) string {
	out := `{"type":"object","properties":{` + properties + `}`
	if len(required) > 0 {
		out += `,"required":["` + strings.Join(required, `","`) + `"]`
	}
	return out + `,"additionalProperties":false}`
}

// enum renders a string enumeration property value.
func enum(values ...string) string {
	return `{"enum":["` + strings.Join(values, `","`) + `"]}`
}

const (
	str      = `{"type":"string"}`
	boolean  = `{"type":"boolean"}`
	anyValue = `{"type":"object"}`
	strList  = `{"type":"array","items":{"type":"string"}}`
	integer  = `{"type":"integer","minimum":0}`
	// page is the single forward cursor and size shared by list tools; the owning service bounds limit (1 to 500).
	page = `"cursor":{"type":"string"},"limit":{"type":"integer"}`
)

// invalidOp rejects an action outside the declared enumeration before any effect.
func invalidOp(op string) error {
	return agenttool.ArgumentFailure("Unsupported op " + op)
}

// requireGlobal limits an action of a shared tool to the trusted global management entry.
func requireGlobal(a Access) error {
	if !a.global {
		return errors.ErrPermissionDenied.New("This action requires the morning management chat")
	}
	return nil
}

// BuiltinCapabilityText renders the built-in domains in [model.BuiltinDomains] order with sorted actions, so the text is independent of registration order; * marks read-only actions.
func BuiltinCapabilityText(definitions []agenttool.ToolDefinition) string {
	actions := map[string][]string{}
	for _, d := range definitions {
		if !model.BuiltinToolNamespace(d.ID) {
			continue
		}
		domain, action, _ := strings.Cut(d.ID, ".")
		if d.ReadOnly {
			action += "*"
		}
		actions[domain] = append(actions[domain], action)
	}
	var out strings.Builder
	out.WriteString("Built-in tools (domain.action; * read-only):\n")
	for _, domain := range model.BuiltinDomains {
		if len(actions[domain]) > 0 {
			slices.Sort(actions[domain])
			out.WriteString(domain + ": " + strings.Join(actions[domain], " ") + "\n")
		}
	}
	return strings.TrimSuffix(out.String(), "\n")
}
