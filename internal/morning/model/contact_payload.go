package model

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"strings"
)

// ContactPayloadFields holds normalized extension fields extracted from a contact's raw JSON payload.
type ContactPayloadFields struct {
	Gender            string
	RemarkDescription string
	Alias             string
	EnterpriseName    string
}

// ExtractContactPayloadFields lazily decodes known contact extension fields from raw JSON bytes.
// Decoding into map[string]jsontext.Value ensures out-of-range numeric tokens (such as 1e400)
// in one field never abort extraction of sibling or fallback fields.
func ExtractContactPayloadFields(raw []byte) ContactPayloadFields {
	if len(raw) == 0 {
		return ContactPayloadFields{}
	}
	var obj map[string]jsontext.Value
	if err := json.Unmarshal(raw, &obj); err != nil || len(obj) == 0 {
		return ContactPayloadFields{}
	}

	pickString := func(keys ...string) string {
		for _, k := range keys {
			val, ok := obj[k]
			if !ok {
				continue
			}
			var s string
			if err := json.Unmarshal(val, &s); err != nil {
				continue
			}
			if trimmed := strings.TrimSpace(s); trimmed != "" {
				return trimmed
			}
		}
		return ""
	}

	pickGender := func(keys ...string) string {
		for _, k := range keys {
			val, ok := obj[k]
			if !ok {
				continue
			}
			var s string
			if err := json.Unmarshal(val, &s); err == nil {
				if trimmed := strings.TrimSpace(s); trimmed != "" {
					return trimmed
				}
				continue
			}
			var n float64
			if err := json.Unmarshal(val, &n); err == nil {
				switch n {
				case 1:
					return "male"
				case 2:
					return "female"
				}
			}
		}
		return ""
	}

	return ContactPayloadFields{
		Gender:            pickGender("gender", "sex"),
		RemarkDescription: pickString("remarkDescription", "description", "remarkDesc"),
		Alias:             pickString("alias", "handle", "username"),
		EnterpriseName:    pickString("enterpriseName", "corpName", "companyName"),
	}
}
