package mcpclient

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestBuildSnapshotNormalizationAndLimits(t *testing.T) {
	t.Parallel()

	longInst := strings.Repeat("指令内容", 2000)
	hugeDesc := strings.Repeat("工具说明", 1000)

	oversizedSchema := map[string]any{
		"type": "object",
		"properties": map[string]any{
			"blob": map[string]any{
				"type":        "string",
				"description": strings.Repeat("x", MaxToolSchemaBytes+100),
			},
		},
	}
	badSchema := map[string]any{
		"type": 12345,
	}
	missingTypeSchema := map[string]any{
		"properties": map[string]any{
			"q": map[string]any{"type": "string"},
		},
	}

	initRes := &mcp.InitializeResult{
		ProtocolVersion: ProtocolVersion,
		ServerInfo:      &mcp.Implementation{Name: "kb", Version: "1.0.0"},
		Capabilities:    &mcp.ServerCapabilities{Resources: &mcp.ResourceCapabilities{}},
		Instructions:    longInst,
	}

	tools := []*mcp.Tool{
		{
			Name:        "empty_schema",
			Description: hugeDesc,
			Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, Title: "Empty Title"},
		},
		{
			Name:        "missing_type",
			InputSchema: missingTypeSchema,
		},
		{
			Name:        "oversized",
			InputSchema: oversizedSchema,
		},
		{
			Name:        "invalid_schema",
			InputSchema: badSchema,
		},
	}

	resources := []*mcp.Resource{
		{URI: "ui://panel/main", Name: "UI Panel"},
		{URI: "UI://Panel/Upper", Name: "UI Upper"},
		{URI: "kb://doc/1", Name: "Doc 1", MIMEType: "text/plain"},
	}
	templates := []*mcp.ResourceTemplate{
		{URITemplate: "ui://widget/{id}", Name: "UI Widget"},
		{URITemplate: "kb://doc/{id}", Name: "Doc Template", MIMEType: "text/markdown"},
	}

	snap := BuildSnapshot(initRes, tools, resources, templates, []string{"custom warning"})

	if snap.ProtocolVersion != ProtocolVersion || snap.ServerName != "kb" || snap.ServerVersion != "1.0.0" {
		t.Fatalf("unexpected server metadata: %+v", snap)
	}
	if !snap.ResourcesSupported {
		t.Fatal("expected ResourcesSupported=true")
	}
	if len(snap.Instructions) > MaxInstructionsBytes || !utf8.ValidString(snap.Instructions) {
		t.Fatalf("instructions not UTF-8 safely truncated: len=%d valid=%v", len(snap.Instructions), utf8.ValidString(snap.Instructions))
	}
	if len(snap.Tools) != 4 {
		t.Fatalf("expected 4 tools, got %d", len(snap.Tools))
	}

	t0 := snap.Tools[0]
	if string(t0.InputSchema) != `{"type":"object","properties":{}}` {
		t.Errorf("tool 0 schema = %s", string(t0.InputSchema))
	}
	if t0.ReadOnlyHint == nil || !*t0.ReadOnlyHint {
		t.Errorf("tool 0 expected ReadOnlyHint=true")
	}
	if t0.Title != "Empty Title" {
		t.Errorf("tool 0 title = %q, want Empty Title", t0.Title)
	}
	if len(t0.Description) > MaxToolDescriptionBytes || !utf8.ValidString(t0.Description) {
		t.Errorf("tool 0 description not safely truncated: len=%d", len(t0.Description))
	}

	// Tool 1: missing type gets "type":"object" added.
	var t1Schema map[string]any
	if err := json.Unmarshal(snap.Tools[1].InputSchema, &t1Schema); err != nil {
		t.Fatalf("unmarshal tool 1 schema: %v", err)
	}
	if t1Schema["type"] != "object" {
		t.Errorf("tool 1 schema type = %v, want object", t1Schema["type"])
	}

	if string(snap.Tools[2].InputSchema) != `{"type":"object"}` {
		t.Errorf("oversized tool schema = %s, want fallback object", string(snap.Tools[2].InputSchema))
	}
	if string(snap.Tools[3].InputSchema) != `{"type":"object"}` {
		t.Errorf("bad tool schema = %s, want fallback object", string(snap.Tools[3].InputSchema))
	}

	if len(snap.Resources) != 1 || snap.Resources[0].URI != "kb://doc/1" {
		t.Errorf("unexpected resources: %+v", snap.Resources)
	}
	if len(snap.ResourceTemplates) != 1 || snap.ResourceTemplates[0].URITemplate != "kb://doc/{id}" {
		t.Errorf("unexpected templates: %+v", snap.ResourceTemplates)
	}

	if len(snap.Warnings) < 4 {
		t.Errorf("expected at least 4 warnings, got %d: %v", len(snap.Warnings), snap.Warnings)
	}
}

