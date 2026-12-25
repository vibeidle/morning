package workspace

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/uri"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
)

const (
	refBatchChunkSize = 500
	maxResolveRefsURI = 200
)

// RefSet collects unique reference keys from table cells, document links, or raw URIs
// for single-pass batch resolution into a deduplicated model.WorkspaceRefs dictionary.
type RefSet struct {
	identities  map[string]struct{}
	sessions    map[model.SessionRef]string
	files       map[base.WorkspaceNodeID]struct{}
	attachments map[base.FileID]struct{}
	rows        map[base.WorkspaceNodeID]map[base.WorkspaceRowID]struct{}
	options     map[base.WorkspaceOptionID]model.TableOption
	principals  map[string]struct{}
}

func newRefSet() *RefSet {
	return &RefSet{}
}

func (c *RefSet) empty() bool {
	return c == nil ||
		(len(c.identities) == 0 &&
			len(c.sessions) == 0 &&
			len(c.files) == 0 &&
			len(c.attachments) == 0 &&
			len(c.rows) == 0 &&
			len(c.options) == 0 &&
			len(c.principals) == 0)
}

func (c *RefSet) addIdentity(raw string) {
	canonical, _, err := uri.NormalizeIdentityURI(raw)
	if err != nil {
		return
	}
	if c.identities == nil {
		c.identities = map[string]struct{}{}
	}
	c.identities[canonical] = struct{}{}
}

func (c *RefSet) addSession(channelID, sessionID string) {
	if channelID == "" || sessionID == "" {
		return
	}
	canonical := uri.FormatSessionURI(channelID, sessionID)
	key := model.SessionRef{ChannelID: base.ChannelID(channelID), SessionID: sessionID}
	if c.sessions == nil {
		c.sessions = map[model.SessionRef]string{}
	}
	c.sessions[key] = canonical
}

func (c *RefSet) addFile(id base.WorkspaceNodeID) {
	if id.Validate() != nil {
		return
	}
	if c.files == nil {
		c.files = map[base.WorkspaceNodeID]struct{}{}
	}
	c.files[id] = struct{}{}
}

func (c *RefSet) addAttachment(id base.FileID) {
	if id.Validate() != nil {
		return
	}
	if c.attachments == nil {
		c.attachments = map[base.FileID]struct{}{}
	}
	c.attachments[id] = struct{}{}
}

func (c *RefSet) addRow(tableID base.WorkspaceNodeID, rowID base.WorkspaceRowID) {
	if tableID.Validate() != nil || rowID.Validate() != nil {
		return
	}
	if c.rows == nil {
		c.rows = map[base.WorkspaceNodeID]map[base.WorkspaceRowID]struct{}{}
	}
	if c.rows[tableID] == nil {
		c.rows[tableID] = map[base.WorkspaceRowID]struct{}{}
	}
	c.rows[tableID][rowID] = struct{}{}
}

func (c *RefSet) addOption(opt model.TableOption) {
	if opt.ID == "" {
		return
	}
	if c.options == nil {
		c.options = map[base.WorkspaceOptionID]model.TableOption{}
	}
	c.options[opt.ID] = opt
}

// AddPrincipal queues a principal ID for batch API key name lookup.
func (c *RefSet) AddPrincipal(id string) {
	id = strings.TrimSpace(id)
	if id == "" || id == auth.LocalAdmin {
		return
	}
	if c.principals == nil {
		c.principals = map[string]struct{}{}
	}
	c.principals[id] = struct{}{}
}

// AddRowMeta collects audit principal IDs from row metadata.
func (c *RefSet) AddRowMeta(meta *model.WorkspaceRowMeta) {
	if meta == nil {
		return
	}
	c.AddPrincipal(meta.CreatedBy)
	c.AddPrincipal(meta.UpdatedBy)
}

func decodeCellStrings(raw jsontext.Value, multiple bool) []string {
	if len(raw) == 0 || raw.Kind() == 'n' {
		return nil
	}
	if multiple {
		var list []string
		if json.Unmarshal(raw, &list) == nil {
			return list
		}
		return nil
	}
	var single string
	if json.Unmarshal(raw, &single) == nil && single != "" {
		return []string{single}
	}
	return nil
}

