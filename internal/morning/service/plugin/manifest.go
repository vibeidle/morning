// Package plugin owns validated installed packages and their execution lifecycle.
package plugin

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	stderrors "errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/santhosh-tekuri/jsonschema/v6"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/plugin/scan"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/id"
	"github.com/vibeidle/morning/pkg/version"
)

const defaultHookTimeoutMs = 1000

var (
	errReadPackage          = stderrors.New("read package")
	engineMorningPattern    = regexp.MustCompile(`^>=(\d+)\.(\d+)\.(\d+)$`)
	releaseSemverPattern    = regexp.MustCompile(`^v?(\d+)\.(\d+)\.(\d+)(?:-([0-9A-Za-z.-]+))?(?:\+([0-9A-Za-z.-]+))?$`)
	strictSemverPattern     = regexp.MustCompile(`^(\d+)\.(\d+)\.(\d+)(?:-([0-9A-Za-z.-]+))?(?:\+([0-9A-Za-z.-]+))?$`)
	pseudoPrereleasePattern = regexp.MustCompile(`^(?:(?:[0-9A-Za-z.-]+\.)?0\.)?\d{14}-[0-9a-f]{12}$`)
	uiIDPattern             = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)
	uiReplacesPattern       = regexp.MustCompile(`^(?:channel:[a-z0-9][a-z0-9_-]{0,63}|entities|library)$`)
	serverExportNamePattern = regexp.MustCompile(`^[A-Za-z_$][A-Za-z0-9_$-]{0,63}$`)
	svgPathPattern          = regexp.MustCompile(`^[MmLlHhVvCcSsQqTtAaZz0-9.,+\-\s]+$`)
	svgViewBoxPattern       = regexp.MustCompile(`^-?\d+(?:\.\d+)?\s+-?\d+(?:\.\d+)?\s+\d+(?:\.\d+)?\s+\d+(?:\.\d+)?$`)
	lucideIconPattern       = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,48}$`)
	runningMorningVersion   = version.Current
)

const (
	maxSVGPathBytes       = 2048
	maxKeywords           = 10
	maxLocalizedEntries   = 32
	maxLocalizedTextRunes = 2048
)

func validateLocalizedTextMap(field string, values map[string]string) error {
	if len(values) > maxLocalizedEntries {
		return errors.ErrInvalidArgument.Newf("Package %s cannot exceed %d entries", field, maxLocalizedEntries)
	}
	for k, v := range values {
		if strings.TrimSpace(k) == "" || strings.ContainsRune(k, 0) {
			return errors.ErrInvalidArgument.Newf("Package %s keys must be non-empty strings without NUL bytes", field)
		}
		runeCount := utf8.RuneCountInString(v)
		if runeCount == 0 || runeCount > maxLocalizedTextRunes || strings.ContainsRune(v, 0) {
			return errors.ErrInvalidArgument.Newf("Package %s values must be 1-%d characters without NUL bytes", field, maxLocalizedTextRunes)
		}
	}
	return nil
}

// ValidServerExportName reports whether name is a valid ui.server handler export name
// (valid JS identifier or hyphenated name, max 64 chars, not "default").
func ValidServerExportName(name string) bool {
	if name == "" || name == "default" || len(name) > 64 || strings.HasSuffix(name, "-") {
		return false
	}
	return serverExportNamePattern.MatchString(name)
}

// ValidateUIReplacesTarget reports whether target is a valid ui.pages[].replaces value.
func ValidateUIReplacesTarget(target string) bool {
	return uiReplacesPattern.MatchString(target)
}

// ValidateOptionalVersion checks that version is either empty or valid SemVer (M4).
func ValidateOptionalVersion(v string) error {
	if v == "" {
		return nil
	}
	if !strictSemverPattern.MatchString(v) {
		return errors.ErrInvalidArgument.New("version must be valid SemVer (e.g. 0.1.0): " + v)
	}
	return nil
}

// ValidateRemoteVersion enforces non-empty valid SemVer for remote source resolution and pack (M4).
func ValidateRemoteVersion(v string) error {
	if strings.TrimSpace(v) == "" {
		return errors.ErrInvalidArgument.New("version is required for remote plugin sources and pack")
	}
	return ValidateOptionalVersion(v)
}

func validateHTTPURLField(field, raw string) error {
	if raw == "" {
		return nil
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil {
		return errors.ErrInvalidArgument.New(field + " must be an http(s) URL without userinfo")
	}
	return nil
}

func validatePermissions(perms []string) error {
	seen := make(map[string]struct{}, len(perms))
	for _, perm := range perms {
		if !model.ValidPluginPermission(perm) {
			return errors.ErrInvalidArgument.New("Unknown permission: " + perm)
		}
		if _, dup := seen[perm]; dup {
			return errors.ErrInvalidArgument.New("Duplicate permission: " + perm)
		}
		seen[perm] = struct{}{}
	}
	return nil
}

func validateTopLevelMetadata(m model.PluginManifest) error {
	if err := validateEngines(m.Engines, runningMorningVersion()); err != nil {
		return err
	}
	if !id.ValidPackageName(m.Name) {
		return errors.ErrInvalidArgument.New("Invalid package name: " + m.Name)
	}
	if model.ReservedPackageNamespace(m.Name) {
		return errors.ErrInvalidArgument.New("Reserved package namespace: " + m.Name)
	}
	if err := ValidateOptionalVersion(m.Version); err != nil {
		return err
	}
	if strings.TrimSpace(m.Description) == "" || strings.ContainsRune(m.Description, 0) {
		return errors.ErrInvalidArgument.New("Package description is required")
	}
	if err := validateLocalizedTextMap("titles", m.Titles); err != nil {
		return err
	}
	if err := validateLocalizedTextMap("descriptions", m.Descriptions); err != nil {
		return err
	}
	if err := validateIcon(m.Icon); err != nil {
		return err
	}
	if err := validateHTTPURLField("homepage", m.Homepage); err != nil {
		return err
	}
	if err := validateHTTPURLField("repository", m.Repository); err != nil {
		return err
	}
	if len(m.Keywords) > maxKeywords {
		return errors.ErrInvalidArgument.Newf("Package keywords cannot exceed %d entries", maxKeywords)
	}
	for _, kw := range m.Keywords {
		if strings.TrimSpace(kw) == "" || strings.ContainsRune(kw, 0) {
			return errors.ErrInvalidArgument.New("Package keywords must be non-empty strings")
		}
	}
	switch m.Visibility {
	case "", model.PluginVisibilityAdmin, model.PluginVisibilityAll:
	default:
		return errors.ErrInvalidArgument.New(`visibility must be "admin" or "all"`)
	}
	if err := validatePermissions(m.Permissions); err != nil {
		return err
	}
	if !m.HasContribution() {
		return errors.ErrInvalidArgument.New("Package requires at least one contribution (tools, skills, hooks, automation, templates, or ui)")
	}
	return nil
}

func validateHookDeclarations(hooks map[string]model.PluginHook) error {
	for point, hook := range hooks {
		switch point {
		case model.HookPrepare, model.HookBefore, model.HookAfter, model.HookBeforeSend:
		default:
			return errors.ErrInvalidArgument.New("Unknown hook point: " + point)
		}
		if hook.TimeoutMs != nil && *hook.TimeoutMs <= 0 {
			return errors.ErrInvalidArgument.New("Hook timeoutMs must be positive")
		}
		if (point == model.HookPrepare || point == model.HookBeforeSend) && hook.Tools != nil {
			return errors.ErrInvalidArgument.New("Invalid tools for " + point)
		}
		if point == model.HookBefore || point == model.HookBeforeSend {
			if hook.OnError != "allow" && hook.OnError != "deny" {
				return errors.ErrInvalidArgument.New("Hook " + point + " requires explicit onError (allow or deny)")
			}
		} else if hook.OnError != "" {
			return errors.ErrInvalidArgument.New("Invalid onError for " + point)
		}
		for _, name := range hook.Tools {
			if name == "" || len(name) > 512 || strings.ContainsAny(name, "\x00\r\n \t") {
				return errors.ErrInvalidArgument.New("Invalid hook tool name: " + name)
			}
		}
	}
	return nil
}

// Validate checks the complete bundle before any installation can become visible.
func Validate(b model.PluginBundle) error {
	m := b.Manifest
	if err := validateTopLevelMetadata(m); err != nil {
		return err
	}
	encoded, err := json.Marshal(m)
	if err != nil {
		return errors.ErrInvalidArgument.New("Invalid manifest")
	}
	if err := validateManifestShape(encoded); err != nil {
		return err
	}
	if err := validateContributions(m); err != nil {
		return err
	}
	size := len(encoded)
	for p, data := range b.Files {
		if !validPath(p) || p == "plugin.json" {
			return errors.ErrInvalidArgument.New("Invalid package file path: " + p)
		}
		if scan.IsIgnoredPackagePath(p) {
			return errors.ErrInvalidArgument.New("Ignored package file path is not allowed: " + p)
		}
		size += len(data)
	}
	if size > model.MaxPluginBundleBytes {
		return errors.ErrResourceExhausted.New("Package exceeds 32 MiB")
	}
	exists := func(p string) error {
		if !validPath(p) {
			return errors.ErrInvalidArgument.New("Invalid package reference: " + p)
		}
		if _, ok := b.Files[p]; !ok {
			return errors.ErrInvalidArgument.New("Missing package file: " + p)
		}
		return nil
	}
	checkScript := func(script string) error {
		if err := exists(script); err != nil {
			return err
		}
		if ext := path.Ext(script); ext != ".js" && ext != ".ts" {
			return errors.ErrInvalidArgument.New("Package script must be JS or TS")
		}
		if len(b.Files[script]) == 0 || !utf8.Valid(b.Files[script]) {
			return errors.ErrInvalidArgument.New("Package script must be nonempty UTF-8")
		}
		return nil
	}
	for _, t := range m.Tools {
		if err := checkScript(t.Script); err != nil {
			return err
		}
	}
	if err := validateHookDeclarations(m.Hooks); err != nil {
		return err
	}
	for _, hook := range m.Hooks {
		if err := checkScript(hook.Script); err != nil {
			return err
		}
	}
	if m.UI != nil && m.UI.Server != nil {
		if err := checkScript(m.UI.Server.Entry); err != nil {
			return err
		}
	}
	if m.Automation != nil {
		for _, bot := range m.Automation.Bots {
			if bot.Soul == "" {
				continue
			}
			if err := exists(bot.Soul); err != nil {
				return err
			}
			if strings.ToLower(path.Ext(bot.Soul)) != ".md" {
				return errors.ErrInvalidArgument.New("Bot soul file must be a .md file: " + bot.Soul)
			}
			data := b.Files[bot.Soul]
			if !utf8.Valid(data) {
				return errors.ErrInvalidArgument.New("Bot soul file must be valid UTF-8: " + bot.Soul)
			}
			if len(data) > model.BotSoulSectionMaxBytes {
				return errors.ErrInvalidArgument.New("Bot soul file exceeds 32 KiB: " + bot.Soul)
			}
		}
		for _, rule := range m.Automation.Rules {
			if rule.Action.Kind == "script" {
				if err := checkScript(rule.Action.Script); err != nil {
					return err
				}
			}
		}
	}
	for _, p := range append(append([]string{}, m.Docs...), m.Templates...) {
		if err := exists(p); err != nil {
			return err
		}
	}
	for _, p := range b.EffectiveDocs() {
		if !utf8.Valid(b.Files[p]) {
			return errors.ErrInvalidArgument.New("Package documentation must be UTF-8")
		}
	}
	for _, p := range b.LocalizedReadmePaths() {
		if !utf8.Valid(b.Files[p]) {
			return errors.ErrInvalidArgument.New("Package documentation must be UTF-8")
		}
	}
	for _, p := range m.Templates {
		if path.Ext(p) != ".data" {
			return errors.ErrInvalidArgument.New("Template paths must end in .data")
		}
	}
	if err := validateUIFiles(m.UI, exists); err != nil {
		return err
	}
	if err := validateSkillFiles(m.Skills, b.Files, exists); err != nil {
		return err
	}
	if err := validateConfig(m); err != nil {
		return err
	}
	return nil
}

func validateIcon(icon *model.PluginIcon) error {
	if icon == nil {
		return nil
	}
	if icon.Name != "" {
		if icon.Path != "" || icon.ViewBox != "" || icon.Mode != "" {
			return errors.ErrInvalidArgument.New("Icon cannot mix name and SVG path fields")
		}
		if !lucideIconPattern.MatchString(icon.Name) {
			return errors.ErrInvalidArgument.New("Invalid Lucide icon name: " + icon.Name)
		}
		return nil
	}
	if strings.TrimSpace(icon.Path) == "" || len(icon.Path) > maxSVGPathBytes || !svgPathPattern.MatchString(icon.Path) {
		return errors.ErrInvalidArgument.New("Invalid SVG icon path")
	}
	if icon.ViewBox != "" && !svgViewBoxPattern.MatchString(icon.ViewBox) {
		return errors.ErrInvalidArgument.New("Invalid SVG icon viewBox")
	}
	if icon.Mode != "" && icon.Mode != "stroke" && icon.Mode != "fill" {
		return errors.ErrInvalidArgument.New("SVG icon mode must be stroke or fill")
	}
	return nil
}

var (
	allowedPanelSlots        = []string{"channel.aside", "entity.detail", "table.view", "dashboard.widget", "record.detail"}
	databaseActionPlacements = []string{"table.toolbar", "row.menu", "record.header"}
	// "channel.header" is deprecated and no longer rendered by the host UI,
	// but remains accepted by Manifest v1 validation for backward compatibility.
	allowedActionPlacements = []string{"channel.header", "session.menu", "message.menu", "table.toolbar", "row.menu", "record.header"}
)

func isAllowedUIEntryExt(p string) bool {
	switch strings.ToLower(path.Ext(p)) {
	case ".html", ".ts", ".tsx":
		return true
	default:
		return false
	}
}

func validateUI(manifest model.PluginManifest) error {
	ui := manifest.UI
	if ui == nil {
		return nil
	}
	if ui.Server != nil {
		if strings.TrimSpace(ui.Server.Entry) == "" {
			return errors.ErrInvalidArgument.New("ui.server.entry is required")
		}
		if ext := strings.ToLower(path.Ext(ui.Server.Entry)); ext != ".js" && ext != ".ts" {
			return errors.ErrInvalidArgument.New("ui.server.entry must be a .js or .ts file: " + ui.Server.Entry)
		}
		for handlerName, h := range ui.Server.Handlers {
			if !ValidServerExportName(handlerName) {
				return errors.ErrInvalidArgument.New("Invalid ui.server handler name: " + handlerName)
			}
			if len(bytes.TrimSpace(h.InputSchema)) > 0 {
				if _, err := agenttool.CompileSchema(h.InputSchema); err != nil {
					return errors.ErrInvalidArgument.Wrap(err, "ui.server/handlers/"+handlerName+"/inputSchema")
				}
			}
			if len(bytes.TrimSpace(h.OutputSchema)) > 0 {
				if _, err := agenttool.CompileSchema(h.OutputSchema); err != nil {
					return errors.ErrInvalidArgument.Wrap(err, "ui.server/handlers/"+handlerName+"/outputSchema")
				}
			}
		}
	}
	viewIDs := make(map[string]struct{}, len(ui.Pages)+len(ui.Panels))
	for _, page := range ui.Pages {
		if !uiIDPattern.MatchString(page.ID) {
			return errors.ErrInvalidArgument.New("Invalid ui.pages id: " + page.ID)
		}
		if _, dup := viewIDs[page.ID]; dup {
			return errors.ErrInvalidArgument.New("Duplicate ui view id: " + page.ID)
		}
		viewIDs[page.ID] = struct{}{}
		if strings.TrimSpace(page.Title) == "" {
			return errors.ErrInvalidArgument.New("ui.pages title is required: " + page.ID)
		}
		hasEntry := page.Entry != ""
		hasBoard := page.Board != ""
		if hasEntry == hasBoard {
			return errors.ErrInvalidArgument.New("ui.pages must declare exactly one of entry or board: " + page.ID)
		}
		if hasEntry && !isAllowedUIEntryExt(page.Entry) {
			return errors.ErrInvalidArgument.New("ui.pages entry must be an .html, .ts, or .tsx file: " + page.Entry)
		}
		if hasBoard && strings.ToLower(path.Ext(page.Board)) != ".json" {
			return errors.ErrInvalidArgument.New("ui.pages board must be a .json file: " + page.Board)
		}
		if page.Replaces != "" && !uiReplacesPattern.MatchString(page.Replaces) {
			return errors.ErrInvalidArgument.New("Invalid ui.pages replaces target: " + page.Replaces)
		}
		if err := validateIcon(page.Icon); err != nil {
			return err
		}
		if page.Reference != nil {
			if _, err := agenttool.CompileSchema(page.Reference); err != nil {
				return errors.ErrInvalidArgument.Wrap(err, "Invalid ui.pages reference schema")
			}
		}
	}
	for _, panel := range ui.Panels {
		if !uiIDPattern.MatchString(panel.ID) {
			return errors.ErrInvalidArgument.New("Invalid ui.panels id: " + panel.ID)
		}
		if _, dup := viewIDs[panel.ID]; dup {
			return errors.ErrInvalidArgument.New("Duplicate ui view id: " + panel.ID)
		}
		viewIDs[panel.ID] = struct{}{}
		if !slices.Contains(allowedPanelSlots, panel.Slot) {
			return errors.ErrInvalidArgument.New("Unsupported ui.panels slot: " + panel.Slot)
		}
		if strings.TrimSpace(panel.Title) == "" {
			return errors.ErrInvalidArgument.New("ui.panels title is required: " + panel.ID)
		}
		if !isAllowedUIEntryExt(panel.Entry) {
			return errors.ErrInvalidArgument.New("ui.panels entry must be an .html, .ts, or .tsx file: " + panel.Entry)
		}
		if err := validateIcon(panel.Icon); err != nil {
			return err
		}
	}
	actionIDs := make(map[string]struct{}, len(ui.Actions))
	for _, action := range ui.Actions {
		if !uiIDPattern.MatchString(action.ID) {
			return errors.ErrInvalidArgument.New("Invalid ui.actions id: " + action.ID)
		}
		if _, dup := actionIDs[action.ID]; dup {
			return errors.ErrInvalidArgument.New("Duplicate ui.actions id: " + action.ID)
		}
		actionIDs[action.ID] = struct{}{}
		if !slices.Contains(allowedActionPlacements, action.Placement) {
			return errors.ErrInvalidArgument.New("Unsupported ui.actions placement: " + action.Placement)
		}
		if strings.TrimSpace(action.Title) == "" {
			return errors.ErrInvalidArgument.New("ui.actions title is required: " + action.ID)
		}
		hasOpen := action.Open != ""
		hasRun := action.Run != ""
		if hasOpen == hasRun {
			return errors.ErrInvalidArgument.New("ui.actions entry must declare exactly one of open or run: " + action.ID)
		}
		if hasRun && !slices.Contains(databaseActionPlacements, action.Placement) {
			return errors.ErrInvalidArgument.New("ui.actions run is only supported on database placements (table.toolbar, row.menu, record.header): " + action.ID)
		}
		if hasOpen {
			if _, ok := viewIDs[action.Open]; !ok {
				return errors.ErrInvalidArgument.New("ui.actions open target not found in ui.pages or ui.panels: " + action.Open)
			}
		} else {
			if ui.Server == nil || strings.TrimSpace(ui.Server.Entry) == "" {
				return errors.ErrInvalidArgument.New("ui.actions run requires ui.server to be declared: " + action.Run)
			}
			if !ValidServerExportName(action.Run) {
				return errors.ErrInvalidArgument.New("ui.actions run target is not a valid ui.server handler name: " + action.Run)
			}
		}
		if err := validateIcon(action.Icon); err != nil {
			return err
		}
	}
	return nil
}

func validateSkills(skills []model.PluginSkill) error {
	if len(skills) > model.MaxChannelSkills {
		return errors.ErrInvalidArgument.Newf("Package declares too many skills (max %d)", model.MaxChannelSkills)
	}
	seen := make(map[string]struct{}, len(skills))
	for _, s := range skills {
		if !id.ValidSemantic(s.ID) {
			return errors.ErrInvalidArgument.New("Invalid skill id: " + s.ID)
		}
		if _, dup := seen[s.ID]; dup {
			return errors.ErrInvalidArgument.New("Duplicate skill id: " + s.ID)
		}
		seen[s.ID] = struct{}{}
		if strings.TrimSpace(s.Name) == "" {
			return errors.ErrInvalidArgument.New("Skill name is required: " + s.ID)
		}
		if strings.ToLower(path.Ext(s.File)) != ".md" {
			return errors.ErrInvalidArgument.New("Skill file must be a .md file: " + s.File)
		}
	}
	return nil
}

func validateSkillFiles(skills []model.PluginSkill, files map[string][]byte, exists func(string) error) error {
	for _, s := range skills {
		if err := exists(s.File); err != nil {
			return err
		}
		data := files[s.File]
		if len(bytes.TrimSpace(data)) == 0 || !utf8.Valid(data) {
			return errors.ErrInvalidArgument.New("Skill file must be nonempty UTF-8: " + s.File)
		}
		if len(data) > model.MaxChannelSkillBytes {
			return errors.ErrInvalidArgument.New("Skill file exceeds 256 KiB: " + s.File)
		}
	}
	return nil
}

func validateUIFiles(ui *model.PluginUI, exists func(string) error) error {
	if ui == nil {
		return nil
	}
	for _, page := range ui.Pages {
		if page.Entry != "" {
			if err := exists(page.Entry); err != nil {
				return err
			}
		}
		if page.Board != "" {
			if err := exists(page.Board); err != nil {
				return err
			}
		}
		for _, p := range page.Assets {
			if err := exists(p); err != nil {
				return err
			}
		}
	}
	for _, panel := range ui.Panels {
		if err := exists(panel.Entry); err != nil {
			return err
		}
		for _, p := range panel.Assets {
			if err := exists(p); err != nil {
				return err
			}
		}
	}
	return nil
}

func validateConfig(m model.PluginManifest) error {
	if len(m.Config) > 0 && (!m.Config.IsValid() || m.Config.Kind() != '{') {
		return errors.ErrInvalidArgument.New("Package config must be an object")
	}
	if len(m.ConfigSchema) == 0 {
		return nil
	}
	if !m.ConfigSchema.IsValid() || m.ConfigSchema.Kind() != '{' {
		return errors.ErrInvalidArgument.New("Package configSchema must be an object")
	}
	if err := validateNoNestedWriteOnly(m.ConfigSchema); err != nil {
		return err
	}
	if _, err := parseConfigBindingSpecs(m.ConfigSchema); err != nil {
		return err
	}
	compiled, err := agenttool.CompileSchema(m.ConfigSchema)
	if err != nil {
		return errors.ErrInvalidArgument.Wrap(err, "Invalid configSchema")
	}
	if compiled.Bool != nil && !*compiled.Bool || compiled.Types != nil && !slices.Contains(compiled.Types.ToStrings(), "object") {
		return errors.ErrInvalidArgument.New("Package configSchema must allow an object")
	}
	if len(m.Config) > 0 {
		relaxedSchema := stripTopLevelRequired(m.ConfigSchema)
		relaxedCompiled, err := agenttool.CompileSchema(relaxedSchema)
		if err != nil {
			return errors.ErrInvalidArgument.Wrap(err, "Invalid configSchema")
		}
		if err := agenttool.ValidateJSON(relaxedCompiled, m.Config); err != nil {
			return errors.ErrInvalidArgument.Wrap(err, "Package config does not match configSchema")
		}
	}
	return nil
}

func validPath(p string) bool {
	return filepath.IsLocal(filepath.FromSlash(p)) && fs.ValidPath(p) && p != "." && !strings.ContainsAny(p, "\\\x00\r\n%")
}

// manifestSchema is the package manifest shape the installer validates.
func manifestSchema() string {
	permEnum := `["library.read","library.write","channels.read","channels.write","people.read","people.write","events.read","events.write","notify","net","llm","exec"]`
	toolSchema := `{"type":"object","required":["script","inputSchema"],"additionalProperties":false,"properties":{"description":{"type":"string"},"script":{"type":"string","description":"Relative JS/TS file exporting a default function"},"inputSchema":{"type":["object","boolean"]},"outputSchema":{"type":["object","boolean"]},"readOnly":{"type":"boolean"},"agentVisible":{"type":"boolean"},"coalesce":{"enum":["latest","none"]},"parameters":{"type":"object","additionalProperties":{"enum":["file","table","outputDir"]}},"chatEntry":{"type":"string","minLength":1},"outputKind":{"enum":["value","run","report","table"]},"partialStatus":{"type":"boolean"},"recoverWriteReceipt":{"type":"boolean"},"redactInput":{"type":"boolean"}}}`
	hookEntry := `{"type":"object","required":["script"],"additionalProperties":false,"properties":{"script":{"type":"string"},"order":{"type":"integer"},"timeoutMs":{"type":"integer","minimum":1,"default":1000}`
	beforeHookEntry := `{"type":"object","required":["script","onError"],"additionalProperties":false,"properties":{"script":{"type":"string"},"order":{"type":"integer"},"timeoutMs":{"type":"integer","minimum":1,"default":1000}`
	hookTools := `,"tools":{"type":"array","items":{"type":"string"}}`
	hookOnError := `,"onError":{"enum":["allow","deny"]}`
	hooks := `{"type":"object","additionalProperties":false,"properties":{"agent.prepare":` + hookEntry + `}},"tool.before":` + beforeHookEntry + hookTools + hookOnError + `}},"tool.after":` + hookEntry + hookTools + `}},"message.before_send":` + beforeHookEntry + hookOnError + `}}}}`
	engines := `{"type":"object","additionalProperties":false,"properties":{"morning":{"type":"string","pattern":"^>=[0-9]+\\.[0-9]+\\.[0-9]+$"}}}`
	iconSchema := `{"oneOf":[{"type":"string","pattern":"^[a-z0-9][a-z0-9-]{0,48}$"},{"type":"object","required":["path"],"additionalProperties":false,"properties":{"path":{"type":"string","minLength":1,"maxLength":2048},"viewBox":{"type":"string"},"mode":{"enum":["stroke","fill"]}}}]}`
	localizedTextSchema := `{"type":"object","maxProperties":32,"additionalProperties":{"type":"string","minLength":1,"maxLength":2048}}`
	titlesSchema := `{"type":"object","additionalProperties":{"type":"string"}}`
	pageSchema := `{"type":"object","required":["id","title"],"additionalProperties":false,"oneOf":[{"required":["entry"],"not":{"required":["board"]}},{"required":["board"],"not":{"required":["entry"]}}],"properties":{"id":{"type":"string","pattern":"^[a-z0-9][a-z0-9_-]{0,63}$"},"entry":{"type":"string"},"board":{"type":"string"},"assets":{"type":"array","items":{"type":"string"}},"title":{"type":"string","minLength":1},"titles":` + titlesSchema + `,"icon":` + iconSchema + `,"keepAlive":{"type":"boolean"},"replaces":{"type":"string","pattern":"^(?:channel:[a-z0-9][a-z0-9_-]{0,63}|entities|library)$"},"reference":{"type":["object","boolean"]}}}`
	panelSchema := `{"type":"object","required":["id","slot","entry","title"],"additionalProperties":false,"properties":{"id":{"type":"string","pattern":"^[a-z0-9][a-z0-9_-]{0,63}$"},"slot":{"enum":["channel.aside","entity.detail","table.view","dashboard.widget","record.detail"]},"entry":{"type":"string"},"assets":{"type":"array","items":{"type":"string"}},"title":{"type":"string","minLength":1},"titles":` + titlesSchema + `,"icon":` + iconSchema + `,"channelTypes":{"type":"array","items":{"type":"string","minLength":1}},"keepAlive":{"type":"boolean"}}}`
	actionSchema := `{"type":"object","required":["id","placement","title"],"additionalProperties":false,"oneOf":[{"properties":{"placement":{"enum":["channel.header","session.menu","message.menu"]}},"required":["open"],"not":{"required":["run"]}},{"properties":{"placement":{"enum":["table.toolbar","row.menu","record.header"]}},"oneOf":[{"required":["open"],"not":{"required":["run"]}},{"required":["run"],"not":{"required":["open"]}}]}],"properties":{"id":{"type":"string","pattern":"^[a-z0-9][a-z0-9_-]{0,63}$"},"placement":{"enum":["channel.header","session.menu","message.menu","table.toolbar","row.menu","record.header"]},"title":{"type":"string","minLength":1},"titles":` + titlesSchema + `,"icon":` + iconSchema + `,"channelTypes":{"type":"array","items":{"type":"string","minLength":1}},"open":{"type":"string","minLength":1},"run":{"type":"string","minLength":1}}}`
	serverHandlerSchema := `{"type":"object","additionalProperties":false,"properties":{"description":{"type":"string"},"readOnly":{"type":"boolean"},"viewerCallable":{"type":"boolean"},"inputSchema":{"type":["object","boolean"]},"outputSchema":{"type":["object","boolean"]},"redactInput":{"type":"boolean"}}}`
	serverSchema := `{"oneOf":[{"type":"string","minLength":1},{"type":"object","required":["entry"],"additionalProperties":false,"properties":{"entry":{"type":"string","minLength":1},"handlers":{"type":"object","additionalProperties":` + serverHandlerSchema + `}}}]}`
	uiSchema := `{"type":"object","additionalProperties":false,"properties":{"pages":{"type":"array","items":` + pageSchema + `},"panels":{"type":"array","items":` + panelSchema + `},"actions":{"type":"array","items":` + actionSchema + `},"server":` + serverSchema + `}}`
	skillSchema := `{"type":"object","required":["id","name","file"],"additionalProperties":false,"properties":{"id":{"type":"string","minLength":1},"name":{"type":"string","minLength":1},"description":{"type":"string"},"file":{"type":"string","minLength":1}}}`
	botSchema := `{"type":"object","required":["key","name"],"additionalProperties":false,"properties":{"key":{"type":"string","pattern":"^[a-z0-9][a-z0-9_-]{0,63}$"},"name":{"type":"string","minLength":1},"description":{"type":"string"},"avatar":{"type":"string"},"soul":{"type":"string","minLength":1}}}`
	channelRefSchema := `{"oneOf":[{"type":"string","minLength":1},{"type":"object","required":["$config"],"additionalProperties":false,"properties":{"$config":{"type":"string","minLength":1}}}]}`
	sessionRuleSchema := `{"type":"object","required":["channelID"],"additionalProperties":false,"properties":{"channelID":` + channelRefSchema + `,"sessionIDs":{"type":"array","items":{"type":"string","minLength":1}},"labels":{"type":"array","items":{"type":"string","minLength":1}},"self":{"enum":["","exclude","include","only"]}}}`
	messageFilterSchema := `{"type":"object","additionalProperties":false,"properties":{"mentionSelf":{"type":"boolean"},"directOnly":{"type":"boolean"},"contains":{"type":"array","maxItems":20,"items":{"type":"string","minLength":1,"maxLength":128}},"prefixes":{"type":"array","maxItems":10,"items":{"type":"string","minLength":1,"maxLength":64}},"ignorePrefixes":{"type":"array","maxItems":10,"items":{"type":"string","minLength":1,"maxLength":64}}}}`
	ruleActionSchema := `{"type":"object","required":["kind"],"additionalProperties":false,"properties":{"kind":{"enum":["tool","script","agent"]},"tool":{"type":"string","minLength":1},"input":{"type":"object"},"script":{"type":"string","minLength":1},"prompt":{"type":"string"},"reasoning":{"type":"string"},"maxSteps":{"type":"integer","minimum":0,"maximum":64}}}`
	ruleSchema := `{"type":"object","required":["key","name","trigger","action"],"additionalProperties":false,"properties":{"key":{"type":"string","pattern":"^[a-z0-9][a-z0-9_-]{0,63}$"},"name":{"type":"string","minLength":1},"bot":{"type":"string","pattern":"^[a-z0-9][a-z0-9_-]{0,63}$"},"trigger":{"enum":["manual","cron","interval","message","event"]},"cron":{"type":"string"},"intervalSeconds":{"type":"integer","minimum":1},"events":{"type":"array","minItems":1,"uniqueItems":true,"items":{"type":"string","minLength":1}},"sessionRules":{"type":"array","items":` + sessionRuleSchema + `},"messageFilters":{"type":"array","maxItems":20,"items":` + messageFilterSchema + `},"debounceSeconds":{"type":"integer","minimum":0},"recentMessages":{"type":"integer","minimum":0,"maximum":10000},"permissionMode":{"enum":["read_only","standard","full_access"]},"coalesce":{"enum":["latest","none"]},"action":` + ruleActionSchema + `}}`
	automationSchema := `{"type":"object","additionalProperties":false,"properties":{"bots":{"type":"array","items":` + botSchema + `},"rules":{"type":"array","items":` + ruleSchema + `}}}`
	return `{"type":"object","required":["name","description"],"additionalProperties":false,"properties":{"name":{"type":"string"},"version":{"type":"string"},"title":{"type":"string"},"titles":` + localizedTextSchema + `,"description":{"type":"string","minLength":1},"descriptions":` + localizedTextSchema + `,"icon":` + iconSchema + `,"author":{"type":"string"},"homepage":{"type":"string"},"repository":{"type":"string"},"license":{"type":"string"},"keywords":{"type":"array","maxItems":10,"items":{"type":"string","minLength":1}},"engines":` + engines + `,"visibility":{"enum":["admin","all"]},"docs":{"type":"array","items":{"type":"string"}},"permissions":{"type":"array","uniqueItems":true,"items":{"enum":` + permEnum + `}},"config":{"type":"object"},"configSchema":{"type":"object"},"tools":{"type":"object","additionalProperties":` + toolSchema + `},"skills":{"type":"array","items":` + skillSchema + `},"hooks":` + hooks + `,"automation":` + automationSchema + `,"templates":{"type":"array","items":{"type":"string"}},"ui":` + uiSchema + `}}`
}

func parseSemverTriple(parts []string) ([3]int, bool) {
	var triple [3]int
	for i := range 3 {
		v, err := strconv.Atoi(parts[i])
		if err != nil {
			return [3]int{}, false
		}
		triple[i] = v
	}
	return triple, true
}

func isDevRunningVersion(prerelease, build string) bool {
	if build == "dirty" || strings.HasSuffix(build, ".dirty") || strings.HasSuffix(build, "-dirty") {
		return true
	}
	if prerelease == "dirty" || strings.HasSuffix(prerelease, "-dirty") || strings.HasSuffix(prerelease, ".dirty") {
		return true
	}
	return pseudoPrereleasePattern.MatchString(prerelease)
}

func validateEngines(engines *model.PluginEngines, running string) error {
	if engines == nil || engines.Morning == "" {
		return nil
	}
	reqMatch := engineMorningPattern.FindStringSubmatch(engines.Morning)
	if reqMatch == nil {
		return errors.ErrInvalidArgument.New("engines.morning must match >=MAJOR.MINOR.PATCH")
	}
	reqVer, ok := parseSemverTriple(reqMatch[1:4])
	if !ok {
		return errors.ErrInvalidArgument.New("engines.morning must match >=MAJOR.MINOR.PATCH")
	}
	curMatch := releaseSemverPattern.FindStringSubmatch(strings.TrimSpace(running))
	if curMatch == nil {
		return nil
	}
	if isDevRunningVersion(curMatch[4], curMatch[5]) {
		return nil
	}
	curVer, ok := parseSemverTriple(curMatch[1:4])
	if !ok || (curVer[0] == 0 && curVer[1] == 0 && curVer[2] == 0) {
		return nil
	}
	for i := range 3 {
		if curVer[i] > reqVer[i] {
			return nil
		}
		if curVer[i] < reqVer[i] {
			return errors.ErrInvalidArgument.Newf("Plugin requires morning %s, but running version is %s", engines.Morning, running)
		}
	}
	return nil
}

var compiledManifest = sync.OnceValues(func() (*jsonschema.Schema, error) { return agenttool.CompileSchema([]byte(manifestSchema())) })

const removedBaseStylesMessage = "Manifest field baseStyles has been removed; remove baseStyles from ui.pages/ui.panels and reinstall (morning-kit .mk-* classes are now built in)"

func checkRemovedManifestFields(data []byte) error {
	var raw struct {
		UI *struct {
			Pages  []map[string]jsontext.Value `json:"pages"`
			Panels []map[string]jsontext.Value `json:"panels"`
		} `json:"ui"`
	}
	if err := json.Unmarshal(data, &raw); err != nil || raw.UI == nil {
		return nil
	}
	for _, page := range raw.UI.Pages {
		if _, ok := page["baseStyles"]; ok {
			return errors.ErrInvalidArgument.New(removedBaseStylesMessage)
		}
	}
	for _, panel := range raw.UI.Panels {
		if _, ok := panel["baseStyles"]; ok {
			return errors.ErrInvalidArgument.New(removedBaseStylesMessage)
		}
	}
	return nil
}

func validateManifestShape(data []byte) error {
	if err := checkRemovedManifestFields(data); err != nil {
		return err
	}
	schema, err := compiledManifest()
	if err != nil {
		return err
	}
	return agenttool.ValidateJSON(schema, data)
}

func validateContributions(manifest model.PluginManifest) error {
	for name, tool := range manifest.Tools {
		if !id.ValidPackageKey(name) {
			return errors.ErrInvalidArgument.New("Invalid tool name: " + name)
		}
		if err := validateToolDeclaration(tool); err != nil {
			return errors.ErrInvalidArgument.Wrap(err, "tools/"+name+": "+errors.Describe(err).Detail)
		}
	}
	if err := validateSkills(manifest.Skills); err != nil {
		return err
	}
	if err := validateUI(manifest); err != nil {
		return err
	}
	return validateAutomationBundle(manifest)
}

func validateToolDeclaration(t model.PluginTool) error {
	if _, err := declarationInput(t); err != nil {
		return err
	}
	var out *jsonschema.Schema
	if len(bytes.TrimSpace(t.OutputSchema)) > 0 {
		var err error
		out, err = agenttool.CompileSchema(t.OutputSchema)
		if err != nil {
			return errors.ErrInvalidArgument.Wrap(err, "Invalid tool output schema")
		}
	}
	if t.ChatEntry != "" && (!t.IsAgentVisible() || strings.TrimSpace(t.ChatEntry) == "" || strings.ContainsAny(t.ChatEntry, "\r\n")) {
		return errors.ErrInvalidArgument.New("chatEntry requires an agent-visible one-line description")
	}
	if t.PartialStatus {
		if out == nil {
			return errors.ErrInvalidArgument.New("partialStatus requires an outputSchema accepting status:partial")
		}
		members, err := hostMember(out, "outputSchema", "status")
		if err != nil {
			return err
		}
		if len(members) == 0 || !objectOutput(out, map[*jsonschema.Schema]bool{}) || !members.accepts("partial") {
			return errors.ErrInvalidArgument.New("outputSchema/properties/status: partialStatus requires an object output accepting status:partial")
		}
	}
	return nil
}

func checkEnginesBeforeShape(data []byte) error {
	var raw struct {
		Engines *model.PluginEngines `json:"engines"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil
	}
	return validateEngines(raw.Engines, runningMorningVersion())
}

