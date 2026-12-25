package desktop

import (
	"encoding/xml"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"unicode"

	"github.com/egoist/mygo/i18n"
)

func TestLaunchProcessLocale(t *testing.T) {
	t.Parallel()
	supported := []string{"en", "zh-Hans"}
	for _, tc := range []struct {
		name      string
		env       string
		saved     []string
		system    []string
		supported []string
		want      string
	}{
		{name: "env en overrides saved and system zh", env: "en", saved: []string{"zh-Hans"}, system: []string{"zh-Hans-CN"}, supported: supported, want: "en"},
		{name: "env zh-Hans overrides saved and system en", env: "zh-Hans", saved: []string{"en"}, system: []string{"en-US"}, supported: supported, want: "zh-Hans"},
		{name: "env zh_CN normalizes to zh-Hans", env: "zh_CN", saved: []string{"en"}, system: []string{"en-US"}, supported: supported, want: "zh-Hans"},
		{name: "invalid non-empty env POSIX ignores saved en and falls back to system zh", env: "POSIX", saved: []string{"en"}, system: []string{"zh-Hans-CN"}, supported: supported, want: "zh-Hans"},
		{name: "invalid non-empty env POSIX ignores saved zh and falls back to system en", env: "POSIX", saved: []string{"zh-Hans"}, system: []string{"en-US"}, supported: supported, want: "en"},
		{name: "whitespace-only env reads saved choice", env: "   ", saved: []string{"en"}, system: []string{"zh-Hans-CN"}, supported: supported, want: "en"},
		{name: "saved en overrides system zh", saved: []string{"en"}, system: []string{"zh-Hans-CN"}, supported: supported, want: "en"},
		{name: "saved zh-Hans overrides system en", saved: []string{"zh-Hans"}, system: []string{"en-US"}, supported: supported, want: "zh-Hans"},
		{name: "follow system zh", system: []string{"zh-Hans-CN", "en-US"}, supported: supported, want: "zh-Hans"},
		{name: "follow system en", system: []string{"en-US", "zh-Hans-CN"}, supported: supported, want: "en"},
		{name: "follow system skips unsupported", system: []string{"fr-FR", "zh-Hans"}, supported: supported, want: "zh-Hans"},
		{name: "follow system falls back to default", system: []string{"fr-FR"}, supported: supported, want: "en"},
		{name: "unsupported saved falls back to system match", saved: []string{"fr"}, system: []string{"zh-Hans-CN"}, supported: supported, want: "zh-Hans"},
		{name: "empty supported defaults to en", system: []string{"zh-Hans-CN"}, want: "en"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := launchProcessLocale(tc.env, tc.saved, tc.system, tc.supported); got != tc.want {
				t.Errorf("launchProcessLocale(%q, %q, %q, %q) = %q, want %q", tc.env, tc.saved, tc.system, tc.supported, got, tc.want)
			}
		})
	}
}

func TestBuildScriptBundleLocalizations(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile(filepath.Join("..", "..", "scripts", "build.sh"))
	if err != nil {
		t.Fatal(err)
	}
	script := string(data)
	start := strings.Index(script, "make_bundle() {")
	if start < 0 {
		t.Fatal("scripts/build.sh is missing make_bundle()")
	}
	body := script[start:]
	if end := strings.Index(body, "\n}\n"); end >= 0 {
		body = body[:end]
	}
	if !strings.Contains(body, `plutil -insert CFBundleDevelopmentRegion -string en "$plist"`) {
		t.Fatal("make_bundle must set CFBundleDevelopmentRegion to en")
	}
	const prefix = `plutil -insert CFBundleLocalizations -xml '`
	idx := strings.Index(body, prefix)
	if idx < 0 {
		t.Fatal("make_bundle must insert CFBundleLocalizations")
	}
	rest := body[idx+len(prefix):]
	xmlText, _, ok := strings.Cut(rest, `'`)
	if !ok {
		t.Fatal("unterminated CFBundleLocalizations XML argument in make_bundle")
	}
	var parsed struct {
		XMLName xml.Name `xml:"array"`
		Values  []string `xml:"string"`
	}
	if err := xml.Unmarshal([]byte(xmlText), &parsed); err != nil {
		t.Fatalf("parse CFBundleLocalizations XML %q: %v", xmlText, err)
	}
	want := i18n.Languages()
	if !slices.Equal(parsed.Values, want) {
		t.Fatalf("CFBundleLocalizations = %q, want catalog languages %q", parsed.Values, want)
	}
}

// menuAllowedFixedTerms lists fixed product and technical terms that may appear
// in Latin letters inside Simplified Chinese menu and tray labels.
var menuAllowedFixedTerms = []string{
	"morning",
	"API",
	"Agent",
	"Finder",
	"LAN",
}

// zhDeviceMovePrefixes are macOS-localized Window menu prefixes followed by an
// external display or Sidecar device name (such as a monitor or iPad name).
var zhDeviceMovePrefixes = []string{
	"移到",
	"全部移到",
	"将全部移到",
	"移至",
	"全部移至",
}

type menuLabelEntry struct {
	Path  string `json:"path"`
	Label string `json:"label"`
}

