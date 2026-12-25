package table

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"strings"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/uri"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/mediaref"
)

// Nodes resolves a Library node by its current path or by identity alone.
type Nodes interface {
	Node(model.WorkspaceTarget) (model.WorkspaceNode, error)
}

// Targets resolves existing nodes, rows, files, and canonical frozen identity URIs inside the writing transaction.
type Targets interface {
	Nodes
	RowExists(base.WorkspaceNodeID, base.WorkspaceRowID) (bool, error)
	FileExists(base.FileID) (bool, error)
	ResolveIdentityURI(canonicalURI string) (resolvedURI string, allowed bool, err error)
}

func invalidRef(at jsontext.Pointer) *model.TableDiagnostic {
	return diagnostic("invalid_reference", "Expected a reference to the configured target", at)
}

func stringOf(raw jsontext.Value) (string, bool) {
	var text string
	if raw.Kind() != '"' || json.Unmarshal(raw, &text) != nil {
		return "", false
	}
	return text, true
}

// RowID decodes an exact row locator.
func RowID(raw jsontext.Value, at jsontext.Pointer) (base.WorkspaceRowID, error) {
	text, _ := stringOf(raw)
	id := base.WorkspaceRowID(text)
	if id.Validate() != nil {
		return "", invalidRef(at)
	}
	return id, nil
}

// NativeReferenceParts validates a native reference URI and returns its once-decoded segments.
func NativeReferenceParts(format, text string) ([]string, bool) {
	switch format {
	case "file-ref":
		id, err := uri.ParseFileURI(text)
		if err == nil {
			return []string{string(id)}, true
		}
	case "row-ref":
		ref, err := uri.ParseRowURI(text)
		if err == nil {
			return []string{string(ref.NodeID), "rows", string(ref.RowID)}, true
		}
	case "identity-ref":
		ref, err := uri.ParseIdentityURI(text)
		if err == nil {
			segment := "contacts"
			if ref.Kind == model.IdentityKindGroup {
				segment = "groups"
			}
			return []string{ref.ChannelID, segment, ref.SourceID}, true
		}
	case "session-ref":
		ref, err := uri.ParseSessionURI(text)
		if err == nil {
			return []string{ref.ChannelID, "sessions", ref.SessionID}, true
		}
	case "message-ref":
		ref, err := uri.ParseMessageURI(text)
		if err == nil {
			return []string{ref.ChannelID, "sessions", ref.SessionID, "messages", ref.MessageID}, true
		}
	}
	return nil, false
}

// ResolveTableRef checks a current path, node ID or accepted binding. The admission path is never consulted for lookup.
func ResolveTableRef(raw jsontext.Value, nodes Nodes, at jsontext.Pointer) (base.WorkspaceNodeID, error) {
	target, err := parseNode(raw, true, at)
	if err != nil {
		return "", err
	}
	return nodeID(nodes, target, true, at)
}

func parseNode(raw jsontext.Value, table bool, at jsontext.Pointer) (model.WorkspaceTarget, error) {
	var target model.WorkspaceTarget
	var id base.WorkspaceNodeID
	if table && raw.Kind() == '{' {
		var binding struct {
			ID   base.WorkspaceNodeID `json:"nodeID"`
			Path string               `json:"admissionPath"`
		}
		if closed(raw, &binding, at) != nil {
			return target, invalidRef(at)
		}
		if _, invalid := model.WorkspacePath(binding.Path); invalid != nil {
			return target, invalidRef(at)
		}
		id = binding.ID
	} else {
		text, ok := stringOf(raw)
		if !ok {
			return target, invalidRef(at)
		}
		if strings.HasPrefix(text, "/") {
			if _, err := model.WorkspacePath(text); err != nil {
				return target, invalidRef(at)
			}
			target.Path = text
			return target, nil
		}
		if !table && strings.Contains(text, ":") {
			p, ok := NativeReferenceParts("file-ref", text)
			if !ok {
				return target, invalidRef(at)
			}
			text = p[0]
		}
		id = base.WorkspaceNodeID(text)
	}
	if id.Validate() != nil {
		return target, invalidRef(at)
	}
	target.Ref = &model.WorkspaceBinding{NodeID: id}
	return target, nil
}

