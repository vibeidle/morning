package main

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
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
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/vibeidle/morning/internal/base/pluginview"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/plugin"
	collectorconfig "github.com/vibeidle/morning/internal/morningcli/config"
	"github.com/vibeidle/morning/internal/morningcli/platform"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/id"
	"github.com/vibeidle/morning/pkg/version"
)

const (
	defaultPluginTemplate = "page"
	defaultWatchInterval  = 500 * time.Millisecond
	defaultWatchDebounce  = 150 * time.Millisecond
)

type pluginCreateOptions struct {
	Name     string
	Template string
	Dir      string
	Force    bool
}

type pluginCreateResult struct {
	Name      string   `json:"name"`
	Template  string   `json:"template"`
	Directory string   `json:"directory"`
	Files     []string `json:"files"`
}

func isInvalidNPMScheme(source string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(source)), "npm://")
}

func isRemotePluginSource(source string) bool {
	if strings.HasPrefix(source, "github:") ||
		strings.HasPrefix(source, "npm:") ||
		strings.HasPrefix(source, "https://") ||
		strings.HasPrefix(source, "http://") {
		return true
	}
	if !plugin.IsBareGitHubSource(source) {
		return false
	}
	if _, err := os.Stat(source); err == nil {
		return false
	}
	return true
}

func pluginTitle(name string) string {
	parts := strings.FieldsFunc(name, func(r rune) bool { return r == '-' || r == '_' })
	for i, part := range parts {
		if part == "" {
			continue
		}
		parts[i] = strings.ToUpper(part[:1]) + part[1:]
	}
	if len(parts) == 0 {
		return name
	}
	return strings.Join(parts, " ")
}

func createPlugin(opts pluginCreateOptions) (pluginCreateResult, error) {
	if !id.ValidPackageName(opts.Name) {
		return pluginCreateResult{}, errors.ErrInvalidArgument.New("Invalid plugin name: " + opts.Name + " (use 1-64 lowercase letters, digits, hyphens, or underscores starting with a letter)")
	}
	if model.ReservedPackageNamespace(opts.Name) {
		return pluginCreateResult{}, errors.ErrInvalidArgument.New("Reserved plugin package namespace: " + opts.Name)
	}
	template := cmp.Or(opts.Template, defaultPluginTemplate)
	switch template {
	case "page", "channel-aside", "hook", "full":
	default:
		return pluginCreateResult{}, errors.ErrInvalidArgument.New("Unsupported plugin template: " + template + " (expected page, channel-aside, hook, or full)")
	}
	targetDir := cmp.Or(opts.Dir, opts.Name)
	files, err := scaffoldPluginFiles(opts.Name, template)
	if err != nil {
		return pluginCreateResult{}, err
	}
	paths := make([]string, 0, len(files))
	for rel := range files {
		paths = append(paths, rel)
	}
	slices.Sort(paths)

	root, absDir, err := prepareCreateRoot(targetDir, opts.Force)
	if err != nil {
		return pluginCreateResult{}, err
	}
	defer root.Close()

	if err := validateScaffoldTargetsInRoot(root, paths); err != nil {
		return pluginCreateResult{}, err
	}
	for _, rel := range paths {
		if err := writeFileAtomicInRoot(root, rel, files[rel], 0o644); err != nil {
			return pluginCreateResult{}, err
		}
	}
	return pluginCreateResult{
		Name:      opts.Name,
		Template:  template,
		Directory: absDir,
		Files:     paths,
	}, nil
}

func isDarwinPrivateFirmlink(cleanPath, evalPath string) bool {
	return runtime.GOOS == "darwin" && evalPath == filepath.Join("/private", cleanPath)
}

func prepareCreateRoot(targetDir string, force bool) (*os.Root, string, error) {
	absDir, err := filepath.Abs(targetDir)
	if err != nil {
		return nil, "", err
	}
	absDir = filepath.Clean(absDir)

	existing := absDir
	var missing []string
	for {
		_, err := os.Lstat(existing)
		if err == nil {
			break
		}
		if !os.IsNotExist(err) {
			return nil, "", err
		}
		parent := filepath.Dir(existing)
		if parent == existing {
			return nil, "", err
		}
		missing = append(missing, filepath.Base(existing))
		existing = parent
	}
	slices.Reverse(missing)

	info, err := os.Lstat(existing)
	if err != nil {
		return nil, "", err
	}
	if len(missing) == 0 {
		if info.Mode()&os.ModeSymlink != 0 {
			return nil, "", errors.ErrInvalidArgument.New("Target directory must not be a symlink: " + targetDir)
		}
		if !info.IsDir() {
			return nil, "", errors.ErrInvalidArgument.New("Target path already exists and is not a directory: " + targetDir)
		}
	}

	realExisting, err := filepath.EvalSymlinks(existing)
	if err != nil {
		return nil, "", errors.ErrInvalidArgument.Wrap(err, "Target path or ancestor contains an invalid symlink: "+targetDir)
	}
	if realExisting != existing && !isDarwinPrivateFirmlink(existing, realExisting) {
		return nil, "", errors.ErrInvalidArgument.New("Target path or ancestor must not contain symlinks: " + targetDir)
	}
	realInfo, err := os.Lstat(realExisting)
	if err != nil {
		return nil, "", err
	}
	if realInfo.Mode()&os.ModeSymlink != 0 || !realInfo.IsDir() {
		return nil, "", errors.ErrInvalidArgument.New("Target path already exists and is not a directory: " + targetDir)
	}

	curRoot, err := os.OpenRoot(realExisting)
	if err != nil {
		return nil, "", err
	}
	if len(missing) == 0 {
		entries, err := fs.ReadDir(curRoot.FS(), ".")
		if err != nil {
			_ = curRoot.Close()
			return nil, "", err
		}
		if len(entries) > 0 && !force {
			_ = curRoot.Close()
			return nil, "", errors.ErrInvalidArgument.New("Target directory is not empty: " + targetDir + " (pass --force to overwrite)")
		}
		return curRoot, absDir, nil
	}

	for _, seg := range missing {
		segInfo, err := curRoot.Lstat(seg)
		if err == nil {
			if segInfo.Mode()&os.ModeSymlink != 0 {
				_ = curRoot.Close()
				return nil, "", errors.ErrInvalidArgument.New("Target path must not contain symlinks: " + targetDir)
			}
			if !segInfo.IsDir() {
				_ = curRoot.Close()
				return nil, "", errors.ErrInvalidArgument.New("Target path already exists and is not a directory: " + targetDir)
			}
		} else if os.IsNotExist(err) {
			if err := curRoot.Mkdir(seg, 0o755); err != nil {
				_ = curRoot.Close()
				return nil, "", err
			}
		} else {
			_ = curRoot.Close()
			return nil, "", err
		}
		nextRoot, err := curRoot.OpenRoot(seg)
		_ = curRoot.Close()
		if err != nil {
			return nil, "", err
		}
		curRoot = nextRoot
	}

	finalInfo, err := os.Lstat(absDir)
	if err != nil {
		_ = curRoot.Close()
		return nil, "", err
	}
	if finalInfo.Mode()&os.ModeSymlink != 0 || !finalInfo.IsDir() {
		_ = curRoot.Close()
		return nil, "", errors.ErrInvalidArgument.New("Target directory must be a regular directory: " + targetDir)
	}
	return curRoot, absDir, nil
}

