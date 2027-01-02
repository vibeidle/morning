package plugin

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	stderrors "errors"
	"time"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// pluginToolInput holds the members of the plugin domain tools; each schema admits its own subset.
type pluginToolInput struct {
	Op         string              `json:"op"`
	Kind       string              `json:"kind"`
	Name       string              `json:"name"`
	Source     *string             `json:"source"`
	Bundle     *model.PluginBundle `json:"bundle"`
	Directory  string              `json:"directory"`
	Names      []string            `json:"names"`
	Config     jsontext.Value      `json:"config,omitzero"`
	Reset      bool                `json:"reset"`
	JobID      string              `json:"jobID"`
	DeleteData bool                `json:"deleteData"`
}

// pluginSummary is a compact package row for model context.
type pluginSummary struct {
	Name         string                      `json:"name"`
	Title        string                      `json:"title,omitempty"`
	Description  string                      `json:"description,omitempty"`
	Version      string                      `json:"version,omitempty"`
	Origin       string                      `json:"origin,omitempty"`
	Permissions  []string                    `json:"permissions,omitempty"`
	RiskLevel    string                      `json:"riskLevel,omitempty"`
	Enabled      bool                        `json:"enabled"`
	Builtin      bool                        `json:"builtin,omitzero"`
	Configurable bool                        `json:"configurable,omitzero"`
	Capabilities []string                    `json:"capabilities,omitempty"`
	Tools        []string                    `json:"tools"`
	Hooks        []model.PluginPreviewHook   `json:"hooks,omitempty"`
	Pages        []model.PluginPreviewPage   `json:"pages,omitempty"`
	Panels       []model.PluginPreviewPanel  `json:"panels,omitempty"`
	Actions      []model.PluginPreviewAction `json:"actions,omitempty"`
	Documents    []string                    `json:"documents,omitempty"`
	Tables       []string                    `json:"tables,omitempty"`
	View         bool                        `json:"view,omitzero"`
	UIDigest     string                      `json:"uiDigest,omitempty"`
	Source       *model.PluginSource         `json:"source,omitempty"`
	Update       *model.PluginUpdate         `json:"update,omitempty"`
}

type pluginValidateToolResult struct {
	Valid bool `json:"valid"`
	model.PluginPreview
}

func pluginEntry(definition agenttool.ToolDefinition, run func(context.Context, pluginToolInput) (any, error)) agenttool.Entry {
	return agenttool.Entry{Definition: definition, Execute: func(ctx context.Context, _ agenttool.ResolvedTool, raw jsontext.Value) (string, error) {
		// The bundle manifest is checked as sent with the installer's shape validator, before decoding drops absent members.
		var sent struct {
			Bundle *struct {
				Manifest jsontext.Value `json:"manifest"`
			} `json:"bundle"`
		}
		if json.Unmarshal(raw, &sent) == nil && sent.Bundle != nil && len(sent.Bundle.Manifest) > 0 {
			if err := checkEnginesBeforeShape(sent.Bundle.Manifest); err != nil {
				return "", agenttool.Correctable(err)
			}
			if err := validateManifestShape(sent.Bundle.Manifest); err != nil {
				return "", agenttool.ArgumentFailure("Invalid bundle manifest: " + errors.Describe(err).Detail)
			}
		}
		var in pluginToolInput
		if err := json.Unmarshal(raw, &in, json.RejectUnknownMembers(true)); err != nil {
			return "", agenttool.Correctable(errors.ErrInvalidArgument.Wrap(err, "Invalid plugin request"))
		}
		value, err := run(ctx, in)
		if err != nil {
			return "", err
		}
		out, err := json.Marshal(value, json.Deterministic(true))
		return string(out), err
	}}
}

func pluginTool(id, name, description string, readOnly bool, timeout int64, schema string, tags ...string) agenttool.ToolDefinition {
	return agenttool.ToolDefinition{Domain: "plugin", ID: id, Name: name, Description: description, Tags: tags, ManagementOnly: true, ReadOnly: readOnly, TimeoutSeconds: timeout, InputSchema: jsontext.Value(schema)}
}

