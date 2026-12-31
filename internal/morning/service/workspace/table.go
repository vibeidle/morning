package workspace

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/workspace/table"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

func createTable(tx *db.WorkspaceTx, location, description string, definition, initial jsontext.Value) (model.WorkspaceWriteItem, error) {
	item := model.WorkspaceWriteItem{Action: "createTable", Path: location, Status: "failed"}
	if err := tx.EnsureParentDirectories(location); err != nil {
		return item, err
	}
	node, err := tx.CreateNode(location, "table", "")
	if err != nil {
		return item, err
	}
	if description != "" {
		if err := tx.UpdateNodeMeta(node.ID, description, node.Tags); err != nil {
			return item, err
		}
	}
	snap, err := table.Create(location, definition, tx)
	if err != nil {
		return item, err
	}
	stored, err := sqltype.EncodeJSON(snap.Definition())
	if err != nil {
		return item, err
	}
	d := model.WorkspaceDefinition{NodeID: node.ID, Revision: 1, Definition: stored}
	view, err := InitializeTable(tx, d, initial)
	if err != nil {
		return item, err
	}
	item.Status, item.NodeID, item.DefinitionETag, item.DefaultViewID, item.DefaultViewETag = "applied", node.ID, d.ETag(), view.ID, view.ETag()
	return item, nil
}