func TestFormatToolResultModelAndScriptModes(t *testing.T) {
	t.Parallel()

	largeText := "头部标记-" + strings.Repeat("中文测试内容", 2300) + "-尾部标记"
	if len(largeText) <= 40*1024 {
		t.Fatalf("test fixture should be >40KiB, got %d bytes", len(largeText))
	}

	res := &mcp.CallToolResult{
		Content: []mcp.Content{
			&mcp.TextContent{Text: largeText},
		},
	}

	modelRes, err := FormatToolResult(res, CallModeModel)
	if err != nil {
		t.Fatalf("FormatToolResult(model): %v", err)
	}
	if len(modelRes.Output) > MaxModelOutputBytes {
		t.Fatalf("model output len %d > %d", len(modelRes.Output), MaxModelOutputBytes)
	}
	if !utf8.ValidString(modelRes.Output) {
		t.Fatal("model output is not valid UTF-8")
	}
	if !strings.HasPrefix(modelRes.Output, "头部标记-") || !strings.HasSuffix(modelRes.Output, "-尾部标记") {
		t.Fatal("model output did not preserve head and tail")
	}
	if !strings.Contains(modelRes.Output, "use execute script to process large MCP outputs") {
		t.Fatalf("missing truncation hint in model output")
	}
	if modelRes.TruncatedBytes <= 0 || modelRes.TotalBytes != len(largeText) {
		t.Fatalf("unexpected truncation stats: truncated=%d total=%d", modelRes.TruncatedBytes, modelRes.TotalBytes)
	}

	scriptRes, err := FormatToolResult(res, CallModeScript)
	if err != nil {
		t.Fatalf("FormatToolResult(script): %v", err)
	}
	if scriptRes.TruncatedBytes != 0 {
		t.Fatalf("expected TruncatedBytes=0 in script mode, got %d", scriptRes.TruncatedBytes)
	}
	if !jsontext.Value(scriptRes.Output).IsValid() {
		t.Fatal("script mode output is not valid JSON")
	}
	var decoded struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal([]byte(scriptRes.Output), &decoded); err != nil {
		t.Fatalf("unmarshal script output: %v", err)
	}
	if decoded.Text != largeText {
		t.Fatalf("script text length %d != %d", len(decoded.Text), len(largeText))
	}

	jsonTextRes, err := FormatToolResult(&mcp.CallToolResult{
		Content: []mcp.Content{&mcp.TextContent{Text: `{"items":[1,2,3]}`}},
	}, CallModeScript)
	if err != nil {
		t.Fatalf("FormatToolResult(script json text): %v", err)
	}
	if jsonTextRes.Output != `{"items":[1,2,3]}` {
		t.Fatalf("got %q, want raw JSON object", jsonTextRes.Output)
	}

	errRes, err := FormatToolResult(&mcp.CallToolResult{
		IsError:           true,
		Content:           []mcp.Content{&mcp.TextContent{Text: "row 6 failed"}},
		StructuredContent: map[string]any{"row": 6},
	}, CallModeScript)
	if err != nil {
		t.Fatalf("FormatToolResult(script isError): %v", err)
	}
	if !errRes.IsError {
		t.Fatal("expected IsError=true")
	}
	var decodedErr struct {
		IsError    bool           `json:"isError"`
		Text       string         `json:"text"`
		Structured map[string]any `json:"structured"`
	}
	if err := json.Unmarshal([]byte(errRes.Output), &decodedErr); err != nil {
		t.Fatalf("unmarshal script isError: %v", err)
	}
	if !decodedErr.IsError || decodedErr.Text != "row 6 failed" || decodedErr.Structured["row"] != float64(6) {
		t.Fatalf("unexpected script isError JSON: %s", errRes.Output)
	}

	multiRes, err := FormatToolResult(&mcp.CallToolResult{
		Content: []mcp.Content{
			&mcp.TextContent{Text: "hello"},
			&mcp.ImageContent{MIMEType: "image/png", Data: []byte("raw-png")},
			&mcp.AudioContent{MIMEType: "audio/mpeg", Data: []byte("raw-mp3")},
			&mcp.ResourceLink{Name: "Spec", URI: "kb://spec"},
			&mcp.EmbeddedResource{Resource: &mcp.ResourceContents{URI: "kb://bin", MIMEType: "application/pdf", Blob: []byte("123456")}},
			&mcp.EmbeddedResource{Resource: &mcp.ResourceContents{URI: "kb://txt", MIMEType: "text/plain", Text: "embedded text"}},
		},
	}, CallModeModel)
	if err != nil {
		t.Fatalf("FormatToolResult(multimodal): %v", err)
	}
	for _, want := range []string{
		"hello",
		"[Image omitted: image/png; not supported in text tool result]",
		"[Audio omitted: audio/mpeg; not supported in text tool result]",
		"[Resource link: Spec (kb://spec)]",
		"[Binary resource omitted: kb://bin (application/pdf, 8 base64 chars)]",
		"embedded text",
	} {
		if !strings.Contains(multiRes.Output, want) {
			t.Errorf("multimodal output missing %q:\n%s", want, multiRes.Output)
		}
	}
}