func byteOffsetLineCol(data []byte, offset int64) (int, int) {
	if offset < 0 {
		offset = 0
	}
	if offset > int64(len(data)) {
		offset = int64(len(data))
	}
	line, col := 1, 1
	for _, b := range data[:offset] {
		if b == '\n' {
			line++
			col = 1
		} else {
			col++
		}
	}
	return line, col
}

func decodeManifest(data []byte, manifest *model.PluginManifest) error {
	if err := checkEnginesBeforeShape(data); err != nil {
		return err
	}
	if err := checkRemovedManifestFields(data); err != nil {
		return err
	}
	err := json.Unmarshal(data, manifest, json.RejectUnknownMembers(true))
	if syn, ok := stderrors.AsType[*jsontext.SyntacticError](err); ok {
		line, col := byteOffsetLineCol(data, syn.ByteOffset)
		return errors.ErrInvalidArgument.Wrap(err, fmt.Sprintf("Invalid plugin.json (plugin.json:%d:%d)", line, col))
	}
	if invalid, ok := stderrors.AsType[*json.SemanticError](err); ok {
		return errors.ErrInvalidArgument.Wrap(err, "Invalid plugin.json member: "+string(invalid.JSONPointer))
	}
	if err != nil {
		return errors.ErrInvalidArgument.Wrap(err, "Invalid plugin.json")
	}
	if err := validateManifestShape(data); err != nil {
		return err
	}
	return validateTopLevelMetadata(*manifest)
}

