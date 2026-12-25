package docs

import (
	"embed"
	"encoding/json/v2"
	"io/fs"
	"strconv"
	"strings"

	"github.com/vibeidle/morning/pkg/errors"
)

//go:embed index.html scalar-init.js
var pageAssets embed.FS

//go:embed index.html
var englishIndexHTML []byte

//go:embed index.zh.html
var chineseIndexHTML []byte

//go:embed openapi.json
var openapiDocument []byte

// Assets contains the morning documentation page and initialization script, excluding the shared Scalar runtime.
func Assets() fs.FS { return pageAssets }

// Page returns the docs HTML shell localized to Chinese or English from Accept-Language, defaulting to English.
func Page(acceptLanguage string) []byte {
	if prefersChinese(acceptLanguage) {
		return chineseIndexHTML
	}
	return englishIndexHTML
}

func prefersChinese(acceptLanguage string) bool {
	bestLang := "en"
	bestQ := -1.0
	for part := range strings.SplitSeq(acceptLanguage, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		tag, params, _ := strings.Cut(part, ";")
		tag = strings.ToLower(strings.TrimSpace(tag))
		var lang string
		switch {
		case tag == "zh" || strings.HasPrefix(tag, "zh-"):
			lang = "zh"
		case tag == "en" || strings.HasPrefix(tag, "en-"):
			lang = "en"
		default:
			continue
		}
		q := 1.0
		for param := range strings.SplitSeq(params, ";") {
			key, value, ok := strings.Cut(strings.TrimSpace(param), "=")
			if ok && strings.EqualFold(strings.TrimSpace(key), "q") {
				parsed, err := strconv.ParseFloat(strings.TrimSpace(value), 64)
				if err != nil || parsed < 0 || parsed > 1 {
					q = -1
				} else {
					q = parsed
				}
			}
		}
		if q > 0 && q > bestQ {
			bestQ = q
			bestLang = lang
		}
	}
	return bestLang == "zh"
}

// OpenAPI fills in only the running binary version and deployment Cookie names; the rest comes from generated annotations.
func OpenAPI(cookieName, buildVersion string) ([]byte, error) {
	var document map[string]any
	if err := json.Unmarshal(openapiDocument, &document); err != nil {
		return nil, errors.ErrInternal.Wrap(err, "Could not read the API document.")
	}
	info, _ := document["info"].(map[string]any)
	if info == nil {
		return nil, errors.ErrInternal.New("The API document metadata is missing.")
	}
	info["version"] = buildVersion
	components, _ := document["components"].(map[string]any)
	schemes, _ := components["securitySchemes"].(map[string]any)
	cookie, _ := schemes["CookieAuth"].(map[string]any)
	if cookie == nil {
		return nil, errors.ErrInternal.New("The API cookie scheme is missing.")
	}
	cookie["name"] = cookieName
	data, err := json.Marshal(document)
	return data, errors.ErrInternal.Wrap(err, "Could not encode the API document.")
}
