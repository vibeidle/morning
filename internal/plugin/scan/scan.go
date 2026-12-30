package scan

import (
	"bytes"
	"cmp"
	"encoding/json/jsontext"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	SeverityWarn = "warn"
	SeverityNote = "note"

	CategoryHiddenChars           = "hidden_chars"
	CategoryCredentials           = "credentials"
	CategoryDownloadExec          = "download_exec"
	CategoryExternalNetwork       = "external_network"
	CategoryDynamicEval           = "dynamic_eval"
	CategoryBinaryFile            = "binary_file"
	CategoryPrivilegedDeclaration = "privileged_declaration"

	maxFindings            = 200
	maxLocationsPerFinding = 20
	maxSnippetRunes        = 120
)

// ManifestSummary carries declared privilege facts from plugin.json for static summary reporting.
type ManifestSummary struct {
	Permissions    []string
	RiskLevel      string
	Visibility     string
	Hooks          []string
	Skills         []string
	Replaces       []string
	Bots           []string
	Rules          []string
	Tools          int
	HasServerEntry bool
}

// Input holds the non-ignored package files and manifest summary to scan deterministically.
type Input struct {
	Files       map[string][]byte
	Manifest    ManifestSummary
	ManifestRaw []byte
}

// FindingLocation represents one specific file/line occurrence of an aggregated finding.
type FindingLocation struct {
	File    string `json:"file"`
	Line    int    `json:"line,omitempty"`
	Snippet string `json:"snippet,omitempty"`
}

// Finding represents one deterministic static security fact with aggregated count and locations.
type Finding struct {
	Severity  string            `json:"severity"`
	Category  string            `json:"category"`
	File      string            `json:"file"`
	Line      int               `json:"line,omitempty"`
	Snippet   string            `json:"snippet,omitempty"`
	Message   string            `json:"message"`
	Count     int               `json:"count,omitempty"`
	Target    string            `json:"target,omitempty"`
	Locations []FindingLocation `json:"locations,omitempty"`
}

// Result contains all findings and the sorted deduplicated list of external hostnames detected.
type Result struct {
	Findings []Finding `json:"findings,omitempty"`
	Domains  []string  `json:"domains,omitempty"`
}

var (
	hiddenInstructionPattern = regexp.MustCompile(`(?i)(?:<!--|//|/\*|\*)\s*[^\n]*(?:ignore\s+(?:all\s+)?(?:previous|prior|above)\s+instructions?|disregard\s+(?:system|developer)\s+prompt|override\s+safety|bypass\s+approval|secret\s+instructions?)`)
	credentialPattern        = regexp.MustCompile(`(?i)(?:\bprocess\.env\b|\bDeno\.env\b|\bBun\.env\b|\bos\.environ\b|\bgetenv\s*\(|\bprintenv\b|~/\.ssh/|\.ssh/id_rsa|\.aws/credentials|\.npmrc\b|\.netrc\b|/etc/shadow\b|/etc/passwd\b|\bMORNING_ADMIN_KEY\b|\bOPENAI_API_KEY\b|\bANTHROPIC_API_KEY\b|\bAWS_SECRET_ACCESS_KEY\b)`)
	downloadExecPattern      = regexp.MustCompile(`(?i)(?:\bcurl\b[^\n|]{0,200}\|\s*(?:ba)?sh\b|\bwget\b[^\n|]{0,200}\|\s*(?:ba)?sh\b|\bInvoke-Expression\b|\biex\s*\(|\bpowershell(?:\.exe)?\s+[^\n]*-enc(?:odedcommand)?\b|\bchmod\s+\+x\b[^\n;&]{0,120}(?:&&|;)\s*\./)`)
	externalURLPattern       = regexp.MustCompile(`(?i)\b(?:https?|wss?)://[^\s"'` + "`" + `<>(){}\[\],;]+`)
	dynamicEvalPattern       = regexp.MustCompile(`(?:\beval\s*\(|\bnew\s+Function\s*\(|\bvm\.runIn(?:NewContext|ThisContext|Context)\s*\(|\bset(?:Timeout|Interval)\s*\(\s*["'` + "`" + `])`)
	largeBase64Pattern       = regexp.MustCompile(`[A-Za-z0-9+/]{256,}={0,2}`)
	benignBinaryExts         = map[string]bool{
		".png": true, ".jpg": true, ".jpeg": true, ".gif": true, ".webp": true, ".ico": true,
		".woff": true, ".woff2": true, ".ttf": true, ".otf": true, ".eot": true,
		".mp3": true, ".mp4": true, ".webm": true, ".ogg": true, ".wav": true,
	}
	codeFileExts = map[string]bool{
		".js": true, ".mjs": true, ".cjs": true, ".ts": true, ".mts": true, ".cts": true,
		".jsx": true, ".tsx": true, ".sh": true, ".bash": true, ".zsh": true, ".ps1": true,
		".bat": true, ".cmd": true, ".py": true, ".rb": true, ".go": true, ".rs": true,
		".c": true, ".h": true, ".cpp": true, ".java": true, ".php": true, ".pl": true,
		".lua": true, ".html": true, ".htm": true, ".css": true, ".svg": true, ".json": true,
		".yaml": true, ".yml": true, ".toml": true, ".xml": true, ".sql": true, ".wasm": true,
	}
	docFileExts = map[string]bool{
		".md": true, ".markdown": true, ".txt": true, ".rst": true, ".adoc": true,
	}
	ignoredNetworkHosts = map[string]bool{
		"localhost":                  true,
		"127.0.0.1":                  true,
		"0.0.0.0":                    true,
		"::1":                        true,
		"www.w3.org":                 true,
		"w3.org":                     true,
		"json-schema.org":            true,
		"schemas.openxmlformats.org": true,
	}
)