// AddCell collects reference keys from one already-redacted cell value.
// Unauthorized URIs already replaced with morning://redacted/{hmac} fail URI parsing and are skipped.
func (c *RefSet) AddCell(f model.TableField, raw jsontext.Value) {
	if len(raw) == 0 || raw.Kind() == 'n' {
		return
	}
	switch f.Kind {
	case "identity":
		for _, v := range decodeCellStrings(raw, f.Config.Multiple) {
			c.addIdentity(v)
		}
	case "session":
		for _, v := range decodeCellStrings(raw, f.Config.Multiple) {
			if ref, err := uri.ParseSessionURI(v); err == nil {
				c.addSession(ref.ChannelID, ref.SessionID)
			}
		}
	case "message":
		for _, v := range decodeCellStrings(raw, f.Config.Multiple) {
			if ref, err := uri.ParseMessageURI(v); err == nil {
				c.addSession(ref.ChannelID, ref.SessionID)
			}
		}
	case "file":
		for _, v := range decodeCellStrings(raw, f.Config.Multiple) {
			c.addFile(base.WorkspaceNodeID(v))
		}
	case "attachment":
		for _, v := range decodeCellStrings(raw, true) {
			c.addAttachment(base.FileID(v))
		}
	case "relation":
		for _, v := range decodeCellStrings(raw, f.Config.Multiple) {
			c.addRow(f.Config.Table, base.WorkspaceRowID(v))
		}
	case "select", "multiSelect":
		if len(f.Config.Options) == 0 {
			return
		}
		for _, v := range decodeCellStrings(raw, f.Kind == "multiSelect") {
			id := base.WorkspaceOptionID(v)
			for _, opt := range f.Config.Options {
				if opt.ID == id {
					c.addOption(opt)
					break
				}
			}
		}
	case "createdBy", "updatedBy":
		for _, v := range decodeCellStrings(raw, false) {
			c.AddPrincipal(v)
		}
	}
}

// AddURI parses a canonical morning:// URI and adds it to the RefSet.
func (c *RefSet) AddURI(raw string) {
	raw = strings.TrimSpace(raw)
	if !strings.HasPrefix(raw, "morning://") {
		return
	}
	if _, _, err := uri.NormalizeIdentityURI(raw); err == nil {
		c.addIdentity(raw)
		return
	}
	if ref, err := uri.ParseMessageURI(raw); err == nil {
		c.addSession(ref.ChannelID, ref.SessionID)
		return
	}
	if ref, err := uri.ParseSessionURI(raw); err == nil {
		c.addSession(ref.ChannelID, ref.SessionID)
		return
	}
	if id, err := uri.ParseFileURI(raw); err == nil {
		c.addFile(id)
		return
	}
	if ref, err := uri.ParseRowURI(raw); err == nil {
		c.addRow(ref.NodeID, ref.RowID)
	}
}

// AddURIs adds a slice of canonical morning:// URIs.
func (c *RefSet) AddURIs(uris []string) {
	for _, u := range uris {
		c.AddURI(u)
	}
}

// AddLinks collects resolved or broken canonical references from document links.
func (c *RefSet) AddLinks(links []model.WorkspaceLink) {
	for _, l := range links {
		if l.Reference != "" {
			c.AddURI(l.Reference)
		}
	}
}

func canReadChannel(principal *auth.Principal, channelID string) bool {
	return principal != nil && (principal.IsAdmin() || principal.CanReadChannel(channelID))
}

func (p *readProjection) fetchMissingRows(byTable map[base.WorkspaceNodeID]map[base.WorkspaceRowID]struct{}) error {
	for tid, rowSet := range byTable {
		missing := make([]base.WorkspaceRowID, 0, len(rowSet))
		for rid := range rowSet {
			if _, ok := p.fetched[tid][rid]; !ok {
				missing = append(missing, rid)
			}
		}
		if len(missing) == 0 {
			continue
		}
		if p.fetched[tid] == nil {
			p.fetched[tid] = map[base.WorkspaceRowID]model.WorkspaceRow{}
		}
		for chunk := range slices.Chunk(missing, refBatchChunkSize) {
			list, err := p.WorkspaceRowsByID(tid, chunk)
			if err != nil {
				return err
			}
			for _, row := range list {
				p.fetched[tid][row.ID] = row
			}
		}
	}
	return nil
}

