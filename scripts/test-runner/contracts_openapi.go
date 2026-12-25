package main

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

const applicationSpec = "internal/morning/docs/openapi.json"
const channelSpec = "docs/channel/openapi.json"

func checkRunConflictResponseSchemas(root string) error {
	raw, err := os.ReadFile(filepath.Join(root, applicationSpec))
	if err != nil {
		return err
	}
	type schema struct {
		Ref        string                    `json:"$ref"`
		Properties map[string]jsontext.Value `json:"properties"`
		Required   []string                  `json:"required"`
	}
	var doc struct {
		Paths map[string]map[string]struct {
			Responses map[string]struct {
				Content map[string]struct{ Schema schema }
			}
		}
		Components struct{ Schemas map[string]schema }
	}
	if err := json.Unmarshal(raw, &doc, json.MatchCaseInsensitiveNames(true)); err != nil {
		return err
	}
	const path = "/api/v1/automations/{automationID}/runs"
	ref := doc.Paths[path]["post"].Responses["409"].Content["application/json"].Schema.Ref
	container, exists := doc.Components.Schemas[strings.TrimPrefix(ref, "#/components/schemas/")]
	if !exists || slices.Contains(container.Required, "data") || !slices.Contains(container.Required, "code") {
		return fmt.Errorf("%s: conflict container = %+v (%s)", path, container, ref)
	}
	return nil
}

func checkContactGroupRespSchema(root string) error {
	data, err := os.ReadFile(filepath.Join(root, applicationSpec))
	if err != nil {
		return err
	}
	var document struct {
		Components struct {
			Schemas map[string]struct {
				Properties map[string]jsontext.Value
				Required   []string
			}
		}
	}
	if err := json.Unmarshal(data, &document, json.MatchCaseInsensitiveNames(true)); err != nil {
		return err
	}
	found := false
	for name, schema := range document.Components.Schemas {
		if name == "model.Contact" || strings.Contains(name, "Field[") || strings.HasPrefix(name, "outbox.") {
			return fmt.Errorf("internal model leaked into schema: %s", name)
		}
		if !strings.HasSuffix(name, ".ContactResp") || strings.Contains(name, "internal_base_model") {
			continue
		}
		found = true
		if !slices.Contains(schema.Required, "id") {
			return fmt.Errorf("source contact ID must be required")
		}
		for _, field := range []string{"name", "phones", "payload"} {
			var property struct {
				Type  string
				Items struct{ Type string }
			}
			if err := json.Unmarshal(schema.Properties[field], &property, json.MatchCaseInsensitiveNames(true)); err != nil {
				return err
			}
			if field == "name" && property.Type != "string" || field == "payload" && property.Type != "object" {
				return fmt.Errorf("wrong Resp shape for %s: %+v", field, property)
			}
			if field == "phones" && (property.Type != "array" || property.Items.Type != "string") {
				return fmt.Errorf("phones must be an array of strings")
			}
		}
	}
	if !found {
		return fmt.Errorf("no contact schema generated")
	}
	return nil
}

func checkProcessingQuerySchema(root string) error {
	data, err := os.ReadFile(filepath.Join(root, applicationSpec))
	if err != nil {
		return err
	}
	type parameter struct {
		Name     string
		In       string
		Required bool
		Schema   struct{ Type string }
	}
	var document struct {
		Paths map[string]map[string]struct{ Parameters []parameter }
	}
	if err := json.Unmarshal(data, &document, json.MatchCaseInsensitiveNames(true)); err != nil {
		return err
	}
	for _, tc := range []struct {
		path   string
		fields []string
	}{
		{"/api/v1/webhooks/{webhookID}/calls", []string{"after", "limit"}},
		{"/api/v1/directory", []string{"after", "before", "limit", "channelID", "kind", "keyword", "includeMembers", "strangersOnly", "recorded", "archived", "pinned", "collapsePersons", "sort"}},
	} {
		params := document.Paths[tc.path]["get"].Parameters
		for _, name := range tc.fields {
			i := slices.IndexFunc(params, func(p parameter) bool { return p.In == "query" && p.Name == name })
			if i < 0 {
				return fmt.Errorf("missing query parameter %s in %s", name, tc.path)
			}
		}
	}
	return nil
}

