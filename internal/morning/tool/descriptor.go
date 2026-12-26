package tool

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"maps"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

// ChannelAccountFingerprint derives a deterministic account fingerprint for channel.<channelID>.<toolName>
// tools from persisted channel identity fields. Non-channel tools return "".
func ChannelAccountFingerprint(ctx context.Context, channels ChannelTools, toolID string) string {
	return ChannelAccountFingerprintForArgs(ctx, channels, toolID, nil)
}

// ChannelAccountFingerprintForArgs derives a deterministic account fingerprint for channel.<channelID>.<toolName>
// tools as well as built-in channel tools that target a channel via args.channelID (e.g. channel.session_act, channel.manage).
func ChannelAccountFingerprintForArgs(ctx context.Context, channels ChannelTools, toolID string, args jsontext.Value) string {
	var channelID string
	if after, ok := strings.CutPrefix(toolID, "channel."); ok {
		if cid, _, hasDot := strings.Cut(after, "."); hasDot && base.ChannelID(cid).Validate() == nil {
			channelID = cid
		}
	}
	if channelID == "" && (toolID == "channel.session_act" || toolID == "channel.manage") && len(args) > 0 {
		var target struct {
			ChannelID string `json:"channelID"`
		}
		if json.Unmarshal(args, &target) == nil && base.ChannelID(target.ChannelID).Validate() == nil {
			channelID = target.ChannelID
		}
	}
	if channelID == "" {
		return ""
	}
	if channels == nil {
		return channelID
	}
	ch, err := channels.GetChannel(ctx, channelID)
	if err != nil {
		return channelID
	}
	payload, _ := json.Marshal(struct {
		ID          base.ChannelID `json:"id"`
		ChannelType string         `json:"channelType"`
		AccountID   string         `json:"accountID"`
		SelfID      string         `json:"selfID"`
		Finger      string         `json:"finger"`
	}{
		ID:          ch.ID,
		ChannelType: ch.ChannelType,
		AccountID:   ch.AccountID,
		SelfID:      ch.SelfID,
		Finger:      ch.Finger,
	})
	sum := sha256.Sum256(payload)
	return hex.EncodeToString(sum[:])
}

// DescriptorDigest hashes a tool's live declaration, normalized execution target config (HTTP URL/method/headers/credentialRef,
// plugin epoch/version/bundle/config digests), and optional channel account fingerprint.
func DescriptorDigest(desc agenttool.ResolvedTool, accountFingerprint string) string {
	schema := jsontext.Value(`{}`)
	if len(desc.InputSchema) > 0 {
		if norm, err := sqltype.ParseJSON(desc.InputSchema); err == nil {
			schema = jsontext.Value(norm.Bytes())
		}
	}
	cfg := jsontext.Value(`{}`)
	rawCfgHex := ""
	if len(desc.Config) > 0 {
		if norm, err := sqltype.ParseJSON(desc.Config); err == nil {
			cfg = jsontext.Value(norm.Bytes())
		} else {
			sum := sha256.Sum256(desc.Config)
			rawCfgHex = hex.EncodeToString(sum[:])
		}
	}
	payload, _ := json.Marshal(struct {
		ID                 string         `json:"id"`
		DefinitionID       string         `json:"definitionID"`
		Kind               string         `json:"kind"`
		ReadOnly           bool           `json:"readOnly"`
		ManagementOnly     bool           `json:"managementOnly"`
		TimeoutSeconds     int64          `json:"timeoutSeconds,omitempty"`
		InputSchema        jsontext.Value `json:"inputSchema"`
		Config             jsontext.Value `json:"config"`
		RawConfigDigest    string         `json:"rawConfigDigest,omitempty"`
		AccountFingerprint string         `json:"accountFingerprint"`
	}{
		ID:                 desc.ID,
		DefinitionID:       desc.DefinitionID,
		Kind:               string(desc.Kind),
		ReadOnly:           desc.ReadOnly,
		ManagementOnly:     desc.ManagementOnly,
		TimeoutSeconds:     desc.TimeoutSeconds,
		InputSchema:        schema,
		Config:             cfg,
		RawConfigDigest:    rawCfgHex,
		AccountFingerprint: accountFingerprint,
	})
	sum := sha256.Sum256(payload)
	return hex.EncodeToString(sum[:])
}

// ExtractToolOp reads a top-level string "op" field from JSON tool arguments when present.
func ExtractToolOp(args jsontext.Value) string {
	if len(args) == 0 {
		return ""
	}
	var obj struct {
		Op string `json:"op"`
	}
	if err := json.Unmarshal(args, &obj); err != nil {
		return ""
	}
	return strings.TrimSpace(obj.Op)
}

var sensitiveKeyFragments = []string{
	"secret",
	"apikey",
	"api_key",
	"token",
	"password",
	"passwd",
	"authorization",
	"credential",
	"privatekey",
	"private_key",
	"accesskey",
	"access_key",
	"cookie",
}

func isHeadersContainerKey(key string) bool {
	return strings.EqualFold(strings.TrimSpace(key), "headers")
}

func isToolModesContainerKey(key string) bool {
	return strings.EqualFold(strings.TrimSpace(key), "toolModes")
}

func isMCPToolModeLiteral(s string) bool {
	switch s {
	case model.MCPServerModeDisabled, model.MCPServerModeEnabled, model.MCPServerModeOnDemand, model.MCPToolModeInherit:
		return true
	default:
		return false
	}
}