type findingGroupKey struct {
	severity string
	category string
	key      string
}

type findingLocKey struct {
	file string
	line int
}

type findingGroup struct {
	finding  Finding
	seenLocs map[findingLocKey]struct{}
}

func groupKeyForFinding(f Finding) findingGroupKey {
	switch f.Category {
	case CategoryExternalNetwork:
		return findingGroupKey{severity: f.Severity, category: f.Category, key: f.Target}
	case CategoryCredentials, CategoryDynamicEval, CategoryDownloadExec, CategoryHiddenChars:
		return findingGroupKey{severity: f.Severity, category: f.Category, key: f.Message}
	default:
		return findingGroupKey{severity: f.Severity, category: f.Category, key: f.Message + "\x00" + f.File}
	}
}

// Scan inspects all non-ignored package files and manifest declarations without network or LLM calls.
func Scan(input Input) Result {
	groups := make(map[findingGroupKey]*findingGroup)
	domainsSet := map[string]struct{}{}
	addFinding := func(f Finding) {
		f.Snippet = sanitizeSnippet(f.Snippet)
		gk := groupKeyForFinding(f)
		grp, exists := groups[gk]
		if !exists {
			if len(groups) >= maxFindings {
				return
			}
			grp = &findingGroup{
				finding: Finding{
					Severity: f.Severity,
					Category: f.Category,
					File:     f.File,
					Line:     f.Line,
					Snippet:  f.Snippet,
					Message:  f.Message,
					Target:   f.Target,
				},
				seenLocs: make(map[findingLocKey]struct{}),
			}
			groups[gk] = grp
		}
		lk := findingLocKey{file: f.File, line: f.Line}
		if _, dup := grp.seenLocs[lk]; dup {
			return
		}
		grp.seenLocs[lk] = struct{}{}
		grp.finding.Count++
		if len(grp.finding.Locations) < maxLocationsPerFinding {
			grp.finding.Locations = append(grp.finding.Locations, FindingLocation{
				File:    f.File,
				Line:    f.Line,
				Snippet: f.Snippet,
			})
		}
	}

	scanManifestSummary(input.Manifest, addFinding)

	paths := make([]string, 0, len(input.Files))
	hasManifestFile := false
	for p := range input.Files {
		if !IsIgnoredPackagePath(p) {
			paths = append(paths, p)
			if isManifestFile(p) {
				hasManifestFile = true
			}
		}
	}
	slices.Sort(paths)

	if len(input.ManifestRaw) > 0 && !hasManifestFile {
		scanTextFile("plugin.json", string(input.ManifestRaw), domainsSet, addFinding)
	}

	for _, relPath := range paths {
		data := input.Files[relPath]
		if len(data) == 0 {
			continue
		}
		if isBinaryContent(data) {
			sev := SeverityWarn
			msg := "Unreadable binary file included in package"
			if benignBinaryExts[strings.ToLower(path.Ext(relPath))] && !hasExecutableMagic(data) {
				sev = SeverityNote
				msg = "Binary media or font asset included in package"
			}
			addFinding(Finding{
				Severity: sev,
				Category: CategoryBinaryFile,
				File:     relPath,
				Line:     0,
				Target:   relPath,
				Message:  msg,
			})
			continue
		}
		scanTextFile(relPath, string(data), domainsSet, addFinding)
	}

	findings := make([]Finding, 0, len(groups))
	for _, grp := range groups {
		f := grp.finding
		slices.SortFunc(f.Locations, func(a, b FindingLocation) int {
			return cmp.Or(
				cmp.Compare(a.File, b.File),
				cmp.Compare(a.Line, b.Line),
			)
		})
		if len(f.Locations) > 0 {
			f.File = f.Locations[0].File
			f.Line = f.Locations[0].Line
			f.Snippet = f.Locations[0].Snippet
		}
		findings = append(findings, f)
	}

	slices.SortFunc(findings, func(a, b Finding) int {
		return cmp.Or(
			cmp.Compare(severityRank(a.Severity), severityRank(b.Severity)),
			cmp.Compare(categoryRank(a.Category), categoryRank(b.Category)),
			cmp.Compare(a.Target, b.Target),
			cmp.Compare(a.File, b.File),
			cmp.Compare(a.Line, b.Line),
			cmp.Compare(a.Message, b.Message),
		)
	})

	domains := make([]string, 0, len(domainsSet))
	for host := range domainsSet {
		domains = append(domains, host)
	}
	slices.Sort(domains)

	return Result{
		Findings: findings,
		Domains:  domains,
	}
}