func checkMenuLabelsForLocale(locale string, entries []menuLabelEntry, deviceNames ...string) []string {
	var violations []string
	for _, entry := range entries {
		label := strings.TrimSpace(entry.Label)
		if label == "" {
			continue
		}
		if reason := menuLabelViolation(locale, entry.Path, label, deviceNames); reason != "" {
			violations = append(violations, entry.Path+": "+label+" ("+reason+")")
		}
	}
	return violations
}

func menuLabelViolation(locale, path, label string, deviceNames []string) string {
	switch locale {
	case "en":
		for _, r := range label {
			if unicode.Is(unicode.Han, r) {
				return "contains Chinese characters"
			}
		}
		return ""
	case "zh-Hans":
		candidate := stripLocalizedDeviceName(path, label, deviceNames)
		candidate = stripAllowedFixedTerms(candidate, menuAllowedFixedTerms)
		for _, r := range candidate {
			if (r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z') {
				return "contains unexpected Latin text"
			}
		}
		return ""
	default:
		return "unsupported locale " + locale
	}
}

func stripLocalizedDeviceName(path, label string, deviceNames []string) string {
	if !strings.HasPrefix(path, "窗口/") || len(deviceNames) == 0 {
		return label
	}
	for _, prefix := range zhDeviceMovePrefixes {
		if rest, ok := strings.CutPrefix(label, prefix); ok && rest != "" {
			name := strings.TrimSpace(rest)
			name = strings.Trim(name, "“”\"「」")
			if slices.Contains(deviceNames, name) {
				return prefix
			}
		}
	}
	return label
}

func stripAllowedFixedTerms(text string, terms []string) string {
	out := text
	for _, term := range terms {
		out = stripWordBoundedTerm(out, term)
	}
	return out
}

func stripWordBoundedTerm(text, term string) string {
	if term == "" {
		return text
	}
	var b strings.Builder
	for i := 0; i < len(text); {
		if strings.HasPrefix(text[i:], term) {
			beforeOK := i == 0 || !isASCIILetter(text[i-1])
			afterIdx := i + len(term)
			afterOK := afterIdx == len(text) || !isASCIILetter(text[afterIdx])
			if beforeOK && afterOK {
				i = afterIdx
				continue
			}
		}
		b.WriteByte(text[i])
		i++
	}
	return b.String()
}

func isASCIILetter(b byte) bool {
	return (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z')
}

func TestCheckMenuLabelsForLocale(t *testing.T) {
	t.Parallel()
	devices := []string{"DELL U2720Q", "Mi Monitor", "Alex's iPad"}
	goodZH := []menuLabelEntry{
		{Path: "morning", Label: "morning"},
		{Path: "morning/关于morning", Label: "关于morning"},
		{Path: "编辑/撤销", Label: "撤销"},
		{Path: "编辑/重做", Label: "重做"},
		{Path: "帮助/API 文档", Label: "API 文档"},
		{Path: "窗口/移到 Mi Monitor", Label: "移到 Mi Monitor"},
		{Path: "窗口/全部移到DELL U2720Q", Label: "全部移到DELL U2720Q"},
		{Path: "窗口/移到“Alex's iPad”", Label: "移到“Alex's iPad”"},
		{Path: "tray/Agent", Label: "Agent 会话 — 已停止"},
		{Path: "tray/Open", Label: "打开 morning"},
	}
	if violations := checkMenuLabelsForLocale("zh-Hans", goodZH, devices...); len(violations) != 0 {
		t.Fatalf("unexpected zh-Hans violations: %v", violations)
	}

	badZH := []menuLabelEntry{
		{Path: "编辑/Undo", Label: "Undo"},
		{Path: "编辑/Redo", Label: "Redo"},
		{Path: "编辑/AutoFill", Label: "AutoFill"},
		{Path: "窗口/Move to Mi Monitor", Label: "Move to Mi Monitor"},
		{Path: "窗口/移到 Move & Resize", Label: "移到 Move & Resize"},
		{Path: "tray/Agent", Label: "Agent 会话 — stopped"},
	}
	if violations := checkMenuLabelsForLocale("zh-Hans", badZH, devices...); len(violations) != len(badZH) {
		t.Fatalf("zh-Hans caught %d violations, want %d: %v", len(violations), len(badZH), violations)
	}

	goodEN := []menuLabelEntry{
		{Path: "morning", Label: "morning"},
		{Path: "Edit/Undo", Label: "Undo"},
		{Path: "Help/API documentation", Label: "API documentation"},
		{Path: "tray/Agent", Label: "Agent session — Stopped"},
	}
	if violations := checkMenuLabelsForLocale("en", goodEN); len(violations) != 0 {
		t.Fatalf("unexpected en violations: %v", violations)
	}

	badEN := []menuLabelEntry{
		{Path: "编辑", Label: "编辑"},
		{Path: "Edit/撤销", Label: "撤销"},
		{Path: "tray/Agent", Label: "Agent 会话 — 已停止"},
	}
	if violations := checkMenuLabelsForLocale("en", badEN); len(violations) != len(badEN) {
		t.Fatalf("en caught %d violations, want %d: %v", len(violations), len(badEN), violations)
	}
}
