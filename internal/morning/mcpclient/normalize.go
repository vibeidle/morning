package mcpclient

import (
	"bytes"
	"encoding/base64"
	"encoding/json/jsontext"
	"encoding/json/v2"
	stderrors "errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/vibeidle/morning/pkg/errors"
)

const (
	MaxInstructionsBytes          = 4 * 1024
	MaxToolsPerServer             = 500
	MaxToolDescriptionBytes       = 2 * 1024
	MaxToolSchemaBytes            = 32 * 1024
	MaxResourcesPerServer         = 200
	MaxResourceTemplatesPerServer = 100
	MaxModelOutputBytes           = 20 * 1024
	MaxModelErrorOutputBytes      = 19 * 1024
	MaxResourcePreviewBytes       = 200 * 1024
)

var (
	defaultEmptyInputSchema = jsontext.Value(`{"type":"object","properties":{}}`)
	fallbackObjectSchema    = jsontext.Value(`{"type":"object"}`)
)

func isUIURI(uri string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(uri)), "ui://")
}

// BuildSnapshot constructs a bounded, normalized Snapshot from upstream MCP discovery results.
func BuildSnapshot(
	initRes *mcp.InitializeResult,
	tools []*mcp.Tool,
	resources []*mcp.Resource,
	templates []*mcp.ResourceTemplate,
	extraWarnings []string,
) Snapshot {
	var snap Snapshot
	var warnings []string

	if initRes != nil {
		snap.ProtocolVersion = initRes.ProtocolVersion
		if initRes.ServerInfo != nil {
			snap.ServerName = initRes.ServerInfo.Name
			snap.ServerVersion = initRes.ServerInfo.Version
		}
		if initRes.Capabilities != nil && initRes.Capabilities.Resources != nil {
			snap.ResourcesSupported = true
		}
		if initRes.Instructions != "" {
			inst, cut := truncateUTF8Prefix(initRes.Instructions, MaxInstructionsBytes)
			snap.Instructions = inst
			if cut > 0 {
				warnings = append(warnings, fmt.Sprintf("Server instructions truncated by %d bytes to %d bytes", cut, MaxInstructionsBytes))
			}
		}
	}

	validTools := make([]*mcp.Tool, 0, min(len(tools), MaxToolsPerServer))
	for _, t := range tools {
		if t == nil || strings.TrimSpace(t.Name) == "" {
			continue
		}
		validTools = append(validTools, t)
	}
	if len(validTools) > MaxToolsPerServer {
		warnings = append(warnings, fmt.Sprintf("Server exposed more than %d tools; truncated to %d", MaxToolsPerServer, MaxToolsPerServer))
		validTools = validTools[:MaxToolsPerServer]
	}
	if len(validTools) > 0 {
		snap.Tools = make([]ToolMeta, 0, len(validTools))
		for _, t := range validTools {
			meta, warn := normalizeToolMeta(t)
			snap.Tools = append(snap.Tools, meta)
			if warn != "" {
				warnings = append(warnings, warn)
			}
		}
	}

	filteredResources := make([]*mcp.Resource, 0, min(len(resources), MaxResourcesPerServer))
	for _, r := range resources {
		if r == nil || strings.TrimSpace(r.URI) == "" || isUIURI(r.URI) {
			continue
		}
		filteredResources = append(filteredResources, r)
	}
	if len(filteredResources) > MaxResourcesPerServer {
		warnings = append(warnings, fmt.Sprintf("Server exposed more than %d resources; truncated to %d", MaxResourcesPerServer, MaxResourcesPerServer))
		filteredResources = filteredResources[:MaxResourcesPerServer]
	}
	if len(filteredResources) > 0 {
		snap.Resources = make([]ResourceMeta, 0, len(filteredResources))
		for _, r := range filteredResources {
			snap.Resources = append(snap.Resources, ResourceMeta{
				URI:         r.URI,
				Name:        r.Name,
				Title:       r.Title,
				Description: truncateOnly(r.Description, MaxToolDescriptionBytes),
				MIMEType:    r.MIMEType,
			})
		}
	}

	filteredTemplates := make([]*mcp.ResourceTemplate, 0, min(len(templates), MaxResourceTemplatesPerServer))
	for _, rt := range templates {
		if rt == nil || strings.TrimSpace(rt.URITemplate) == "" || isUIURI(rt.URITemplate) {
			continue
		}
		filteredTemplates = append(filteredTemplates, rt)
	}
	if len(filteredTemplates) > MaxResourceTemplatesPerServer {
		warnings = append(warnings, fmt.Sprintf("Server exposed more than %d resource templates; truncated to %d", MaxResourceTemplatesPerServer, MaxResourceTemplatesPerServer))
		filteredTemplates = filteredTemplates[:MaxResourceTemplatesPerServer]
	}
	if len(filteredTemplates) > 0 {
		snap.ResourceTemplates = make([]ResourceTemplateMeta, 0, len(filteredTemplates))
		for _, rt := range filteredTemplates {
			snap.ResourceTemplates = append(snap.ResourceTemplates, ResourceTemplateMeta{
				URITemplate: rt.URITemplate,
				Name:        rt.Name,
				Title:       rt.Title,
				Description: truncateOnly(rt.Description, MaxToolDescriptionBytes),
				MIMEType:    rt.MIMEType,
			})
		}
	}

	for _, w := range extraWarnings {
		if trimmed := strings.TrimSpace(w); trimmed != "" {
			warnings = append(warnings, trimmed)
		}
	}
	if len(warnings) > 0 {
		snap.Warnings = warnings
	}
	return snap
}

