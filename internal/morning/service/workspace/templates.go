package workspace

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"io/fs"
	"path"
	"strings"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/workspace/table"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

func invalidTemplateError(name string, err error) error {
	if failure := business(err); failure != nil {
		copied := *failure
		copied.Message = "Invalid template: " + name + ": " + copied.Message
		return &copied
	}
	return errors.Wrap(err, "Invalid template: "+name)
}

func templateDefinition(raw jsontext.Value, nodes map[string]model.WorkspaceNode) (jsontext.Value, jsontext.Value, error) {
	members, err := closedObject(raw, "name fields", "indexes fullText initialView")
	if err != nil {
		return nil, nil, err
	}
	initial := members["initialView"]
	delete(members, "initialView")
	var fields []map[string]jsontext.Value
	if err := decode(members["fields"], &fields); err != nil {
		return nil, nil, err
	}
	for _, field := range fields {
		var config map[string]jsontext.Value
		var kind string
		if field["config"].Kind() != '{' || decode(field["kind"], &kind) != nil || kind != "relation" {
			continue
		}
		if err := decode(field["config"], &config); err != nil {
			return nil, nil, err
		}
		var target map[string]jsontext.Value
		if config["table"].Kind() != '{' {
			continue
		}
		if err := decode(config["table"], &target); err != nil {
			return nil, nil, err
		}
		if target["template"] == nil {
			continue
		}
		var sibling string
		if len(target) != 1 || decode(target["template"], &sibling) != nil || nodes[sibling].ID == "" {
			return nil, nil, invalid("Expected a declared sibling table template")
		}
		config["table"], err = json.Marshal(nodes[sibling].ID)
		if err != nil {
			return nil, nil, err
		}
		field["config"], err = json.Marshal(config)
		if err != nil {
			return nil, nil, err
		}
	}
	members["fields"], err = json.Marshal(fields)
	if err != nil {
		return nil, nil, err
	}
	definition, err := json.Marshal(members)
	return definition, initial, err
}

// InstallTemplates creates only missing business tables and atomically publishes installed code.
// Existing definitions and rows are never updated by package installation.
func (s *Service) InstallTemplates(ctx context.Context, target model.WorkspaceTarget, templates map[string]jsontext.Value, validateBound bool, lookup func(*db.WorkspaceTx, base.WorkspaceNodeID) (map[string]base.WorkspaceNodeID, error), publish func(*db.WorkspaceTx, base.WorkspaceNodeID, map[string]model.WorkspaceNode) error) error {
	if target.Ref == nil {
		if _, err := model.WorkspacePath(target.Path); err != nil {
			return err
		}
		if target.Path == "/" {
			return model.WorkspaceFailure("invalid_field", "Package templates require a package directory")
		}
	}
	for name := range templates {
		if !fs.ValidPath(name) || path.Ext(name) != ".data" {
			return model.WorkspaceFailure("invalid_field", "Template must end in .data")
		}
	}
	return s.store.WorkspaceWrite(ctx, func(w *db.WorkspaceTx) error {
		ensureDir := func(p string) error {
			if p == "/" {
				return nil
			}
			var current strings.Builder
			for part := range strings.SplitSeq(strings.TrimPrefix(p, "/"), "/") {
				current.WriteString("/" + part)
				node, err := w.Node(model.WorkspaceTarget{Path: current.String()})
				if err != nil {
					if b := business(err); b == nil || b.Code != "not_found" {
						return err
					}
					if _, err = w.CreateNode(current.String(), "directory", ""); err != nil {
						return err
					}
				} else if node.Kind != "directory" {
					return model.WorkspaceFailure("invalid_field", "Template parent must be a directory")
				}
			}
			return nil
		}
		if target.Ref == nil {
			if err := ensureDir(path.Dir(target.Path)); err != nil {
				return err
			}
			if _, err := w.CreateNode(target.Path, "directory", ""); err != nil {
				return err
			}
		}
		pool, err := w.Node(target)
		if err != nil {
			return err
		}
		if pool.Kind != "directory" {
			return model.WorkspaceFailure("invalid_field", "Template parent must be a directory")
		}
		root, err := w.Path(pool)
		if err != nil {
			return err
		}
		fixed, err := lookup(w, pool.ID)
		if err != nil {
			return err
		}
		nodes := make(map[string]model.WorkspaceNode, len(templates))
		created := make(map[string]jsontext.Value)
		type retainedTemplate struct {
			snapshot *table.Snapshot
			initial  jsontext.Value
		}
		var retained []retainedTemplate
		for name := range templates {
			if id, ok := fixed[name]; ok {
				nodes[name] = model.WorkspaceNode{ID: id, Kind: "table"}
				continue
			}
			p := root + "/" + name
			_, err := w.Node(model.WorkspaceTarget{Path: p})
			if err == nil {
				return errors.ErrConflict.New("Template target already exists: " + p)
			}
			if b := business(err); b == nil || b.Code != "not_found" {
				return err
			}
			if err := ensureDir(path.Dir(p)); err != nil {
				return err
			}
			nodes[name], err = w.CreateNode(p, "table", "")
			if err != nil {
				return err
			}
			created[name] = nil
		}
		for name, raw := range templates {
			if _, bound := fixed[name]; bound && !validateBound {
				continue
			}
			definition, initial, err := templateDefinition(raw, nodes)
			if err != nil {
				return invalidTemplateError(name, err)
			}
			snap, err := table.Create(root+"/"+name, definition, w)
			if err != nil {
				return invalidTemplateError(name, err)
			}
			if _, fresh := created[name]; !fresh {
				if initial != nil {
					retained = append(retained, retainedTemplate{snap, initial})
				}
				continue
			}
			stored, err := sqltype.EncodeJSON(snap.Definition())
			if err != nil {
				return err
			}
			if err = w.CreateDefinition(model.WorkspaceDefinition{NodeID: nodes[name].ID, Revision: 1, Definition: stored}); err != nil {
				return err
			}
			created[name] = initial
		}
		for name, initial := range created {
			if _, err := initializeTableView(w, nodes[name].ID, initial); err != nil {
				return err
			}
		}
		for _, entry := range retained {
			if _, err := initialTableView(transactionTables(w), &writeTable{Snapshot: entry.snapshot}, entry.initial); err != nil {
				return err
			}
		}
		return publish(w, pool.ID, nodes)
	})
}