// Resolve batch-fetches all referenced entities in RefSet (chunked by 500) and builds
// a deduplicated WorkspaceRefs dictionary respecting principal channel permissions.
// Relation targets also preload depth-1 primary-field refs in the same batch queries.
func (p *readProjection) Resolve(set *RefSet) (*model.WorkspaceRefs, error) {
	if set == nil || set.empty() {
		return nil, nil
	}
	if err := p.fetchMissingRows(set.rows); err != nil {
		return nil, err
	}

	extraIdentities := map[string]struct{}{}
	extraSessions := map[model.SessionRef]struct{}{}
	extraFiles := map[base.WorkspaceNodeID]struct{}{}
	extraPrincipals := map[string]struct{}{}
	targetTables := map[base.WorkspaceNodeID]*writeTable{}
	for tid, rowSet := range set.rows {
		t, err := p.load(tid)
		if err != nil {
			if b := business(err); b != nil && (b.Code == "not_found" || b.Code == "invalid_field") {
				continue
			}
			return nil, err
		}
		targetTables[tid] = t
		var primary *model.TableField
		for i := range t.Definition().Fields {
			if t.Definition().Fields[i].Primary {
				primary = &t.Definition().Fields[i]
				break
			}
		}
		if primary == nil {
			continue
		}
		for rid := range rowSet {
			row, ok := p.fetched[tid][rid]
			if !ok {
				continue
			}
			switch primary.Kind {
			case "createdBy":
				if row.CreatedBy != "" && row.CreatedBy != auth.LocalAdmin {
					extraPrincipals[row.CreatedBy] = struct{}{}
				}
			case "updatedBy":
				if row.UpdatedBy != "" && row.UpdatedBy != auth.LocalAdmin {
					extraPrincipals[row.UpdatedBy] = struct{}{}
				}
			case "identity", "session", "message", "file":
				cells, err := row.Values.Decode[cells]()
				if err != nil {
					return nil, err
				}
				raw := cells[primary.ID]
				for _, val := range decodeCellStrings(raw, primary.Config.Multiple) {
					switch primary.Kind {
					case "identity":
						if canonical, ref, err := uri.NormalizeIdentityURI(val); err == nil && canReadChannel(p.principal, ref.ChannelID) {
							extraIdentities[canonical] = struct{}{}
						}
					case "session":
						if ref, err := uri.ParseSessionURI(val); err == nil && canReadChannel(p.principal, ref.ChannelID) {
							extraSessions[model.SessionRef{ChannelID: base.ChannelID(ref.ChannelID), SessionID: ref.SessionID}] = struct{}{}
						}
					case "message":
						if ref, err := uri.ParseMessageURI(val); err == nil && canReadChannel(p.principal, ref.ChannelID) {
							extraSessions[model.SessionRef{ChannelID: base.ChannelID(ref.ChannelID), SessionID: ref.SessionID}] = struct{}{}
						}
					case "file":
						if id := base.WorkspaceNodeID(val); id.Validate() == nil {
							extraFiles[id] = struct{}{}
						}
					}
				}
			}
		}
	}

	authIdentities := make([]string, 0, len(set.identities))
	fetchIdentityURIs := make([]string, 0, len(set.identities)+len(extraIdentities))
	seenFetchID := map[string]bool{}
	needChannelNames := map[base.ChannelID]struct{}{}
	for u := range set.identities {
		canonical, ref, err := uri.NormalizeIdentityURI(u)
		if err != nil || !canReadChannel(p.principal, ref.ChannelID) {
			continue
		}
		authIdentities = append(authIdentities, canonical)
		chID := base.ChannelID(ref.ChannelID)
		if _, ok := p.channelNames[chID]; !ok {
			needChannelNames[chID] = struct{}{}
		}
		if !p.identitiesFetched[canonical] && !seenFetchID[canonical] {
			seenFetchID[canonical] = true
			fetchIdentityURIs = append(fetchIdentityURIs, canonical)
		}
	}
	for u := range extraIdentities {
		if !p.identitiesFetched[u] && !seenFetchID[u] {
			seenFetchID[u] = true
			fetchIdentityURIs = append(fetchIdentityURIs, u)
		}
	}
	for chunk := range slices.Chunk(fetchIdentityURIs, refBatchChunkSize) {
		loaded, err := p.WorkspaceIdentitiesByURI(chunk)
		if err != nil {
			return nil, err
		}
		for _, u := range chunk {
			p.identitiesFetched[u] = true
			if detail, ok := loaded[u]; ok {
				p.identities[u] = detail
			}
		}
	}
	if len(needChannelNames) > 0 {
		for chunk := range slices.Chunk(slices.Collect(maps.Keys(needChannelNames)), refBatchChunkSize) {
			loaded, err := p.WorkspaceChannelNames(chunk)
			if err != nil {
				return nil, err
			}
			for _, chID := range chunk {
				p.channelNames[chID] = loaded[chID]
			}
		}
	}

	authSessions := make([]model.SessionRef, 0, len(set.sessions))
	fetchSessions := make([]model.SessionRef, 0, len(set.sessions)+len(extraSessions))
	seenFetchSess := map[model.SessionRef]bool{}
	for key := range set.sessions {
		if !canReadChannel(p.principal, string(key.ChannelID)) {
			continue
		}
		authSessions = append(authSessions, key)
		if !p.sessionsFetched[key] && !seenFetchSess[key] {
			seenFetchSess[key] = true
			fetchSessions = append(fetchSessions, key)
		}
	}
	for key := range extraSessions {
		if !p.sessionsFetched[key] && !seenFetchSess[key] {
			seenFetchSess[key] = true
			fetchSessions = append(fetchSessions, key)
		}
	}
	for chunk := range slices.Chunk(fetchSessions, refBatchChunkSize) {
		loaded, err := p.WorkspaceSessionLabels(chunk)
		if err != nil {
			return nil, err
		}
		for _, key := range chunk {
			p.sessionsFetched[key] = true
			if label, ok := loaded[key]; ok {
				p.sessionLabels[key] = label
			}
		}
	}

	fetchFiles := make([]base.WorkspaceNodeID, 0, len(set.files)+len(extraFiles))
	seenFetchFile := map[base.WorkspaceNodeID]bool{}
	for id := range set.files {
		if !p.filesFetched[id] && !seenFetchFile[id] {
			seenFetchFile[id] = true
			fetchFiles = append(fetchFiles, id)
		}
	}
	for id := range extraFiles {
		if !p.filesFetched[id] && !seenFetchFile[id] {
			seenFetchFile[id] = true
			fetchFiles = append(fetchFiles, id)
		}
	}
	for chunk := range slices.Chunk(fetchFiles, refBatchChunkSize) {
		loaded, err := p.WorkspaceNodesWithPaths(chunk)
		if err != nil {
			return nil, err
		}
		for _, id := range chunk {
			p.filesFetched[id] = true
			if info, ok := loaded[id]; ok {
				p.files[id] = info
			}
		}
	}

	fetchPrincipals := make([]string, 0, len(set.principals)+len(extraPrincipals))
	seenFetchPrincipal := map[string]bool{}
	for id := range set.principals {
		if !p.principalsFetched[id] && !seenFetchPrincipal[id] {
			seenFetchPrincipal[id] = true
			fetchPrincipals = append(fetchPrincipals, id)
		}
	}
	for id := range extraPrincipals {
		if !p.principalsFetched[id] && !seenFetchPrincipal[id] {
			seenFetchPrincipal[id] = true
			fetchPrincipals = append(fetchPrincipals, id)
		}
	}
	for chunk := range slices.Chunk(fetchPrincipals, refBatchChunkSize) {
		loaded, err := p.WorkspacePrincipalNames(chunk)
		if err != nil {
			return nil, err
		}
		for _, id := range chunk {
			p.principalsFetched[id] = true
			if name, ok := loaded[id]; ok {
				p.principals[id] = name
			}
		}
	}

	if len(set.attachments) > 0 {
		fetchAttachments := make([]base.FileID, 0, len(set.attachments))
		for id := range set.attachments {
			if !p.attachmentsFetched[id] {
				fetchAttachments = append(fetchAttachments, id)
			}
		}
		for chunk := range slices.Chunk(fetchAttachments, refBatchChunkSize) {
			loaded, err := p.WorkspaceFilesByID(chunk)
			if err != nil {
				return nil, err
			}
			for _, id := range chunk {
				p.attachmentsFetched[id] = true
				if info, ok := loaded[id]; ok {
					p.attachments[id] = info
				}
			}
		}
	}

	out := &model.WorkspaceRefs{}
	for _, u := range authIdentities {
		detail, ok := p.identities[u]
		if !ok {
			continue
		}
		if out.Identities == nil {
			out.Identities = map[string]model.IdentityRefSummary{}
		}
		out.Identities[u] = model.IdentityRefSummary{
			Kind:        detail.Kind,
			Name:        detail.Name,
			ChannelID:   detail.ChannelID,
			ChannelName: p.channelNames[detail.ChannelID],
			SourceID:    detail.SourceID,
			AvatarURL:   detail.AvatarURL,
		}
	}
	for _, key := range authSessions {
		label, ok := p.sessionLabels[key]
		if !ok || (label.Name == "" && label.ChannelName == "") {
			continue
		}
		if out.Sessions == nil {
			out.Sessions = map[string]model.SessionRefSummary{}
		}
		out.Sessions[set.sessions[key]] = model.SessionRefSummary{
			ChannelID:   string(key.ChannelID),
			SessionID:   key.SessionID,
			Name:        label.Name,
			ChannelName: label.ChannelName,
		}
	}
	for id := range set.files {
		info, ok := p.files[id]
		if !ok {
			continue
		}
		if out.Files == nil {
			out.Files = map[base.WorkspaceNodeID]model.FileRefSummary{}
		}
		out.Files[id] = model.FileRefSummary{
			Path: info.Path,
			Kind: info.Kind,
		}
	}
	for id := range set.attachments {
		if out.Attachments == nil {
			out.Attachments = map[base.FileID]model.AttachmentRefSummary{}
		}
		f, ok := p.attachments[id]
		if !ok {
			out.Attachments[id] = model.AttachmentRefSummary{
				ID:     id,
				Status: "missing",
				Kind:   model.FileKindOther,
				URL:    "/files/" + string(id),
			}
			continue
		}
		kind := model.ClassifyFileKind(f.MimeType, f.Ext)
		summary := model.AttachmentRefSummary{
			ID:       f.ID,
			Name:     f.Name,
			Ext:      f.Ext,
			MimeType: f.MimeType,
			Size:     f.Size,
			Status:   model.FileStatusLabel(f.Status),
			Kind:     kind,
			URL:      "/files/" + string(f.ID),
		}
		if f.Role == model.FileRoleManaged && f.Status == model.FileStatusSuccess && kind == model.FileKindImage {
			summary.ThumbURL = "/files/" + string(f.ID) + "?w=192"
		}
		out.Attachments[id] = summary
	}
	for tid, rowSet := range set.rows {
		t := targetTables[tid]
		if t == nil {
			continue
		}
		for rid := range rowSet {
			row, ok := p.fetched[tid][rid]
			if !ok {
				continue
			}
			title, err := t.Title(row, p)
			if err != nil {
				return nil, err
			}
			if out.Rows == nil {
				out.Rows = map[base.WorkspaceRowID]model.RowRefSummary{}
			}
			out.Rows[rid] = model.RowRefSummary{
				TableID: tid,
				Title:   title,
			}
		}
	}
	if len(set.options) > 0 {
		out.Options = maps.Clone(set.options)
	}
	for id := range set.principals {
		name, ok := p.principals[id]
		if !ok || name == "" {
			continue
		}
		if out.Principals == nil {
			out.Principals = map[string]model.PrincipalRefSummary{}
		}
		out.Principals[id] = model.PrincipalRefSummary{Name: name}
	}
	if out.Empty() {
		return nil, nil
	}
	return out, nil
}