func isJSONEmptyOrRedactedString(node jsontext.Value) bool {
	if node.Kind() != '"' {
		return false
	}
	var s string
	if err := json.Unmarshal(node, &s); err != nil {
		return false
	}
	return s == "" || s == "[REDACTED]"
}

func isJSONToolModeLiteral(node jsontext.Value) bool {
	if node.Kind() != '"' {
		return false
	}
	var s string
	if err := json.Unmarshal(node, &s); err != nil {
		return false
	}
	return isMCPToolModeLiteral(s)
}

func isSensitiveKey(key string) bool {
	lower := strings.ToLower(strings.TrimSpace(key))
	normalized := strings.ReplaceAll(lower, "-", "_")
	for _, frag := range sensitiveKeyFragments {
		if strings.Contains(normalized, frag) {
			return true
		}
	}
	return slices.Contains(strings.Split(normalized, "_"), "auth")
}

func redactHeadersAny(val any) (any, bool) {
	switch h := val.(type) {
	case map[string]any:
		changed := false
		out := make(map[string]any, len(h))
		for hk, hv := range h {
			if s, ok := hv.(string); ok && (s == "" || s == "[REDACTED]") {
				out[hk] = hv
				continue
			}
			out[hk] = "[REDACTED]"
			changed = true
		}
		return out, changed
	case []any:
		changed := false
		out := make([]any, len(h))
		for i, item := range h {
			if obj, ok := item.(map[string]any); ok {
				_, hasName := obj["name"]
				hv, hasVal := obj["value"]
				if hasName && hasVal {
					itemOut := make(map[string]any, len(obj))
					itemChanged := false
					for ik, iv := range obj {
						if ik == "value" {
							if s, isStr := hv.(string); isStr && (s == "" || s == "[REDACTED]") {
								itemOut[ik] = iv
							} else {
								itemOut[ik] = "[REDACTED]"
								itemChanged = true
							}
							continue
						}
						if isSensitiveKey(ik) {
							itemOut[ik] = "[REDACTED]"
							itemChanged = true
							continue
						}
						rv, c := redactValue(iv)
						if c {
							itemChanged = true
						}
						itemOut[ik] = rv
					}
					if itemChanged {
						changed = true
					}
					out[i] = itemOut
					continue
				}
			}
			rv, c := redactValue(item)
			if c {
				changed = true
			}
			out[i] = rv
		}
		return out, changed
	case string:
		if h != "" && h != "[REDACTED]" {
			return "[REDACTED]", true
		}
		return h, false
	default:
		return redactValue(val)
	}
}

func redactToolModesAny(tm map[string]any) (map[string]any, bool) {
	changed := false
	out := make(map[string]any, len(tm))
	for k, val := range tm {
		if s, ok := val.(string); ok && isMCPToolModeLiteral(s) {
			out[k] = val
			continue
		}
		if isSensitiveKey(k) {
			out[k] = "[REDACTED]"
			changed = true
			continue
		}
		rv, c := redactValue(val)
		if c {
			changed = true
		}
		out[k] = rv
	}
	return out, changed
}

func redactValue(v any) (any, bool) {
	switch x := v.(type) {
	case map[string]any:
		changed := false
		out := make(map[string]any, len(x))
		for k, val := range x {
			if isSensitiveKey(k) {
				out[k] = "[REDACTED]"
				changed = true
				continue
			}
			if isHeadersContainerKey(k) {
				rv, c := redactHeadersAny(val)
				if c {
					changed = true
				}
				out[k] = rv
				continue
			}
			if isToolModesContainerKey(k) {
				if tm, ok := val.(map[string]any); ok {
					rv, c := redactToolModesAny(tm)
					if c {
						changed = true
					}
					out[k] = rv
					continue
				}
			}
			rv, c := redactValue(val)
			if c {
				changed = true
			}
			out[k] = rv
		}
		return out, changed
	case []any:
		changed := false
		out := make([]any, len(x))
		for i, item := range x {
			rv, c := redactValue(item)
			if c {
				changed = true
			}
			out[i] = rv
		}
		return out, changed
	default:
		return v, false
	}
}

func redactHeadersJSONNode(node jsontext.Value) (jsontext.Value, bool, error) {
	switch node.Kind() {
	case '{':
		var obj map[string]jsontext.Value
		if err := json.Unmarshal(node, &obj); err != nil {
			return nil, false, err
		}
		changed := false
		out := make(map[string]jsontext.Value, len(obj))
		for hk, hv := range obj {
			if isJSONEmptyOrRedactedString(hv) {
				out[hk] = hv
				continue
			}
			out[hk] = redactedJSONString
			changed = true
		}
		if !changed {
			return node, false, nil
		}
		encoded, err := json.Marshal(out, json.Deterministic(true))
		if err != nil {
			return nil, false, err
		}
		return jsontext.Value(encoded), true, nil
	case '[':
		var arr []jsontext.Value
		if err := json.Unmarshal(node, &arr); err != nil {
			return nil, false, err
		}
		changed := false
		out := make([]jsontext.Value, len(arr))
		for i, item := range arr {
			if item.Kind() == '{' {
				var itemObj map[string]jsontext.Value
				if err := json.Unmarshal(item, &itemObj); err == nil {
					_, hasName := itemObj["name"]
					hv, hasVal := itemObj["value"]
					if hasName && hasVal {
						itemChanged := false
						itemOut := make(map[string]jsontext.Value, len(itemObj))
						for ik, iv := range itemObj {
							if ik == "value" {
								if isJSONEmptyOrRedactedString(hv) {
									itemOut[ik] = iv
								} else {
									itemOut[ik] = redactedJSONString
									itemChanged = true
								}
								continue
							}
							if isSensitiveKey(ik) {
								itemOut[ik] = redactedJSONString
								itemChanged = true
								continue
							}
							rv, c, err := redactJSONNode(iv)
							if err != nil {
								return nil, false, err
							}
							if c {
								itemChanged = true
							}
							itemOut[ik] = rv
						}
						if itemChanged {
							encodedItem, err := json.Marshal(itemOut, json.Deterministic(true))
							if err != nil {
								return nil, false, err
							}
							out[i] = jsontext.Value(encodedItem)
							changed = true
							continue
						}
						out[i] = item
						continue
					}
				}
			}
			rv, c, err := redactJSONNode(item)
			if err != nil {
				return nil, false, err
			}
			if c {
				changed = true
			}
			out[i] = rv
		}
		if !changed {
			return node, false, nil
		}
		encoded, err := json.Marshal(out)
		if err != nil {
			return nil, false, err
		}
		return jsontext.Value(encoded), true, nil
	case '"':
		if !isJSONEmptyOrRedactedString(node) {
			return redactedJSONString, true, nil
		}
		return node, false, nil
	default:
		return redactJSONNode(node)
	}
}