func checkMessageSchemas(root string) error {
	raw, err := os.ReadFile(filepath.Join(root, applicationSpec))
	if err != nil {
		return err
	}
	var doc struct {
		Components struct {
			Schemas map[string]struct {
				Properties map[string]struct {
					Type  string
					Items struct {
						Ref string `json:"$ref"`
					}
				}
			}
		}
	}
	if err := json.Unmarshal(raw, &doc, json.MatchCaseInsensitiveNames(true)); err != nil {
		return err
	}
	schema := doc.Components.Schemas["http.MessageResp"]
	for _, field := range []string{"media", "mentions", "subsessions"} {
		prop := schema.Properties[field]
		if prop.Type != "array" || prop.Items.Ref == "" {
			return fmt.Errorf("missing typed http.MessageResp.%s schema", field)
		}
	}
	return nil
}

func checkResponseSchemasBelongToTheirOperations(root string) error {
	want := map[string]string{
		"registerChannel": "RegistrationResp", "reportEvent": "EventsResp", "heartbeatChannel": "HeartbeatResp",
		"listChannels": "ChannelsResp", "getChannel": "ChannelResp",
		"listChannelTools": "ChannelToolsResp", "listChannelToolSpecs": "ChannelToolSpecsResp", "getChannelToolSpec": "ChannelToolSpecResp", "callChannelTool": "ChannelToolResultResp",
		"listToolCalls": "ToolCallsResp", "getToolCall": "ToolCallResp",
		"listContacts": "ContactsResp", "getContact": "ContactResp",
		"listGroups": "GroupsResp", "getGroup": "GroupResp", "listGroupMembers": "MembersResp",
		"syncChannel":         "SyncResp",
		"listChannelMessages": "MessagesResp", "listSourceMessages": "MessagesResp", "getSourceMessage": "MessageResp", "sendMessage": "SendDirectResp",
		"listOutbox": "OutboxListResp", "getOutbox": "OutboxTaskResp", "updateOutbox": "OutboxTaskResp",
		"listOutboxTargets": "OutboxTargetListResp", "retryOutbox": "OutboxTaskResp",
		"cancelOutbox":       "OutboxCancelResp",
		"listSourceSessions": "SessionsResp", "getSourceSession": "SessionResp", "getSubsession": "SubsessionResp",
		"getMe": "PrincipalResp", "getHealth": "HealthResp",
	}
	type schema struct {
		Ref        string            `json:"$ref"`
		Type       string            `json:"type"`
		Enum       []any             `json:"enum"`
		Properties map[string]schema `json:"properties"`
		Items      *schema           `json:"items"`
		Required   []string          `json:"required"`
		AllOf      []schema          `json:"allOf"`
	}
	var doc struct {
		Paths map[string]map[string]struct {
			OperationID string         `json:"operationId"`
			RequestBody jsontext.Value `json:"requestBody"`
			Responses   map[string]struct {
				Content map[string]struct {
					Schema schema `json:"schema"`
				} `json:"content"`
			} `json:"responses"`
		} `json:"paths"`
		Components struct {
			Schemas map[string]schema `json:"schemas"`
		} `json:"components"`
	}
	raw, err := os.ReadFile(filepath.Join(root, applicationSpec))
	if err != nil {
		return err
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return err
	}
	for _, operations := range doc.Paths {
		for _, op := range operations {
			target, ok := want[op.OperationID]
			if !ok {
				continue
			}
			if op.OperationID == "heartbeatChannel" && len(op.RequestBody) != 0 {
				return fmt.Errorf("heartbeatChannel must not declare requestBody: %s", op.RequestBody)
			}
			value := op.Responses["200"].Content["application/json"].Schema
			if value.Ref != "" {
				value = doc.Components.Schemas[strings.TrimPrefix(value.Ref, "#/components/schemas/")]
			}
			if len(value.Properties) != 3 || value.Properties["code"].Type != "string" || !slices.Equal(value.Properties["code"].Enum, []any{"ok"}) || value.Properties["message"].Type != "string" || !slices.Equal(value.Required, []string{"code"}) || len(value.AllOf) != 0 {
				return fmt.Errorf("%s has an invalid response container: %+v", op.OperationID, value)
			}
			data := value.Properties["data"]
			if element, array := strings.CutPrefix(target, "[]"); array {
				if data.Type != "array" || data.Items == nil {
					return fmt.Errorf("%s data must be an array", op.OperationID)
				}
				data, target = *data.Items, element
			}
			if data.Ref != "#/components/schemas/http."+target {
				return fmt.Errorf("%s data refers to %q, want %s", op.OperationID, data.Ref, target)
			}
			delete(want, op.OperationID)
		}
	}
	if len(want) != 0 {
		return fmt.Errorf("missing documented operations: %v", want)
	}
	// Error containers must not inherit one operation's success data schema.
	value := doc.Components.Schemas["http.Response"]
	if len(value.AllOf) != 0 || value.Properties["data"].Ref != "" {
		return fmt.Errorf("shared error response was polluted by success data")
	}
	return nil
}

