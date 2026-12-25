package tool

import (
	"context"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// Entities provides the domain operations used by deterministic identity, directory, relation, and person tools.
type Entities interface {
	Get(context.Context, string) (model.IdentityDetails, error)
	GetRichDetail(context.Context, *auth.Principal, string, string) (model.IdentityRichDetail, error)
	SearchDirectory(context.Context, *auth.Principal, model.DirectoryQuery, model.Page) (model.DirectoryResult, error)
	ListIdentityContent(context.Context, *auth.Principal, model.IdentityContentQuery) (model.IdentityContentResult, error)
	ListIdentityMessages(context.Context, *auth.Principal, string, string, string, string, int) (model.IdentityMessagesResult, error)
	ListRelations(context.Context, *auth.Principal, string, string) (model.EntityRelationsResult, error)
	CreateRelation(context.Context, model.EntityRelationCreateInput) (model.EntityRelation, error)
	DeleteRelation(context.Context, base.RelationID) error
	UpdateNote(context.Context, string, string) (model.IdentityDetails, error)
	Annotate(context.Context, model.IdentityAnnotateInput) ([]model.IdentityDetails, error)
	PersonSuggestionsFiltered(context.Context, string, int) ([]model.PersonMergeSuggestion, error)
	LinkPerson(context.Context, []string, string) (model.PersonView, error)
	UnlinkPerson(context.Context, string) error
	UpdatePerson(context.Context, base.PersonID, model.PersonUpdateInput) (model.PersonView, error)
	DismissPersonPair(context.Context, string, string, string, string) (model.PersonLinkExclusion, error)
	UndoDismissPersonPair(context.Context, string, string) error
}

type directoryInput struct {
	ChannelID       base.ChannelID `json:"channelID"`
	Kind            string         `json:"kind"`
	Keyword         string         `json:"keyword"`
	Labels          []string       `json:"labels"`
	IncludeMembers  bool           `json:"includeMembers"`
	StrangersOnly   bool           `json:"strangersOnly"`
	Recorded        bool           `json:"recorded"`
	Archived        bool           `json:"archived"`
	Pinned          bool           `json:"pinned"`
	CollapsePersons bool           `json:"collapsePersons"`
	Sort            string         `json:"sort"`
	Cursor          string         `json:"cursor"`
	Limit           int            `json:"limit"`
}

func directoryEntryOutput(row model.DirectoryEntry) map[string]any {
	out := map[string]any{
		"identityURI": row.IdentityURI,
		"channelID":   row.ChannelID,
		"channelType": row.ChannelType,
		"kind":        row.Kind,
		"sourceID":    row.SourceID,
		"name":        row.Name,
		"refCount":    row.RefCount,
	}
	if row.Remark != "" {
		out["remark"] = row.Remark
	}
	if row.AvatarURL != "" {
		out["avatarURL"] = row.AvatarURL
	}
	if row.Summary != "" {
		out["summary"] = row.Summary
	}
	if row.NotePreview != "" {
		out["notePreview"] = row.NotePreview
	}
	if len(row.Labels) > 0 {
		out["labels"] = row.Labels
	}
	if row.LastActivityAt != nil && !row.LastActivityAt.IsZero() {
		out["lastActivityAt"] = row.LastActivityAt.Local()
	}
	if row.Pinned {
		out["pinned"] = true
	}
	if row.PinnedAt != nil && !row.PinnedAt.IsZero() {
		out["pinnedAt"] = row.PinnedAt.Local()
	}
	if row.IsFriend != nil {
		out["isFriend"] = *row.IsFriend
	}
	if row.IsGroupMemberOnly != nil {
		out["isGroupMemberOnly"] = *row.IsGroupMemberOnly
	}
	if row.Orphaned {
		out["orphaned"] = true
	}
	if row.PersonID != "" {
		out["personID"] = row.PersonID
	}
	if row.AccountCount > 0 {
		out["accountCount"] = row.AccountCount
	}
	if row.MatchedAccountURI != "" {
		out["matchedAccountURI"] = row.MatchedAccountURI
	}
	if row.MatchField != "" {
		out["matchField"] = row.MatchField
	}
	if row.MatchKind != "" {
		out["matchKind"] = row.MatchKind
	}
	if row.MatchValue != "" {
		out["matchValue"] = row.MatchValue
	}
	if row.Remote {
		out["remote"] = true
	}
	if row.OriginMorningID != "" {
		out["originMorningID"] = row.OriginMorningID
	}
	if row.OriginMorningName != "" {
		out["originMorningName"] = row.OriginMorningName
	}
	if row.DirectoryStatus != "" {
		out["directoryStatus"] = row.DirectoryStatus
	}
	if row.ArchiveReason != "" {
		out["archiveReason"] = row.ArchiveReason
	}
	return out
}

type identityInput struct {
	URI              string                       `json:"uri"`
	URIs             []string                     `json:"uris"`
	Scope            string                       `json:"scope"`
	Note             *string                      `json:"note"`
	AddLabels        []string                     `json:"addLabels"`
	RemoveLabels     []string                     `json:"removeLabels"`
	Pinned           *bool                        `json:"pinned"`
	ProfileOverrides *model.ProfileOverridesPatch `json:"profileOverrides"`
}

type identityContentInput struct {
	URI     string `json:"uri"`
	Scope   string `json:"scope"`
	Kind    string `json:"kind"`
	Keyword string `json:"keyword"`
	After   string `json:"after"`
	Limit   int    `json:"limit"`
}

type identityMessagesInput struct {
	URI         string `json:"uri"`
	Scope       string `json:"scope"`
	SessionKind string `json:"sessionKind"`
	After       string `json:"after"`
	Limit       int    `json:"limit"`
}

type identityRelationsListInput struct {
	URI   string `json:"uri"`
	Scope string `json:"scope"`
}

type identityRelationsMutateInput struct {
	Op           string          `json:"op"`
	RelationID   base.RelationID `json:"relationID"`
	SourceURI    string          `json:"sourceURI"`
	TargetURI    string          `json:"targetURI"`
	Category     string          `json:"category"`
	ForwardLabel string          `json:"forwardLabel"`
	ReverseLabel string          `json:"reverseLabel"`
	Note         string          `json:"note"`
}

type personSuggestionsInput struct {
	URI   string `json:"uri"`
	Limit int    `json:"limit"`
}

type personMutateInput struct {
	Op           string        `json:"op"`
	PersonID     base.PersonID `json:"personID"`
	URI          string        `json:"uri"`
	URIA         string        `json:"uriA"`
	URIB         string        `json:"uriB"`
	IdentityURIs []string      `json:"identityURIs"`
	DisplayName  *string       `json:"displayName"`
	Note         *string       `json:"note"`
	Reason       string        `json:"reason"`
}

func identityOutput(row model.IdentityDetails) map[string]any {
	out := map[string]any{
		"identityURI": row.IdentityURI,
		"kind":        row.Kind,
		"name":        row.Name,
		"channelID":   row.ChannelID,
		"sourceID":    row.SourceID,
		"refCount":    row.RefCount,
	}
	if row.Kind == model.IdentityKindGroup {
		out["groupID"] = row.SourceID
	} else {
		out["contactID"] = row.SourceID
	}
	if row.AvatarURL != "" {
		out["avatarURL"] = row.AvatarURL
	}
	if row.Summary != "" {
		out["summary"] = row.Summary
	}
	if row.Note != "" {
		out["note"] = row.Note
	}
	if row.NoteSource != "" {
		out["noteSource"] = row.NoteSource
	}
	if row.NoteUpdatedAt != nil && !row.NoteUpdatedAt.IsZero() {
		out["noteUpdatedAt"] = row.NoteUpdatedAt.Local()
	}
	if row.Pinned {
		out["pinned"] = true
	}
	if row.PinnedAt != nil && !row.PinnedAt.IsZero() {
		out["pinnedAt"] = row.PinnedAt.Local()
	}
	if row.ProfileOverrides != nil && !row.ProfileOverrides.Empty() {
		out["profileOverrides"] = row.ProfileOverrides
	}
	if len(row.Labels) > 0 {
		out["labels"] = row.Labels
	}
	if row.LastActivityAt != nil && !row.LastActivityAt.IsZero() {
		out["lastActivityAt"] = row.LastActivityAt.Local()
	}
	if row.Orphaned {
		out["orphaned"] = true
	}
	if row.FirstSeen != nil && !row.FirstSeen.IsZero() {
		out["firstSeen"] = row.FirstSeen.Local()
	}
	if row.UpdatedAt != nil && !row.UpdatedAt.IsZero() {
		out["updatedAt"] = row.UpdatedAt.Local()
	}
	return out
}

func denyInstanceLink(a Access) error {
	if a.principal == nil {
		return errors.ErrUnauthenticated
	}
	if a.principal.Kind == auth.InstanceLink {
		return errors.ErrPermissionDenied.New("Instance links are not permitted for entity tools")
	}
	return nil
}

func denyNonAdminOrLink(a Access) error {
	if err := denyInstanceLink(a); err != nil {
		return err
	}
	if a.principal.Kind == auth.APIKey || !a.principal.IsAdmin() {
		return errors.ErrPermissionDenied
	}
	return nil
}

// EntityEntries provides deterministic identity inspection, cross-module content, messages,
// bidirectional relations, person management, annotation, and cross-channel directory search tools.
func EntityEntries(accounts Accounts, entities Entities) []agenttool.Entry {
	return []agenttool.Entry{
		entry(accounts, builtin("identity.get", "Read identity detail", "Read live directory profile, aggregated accounts, group profile, stats, note, labels, and activity metadata for a deterministic identity URI (morning://channels/{channelID}/(contacts|groups)/{sourceID}). Administrator only.", true, false, 15, object(`"uri":`+str+`,"scope":`+enum("all", "account"), "uri"), "person", "people", "identity", "profile", "contact", "group", "who", "lookup"), func(ctx context.Context, a Access, in identityInput) (any, error) {
			if err := denyNonAdminOrLink(a); err != nil {
				return nil, err
			}
			if in.URI == "" {
				return nil, agenttool.ArgumentFailure("uri is required")
			}
			row, err := entities.GetRichDetail(ctx, a.principal, in.URI, in.Scope)
			if err != nil {
				return nil, err
			}
			out := identityOutput(row.Details)
			out["scope"] = row.Scope
			out["stats"] = map[string]any{
				"messageCount30d": row.Stats.MessageCount30d,
				"groupCount":      row.Stats.GroupCount,
				"refCount":        row.Stats.RefCount,
				"relationCount":   row.Stats.RelationCount,
			}
			if row.Person != nil {
				out["person"] = row.Person
			}
			if len(row.Accounts) > 0 {
				out["accounts"] = row.Accounts
			}
			if row.AggregatedProfile != nil {
				out["aggregatedProfile"] = row.AggregatedProfile
			}
			if row.GroupProfile != nil {
				out["groupProfile"] = row.GroupProfile
			}
			return out, nil
		}),
		entry(accounts, builtin("identity.content", "List identity related content", "Aggregate deduplicated related content across documents, table rows, chats, live runs, automations, and backed-up files for a deterministic identity URI.", true, false, 15, object(`"uri":`+str+`,"scope":`+enum("all", "account")+`,"kind":`+enum("all", "document", "table_row", "chat", "run", "automation", "file")+`,"keyword":`+str+`,"after":`+str+`,"limit":`+integer, "uri"), "identity", "content", "documents", "files", "chats", "runs", "automations"), func(ctx context.Context, a Access, in identityContentInput) (any, error) {
			if err := denyInstanceLink(a); err != nil {
				return nil, err
			}
			if in.URI == "" {
				return nil, agenttool.ArgumentFailure("uri is required")
			}
			res, err := entities.ListIdentityContent(ctx, a.principal, model.IdentityContentQuery{
				URI:     in.URI,
				Scope:   in.Scope,
				Kind:    in.Kind,
				Keyword: in.Keyword,
				After:   in.After,
				Limit:   in.Limit,
			})
			if err != nil {
				return nil, err
			}
			return map[string]any{
				"scope":         res.Scope,
				"items":         res.Items,
				"counts":        res.Counts,
				"unscopedCount": res.UnscopedCount,
				"hasMoreAfter":  res.HasMoreAfter,
				"afterCursor":   res.AfterCursor,
				"coverage":      res.Coverage,
			}, nil
		}),
		entry(accounts, builtin("identity.messages", "List identity messages", "Read backed-up cross-session messages for a deterministic identity URI in descending time order without writing or creating DDL.", true, false, 15, object(`"uri":`+str+`,"scope":`+enum("all", "account")+`,"sessionKind":`+enum("all", "dm", "group")+`,"after":`+str+`,"limit":`+integer, "uri"), "identity", "messages", "history", "chat", "dm", "group"), func(ctx context.Context, a Access, in identityMessagesInput) (any, error) {
			if err := denyInstanceLink(a); err != nil {
				return nil, err
			}
			if in.URI == "" {
				return nil, agenttool.ArgumentFailure("uri is required")
			}
			res, err := entities.ListIdentityMessages(ctx, a.principal, in.URI, in.Scope, in.SessionKind, in.After, in.Limit)
			if err != nil {
				return nil, err
			}
			return map[string]any{
				"items":        res.Items,
				"hasMoreAfter": res.HasMoreAfter,
				"afterCursor":  res.AfterCursor,
				"coverage":     res.Coverage,
			}, nil
		}),
		entry(accounts, builtin("identity.relations.list", "List identity relations", "List visible, self-loop-free, deduplicated bidirectional entity relations for a deterministic identity URI.", true, false, 15, object(`"uri":`+str+`,"scope":`+enum("all", "account"), "uri"), "identity", "relations", "connections", "graph", "people", "groups"), func(ctx context.Context, a Access, in identityRelationsListInput) (any, error) {
			if err := denyInstanceLink(a); err != nil {
				return nil, err
			}
			if in.URI == "" {
				return nil, agenttool.ArgumentFailure("uri is required")
			}
			res, err := entities.ListRelations(ctx, a.principal, in.URI, in.Scope)
			if err != nil {
				return nil, err
			}
			return map[string]any{
				"scope": res.Scope,
				"items": res.Items,
				"total": res.Total,
			}, nil
		}),
		withMorningDBAtomic(entry(accounts, builtin("identity.relations.mutate", "Create or remove identity relation", "Create (op=add) or delete (op=remove) a lightweight bidirectional relation between two distinct identities. Management Chat only.", false, false, 15, object(`"op":`+enum("add", "remove")+`,"relationID":`+str+`,"sourceURI":`+str+`,"targetURI":`+str+`,"category":`+enum("referrer", "colleague", "partner", "manager", "mirror_group", "sub_group", "custom")+`,"forwardLabel":`+str+`,"reverseLabel":`+str+`,"note":`+str, "op"), "identity", "relations", "connect", "link", "people", "groups"), func(ctx context.Context, a Access, in identityRelationsMutateInput) (any, error) {
			if err := denyNonAdminOrLink(a); err != nil {
				return nil, err
			}
			if err := requireGlobal(a); err != nil {
				return nil, err
			}
			switch in.Op {
			case "add":
				if in.SourceURI == "" || in.TargetURI == "" || in.Category == "" {
					return nil, agenttool.ArgumentFailure("sourceURI, targetURI, and category are required for op=add")
				}
				row, err := entities.CreateRelation(ctx, model.EntityRelationCreateInput{
					SourceURI:    in.SourceURI,
					TargetURI:    in.TargetURI,
					Category:     in.Category,
					ForwardLabel: in.ForwardLabel,
					ReverseLabel: in.ReverseLabel,
					Note:         in.Note,
					CreatedBy:    model.IdentityNoteSourceAI,
				})
				if err != nil {
					return nil, err
				}
				return row, nil
			case "remove":
				if in.RelationID == "" {
					return nil, agenttool.ArgumentFailure("relationID is required for op=remove")
				}
				if err := entities.DeleteRelation(ctx, in.RelationID); err != nil {
					return nil, err
				}
				return map[string]any{"deleted": true, "relationID": in.RelationID}, nil
			default:
				return nil, invalidOp(in.Op)
			}
		}), "add", "remove"),
		withAtomicLock(entry(accounts, builtin("identity.annotate", "Update identity annotations", "Set/clear summary notes, add/remove unified labels, pin/unpin, or set single-account profileOverrides on one (uri) or up to 200 (uris) deterministic identity URIs. Management Chat only.", false, false, 15, object(`"uri":`+str+`,"uris":{"type":"array","items":`+str+`},"scope":`+enum("account", "all")+`,"note":`+str+`,"addLabels":{"type":"array","items":`+str+`},"removeLabels":{"type":"array","items":`+str+`},"pinned":`+boolean+`,"profileOverrides":{"type":"object"}`), "note", "label", "tag", "pin", "annotate", "identity", "person", "group"), func(ctx context.Context, a Access, in identityInput) (any, error) {
			if err := denyNonAdminOrLink(a); err != nil {
				return nil, err
			}
			if in.URI != "" && len(in.URIs) > 0 {
				return nil, agenttool.ArgumentFailure("provide either uri or uris, not both")
			}
			var targets []string
			if in.URI != "" {
				targets = []string{in.URI}
			} else if len(in.URIs) > 0 {
				targets = in.URIs
			} else {
				return nil, agenttool.ArgumentFailure("uri or uris is required")
			}
			if len(targets) > model.MaxIdentityAnnotateBatch {
				return nil, agenttool.ArgumentFailure("at most 200 uris allowed")
			}
			req := model.IdentityAnnotateInput{
				URIs:             targets,
				Scope:            in.Scope,
				Note:             in.Note,
				AddLabels:        in.AddLabels,
				RemoveLabels:     in.RemoveLabels,
				Pinned:           in.Pinned,
				ProfileOverrides: in.ProfileOverrides,
				Source:           model.IdentityNoteSourceAI,
			}
			if !req.HasEffectiveMutation() {
				return nil, agenttool.ArgumentFailure("at least one of note, addLabels, removeLabels, pinned, or profileOverrides is required")
			}
			if err := requireGlobal(a); err != nil {
				return nil, err
			}
			rows, err := entities.Annotate(ctx, req)
			if err != nil {
				return nil, err
			}
			if in.URI != "" && len(rows) > 0 {
				return identityOutput(rows[0]), nil
			}
			items := make([]any, 0, len(rows))
			for _, row := range rows {
				items = append(items, identityOutput(row))
			}
			return map[string]any{
				"items":   items,
				"updated": len(items),
			}, nil
		}), entities),
		entry(accounts, builtin("directory.search", "Search cross-channel directory", "Search deduplicated contacts, groups, group members, and valued orphaned identities across readable local Channels with pinyin search, optional person collapse, sorting, and unified label filtering; discloses excluded remote Channels in coverage. Management Chat only.", true, true, 15, object(`"channelID":`+str+`,"kind":`+enum("contact", "group")+`,"keyword":`+str+`,"labels":{"type":"array","items":`+str+`},"includeMembers":`+boolean+`,"strangersOnly":`+boolean+`,"recorded":`+boolean+`,"archived":`+boolean+`,"pinned":`+boolean+`,"collapsePersons":`+boolean+`,"sort":`+enum("default", "activity", "refs", "name")+`,`+page), "directory", "people", "contacts", "groups", "labels", "who", "lookup"), func(ctx context.Context, a Access, in directoryInput) (any, error) {
			if err := denyInstanceLink(a); err != nil {
				return nil, err
			}
			if !a.Management {
				return nil, errors.ErrPermissionDenied.New("directory.search requires management execution")
			}
			var coverage model.DirectoryCoverage
			var resolvedFilter model.DirectoryFilter
			firstFetch := true
			rows, pagination, err := readDiscoveryList("directory", in.Cursor, "", in.Limit, func(p model.Page) ([]model.DirectoryEntry, error) {
				res, err := entities.SearchDirectory(ctx, a.principal, model.DirectoryQuery{
					ChannelID:       in.ChannelID,
					Kind:            in.Kind,
					Keyword:         in.Keyword,
					Labels:          in.Labels,
					IncludeMembers:  in.IncludeMembers,
					StrangersOnly:   in.StrangersOnly,
					Recorded:        in.Recorded,
					Archived:        in.Archived,
					Pinned:          in.Pinned,
					CollapsePersons: in.CollapsePersons,
					Sort:            in.Sort,
				}, p)
				if err != nil {
					return nil, err
				}
				if firstFetch {
					coverage = res.Coverage
					resolvedFilter = res.Filter
					firstFetch = false
				}
				return res.Items, nil
			}, func(v model.DirectoryEntry) string {
				return model.CrossDirectoryPositionV2(resolvedFilter, v)
			}, model.ValidCrossDirectoryPosition)
			if err != nil {
				return nil, err
			}
			items := make([]any, 0, len(rows))
			for _, row := range rows {
				items = append(items, directoryEntryOutput(row))
			}
			excluded := make([]map[string]any, 0, len(coverage.ExcludedChannels))
			for _, ex := range coverage.ExcludedChannels {
				item := map[string]any{"channelID": ex.ChannelID, "reason": ex.Reason}
				if ex.DirectoryStatus != "" {
					item["directoryStatus"] = ex.DirectoryStatus
				}
				excluded = append(excluded, item)
			}
			return map[string]any{
				"items":      items,
				"pagination": pagination,
				"coverage":   map[string]any{"excludedChannels": excluded},
			}, nil
		}),
		entry(accounts, builtin("person.suggestions", "List person merge suggestions", "Return deterministic cross-channel merge suggestions derived from synced contacts, optionally filtered by a contact URI. Administrator only.", true, true, 15, object(`"uri":`+str+`,"limit":`+integer), "person", "merge", "suggestions", "deduplicate", "contacts"), func(ctx context.Context, a Access, in personSuggestionsInput) (any, error) {
			if err := denyNonAdminOrLink(a); err != nil {
				return nil, err
			}
			if !a.Management {
				return nil, errors.ErrPermissionDenied.New("person.suggestions requires management execution")
			}
			limit := in.Limit
			if limit <= 0 {
				limit = 50
			}
			if limit > 200 {
				limit = 200
			}
			rows, err := entities.PersonSuggestionsFiltered(ctx, in.URI, limit)
			if err != nil {
				return nil, err
			}
			return map[string]any{"items": rows}, nil
		}),
		withMorningDBAtomic(entry(accounts, builtin("person.mutate", "Manage person merges and exclusions", "Link accounts into a Person (link), detach an account (unlink), record/undo not-same-person exclusions (dismiss, undo_dismiss), or update a Person's displayName/note (update). Management Chat only.", false, false, 15, object(`"op":`+enum("link", "unlink", "dismiss", "undo_dismiss", "update")+`,"personID":`+str+`,"uri":`+str+`,"uriA":`+str+`,"uriB":`+str+`,"identityURIs":{"type":"array","items":`+str+`},"displayName":`+str+`,"note":`+str+`,"reason":`+str, "op"), "person", "merge", "link", "unlink", "dismiss", "contacts"), func(ctx context.Context, a Access, in personMutateInput) (any, error) {
			if err := denyNonAdminOrLink(a); err != nil {
				return nil, err
			}
			if err := requireGlobal(a); err != nil {
				return nil, err
			}
			switch in.Op {
			case "link":
				if len(in.IdentityURIs) < 2 {
					return nil, agenttool.ArgumentFailure("at least two identityURIs are required for op=link")
				}
				name := ""
				if in.DisplayName != nil {
					name = *in.DisplayName
				}
				return entities.LinkPerson(ctx, in.IdentityURIs, name)
			case "unlink":
				if in.URI == "" {
					return nil, agenttool.ArgumentFailure("uri is required for op=unlink")
				}
				if err := entities.UnlinkPerson(ctx, in.URI); err != nil {
					return nil, err
				}
				return map[string]any{"unlinked": true, "uri": in.URI}, nil
			case "dismiss":
				if in.URIA == "" || in.URIB == "" {
					return nil, agenttool.ArgumentFailure("uriA and uriB are required for op=dismiss")
				}
				return entities.DismissPersonPair(ctx, in.URIA, in.URIB, in.Reason, model.IdentityNoteSourceAI)
			case "undo_dismiss":
				if in.URIA == "" || in.URIB == "" {
					return nil, agenttool.ArgumentFailure("uriA and uriB are required for op=undo_dismiss")
				}
				if err := entities.UndoDismissPersonPair(ctx, in.URIA, in.URIB); err != nil {
					return nil, err
				}
				return map[string]any{"removed": true, "uriA": in.URIA, "uriB": in.URIB}, nil
			case "update":
				if in.PersonID == "" {
					return nil, agenttool.ArgumentFailure("personID is required for op=update")
				}
				if in.DisplayName == nil && in.Note == nil {
					return nil, agenttool.ArgumentFailure("displayName or note is required for op=update")
				}
				return entities.UpdatePerson(ctx, in.PersonID, model.PersonUpdateInput{
					DisplayName: in.DisplayName,
					Note:        in.Note,
				})
			default:
				return nil, invalidOp(in.Op)
			}
		}), "link", "unlink", "dismiss", "undo_dismiss", "update"),
	}
}