func redactToolModesJSONNode(node jsontext.Value) (jsontext.Value, bool, error) {
	var obj map[string]jsontext.Value
	if err := json.Unmarshal(node, &obj); err != nil {
		return nil, false, err
	}
	changed := false
	out := make(map[string]jsontext.Value, len(obj))
	for k, val := range obj {
		if isJSONToolModeLiteral(val) {
			out[k] = val
			continue
		}
		if isSensitiveKey(k) {
			out[k] = redactedJSONString
			changed = true
			continue
		}
		rv, c, err := redactJSONNode(val)
		if err != nil {
			return nil, false, err
		}
		if c {
			changed = true
		}
		out[k] = rv
	}
	if !changed {
		return node, false, nil
	}
	encoded, err := json.Marshal(out, json.Deterministic(true))
	if err != nil {
		return nil, false, err
	}
	return jsontext.Value(encoded), true, nil
}

func redactJSONNode(node jsontext.Value) (jsontext.Value, bool, error) {
	switch node.Kind() {
	case '{':
		var obj map[string]jsontext.Value
		if err := json.Unmarshal(node, &obj); err != nil {
			return nil, false, err
		}
		changed := false
		out := make(map[string]jsontext.Value, len(obj))
		for k, val := range obj {
			if isSensitiveKey(k) {
				out[k] = redactedJSONString
				changed = true
				continue
			}
			if isHeadersContainerKey(k) {
				rv, c, err := redactHeadersJSONNode(val)
				if err != nil {
					return nil, false, err
				}
				if c {
					changed = true
				}
				out[k] = rv
				continue
			}
			if isToolModesContainerKey(k) && val.Kind() == '{' {
				rv, c, err := redactToolModesJSONNode(val)
				if err != nil {
					return nil, false, err
				}
				if c {
					changed = true
				}
				out[k] = rv
				continue
			}
			rv, c, err := redactJSONNode(val)
			if err != nil {
				return nil, false, err
			}
			if c {
				changed = true
			}
			out[k] = rv
		}
		if !changed {
			return node, false, nil
		}
		encoded, err := json.Marshal(out, json.Deterministic(true))
		if err != nil {
			return nil, false, err
		}
		return jsontext.Value(encoded), true, nil
	case '[':
		var arr []jsontext.Value
		if err := json.Unmarshal(node, &arr); err != nil {
			return nil, false, err
		}
		changed := false
		out := make([]jsontext.Value, len(arr))
		for i, item := range arr {
			rv, c, err := redactJSONNode(item)
			if err != nil {
				return nil, false, err
			}
			if c {
				changed = true
			}
			out[i] = rv
		}
		if !changed {
			return node, false, nil
		}
		encoded, err := json.Marshal(out)
		if err != nil {
			return nil, false, err
		}
		return jsontext.Value(encoded), true, nil
	default:
		return node, false, nil
	}
}

// RedactSensitiveJSON masks sensitive credential/secret fields before projecting frozen arguments or results to UI/API responses,
// preserving exact JSON numbers (including >2^53 integers), explicit null, and non-sensitive raw tokens losslessly.
func RedactSensitiveJSON(raw jsontext.Value) jsontext.Value {
	trimmed := jsontext.Value(bytes.TrimSpace(raw))
	if len(trimmed) == 0 || !trimmed.IsValid() {
		return jsontext.Value(`{}`)
	}
	redacted, changed, err := redactJSONNode(trimmed)
	if err != nil {
		return jsontext.Value(`{}`)
	}
	if !changed {
		return trimmed
	}
	return redacted
}

func redactSQLJSON(v sqltype.JSON) sqltype.JSON {
	if v.IsSQLNull() {
		return v
	}
	trimmed := bytes.TrimSpace(v.Bytes())
	if len(trimmed) == 0 {
		return v
	}
	if parsed, err := sqltype.ParseJSON(RedactSensitiveJSON(jsontext.Value(trimmed))); err == nil {
		return parsed
	}
	return v
}

// RedactPendingAction masks sensitive credential/secret fields across a PendingAction's
// ArgsJSON, EditedArgsJSON, and ResultJSON before projecting to API or tool callers.
func RedactPendingAction(row model.PendingAction) model.PendingAction {
	row.ArgsJSON = redactSQLJSON(row.ArgsJSON)
	row.EditedArgsJSON = redactSQLJSON(row.EditedArgsJSON)
	row.ResultJSON = redactSQLJSON(row.ResultJSON)
	return row
}