// preloadTableRows preloads primary or selected field references into p's caches for callers
// such as titleWhere and IdentityReferencesMany without allocating a response dictionary.
func (p *readProjection) preloadTableRows(t *writeTable, rows []model.WorkspaceRow, fieldIDs []base.WorkspaceFieldID) error {
	if len(rows) == 0 || len(fieldIDs) == 0 {
		return nil
	}
	set := newRefSet()
	var fields []model.TableField
	for _, f := range t.Definition().Fields {
		if slices.Contains(fieldIDs, f.ID) {
			fields = append(fields, f)
		}
	}
	for _, row := range rows {
		var rowCells cells
		var decoded bool
		for _, f := range fields {
			switch f.Kind {
			case "createdBy":
				set.AddPrincipal(row.CreatedBy)
			case "updatedBy":
				set.AddPrincipal(row.UpdatedBy)
			case "identity", "session", "message", "file", "relation", "attachment":
				if !decoded {
					var err error
					rowCells, err = row.Values.Decode[cells]()
					if err != nil {
						return err
					}
					decoded = true
				}
				set.AddCell(f, rowCells[f.ID])
			}
		}
	}
	_, err := p.Resolve(set)
	return err
}

// ResolveRefs batch-resolves up to 200 canonical morning:// URIs under the caller's read scope.
func (s *Service) ResolveRefs(ctx context.Context, uris []string) (model.WorkspaceRefs, error) {
	principal, err := authorizeRead(ctx)
	if err != nil {
		return model.WorkspaceRefs{}, err
	}
	if len(uris) > maxResolveRefsURI {
		return model.WorkspaceRefs{}, errors.ErrInvalidArgument.New("At most 200 URIs may be resolved per request")
	}
	if len(uris) == 0 {
		return model.WorkspaceRefs{}, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var resolved *model.WorkspaceRefs
	err = s.store.WorkspaceSnapshot(ctx, func(tx *db.WorkspaceTx) error {
		u := transactionTables(tx)
		p := s.projection(u, principal)
		set := newRefSet()
		set.AddURIs(uris)
		var resolveErr error
		resolved, resolveErr = p.Resolve(set)
		return resolveErr
	})
	if ctx.Err() != nil {
		return model.WorkspaceRefs{}, ctx.Err()
	}
	if err != nil {
		return model.WorkspaceRefs{}, err
	}
	if resolved == nil {
		return model.WorkspaceRefs{}, nil
	}
	return *resolved, nil
}