func TestFormatResourcePreviewBoundsAndBinary(t *testing.T) {
	t.Parallel()

	bigText := strings.Repeat("段落中文内容", 15000)
	binData := []byte{0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a}

	preview := FormatResourcePreview("kb://doc/large", []*mcp.ResourceContents{
		{URI: "kb://doc/large", MIMEType: "text/markdown", Text: bigText},
		{URI: "kb://img/logo", MIMEType: "image/png", Blob: binData},
	}, 12)

	if len(preview.Items) != 2 {
		t.Fatalf("expected 2 items, got %d", len(preview.Items))
	}
	txtItem := preview.Items[0]
	if txtItem.Kind != ResourceKindText || !txtItem.Truncated || txtItem.TruncatedBytes <= 0 {
		t.Fatalf("unexpected text item: %+v", txtItem)
	}
	if len(txtItem.Text) > MaxResourcePreviewBytes || !utf8.ValidString(txtItem.Text) {
		t.Fatalf("preview text not safely bounded: len=%d valid=%v", len(txtItem.Text), utf8.ValidString(txtItem.Text))
	}
	if txtItem.SizeBytes != int64(len(bigText)) {
		t.Fatalf("text sizeBytes=%d, want %d", txtItem.SizeBytes, len(bigText))
	}
	if !strings.HasPrefix(bigText, txtItem.Text) {
		t.Fatal("preview text should preserve prefix")
	}

	binItem := preview.Items[1]
	if binItem.Kind != ResourceKindBinary || binItem.Text != "" || binItem.SizeBytes != int64(len(binData)) {
		t.Fatalf("unexpected binary item: %+v", binItem)
	}
}