// readManifest checks live dev/local authority without revalidating an accepted snapshot's files.
func readManifest(directory string) (model.PluginManifest, error) {
	var manifest model.PluginManifest
	root, err := os.OpenRoot(directory)
	if err != nil {
		return manifest, err
	}
	defer root.Close()
	info, err := root.Lstat("plugin.json")
	if err != nil {
		return manifest, err
	}
	if !info.Mode().IsRegular() {
		return manifest, errors.ErrInvalidArgument.New("plugin.json must be a regular file")
	}
	file, err := root.Open("plugin.json")
	if err != nil {
		return manifest, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, model.MaxPluginBundleBytes+1))
	if err != nil {
		return manifest, err
	}
	if len(data) > model.MaxPluginBundleBytes {
		return manifest, errors.ErrResourceExhausted.New("plugin.json exceeds 32 MiB")
	}
	if err := decodeManifest(data, &manifest); err != nil {
		return manifest, err
	}
	if err := validateContributions(manifest); err != nil {
		return manifest, err
	}
	if err := validateHookDeclarations(manifest.Hooks); err != nil {
		return manifest, err
	}
	return manifest, validateConfig(manifest)
}

// ReadDirectory snapshots a trusted local or dev directory without following symlinks,
// skipping paths matched by IsIgnoredPackagePath.
func ReadDirectory(directory string) (model.PluginBundle, error) {
	b, _, err := ReadDirectoryWithStats(directory)
	return b, err
}