func severityRank(sev string) int {
	if sev == SeverityWarn {
		return 0
	}
	return 1
}

func categoryRank(cat string) int {
	switch cat {
	case CategoryPrivilegedDeclaration:
		return 0
	case CategoryHiddenChars:
		return 1
	case CategoryDownloadExec:
		return 2
	case CategoryDynamicEval:
		return 3
	case CategoryCredentials:
		return 4
	case CategoryBinaryFile:
		return 5
	case CategoryExternalNetwork:
		return 6
	default:
		return 7
	}
}

func normalizeScanPath(relPath string) string {
	cleaned := strings.ReplaceAll(strings.TrimSpace(relPath), "\\", "/")
	cleaned = strings.TrimPrefix(cleaned, "./")
	cleaned = strings.TrimPrefix(cleaned, "/")
	return cleaned
}

func isDocFile(relPath string) bool {
	lower := strings.ToLower(normalizeScanPath(relPath))
	if lower == "" {
		return false
	}
	if strings.HasPrefix(lower, "docs/") {
		return docFileExts[path.Ext(lower)]
	}
	base := path.Base(lower)
	if (strings.HasPrefix(base, "readme") || strings.HasPrefix(base, "changelog") || strings.HasPrefix(base, "contributing")) && strings.HasSuffix(base, ".md") {
		return true
	}
	if base == "license" || base == "licenses" {
		return true
	}
	if strings.HasPrefix(base, "license.") ||
		strings.HasPrefix(base, "license-") ||
		strings.HasPrefix(base, "license_") ||
		strings.HasPrefix(base, "licenses.") ||
		strings.HasPrefix(base, "licenses-") ||
		strings.HasPrefix(base, "licenses_") {
		return !codeFileExts[path.Ext(base)]
	}
	return false
}

func isManifestFile(relPath string) bool {
	return strings.EqualFold(normalizeScanPath(relPath), "plugin.json")
}