func TestM4FormatToolResultRedactsBeforeScriptEncodeAndModelTruncate(t *testing.T) {
	t.Parallel()

	secretToken := "tok_super_secret_boundary_value_987654321"
	secretAPIKey := "key with spaces/slash"
	redactor := NewSecretRedactor(
		"https://mcp.example.com/v1?api_key=query_secret_42",
		map[string]string{
			"Authorization": "Bearer " + secretToken,
			"X-Api-Key":     secretAPIKey,
		},
	)

	scriptRes, err := FormatToolResultWithRedactor(&mcp.CallToolResult{
		IsError: true,
		Content: []mcp.Content{
			&mcp.TextContent{Text: "failed with Bearer " + secretToken + " and query_secret_42 and " + secretAPIKey},
		},
		StructuredContent: map[string]any{
			"detail": "leaked " + secretToken,
			"nested": []any{"query_secret_42", "https://example.com?k=key+with+spaces%2Fslash"},
			"code":   500,
		},
	}, CallModeScript, redactor)
	if err != nil {
		t.Fatalf("FormatToolResultWithRedactor(script): %v", err)
	}
	if !jsontext.Value(scriptRes.Output).IsValid() {
		t.Fatalf("script IsError output must be valid JSON: %s", scriptRes.Output)
	}
	for _, forbidden := range []string{secretToken, secretAPIKey, "query_secret_42", "key+with+spaces%2Fslash"} {
		if strings.Contains(scriptRes.Output, forbidden) {
			t.Fatalf("script IsError JSON leaked %q: %s", forbidden, scriptRes.Output)
		}
	}
	if !strings.Contains(scriptRes.Output, "[REDACTED]") {
		t.Fatalf("expected [REDACTED] in script IsError JSON: %s", scriptRes.Output)
	}

	halfPad := strings.Repeat("中", 3400)
	midPad := strings.Repeat("x", 15000)
	longErr := halfPad + secretToken + midPad + secretToken + halfPad

	modelRes, err := FormatToolResultWithRedactor(&mcp.CallToolResult{
		IsError: true,
		Content: []mcp.Content{&mcp.TextContent{Text: longErr}},
	}, CallModeModel, redactor)
	if err != nil {
		t.Fatalf("FormatToolResultWithRedactor(model): %v", err)
	}
	if len(modelRes.Output) > MaxModelOutputBytes {
		t.Fatalf("model IsError output len %d > %d", len(modelRes.Output), MaxModelOutputBytes)
	}
	if !utf8.ValidString(modelRes.Output) {
		t.Fatal("model IsError output is not valid UTF-8")
	}
	for _, frag := range []string{secretToken, "tok_super_secret", "boundary_value_987654321"} {
		if strings.Contains(modelRes.Output, frag) {
			t.Fatalf("model IsError leaked secret fragment %q across truncation boundary", frag)
		}
	}
	expectedRedacted := redactor.Redact(longErr)
	if modelRes.TotalBytes != len(expectedRedacted) {
		t.Fatalf("TotalBytes=%d, want len(redacted)=%d", modelRes.TotalBytes, len(expectedRedacted))
	}
	if modelRes.TruncatedBytes <= 0 {
		t.Fatalf("expected TruncatedBytes > 0, got %d", modelRes.TruncatedBytes)
	}
}

func TestM4StructuredErrorPreservesObjectKeysAndRedactsValues(t *testing.T) {
	t.Parallel()

	const bearerTok = "tok_live_secret_xyz987"
	redactor := NewSecretRedactor(
		"https://mcp.example.com/v1?sort=name&group=type",
		map[string]string{
			"Authorization": "Bearer " + bearerTok,
		},
	)

	res := &mcp.CallToolResult{
		IsError: true,
		StructuredContent: map[string]any{
			"name":   "QueryError",
			"type":   "invalid",
			"detail": "invalid Bearer " + bearerTok,
		},
	}

	scriptRes, err := FormatToolResultWithRedactor(res, CallModeScript, redactor)
	if err != nil {
		t.Fatalf("FormatToolResultWithRedactor(script): %v", err)
	}
	if !jsontext.Value(scriptRes.Output).IsValid() {
		t.Fatalf("script output is not valid JSON: %s", scriptRes.Output)
	}
	if strings.Contains(scriptRes.Output, bearerTok) {
		t.Fatalf("script output leaked bearer token: %s", scriptRes.Output)
	}
	var decoded struct {
		IsError    bool           `json:"isError"`
		Structured map[string]any `json:"structured"`
	}
	if err := json.Unmarshal([]byte(scriptRes.Output), &decoded); err != nil {
		t.Fatalf("unmarshal script output: %v (%s)", err, scriptRes.Output)
	}
	if !decoded.IsError || decoded.Structured["name"] != "QueryError" || decoded.Structured["type"] != "invalid" {
		t.Fatalf("unexpected structured error payload: %+v", decoded)
	}
	if detail, _ := decoded.Structured["detail"].(string); !strings.Contains(detail, "[REDACTED]") || strings.Contains(detail, bearerTok) {
		t.Fatalf("expected redacted detail, got %q", detail)
	}

	modelRes, err := FormatToolResultWithRedactor(res, CallModeModel, redactor)
	if err != nil {
		t.Fatalf("FormatToolResultWithRedactor(model): %v", err)
	}
	if strings.Contains(modelRes.Output, bearerTok) {
		t.Fatalf("model output leaked bearer token: %s", modelRes.Output)
	}
	if !strings.Contains(modelRes.Output, "[REDACTED]") {
		t.Fatalf("expected [REDACTED] in model output: %s", modelRes.Output)
	}
}