// ReadDirectoryWithStats snapshots a package directory and returns the count of ignored entries skipped.
func ReadDirectoryWithStats(directory string) (model.PluginBundle, int, error) {
	root, err := os.OpenRoot(directory)
	if err != nil {
		return model.PluginBundle{}, 0, err
	}
	defer root.Close()
	return readFSWithStats(root.FS())
}

func readFS(files fs.FS) (model.PluginBundle, error) {
	b, _, err := readFSWithStats(files)
	return b, err
}

func readFSWithStats(files fs.FS) (model.PluginBundle, int, error) {
	b := model.PluginBundle{Files: map[string][]byte{}}
	size := 0
	ignored := 0
	err := fs.WalkDir(files, ".", func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if p == "." {
			return nil
		}
		if scan.IsIgnoredPackagePath(p) {
			ignored++
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if d.Type()&fs.ModeSymlink != 0 {
			return errors.ErrInvalidArgument.New("Package symlinks are not supported")
		}
		if d.IsDir() {
			return nil
		}
		if !d.Type().IsRegular() {
			return errors.ErrInvalidArgument.New("Package files must be regular files")
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if info.Size() > model.MaxPluginBundleBytes {
			return errors.ErrResourceExhausted
		}
		data, err := fs.ReadFile(files, p)
		if err != nil {
			return err
		}
		size += len(data)
		if size > model.MaxPluginBundleBytes {
			return errors.ErrResourceExhausted
		}
		if p == "plugin.json" {
			if err := decodeManifest(data, &b.Manifest); err != nil {
				return err
			}
			b.ManifestRaw = slices.Clone(data)
		} else {
			b.Files[p] = data
		}
		return nil
	})
	if err != nil {
		return b, ignored, fmt.Errorf("%w: %w", errReadPackage, err)
	}
	return b, ignored, Validate(b)
}