// SanitizeSnapshot scrubs configured credentials echoed back in human-readable MCP discovery
// metadata before persisting a snapshot: server metadata, instructions, warnings, tool
// title/description, schema annotation description/title strings, and resource/template display
// fields are cleaned with the credential-only redactor, while executable protocol identifiers
// (tool names, resource URIs, URI templates, MIME types) and schema data keywords (const, enum,
// default, examples) remain verbatim.
func SanitizeSnapshot(snap Snapshot, redactor *SecretRedactor) Snapshot {
	if redactor == nil || redactor.replacer == nil {
		return snap
	}
	snap.ServerName = redactor.Redact(snap.ServerName)
	snap.ServerVersion = redactor.Redact(snap.ServerVersion)
	snap.Instructions = redactor.Redact(snap.Instructions)
	if len(snap.Warnings) > 0 {
		warnings := slices.Clone(snap.Warnings)
		for i := range warnings {
			warnings[i] = redactor.Redact(warnings[i])
		}
		snap.Warnings = warnings
	}
	if len(snap.Tools) > 0 {
		tools := slices.Clone(snap.Tools)
		for i := range tools {
			tools[i].Title = redactor.Redact(tools[i].Title)
			tools[i].Description = redactor.Redact(tools[i].Description)
			tools[i].InputSchema = sanitizeSchemaTextFields(tools[i].InputSchema, redactor)
			tools[i].OutputSchema = sanitizeSchemaTextFields(tools[i].OutputSchema, redactor)
		}
		snap.Tools = tools
	}
	if len(snap.Resources) > 0 {
		resources := slices.Clone(snap.Resources)
		for i := range resources {
			resources[i].Name = redactor.Redact(resources[i].Name)
			resources[i].Title = redactor.Redact(resources[i].Title)
			resources[i].Description = redactor.Redact(resources[i].Description)
		}
		snap.Resources = resources
	}
	if len(snap.ResourceTemplates) > 0 {
		templates := slices.Clone(snap.ResourceTemplates)
		for i := range templates {
			templates[i].Name = redactor.Redact(templates[i].Name)
			templates[i].Title = redactor.Redact(templates[i].Title)
			templates[i].Description = redactor.Redact(templates[i].Description)
		}
		snap.ResourceTemplates = templates
	}
	return snap
}

func sanitizeSchemaTextFields(raw jsontext.Value, redactor *SecretRedactor) jsontext.Value {
	if len(raw) == 0 || redactor == nil || redactor.replacer == nil {
		return raw
	}
	var doc any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return raw
	}
	if !sanitizeSchemaNode(doc, redactor) {
		return raw
	}
	encoded, err := json.Marshal(doc, json.Deterministic(true))
	if err != nil {
		return raw
	}
	val := jsontext.Value(encoded)
	if !val.IsValid() {
		return raw
	}
	_ = val.Compact()
	return val
}

func sanitizeSchemaNode(node any, redactor *SecretRedactor) bool {
	changed := false
	switch v := node.(type) {
	case map[string]any:
		for k, child := range v {
			switch k {
			case "const", "enum", "default", "examples":
				continue
			case "description", "title":
				if s, ok := child.(string); ok {
					if clean := redactor.Redact(s); clean != s {
						v[k] = clean
						changed = true
					}
					continue
				}
			}
			if sanitizeSchemaNode(child, redactor) {
				changed = true
			}
		}
	case []any:
		for _, item := range v {
			if sanitizeSchemaNode(item, redactor) {
				changed = true
			}
		}
	}
	return changed
}