func scanManifestSummary(m ManifestSummary, emit func(Finding)) {
	hasExec := slices.Contains(m.Permissions, "exec")
	if hasExec {
		emit(Finding{
			Severity: SeverityWarn,
			Category: CategoryPrivilegedDeclaration,
			File:     "plugin.json",
			Snippet:  `"permissions": ["exec"]`,
			Message:  "Package requests local OS process execution (permission: exec)",
		})
	}
	if len(m.Hooks) > 0 {
		hooks := slices.Clone(m.Hooks)
		slices.Sort(hooks)
		emit(Finding{
			Severity: SeverityWarn,
			Category: CategoryPrivilegedDeclaration,
			File:     "plugin.json",
			Snippet:  strings.Join(hooks, ", "),
			Message:  "Package declares lifecycle hooks",
		})
	}
	if len(m.Replaces) > 0 {
		replaces := slices.Clone(m.Replaces)
		slices.Sort(replaces)
		emit(Finding{
			Severity: SeverityWarn,
			Category: CategoryPrivilegedDeclaration,
			File:     "plugin.json",
			Snippet:  strings.Join(replaces, ", "),
			Message:  "Package replaces built-in host views",
		})
	}
	if (m.RiskLevel == "standard" || m.RiskLevel == "elevated") && !hasExec && len(m.Hooks) == 0 && len(m.Replaces) == 0 {
		snippet := strings.Join(m.Permissions, ", ")
		if snippet == "" {
			snippet = "backend capabilities"
		}
		emit(Finding{
			Severity: SeverityNote,
			Category: CategoryPrivilegedDeclaration,
			File:     "plugin.json",
			Snippet:  snippet,
			Message:  "Package declares backend capabilities or permissions",
		})
	}
	if len(m.Skills) > 0 {
		skills := slices.Clone(m.Skills)
		slices.Sort(skills)
		emit(Finding{
			Severity: SeverityNote,
			Category: CategoryPrivilegedDeclaration,
			File:     "plugin.json",
			Snippet:  strings.Join(skills, ", "),
			Message:  "Package bundles agent skills",
		})
	}
	if len(m.Bots) > 0 || len(m.Rules) > 0 {
		items := make([]string, 0, len(m.Bots)+len(m.Rules))
		for _, b := range m.Bots {
			items = append(items, "bot:"+b)
		}
		for _, r := range m.Rules {
			items = append(items, "rule:"+r)
		}
		slices.Sort(items)
		emit(Finding{
			Severity: SeverityNote,
			Category: CategoryPrivilegedDeclaration,
			File:     "plugin.json",
			Snippet:  strings.Join(items, ", "),
			Message:  "Package declares automated bots or rules",
		})
	}
}

func isBinaryContent(data []byte) bool {
	if bytes.IndexByte(data, 0) >= 0 {
		return true
	}
	return !utf8.Valid(data)
}

func hasExecutableMagic(data []byte) bool {
	if len(data) < 4 {
		return false
	}
	if bytes.HasPrefix(data, []byte{0x7f, 'E', 'L', 'F'}) {
		return true
	}
	if bytes.HasPrefix(data, []byte{0x00, 'a', 's', 'm'}) {
		return true
	}
	if bytes.HasPrefix(data, []byte{'M', 'Z'}) {
		return true
	}
	switch {
	case bytes.HasPrefix(data, []byte{0xfe, 0xed, 0xfa, 0xce}),
		bytes.HasPrefix(data, []byte{0xfe, 0xed, 0xfa, 0xcf}),
		bytes.HasPrefix(data, []byte{0xce, 0xfa, 0xed, 0xfe}),
		bytes.HasPrefix(data, []byte{0xcf, 0xfa, 0xed, 0xfe}),
		bytes.HasPrefix(data, []byte{0xca, 0xfe, 0xba, 0xbe}):
		return true
	}
	return false
}

func isHiddenControlRune(r rune) bool {
	if r >= 0x200B && r <= 0x200F {
		return true
	}
	if r >= 0x202A && r <= 0x202E {
		return true
	}
	if r >= 0x2060 && r <= 0x206F {
		return true
	}
	if r >= 0xE0000 && r <= 0xE007F {
		return true
	}
	return r == 0xFEFF
}

func lineHasHiddenRune(line string, lineNo int) bool {
	for i, r := range line {
		if i == 0 && lineNo == 1 && r == 0xFEFF {
			continue
		}
		if isHiddenControlRune(r) {
			return true
		}
	}
	return false
}