func nodeID(nodes Nodes, target model.WorkspaceTarget, table bool, at jsontext.Pointer) (base.WorkspaceNodeID, error) {
	if nodes == nil {
		return "", errors.New("workspace table: node lookup required")
	}
	node, err := nodes.Node(target)
	if err != nil {
		if d, ok := errors.AsType[*model.WorkspaceError](err); ok && d.Code == "not_found" {
			return "", diagnostic("not_found", "Library target no longer exists", at)
		}
		return "", err
	}
	if table && node.Kind != "table" {
		return "", invalidRef(at)
	}
	return node.ID, nil
}

func (f field) reference(raw jsontext.Value, targets Targets, at jsontext.Pointer) (string, error) {
	text, _ := stringOf(raw)
	switch f.Kind {
	case "file":
		target, err := parseNode(raw, false, at)
		if err != nil {
			return "", err
		}
		id, err := nodeID(targets, target, false, at)
		return string(id), err
	case "relation":
		id := base.WorkspaceRowID(text)
		if parts, ok := NativeReferenceParts("row-ref", text); ok && parts[0] == string(f.Config.Table) {
			id = base.WorkspaceRowID(parts[2])
		} else if id.Validate() != nil {
			return "", invalidRef(at)
		}
		if targets == nil {
			return "", errors.New("workspace table: row lookup required")
		}
		found, err := targets.RowExists(f.Config.Table, id)
		if err != nil {
			return "", err
		}
		if !found {
			return "", diagnostic("not_found", "Referenced row no longer exists", at)
		}
		return string(id), nil
	case "identity":
		if _, ok := stringOf(raw); !ok {
			return "", invalidRef(at)
		}
		canonical, ref, err := uri.NormalizeIdentityURI(text)
		if err != nil {
			return "", invalidRef(at)
		}
		chID := base.ChannelID(ref.ChannelID)
		if chID.Validate() != nil {
			return "", invalidRef(at)
		}
		if targets == nil {
			return "", errors.New("workspace table: identity channel lookup required")
		}
		resolved, allowed, err := targets.ResolveIdentityURI(canonical)
		if err != nil {
			return "", err
		}
		if !allowed {
			return "", diagnostic("not_found", "Referenced identity channel does not exist or does not support identities", at)
		}
		return resolved, nil
	case "message":
		if _, ok := stringOf(raw); !ok {
			return "", invalidRef(at)
		}
		ref, err := uri.ParseMessageURI(text)
		if err != nil {
			return "", invalidRef(at)
		}
		return uri.FormatMessageURI(ref.ChannelID, ref.SessionID, ref.MessageID), nil
	case "session":
		if _, ok := stringOf(raw); !ok {
			return "", invalidRef(at)
		}
		ref, err := uri.ParseSessionURI(text)
		if err != nil {
			return "", invalidRef(at)
		}
		return uri.FormatSessionURI(ref.ChannelID, ref.SessionID), nil
	case "attachment":
		if _, ok := stringOf(raw); !ok {
			return "", invalidRef(at)
		}
		id, ok := parseAttachmentFileID(text)
		if !ok {
			return "", invalidRef(at)
		}
		if targets == nil {
			return "", errors.New("workspace table: file lookup required")
		}
		found, err := targets.FileExists(id)
		if err != nil {
			return "", err
		}
		if !found {
			return "", diagnostic("not_found", "Referenced attachment file does not exist", at)
		}
		return string(id), nil
	}
	return "", invalidRef(at)
}

func parseAttachmentFileID(text string) (base.FileID, bool) {
	if strings.HasPrefix(strings.ToLower(text), "media://") {
		ref, err := mediaref.Parse(text)
		if err != nil {
			return "", false
		}
		id := base.FileID(ref.FileID)
		if id.Validate() != nil {
			return "", false
		}
		return id, true
	}
	id := base.FileID(text)
	if id.Validate() != nil {
		return "", false
	}
	return id, true
}