const sensitiveKeyPattern = `(?:secret|api[_-]?key|token|password|passwd|authorization|credential|private[_-]?key|access[_-]?key|cookie)`

var (
	sensitiveHeaderPrefixRe     = regexp.MustCompile(`(?i)\b(?:Authorization|Proxy-Authorization|Set-Cookie|Cookie)[\s\p{Z}\x{feff}]*:[\s\p{Z}\x{feff}]*`)
	sensitiveAuthSchemePrefixRe = regexp.MustCompile(`(?i)\b(?:Bearer|Basic)[\s\p{Z}\x{feff}]+`)
	sensitiveQuotedKeyPrefixRe  = regexp.MustCompile(`(?i)(?:"[^"\r\n]*` + sensitiveKeyPattern + `[^"\r\n]*"|'[^'\r\n]*` + sensitiveKeyPattern + `[^'\r\n]*')[\s\p{Z}\x{feff}]*[:=][\s\p{Z}\x{feff}]*`)
	sensitiveKVKeyPrefixRe      = regexp.MustCompile(`(?i)[A-Za-z0-9_.-]*` + sensitiveKeyPattern + `[A-Za-z0-9_.-]*[\s\p{Z}\x{feff}]*[=:][\s\p{Z}\x{feff}]*`)
)

type redactionSpan struct {
	start  int
	end    int
	quoted bool
}

func isASCIIAlphaNum(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9')
}

func isHorizontalSpace(r rune) bool {
	return r == ' ' || r == '\t' || unicode.Is(unicode.Zs, r)
}

func isKVKeyLeadingDelimiter(r rune) bool {
	if unicode.IsSpace(r) || r == '\ufeff' {
		return true
	}
	switch r {
	case '?', '&', ';', ',', '(', '[', '{', '"', '\'', '=', ':':
		return true
	}
	return false
}

func isQuoteOpenerContext(b byte) bool {
	switch b {
	case ' ', '\t', '=', ':', ',', ';', '(', '[', '{':
		return true
	}
	return false
}

// scanBalancedContainer scans a balanced {...}, [...], or (...) value starting at s[start],
// respecting double-quoted strings (with backslash escapes) and single-quoted strings
// (with backslash escapes when not preceded by an ASCII letter or digit).
// On any unclosed string/container or mismatched closing delimiter, it fails closed by
// returning (len(s), false).
func scanBalancedContainer(s string, start int) (int, bool) {
	if start >= len(s) {
		return len(s), false
	}
	var closeByte byte
	switch s[start] {
	case '{':
		closeByte = '}'
	case '[':
		closeByte = ']'
	case '(':
		closeByte = ')'
	default:
		return start, false
	}
	stack := make([]byte, 1, 8)
	stack[0] = closeByte
	var quote byte
	for i := start + 1; i < len(s); i++ {
		b := s[i]
		if quote != 0 {
			if b == '\\' {
				i++
				continue
			}
			if b == quote {
				quote = 0
			}
			continue
		}
		switch b {
		case '"':
			quote = '"'
		case '\'':
			if !isASCIIAlphaNum(s[i-1]) {
				quote = '\''
			}
		case '{':
			stack = append(stack, '}')
		case '[':
			stack = append(stack, ']')
		case '(':
			stack = append(stack, ')')
		case '}', ']', ')':
			if len(stack) == 0 || stack[len(stack)-1] != b {
				return len(s), false
			}
			stack = stack[:len(stack)-1]
			if len(stack) == 0 {
				return i + 1, true
			}
		}
	}
	return len(s), false
}

// scanQuotedString scans a double- or single-quoted string starting at s[start],
// respecting backslash escapes. Unterminated strings fail closed to len(s).
func scanQuotedString(s string, start int) (int, bool) {
	if start >= len(s) {
		return len(s), false
	}
	quote := s[start]
	if quote != '"' && quote != '\'' {
		return start, false
	}
	for i := start + 1; i < len(s); i++ {
		b := s[i]
		if b == '\\' {
			i++
			continue
		}
		if b == quote {
			return i + 1, true
		}
	}
	return len(s), false
}

// scanHeaderValue scans an HTTP sensitive header value starting at s[start].
// It respects balanced containers ({...}, [...], (...)), quoted strings (spanning newlines
// and failing closed to len(s) when unterminated), and RFC 7230 obs-fold continuation lines
// ((\r\n|\n)[ \t\p{Zs}]+), stopping at the end of the header line otherwise.
func scanHeaderValue(s string, start int) int {
	if start >= len(s) {
		return len(s)
	}
	i := start
	for i < len(s) {
		switch s[i] {
		case '\r', '\n':
			next := i + 1
			if s[i] == '\r' && next < len(s) && s[next] == '\n' {
				next++
			}
			if next < len(s) {
				if r, size := utf8.DecodeRuneInString(s[next:]); isHorizontalSpace(r) {
					i = next + size
					continue
				}
			}
			return i
		case '"', '\'':
			prevSpace := false
			if i > start {
				prev, _ := utf8.DecodeLastRuneInString(s[:i])
				prevSpace = isHorizontalSpace(prev)
			}
			if i == start || prevSpace || isQuoteOpenerContext(s[i-1]) {
				end, ok := scanQuotedString(s, i)
				if !ok {
					return len(s)
				}
				i = end
				continue
			}
			i++
		case '{', '[', '(':
			end, ok := scanBalancedContainer(s, i)
			if !ok {
				return len(s)
			}
			i = end
		default:
			i++
		}
	}
	return len(s)
}