func (s *Service) CreateTable(ctx context.Context, raw jsontext.Value, header string) (model.WorkspaceWriteResult, error) {
	var zero model.WorkspaceWriteResult
	actor, err := authorizeWrite(ctx)
	if err != nil {
		return zero, err
	}
	if vs := model.ViewScopeFromContext(ctx); vs != nil && !vs.CanWriteWorkspace() {
		return zero, errors.ErrPermissionDenied.New("View scope does not permit creating tables")
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	members, err := closedMembers(raw, "path", "name description fields indexes fullText recordPage initialView requestID", "invalid_config")
	if err != nil {
		return zero, err
	}
	var location, body, description string
	if err = decode(members["path"], &location); err != nil {
		return zero, err
	}
	delete(members, "path")
	if v := members["description"]; v != nil {
		if err = decode(v, &description); err != nil {
			return zero, err
		}
		description, err = NormalizeNodeDescription(description)
		if err != nil {
			return zero, err
		}
		delete(members, "description")
	}
	if v := members["requestID"]; v != nil {
		if err = decode(v, &body); err != nil {
			return zero, err
		}
		delete(members, "requestID")
	}
	initial := members["initialView"]
	delete(members, "initialView")
	if _, given := members["fields"]; !given {
		members["fields"] = jsontext.Value(`[{"name":"Name","kind":"text","primary":true}]`)
	}
	definition, err := json.Marshal(members)
	if err != nil {
		return zero, err
	}
	request, err := EffectiveRequestID(ctx, body, header)
	if err != nil {
		return zero, err
	}
	expiry, err := expiration(request)
	if err != nil {
		return zero, err
	}
	return s.commitReceipt(ctx, model.WorkspaceReceipt{Principal: actor.Principal, RequestID: request, Operation: "createTable", ExpiresAt: expiry}, func() (string, error) { return digest([]any{location, description, definition, initial}) }, []model.WorkspaceWriteItem{{Action: "createTable", Path: location, Status: "not_executed"}}, func(tx *db.WorkspaceTx, r *model.WorkspaceWriteResult) error {
		item, err := createTable(tx, location, description, definition, initial)
		r.Items[0] = item
		return err
	})
}

func readTable(tx *db.WorkspaceTx, node model.WorkspaceNode) (model.TableRead, error) {
	var out model.TableRead
	u := transactionTables(tx)
	current, err := u.load(node.ID)
	if err != nil {
		return out, err
	}
	p, err := tx.Path(node)
	if err != nil {
		return out, err
	}
	d := current.Definition()
	autoRows, err := tx.TableAutoIndexes(node.ID)
	if err != nil {
		return out, err
	}
	var autoIndexes []model.TableAutoIndex
	if len(autoRows) > 0 {
		autoIndexes = make([]model.TableAutoIndex, len(autoRows))
		for i, item := range autoRows {
			autoIndexes[i] = model.TableAutoIndex{
				Name:       item.Name,
				FieldID:    item.FieldID,
				Priority:   item.Priority,
				LastUsedAt: item.LastUsedAt,
			}
		}
	}
	out = model.TableRead{
		ID:             node.ID,
		Path:           p,
		Name:           node.Name,
		Description:    node.Description,
		Fields:         current.Fields(),
		Indexes:        d.Indexes,
		FullText:       d.FullText,
		RecordPage:     d.RecordPage,
		AutoIndexes:    autoIndexes,
		DefinitionETag: current.ETag(),
		OptionsRev:     current.definition.OptionsRevision,
		TableETag:      db.WorkspaceETag(node),
	}
	for _, field := range d.Fields {
		if field.Primary {
			out.Primary = new(field.ID)
			break
		}
	}
	out.Views, err = viewSummaries(u, current)
	if err != nil {
		return out, err
	}
	for _, view := range out.Views {
		if view.IsDefault {
			stored, err := tx.TableView(node.ID, view.ID)
			if err != nil {
				return out, err
			}
			out.DefaultView, err = viewRead(u, current, stored)
			return out, err
		}
	}
	return out, invalid("Table has no default view")
}

func (s *Service) ReadTable(ctx context.Context, target jsontext.Value) (model.TableRead, error) {
	var out model.TableRead
	principal, err := authorizeRead(ctx)
	if err != nil {
		return out, err
	}
	err = s.store.WorkspaceSnapshot(ctx, func(tx *db.WorkspaceTx) error {
		id, err := table.ResolveTableRef(target, tx, "/table")
		if err != nil {
			return err
		}
		if vs := model.ViewScopeFromContext(ctx); vs != nil && !vs.CanReadTable(id) {
			return model.BindingRequiredError(id)
		}
		node, err := tx.Node(model.WorkspaceTarget{Ref: &model.WorkspaceBinding{NodeID: id}})
		if err != nil {
			return err
		}
		out, err = readTable(tx, node)
		return err
	})
	if err == nil && out.Description != "" {
		out.Description = redactChannelText(s.redactionKey, principal, out.Description)
	}
	return out, err
}

func (s *Service) Read(ctx context.Context, target model.WorkspaceTarget) (model.WorkspaceNodeView, error) {
	var out model.WorkspaceNodeView
	principal, err := authorizeRead(ctx)
	if err != nil {
		return out, err
	}
	err = s.store.WorkspaceSnapshot(ctx, func(tx *db.WorkspaceTx) error {
		node, err := tx.Node(target)
		if err != nil {
			return err
		}
		if vs := model.ViewScopeFromContext(ctx); vs != nil {
			switch node.Kind {
			case "table":
				if !vs.CanReadTable(node.ID) {
					return model.BindingRequiredError(node.ID)
				}
			case "document":
				if !vs.CanReadDocuments() {
					return errors.ErrPermissionDenied.New("Workspace document is outside the view scope")
				}
			case "directory":
				isOwnPool := vs.PackageRow != nil && vs.PackageRow.PoolNodeID != "" && node.ID == vs.PackageRow.PoolNodeID
				if vs.Kind != model.ViewScopeKindPlugin || (!vs.CanReadDocuments() && !isOwnPool) {
					return errors.ErrPermissionDenied.New("Workspace node is outside the view scope")
				}
			default:
				return errors.ErrPermissionDenied.New("Workspace node is outside the view scope")
			}
		}
		view, spans, err := presentNodeWithResolver(newLinkResolver(tx), node)
		if err != nil {
			return err
		}
		if node.Kind == "table" {
			definition, err := readTable(tx, node)
			if err != nil {
				return err
			}
			view.Definition = &definition
			if counts, cErr := tx.WorkspaceNodeItemCounts(nil, []base.WorkspaceNodeID{node.ID}); cErr == nil {
				view.ItemCount = new(counts[node.ID])
			}
		} else if node.Kind == "directory" {
			if counts, cErr := tx.WorkspaceNodeItemCounts([]base.WorkspaceNodeID{node.ID}, nil); cErr == nil {
				view.ItemCount = new(counts[node.ID])
			}
		} else if node.Kind == "document" || node.Kind == "dashboard" {
			view.SizeBytes = new(int64(len(node.Content)))
			if node.Kind == "document" {
				set := newRefSet()
				set.AddLinks(view.Links)
				set.AddURIs(extractBareMorningURIsWithSpans(node.Content, spans))
				if indexed, idxErr := tx.WorkspaceDocumentIdentityRefURIs(node.ID); idxErr == nil && len(indexed) > 0 {
					set.AddURIs(indexed)
				}
				if !set.empty() {
					p := s.projection(transactionTables(tx), principal)
					view.Refs, err = p.Resolve(set)
					if err != nil {
						return err
					}
				}
			}
		}
		out = view
		return nil
	})
	if err == nil {
		s.redactNodeView(principal, &out)
	}
	return out, err
}