func validateScaffoldTargetsInRoot(root *os.Root, paths []string) error {
	for _, rel := range paths {
		dir := path.Dir(rel)
		if dir != "." && dir != "" {
			prefix := ""
			dirMissing := false
			for seg := range strings.SplitSeq(dir, "/") {
				if prefix == "" {
					prefix = seg
				} else {
					prefix = prefix + "/" + seg
				}
				info, err := root.Lstat(filepath.FromSlash(prefix))
				if os.IsNotExist(err) {
					dirMissing = true
					break
				}
				if err != nil {
					return err
				}
				if info.Mode()&os.ModeSymlink != 0 {
					return errors.ErrInvalidArgument.New("Target directory contains a symlink: " + prefix)
				}
				if !info.IsDir() {
					return errors.ErrInvalidArgument.New("Target path is not a directory: " + prefix)
				}
			}
			if dirMissing {
				continue
			}
		}
		info, err := root.Lstat(filepath.FromSlash(rel))
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return errors.ErrInvalidArgument.New("Target file must not be a symlink: " + rel)
		}
		if !info.Mode().IsRegular() {
			return errors.ErrInvalidArgument.New("Target path is not a regular file: " + rel)
		}
	}
	return nil
}

func ensureRootDir(root *os.Root, dir string) error {
	if dir == "." || dir == "" {
		return nil
	}
	prefix := ""
	for seg := range strings.SplitSeq(dir, "/") {
		if prefix == "" {
			prefix = seg
		} else {
			prefix = prefix + "/" + seg
		}
		native := filepath.FromSlash(prefix)
		info, err := root.Lstat(native)
		if err == nil {
			if info.Mode()&os.ModeSymlink != 0 {
				return errors.ErrInvalidArgument.New("Target directory contains a symlink: " + prefix)
			}
			if !info.IsDir() {
				return errors.ErrInvalidArgument.New("Target path is not a directory: " + prefix)
			}
			continue
		}
		if !os.IsNotExist(err) {
			return err
		}
		if err := root.Mkdir(native, 0o755); err != nil {
			return err
		}
	}
	return nil
}