// scanSensitiveValue locates the end of a sensitive value starting at s[start].
// Container values ({...}, [...], (...)) and quoted strings are scanned with balanced
// delimiter/escape tracking and fail closed to len(s) when unclosed or mismatched.
func scanSensitiveValue(s string, start int, quotedKey bool) int {
	if start >= len(s) {
		return len(s)
	}
	i := start
	if s[start] == '"' || s[start] == '\'' {
		end, ok := scanQuotedString(s, start)
		if !ok || quotedKey {
			return end
		}
		i = end
	}
	if quotedKey {
		switch s[start] {
		case '{', '[', '(':
			end, _ := scanBalancedContainer(s, start)
			return end
		}
		for i < len(s) {
			switch s[i] {
			case ',', '}', ']', '\r', '\n', '"', '\'':
				return i
			case '{', '[', '(':
				end, ok := scanBalancedContainer(s, i)
				if !ok {
					return len(s)
				}
				i = end
			default:
				i++
			}
		}
		return len(s)
	}
	for i < len(s) {
		r, size := utf8.DecodeRuneInString(s[i:])
		if unicode.IsSpace(r) {
			return i
		}
		switch s[i] {
		case '&', ';', ',', ']', '}', '"', '\'':
			return i
		case '{', '[', '(':
			end, ok := scanBalancedContainer(s, i)
			if !ok {
				return len(s)
			}
			i = end
		default:
			i += size
		}
	}
	return len(s)
}

func normalizeKnownSecrets(knownSecrets []string) []string {
	if len(knownSecrets) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(knownSecrets))
	uniq := make([]string, 0, len(knownSecrets))
	for _, s := range knownSecrets {
		if len(s) < 3 || s == "[REDACTED]" {
			continue
		}
		if _, ok := seen[s]; ok {
			continue
		}
		seen[s] = struct{}{}
		uniq = append(uniq, s)
	}
	if len(uniq) == 0 {
		return nil
	}
	slices.SortFunc(uniq, func(a, b string) int {
		if len(a) != len(b) {
			return len(b) - len(a)
		}
		return strings.Compare(a, b)
	})
	return uniq
}

func collectKnownSecretSpans(s string, knownSecrets []string, dst []redactionSpan) []redactionSpan {
	uniq := normalizeKnownSecrets(knownSecrets)
	for _, sec := range uniq {
		for offset := 0; offset < len(s); {
			rel := strings.Index(s[offset:], sec)
			if rel < 0 {
				break
			}
			pos := offset + rel
			dst = append(dst, redactionSpan{start: pos, end: pos + len(sec)})
			offset = pos + 1
		}
	}
	return dst
}

// scanAuthSchemeValue locates the end of a Bearer/Basic credential starting at s[start].
// Quoted strings use balanced escape-aware scanning (failing closed to len(s) when unclosed),
// containers ({...}, [...], (...)) use balanced scanning, and remaining non-whitespace
// credential characters (including '&') extend until whitespace, ',', ';', or quotes.
func scanAuthSchemeValue(s string, start int) int {
	if start >= len(s) {
		return len(s)
	}
	i := start
	if s[start] == '"' || s[start] == '\'' {
		end, ok := scanQuotedString(s, start)
		if !ok {
			return end
		}
		i = end
	}
	for i < len(s) {
		r, size := utf8.DecodeRuneInString(s[i:])
		if unicode.IsSpace(r) {
			return i
		}
		switch s[i] {
		case ';', ',', '"', '\'':
			return i
		case '{', '[', '(':
			end, ok := scanBalancedContainer(s, i)
			if !ok {
				return len(s)
			}
			i = end
		default:
			i += size
		}
	}
	return len(s)
}

func collectAuthSchemeSpans(s string, dst []redactionSpan) []redactionSpan {
	for _, loc := range sensitiveAuthSchemePrefixRe.FindAllStringIndex(s, -1) {
		valStart := loc[1]
		if valStart >= len(s) {
			continue
		}
		valEnd := scanAuthSchemeValue(s, valStart)
		if valEnd > valStart {
			dst = append(dst, redactionSpan{start: valStart, end: valEnd})
		}
	}
	return dst
}

func collectHeaderSpans(s string, dst []redactionSpan) []redactionSpan {
	for _, loc := range sensitiveHeaderPrefixRe.FindAllStringIndex(s, -1) {
		valStart := loc[1]
		if valStart >= len(s) {
			continue
		}
		valEnd := scanHeaderValue(s, valStart)
		if valEnd > valStart {
			dst = append(dst, redactionSpan{start: valStart, end: valEnd})
		}
	}
	return dst
}

func collectQuotedKeySpans(s string, dst []redactionSpan) []redactionSpan {
	for _, loc := range sensitiveQuotedKeyPrefixRe.FindAllStringIndex(s, -1) {
		valStart := loc[1]
		if valStart >= len(s) {
			continue
		}
		valEnd := scanSensitiveValue(s, valStart, true)
		if valEnd > valStart {
			dst = append(dst, redactionSpan{start: valStart, end: valEnd, quoted: true})
		}
	}
	return dst
}

