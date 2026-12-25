package tool

import (
	"context"
	"encoding/json/jsontext"
	"time"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	base "github.com/vibeidle/morning/internal/base/model"
	objstore "github.com/vibeidle/morning/internal/base/storage"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

// Storages manages file storage backends; returned credential fields are redacted by the service.
type Storages interface {
	List(context.Context) ([]model.StorageInfo, error)
	Get(context.Context, string) (model.StorageInfo, error)
	Create(context.Context, string, model.StorageInput) (model.StorageInfo, error)
	Update(context.Context, string, model.StorageInput) (model.StorageInfo, error)
	Delete(context.Context, string) error
	Test(context.Context, string) (model.StorageTest, error)
	Settings(context.Context) (model.StorageSettings, error)
	UpdateSettings(context.Context, *string) (model.StorageSettings, error)
}

type storageInput struct {
	Op           string         `json:"op"`
	StorageID    string         `json:"storageID"`
	Type         string         `json:"type"`
	Name         string         `json:"name"`
	PublicDomain string         `json:"publicDomain"`
	Config       jsontext.Value `json:"config,omitzero"`
}

type storageView struct {
	ID           string             `json:"id"`
	Type         string             `json:"type"`
	Name         string             `json:"name"`
	PublicDomain string             `json:"publicDomain,omitempty"`
	Config       map[string]any     `json:"config"`
	Source       string             `json:"source,omitempty"`
	Active       bool               `json:"active"`
	Files        int64              `json:"files"`
	Bytes        int64              `json:"bytes"`
	Test         *model.StorageTest `json:"test,omitempty"`
}

func storageValue(v model.StorageInfo) storageView {
	return storageView{ID: v.Storage.ID, Type: v.Storage.Type, Name: v.Storage.Name, PublicDomain: v.Storage.PublicDomain, Config: v.Config, Source: v.Storage.Source, Active: v.Active, Files: v.Files, Bytes: v.Bytes, Test: v.Test}
}

// storageConfig decodes a configuration object with the HTTP decoder, keeping numbers exact.
func storageConfig(raw jsontext.Value) (map[string]any, error) {
	out, err := objstore.DecodeConfig(raw)
	if err != nil {
		return nil, agenttool.ArgumentFailure(errors.Describe(err).Detail)
	}
	return out, nil
}

// StorageEntries exposes file storage backends and the active write target.
func StorageEntries(accounts Accounts, storages Storages) []agenttool.Entry {
	return []agenttool.Entry{
		entry(accounts, builtin("storage.list", "List file storages", "List file storage backends (local, s3, oss, cos, qiniu) with redacted config, file counts, bytes, last test result and which one receives new files; with storageID read one.", true, true, 15, object(`"storageID":{"type":"string"}`), "s3", "oss", "bucket", "files", "backend", "upload"), func(ctx context.Context, _ Access, in storageInput) (any, error) {
			if in.StorageID != "" {
				row, err := storages.Get(ctx, in.StorageID)
				return storageValue(row), err
			}
			rows, err := storages.List(ctx)
			if err != nil {
				return nil, err
			}
			settings, err := storages.Settings(ctx)
			if err != nil {
				return nil, err
			}
			items := make([]storageView, 0, len(rows))
			for _, row := range rows {
				items = append(items, storageValue(row))
			}
			return map[string]any{"items": items, "activeStorageID": settings.ActiveStorageID}, nil
		}),
		entry(accounts, builtin("storage.manage", "Manage file storage", "op create adds storageID with type, name, publicDomain and config (credentials included; never echoed back); op update replaces type, name, publicDomain and config in full, where redacted values keep their saved secret; op test uploads, reads and deletes a probe object; op set_default makes storageID the target for new files; op delete removes an unused backend. Existing files never move.", false, true, 30, object(`"op":`+enum("create", "update", "test", "set_default", "delete")+`,"storageID":{"type":"string"},"type":`+enum("local", "s3", "oss", "cos", "qiniu")+`,"name":{"type":"string"},"publicDomain":{"type":"string"},"config":{"type":"object"}`, "op", "storageID"), "s3", "bucket", "default", "test", "configure"), func(ctx context.Context, _ Access, in storageInput) (any, error) {
			fields := in.Type != "" || in.Name != "" || in.PublicDomain != "" || len(in.Config) > 0
			switch in.Op {
			case "create", "update":
				if in.Type == "" || len(in.Config) == 0 {
					return nil, agenttool.ArgumentFailure(in.Op + " needs type and config")
				}
				config, err := storageConfig(in.Config)
				if err != nil {
					return nil, err
				}
				input := model.StorageInput{Type: in.Type, Name: in.Name, PublicDomain: in.PublicDomain, Config: config}
				var row model.StorageInfo
				if in.Op == "create" {
					row, err = storages.Create(ctx, in.StorageID, input)
				} else {
					row, err = storages.Update(ctx, in.StorageID, input)
				}
				return storageValue(row), err
			case "test", "set_default", "delete":
				if fields {
					return nil, agenttool.ArgumentFailure(in.Op + " takes storageID only")
				}
			default:
				return nil, invalidOp(in.Op)
			}
			switch in.Op {
			case "test":
				return storages.Test(ctx, in.StorageID)
			case "set_default":
				return storages.UpdateSettings(ctx, &in.StorageID)
			}
			return map[string]any{"storageID": in.StorageID, "deleted": true}, storages.Delete(ctx, in.StorageID)
		}),
	}
}

// APIKeys manages instance credentials; raw keys never enter model context.
type APIKeys interface {
	Get(context.Context, base.APIKeyID) (*model.APIKey, error)
	List(context.Context, model.Page, map[string]any) ([]*model.APIKey, int64, error)
	Create(context.Context, *model.APIKey) (*model.APIKey, error)
	Update(context.Context, *model.APIKey) (*model.APIKey, error)
	Delete(context.Context, base.APIKeyID) error
	UpdateKey(context.Context, base.APIKeyID, string) (*model.APIKey, error)
}

type apiKeyInput struct {
	Op                  string                    `json:"op"`
	KeyID               base.APIKeyID             `json:"keyID"`
	Name                *string                   `json:"name"`
	Status              *int                      `json:"status"`
	Admin               *bool                     `json:"admin"`
	ChannelPermissions  *[]base.ChannelPermission `json:"channelPermissions"`
	AllChannels         *bool                     `json:"allChannels"`
	AllChannelsReadOnly *bool                     `json:"allChannelsReadOnly"`
	ChannelAccess       *bool                     `json:"channelAccess"`
	MorningAccess       *bool                     `json:"morningAccess"`
	WorkspaceRead       *bool                     `json:"workspaceRead"`
	Cursor              string                    `json:"cursor"`
	Limit               int                       `json:"limit"`
}

// apiKeyView is a credential without its raw key; only a short prefix identifies it.
type apiKeyView struct {
	ID                  base.APIKeyID            `json:"id"`
	Prefix              string                   `json:"prefix"`
	Name                string                   `json:"name"`
	Status              int                      `json:"status"`
	Admin               bool                     `json:"admin"`
	ReadOnly            bool                     `json:"readOnly"`
	ChannelPermissions  []base.ChannelPermission `json:"channelPermissions"`
	AllChannels         bool                     `json:"allChannels"`
	AllChannelsReadOnly bool                     `json:"allChannelsReadOnly"`
	ChannelAccess       bool                     `json:"channelAccess"`
	MorningAccess       bool                     `json:"morningAccess"`
	WorkspaceRead       bool                     `json:"workspaceRead"`
	LastUsedAt          *time.Time               `json:"lastUsedAt,omitempty"`
	Note                string                   `json:"note,omitempty"`
}

func apiKeyValue(k *model.APIKey) (apiKeyView, error) {
	grants, err := k.ChannelPermissions.Decode[[]base.ChannelPermission]()
	if err != nil {
		return apiKeyView{}, err
	}
	prefix := k.Key
	if len(prefix) > 7 {
		prefix = prefix[:7]
	}
	return apiKeyView{ID: k.ID, Prefix: prefix, Name: k.Name, Status: k.Status, Admin: k.Admin, ReadOnly: k.ReadOnly, ChannelPermissions: grants, AllChannels: k.AllChannels, AllChannelsReadOnly: k.AllChannelsReadOnly, ChannelAccess: k.ChannelAccess, MorningAccess: k.MorningAccess, WorkspaceRead: k.WorkspaceRead, LastUsedAt: k.LastUsedAt}, nil
}

// APIKeyEntries manages credentials; the raw key is shown only on the API keys page.
func APIKeyEntries(accounts Accounts, keys APIKeys) []agenttool.Entry {
	revealed := func(k *model.APIKey, err error) (any, error) {
		if err != nil {
			return nil, err
		}
		out, err := apiKeyValue(k)
		out.Note = "The full key is shown only on the API keys page."
		return out, err
	}
	return []agenttool.Entry{
		entry(accounts, builtin("apikey.list", "List API keys", "Page API keys with name, status, admin flag, Channel grants and last use; raw keys are never returned, only a short prefix. With keyID read one.", true, true, 15, object(`"keyID":{"type":"string"},`+page), "credentials", "tokens", "access", "permissions", "keys"), func(ctx context.Context, _ Access, in apiKeyInput) (any, error) {
			if in.KeyID != "" {
				k, err := keys.Get(ctx, in.KeyID)
				if err != nil {
					return nil, err
				}
				return apiKeyValue(k)
			}
			var total int64
			rows, pagination, err := discoveryList("apikeys", in.Cursor, "", in.Limit, func(p model.Page) ([]*model.APIKey, error) {
				v, n, err := keys.List(ctx, p, map[string]any{})
				total = n
				return v, err
			}, func(v *model.APIKey) string { return string(v.ID) })
			if err != nil {
				return nil, err
			}
			items := make([]apiKeyView, 0, len(rows))
			for _, row := range rows {
				item, err := apiKeyValue(row)
				if err != nil {
					return nil, err
				}
				items = append(items, item)
			}
			return discoveryPage[apiKeyView]{Items: items, Pagination: pagination, Total: new(total)}, nil
		}),
		withMorningDBAtomic(entry(accounts, builtin("apikey.manage", "Manage API keys", "op create issues a key with name, admin or Channel grants (channelPermissions [{channelID, readOnly}] or allChannels with allChannelsReadOnly), channelAccess for Channel registration, morningAccess for instance links, workspaceRead for read-only Library access, and status (1=active, 2=disabled); op update changes only supplied fields; op rotate replaces the raw key with a generated one; op delete revokes it. The raw key is never returned: the user copies it from the API keys page.", false, true, 15, object(`"op":`+enum("create", "update", "rotate", "delete")+`,"keyID":{"type":"string"},"name":{"type":"string"},"status":{"type":"integer","enum":[1,2]},"admin":{"type":"boolean"},"channelPermissions":{"type":"array"},"allChannels":{"type":"boolean"},"allChannelsReadOnly":{"type":"boolean"},"channelAccess":{"type":"boolean"},"morningAccess":{"type":"boolean"},"workspaceRead":{"type":"boolean"}`, "op"), "credentials", "token", "revoke", "rotate", "grant"), func(ctx context.Context, _ Access, in apiKeyInput) (any, error) {
			fields := in.Name != nil || in.Status != nil || in.Admin != nil || in.ChannelPermissions != nil || in.AllChannels != nil || in.AllChannelsReadOnly != nil || in.ChannelAccess != nil || in.MorningAccess != nil || in.WorkspaceRead != nil
			if in.Status != nil && !model.IsValidAPIKeyStatus(*in.Status) {
				return nil, agenttool.ArgumentFailure("status must be 1 (active) or 2 (disabled)")
			}
			if in.Op != "create" && in.KeyID == "" {
				return nil, agenttool.ArgumentFailure(in.Op + " needs keyID")
			}
			switch in.Op {
			case "create":
				if in.KeyID != "" {
					return nil, agenttool.ArgumentFailure("create assigns the keyID")
				}
				k := &model.APIKey{}
				if err := in.apply(k); err != nil {
					return nil, err
				}
				return revealed(keys.Create(ctx, k))
			case "update":
				if !fields {
					return nil, agenttool.ArgumentFailure("update needs at least one field")
				}
				k, err := keys.Get(ctx, in.KeyID)
				if err != nil {
					return nil, err
				}
				if err := in.apply(k); err != nil {
					return nil, err
				}
				k, err = keys.Update(ctx, k)
				if err != nil {
					return nil, err
				}
				return apiKeyValue(k)
			case "rotate", "delete":
				if fields {
					return nil, agenttool.ArgumentFailure(in.Op + " takes keyID only")
				}
				if in.Op == "rotate" {
					return revealed(keys.UpdateKey(ctx, in.KeyID, ""))
				}
				return map[string]any{"keyID": in.KeyID, "deleted": true}, keys.Delete(ctx, in.KeyID)
			}
			return nil, invalidOp(in.Op)
		}), "create", "update", "rotate", "delete"),
	}
}

// apply copies the supplied grant and identity fields onto a credential.
func (in apiKeyInput) apply(k *model.APIKey) error {
	if in.Name != nil {
		k.Name = *in.Name
	}
	if in.Status != nil {
		k.Status = *in.Status
	}
	if in.Admin != nil {
		k.Admin = *in.Admin
	}
	if in.ChannelPermissions != nil {
		grants, err := sqltype.EncodeJSON(*in.ChannelPermissions)
		if err != nil {
			return err
		}
		k.ChannelPermissions = grants
	} else if k.ChannelPermissions.Bytes() == nil {
		k.ChannelPermissions, _ = sqltype.EncodeJSON([]base.ChannelPermission{})
	}
	if in.AllChannels != nil {
		k.AllChannels = *in.AllChannels
	}
	if in.AllChannelsReadOnly != nil {
		k.AllChannelsReadOnly = *in.AllChannelsReadOnly
	}
	if in.ChannelAccess != nil {
		k.ChannelAccess = *in.ChannelAccess
	}
	if in.MorningAccess != nil {
		k.MorningAccess = *in.MorningAccess
	}
	if in.WorkspaceRead != nil {
		k.WorkspaceRead = *in.WorkspaceRead
	}
	return nil
}

// Remotes manages links to other morning instances; the service is bound after startup.
type Remotes interface {
	Add(context.Context, string, string, *string) (model.InstanceLink, error)
	List(context.Context) ([]model.InstanceLink, error)
	SetAlias(context.Context, string, string) (model.InstanceLink, error)
	SetShares(context.Context, string, []base.ChannelPermission) (model.InstanceLink, error)
	Remove(context.Context, string) error
}

type remoteInput struct {
	Op                 string                    `json:"op"`
	Remote             string                    `json:"remote"`
	URL                string                    `json:"url"`
	Key                string                    `json:"key"`
	Alias              *string                   `json:"alias"`
	ChannelPermissions *[]base.ChannelPermission `json:"channelPermissions"`
}

type remoteView struct {
	ID                       string                   `json:"id"`
	Name                     string                   `json:"name"`
	Alias                    string                   `json:"alias,omitempty"`
	Local                    bool                     `json:"local"`
	URL                      string                   `json:"url,omitempty"`
	Enabled                  bool                     `json:"enabled"`
	OutboundConnected        bool                     `json:"outboundConnected"`
	InboundConnected         bool                     `json:"inboundConnected"`
	LastError                string                   `json:"lastError,omitempty"`
	SharedChannelPermissions []base.ChannelPermission `json:"sharedChannelPermissions"`
	ShareError               string                   `json:"shareError,omitempty"`
	ReceivedChannelIDs       []string                 `json:"receivedChannelIDs"`
}

func remoteValue(v model.InstanceLink) (remoteView, error) {
	row := v.Instance
	grants, err := row.SharedChannelPermissions.Decode[[]base.ChannelPermission]()
	if err != nil {
		return remoteView{}, err
	}
	return remoteView{ID: string(row.ID), Name: row.Name, Alias: row.Alias, Local: row.Local, URL: row.URL, Enabled: row.Enabled, OutboundConnected: v.OutboundConnected, InboundConnected: v.InboundConnected, LastError: row.LastError, SharedChannelPermissions: grants, ShareError: v.ShareError, ReceivedChannelIDs: v.ReceivedChannelIDs}, nil
}

// RemoteEntries manages linked morning instances; outbound credentials are never returned.
func RemoteEntries(accounts Accounts, remotes *Late[Remotes]) []agenttool.Entry {
	return []agenttool.Entry{
		entry(accounts, builtin("remote.list", "List linked instances", "List linked morning instances with name, alias, URL, both connection directions, last error, the Channels this instance shares to each and the Channel IDs received from it. Credentials are never returned.", true, true, 15, object(``), "instances", "links", "peers", "network", "share"), func(ctx context.Context, _ Access, _ struct{}) (any, error) {
			links, ok := remotes.Get()
			if !ok {
				return nil, errors.ErrUnavailable
			}
			rows, err := links.List(ctx)
			if err != nil {
				return nil, err
			}
			out := make([]remoteView, 0, len(rows))
			for _, row := range rows {
				item, err := remoteValue(row)
				if err != nil {
					return nil, err
				}
				out = append(out, item)
			}
			return out, nil
		}),
		entry(accounts, builtin("remote.manage", "Manage linked instances", "op add links the instance at url using its API key (key is stored, never returned) with optional alias; op rename sets remote's local alias (empty clears); op share replaces the Channels shared to remote with channelPermissions [{channelID, readOnly}]; op remove unlinks remote and drops Channels received from it. remote is an instance ID or alias.", false, true, 30, object(`"op":`+enum("add", "rename", "share", "remove")+`,"remote":{"type":"string"},"url":{"type":"string"},"key":{"type":"string"},"alias":{"type":"string"},"channelPermissions":{"type":"array"}`, "op"), "link", "connect", "share", "unlink", "peer"), func(ctx context.Context, _ Access, in remoteInput) (any, error) {
			links, ok := remotes.Get()
			if !ok {
				return nil, errors.ErrUnavailable
			}
			var row model.InstanceLink
			var err error
			switch {
			case in.Op == "add" && in.Remote == "" && in.URL != "" && in.ChannelPermissions == nil:
				row, err = links.Add(ctx, in.URL, in.Key, in.Alias)
				if errors.Is(err, errors.ErrUnauthenticated) || errors.Is(err, errors.ErrPermissionDenied) {
					err = errors.ErrUpstream.Wrap(err, "The linked instance rejected the key")
				}
			case in.Op == "rename" && in.Remote != "" && in.Alias != nil && in.URL == "" && in.Key == "" && in.ChannelPermissions == nil:
				row, err = links.SetAlias(ctx, in.Remote, *in.Alias)
			case in.Op == "share" && in.Remote != "" && in.ChannelPermissions != nil && in.URL == "" && in.Key == "" && in.Alias == nil:
				row, err = links.SetShares(ctx, in.Remote, *in.ChannelPermissions)
			case in.Op == "remove" && in.Remote != "" && in.URL == "" && in.Key == "" && in.Alias == nil && in.ChannelPermissions == nil:
				return map[string]any{"remote": in.Remote, "removed": true}, links.Remove(ctx, in.Remote)
			case in.Op != "add" && in.Op != "rename" && in.Op != "share" && in.Op != "remove":
				return nil, invalidOp(in.Op)
			default:
				return nil, agenttool.ArgumentFailure("add takes url, key and alias; rename takes remote and alias; share takes remote and channelPermissions; remove takes remote")
			}
			if err != nil {
				return nil, err
			}
			return remoteValue(row)
		}),
	}
}