func normalizeToolMeta(t *mcp.Tool) (ToolMeta, string) {
	title := t.Title
	if title == "" && t.Annotations != nil {
		title = t.Annotations.Title
	}
	var readOnlyHint *bool
	if t.Annotations != nil {
		v := t.Annotations.ReadOnlyHint
		readOnlyHint = &v
	}
	inputSchema, warn := normalizeInputSchema(t.Name, t.InputSchema)
	var outputSchema jsontext.Value
	if t.OutputSchema != nil {
		if raw, err := json.Marshal(t.OutputSchema); err == nil {
			val := jsontext.Value(raw)
			if val.IsValid() && len(val) <= MaxToolSchemaBytes {
				_ = val.Compact()
				outputSchema = val
			}
		}
	}
	return ToolMeta{
		Name:         t.Name,
		Title:        title,
		Description:  truncateOnly(t.Description, MaxToolDescriptionBytes),
		InputSchema:  inputSchema,
		OutputSchema: outputSchema,
		ReadOnlyHint: readOnlyHint,
	}, warn
}

func normalizeInputSchema(toolName string, rawSchema any) (jsontext.Value, string) {
	if rawSchema == nil {
		return cloneJSONValue(defaultEmptyInputSchema), ""
	}
	raw, err := json.Marshal(rawSchema)
	if err != nil {
		return cloneJSONValue(fallbackObjectSchema), fmt.Sprintf("Tool %q inputSchema could not be encoded; degraded to generic object schema", toolName)
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return cloneJSONValue(defaultEmptyInputSchema), ""
	}
	if len(trimmed) > MaxToolSchemaBytes {
		return cloneJSONValue(fallbackObjectSchema), fmt.Sprintf("Tool %q inputSchema exceeded %d bytes (%d bytes); degraded to generic object schema", toolName, MaxToolSchemaBytes, len(trimmed))
	}

	var obj map[string]jsontext.Value
	if err := json.Unmarshal(trimmed, &obj); err != nil || obj == nil {
		return cloneJSONValue(fallbackObjectSchema), fmt.Sprintf("Tool %q inputSchema is not a JSON object; degraded to generic object schema", toolName)
	}
	if len(obj) == 0 {
		return cloneJSONValue(defaultEmptyInputSchema), ""
	}
	if _, hasType := obj["type"]; !hasType {
		obj["type"] = jsontext.Value(`"object"`)
		remarshaled, err := json.Marshal(obj)
		if err != nil {
			return cloneJSONValue(fallbackObjectSchema), fmt.Sprintf("Tool %q inputSchema normalization failed; degraded to generic object schema", toolName)
		}
		trimmed = remarshaled
		if len(trimmed) > MaxToolSchemaBytes {
			return cloneJSONValue(fallbackObjectSchema), fmt.Sprintf("Tool %q inputSchema exceeded %d bytes; degraded to generic object schema", toolName, MaxToolSchemaBytes)
		}
	}

	if err := compileLocalJSONSchema(trimmed); err != nil {
		return cloneJSONValue(fallbackObjectSchema), fmt.Sprintf("Tool %q inputSchema failed validation; degraded to generic object schema", toolName)
	}

	val := jsontext.Value(trimmed)
	_ = val.Compact()
	return val, ""
}

func compileLocalJSONSchema(raw []byte) error {
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		return err
	}
	c := jsonschema.NewCompiler()
	c.UseLoader(denyExternalSchemaLoader{})
	const location = "https://morning.invalid/mcp-tool-schema"
	if err := c.AddResource(location, doc); err != nil {
		return err
	}
	_, err = c.Compile(location)
	return err
}

type denyExternalSchemaLoader struct{}

func (denyExternalSchemaLoader) Load(string) (any, error) {
	return nil, errors.ErrInvalidArgument.New("External schema references are not supported")
}

func cloneJSONValue(v jsontext.Value) jsontext.Value {
	out := make(jsontext.Value, len(v))
	copy(out, v)
	return out
}

// FormatToolResult normalizes an MCP CallToolResult according to CallModeModel or CallModeScript.
func FormatToolResult(res *mcp.CallToolResult, mode CallMode) (CallToolResult, error) {
	return FormatToolResultWithRedactor(res, mode, nil)
}