func collectKVSpans(s string, dst []redactionSpan) []redactionSpan {
	for _, loc := range sensitiveKVKeyPrefixRe.FindAllStringIndex(s, -1) {
		if loc[0] > 0 {
			prev, _ := utf8.DecodeLastRuneInString(s[:loc[0]])
			if !isKVKeyLeadingDelimiter(prev) {
				continue
			}
		}
		valStart := loc[1]
		if valStart >= len(s) {
			continue
		}
		valEnd := scanSensitiveValue(s, valStart, false)
		if valEnd > valStart {
			dst = append(dst, redactionSpan{start: valStart, end: valEnd})
		}
	}
	return dst
}

func applyRedactionSpans(s string, spans []redactionSpan) string {
	if len(spans) == 0 {
		return s
	}
	slices.SortFunc(spans, func(a, b redactionSpan) int {
		if a.start != b.start {
			return a.start - b.start
		}
		if a.end != b.end {
			return b.end - a.end
		}
		if a.quoted != b.quoted {
			if a.quoted {
				return -1
			}
			return 1
		}
		return 0
	})
	merged := make([]redactionSpan, 0, len(spans))
	for _, sp := range spans {
		if len(merged) == 0 {
			merged = append(merged, sp)
			continue
		}
		last := &merged[len(merged)-1]
		if sp.start <= last.end {
			if sp.end > last.end {
				last.end = sp.end
			}
			if sp.start == last.start && sp.quoted {
				last.quoted = true
			}
			continue
		}
		merged = append(merged, sp)
	}
	var b strings.Builder
	b.Grow(len(s))
	cursor := 0
	for _, sp := range merged {
		b.WriteString(s[cursor:sp.start])
		if sp.quoted {
			b.WriteString(`"[REDACTED]"`)
		} else {
			b.WriteString(`[REDACTED]`)
		}
		cursor = sp.end
	}
	b.WriteString(s[cursor:])
	return b.String()
}

func buildSecretReplacer(knownSecrets []string) *strings.Replacer {
	uniq := normalizeKnownSecrets(knownSecrets)
	if len(uniq) == 0 {
		return nil
	}
	pairs := make([]string, 0, len(uniq)*2)
	for _, s := range uniq {
		pairs = append(pairs, s, "[REDACTED]")
	}
	return strings.NewReplacer(pairs...)
}

// RedactKnownSecretsInText replaces any known secret values in text with [REDACTED].
func RedactKnownSecretsInText(raw string, knownSecrets ...string) string {
	if raw == "" || len(knownSecrets) == 0 {
		return raw
	}
	replacer := buildSecretReplacer(knownSecrets)
	if replacer == nil {
		return raw
	}
	return replacer.Replace(raw)
}

// RedactKnownSecretsInJSON recursively replaces any known secret values occurring inside JSON string
// literals while preserving numbers, explicit null, booleans, and structure losslessly.
func RedactKnownSecretsInJSON(raw jsontext.Value, knownSecrets ...string) jsontext.Value {
	if len(raw) == 0 || len(knownSecrets) == 0 {
		return raw
	}
	replacer := buildSecretReplacer(knownSecrets)
	if replacer == nil {
		return raw
	}
	trimmed := jsontext.Value(bytes.TrimSpace(raw))
	if len(trimmed) == 0 || !trimmed.IsValid() {
		return raw
	}
	redacted, changed, err := redactKnownSecretsNode(trimmed, replacer)
	if err != nil || !changed {
		return trimmed
	}
	return redacted
}

func redactKnownSecretsNode(node jsontext.Value, replacer *strings.Replacer) (jsontext.Value, bool, error) {
	switch node.Kind() {
	case '"':
		var s string
		if err := json.Unmarshal(node, &s); err != nil {
			return nil, false, err
		}
		replaced := replacer.Replace(s)
		if replaced == s {
			return node, false, nil
		}
		encoded, err := json.Marshal(replaced)
		if err != nil {
			return nil, false, err
		}
		return jsontext.Value(encoded), true, nil
	case '{':
		var obj map[string]jsontext.Value
		if err := json.Unmarshal(node, &obj); err != nil {
			return nil, false, err
		}
		changed := false
		out := make(map[string]jsontext.Value, len(obj))
		for k, val := range obj {
			rv, c, err := redactKnownSecretsNode(val, replacer)
			if err != nil {
				return nil, false, err
			}
			if c {
				changed = true
			}
			out[k] = rv
		}
		if !changed {
			return node, false, nil
		}
		encoded, err := json.Marshal(out, json.Deterministic(true))
		if err != nil {
			return nil, false, err
		}
		return jsontext.Value(encoded), true, nil
	case '[':
		var arr []jsontext.Value
		if err := json.Unmarshal(node, &arr); err != nil {
			return nil, false, err
		}
		changed := false
		out := make([]jsontext.Value, len(arr))
		for i, item := range arr {
			rv, c, err := redactKnownSecretsNode(item, replacer)
			if err != nil {
				return nil, false, err
			}
			if c {
				changed = true
			}
			out[i] = rv
		}
		if !changed {
			return node, false, nil
		}
		encoded, err := json.Marshal(out)
		if err != nil {
			return nil, false, err
		}
		return jsontext.Value(encoded), true, nil
	default:
		return node, false, nil
	}
}

// RedactSensitiveText scrubs both known secret values and suspected credential patterns
// (HTTP Authorization/Cookie headers, Bearer/Basic tokens, truncated JSON sensitive fields,
// and key=value / key: value pairs) from non-JSON or fallback receipt text.
// All pattern finders scan the unmodified input text independently, then overlapping spans
// are merged and replaced in a single pass so earlier rules never hide prefixes or delimiters
// needed by other rules.
func RedactSensitiveText(raw string, knownSecrets ...string) string {
	if raw == "" {
		return raw
	}
	var spans []redactionSpan
	spans = collectKnownSecretSpans(raw, knownSecrets, spans)
	spans = collectAuthSchemeSpans(raw, spans)
	spans = collectHeaderSpans(raw, spans)
	spans = collectQuotedKeySpans(raw, spans)
	spans = collectKVSpans(raw, spans)
	return applyRedactionSpans(raw, spans)
}

