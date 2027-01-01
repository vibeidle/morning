package tool

import (
	"context"
	"encoding/json/jsontext"
	"strings"
	"time"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

// ToolResources provides domain operations for configuration templates and their named instances.
type ToolResources interface {
	Templates() []agenttool.ToolDefinition
	Tools(context.Context, model.Page) ([]model.ToolResource, error)
	Tool(context.Context, base.ToolID) (model.ToolResource, error)
	CreateTool(context.Context, *model.Tool) error
	UpdateTool(context.Context, base.ToolID, *string, *string, *jsontext.Value) (model.Tool, error)
	DeleteTool(context.Context, base.ToolID) error
}

// HTTPToolEntries provides template discovery and configured-tool CRUD; built-in tools are selected directly without copying.
func HTTPToolEntries(accounts Accounts, resources ToolResources) []agenttool.Entry {
	return []agenttool.Entry{
		entry(accounts, builtin("httptool.list", "List configured tools", "kind tools (default) pages built-in and configured executable tools by ID without config; with toolID read one tool's full configuration and call schema (credentialRef only names a deployment secret). kind templates lists configurable templates; with template, read its configSchema before httptool.save.", true, true, 15, object(`"kind":`+enum("tools", "templates")+`,"toolID":{"type":"string"},"template":{"type":"string"},`+page), "http", "api", "template", "integration", "endpoint"), func(ctx context.Context, a Access, in resourceInput) (any, error) {
			if in.Kind == "templates" {
				if in.ToolID != "" || in.Cursor != "" {
					return nil, agenttool.ArgumentFailure("templates takes an optional template only")
				}
				out := []toolTemplateView{}
				for _, d := range resources.Templates() {
					if in.Template == "" {
						out = append(out, toolTemplateView{ID: d.ID, Name: d.Name, Description: d.Description})
					} else if d.ID == in.Template {
						return toolTemplateView{ID: d.ID, Name: d.Name, Description: d.Description, ConfigSchema: d.ConfigSchema}, nil
					}
				}
				if in.Template != "" {
					return nil, errors.ErrNotFound
				}
				return out, nil
			}
			if in.Kind != "" && in.Kind != "tools" {
				return nil, invalidOp(in.Kind)
			}
			if in.Template != "" {
				return nil, agenttool.ArgumentFailure("template applies to kind templates")
			}
			if in.ToolID != "" {
				if a.ExcludeExternalMCP && strings.HasPrefix(string(in.ToolID), "mcp.") {
					return nil, errors.ErrNotFound
				}
				row, err := resources.Tool(ctx, in.ToolID)
				return resourceOutput(row), err
			}
			rows, pagination, err := discoveryList("resources", in.Cursor, "", in.Limit, func(page model.Page) ([]model.ToolResource, error) {
				return listVisibleToolResources(ctx, resources, page, a.ExcludeExternalMCP)
			}, func(v model.ToolResource) string { return string(v.Tool.ID) })
			out := []resourceView{}
			for _, row := range rows {
				value := resourceOutput(row)
				value.Config = nil
				value.InputSchema = nil
				out = append(out, value)
			}
			return map[string]any{"items": out, "pagination": pagination}, err
		}),
		withAtomicLock(entry(accounts, builtin("httptool.save", "Save configured tool", "op create saves a new instance of template with config matching its configSchema; toolID is a globally unique semantic name that cannot take a built-in name, and the tool is not added to the current Run. op update replaces only supplied fields (config in full) without changing ID, template or started Runs. op delete removes the configured instance; later callers that reference it fail.", false, true, 15, object(`"op":`+enum("create", "update", "delete")+`,"toolID":{"type":"string"},"template":{"type":"string"},"name":{"type":"string","minLength":1},"description":{"type":"string"},"config":{"type":"object"}`, "op", "toolID"), "http", "api", "create", "integration", "configure"), func(ctx context.Context, _ Access, in resourceInput) (any, error) {
			fields := in.Name != nil || in.Description != nil || in.Config != nil
			switch in.Op {
			case "create":
				if in.Template == "" || in.Config == nil {
					return nil, agenttool.ArgumentFailure("create needs template and config")
				}
				config, err := sqltype.ParseJSON(*in.Config)
				if err != nil {
					return nil, err
				}
				row := model.Tool{ID: in.ToolID, Template: in.Template, Config: config}
				if in.Name != nil {
					row.Name = *in.Name
				}
				if in.Description != nil {
					row.Description = *in.Description
				}
				if err := resources.CreateTool(ctx, &row); err != nil {
					return nil, err
				}
				value, err := resources.Tool(ctx, row.ID)
				return resourceOutput(value), err
			case "update":
				if in.Template != "" || !fields {
					return nil, agenttool.ArgumentFailure("update needs name, description or config and cannot change template")
				}
				row, err := resources.UpdateTool(ctx, in.ToolID, in.Name, in.Description, in.Config)
				if err != nil {
					return nil, err
				}
				value, err := resources.Tool(ctx, row.ID)
				return resourceOutput(value), err
			case "delete":
				if in.Template != "" || fields {
					return nil, agenttool.ArgumentFailure("delete takes toolID only")
				}
				return map[string]any{"toolID": in.ToolID, "deleted": true}, resources.DeleteTool(ctx, in.ToolID)
			}
			return nil, invalidOp(in.Op)
		}), resources, "create", "update", "delete"),
	}
}

func listVisibleToolResources(ctx context.Context, resources ToolResources, page model.Page, excludeExternalMCP bool) ([]model.ToolResource, error) {
	if !excludeExternalMCP {
		return resources.Tools(ctx, page)
	}
	limit, err := page.PageSize()
	if err != nil {
		return nil, err
	}
	batchSize := max(limit, 20)
	if page.Before != "" {
		before := page.Before
		kept := []model.ToolResource{}
		for len(kept) < limit {
			batch, err := resources.Tools(ctx, model.Page{Before: before, Limit: batchSize})
			if err != nil {
				return nil, err
			}
			if len(batch) == 0 {
				break
			}
			visible := make([]model.ToolResource, 0, len(batch))
			for _, row := range batch {
				if !strings.HasPrefix(string(row.Tool.ID), "mcp.") {
					visible = append(visible, row)
				}
			}
			kept = append(visible, kept...)
			if len(batch) < batchSize {
				break
			}
			before = string(batch[0].Tool.ID)
		}
		return kept[max(0, len(kept)-limit):], nil
	}
	after := page.After
	kept := make([]model.ToolResource, 0, limit)
	for len(kept) < limit {
		batch, err := resources.Tools(ctx, model.Page{After: after, Limit: batchSize})
		if err != nil {
			return nil, err
		}
		if len(batch) == 0 {
			break
		}
		for _, row := range batch {
			if !strings.HasPrefix(string(row.Tool.ID), "mcp.") {
				kept = append(kept, row)
				if len(kept) == limit {
					return kept, nil
				}
			}
		}
		if len(batch) < batchSize {
			break
		}
		after = string(batch[len(batch)-1].Tool.ID)
	}
	return kept, nil
}

type resourceInput struct {
	// ToolID is the globally unique semantic instance ID.
	ToolID base.ToolID `json:"toolID"`
	// Template is the registered template ID.
	Template string `json:"template"`
	// Name is the display name, preserved when omitted.
	Name *string `json:"name"`
	// Description describes the purpose; empty clears it.
	Description *string `json:"description"`
	// Config is the complete configuration, whose structure the template validates.
	Config *jsontext.Value `json:"config"`
	// Op selects the httptool.save action.
	Op string `json:"op"`
	// Kind selects tools or templates in httptool.list.
	Kind string `json:"kind"`
	// Cursor continues a tool page.
	Cursor string `json:"cursor"`
	// Limit is the page size; zero uses the default.
	Limit int `json:"limit"`
}

type toolTemplateView struct {
	// ID is the template's semantic name.
	ID string `json:"id"`
	// Name is the display name.
	Name string `json:"name"`
	// Description describes the template's purpose.
	Description string `json:"description"`
	// ConfigSchema is the configuration schema, omitted in summary lists.
	ConfigSchema jsontext.Value `json:"configSchema,omitempty"`
}

type resourceView struct {
	// Builtin marks an immutable built-in tool.
	Builtin bool `json:"builtin"`
	// InputSchema is the runtime argument schema, omitted in the catalog.
	InputSchema jsontext.Value `json:"inputSchema,omitempty"`
	// ReadOnly indicates read-only behavior.
	ReadOnly bool `json:"readOnly"`
	// ManagementOnly restricts availability to management entry points.
	ManagementOnly bool `json:"managementOnly"`
	// ID is the global semantic instance ID.
	ID base.ToolID `json:"id"`
	// Template is the implementation template.
	Template string `json:"template"`
	// Name is the display name.
	Name string `json:"name"`
	// Description describes the purpose.
	Description string `json:"description"`
	// Config is the concrete configuration; catalog queries do not load it into model context.
	Config jsontext.Value `json:"config,omitempty"`
	// UpdatedAt is the last update time in the service TZ.
	UpdatedAt time.Time `json:"updatedAt,omitzero"`
}

func resourceOutput(v model.ToolResource) resourceView {
	row := v.Tool
	config := row.Config.Bytes()
	if v.Builtin {
		config = jsontext.Value(`{}`)
	}
	return resourceView{ID: row.ID, Template: row.Template, Name: row.Name, Description: row.Description, Config: config, UpdatedAt: row.UpdatedAt.Local(), Builtin: v.Builtin, InputSchema: v.InputSchema, ReadOnly: v.ReadOnly, ManagementOnly: v.ManagementOnly}
}