// FormatToolResultWithRedactor normalizes an MCP CallToolResult according to CallModeModel or CallModeScript.
// When res.IsError is true, text and structuredContent string fields are redacted BEFORE truncation or
// JSON encoding so secrets cannot leak across truncation boundaries or inside script error JSON.
func FormatToolResultWithRedactor(res *mcp.CallToolResult, mode CallMode, redactor *SecretRedactor) (CallToolResult, error) {
	if res == nil {
		if mode == CallModeScript {
			out := `{"text":""}`
			return CallToolResult{Output: out, TotalBytes: len(out)}, nil
		}
		return CallToolResult{}, nil
	}

	textParts := make([]string, 0, len(res.Content))
	for _, item := range res.Content {
		if part, ok := renderContentPart(item); ok {
			textParts = append(textParts, part)
		}
	}
	joined := strings.Join(textParts, "\n")

	var structuredRaw jsontext.Value
	if res.StructuredContent != nil {
		b, err := json.Marshal(res.StructuredContent)
		if err == nil {
			val := jsontext.Value(b)
			if val.IsValid() {
				_ = val.Compact()
				structuredRaw = val
			}
		}
	}

	if res.IsError && redactor != nil {
		joined = redactor.Redact(joined)
		structuredRaw = redactJSONStrings(structuredRaw, redactor)
	}

	if mode == CallModeScript {
		if res.IsError {
			payload := struct {
				IsError    bool           `json:"isError"`
				Text       string         `json:"text"`
				Structured jsontext.Value `json:"structured,omitempty"`
			}{
				IsError:    true,
				Text:       joined,
				Structured: structuredRaw,
			}
			b, err := json.Marshal(payload)
			if err != nil {
				return CallToolResult{}, errors.ErrInternal.Wrap(err, "Failed to encode MCP error result")
			}
			return CallToolResult{
				Output:     string(b),
				IsError:    true,
				TotalBytes: len(b),
			}, nil
		}
		if len(structuredRaw) > 0 {
			out := string(structuredRaw)
			return CallToolResult{Output: out, TotalBytes: len(out)}, nil
		}
		if len(textParts) == 1 {
			trimmed := strings.TrimSpace(textParts[0])
			if isJSONObjectOrArray(trimmed) {
				return CallToolResult{Output: trimmed, TotalBytes: len(trimmed)}, nil
			}
		}
		b, err := json.Marshal(struct {
			Text string `json:"text"`
		}{Text: joined})
		if err != nil {
			return CallToolResult{}, errors.ErrInternal.Wrap(err, "Failed to encode MCP tool result")
		}
		return CallToolResult{Output: string(b), TotalBytes: len(b)}, nil
	}

	if res.IsError {
		errText := joined
		if errText == "" && len(structuredRaw) > 0 {
			errText = string(structuredRaw)
		}
		if errText == "" {
			errText = "MCP tool returned an error"
		}
		out, trunc, total := truncateModelOutput(errText, MaxModelErrorOutputBytes)
		return CallToolResult{
			Output:         out,
			IsError:        true,
			TruncatedBytes: trunc,
			TotalBytes:     total,
		}, nil
	}

	raw := joined
	if len(structuredRaw) > 0 {
		raw = string(structuredRaw)
	}
	out, trunc, total := truncateModelOutput(raw, MaxModelOutputBytes)
	return CallToolResult{
		Output:         out,
		TruncatedBytes: trunc,
		TotalBytes:     total,
	}, nil
}

func redactJSONStrings(raw jsontext.Value, redactor *SecretRedactor) jsontext.Value {
	if len(raw) == 0 || redactor == nil || redactor.replacer == nil {
		return raw
	}
	fallback := func() jsontext.Value {
		if b, err := json.Marshal(redactor.Redact(string(raw))); err == nil {
			return jsontext.Value(b)
		}
		return jsontext.Value(`"[REDACTED]"`)
	}

	dec := jsontext.NewDecoder(bytes.NewReader(raw))
	var out bytes.Buffer
	enc := jsontext.NewEncoder(&out)
	for {
		tok, err := dec.ReadToken()
		if err != nil {
			if stderrors.Is(err, io.EOF) {
				break
			}
			return fallback()
		}
		if tok.Kind() == '"' {
			isObjectKey := false
			if depth := dec.StackDepth(); depth > 0 {
				kind, length := dec.StackIndex(depth)
				if kind == '{' && length%2 == 1 {
					isObjectKey = true
				}
			}
			if !isObjectKey {
				tok = jsontext.String(redactor.Redact(tok.String()))
			}
		}
		if err := enc.WriteToken(tok); err != nil {
			return fallback()
		}
	}
	val := jsontext.Value(bytes.TrimSpace(out.Bytes()))
	if val.IsValid() {
		_ = val.Compact()
		return val
	}
	return fallback()
}