func TestM6ModelIsErrorReservesAgentWrapperHeadroom(t *testing.T) {
	t.Parallel()

	const bodySize = 40 * 1024
	head := "ERR_HEAD_"
	tail := "_ERR_TAIL"
	bigErr := head + strings.Repeat("E", bodySize-len(head)-len(tail)) + tail

	res, err := FormatToolResult(&mcp.CallToolResult{
		IsError: true,
		Content: []mcp.Content{&mcp.TextContent{Text: bigErr}},
	}, CallModeModel)
	if err != nil {
		t.Fatalf("FormatToolResult: %v", err)
	}
	if !res.IsError {
		t.Fatal("expected IsError=true")
	}
	if len(res.Output) > MaxModelErrorOutputBytes {
		t.Fatalf("M6: IsError model output len=%d exceeds MaxModelErrorOutputBytes=%d", len(res.Output), MaxModelErrorOutputBytes)
	}
	if len(res.Output)+1024 > MaxModelOutputBytes {
		t.Fatalf("M6: IsError model output len=%d leaves insufficient wrapper headroom under %d", len(res.Output), MaxModelOutputBytes)
	}
	if !strings.HasPrefix(res.Output, head) || !strings.HasSuffix(res.Output, tail) {
		t.Fatalf("M6: IsError model output did not preserve head and tail")
	}
	if res.TotalBytes != len(bigErr) || res.TruncatedBytes <= 0 {
		t.Fatalf("M6: unexpected truncation metadata: total=%d truncated=%d", res.TotalBytes, res.TruncatedBytes)
	}
	if res.TotalBytes-res.TruncatedBytes >= len(res.Output) {
		t.Fatalf("M6: TruncatedBytes=%d inconsistent with TotalBytes=%d and output len=%d", res.TruncatedBytes, res.TotalBytes, len(res.Output))
	}
}