func pluginJSONEntry[In any](definition agenttool.ToolDefinition, run func(context.Context, In) (any, error)) agenttool.Entry {
	return agenttool.Entry{Definition: definition, Execute: func(ctx context.Context, _ agenttool.ResolvedTool, raw jsontext.Value) (string, error) {
		var in In
		if err := json.Unmarshal(raw, &in, json.RejectUnknownMembers(true)); err != nil {
			return "", agenttool.Correctable(errors.ErrInvalidArgument.Wrap(err, "Invalid plugin request"))
		}
		value, err := run(ctx, in)
		if err != nil {
			return "", err
		}
		out, err := json.Marshal(value, json.Deterministic(true))
		return string(out), err
	}}
}

// Entries provides creation and lifecycle tools once; installed functions remain a dynamic catalog source.
func (s *Service) Entries() []agenttool.Entry {
	installTimeout := int64((sourceTimeout + UpdateWait + 30*time.Second) / time.Second)
	inspectDef := agenttool.ToolDefinition{
		Domain:         "plugin",
		ID:             "plugin.inspect",
		Name:           "Inspect host runtime capabilities",
		Description:    "Read-only runtime introspection scoped to the caller's visibility. Returns available host UI slots, --morning-* theme CSS variable names, readable Library tables (ID, path, name, and columns), frontend bridge primitives, backend runtime primitives (morning.http.fetch, morning.kv.*, morning.events.*, morning.notify.send, morning.llm.generate, morning.agent.run, morning.exec.*), all 12 atomic permissions, and visible installed/local/dev/built-in plugins.",
		Tags:           []string{"plugin", "inspect", "runtime", "slots", "theme", "tables", "bridge", "permissions"},
		ManagementOnly: false,
		ReadOnly:       true,
		TimeoutSeconds: 30,
		InputSchema:    jsontext.Value(`{"type":"object","properties":{},"additionalProperties":false}`),
	}
	return []agenttool.Entry{
		pluginJSONEntry(inspectDef, func(ctx context.Context, _ struct{}) (any, error) {
			return s.InspectRuntime(ctx)
		}),
		pluginJSONEntry(pluginTool("plugin.read", "Read plugin source and metadata", "Read an installed, local, dev, or built-in plugin's manifest, origin, digest, needsConfig, non-ignored file tree (with line counts), and masked effectiveConfig (never exposing writeOnly secrets). Pass path (and optional startLine/endLine) to read a numbered line slice, or search (regex or literal) to grep matching file:line:text entries across the package.", true, 30, `{"type":"object","required":["name"],"properties":{"name":{"type":"string","minLength":1},"path":{"type":"string","minLength":1},"startLine":{"type":"integer","minimum":1},"endLine":{"type":"integer","minimum":1},"search":{"type":"string","minLength":1}},"additionalProperties":false}`, "plugin", "read", "source", "grep", "search", "files"), func(ctx context.Context, in PluginReadInput) (any, error) {
			return s.ReadPackage(ctx, in)
		}),
		pluginJSONEntry(pluginTool("plugin.create", "Create local plugin", "Create a new local plugin package under $MORNING_HOME/plugins/<name>/ with UTF-8 files, auto-generated slug when name is omitted, optional SemVer version, v6 contributions (tools, skills, hooks, automation:{bots,rules}, templates, ui:{pages,panels,actions,server}), atomic permissions, validation, static scan, and optional git init. Fails if the package name or disk directory already exists or if any file uses an ignored path.", false, 60, `{"type":"object","required":["title","files"],"properties":{"name":{"type":"string","minLength":1},"version":{"type":"string"},"title":{"type":"string","minLength":1},"description":{"type":"string"},"icon":{"oneOf":[{"type":"string","pattern":"^[a-z0-9][a-z0-9-]{0,48}$"},{"type":"object","required":["path"],"properties":{"path":{"type":"string"},"viewBox":{"type":"string"},"mode":{"enum":["stroke","fill"]}},"additionalProperties":false}]},"author":{"type":"string"},"homepage":{"type":"string"},"repository":{"type":"string"},"license":{"type":"string"},"keywords":{"type":"array","items":{"type":"string"},"maxItems":10},"docs":{"type":"array","items":{"type":"string"}},"permissions":{"type":"array","items":{"enum":["library.read","library.write","channels.read","channels.write","people.read","people.write","events.read","events.write","notify","net","llm","exec"]},"uniqueItems":true},"visibility":{"enum":["admin","all"]},"tools":{"type":"object"},"skills":{"type":"array","items":{"type":"object"}},"hooks":{"type":"object"},"automation":{"type":"object","properties":{"bots":{"type":"array","items":{"type":"object"}},"rules":{"type":"array","items":{"type":"object"}}},"additionalProperties":false},"ui":{"type":"object"},"files":{"type":"object","additionalProperties":{"type":"string"}},"templates":{"type":"array","items":{"type":"string"}},"configSchema":{"type":"object"},"config":{"type":"object"},"initialReadTables":{"type":"array","items":{"type":"string","minLength":1}}},"additionalProperties":false}`, "plugin", "create", "app", "view", "tools", "skills", "hooks", "automation", "local"), func(ctx context.Context, in PluginCreateInput) (any, error) {
			return s.CreateLocal(ctx, in)
		}),
		pluginJSONEntry(pluginTool("plugin.edit", "Update local plugin", "Atomically edit an origin=local plugin guarded by live disk ifMatchDigest. Supports batch ops: replace (unique exact oldText->newText), putFile, deleteFile, and patchManifest (patches v6 manifest fields: permissions, tools, skills, hooks, automation, templates, ui including ui.server, config, configSchema, docs, optional version; forbids host-managed fields). Rejects ignored paths and non-local packages (use plugin.fork first). Validates, scans, commits to git if present, and publishes plugin.changed without canceling in-flight backend calls on UI-only edits.", false, 60, `{"type":"object","required":["name","ifMatchDigest","ops"],"properties":{"name":{"type":"string","minLength":1},"ifMatchDigest":{"type":"string","minLength":1},"summary":{"type":"string"},"ops":{"type":"array","minItems":1,"items":{"type":"object","required":["op"],"properties":{"op":{"enum":["replace","putFile","deleteFile","patchManifest"]},"path":{"type":"string"},"oldText":{"type":"string"},"newText":{"type":"string"},"content":{"type":"string"},"patch":{"type":"object"}},"additionalProperties":false}}},"additionalProperties":false}`, "plugin", "edit", "replace", "patch", "local"), func(ctx context.Context, in PluginEditInput) (any, error) {
			return s.EditLocal(ctx, in)
		}),
		pluginJSONEntry(pluginTool("plugin.fork", "Create local plugin fork", "Copy any installed, local, dev, or built-in plugin's non-ignored files into a new origin=local plugin named newName. Records read-only forkedFrom, strips source.spec, and clears writeOnly secrets, config bindings, pinned pages, and accepted mounts.", false, 60, `{"type":"object","required":["source","newName"],"properties":{"source":{"type":"string","minLength":1},"newName":{"type":"string","minLength":1}},"additionalProperties":false}`, "plugin", "fork", "copy", "clone", "local"), func(ctx context.Context, in struct {
			Source  string `json:"source"`
			NewName string `json:"newName"`
		}) (any, error) {
			return s.ForkPackage(ctx, in.Source, in.NewName)
		}),
		pluginEntry(pluginTool("plugin.list", "List plugins", "kind plugins (default) lists installed, local, dev, and built-in packages (optionally filtered by name) with version, origin, permissions, riskLevel, enabled state, tools, hooks, UI pages/panels/actions, documents, tables and pending update. With name: kind docs reads the package documentation and kind config its effective configuration, defaults and schema (writeOnly strings masked). kind updates re-resolves tracked sources and returns current and candidate revisions without installing; kind jobs lists running background jobs.", true, 30, `{"type":"object","properties":{"kind":{"enum":["plugins","docs","config","updates","jobs"]},"name":{"type":"string"}},"additionalProperties":false}`, "packages", "extensions", "installed", "tools", "updates", "jobs"), func(ctx context.Context, in pluginToolInput) (any, error) {
			if (in.Kind == "docs" || in.Kind == "config") && in.Name == "" {
				return nil, agenttool.ArgumentFailure("name is required for kind docs and config")
			}
			if (in.Kind == "updates" || in.Kind == "jobs") && in.Name != "" {
				return nil, agenttool.ArgumentFailure("name is not supported for kind " + in.Kind)
			}
			switch in.Kind {
			case "", "plugins":
				rows, err := s.ManagementList(ctx)
				if err != nil {
					return nil, err
				}
				out := make([]pluginSummary, 0, len(rows))
				for _, row := range rows {
					if in.Name != "" && row.Name != in.Name {
						continue
					}
					item := pluginSummary{Name: row.Name, Title: row.Title, Description: row.Description, Version: row.Version, Origin: row.Origin, Permissions: row.Permissions, RiskLevel: row.RiskLevel, Enabled: row.Enabled, Builtin: row.Builtin, Configurable: row.Configurable, Capabilities: row.Capabilities, Tools: []string{}, Documents: row.Documents, Tables: row.Tables, View: row.UI != nil, Source: row.Source, Update: row.Update}
					for _, tool := range row.Tools {
						item.Tools = append(item.Tools, tool.Name)
					}
					for _, hook := range row.Hooks {
						item.Hooks = append(item.Hooks, model.PluginPreviewHook{Point: hook.Point, Order: hook.Order, OnError: hook.OnError})
					}
					if row.UI != nil {
						item.UIDigest = row.UI.Digest
						for _, page := range row.UI.Pages {
							item.Pages = append(item.Pages, model.PluginPreviewPage{ID: page.ID, Title: page.Title, Replaces: page.Replaces})
						}
						for _, panel := range row.UI.Panels {
							item.Panels = append(item.Panels, model.PluginPreviewPanel{ID: panel.ID, Slot: panel.Slot, Title: panel.Title, ChannelTypes: panel.ChannelTypes})
						}
						for _, action := range row.UI.Actions {
							item.Actions = append(item.Actions, model.PluginPreviewAction{ID: action.ID, Placement: action.Placement, Title: action.Title, ChannelTypes: action.ChannelTypes, Open: action.Open, Run: action.Run})
						}
					}
					out = append(out, item)
				}
				return out, nil
			case "docs":
				return s.Documents(ctx, in.Name)
			case "config":
				cfg, err := s.GetConfig(ctx, in.Name)
				if stderrors.Is(err, errPluginNotConfigurable) {
					return map[string]any{
						"name":     in.Name,
						"declared": false,
						"config":   map[string]any{},
						"schema":   nil,
					}, nil
				}
				return cfg, err
			case "updates":
				return s.CheckUpdates(ctx)
			case "jobs":
				return s.ListJobs(ctx)
			}
			return nil, agenttool.ArgumentFailure("Unsupported kind " + in.Kind)
		}),
		pluginEntry(pluginTool("plugin.install", "Install or update plugin", "Only install code you trust: plugins declare explicit permissions and run on this host. op install publishes a package from source (HTTP(S) Release Manifest v1 or direct .tar.gz/.zip/.morning-plugin.json URL, public GitHub, npm, or absolute server directory) or bundle {manifest, files: {path: base64}} (32 MiB, package-relative imports, no npm imports); reinstalling cancels running calls and keeps queued work and business tables. op validate checks the same input without installing. op update reinstalls the named packages from their tracked sources (see plugin.list kind updates). op dev mounts a server directory whose later changes run without reinstalling. Then call installed tools through search and call.", false, installTimeout, `{"type":"object","required":["op"],"properties":{"op":{"enum":["install","validate","update","dev"]},"source":{"type":"string","minLength":1},"bundle":{"type":"object","required":["manifest","files"]},"names":{"type":"array","minItems":1,"uniqueItems":true,"items":{"type":"string","minLength":1}},"directory":{"type":"string"}},"additionalProperties":false}`, "package", "extension", "deploy", "upgrade", "validate", "github", "https"), func(ctx context.Context, in pluginToolInput) (any, error) {
			packaged := in.Source != nil || in.Bundle != nil
			if in.Op != "validate" {
				adminCtx, access, err := s.adminContext(ctx)
				if err != nil {
					return nil, err
				}
				if !access.Management {
					return nil, errors.ErrPermissionDenied
				}
				if err := checkPluginWriteCaller(adminCtx, access); err != nil {
					return nil, err
				}
			}
			switch in.Op {
			case "install", "validate":
				if in.Source != nil == (in.Bundle != nil) || in.Names != nil || in.Directory != "" {
					return nil, agenttool.ArgumentFailure("Specify exactly one of bundle or source")
				}
				ctx, err := s.manager(ctx)
				if err != nil {
					return nil, err
				}
				if in.Op == "validate" {
					var preview model.PluginPreview
					if in.Source != nil {
						preview, err = s.PreviewSource(ctx, *in.Source)
					} else {
						preview, err = s.PreviewBundle(ctx, *in.Bundle)
					}
					if err != nil {
						return nil, agenttool.Correctable(err)
					}
					return pluginValidateToolResult{Valid: true, PluginPreview: preview}, nil
				}
				if in.Source != nil {
					return s.InstallSource(ctx, *in.Source)
				}
				if err := Validate(*in.Bundle); err != nil {
					return nil, agenttool.Correctable(err)
				}
				if existing, lookupErr := s.packageRow(ctx, in.Bundle.Manifest.Name); lookupErr == nil {
					return nil, errors.ErrConflict.Newf("Cannot overwrite existing %s plugin %q using an inline bundle; use plugin.fork or uninstall first", existing.EffectiveOrigin(), existing.Name)
				} else if !errors.Is(lookupErr, errors.ErrNotFound) {
					return nil, lookupErr
				}
				return s.Install(ctx, *in.Bundle, "")
			case "update":
				if packaged || in.Directory != "" || len(in.Names) == 0 {
					return nil, agenttool.ArgumentFailure("update takes names only")
				}
				if err := s.ApplyUpdates(ctx, in.Names); err != nil {
					return nil, err
				}
				return map[string]bool{"updated": true}, nil
			case "dev":
				if packaged || in.Names != nil || in.Directory == "" {
					return nil, agenttool.ArgumentFailure("dev takes directory only")
				}
				return s.Install(ctx, model.PluginBundle{}, in.Directory)
			}
			return nil, agenttool.ArgumentFailure("Unsupported op " + in.Op)
		}),
		pluginEntry(pluginTool("plugin.configure", "Configure plugin", "Save administrator configuration overrides for package name: config replaces the overrides (omitted or unchanged masked writeOnly strings keep their stored values); reset:true restores manifest defaults instead. Read the schema with plugin.list kind config first.", false, 15, `{"type":"object","required":["name"],"properties":{"name":{"type":"string","minLength":1},"config":{"type":"object"},"reset":{"type":"boolean"}},"additionalProperties":false}`, "settings", "options", "override", "reset", "secret"), func(ctx context.Context, in pluginToolInput) (any, error) {
			if (len(in.Config) > 0) == in.Reset {
				return nil, agenttool.ArgumentFailure("Give exactly one of config or reset:true")
			}
			return s.SetConfigFromTool(ctx, in.Name, in.Config, in.Reset)
		}),
		pluginEntry(pluginTool("plugin.control", "Enable, disable or remove plugin", "op enable or disable switches package name; op uninstall removes it (including its managed directory under plugins/; dev plugins never delete their external source directory). Disable and uninstall cancel queued work and request cancellation of started work; business documents, tables and references are kept unless deleteData:true is passed. op kill_job stops background job jobID of package name.", false, 30, `{"type":"object","required":["op","name"],"properties":{"op":{"enum":["enable","disable","uninstall","kill_job"]},"name":{"type":"string"},"jobID":{"type":"string"},"deleteData":{"type":"boolean"}},"additionalProperties":false}`, "enable", "disable", "uninstall", "remove", "stop", "kill"), func(ctx context.Context, in pluginToolInput) (any, error) {
			if (in.Op == "kill_job") != (in.JobID != "") {
				return nil, agenttool.ArgumentFailure("jobID applies to kill_job only")
			}
			if adminCtx, access, err := s.adminContext(ctx); err != nil {
				return nil, err
			} else if !access.Management {
				return nil, errors.ErrPermissionDenied
			} else if err := checkPluginWriteCaller(adminCtx, access); err != nil {
				return nil, err
			}
			var err error
			var inUse *model.PluginInUse
			if in.Op == "disable" || in.Op == "uninstall" {
				if usage, uErr := s.InUse(ctx, in.Name); uErr == nil {
					inUse = &usage
				}
			}
			switch in.Op {
			case "enable", "disable":
				err = s.SetEnabled(ctx, in.Name, in.Op == "enable")
			case "uninstall":
				err = s.UninstallWithOptions(ctx, in.Name, UninstallOptions{
					DeleteData: in.DeleteData,
				})
			case "kill_job":
				return s.KillJob(ctx, in.Name, in.JobID)
			default:
				return nil, agenttool.ArgumentFailure("Unsupported op " + in.Op)
			}
			if err != nil {
				return nil, err
			}
			resp := map[string]any{"name": in.Name, "op": in.Op, "updated": true}
			if inUse != nil {
				resp["inUse"] = inUse
			}
			return resp, nil
		}),
	}
}