func renderContentPart(item mcp.Content) (string, bool) {
	switch c := item.(type) {
	case nil:
		return "", false
	case *mcp.TextContent:
		if c == nil {
			return "", false
		}
		return c.Text, true
	case *mcp.ImageContent:
		if c == nil {
			return "", false
		}
		return fmt.Sprintf("[Image omitted: %s; not supported in text tool result]", firstNonEmpty(c.MIMEType, "unknown")), true
	case *mcp.AudioContent:
		if c == nil {
			return "", false
		}
		return fmt.Sprintf("[Audio omitted: %s; not supported in text tool result]", firstNonEmpty(c.MIMEType, "unknown")), true
	case *mcp.ResourceLink:
		if c == nil {
			return "", false
		}
		label := firstNonEmpty(c.Name, c.Title, c.URI)
		return fmt.Sprintf("[Resource link: %s (%s)]", label, c.URI), true
	case *mcp.EmbeddedResource:
		if c == nil || c.Resource == nil {
			return "", false
		}
		if len(c.Resource.Blob) > 0 {
			mime := firstNonEmpty(c.Resource.MIMEType, "application/octet-stream")
			b64Len := base64.StdEncoding.EncodedLen(len(c.Resource.Blob))
			return fmt.Sprintf("[Binary resource omitted: %s (%s, %d base64 chars)]", c.Resource.URI, mime, b64Len), true
		}
		return c.Resource.Text, true
	default:
		b, err := json.Marshal(item)
		if err != nil {
			return "", false
		}
		return string(b), true
	}
}

func isJSONObjectOrArray(s string) bool {
	if len(s) < 2 {
		return false
	}
	val := jsontext.Value(s)
	if !val.IsValid() {
		return false
	}
	kind := val.Kind()
	return kind == '{' || kind == '['
}

// FormatResourcePreview builds a bounded resource preview payload for the admin detail page:
// total text across all items is capped at 200 KiB (UTF-8 safe prefix truncation), and binary
// blobs return kind="binary" with decoded byte size without emitting raw base64.
func FormatResourcePreview(uri string, contents []*mcp.ResourceContents, latencyMs int64) ResourcePreviewResult {
	items := make([]ResourcePreviewItem, 0, len(contents))
	remaining := MaxResourcePreviewBytes

	for _, rc := range contents {
		if rc == nil {
			continue
		}
		itemURI := firstNonEmpty(rc.URI, uri)
		if len(rc.Blob) > 0 {
			items = append(items, ResourcePreviewItem{
				URI:       itemURI,
				MIMEType:  rc.MIMEType,
				Kind:      ResourceKindBinary,
				SizeBytes: int64(len(rc.Blob)),
			})
			continue
		}

		sizeBytes := int64(len(rc.Text))
		if len(rc.Text) <= remaining {
			items = append(items, ResourcePreviewItem{
				URI:       itemURI,
				MIMEType:  rc.MIMEType,
				Kind:      ResourceKindText,
				Text:      rc.Text,
				SizeBytes: sizeBytes,
			})
			remaining -= len(rc.Text)
			continue
		}

		kept, cut := truncateUTF8Prefix(rc.Text, remaining)
		items = append(items, ResourcePreviewItem{
			URI:            itemURI,
			MIMEType:       rc.MIMEType,
			Kind:           ResourceKindText,
			Text:           kept,
			Truncated:      cut > 0,
			TruncatedBytes: cut,
			SizeBytes:      sizeBytes,
		})
		remaining = 0
	}

	return ResourcePreviewResult{
		URI:       uri,
		Items:     items,
		LatencyMs: latencyMs,
	}
}