func checkReadContractRequiredFields(root string) error {
	for _, file := range []string{applicationSpec, channelSpec} {
		raw, err := os.ReadFile(filepath.Join(root, file))
		if err != nil {
			return err
		}
		var doc struct {
			Components struct {
				Schemas map[string]struct {
					Properties map[string]struct {
						Type  string
						Items struct {
							Ref string `json:"$ref"`
						}
					}
					Required []string
				}
			}
		}
		if err := json.Unmarshal(raw, &doc, json.MatchCaseInsensitiveNames(true)); err != nil {
			return err
		}
		session := "Session"
		if file == applicationSpec {
			session = "http.SessionResp"
			if _, ok := doc.Components.Schemas["http.GroupResp"].Properties["members"]; ok {
				return fmt.Errorf("cached group metadata must not declare members")
			}
		}
		value := doc.Components.Schemas[session]
		if !slices.Contains(value.Required, "content") || value.Properties["content"].Type != "string" {
			return fmt.Errorf("%s: %s session must require content, including an empty string", file, session)
		}
	}
	return nil
}

func checkMessagePaginationSpecification(root string) error {
	for _, file := range []string{applicationSpec, channelSpec} {
		raw, err := os.ReadFile(filepath.Join(root, file))
		if err != nil {
			return err
		}
		var doc struct {
			Paths      map[string]map[string]struct{ Parameters []struct{ Name, In string } }
			Components struct {
				Schemas map[string]struct{ Properties map[string]jsontext.Value }
			}
		}
		if err := json.Unmarshal(raw, &doc, json.MatchCaseInsensitiveNames(true)); err != nil {
			return err
		}
		path := "/messages"
		if file == applicationSpec {
			path = "/api/v1/channels/{channelID}/messages"
		}
		names := []string{}
		if file == channelSpec {
			for name := range doc.Components.Schemas["MessageListArguments"].Properties {
				names = append(names, name)
			}
		}
		for _, p := range doc.Paths[path]["get"].Parameters {
			if p.In == "query" {
				names = append(names, p.Name)
			}
		}
		slices.Sort(names)
		want := []string{"sessionID", "subsessionID", "start", "end", "after", "limit", "before", "type", "senderID"}
		if file == applicationSpec {
			want = append(want, "keyword", "source")
		}
		slices.Sort(want)
		if !slices.Equal(names, want) {
			return fmt.Errorf("%s: %v", file, names)
		}
	}
	return nil
}