// IsSafeRedactableText reports whether raw is valid UTF-8 plain text free of raw NUL bytes,
// Unicode replacement characters (U+FFFD, e.g. emitted when decoding non-UTF-8 HTTP bodies), and
// non-whitespace ASCII control characters, so text-based secret redaction can inspect it reliably
// without stripping bytes that could otherwise reassemble plaintext secrets.
func IsSafeRedactableText(raw string) bool {
	if strings.IndexByte(raw, 0) >= 0 || !utf8.ValidString(raw) || strings.ContainsRune(raw, utf8.RuneError) {
		return false
	}
	for i := range len(raw) {
		b := raw[i]
		if (b < 0x20 && b != '\t' && b != '\n' && b != '\r') || b == 0x7f {
			return false
		}
	}
	return true
}

// RedactToolResultJSON encodes and redacts a raw tool execution result into SQL-safe JSON
// compatible with both SQLite TEXT and PostgreSQL JSONB:
//   - Any raw response containing raw NUL bytes or invalid UTF-8 is never byte-stripped or echoed;
//     it returns a zero-plaintext structured receipt ({"binary":true,"redacted":true,"status":"succeeded"}).
//     Note: executors that normalize raw bytes via strings.ToValidUTF8 (such as HTTP) must report
//     invalid raw encoding out-of-band via agenttool.WithInvalidEncodingHook so callers bypass
//     JSON parsing and persist SafeBinaryReceiptJSON directly.
//   - Valid UTF-8 JSON without raw NUL bytes (including literal U+FFFD or U+007F inside strings) is
//     redacted structurally (preserving large integers, arrays, and explicit null) and stored
//     directly when accepted by sqltype.ParseJSON.
//   - Valid JSON rejected by sqltype.ParseJSON (e.g. out-of-range numeric or escaped \u0000) is
//     wrapped into fallback JSON text only after structural and text redaction plus safety checks.
//   - Non-JSON responses still pass through IsSafeRedactableText before wrapping into fallback JSON.
//   - When includeStatus is true (Chat approval receipts), plain-text fallbacks include "status":"succeeded".
func RedactToolResultJSON(raw string, includeStatus bool, knownSecrets ...string) sqltype.JSON {
	if strings.IndexByte(raw, 0) >= 0 || !utf8.ValidString(raw) {
		return SafeBinaryReceiptJSON()
	}
	trimmed := strings.Trim(raw, " \t\r\n")
	if trimmed != "" && jsontext.Value(raw).IsValid() {
		redacted := RedactSensitiveJSON(jsontext.Value(trimmed))
		if len(knownSecrets) > 0 {
			redacted = RedactKnownSecretsInJSON(redacted, knownSecrets...)
		}
		if parsed, err := sqltype.ParseJSON(redacted); err == nil {
			return parsed
		}
		return marshalSafeFallbackReceipt(string(redacted), includeStatus, knownSecrets...)
	}
	return marshalSafeFallbackReceipt(raw, includeStatus, knownSecrets...)
}

func marshalSafeFallbackReceipt(raw string, includeStatus bool, knownSecrets ...string) sqltype.JSON {
	if !IsSafeRedactableText(raw) {
		return SafeBinaryReceiptJSON()
	}
	safe := RedactSensitiveText(raw, knownSecrets...)
	if !IsSafeRedactableText(safe) {
		return SafeBinaryReceiptJSON()
	}
	payload := map[string]any{"output": safe}
	if includeStatus {
		payload["status"] = "succeeded"
	}
	if encoded, err := json.Marshal(payload); err == nil {
		if parsed, pErr := sqltype.ParseJSON(encoded); pErr == nil {
			return parsed
		}
	}
	return SafeBinaryReceiptJSON()
}

// SafeBinaryReceiptJSON returns the canonical zero-plaintext structured receipt used when
// a tool produced binary, raw-NUL, or invalidly encoded response bytes.
func SafeBinaryReceiptJSON() sqltype.JSON {
	parsed, _ := sqltype.ParseJSON([]byte(`{"status":"succeeded","binary":true,"redacted":true}`))
	return parsed
}

// editableArgWhitelist enumerates safe display/content fields that an administrator may adjust when approving
// a pending action without changing identity, target routing, operation verb, or credentials.
var editableArgWhitelist = map[string]bool{
	"text":        true,
	"content":     true,
	"title":       true,
	"name":        true,
	"description": true,
	"emoji":       true,
	"reaction":    true,
	"label":       true,
	"labels":      true,
	"note":        true,
	"summary":     true,
	"reason":      true,
	"prompt":      true,
	"body":        true,
	"message":     true,
	"tags":        true,
}

// EditableArgField describes one whitelisted non-identity argument field editable during approval.
type EditableArgField struct {
	Name  string `json:"name"`
	Type  string `json:"type"`
	Title string `json:"title,omitempty"`
	Value any    `json:"value,omitempty"`
}