func writeFileAtomicInRoot(root *os.Root, rel string, data []byte, perm os.FileMode) error {
	dir := path.Dir(rel)
	if err := ensureRootDir(root, dir); err != nil {
		return err
	}
	nativeRel := filepath.FromSlash(rel)
	if info, err := root.Lstat(nativeRel); err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return errors.ErrInvalidArgument.New("Target file must not be a symlink: " + rel)
		}
		if !info.Mode().IsRegular() {
			return errors.ErrInvalidArgument.New("Target path is not a regular file: " + rel)
		}
	} else if !os.IsNotExist(err) {
		return err
	}

	var nonce [8]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return err
	}
	tmpRel := path.Join(dir, ".morning-tmp-"+hex.EncodeToString(nonce[:]))
	nativeTmp := filepath.FromSlash(tmpRel)
	tmp, err := root.OpenFile(nativeTmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
	if err != nil {
		return err
	}
	cleanup := true
	defer func() {
		if cleanup {
			_ = root.Remove(nativeTmp)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := root.Rename(nativeTmp, nativeRel); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func scaffoldPluginFiles(name, template string) (map[string][]byte, error) {
	title := pluginTitle(name)
	manifest := model.PluginManifest{
		Name:        name,
		Version:     "0.1.0",
		Description: title + " plugin for morning",
		Engines:     &model.PluginEngines{Morning: ">=0.0.1"},
		Docs:        []string{"README.md"},
	}

	notifyServer := &model.PluginUIServer{
		Entry: "server/index.ts",
		Handlers: map[string]model.PluginUIServerHandler{
			"notify": {
				Description:  "Publish an updated event to active plugin views",
				InputSchema:  jsontext.Value(`{"type":"object","properties":{"message":{"type":"string"}},"additionalProperties":false}`),
				OutputSchema: jsontext.Value(`{"type":"object","required":["ok","message"],"properties":{"ok":{"type":"boolean"},"message":{"type":"string"}},"additionalProperties":false}`),
				ReadOnly:     true,
			},
		},
	}
	beforeSendHook := model.PluginHook{
		Script:  "hooks/before-send.js",
		Order:   100,
		OnError: "allow",
	}

	files := map[string][]byte{
		"morning.d.ts": []byte(generatePluginTypes()),
		"README.md":    []byte(scaffoldReadme(name, title, template)),
	}

	switch template {
	case "page":
		manifest.UI = &model.PluginUI{
			Pages: []model.PluginUIPage{{
				ID:        "main",
				Entry:     "view/index.html",
				Title:     title,
				Icon:      &model.PluginIcon{Name: "puzzle"},
				KeepAlive: true,
			}},
			Server: notifyServer,
		}
		files["server/index.ts"] = []byte(scaffoldNotifyServer())
		files["view/index.html"] = []byte(scaffoldPageHTML(title))
		files["view/app.ts"] = []byte(scaffoldPageTS(title))
		files["view/style.css"] = []byte(scaffoldStyleCSS())
	case "channel-aside":
		manifest.UI = &model.PluginUI{
			Panels: []model.PluginUIPanel{{
				ID:        "assistant",
				Slot:      "channel.aside",
				Entry:     "view/panel.html",
				Title:     title + " Assistant",
				Icon:      &model.PluginIcon{Name: "sparkles"},
				KeepAlive: true,
			}},
			Actions: []model.PluginUIAction{{
				ID:        "open-assistant",
				Placement: "channel.header",
				Title:     title,
				Icon:      &model.PluginIcon{Name: "sparkles"},
				Open:      "assistant",
			}},
		}
		files["view/panel.html"] = []byte(scaffoldPanelHTML(title))
		files["view/panel.ts"] = []byte(scaffoldPanelTS(title))
		files["view/style.css"] = []byte(scaffoldStyleCSS())
	case "hook":
		manifest.Hooks = map[string]model.PluginHook{
			model.HookBeforeSend: beforeSendHook,
		}
		files["hooks/before-send.js"] = []byte(scaffoldBeforeSendHook())
	case "full":
		manifest.Hooks = map[string]model.PluginHook{
			model.HookBeforeSend: beforeSendHook,
		}
		manifest.UI = &model.PluginUI{
			Pages: []model.PluginUIPage{{
				ID:        "main",
				Entry:     "view/index.html",
				Title:     title,
				Icon:      &model.PluginIcon{Name: "layout-dashboard"},
				KeepAlive: true,
			}},
			Panels: []model.PluginUIPanel{{
				ID:        "assistant",
				Slot:      "channel.aside",
				Entry:     "view/panel.html",
				Title:     title + " Assistant",
				Icon:      &model.PluginIcon{Name: "sparkles"},
				KeepAlive: true,
			}},
			Actions: []model.PluginUIAction{
				{
					ID:        "open-assistant",
					Placement: "channel.header",
					Title:     title,
					Icon:      &model.PluginIcon{Name: "sparkles"},
					Open:      "assistant",
				},
				{
					ID:        "inspect-session",
					Placement: "session.menu",
					Title:     "Inspect in " + title,
					Icon:      &model.PluginIcon{Name: "message-square"},
					Open:      "assistant",
				},
			},
			Server: notifyServer,
		}
		files["server/index.ts"] = []byte(scaffoldNotifyServer())
		files["hooks/before-send.js"] = []byte(scaffoldBeforeSendHook())
		files["view/index.html"] = []byte(scaffoldPageHTML(title))
		files["view/app.ts"] = []byte(scaffoldPageTS(title))
		files["view/panel.html"] = []byte(scaffoldPanelHTML(title))
		files["view/panel.ts"] = []byte(scaffoldPanelTS(title))
		files["view/style.css"] = []byte(scaffoldStyleCSS())
	}

	rawManifest, err := json.Marshal(manifest, jsontext.WithIndent("  "))
	if err != nil {
		return nil, err
	}
	files["plugin.json"] = append(rawManifest, '\n')
	return files, nil
}

func scaffoldReadme(name, title, template string) string {
	return fmt.Sprintf(`# %s

Scaffolded morning plugin (%s template).

## Development

Validate offline (manifest, scripts, and Web bundles):

`+"```sh"+`
morning plugin validate --offline .
`+"```"+`

Mount in live dev mode with automatic validation and view reload:

`+"```sh"+`
morning plugin dev . --watch
`+"```"+`

Install locally into a running morning instance:

`+"```sh"+`
morning plugin install .
`+"```"+`

Regenerate TypeScript declarations:

`+"```sh"+`
morning plugin types ./morning.d.ts
`+"```"+`
`, title+" (`"+name+"`)", template)
}

func scaffoldNotifyServer() string {
	return `interface NotifyInput {
  message?: string;
}

interface NotifyOutput {
  ok: boolean;
  message: string;
}

export function notify(input: NotifyInput): NotifyOutput {
  const message = input.message?.trim() || "Hello from morning plugin backend";
  morning.views.post("updated", {
    message,
    at: new Date().toISOString(),
  });
  return { ok: true, message };
}
`
}

func scaffoldBeforeSendHook() string {
	return `/**
 * message.before_send hook example.
 * Return null to allow unchanged, { deny: "reason" } to block, or { replaceContents: [...] } to rewrite.
 *
 * @param {MorningMessageBeforeSendHookInput} input
 * @returns {MorningMessageBeforeSendHookResult}
 */
export default function beforeSend(input) {
  if (!input || !Array.isArray(input.contents)) {
    return null;
  }
  let changed = false;
  const replaceContents = input.contents.map((part) => {
    if (part && part.type === "text" && typeof part.content === "string") {
      const trimmed = part.content.trimEnd();
      if (trimmed !== part.content) {
        changed = true;
        return { ...part, content: trimmed };
      }
    }
    return part;
  });
  if (!changed) {
    return null;
  }
  return { replaceContents };
}
`
}

func scaffoldPageHTML(title string) string {
	return fmt.Sprintf(`<!doctype html>
<html lang="en">
  <head>
    <meta charset="utf-8" />
    <meta name="viewport" content="width=device-width, initial-scale=1" />
    <title>%s</title>
    <link rel="stylesheet" href="./style.css" />
  </head>
  <body>
    <main class="mk-page">
      <section class="mk-card mk-stack">
        <h1 class="title">%s</h1>
        <p class="muted" id="status">Connecting to morning host...</p>
        <div class="mk-row">
          <button id="notify-btn" class="mk-btn" data-variant="primary" type="button">Send Backend Event</button>
        </div>
        <pre id="event-log" class="mk-code">Waiting for events...</pre>
      </section>
    </main>
    <script type="module" src="./app.ts"></script>
  </body>
</html>
`, title, title)
}

func scaffoldPageTS(title string) string {
	return fmt.Sprintf(`export {};

const bridge = window.morning;
const statusEl = document.getElementById("status");
const logEl = document.getElementById("event-log");
const buttonEl = document.getElementById("notify-btn");

void bridge.ui.setHeader({ title: %q });

bridge.onContext((ctx) => {
  if (statusEl) {
    statusEl.textContent = "Slot: " + ctx.slot + " · Revision: " + String(ctx.contextRevision ?? 0);
  }
});

bridge.onEvent((event) => {
  if (logEl) {
    logEl.textContent = JSON.stringify(event, null, 2);
  }
});

buttonEl?.addEventListener("click", async () => {
  try {
    const result = await bridge.call<{ ok: boolean; message: string }>("notify", {
      message: "Updated from page view",
    });
    await bridge.ui.toast({ kind: "success", message: result.message });
  } catch (err) {
    const message = err instanceof Error ? err.message : String(err);
    await bridge.ui.toast({ kind: "error", message });
  }
});
`, title)
}

func scaffoldPanelHTML(title string) string {
	return fmt.Sprintf(`<!doctype html>
<html lang="en">
  <head>
    <meta charset="utf-8" />
    <meta name="viewport" content="width=device-width, initial-scale=1" />
    <title>%s Assistant</title>
    <link rel="stylesheet" href="./style.css" />
  </head>
  <body>
    <main class="mk-page">
      <section class="mk-card mk-stack">
        <h1 class="title">%s Assistant</h1>
        <p class="muted" id="context-summary">Waiting for channel context...</p>
        <textarea id="draft-input" class="mk-textarea" rows="3" placeholder="Draft reply text..."></textarea>
        <div class="mk-row">
          <button id="insert-btn" class="mk-btn" data-variant="primary" type="button">Insert into Composer</button>
        </div>
      </section>
    </main>
    <script type="module" src="./panel.ts"></script>
  </body>
</html>
`, title, title)
}

func scaffoldPanelTS(title string) string {
	return fmt.Sprintf(`export {};

const bridge = window.morning;
const summaryEl = document.getElementById("context-summary");
const inputEl = document.getElementById("draft-input") as HTMLTextAreaElement | null;
const insertBtn = document.getElementById("insert-btn");

function renderContext(ctx: MorningViewContext): void {
  if (!summaryEl) return;
  const channel = ctx.channelID || "none";
  const session = ctx.sessionID || "none";
  summaryEl.textContent =
    "Channel: " + channel + " · Session: " + session + " · Revision: " + String(ctx.contextRevision ?? 0);
}

renderContext(bridge.context);
bridge.onContext(renderContext);

bridge.ui.onAction((event) => {
  if (event.kind === "action" && inputEl && !inputEl.value.trim()) {
    inputEl.value = "Draft prepared by %s for session " + (event.sessionID ?? bridge.context.sessionID ?? "");
  }
});

insertBtn?.addEventListener("click", async () => {
  const ctx = bridge.context;
  const text = inputEl?.value.trim() || "Suggested reply from %s";
  if (!ctx.channelID || !ctx.sessionID) {
    await bridge.ui.toast({ kind: "info", message: "Select a session before inserting a draft." });
    return;
  }
  if (!bridge.has("ui.insertDraft")) {
    await bridge.ui.toast({ kind: "error", message: "Draft insertion is unavailable in this view." });
    return;
  }
  try {
    await bridge.ui.insertDraft(text, {
      channelID: ctx.channelID,
      sessionID: ctx.sessionID,
      contextRevision: ctx.contextRevision,
    });
    await bridge.ui.toast({ kind: "success", message: "Inserted draft into composer." });
  } catch (err) {
    const message = err instanceof Error ? err.message : String(err);
    await bridge.ui.toast({ kind: "error", message });
  }
});
`, title, title)
}

func scaffoldStyleCSS() string {
	return `/* morning injects @layer morning-kit (.mk-*) and --morning-* theme tokens automatically.
   Unlayered rules below override kit defaults cleanly without !important. */

.title {
  margin: 0;
  font-size: 16px;
  font-weight: 600;
}

.muted {
  margin: 0;
  color: var(--morning-muted-foreground, light-dark(#63636b, #9c9ca6));
  font-size: 13px;
}
`
}

const (
	defaultPluginTypesOut      = "morning.d.ts"
	defaultPluginClientOut     = "morning-client.ts"
	defaultPluginJSXReactOut   = "morning-jsx-react.d.ts"
	defaultPluginJSXPreactOut  = "morning-jsx-preact.d.ts"
	defaultPluginHarnessOut    = "morning-dev-harness.js"
	defaultPluginHarnessDTSOut = "morning-dev-harness.d.ts"

	typesHeaderPrefix      = "// Code generated by morning plugin types (morning "
	clientHeaderPrefix     = "// Code generated by morning plugin types --client (morning "
	jsxReactHeaderPrefix   = "// Code generated by morning plugin types --jsx react (morning "
	jsxPreactHeaderPrefix  = "// Code generated by morning plugin types --jsx preact (morning "
	harnessHeaderPrefix    = "// Code generated by morning plugin types --harness (morning "
	harnessDTSHeaderPrefix = "// Code generated by morning plugin types --harness-types (morning "
	generatedHeaderEnd     = "). DO NOT EDIT."
)

type pluginArtifactMode uint8

const (
	pluginArtifactTypes pluginArtifactMode = iota
	pluginArtifactClient
	pluginArtifactJSXReact
	pluginArtifactJSXPreact
	pluginArtifactHarness
	pluginArtifactHarnessDTS
)

func resolvePluginArtifactMode(client bool, jsx string, harness bool, harnessDTS bool) (pluginArtifactMode, error) {
	trimmedJSX := strings.TrimSpace(jsx)
	selected := 0
	if client {
		selected++
	}
	if trimmedJSX != "" {
		selected++
	}
	if harness {
		selected++
	}
	if harnessDTS {
		selected++
	}
	if selected > 1 {
		return pluginArtifactTypes, errors.ErrInvalidArgument.New("--client, --jsx, --harness, and --harness-types cannot be combined")
	}
	if client {
		return pluginArtifactClient, nil
	}
	if harness {
		return pluginArtifactHarness, nil
	}
	if harnessDTS {
		return pluginArtifactHarnessDTS, nil
	}
	switch trimmedJSX {
	case "":
		return pluginArtifactTypes, nil
	case "react":
		return pluginArtifactJSXReact, nil
	case "preact":
		return pluginArtifactJSXPreact, nil
	default:
		return pluginArtifactTypes, errors.ErrInvalidArgument.New(fmt.Sprintf("unsupported --jsx value %q (supported: react, preact)", trimmedJSX))
	}
}

func generatePluginTypes() string {
	return renderGeneratedPluginArtifactMode(pluginArtifactTypes, version.Current())
}

func renderGeneratedPluginArtifact(client bool, ver string) string {
	if client {
		return renderGeneratedPluginArtifactMode(pluginArtifactClient, ver)
	}
	return renderGeneratedPluginArtifactMode(pluginArtifactTypes, ver)
}

func renderGeneratedPluginArtifactMode(mode pluginArtifactMode, ver string) string {
	prefix := typesHeaderPrefix
	body := pluginview.MorningTypesDTS
	switch mode {
	case pluginArtifactClient:
		prefix = clientHeaderPrefix
		body = pluginview.MorningClientTS
	case pluginArtifactJSXReact:
		prefix = jsxReactHeaderPrefix
		body = pluginview.MorningJSXReactDTS
	case pluginArtifactJSXPreact:
		prefix = jsxPreactHeaderPrefix
		body = pluginview.MorningJSXPreactDTS
	case pluginArtifactHarness:
		prefix = harnessHeaderPrefix
		body = pluginview.MorningDevHarnessJS
	case pluginArtifactHarnessDTS:
		prefix = harnessDTSHeaderPrefix
		body = pluginview.MorningDevHarnessDTS
	}
	v := cmp.Or(strings.TrimSpace(ver), "(dev)")
	return prefix + v + generatedHeaderEnd + "\n\n" + body
}

func artifactHeaderPrefix(mode pluginArtifactMode) string {
	switch mode {
	case pluginArtifactClient:
		return clientHeaderPrefix
	case pluginArtifactJSXReact:
		return jsxReactHeaderPrefix
	case pluginArtifactJSXPreact:
		return jsxPreactHeaderPrefix
	case pluginArtifactHarness:
		return harnessHeaderPrefix
	case pluginArtifactHarnessDTS:
		return harnessDTSHeaderPrefix
	default:
		return typesHeaderPrefix
	}
}

func normalizeGeneratedArtifactHeaderMode(content string, mode pluginArtifactMode) (string, bool) {
	prefix := artifactHeaderPrefix(mode)
	firstLine, rest, hasNL := strings.Cut(content, "\n")
	if !strings.HasPrefix(firstLine, prefix) || !strings.HasSuffix(firstLine, generatedHeaderEnd) {
		return content, false
	}
	ver := firstLine[len(prefix) : len(firstLine)-len(generatedHeaderEnd)]
	if strings.TrimSpace(ver) == "" || strings.ContainsRune(ver, '\r') {
		return content, false
	}
	normalized := prefix + "<version>" + generatedHeaderEnd
	if hasNL {
		return normalized + "\n" + rest, true
	}
	return normalized, true
}

func pluginTypesRegenerateCommandMode(target string, mode pluginArtifactMode) string {
	switch mode {
	case pluginArtifactClient:
		return "morning plugin types --client " + target
	case pluginArtifactJSXReact:
		return "morning plugin types --jsx react " + target
	case pluginArtifactJSXPreact:
		return "morning plugin types --jsx preact " + target
	case pluginArtifactHarness:
		return "morning plugin types --harness " + target
	case pluginArtifactHarnessDTS:
		return "morning plugin types --harness-types " + target
	default:
		return "morning plugin types " + target
	}
}

func defaultPluginArtifactOut(mode pluginArtifactMode) string {
	switch mode {
	case pluginArtifactClient:
		return defaultPluginClientOut
	case pluginArtifactJSXReact:
		return defaultPluginJSXReactOut
	case pluginArtifactJSXPreact:
		return defaultPluginJSXPreactOut
	case pluginArtifactHarness:
		return defaultPluginHarnessOut
	case pluginArtifactHarnessDTS:
		return defaultPluginHarnessDTSOut
	default:
		return defaultPluginTypesOut
	}
}

func checkPluginTypesMode(stdin io.Reader, target string, mode pluginArtifactMode) error {
	defaultPath := defaultPluginArtifactOut(mode)
	resolved := cmp.Or(target, defaultPath)
	regen := pluginTypesRegenerateCommandMode(resolved, mode)

	var raw []byte
	var err error
	if resolved == "-" {
		raw, err = io.ReadAll(stdin)
		regen = pluginTypesRegenerateCommandMode(defaultPath, mode)
	} else {
		raw, err = os.ReadFile(resolved)
		if stderrors.Is(err, os.ErrNotExist) {
			return errors.ErrNotFound.New(fmt.Sprintf("%s does not exist; run %q to generate it", resolved, regen))
		}
	}
	if err != nil {
		return err
	}

	expected := renderGeneratedPluginArtifactMode(mode, version.Current())
	normActual, actualHasHeader := normalizeGeneratedArtifactHeaderMode(string(raw), mode)
	normExpected, _ := normalizeGeneratedArtifactHeaderMode(expected, mode)
	if actualHasHeader && normActual == normExpected {
		return nil
	}
	return errors.ErrConflict.New(describeArtifactDrift(resolved, normExpected, normActual, regen))
}

func describeArtifactDrift(target, expected, actual, regen string) string {
	expLines := strings.Split(expected, "\n")
	actLines := strings.Split(actual, "\n")
	limit := min(len(expLines), len(actLines))
	for i := range limit {
		if expLines[i] != actLines[i] {
			return fmt.Sprintf(
				"%s is out of date at line %d (expected %q, got %q); run %q to regenerate",
				target,
				i+1,
				clipDiffPreview(expLines[i]),
				clipDiffPreview(actLines[i]),
				regen,
			)
		}
	}
	return fmt.Sprintf(
		"%s is out of date (expected %d lines, got %d lines); run %q to regenerate",
		target,
		len(expLines),
		len(actLines),
		regen,
	)
}

func clipDiffPreview(line string) string {
	const maxLen = 80
	if len(line) <= maxLen {
		return line
	}
	return line[:maxLen-3] + "..."
}

func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".morning-tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmpName, perm); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}

var (
	errPluginInvalid = errors.Define(
		pluginInvalidCode,
		errors.InvalidArgument,
		"Plugin package is invalid",
		"Fix the plugin manifest, scripts, or views and try again.",
	)
	cliFileLineColPattern = regexp.MustCompile(`([A-Za-z0-9_./-]+\.[A-Za-z0-9]+:\d+:\d+)`)
)

func pluginInvalidError(detail string) error {
	return errPluginInvalid.New(detail)
}

func classifyPackageValidationError(err error) error {
	if err == nil || isApprovalRequiredError(err) || isPluginInvalidError(err) {
		return err
	}
	if platform.CodeOf(err) == "common.invalid_argument" || errors.Is(err, platform.ErrInvalid) || errors.Is(err, errors.ErrInvalidArgument) {
		detail := err.Error()
		if report := errors.Describe(err); report != nil && report.Detail != "" {
			detail = report.Detail
		}
		return pluginInvalidError(detail)
	}
	return err
}

func lookupPluginApprovalStatus(ctx context.Context, client *platform.Client, name string) (bool, []string, error) {
	items, err := client.ListPluginsManagement(ctx)
	if err != nil {
		return false, nil, err
	}
	for _, item := range items {
		if item.Name == name {
			return item.ApprovalRequired, item.Capabilities, nil
		}
	}
	return false, nil, nil
}

func devOutputApprovalRequired(output string) bool {
	trimmed := strings.TrimSpace(output)
	if trimmed == "" || !strings.HasPrefix(trimmed, "{") {
		return false
	}
	var payload struct {
		ApprovalRequired bool `json:"approvalRequired"`
	}
	return json.Unmarshal([]byte(trimmed), &payload) == nil && payload.ApprovalRequired
}

func checkDevApprovalState(ctx context.Context, opts devWatchOptions, name, output string, fallbackCaps []string) (bool, []string) {
	if devOutputApprovalRequired(output) {
		return true, fallbackCaps
	}
	if opts.CheckApproval != nil && name != "" {
		if required, caps, err := opts.CheckApproval(ctx, name); err == nil && required {
			if len(caps) > 0 {
				return true, caps
			}
			return true, fallbackCaps
		}
	}
	return false, fallbackCaps
}

func handleDevApprovalRequired(opts devWatchOptions, now func() time.Time, name string, capabilities []string, err error) error {
	if err == nil {
		err = errShotApprovalRequired.New("Plugin capability confirmation is required in the morning host UI: " + name)
	}
	approvalURL := buildPluginApprovalURL(opts.HostURL, name)
	msg := errors.Describe(err).Text()
	if opts.JSON {
		_ = writeDevWatchNDJSON(opts.Stdout, devWatchEvent{
			Event:        "approval_required",
			Timestamp:    now().Format(time.RFC3339),
			Name:         name,
			Code:         "approval_required",
			Message:      msg,
			Capabilities: capabilities,
			ApprovalURL:  approvalURL,
		})
		return cliFailure{code: 3, err: err, jsonWritten: true}
	}
	_, _ = fmt.Fprintf(opts.Stderr, "[%s] approval required for %s (capabilities: %s)\nConfirm in morning host UI: %s\n",
		now().Format(time.RFC3339), name, strings.Join(capabilities, ", "), approvalURL)
	return cliFailure{code: 3, err: err}
}

func pluginExitCode(err error) int {
	if err == nil {
		return 0
	}
	if isApprovalRequiredError(err) {
		return 3
	}
	if isPluginInvalidError(err) {
		return 2
	}
	return 1
}

func pluginJSONErrorCode(err error, exitCode int) string {
	switch {
	case isBrowserUnavailableError(err):
		return browserUnavailableCode
	case exitCode == 3 || isApprovalRequiredError(err):
		return "approval_required"
	case exitCode == 2 || isPluginInvalidError(err):
		return pluginInvalidCode
	}
	if code := platform.CodeOf(err); code != "" {
		return code
	}
	if report := errors.Describe(err); report != nil && report.Code != "" {
		return report.Code
	}
	return "common.internal"
}

func writePluginJSONError(w io.Writer, err error, exitCode int) {
	if w == nil || err == nil {
		return
	}
	report := errors.Describe(err)
	msg := err.Error()
	if report != nil {
		msg = report.Message
		if report.Detail != "" {
			msg += ": " + report.Detail
		}
	}
	payload := map[string]any{
		"error": map[string]any{
			"code":    pluginJSONErrorCode(err, exitCode),
			"message": msg,
		},
	}
	if loc := extractCLILocation(msg); loc != "" {
		payload["error"].(map[string]any)["location"] = loc
	}
	if raw, marshalErr := json.Marshal(payload); marshalErr == nil {
		_, _ = fmt.Fprintln(w, string(raw))
	}
}

func extractCLILocation(text string) string {
	return cliFileLineColPattern.FindString(text)
}

func defaultHostBaseURL() string {
	return collectorconfig.ResolveHostBaseURL()
}

func buildPluginApprovalURL(hostBase, name string) string {
	base := strings.TrimRight(cmp.Or(strings.TrimSpace(hostBase), defaultHostBaseURL()), "/")
	if name == "" {
		return base + "/plugins"
	}
	return base + "/plugins?package=" + url.QueryEscape(name)
}

func syncDevTypes(dir string) (string, error) {
	typesDir := filepath.Join(dir, ".morning", "types")
	ver := version.Current()
	artifacts := []struct {
		name string
		mode pluginArtifactMode
	}{
		{defaultPluginTypesOut, pluginArtifactTypes},
		{defaultPluginClientOut, pluginArtifactClient},
		{defaultPluginJSXReactOut, pluginArtifactJSXReact},
		{defaultPluginJSXPreactOut, pluginArtifactJSXPreact},
	}
	for _, artifact := range artifacts {
		target := filepath.Join(typesDir, artifact.name)
		expected := renderGeneratedPluginArtifactMode(artifact.mode, ver)
		if existing, err := os.ReadFile(target); err == nil {
			normAct, okAct := normalizeGeneratedArtifactHeaderMode(string(existing), artifact.mode)
			normExp, _ := normalizeGeneratedArtifactHeaderMode(expected, artifact.mode)
			if okAct && normAct == normExp {
				continue
			}
		}
		if err := writeFileAtomic(target, []byte(expected), 0o644); err != nil {
			return "", err
		}
	}
	return typesDir, nil
}

type foldedPluginLog struct {
	Seq       int64     `json:"seq"`
	Timestamp time.Time `json:"timestamp"`
	Source    string    `json:"source"`
	Level     string    `json:"level"`
	Frame     string    `json:"frame,omitempty"`
	Location  string    `json:"location,omitempty"`
	Message   string    `json:"message"`
	Count     int       `json:"count"`
	Formatted string    `json:"formatted"`
}

func formatFoldedPluginLog(frame, location, message string, count int) string {
	f := cmp.Or(strings.TrimSpace(frame), "frame")
	loc := strings.TrimSpace(location)
	msg := strings.TrimSpace(message)
	var base string
	if loc != "" && !strings.HasPrefix(msg, loc) {
		base = fmt.Sprintf("[%s] %s %s", f, loc, msg)
	} else {
		base = fmt.Sprintf("[%s] %s", f, msg)
	}
	if count > 1 {
		return fmt.Sprintf("%s ×%d", base, count)
	}
	return base
}

func foldPluginLogs(entries []platform.PluginLogEntry) []foldedPluginLog {
	if len(entries) == 0 {
		return []foldedPluginLog{}
	}
	out := make([]foldedPluginLog, 0, len(entries))
	for _, entry := range entries {
		frame := cmp.Or(strings.TrimSpace(entry.Frame), strings.TrimSpace(entry.Source), "frame")
		loc := strings.TrimSpace(entry.Location)
		if loc == "" {
			loc = extractCLILocation(entry.Message)
		}
		msg := strings.TrimSpace(entry.Message)
		if len(out) > 0 {
			last := &out[len(out)-1]
			if last.Frame == frame && last.Location == loc && last.Message == msg && last.Source == entry.Source && last.Level == entry.Level {
				last.Count++
				last.Seq = entry.Seq
				last.Timestamp = entry.Timestamp
				last.Formatted = formatFoldedPluginLog(last.Frame, last.Location, last.Message, last.Count)
				continue
			}
		}
		out = append(out, foldedPluginLog{
			Seq:       entry.Seq,
			Timestamp: entry.Timestamp,
			Source:    entry.Source,
			Level:     entry.Level,
			Frame:     frame,
			Location:  loc,
			Message:   msg,
			Count:     1,
			Formatted: formatFoldedPluginLog(frame, loc, msg, 1),
		})
	}
	return out
}

func writePluginLogsJSON(w io.Writer, pkg string, items []foldedPluginLog) error {
	if items == nil {
		items = []foldedPluginLog{}
	}
	raw, err := json.Marshal(struct {
		Plugin string            `json:"plugin"`
		Items  []foldedPluginLog `json:"items"`
	}{Plugin: pkg, Items: items}, jsontext.WithIndent("  "))
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(w, string(raw))
	return err
}

func invokePluginDevFunction(ctx context.Context, client *platform.Client, pkg, fn string, args jsontext.Value, uiOnly bool) (string, error) {
	if uiOnly || !id.ValidPackageKey(fn) {
		return client.CallPluginView(ctx, pkg, fn, args)
	}
	out, err := client.CallFunction(ctx, pkg+"."+fn, args)
	if err == nil {
		return out, nil
	}
	if errors.Is(err, platform.ErrNotFound) || platform.CodeOf(err) == "common.not_found" {
		return client.CallPluginView(ctx, pkg, fn, args)
	}
	return "", err
}

func writeDevCallJSON(w io.Writer, pkg, fn, output string) error {
	trimmed := strings.TrimSpace(output)
	var outVal any = output
	if trimmed != "" {
		raw := jsontext.Value(trimmed)
		if raw.IsValid() {
			outVal = raw
		}
	}
	encoded, err := json.Marshal(struct {
		Plugin   string `json:"plugin"`
		Function string `json:"function"`
		Output   any    `json:"output"`
	}{Plugin: pkg, Function: fn, Output: outVal}, jsontext.WithIndent("  "))
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(w, string(encoded))
	return err
}

type devWatchEvent struct {
	Event        string   `json:"event"`
	Timestamp    string   `json:"timestamp"`
	Name         string   `json:"name,omitempty"`
	Version      string   `json:"version,omitempty"`
	UIDigest     string   `json:"uiDigest,omitempty"`
	TypesDir     string   `json:"typesDir,omitempty"`
	Status       string   `json:"status,omitempty"`
	Code         string   `json:"code,omitempty"`
	Message      string   `json:"message,omitempty"`
	Location     string   `json:"location,omitempty"`
	Capabilities []string `json:"capabilities,omitempty"`
	ApprovalURL  string   `json:"approvalURL,omitempty"`
	Seq          int64    `json:"seq,omitzero"`
	Source       string   `json:"source,omitempty"`
	Level        string   `json:"level,omitempty"`
	Frame        string   `json:"frame,omitempty"`
	Count        int      `json:"count,omitzero"`
	Formatted    string   `json:"formatted,omitempty"`
}

func writeDevWatchNDJSON(w io.Writer, ev devWatchEvent) error {
	raw, err := json.Marshal(ev)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(w, string(raw))
	return err
}

type devWatchOptions struct {
	Directory     string
	Interval      time.Duration
	Debounce      time.Duration
	JSON          bool
	HostURL       string
	Stdout        io.Writer
	Stderr        io.Writer
	Now           func() time.Time
	Validate      func(context.Context, string) (plugin.LocalValidationResult, error)
	RegisterDev   func(context.Context, string) (string, error)
	CheckApproval func(context.Context, string) (bool, []string, error)
	FetchLogs     func(context.Context, string, int64) ([]platform.PluginLogEntry, error)
}

func runDevWatch(ctx context.Context, opts devWatchOptions) error {
	if opts.Interval <= 0 {
		return errors.ErrInvalidArgument.New("watch interval must be positive")
	}
	debounce := opts.Debounce
	if debounce <= 0 {
		debounce = defaultWatchDebounce
	}
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	validate := opts.Validate
	if validate == nil {
		validate = plugin.ValidateLocalPackage
	}
	absDir, err := filepath.Abs(opts.Directory)
	if err != nil {
		return err
	}
	typesDir, _ := syncDevTypes(absDir)
	scanner := &watchTreeScanner{}
	lastAppliedFingerprint, err := scanner.snapshot(absDir, now())
	if err != nil {
		return err
	}

	initRes, initValErr := validate(ctx, absDir)
	if initValErr != nil {
		if ctx.Err() != nil {
			return nil
		}
		invalidErr := pluginInvalidError(errors.Describe(initValErr).Text())
		if opts.JSON {
			msg := errors.Describe(invalidErr).Text()
			_ = writeDevWatchNDJSON(opts.Stdout, devWatchEvent{
				Event:     "status",
				Timestamp: now().Format(time.RFC3339),
				Status:    "error",
				Code:      pluginInvalidCode,
				Message:   msg,
				Location:  extractCLILocation(msg),
			})
			return cliFailure{code: 2, err: invalidErr, jsonWritten: true}
		}
		return cliFailure{code: 2, err: invalidErr}
	}

	output, err := opts.RegisterDev(ctx, absDir)
	if err != nil {
		if ctx.Err() != nil {
			return nil
		}
		if isApprovalRequiredError(err) {
			return handleDevApprovalRequired(opts, now, initRes.Name, initRes.Capabilities, err)
		}
		return classifyPackageValidationError(err)
	}
	if pending, caps := checkDevApprovalState(ctx, opts, initRes.Name, output, initRes.Capabilities); pending {
		return handleDevApprovalRequired(opts, now, initRes.Name, caps, nil)
	}

	pluginName := initRes.Name
	if opts.JSON {
		if err := writeDevWatchNDJSON(opts.Stdout, devWatchEvent{
			Event:     "loaded",
			Timestamp: now().Format(time.RFC3339),
			Name:      initRes.Name,
			Version:   initRes.Version,
			UIDigest:  cmp.Or(initRes.UIDigest, "none"),
			TypesDir:  typesDir,
		}); err != nil {
			return err
		}
	} else if output != "" {
		if _, err := fmt.Fprintln(opts.Stdout, output); err != nil {
			return err
		}
	}

	var lastLogSeq int64
	emitLogs := func() {
		if opts.FetchLogs == nil || pluginName == "" {
			return
		}
		entries, logErr := opts.FetchLogs(ctx, pluginName, lastLogSeq)
		if logErr != nil || len(entries) == 0 {
			return
		}
		folded := foldPluginLogs(entries)
		for _, item := range folded {
			if item.Seq > lastLogSeq {
				lastLogSeq = item.Seq
			}
			if opts.JSON {
				_ = writeDevWatchNDJSON(opts.Stdout, devWatchEvent{
					Event:     "log",
					Timestamp: item.Timestamp.Format(time.RFC3339),
					Name:      pluginName,
					Seq:       item.Seq,
					Source:    item.Source,
					Level:     item.Level,
					Frame:     item.Frame,
					Location:  item.Location,
					Message:   item.Message,
					Count:     item.Count,
					Formatted: item.Formatted,
				})
			} else {
				_, _ = fmt.Fprintf(opts.Stdout, "[%s] %s\n", item.Timestamp.Format(time.RFC3339), item.Formatted)
			}
		}
	}
	emitLogs()

	ticker := time.NewTicker(opts.Interval)
	defer ticker.Stop()

	var debounceTimer *time.Timer
	var debounceC <-chan time.Time
	stopDebounce := func() {
		if debounceTimer != nil {
			debounceTimer.Stop()
			debounceTimer = nil
			debounceC = nil
		}
	}
	defer stopDebounce()

	pendingFingerprint := ""

	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			emitLogs()
			fp, err := scanner.snapshot(absDir, now())
			if err != nil {
				if opts.JSON {
					_ = writeDevWatchNDJSON(opts.Stdout, devWatchEvent{
						Event:     "status",
						Timestamp: now().Format(time.RFC3339),
						Status:    "error",
						Code:      "watch_scan_error",
						Message:   errors.Describe(err).Text(),
					})
				} else {
					_, _ = fmt.Fprintf(opts.Stderr, "[%s] watch scan error: %s\n", now().Format(time.RFC3339), errors.Describe(err).Text())
				}
				continue
			}
			if fp == lastAppliedFingerprint {
				stopDebounce()
				pendingFingerprint = ""
				continue
			}
			if fp != pendingFingerprint {
				pendingFingerprint = fp
				stopDebounce()
				debounceTimer = time.NewTimer(debounce)
				debounceC = debounceTimer.C
			}
		case <-debounceC:
			debounceTimer = nil
			debounceC = nil
			latestFP, err := scanner.snapshot(absDir, now())
			if err != nil {
				if opts.JSON {
					_ = writeDevWatchNDJSON(opts.Stdout, devWatchEvent{
						Event:     "status",
						Timestamp: now().Format(time.RFC3339),
						Status:    "error",
						Code:      "watch_scan_error",
						Message:   errors.Describe(err).Text(),
					})
				} else {
					_, _ = fmt.Fprintf(opts.Stderr, "[%s] watch scan error: %s\n", now().Format(time.RFC3339), errors.Describe(err).Text())
				}
				pendingFingerprint = ""
				continue
			}
			if latestFP != pendingFingerprint {
				pendingFingerprint = latestFP
				debounceTimer = time.NewTimer(debounce)
				debounceC = debounceTimer.C
				continue
			}
			lastAppliedFingerprint = latestFP
			pendingFingerprint = ""
			_, _ = syncDevTypes(absDir)
			res, err := validate(ctx, absDir)
			if err != nil {
				if ctx.Err() != nil {
					return nil
				}
				msg := errors.Describe(err).Text()
				if opts.JSON {
					_ = writeDevWatchNDJSON(opts.Stdout, devWatchEvent{
						Event:     "status",
						Timestamp: now().Format(time.RFC3339),
						Status:    "error",
						Code:      pluginInvalidCode,
						Message:   msg,
						Location:  extractCLILocation(msg),
					})
				} else {
					_, _ = fmt.Fprintf(opts.Stderr, "[%s] validation failed: %s\n", now().Format(time.RFC3339), msg)
				}
				continue
			}
			reloadOutput, err := opts.RegisterDev(ctx, absDir)
			if err != nil {
				if ctx.Err() != nil {
					return nil
				}
				if isApprovalRequiredError(err) {
					return handleDevApprovalRequired(opts, now, res.Name, res.Capabilities, err)
				}
				classified := classifyPackageValidationError(err)
				msg := errors.Describe(classified).Text()
				if opts.JSON {
					_ = writeDevWatchNDJSON(opts.Stdout, devWatchEvent{
						Event:     "status",
						Timestamp: now().Format(time.RFC3339),
						Status:    "error",
						Code:      pluginJSONErrorCode(classified, pluginExitCode(classified)),
						Message:   msg,
						Location:  extractCLILocation(msg),
					})
				} else {
					_, _ = fmt.Fprintf(opts.Stderr, "[%s] dev reload failed: %s\n", now().Format(time.RFC3339), msg)
				}
				continue
			}
			if pending, caps := checkDevApprovalState(ctx, opts, res.Name, reloadOutput, res.Capabilities); pending {
				return handleDevApprovalRequired(opts, now, res.Name, caps, nil)
			}
			pluginName = res.Name
			digest := cmp.Or(res.UIDigest, "none")
			if opts.JSON {
				_ = writeDevWatchNDJSON(opts.Stdout, devWatchEvent{
					Event:     "reloaded",
					Timestamp: now().Format(time.RFC3339),
					Name:      res.Name,
					Version:   res.Version,
					UIDigest:  digest,
				})
			} else {
				_, _ = fmt.Fprintf(opts.Stdout, "[%s] reloaded %s@%s uiDigest=%s\n", now().Format(time.RFC3339), res.Name, res.Version, digest)
			}
		}
	}
}

const watchRacyCleanWindow = 2 * time.Second

type watchStatEntry struct {
	relPath  string
	kind     byte
	size     int64
	mtimeNs  int64
	ctimeNs  int64
	inode    uint64
	mode     fs.FileMode
	hasCtime bool
}

type watchTreeScanner struct {
	statMeta func(os.FileInfo) (int64, uint64, bool)
	lastMeta []watchStatEntry
	lastFP   string
	lastRacy bool
	hasLast  bool
}

func watchMetaEqual(a, b []watchStatEntry) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func watchMetaRacy(entries []watchStatEntry, builtAt time.Time) bool {
	cutoff := builtAt.Add(-watchRacyCleanWindow).UnixNano()
	for _, entry := range entries {
		if entry.kind != 'f' {
			continue
		}
		if !entry.hasCtime {
			return true
		}
		if entry.mtimeNs >= cutoff || entry.ctimeNs >= cutoff {
			return true
		}
	}
	return false
}

func (s *watchTreeScanner) snapshot(dir string, now time.Time) (string, error) {
	statMeta := s.statMeta
	if statMeta == nil {
		statMeta = plugin.FileStatMeta
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return "", err
	}
	defer root.Close()
	var entries []watchStatEntry
	err = fs.WalkDir(root.FS(), ".", func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if p == "." {
			return nil
		}
		name := d.Name()
		if strings.HasPrefix(name, ".") || name == "node_modules" {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if d.Type()&fs.ModeSymlink != 0 {
			entries = append(entries, watchStatEntry{relPath: p, kind: 'l', mode: d.Type()})
			return nil
		}
		if d.IsDir() {
			entries = append(entries, watchStatEntry{relPath: p, kind: 'd', mode: d.Type()})
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		ctimeNs, inode, hasCtime := statMeta(info)
		entries = append(entries, watchStatEntry{
			relPath:  p,
			kind:     'f',
			size:     info.Size(),
			mtimeNs:  info.ModTime().UnixNano(),
			ctimeNs:  ctimeNs,
			inode:    inode,
			mode:     info.Mode(),
			hasCtime: hasCtime,
		})
		return nil
	})
	if err != nil {
		return "", err
	}
	if s.hasLast && !s.lastRacy && watchMetaEqual(s.lastMeta, entries) {
		return s.lastFP, nil
	}
	sum := sha256.New()
	for _, entry := range entries {
		switch entry.kind {
		case 'l':
			fmt.Fprintf(sum, "symlink:%d:%s\n", len(entry.relPath), entry.relPath)
		case 'd':
			fmt.Fprintf(sum, "dir:%d:%s\n", len(entry.relPath), entry.relPath)
		default:
			fmt.Fprintf(sum, "file:%d:%s:%d:%d:", len(entry.relPath), entry.relPath, entry.size, uint32(entry.mode))
			if entry.mode.IsRegular() {
				f, err := root.Open(entry.relPath)
				if err != nil {
					return "", err
				}
				_, copyErr := io.Copy(sum, io.LimitReader(f, model.MaxPluginBundleBytes+1))
				closeErr := f.Close()
				if copyErr != nil {
					return "", copyErr
				}
				if closeErr != nil {
					return "", closeErr
				}
			}
			sum.Write([]byte{'\n'})
		}
	}
	fp := hex.EncodeToString(sum.Sum(nil))
	s.lastMeta = entries
	s.lastFP = fp
	s.lastRacy = watchMetaRacy(entries, now)
	s.hasLast = true
	return fp, nil
}

type pluginPackOptions struct {
	Dir       string
	Format    string
	Out       string
	BaseURL   string
	Changelog string
}

type pluginPackResult struct {
	Name          string                        `json:"name"`
	Version       string                        `json:"version"`
	Format        string                        `json:"format"`
	File          string                        `json:"file"`
	Size          int                           `json:"size"`
	Integrity     string                        `json:"integrity"`
	ManifestEntry plugin.ReleaseManifestVersion `json:"manifestEntry"`
}

func runPluginPack(ctx context.Context, opts pluginPackOptions) (pluginPackResult, error) {
	dir := cmp.Or(strings.TrimSpace(opts.Dir), ".")
	absDir, err := filepath.Abs(dir)
	if err != nil {
		return pluginPackResult{}, err
	}
	format := strings.ToLower(strings.TrimSpace(cmp.Or(opts.Format, "tar.gz")))
	if format != "tar.gz" && format != "zip" {
		return pluginPackResult{}, errors.ErrInvalidArgument.New(`--format must be "tar.gz" or "zip"`)
	}

	bundle, err := plugin.ReadDirectory(absDir)
	if err != nil {
		return pluginPackResult{}, pluginInvalidError(err.Error())
	}
	if err := plugin.ValidateRemoteVersion(bundle.Manifest.Version); err != nil {
		return pluginPackResult{}, pluginInvalidError(err.Error())
	}
	if _, err := plugin.ValidateLocalPackage(ctx, absDir); err != nil {
		return pluginPackResult{}, pluginInvalidError(err.Error())
	}

	ext := ".tar.gz"
	if format == "zip" {
		ext = ".zip"
	}
	defaultFilename := fmt.Sprintf("%s-%s%s", bundle.Manifest.Name, bundle.Manifest.Version, ext)
	outPath := strings.TrimSpace(opts.Out)
	if outPath == "" {
		outPath = defaultFilename
	} else if strings.HasSuffix(outPath, "/") || strings.HasSuffix(outPath, string(filepath.Separator)) {
		outPath = filepath.Join(outPath, defaultFilename)
	} else if info, statErr := os.Stat(outPath); statErr == nil && info.IsDir() {
		outPath = filepath.Join(outPath, defaultFilename)
	}
	absOut, err := filepath.Abs(outPath)
	if err != nil {
		return pluginPackResult{}, err
	}
	if relOut, relErr := filepath.Rel(absDir, absOut); relErr == nil && relOut != "." && relOut != ".." && !strings.HasPrefix(relOut, ".."+string(filepath.Separator)) {
		delete(bundle.Files, filepath.ToSlash(relOut))
	}

	var archiveBytes []byte
	switch format {
	case "tar.gz":
		archiveBytes, err = plugin.BuildPluginTarGz(bundle)
	case "zip":
		archiveBytes, err = plugin.BuildPluginZip(bundle)
	}
	if err != nil {
		return pluginPackResult{}, err
	}
	if len(archiveBytes) > 64<<20 {
		return pluginPackResult{}, errors.ErrResourceExhausted.New("Packed archive exceeds 64 MiB limit")
	}
	if err := writeFileAtomic(absOut, archiveBytes, 0o644); err != nil {
		return pluginPackResult{}, err
	}

	integrity := plugin.ComputeSRI256(archiveBytes)
	archiveURL := "./" + filepath.Base(absOut)
	if base := strings.TrimSpace(opts.BaseURL); base != "" {
		if strings.HasSuffix(base, "/") {
			archiveURL = base + filepath.Base(absOut)
		} else {
			archiveURL = base
		}
	}

	var engines *model.PluginEngines
	if bundle.Manifest.Engines != nil && bundle.Manifest.Engines.Morning != "" {
		engines = &model.PluginEngines{Morning: bundle.Manifest.Engines.Morning}
	}
	entry := plugin.ReleaseManifestVersion{
		Version:     bundle.Manifest.Version,
		PublishedAt: time.Now().UTC().Format(time.RFC3339),
		Engines:     engines,
		Changelog:   strings.TrimSpace(opts.Changelog),
		Archive: plugin.ReleaseManifestArchive{
			URL:       archiveURL,
			Integrity: integrity,
		},
	}

	return pluginPackResult{
		Name:          bundle.Manifest.Name,
		Version:       bundle.Manifest.Version,
		Format:        format,
		File:          absOut,
		Size:          len(archiveBytes),
		Integrity:     integrity,
		ManifestEntry: entry,
	}, nil
}

func formatPackResultJSON(res pluginPackResult) (string, error) {
	encoded, err := json.Marshal(res, jsontext.WithIndent("  "))
	if err != nil {
		return "", err
	}
	return string(encoded), nil
}
