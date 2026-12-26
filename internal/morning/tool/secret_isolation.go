package tool

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

var redactedJSONString = jsontext.Value(`"[REDACTED]"`)

// NewApprovalSecretID generates an opaque identifier for an isolated approval secret bundle.
func NewApprovalSecretID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return "asec_" + hex.EncodeToString(b[:])
}

func escapeJSONPointer(token string) string {
	token = strings.ReplaceAll(token, "~", "~0")
	return strings.ReplaceAll(token, "/", "~1")
}

func unescapeJSONPointer(token string) string {
	token = strings.ReplaceAll(token, "~1", "/")
	return strings.ReplaceAll(token, "~0", "~")
}

func parseObjectHeaderPointer(ptr string) (headerName string, ok bool) {
	parts := strings.Split(ptr, "/")
	if len(parts) < 3 {
		return "", false
	}
	if !strings.EqualFold(unescapeJSONPointer(parts[len(parts)-2]), "headers") {
		return "", false
	}
	return unescapeJSONPointer(parts[len(parts)-1]), true
}

func extractAuthSchemeCredential(val string) string {
	fields := strings.Fields(val)
	if len(fields) == 2 {
		switch strings.ToLower(fields[0]) {
		case "bearer", "basic", "token", "apikey":
			return fields[1]
		}
	}
	return ""
}

// IsolateSensitiveArgs recursively extracts values of sensitive fields from raw JSON arguments,
// replacing them in-place with "[REDACTED]" while preserving exact JSON representations of all
// non-sensitive values. secretsJSON maps RFC 6901 JSON Pointers to the original raw JSON values.
func IsolateSensitiveArgs(raw jsontext.Value) (sanitized jsontext.Value, secretsJSON jsontext.Value, hasSecrets bool, err error) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return jsontext.Value(`{}`), nil, false, nil
	}
	v := jsontext.Value(trimmed)
	if !v.IsValid() {
		return nil, nil, false, errors.ErrInvalidArgument.New("Invalid JSON arguments")
	}
	secrets := make(map[string]jsontext.Value)
	out, err := isolateJSONNode(v, "", secrets)
	if err != nil {
		return nil, nil, false, err
	}
	if len(secrets) == 0 {
		return v, nil, false, nil
	}
	secRaw, err := json.Marshal(secrets, json.Deterministic(true))
	if err != nil {
		return nil, nil, false, err
	}
	normSanitized, err := sqltype.ParseJSON(out)
	if err != nil {
		return nil, nil, false, err
	}
	return jsontext.Value(normSanitized.Bytes()), jsontext.Value(secRaw), true, nil
}