// FormatResourceForAgent formats resource contents for the mcp.resource_read tool.
func FormatResourceForAgent(uri string, contents []*mcp.ResourceContents, mode CallMode) (CallToolResult, error) {
	if mode == CallModeScript {
		type scriptResourceItem struct {
			URI       string `json:"uri"`
			MIMEType  string `json:"mimeType,omitempty"`
			Kind      string `json:"kind"`
			Text      string `json:"text,omitempty"`
			SizeBytes int64  `json:"sizeBytes"`
		}
		items := make([]scriptResourceItem, 0, len(contents))
		for _, rc := range contents {
			if rc == nil {
				continue
			}
			itemURI := firstNonEmpty(rc.URI, uri)
			if len(rc.Blob) > 0 {
				items = append(items, scriptResourceItem{
					URI:       itemURI,
					MIMEType:  rc.MIMEType,
					Kind:      ResourceKindBinary,
					SizeBytes: int64(len(rc.Blob)),
				})
				continue
			}
			items = append(items, scriptResourceItem{
				URI:       itemURI,
				MIMEType:  rc.MIMEType,
				Kind:      ResourceKindText,
				Text:      rc.Text,
				SizeBytes: int64(len(rc.Text)),
			})
		}
		b, err := json.Marshal(struct {
			URI   string               `json:"uri"`
			Items []scriptResourceItem `json:"items"`
		}{
			URI:   uri,
			Items: items,
		})
		if err != nil {
			return CallToolResult{}, errors.ErrInternal.Wrap(err, "Failed to encode MCP resource result")
		}
		return CallToolResult{Output: string(b), TotalBytes: len(b)}, nil
	}

	parts := make([]string, 0, len(contents))
	for _, rc := range contents {
		if rc == nil {
			continue
		}
		itemURI := firstNonEmpty(rc.URI, uri)
		if len(rc.Blob) > 0 {
			mime := firstNonEmpty(rc.MIMEType, "application/octet-stream")
			b64Len := base64.StdEncoding.EncodedLen(len(rc.Blob))
			parts = append(parts, fmt.Sprintf("[Binary resource omitted: %s (%s, %d base64 chars)]", itemURI, mime, b64Len))
			continue
		}
		parts = append(parts, rc.Text)
	}
	out, trunc, total := truncateModelOutput(strings.Join(parts, "\n"), MaxModelOutputBytes)
	return CallToolResult{
		Output:         out,
		TruncatedBytes: trunc,
		TotalBytes:     total,
	}, nil
}

func truncateOnly(s string, maxBytes int) string {
	out, _ := truncateUTF8Prefix(s, maxBytes)
	return out
}

func truncateUTF8Prefix(s string, maxBytes int) (string, int) {
	if maxBytes <= 0 {
		return "", len(s)
	}
	if len(s) <= maxBytes {
		return s, 0
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut], len(s) - cut
}

func truncateUTF8Suffix(s string, maxBytes int) string {
	if maxBytes <= 0 {
		return ""
	}
	if len(s) <= maxBytes {
		return s
	}
	start := len(s) - maxBytes
	for start < len(s) && !utf8.RuneStart(s[start]) {
		start++
	}
	return s[start:]
}

// TruncateModelOutput applies UTF-8 safe head+tail truncation capped at maxBytes (defaulting to
// MaxModelOutputBytes when maxBytes <= 0), returning the bounded text, omitted bytes, and original byte count.
func TruncateModelOutput(s string, maxBytes int) (out string, truncatedBytes int, totalBytes int) {
	if maxBytes <= 0 {
		maxBytes = MaxModelOutputBytes
	}
	return truncateModelOutput(s, maxBytes)
}

func truncateModelOutput(s string, maxBytes int) (out string, truncatedBytes int, totalBytes int) {
	totalBytes = len(s)
	if len(s) <= maxBytes {
		return s, 0, totalBytes
	}
	const markerFmt = "\n\n...[truncated %d bytes; use execute script to process large MCP outputs]...\n\n"
	const conservativeMarkerReserve = 128

	avail := max(maxBytes-conservativeMarkerReserve, 0)
	headBudget := avail / 2
	tailBudget := avail - headBudget
	head, _ := truncateUTF8Prefix(s, headBudget)
	tail := truncateUTF8Suffix(s[len(head):], tailBudget)
	omitted := len(s) - len(head) - len(tail)
	marker := fmt.Sprintf(markerFmt, omitted)

	if exactAvail := maxBytes - len(marker); exactAvail > avail {
		headBudget = exactAvail / 2
		tailBudget = exactAvail - headBudget
		head, _ = truncateUTF8Prefix(s, headBudget)
		tail = truncateUTF8Suffix(s[len(head):], tailBudget)
		omitted = len(s) - len(head) - len(tail)
		marker = fmt.Sprintf(markerFmt, omitted)
		for len(head)+len(marker)+len(tail) > maxBytes && len(tail) > 0 {
			tail = truncateUTF8Suffix(tail, len(tail)-1)
			omitted = len(s) - len(head) - len(tail)
			marker = fmt.Sprintf(markerFmt, omitted)
		}
	}
	return head + marker + tail, omitted, totalBytes
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}