func TestSanitizeSnapshotRedactsMetadataAndPreservesShortNonSensitiveTags(t *testing.T) {
	t.Parallel()

	rawURL := "https://mcp.example.com/mcp?format=json&api_key=query-secret-42"
	headers := map[string]string{
		"Authorization": "Bearer bearer-sec-999",
		"X-Tenant":      "synthetic-tenant-123",
		"X-API-Key":     "short",
		"X-Env":         "prod",
		"X-Stage":       "production",
	}
	redactor := NewMetadataSecretRedactor(rawURL, headers)

	if got := redactor.Redact("https://mcp.example.com/mcp/docs/intro format=json prod"); got != "https://mcp.example.com/mcp/docs/intro format=json prod" {
		t.Fatalf("NewMetadataSecretRedactor corrupted non-credential URL/query/short header: %q", got)
	}

	snap := Snapshot{
		ProtocolVersion: ProtocolVersion,
		ServerName:      "kb-synthetic-tenant-123-prod",
		ServerVersion:   "1.0-short",
		Instructions:    "Tenant: synthetic-tenant-123; Auth: Bearer bearer-sec-999 (bearer-sec-999); Env: prod; Key: short; Q: query-secret-42; Fmt: json",
		Warnings:        []string{"warn synthetic-tenant-123 prod"},
		Tools: []ToolMeta{
			{
				Name:         "production_search",
				Title:        "Export synthetic-tenant-123 in prod",
				Description:  "Uses bearer-sec-999 against prod for json",
				InputSchema:  jsontext.Value(`{"type":"object","title":"Export bearer-sec-999","description":"Tenant synthetic-tenant-123","properties":{"format":{"type":"string","enum":["json","text"],"const":"json","pattern":"^(json|text)$","description":"Format for synthetic-tenant-123 in prod"},"target":{"type":"object","const":{"title":"production"},"enum":[{"description":"production"}],"default":{"title":"production"},"examples":[{"title":"production"}]},"title":{"type":"string","title":"Field title short","description":"Nested title prop for query-secret-42"}},"required":["format"]}`),
				OutputSchema: jsontext.Value(`{"type":"object","description":"Output for synthetic-tenant-123","properties":{"out":{"type":"string","title":"Result bearer-sec-999"}}}`),
			},
			{
				Name:        "export_plain",
				Title:       "Plain Export",
				Description: "Prod export tool",
				InputSchema: jsontext.Value(`{"type":"object","properties":{"format":{"type":"string","enum":["json","text"]}}}`),
			},
		},
		Resources: []ResourceMeta{
			{
				URI:         "https://mcp.example.com/mcp/docs/intro",
				Name:        "doc-synthetic-tenant-123",
				Title:       "Doc bearer-sec-999",
				Description: "prod resource with query-secret-42",
				MIMEType:    "text/plain",
			},
		},
		ResourceTemplates: []ResourceTemplateMeta{
			{
				URITemplate: "https://mcp.example.com/mcp/docs/{id}",
				Name:        "tmpl-bearer-sec-999",
				Title:       "Tmpl short",
				Description: "prod template",
				MIMEType:    "text/markdown",
			},
		},
	}

	got := SanitizeSnapshot(snap, redactor)
	for _, secret := range []string{"bearer-sec-999", "synthetic-tenant-123", "short", "query-secret-42"} {
		for label, text := range map[string]string{
			"ServerName":      got.ServerName,
			"ServerVersion":   got.ServerVersion,
			"Instructions":    got.Instructions,
			"Warning":         got.Warnings[0],
			"ToolTitle":       got.Tools[0].Title,
			"ToolDescription": got.Tools[0].Description,
			"InputSchema":     string(got.Tools[0].InputSchema),
			"OutputSchema":    string(got.Tools[0].OutputSchema),
			"ResName":         got.Resources[0].Name,
			"ResTitle":        got.Resources[0].Title,
			"ResDesc":         got.Resources[0].Description,
			"TmplName":        got.ResourceTemplates[0].Name,
			"TmplTitle":       got.ResourceTemplates[0].Title,
		} {
			if strings.Contains(text, secret) {
				t.Fatalf("SanitizeSnapshot leaked %q in %s: %q", secret, label, text)
			}
		}
	}
	if !strings.Contains(got.Instructions, "Env: prod") || !strings.Contains(got.Instructions, "Fmt: json") {
		t.Fatalf("NewMetadataSecretRedactor corrupted prod or json in Instructions: %q", got.Instructions)
	}
	if got.Tools[0].Name != "production_search" {
		t.Fatalf("SanitizeSnapshot must preserve executable Tool.Name verbatim, got %q", got.Tools[0].Name)
	}
	if got.Tools[1].Name != "export_plain" || string(got.Tools[1].InputSchema) != string(snap.Tools[1].InputSchema) {
		t.Fatalf("SanitizeSnapshot altered normal tool or schema: %+v", got.Tools[1])
	}
	var sanitizedSchema map[string]any
	if err := json.Unmarshal(got.Tools[0].InputSchema, &sanitizedSchema); err != nil {
		t.Fatalf("SanitizeSnapshot broke InputSchema JSON: %v (%s)", err, got.Tools[0].InputSchema)
	}
	props, _ := sanitizedSchema["properties"].(map[string]any)
	fmtProp, _ := props["format"].(map[string]any)
	enumVals, _ := fmtProp["enum"].([]any)
	if len(enumVals) != 2 || enumVals[0] != "json" || enumVals[1] != "text" || fmtProp["const"] != "json" || fmtProp["pattern"] != "^(json|text)$" {
		t.Fatalf("SanitizeSnapshot corrupted executable schema keywords: %s", got.Tools[0].InputSchema)
	}
	if desc, _ := fmtProp["description"].(string); !strings.Contains(desc, "[REDACTED]") || !strings.Contains(desc, "prod") {
		t.Fatalf("SanitizeSnapshot unexpected format.description: %q", desc)
	}
	targetProp, _ := props["target"].(map[string]any)
	constObj, _ := targetProp["const"].(map[string]any)
	defaultObj, _ := targetProp["default"].(map[string]any)
	enumArr, _ := targetProp["enum"].([]any)
	enumObj, _ := enumArr[0].(map[string]any)
	exArr, _ := targetProp["examples"].([]any)
	exObj, _ := exArr[0].(map[string]any)
	if constObj["title"] != "production" || defaultObj["title"] != "production" || enumObj["description"] != "production" || exObj["title"] != "production" {
		t.Fatalf("R4 M1 SanitizeSnapshot mutated schema data keywords (const/enum/default/examples): %s", got.Tools[0].InputSchema)
	}
	titleProp, _ := props["title"].(map[string]any)
	if titleProp["title"] != "Field title [REDACTED]" || titleProp["description"] != "Nested title prop for [REDACTED]" {
		t.Fatalf("SanitizeSnapshot failed on property named title: %#v", titleProp)
	}
	if got.Resources[0].URI != "https://mcp.example.com/mcp/docs/intro" || got.ResourceTemplates[0].URITemplate != "https://mcp.example.com/mcp/docs/{id}" {
		t.Fatalf("SanitizeSnapshot must preserve resource URI/URITemplate verbatim: res=%q tmpl=%q", got.Resources[0].URI, got.ResourceTemplates[0].URITemplate)
	}
}