func isolateHeadersJSONNode(node jsontext.Value, ptr string, secrets map[string]jsontext.Value) (jsontext.Value, error) {
	switch node.Kind() {
	case '{':
		var obj map[string]jsontext.Value
		if err := json.Unmarshal(node, &obj); err != nil {
			return nil, err
		}
		changed := false
		out := make(map[string]jsontext.Value, len(obj))
		for _, hk := range slices.Sorted(maps.Keys(obj)) {
			hdrPtr := ptr + "/" + escapeJSONPointer(hk)
			hv := obj[hk]
			if isJSONEmptyOrRedactedString(hv) {
				out[hk] = hv
				continue
			}
			secrets[hdrPtr] = jsontext.Value(strings.TrimSpace(string(hv)))
			out[hk] = redactedJSONString
			changed = true
		}
		if !changed {
			return node, nil
		}
		encoded, err := json.Marshal(out, json.Deterministic(true))
		if err != nil {
			return nil, err
		}
		return jsontext.Value(encoded), nil
	case '[':
		var arr []jsontext.Value
		if err := json.Unmarshal(node, &arr); err != nil {
			return nil, err
		}
		changed := false
		out := make([]jsontext.Value, len(arr))
		for i, item := range arr {
			itemPtr := ptr + "/" + strconv.Itoa(i)
			if item.Kind() == '{' {
				var itemObj map[string]jsontext.Value
				if err := json.Unmarshal(item, &itemObj); err == nil {
					_, hasName := itemObj["name"]
					hv, hasVal := itemObj["value"]
					if hasName && hasVal {
						itemChanged := false
						itemOut := make(map[string]jsontext.Value, len(itemObj))
						for _, ik := range slices.Sorted(maps.Keys(itemObj)) {
							iv := itemObj[ik]
							fieldPtr := itemPtr + "/" + escapeJSONPointer(ik)
							if ik == "value" {
								if isJSONEmptyOrRedactedString(hv) {
									itemOut[ik] = iv
								} else {
									secrets[fieldPtr] = jsontext.Value(strings.TrimSpace(string(iv)))
									itemOut[ik] = redactedJSONString
									itemChanged = true
								}
								continue
							}
							if isSensitiveKey(ik) {
								secrets[fieldPtr] = jsontext.Value(strings.TrimSpace(string(iv)))
								itemOut[ik] = redactedJSONString
								itemChanged = true
								continue
							}
							sanitizedField, err := isolateJSONNode(iv, fieldPtr, secrets)
							if err != nil {
								return nil, err
							}
							if string(sanitizedField) != string(iv) {
								itemChanged = true
							}
							itemOut[ik] = sanitizedField
						}
						if itemChanged {
							encodedItem, err := json.Marshal(itemOut, json.Deterministic(true))
							if err != nil {
								return nil, err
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
			sanitizedItem, err := isolateJSONNode(item, itemPtr, secrets)
			if err != nil {
				return nil, err
			}
			if string(sanitizedItem) != string(item) {
				changed = true
			}
			out[i] = sanitizedItem
		}
		if !changed {
			return node, nil
		}
		encoded, err := json.Marshal(out)
		if err != nil {
			return nil, err
		}
		return jsontext.Value(encoded), nil
	case '"':
		if !isJSONEmptyOrRedactedString(node) {
			secrets[ptr] = jsontext.Value(strings.TrimSpace(string(node)))
			return redactedJSONString, nil
		}
		return node, nil
	default:
		return isolateJSONNode(node, ptr, secrets)
	}
}

func isolateToolModesJSONNode(node jsontext.Value, ptr string, secrets map[string]jsontext.Value) (jsontext.Value, error) {
	var obj map[string]jsontext.Value
	if err := json.Unmarshal(node, &obj); err != nil {
		return nil, err
	}
	changed := false
	out := make(map[string]jsontext.Value, len(obj))
	for _, k := range slices.Sorted(maps.Keys(obj)) {
		childPtr := ptr + "/" + escapeJSONPointer(k)
		val := obj[k]
		if isJSONToolModeLiteral(val) {
			out[k] = val
			continue
		}
		if isSensitiveKey(k) {
			secrets[childPtr] = jsontext.Value(strings.TrimSpace(string(val)))
			out[k] = redactedJSONString
			changed = true
			continue
		}
		sanitizedChild, err := isolateJSONNode(val, childPtr, secrets)
		if err != nil {
			return nil, err
		}
		if string(sanitizedChild) != string(val) {
			changed = true
		}
		out[k] = sanitizedChild
	}
	if !changed {
		return node, nil
	}
	encoded, err := json.Marshal(out, json.Deterministic(true))
	if err != nil {
		return nil, err
	}
	return jsontext.Value(encoded), nil
}

func isolateJSONNode(node jsontext.Value, ptr string, secrets map[string]jsontext.Value) (jsontext.Value, error) {
	switch node.Kind() {
	case '{':
		var obj map[string]jsontext.Value
		if err := json.Unmarshal(node, &obj); err != nil {
			return nil, err
		}
		changed := false
		out := make(map[string]jsontext.Value, len(obj))
		for _, k := range slices.Sorted(maps.Keys(obj)) {
			childPtr := ptr + "/" + escapeJSONPointer(k)
			val := obj[k]
			if isSensitiveKey(k) {
				secrets[childPtr] = jsontext.Value(strings.TrimSpace(string(val)))
				out[k] = redactedJSONString
				changed = true
				continue
			}
			if isHeadersContainerKey(k) {
				sanitizedHeaders, err := isolateHeadersJSONNode(val, childPtr, secrets)
				if err != nil {
					return nil, err
				}
				if string(sanitizedHeaders) != string(val) {
					changed = true
				}
				out[k] = sanitizedHeaders
				continue
			}
			if isToolModesContainerKey(k) && val.Kind() == '{' {
				sanitizedModes, err := isolateToolModesJSONNode(val, childPtr, secrets)
				if err != nil {
					return nil, err
				}
				if string(sanitizedModes) != string(val) {
					changed = true
				}
				out[k] = sanitizedModes
				continue
			}
			sanitizedChild, err := isolateJSONNode(val, childPtr, secrets)
			if err != nil {
				return nil, err
			}
			if string(sanitizedChild) != string(val) {
				changed = true
			}
			out[k] = sanitizedChild
		}
		if !changed {
			return node, nil
		}
		encoded, err := json.Marshal(out, json.Deterministic(true))
		if err != nil {
			return nil, err
		}
		return jsontext.Value(encoded), nil

	case '[':
		var arr []jsontext.Value
		if err := json.Unmarshal(node, &arr); err != nil {
			return nil, err
		}
		changed := false
		out := make([]jsontext.Value, len(arr))
		for i, item := range arr {
			childPtr := ptr + "/" + strconv.Itoa(i)
			sanitizedItem, err := isolateJSONNode(item, childPtr, secrets)
			if err != nil {
				return nil, err
			}
			if string(sanitizedItem) != string(item) {
				changed = true
			}
			out[i] = sanitizedItem
		}
		if !changed {
			return node, nil
		}
		encoded, err := json.Marshal(out)
		if err != nil {
			return nil, err
		}
		return jsontext.Value(encoded), nil

	default:
		return node, nil
	}
}

// RestoreSensitiveArgs re-hydrates isolated secret values into sanitized JSON arguments using the
// JSON Pointer map produced by IsolateSensitiveArgs.
func RestoreSensitiveArgs(sanitized jsontext.Value, secretsJSON jsontext.Value) (jsontext.Value, error) {
	trimmed := strings.TrimSpace(string(sanitized))
	if trimmed == "" {
		trimmed = `{}`
	}
	secTrimmed := strings.TrimSpace(string(secretsJSON))
	if secTrimmed == "" || secTrimmed == "{}" {
		return jsontext.Value(trimmed), nil
	}
	var secrets map[string]jsontext.Value
	if err := json.Unmarshal(jsontext.Value(secTrimmed), &secrets); err != nil {
		return nil, errors.ErrInternal.Wrap(err, "Stored approval secret payload is invalid")
	}
	if len(secrets) == 0 {
		return jsontext.Value(trimmed), nil
	}
	restored, err := restoreJSONNode(jsontext.Value(trimmed), "", secrets)
	if err != nil {
		return nil, err
	}
	norm, err := sqltype.ParseJSON(restored)
	if err != nil {
		return nil, err
	}
	return jsontext.Value(norm.Bytes()), nil
}

func restoreJSONNode(node jsontext.Value, ptr string, secrets map[string]jsontext.Value) (jsontext.Value, error) {
	if rawSecret, ok := secrets[ptr]; ok {
		return rawSecret, nil
	}
	switch node.Kind() {
	case '{':
		var obj map[string]jsontext.Value
		if err := json.Unmarshal(node, &obj); err != nil {
			return nil, err
		}
		out := make(map[string]jsontext.Value, len(obj))
		for _, k := range slices.Sorted(maps.Keys(obj)) {
			childPtr := ptr + "/" + escapeJSONPointer(k)
			val, err := restoreJSONNode(obj[k], childPtr, secrets)
			if err != nil {
				return nil, err
			}
			out[k] = val
		}
		encoded, err := json.Marshal(out, json.Deterministic(true))
		if err != nil {
			return nil, err
		}
		return jsontext.Value(encoded), nil

	case '[':
		var arr []jsontext.Value
		if err := json.Unmarshal(node, &arr); err != nil {
			return nil, err
		}
		out := make([]jsontext.Value, len(arr))
		for i, item := range arr {
			childPtr := ptr + "/" + strconv.Itoa(i)
			val, err := restoreJSONNode(item, childPtr, secrets)
			if err != nil {
				return nil, err
			}
			out[i] = val
		}
		encoded, err := json.Marshal(out)
		if err != nil {
			return nil, err
		}
		return jsontext.Value(encoded), nil

	default:
		return node, nil
	}
}

// ExtractSecretStrings returns distinct non-empty string values stored inside an isolated secrets payload
// (sorted longest-first) so receipt fallbacks can scrub echoed secrets even outside JSON keys.
func ExtractSecretStrings(secretsJSON jsontext.Value) []string {
	trimmed := strings.TrimSpace(string(secretsJSON))
	if trimmed == "" || trimmed == "{}" {
		return nil
	}
	var secrets map[string]jsontext.Value
	if err := json.Unmarshal(jsontext.Value(trimmed), &secrets); err != nil || len(secrets) == 0 {
		return nil
	}
	seen := make(map[string]struct{})
	addString := func(s string) {
		if len(s) >= 3 && s != "[REDACTED]" {
			seen[s] = struct{}{}
		}
	}
	var collect func(jsontext.Value, bool)
	collect = func(node jsontext.Value, skipShort bool) {
		v := jsontext.Value(bytes.TrimSpace(node))
		if len(v) == 0 || !v.IsValid() {
			return
		}
		switch v.Kind() {
		case '"':
			var s string
			if err := json.Unmarshal(v, &s); err == nil {
				if skipShort && len(s) < 8 {
					return
				}
				addString(s)
				if rawInterior := string(v[1 : len(v)-1]); len(rawInterior) >= 3 && rawInterior != s && rawInterior != "[REDACTED]" {
					seen[rawInterior] = struct{}{}
				}
				if cred := extractAuthSchemeCredential(s); cred != "" {
					addString(cred)
				}
			}
		case '{':
			var obj map[string]jsontext.Value
			if err := json.Unmarshal(v, &obj); err == nil {
				for _, val := range obj {
					collect(val, skipShort)
				}
			}
		case '[':
			var arr []jsontext.Value
			if err := json.Unmarshal(v, &arr); err == nil {
				for _, item := range arr {
					collect(item, skipShort)
				}
			}
		}
	}
	for ptr, val := range secrets {
		headerName, isObjHeader := parseObjectHeaderPointer(ptr)
		skipShort := isObjHeader && !isSensitiveKey(headerName)
		collect(val, skipShort)
	}
	if len(seen) == 0 {
		return nil
	}
	out := make([]string, 0, len(seen))
	for s := range seen {
		out = append(out, s)
	}
	slices.SortFunc(out, func(a, b string) int {
		if len(a) != len(b) {
			return len(b) - len(a)
		}
		return strings.Compare(a, b)
	})
	return out
}