var editableArgTitles = map[string]string{
	"text":        "Text",
	"content":     "Content",
	"title":       "Title",
	"name":        "Name",
	"description": "Description",
	"emoji":       "Emoji",
	"reaction":    "Reaction",
	"label":       "Label",
	"labels":      "Labels",
	"note":        "Note",
	"summary":     "Summary",
	"reason":      "Reason",
	"prompt":      "Prompt",
	"body":        "Body",
	"message":     "Message",
	"tags":        "Tags",
}

func containsSensitiveKey(v any) bool {
	switch x := v.(type) {
	case map[string]any:
		for k, val := range x {
			if isSensitiveKey(k) || isHeadersContainerKey(k) {
				return true
			}
			if isToolModesContainerKey(k) {
				if tm, ok := val.(map[string]any); ok {
					for tk, tv := range tm {
						if s, isStr := tv.(string); isStr && isMCPToolModeLiteral(s) {
							continue
						}
						if isSensitiveKey(tk) || containsSensitiveKey(tv) {
							return true
						}
					}
					continue
				}
			}
			if containsSensitiveKey(val) {
				return true
			}
		}
	case []any:
		if slices.ContainsFunc(x, containsSensitiveKey) {
			return true
		}
	}
	return false
}

func isScalarArray(items []any) bool {
	for _, item := range items {
		switch item.(type) {
		case string, float64, bool:
		default:
			return false
		}
	}
	return true
}

// ExtractEditableFields returns the deterministic sorted list of whitelisted editable fields present in args,
// strictly excluding routing targets, identity fields, sensitive keys, and composite/array values containing
// nested objects or sensitive subfields. All returned values are recursively redacted.
func ExtractEditableFields(args jsontext.Value) []EditableArgField {
	if len(args) == 0 {
		return nil
	}
	var obj map[string]any
	if err := json.Unmarshal(args, &obj); err != nil || len(obj) == 0 {
		return nil
	}
	var out []EditableArgField
	for _, k := range slices.Sorted(maps.Keys(obj)) {
		if isSensitiveKey(k) || !editableArgWhitelist[k] {
			continue
		}
		v := obj[k]
		if containsSensitiveKey(v) {
			continue
		}
		fieldType := "string"
		switch typed := v.(type) {
		case string:
			fieldType = "string"
		case bool:
			fieldType = "boolean"
		case float64:
			fieldType = "number"
		case []any:
			if !isScalarArray(typed) {
				continue
			}
			fieldType = "array"
		default:
			continue
		}
		redactedVal, _ := redactValue(v)
		title := editableArgTitles[k]
		if title == "" {
			title = k
		}
		out = append(out, EditableArgField{
			Name:  k,
			Type:  fieldType,
			Title: title,
			Value: redactedVal,
		})
	}
	return out
}

// MergeAndValidateEditedArgs enforces whitelist-only field edits over originalArgs and revalidates the merged
// payload against desc.InputSchema.
func MergeAndValidateEditedArgs(desc agenttool.ResolvedTool, originalArgs, editedArgs jsontext.Value) (jsontext.Value, error) {
	if len(editedArgs) == 0 {
		return originalArgs, nil
	}
	var origObj map[string]jsontext.Value
	if err := json.Unmarshal(originalArgs, &origObj); err != nil {
		return nil, errors.ErrInvalidArgument.Wrap(err, "Original action arguments must be a JSON object")
	}
	var editObj map[string]jsontext.Value
	if err := json.Unmarshal(editedArgs, &editObj); err != nil {
		return nil, errors.ErrInvalidArgument.Wrap(err, "editedArgs must be a JSON object")
	}
	merged := make(map[string]jsontext.Value, len(origObj))
	maps.Copy(merged, origObj)
	for k, newVal := range editObj {
		origVal, existed := origObj[k]
		if existed && canonicalEqual(origVal, newVal) {
			continue
		}
		if isSensitiveKey(k) || !editableArgWhitelist[k] {
			return nil, errors.ErrInvalidArgument.New("Field " + k + " cannot be modified during approval")
		}
		if existed {
			var parsedOrig any
			if json.Unmarshal(origVal, &parsedOrig) == nil && containsSensitiveKey(parsedOrig) {
				return nil, errors.ErrInvalidArgument.New("Field " + k + " contains sensitive fields and cannot be modified during approval")
			}
		}
		var parsedNew any
		if json.Unmarshal(newVal, &parsedNew) == nil && containsSensitiveKey(parsedNew) {
			return nil, errors.ErrInvalidArgument.New("Field " + k + " cannot introduce sensitive fields during approval")
		}
		merged[k] = newVal
	}
	rawMerged, err := json.Marshal(merged)
	if err != nil {
		return nil, err
	}
	normalized, err := sqltype.ParseJSON(rawMerged)
	if err != nil {
		return nil, errors.ErrInvalidArgument.Wrap(err, "Invalid merged action arguments")
	}
	if len(desc.InputSchema) > 0 {
		schema, err := agenttool.CompileSchema(desc.InputSchema)
		if err != nil {
			return nil, err
		}
		if err := agenttool.ValidateJSON(schema, jsontext.Value(normalized.Bytes())); err != nil {
			return nil, errors.ErrInvalidArgument.Wrap(err, "Edited arguments failed tool schema validation")
		}
	}
	return jsontext.Value(normalized.Bytes()), nil
}

func canonicalEqual(a, b jsontext.Value) bool {
	na, errA := sqltype.ParseJSON(a)
	nb, errB := sqltype.ParseJSON(b)
	if errA != nil || errB != nil {
		return bytes.Equal(bytes.TrimSpace(a), bytes.TrimSpace(b))
	}
	return bytes.Equal(na.Bytes(), nb.Bytes())
}