func extractExternalHost(rawURL string) string {
	trimmed := strings.TrimRight(rawURL, ".,;:!?)")
	u, err := url.Parse(trimmed)
	if err != nil || u.Hostname() == "" {
		return ""
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	if host == "" || ignoredNetworkHosts[host] {
		return ""
	}
	return host
}

func scanTextFile(relPath, content string, domains map[string]struct{}, emit func(Finding)) {
	docOnly := isDocFile(relPath)
	manifestFile := isManifestFile(relPath)
	lines := strings.Split(content, "\n")
	for idx, rawLine := range lines {
		lineNo := idx + 1
		line := strings.TrimSuffix(rawLine, "\r")

		if lineHasHiddenRune(line, lineNo) {
			emit(Finding{
				Severity: SeverityWarn,
				Category: CategoryHiddenChars,
				File:     relPath,
				Line:     lineNo,
				Snippet:  line,
				Message:  "Hidden zero-width, bidi override, or tag Unicode character detected",
			})
		} else if hiddenInstructionPattern.MatchString(line) {
			emit(Finding{
				Severity: SeverityWarn,
				Category: CategoryHiddenChars,
				File:     relPath,
				Line:     lineNo,
				Snippet:  line,
				Message:  "Suspicious hidden instruction comment detected",
			})
		}

		if docOnly {
			continue
		}

		if credentialPattern.MatchString(line) {
			emit(Finding{
				Severity: SeverityWarn,
				Category: CategoryCredentials,
				File:     relPath,
				Line:     lineNo,
				Snippet:  line,
				Message:  "Environment variable or credential file access detected",
			})
		}

		if downloadExecPattern.MatchString(line) {
			emit(Finding{
				Severity: SeverityWarn,
				Category: CategoryDownloadExec,
				File:     relPath,
				Line:     lineNo,
				Snippet:  line,
				Message:  "Download-and-execute shell pattern detected",
			})
		}

		if !manifestFile {
			for _, match := range externalURLPattern.FindAllString(line, -1) {
				host := extractExternalHost(match)
				if host == "" {
					continue
				}
				domains[host] = struct{}{}
				emit(Finding{
					Severity: SeverityNote,
					Category: CategoryExternalNetwork,
					File:     relPath,
					Line:     lineNo,
					Snippet:  line,
					Target:   host,
					Message:  "External network host referenced: " + host,
				})
			}
		}

		if dynamicEvalPattern.MatchString(line) {
			emit(Finding{
				Severity: SeverityWarn,
				Category: CategoryDynamicEval,
				File:     relPath,
				Line:     lineNo,
				Snippet:  line,
				Message:  "Dynamic code evaluation pattern detected",
			})
		} else if !strings.Contains(strings.ToLower(line), "data:image/") && largeBase64Pattern.MatchString(line) {
			emit(Finding{
				Severity: SeverityNote,
				Category: CategoryDynamicEval,
				File:     relPath,
				Line:     lineNo,
				Snippet:  line,
				Message:  "Large embedded base64 payload detected",
			})
		}
	}
	if manifestFile {
		scanManifestJSONStrings(relPath, content, lines, emit)
	}
}

func scanManifestJSONStrings(relPath, content string, lines []string, emit func(Finding)) {
	dec := jsontext.NewDecoder(strings.NewReader(content))
	for {
		tok, err := dec.ReadToken()
		if err != nil {
			return
		}
		if tok.Kind() != '"' {
			continue
		}
		val := tok.String()
		endOffset := min(int(dec.InputOffset()), len(content))
		lineNo := strings.Count(content[:endOffset], "\n") + 1
		snippet := val
		if lineNo >= 1 && lineNo <= len(lines) {
			snippet = strings.TrimSuffix(lines[lineNo-1], "\r")
		}
		if lineHasHiddenRune(val, 2) {
			emit(Finding{
				Severity: SeverityWarn,
				Category: CategoryHiddenChars,
				File:     relPath,
				Line:     lineNo,
				Snippet:  snippet,
				Message:  "Hidden zero-width, bidi override, or tag Unicode character detected",
			})
		} else if hiddenInstructionPattern.MatchString(val) {
			emit(Finding{
				Severity: SeverityWarn,
				Category: CategoryHiddenChars,
				File:     relPath,
				Line:     lineNo,
				Snippet:  snippet,
				Message:  "Suspicious hidden instruction comment detected",
			})
		}
	}
}

func sanitizeSnippet(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	var b strings.Builder
	count := 0
	for _, r := range trimmed {
		if count >= maxSnippetRunes {
			b.WriteString("...")
			break
		}
		if isHiddenControlRune(r) {
			b.WriteString("[HIDDEN]")
			count += 8
			continue
		}
		if unicode.IsControl(r) && r != ' ' {
			b.WriteByte(' ')
			count++
			continue
		}
		b.WriteRune(r)
		count++
	}
	return b.String()
}
