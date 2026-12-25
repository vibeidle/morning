package scan

import (
	"bytes"
	"cmp"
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

	maxFindings        = 200
	maxFindingsPerFile = 25
	maxSnippetRunes    = 120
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
	Files    map[string][]byte
	Manifest ManifestSummary
}

// Finding represents one deterministic static security fact with file/line location and truncated snippet.
type Finding struct {
	Severity string `json:"severity"`
	Category string `json:"category"`
	File     string `json:"file"`
	Line     int    `json:"line,omitempty"`
	Snippet  string `json:"snippet,omitempty"`
	Message  string `json:"message"`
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

// Scan inspects all non-ignored package files and manifest declarations without network or LLM calls.
func Scan(input Input) Result {
	var findings []Finding
	domainsSet := map[string]struct{}{}
	addFinding := func(f Finding) {
		if len(findings) >= maxFindings {
			return
		}
		f.Snippet = sanitizeSnippet(f.Snippet)
		findings = append(findings, f)
	}

	scanManifestSummary(input.Manifest, addFinding)

	paths := make([]string, 0, len(input.Files))
	for p := range input.Files {
		if !IsIgnoredPackagePath(p) {
			paths = append(paths, p)
		}
	}
	slices.Sort(paths)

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
				Message:  msg,
			})
			continue
		}
		scanTextFile(relPath, string(data), domainsSet, addFinding)
	}

	slices.SortFunc(findings, func(a, b Finding) int {
		return cmp.Or(
			cmp.Compare(severityRank(a.Severity), severityRank(b.Severity)),
			cmp.Compare(a.File, b.File),
			cmp.Compare(a.Line, b.Line),
			cmp.Compare(a.Category, b.Category),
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
	fileCount := 0
	record := func(f Finding) {
		if fileCount >= maxFindingsPerFile {
			return
		}
		fileCount++
		emit(f)
	}
	lines := strings.Split(content, "\n")
	for idx, rawLine := range lines {
		lineNo := idx + 1
		line := strings.TrimSuffix(rawLine, "\r")

		if lineHasHiddenRune(line, lineNo) {
			record(Finding{
				Severity: SeverityWarn,
				Category: CategoryHiddenChars,
				File:     relPath,
				Line:     lineNo,
				Snippet:  line,
				Message:  "Hidden zero-width, bidi override, or tag Unicode character detected",
			})
		} else if hiddenInstructionPattern.MatchString(line) {
			record(Finding{
				Severity: SeverityWarn,
				Category: CategoryHiddenChars,
				File:     relPath,
				Line:     lineNo,
				Snippet:  line,
				Message:  "Suspicious hidden instruction comment detected",
			})
		}

		if credentialPattern.MatchString(line) {
			record(Finding{
				Severity: SeverityWarn,
				Category: CategoryCredentials,
				File:     relPath,
				Line:     lineNo,
				Snippet:  line,
				Message:  "Environment variable or credential file access detected",
			})
		}

		if downloadExecPattern.MatchString(line) {
			record(Finding{
				Severity: SeverityWarn,
				Category: CategoryDownloadExec,
				File:     relPath,
				Line:     lineNo,
				Snippet:  line,
				Message:  "Download-and-execute shell pattern detected",
			})
		}

		for _, match := range externalURLPattern.FindAllString(line, -1) {
			host := extractExternalHost(match)
			if host == "" {
				continue
			}
			domains[host] = struct{}{}
			record(Finding{
				Severity: SeverityNote,
				Category: CategoryExternalNetwork,
				File:     relPath,
				Line:     lineNo,
				Snippet:  match,
				Message:  "External network host referenced: " + host,
			})
		}

		if dynamicEvalPattern.MatchString(line) {
			record(Finding{
				Severity: SeverityWarn,
				Category: CategoryDynamicEval,
				File:     relPath,
				Line:     lineNo,
				Snippet:  line,
				Message:  "Dynamic code evaluation pattern detected",
			})
		} else if !strings.Contains(strings.ToLower(line), "data:image/") && largeBase64Pattern.MatchString(line) {
			record(Finding{
				Severity: SeverityNote,
				Category: CategoryDynamicEval,
				File:     relPath,
				Line:     lineNo,
				Snippet:  line,
				Message:  "Large embedded base64 payload detected",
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