func checkNullableRequestSchemas(root string) error {
	raw, err := os.ReadFile(filepath.Join(root, applicationSpec))
	if err != nil {
		return err
	}
	var doc struct {
		Components struct {
			Schemas map[string]struct {
				Properties map[string]struct {
					AnyOf []struct {
						Type string `json:"type"`
					} `json:"anyOf"`
				} `json:"properties"`
			} `json:"schemas"`
		} `json:"components"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return err
	}
	for name, field := range map[string]string{
		"UpdateOutboxReq": "scheduledAt",
	} {
		variants := doc.Components.Schemas["http."+name].Properties[field].AnyOf
		if !slices.ContainsFunc(variants, func(v struct {
			Type string `json:"type"`
		}) bool {
			return v.Type == "null"
		}) {
			return fmt.Errorf("%s.%s does not accept null in OpenAPI", name, field)
		}
	}
	return nil
}

func checkOpenAPINamingAndCategories(root string) error {
	raw, err := os.ReadFile(filepath.Join(root, applicationSpec))
	if err != nil {
		return err
	}
	var spec struct {
		Tags []struct {
			Name        string `json:"name"`
			Description string `json:"description"`
		} `json:"tags"`
		Paths map[string]map[string]struct {
			Summary string   `json:"summary"`
			Tags    []string `json:"tags"`
		} `json:"paths"`
	}
	if err := json.Unmarshal(raw, &spec); err != nil {
		return err
	}
	want := []string{"General", "Authentication", "APIKey", "Morning chat", "Channel", "Channel access", "Outbox", "Webhook", "File", "Workspace", "Entity", "Automation", "Run", "Agent session", "Skill", "Tool", "Model", "System"}
	names := make([]string, 0, len(spec.Tags))
	for _, tag := range spec.Tags {
		names = append(names, tag.Name)
		if tag.Description == "" {
			return fmt.Errorf("missing category description: %s", tag.Name)
		}
	}
	if !slices.Equal(names, want) {
		return fmt.Errorf("category reading order: got %v, want %v", names, want)
	}
	for path, methods := range spec.Paths {
		for method, op := range methods {
			for _, tag := range op.Tags {
				if strings.HasPrefix(path, "/api/admin/") || strings.HasSuffix(tag, " Admin") {
					return fmt.Errorf("admin/user category mismatch: %s %s %s", method, path, tag)
				}
				if !slices.Contains(names, tag) {
					return fmt.Errorf("%s %s uses an undeclared category: %s", method, path, tag)
				}
				if strings.HasPrefix(path, "/api/channel") && tag != "Channel access" {
					return fmt.Errorf("channel upstream operation outside Channel access: %s %s", method, path)
				}
			}
			if path == "/health" || path == "/api/v1/events" || path == "/api/channel/tunnel" {
				continue
			}
			valid := true
			switch method {
			case "get":
				valid = strings.HasPrefix(op.Summary, "List ") || strings.HasPrefix(op.Summary, "Get ")
				if strings.HasSuffix(path, "}") {
					valid = strings.HasPrefix(op.Summary, "Get ")
				}
			case "put":
				valid = strings.HasPrefix(op.Summary, "Update ")
			case "delete":
				valid = strings.HasPrefix(op.Summary, "Delete ")
			}
			if !valid {
				return fmt.Errorf("inconsistent operation name: %s %s: %s", method, path, op.Summary)
			}
		}
	}
	return nil
}

func checkPaginationEnvelopeSpecification(root string) error {
	raw, err := os.ReadFile(filepath.Join(root, applicationSpec))
	if err != nil {
		return err
	}
	type schemaNode struct {
		Ref        string                    `json:"$ref"`
		Type       string                    `json:"type"`
		Enum       []jsontext.Value          `json:"enum"`
		MinLength  int                       `json:"minLength"`
		MaxLength  int                       `json:"maxLength"`
		Minimum    *float64                  `json:"minimum"`
		Maximum    *float64                  `json:"maximum"`
		Required   []string                  `json:"required"`
		Properties map[string]jsontext.Value `json:"properties"`
		AllOf      []schemaNode              `json:"allOf"`
	}
	var doc struct {
		Paths map[string]map[string]struct {
			Parameters []struct {
				Name   string     `json:"name"`
				In     string     `json:"in"`
				Schema schemaNode `json:"schema"`
			} `json:"parameters"`
			Responses map[string]struct {
				Content map[string]struct {
					Schema schemaNode `json:"schema"`
				} `json:"content"`
			} `json:"responses"`
		} `json:"paths"`
		Components struct {
			Schemas map[string]schemaNode `json:"schemas"`
		} `json:"components"`
	}
	if err := json.Unmarshal(raw, &doc, json.MatchCaseInsensitiveNames(true)); err != nil {
		return err
	}
	p := doc.Components.Schemas["http.PaginationResp"]
	if !slices.Equal(p.Required, []string{"has_more_after", "has_more_before"}) {
		return fmt.Errorf("PaginationResp required fields: %v", p.Required)
	}
	for _, key := range []string{"before_cursor", "after_cursor"} {
		var property struct {
			Type      string           `json:"type"`
			MinLength int              `json:"minLength"`
			AnyOf     []jsontext.Value `json:"anyOf"`
		}
		if err := json.Unmarshal(p.Properties[key], &property); err != nil || property.Type != "string" || property.MinLength != 1 || len(property.AnyOf) != 0 {
			return fmt.Errorf("PaginationResp.%s: optional cursor must be a non-null nonempty string: %+v (%v)", key, property, err)
		}
	}
	for name, s := range doc.Components.Schemas {
		if _, ok := s.Properties["pagination"]; !ok {
			continue
		}
		for _, key := range []string{"items", "pagination"} {
			if !slices.Contains(s.Required, key) {
				return fmt.Errorf("%s missing required %s", name, key)
			}
		}
	}

	var hasPagination func(node schemaNode, seen map[string]bool) bool
	hasPagination = func(node schemaNode, seen map[string]bool) bool {
		if node.Ref != "" {
			name := strings.TrimPrefix(node.Ref, "#/components/schemas/")
			if seen[name] {
				return false
			}
			seen[name] = true
			if target, ok := doc.Components.Schemas[name]; ok {
				return hasPagination(target, seen)
			}
			return false
		}
		for _, sub := range node.AllOf {
			if hasPagination(sub, seen) {
				return true
			}
		}
		if _, ok := node.Properties["pagination"]; ok {
			return true
		}
		if _, hasAfter := node.Properties["has_more_after"]; hasAfter {
			if _, hasBefore := node.Properties["has_more_before"]; hasBefore {
				return true
			}
		}
		if rawData, ok := node.Properties["data"]; ok {
			var dataNode schemaNode
			if json.Unmarshal(rawData, &dataNode) == nil {
				return hasPagination(dataNode, seen)
			}
		}
		return false
	}

	var paths []string
	for path := range doc.Paths {
		paths = append(paths, path)
	}
	slices.Sort(paths)
	var problems []error
	for _, path := range paths {
		op, ok := doc.Paths[path]["get"]
		if !ok {
			continue
		}
		resp200 := op.Responses["200"].Content["application/json"].Schema
		if !hasPagination(resp200, map[string]bool{}) {
			continue
		}
		for _, param := range op.Parameters {
			if param.In != "query" {
				continue
			}
			switch param.Name {
			case "sort":
				if path == "/api/v1/directory" {
					wantEnum := []string{"default", "activity", "refs", "name"}
					gotEnum := make([]string, 0, len(param.Schema.Enum))
					for _, rawVal := range param.Schema.Enum {
						var s string
						if json.Unmarshal(rawVal, &s) == nil {
							gotEnum = append(gotEnum, s)
						}
					}
					if !slices.Equal(gotEnum, wantEnum) {
						problems = append(problems, fmt.Errorf("GET %s: query param sort must declare enum %v (got %v)", path, wantEnum, gotEnum))
					}
					continue
				}
				problems = append(problems, fmt.Errorf("GET %s: paginated endpoint must not expose sort query parameter", path))
			case "after", "before":
				if param.Schema.Type != "string" || param.Schema.MaxLength != 8192 {
					problems = append(problems, fmt.Errorf("GET %s: query param %s must be string with maxLength 8192 (got type=%q maxLength=%d)", path, param.Name, param.Schema.Type, param.Schema.MaxLength))
				}
			case "limit":
				if param.Schema.Type != "integer" || param.Schema.Minimum == nil || *param.Schema.Minimum != 1 || param.Schema.Maximum == nil || *param.Schema.Maximum != 500 {
					problems = append(problems, fmt.Errorf("GET %s: query param limit must be integer with minimum 1 and maximum 500 (got type=%q min=%v max=%v)", path, param.Schema.Type, param.Schema.Minimum, param.Schema.Maximum))
				}
			}
		}
	}
	return errors.Join(problems...)
}

func checkHostResourceContract(root string) error {
	raw, err := os.ReadFile(filepath.Join(root, applicationSpec))
	if err != nil {
		return err
	}
	var spec struct {
		Paths      map[string]map[string]jsontext.Value `json:"paths"`
		Components struct {
			Schemas map[string]struct {
				Properties           map[string]jsontext.Value `json:"properties"`
				AdditionalProperties jsontext.Value            `json:"additionalProperties"`
				Required             []string                  `json:"required"`
			}
		} `json:"components"`
	}
	if err := json.Unmarshal(raw, &spec, json.MatchCaseInsensitiveNames(true)); err != nil {
		return err
	}
	for method, paths := range map[string][]string{
		"get":  {"/api/v1/directory", "/api/v1/identities/detail", "/api/v1/identities/references", "/api/v1/automations", "/api/v1/runs", "/api/v1/runs/{runID}", "/api/v1/outbox", "/api/v1/sessions/{channelID}/{sessionID}/context"},
		"put":  {"/api/v1/identities/note"},
		"post": {"/api/v1/automations", "/api/v1/automations/{automationID}/runs", "/api/v1/outbox", "/api/v1/call"},
	} {
		for _, path := range paths {
			if spec.Paths[path][method] == nil {
				return fmt.Errorf("missing %s %s", method, path)
			}
		}
	}
	for path := range spec.Paths {
		if strings.HasPrefix(path, "/api/v1/workspace/progress/") || strings.HasPrefix(path, "/api/v1/analysis/") {
			return fmt.Errorf("removed analysis endpoint: %s", path)
		}
	}
	var batch struct {
		RequestBody struct {
			Content map[string]struct {
				Schema struct {
					Ref string `json:"$ref"`
				} `json:"schema"`
			} `json:"content"`
		} `json:"requestBody"`
	}
	if err := json.Unmarshal(spec.Paths["/api/v1/workspace/batches"]["post"], &batch); err != nil {
		return fmt.Errorf("workspace batch request: %w", err)
	}
	body := spec.Components.Schemas[strings.TrimPrefix(batch.RequestBody.Content["application/json"].Schema.Ref, "#/components/schemas/")]
	if body.Properties["items"] == nil || body.Properties["progress"] != nil || string(body.AdditionalProperties) != "false" {
		return fmt.Errorf("neutral workspace batch must accept items and reject progress")
	}
	for name, fields := range map[string][]string{
		"IdentityDetailResp":         {"identityURI", "name", "kind", "channelID", "sourceID", "refCount"},
		"AutomationResp":             {"id", "subject", "action", "trigger"},
		"CreateAutomationReq":        {"name", "action"},
		"UpdateAutomationReq":        {"name", "action"},
		"AutomationAction":           {"kind", "tool", "input", "arguments"},
		"RunResp":                    {"id", "automationID", "originKind", "status"},
		"RunDetailResp":              {"config", "result", "steps", "stepsPagination"},
		"AutomationSessionStateResp": {"sessionID", "pendingMessageID", "skippedCount"},
	} {
		schema := spec.Components.Schemas["http."+name]
		for _, field := range fields {
			if schema.Properties[field] == nil {
				return fmt.Errorf("missing %s.%s", name, field)
			}
		}
	}
	context := spec.Components.Schemas["http.SessionContextResp"]
	if len(context.Properties) != 4 {
		return fmt.Errorf("SessionContextResp must contain only its four public fields: %v", context.Properties)
	}
	for _, name := range []string{"channelID", "sessionID", "messages", "automations"} {
		if context.Properties[name] == nil || !slices.Contains(context.Required, name) {
			return fmt.Errorf("session context must require %s", name)
		}
	}
	return nil
}

func checkChannelSubsessions(root string) error {
	raw, err := os.ReadFile(filepath.Join(root, channelSpec))
	if err != nil {
		return err
	}
	var document struct {
		Components struct {
			Schemas map[string]struct {
				Properties  map[string]map[string]any `json:"properties"`
				Description string                    `json:"description"`
			} `json:"schemas"`
		} `json:"components"`
	}
	if err := json.Unmarshal(raw, &document); err != nil {
		return err
	}
	message, ok := document.Components.Schemas["Message"]
	if !ok {
		return fmt.Errorf("schema Message missing")
	}
	subsessions, ok := message.Properties["subsessions"]
	if !ok {
		return fmt.Errorf("schema Message.subsessions missing")
	}
	if subsessions["type"] != "array" || subsessions["maxItems"] != float64(64) {
		return fmt.Errorf("subsessions shape = %v", subsessions)
	}
	items, ok := subsessions["items"].(map[string]any)
	ref, _ := items["$ref"].(string)
	if !ok || !strings.HasSuffix(ref, "/SubsessionSummary") {
		return fmt.Errorf("subsessions items = %v", subsessions["items"])
	}
	summary := document.Components.Schemas["SubsessionSummary"].Properties
	for _, field := range []string{"id", "name", "replyCount", "lastReplyTime", "createdAt"} {
		if _, ok := summary[field]; !ok {
			return fmt.Errorf("SubsessionSummary.%s missing", field)
		}
	}
	if summary["name"]["maxLength"] != float64(256) {
		return fmt.Errorf("SubsessionSummary.name = %v", summary["name"])
	}
	return nil
}

var (
	operationIDPattern = regexp.MustCompile(`^[a-z][A-Za-z0-9]*$`)
	forbiddenXMarkers  = map[string]bool{
		"x-nullable":      true,
		"x-closed-parent": true,
		"x-one-of":        true,
		"x-exclusive":     true,
		"x-schema-ref":    true,
		"x-sse-schema":    true,
	}
	// allowedBaseModelSchemas enumerates shared wire value types from internal/base/model
	// (whose Go package name is "model") that are intentionally referenced by OpenAPI DTOs.
	allowedBaseModelSchemas = map[string]bool{
		"model.ChannelEvent":      true,
		"model.ChannelPermission": true,
		"model.Media":             true,
		"model.Mention":           true,
	}
)

// checkOpenAPIHygiene enforces security OR-object shape, unique lowerCamelCase operationId,
// zero leaked generator x-* markers across both specs, no leaked internal/morning/model schemas,
// and no Response{data=...} or {file} annotations in internal/morning/http/*.go Swag comments.
func checkOpenAPIHygiene(root string) error {
	var problems []error

	appRaw, err := os.ReadFile(filepath.Join(root, applicationSpec))
	if err != nil {
		return err
	}
	var appDoc struct {
		Paths map[string]map[string]struct {
			OperationID string           `json:"operationId"`
			Security    []map[string]any `json:"security"`
		} `json:"paths"`
		Components struct {
			Schemas map[string]jsontext.Value `json:"schemas"`
		} `json:"components"`
	}
	if err := json.Unmarshal(appRaw, &appDoc); err != nil {
		return err
	}

	seenOpIDs := map[string]string{}
	var paths []string
	for path := range appDoc.Paths {
		paths = append(paths, path)
	}
	slices.Sort(paths)
	for _, path := range paths {
		methods := appDoc.Paths[path]
		var methodNames []string
		for m := range methods {
			methodNames = append(methodNames, m)
		}
		slices.Sort(methodNames)
		for _, method := range methodNames {
			op := methods[method]
			loc := fmt.Sprintf("%s %s", strings.ToUpper(method), path)
			for _, sec := range op.Security {
				if len(sec) > 1 {
					problems = append(problems, fmt.Errorf("%s: security object has %d schemes (AND instead of OR); use separate security objects", loc, len(sec)))
				}
			}
			if !operationIDPattern.MatchString(op.OperationID) {
				problems = append(problems, fmt.Errorf("%s: operationId %q must be lowerCamelCase matching %s", loc, op.OperationID, operationIDPattern.String()))
			} else if prev, dup := seenOpIDs[op.OperationID]; dup {
				problems = append(problems, fmt.Errorf("%s: duplicate operationId %q (already used by %s)", loc, op.OperationID, prev))
			} else {
				seenOpIDs[op.OperationID] = loc
			}
		}
	}

	var schemaNames []string
	for name := range appDoc.Components.Schemas {
		schemaNames = append(schemaNames, name)
	}
	slices.Sort(schemaNames)
	for _, name := range schemaNames {
		if strings.HasPrefix(name, "internal_morning_model.") || (strings.HasPrefix(name, "model.") && !allowedBaseModelSchemas[name]) {
			problems = append(problems, fmt.Errorf("components.schemas.%s: internal model must not leak into OpenAPI schemas", name))
		}
	}

	for _, specRel := range []string{applicationSpec, channelSpec} {
		raw, err := os.ReadFile(filepath.Join(root, specRel))
		if err != nil {
			if os.IsNotExist(err) && specRel == channelSpec {
				continue
			}
			return err
		}
		var tree any
		if err := json.Unmarshal(raw, &tree); err != nil {
			return fmt.Errorf("%s: %w", specRel, err)
		}
		collectLeakedXMarkers(specRel, "", tree, &problems)
	}

	httpDir := filepath.Join(root, "internal", "morning", "http")
	if entries, err := os.ReadDir(httpDir); err == nil {
		for _, entry := range entries {
			if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") || strings.HasSuffix(entry.Name(), "_test.go") {
				continue
			}
			rel := "internal/morning/http/" + entry.Name()
			data, err := os.ReadFile(filepath.Join(httpDir, entry.Name()))
			if err != nil {
				return err
			}
			for i, line := range strings.Split(string(data), "\n") {
				trimmed := strings.TrimSpace(line)
				if !strings.HasPrefix(trimmed, "//") || !strings.Contains(trimmed, "@") {
					continue
				}
				if strings.Contains(trimmed, "Response{data=") {
					problems = append(problems, fmt.Errorf("%s:%d: Swag annotation must use SuccessResp[T]/FailureResp[T] instead of Response{data=...}", rel, i+1))
				}
				if strings.Contains(trimmed, "{file}") {
					problems = append(problems, fmt.Errorf("%s:%d: Swag annotation must not use {file}; use {string} binary or explicit schema", rel, i+1))
				}
			}
		}
	} else if !os.IsNotExist(err) {
		return err
	}

	return errors.Join(problems...)
}

func collectLeakedXMarkers(specRel, loc string, value any, problems *[]error) {
	switch v := value.(type) {
	case map[string]any:
		keys := make([]string, 0, len(v))
		for k := range v {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		for _, k := range keys {
			childLoc := k
			if loc != "" {
				childLoc = loc + "." + k
			}
			if forbiddenXMarkers[k] {
				*problems = append(*problems, fmt.Errorf("%s: leaked generator marker %q at %s", specRel, k, childLoc))
			}
			collectLeakedXMarkers(specRel, childLoc, v[k], problems)
		}
	case []any:
		for i, item := range v {
			collectLeakedXMarkers(specRel, fmt.Sprintf("%s[%d]", loc, i), item, problems)
		}
	}
}

// checkChannelStandardToolsParity asserts exact set equality between Tool* string constants in
// pkg/channel/model/tool.go and StandardToolCall entries in docs/channel/openapi.json.
func checkChannelStandardToolsParity(root string) error {
	toolPath := filepath.Join(root, "pkg", "channel", "model", "tool.go")
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, toolPath, nil, parser.SkipObjectResolution)
	if err != nil {
		return err
	}
	goTools := map[string]bool{}
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.CONST {
			continue
		}
		for _, spec := range gen.Specs {
			vs, ok := spec.(*ast.ValueSpec)
			if !ok {
				continue
			}
			for i, name := range vs.Names {
				if !strings.HasPrefix(name.Name, "Tool") || i >= len(vs.Values) {
					continue
				}
				lit, ok := vs.Values[i].(*ast.BasicLit)
				if !ok || lit.Kind != token.STRING {
					continue
				}
				val, err := strconv.Unquote(lit.Value)
				if err != nil {
					continue
				}
				goTools[val] = true
			}
		}
	}
	if len(goTools) == 0 {
		return fmt.Errorf("pkg/channel/model/tool.go: no Tool* constants discovered")
	}

	raw, err := os.ReadFile(filepath.Join(root, channelSpec))
	if err != nil {
		return err
	}
	var doc struct {
		Components struct {
			Schemas map[string]struct {
				OneOf []struct {
					Properties map[string]struct {
						Const any `json:"const"`
					} `json:"properties"`
				} `json:"oneOf"`
			} `json:"schemas"`
		} `json:"components"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return err
	}
	specTools := map[string]bool{}
	for _, entry := range doc.Components.Schemas["StandardToolCall"].OneOf {
		if name, ok := entry.Properties["name"].Const.(string); ok && name != "" {
			specTools[name] = true
		}
	}
	if len(specTools) == 0 {
		return fmt.Errorf("%s: StandardToolCall.oneOf has no tool names", channelSpec)
	}

	var goList, specList []string
	for name := range goTools {
		goList = append(goList, name)
	}
	for name := range specTools {
		specList = append(specList, name)
	}
	slices.Sort(goList)
	slices.Sort(specList)
	if !slices.Equal(goList, specList) {
		return fmt.Errorf("StandardToolCall mismatch: pkg/channel/model/tool.go=%v docs/channel/openapi.json=%v", goList, specList)
	}
	return nil
}
