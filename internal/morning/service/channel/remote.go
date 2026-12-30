package channel

import (
	"context"
	"encoding/base64"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/base/channelclient"
	"github.com/vibeidle/morning/internal/base/event"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// RemoteChannels exposes Channel routes independently of local source clients.
type RemoteChannels interface {
	DeleteRemoteChannel(context.Context, base.ChannelID) error
	RemoteCatalog() []model.RemoteChannel
	RemoteRequest(context.Context, base.ChannelID, string, *http.Request) (*http.Response, error)
}

// RemotePinnedRequester is optionally implemented by RemoteChannels to pin one live connection
// for the entire duration of a cross-device L1 directory sync.
type RemotePinnedRequester interface {
	RemotePinnedSession(context.Context, base.ChannelID) (base.MorningID, func(*http.Request) (*http.Response, error), error)
}

// SetRemotes injects link routing during assembly, before serving requests.
func (s *Service) SetRemotes(remotes RemoteChannels) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.remotes = remotes
}

func (s *Service) remoteChannels() RemoteChannels {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.remotes
}

func (s *Service) remoteCatalog() []model.RemoteChannel {
	remotes := s.remoteChannels()
	if remotes == nil {
		return nil
	}
	return remotes.RemoteCatalog()
}

// AdvertisementChanges closes when local advertised state changes. Read it before taking a snapshot.
func (s *Service) AdvertisementChanges() <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.advertisementChanged
}

// notifyAdvertisements broadcasts under mu without retaining intermediate snapshots.
func (s *Service) notifyAdvertisements() {
	close(s.advertisementChanged)
	s.advertisementChanged = make(chan struct{})
}

// Advertisements returns only local owner declarations; the link service owns remote candidates.
func (s *Service) Advertisements(ctx context.Context) ([]model.RemoteChannel, error) {
	local, err := s.store.Morning(ctx)
	if err != nil {
		return nil, err
	}
	result := []model.RemoteChannel{}
	page := model.Page{Limit: 500}
	for {
		rows, err := s.ListChannels(ctx, page)
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			if row.MorningID != local.ID {
				continue
			}
			tools, online, failure, err := s.Tools(ctx, row.ID)
			if err != nil {
				return nil, err
			}
			hasBackup := row.MessageBackupEnabled && s.hasLocalBackup(ctx, row.ID)
			result = append(result, model.RemoteChannel{Channel: row, MorningName: local.Name, Tools: tools, Online: online, HasOwnerBackup: hasBackup, ToolsError: failure})
		}
		if len(rows) < 500 {
			return result, nil
		}
		page.After = string(rows[len(rows)-1].ID)
	}
}

func (s *Service) remoteRow(ctx context.Context, id base.ChannelID) (model.Channel, bool, error) {
	row, err := s.store.Channel(ctx, string(id))
	if err != nil {
		return row, false, err
	}
	local, err := s.store.Morning(ctx)
	if err != nil {
		return row, false, err
	}
	remote := row.MorningID != local.ID
	if remote {
		if enabled, err := s.store.IsChannelEnabled(ctx, row); err != nil {
			return row, true, err
		} else if !enabled {
			return model.Channel{}, true, errors.ErrNotFound
		}
		if p := auth.FromContext(ctx); p != nil && !p.CanReadChannel(string(id)) {
			return row, true, errors.ErrPermissionDenied
		}
	}
	return row, remote, nil
}

func remotePath(id base.ChannelID, parts ...string) string {
	var path strings.Builder
	path.WriteString("/api/v1/channels/" + url.PathEscape(string(id)))
	for _, part := range parts {
		path.WriteString("/" + url.PathEscape(part))
	}
	return path.String()
}

// remoteJSON reads existing HTTP response fields. Directory/source DTOs share their declared field contract;
// trusted ownership is added locally, and no returned source record is persisted.
func (s *Service) remoteJSON(ctx context.Context, id base.ChannelID, path string, query url.Values, output any) error {
	return s.remoteSourceJSON(ctx, id, path, query, output, nil)
}

func (s *Service) remoteSourceJSON(ctx context.Context, id base.ChannelID, path string, query url.Values, output any, backup *bool) error {
	if p := auth.FromContext(ctx); p != nil && !p.CanReadChannel(string(id)) {
		return errors.ErrPermissionDenied
	}
	remotes := s.remoteChannels()
	if remotes == nil {
		return errors.ErrUnavailable
	}
	ctx, cancel := context.WithTimeout(ctx, s.timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", "http://link"+path+"?"+query.Encode(), nil)
	if err != nil {
		return err
	}
	response, err := remotes.RemoteRequest(ctx, id, "", req)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		raw, readErr := io.ReadAll(io.LimitReader(response.Body, (1<<20)+1))
		var envelope struct {
			Code    *string        `json:"code"`
			Data    jsontext.Value `json:"data"`
			Message string         `json:"message"`
		}
		code := ""
		if readErr == nil && len(raw) <= 1<<20 && json.Unmarshal(raw, &envelope) == nil && envelope.Code != nil {
			code = *envelope.Code
		}
		return channelclient.RemoteHTTPError(response.StatusCode, code, envelope.Data, envelope.Message)
	}
	raw, err := io.ReadAll(io.LimitReader(response.Body, (4<<20)+1))
	if err != nil {
		return errors.ErrUpstream.Wrap(err, "Cannot read remote Channel response.")
	}
	var envelope struct {
		Code *string        `json:"code"`
		Data jsontext.Value `json:"data"`
	}
	if len(raw) > 4<<20 || json.Unmarshal(raw, &envelope) != nil || envelope.Code == nil || *envelope.Code != "ok" || json.Unmarshal(envelope.Data, output) != nil {
		return errors.ErrUpstream.New("Invalid remote Channel response.")
	}
	if backup != nil {
		*backup = strings.EqualFold(response.Header.Get("X-Morning-Source"), "backup")
	}
	return nil
}

func remotePage(after, before string, limit int) url.Values {
	q := url.Values{}
	if after != "" {
		q.Set("after", after)
	}
	if before != "" {
		q.Set("before", before)
	}
	if limit != 0 {
		q.Set("limit", strconv.Itoa(limit))
	}
	return q
}

// Directory services use business positions; the existing HTTP API wraps them with its path scope.
func remoteDirectoryPage(path, after, before string, limit int) url.Values {
	cursor := func(key string) string {
		if key == "" || key == "END" {
			return key
		}
		decoded, _ := url.PathUnescape(path)
		raw, _ := json.Marshal([3]string{"1", decoded, key})
		return base64.RawURLEncoding.EncodeToString(raw)
	}
	return remotePage(cursor(after), cursor(before), limit)
}

func (s *Service) remoteContacts(ctx context.Context, id base.ChannelID, q model.ContactFilter) ([]model.Contact, int64, error) {
	path := remotePath(id, "contacts")
	query := remoteDirectoryPage(path, q.After, q.Before, q.Limit)
	for key, value := range map[string]string{"keyword": q.Keyword, "phone": q.Phone, "email": q.Email, "company": q.Company, "department": q.Department, "job": q.Job} {
		if value != "" {
			query.Set(key, value)
		}
	}
	if q.IsContact != nil {
		query.Set("isContact", strconv.FormatBool(*q.IsContact))
	}
	var page struct {
		Items []channelclient.ContactResp `json:"items"`
		Total int64                       `json:"total"`
	}
	if err := s.remoteJSON(ctx, id, path, query, &page); err != nil {
		return nil, 0, err
	}
	rows := make([]model.Contact, 0, len(page.Items))
	for _, v := range page.Items {
		row, err := ContactValue(v, id)
		if err != nil {
			return nil, 0, sourceError(err)
		}
		rows = append(rows, row)
	}
	return rows, page.Total, nil
}

func (s *Service) remoteGroups(ctx context.Context, id base.ChannelID, q model.GroupFilter) ([]model.Group, int64, error) {
	path := remotePath(id, "groups")
	query := remoteDirectoryPage(path, q.After, q.Before, q.Limit)
	query.Set("keyword", q.Keyword)
	var page struct {
		Items []channelclient.GroupResp `json:"items"`
		Total int64                     `json:"total"`
	}
	if err := s.remoteJSON(ctx, id, path, query, &page); err != nil {
		return nil, 0, err
	}
	rows := make([]model.Group, 0, len(page.Items))
	for _, v := range page.Items {
		row, err := GroupValue(v, id)
		if err != nil {
			return nil, 0, sourceError(err)
		}
		rows = append(rows, row)
	}
	return rows, page.Total, nil
}

func (s *Service) remoteMembers(ctx context.Context, id base.ChannelID, group, key string, q model.Page, flush bool) ([]model.GroupMember, int64, error) {
	path := remotePath(id, "groups", group, "members")
	query := remoteDirectoryPage(path, q.After, q.Before, q.Limit)
	query.Set("contactID", key)
	query.Set("flush", strconv.FormatBool(flush))
	var page struct {
		Items []channelclient.GroupMemberResp `json:"items"`
		Total int64                           `json:"total"`
	}
	if err := s.remoteJSON(ctx, id, path, query, &page); err != nil {
		return nil, 0, err
	}
	rows := make([]model.GroupMember, 0, len(page.Items))
	for _, v := range page.Items {
		row, err := GroupMemberValue(v, id, group)
		if err != nil {
			return nil, 0, sourceError(err)
		}
		rows = append(rows, row)
	}
	return rows, page.Total, nil
}

func (s *Service) remoteMemberViews(ctx context.Context, id base.ChannelID, group, key, keyword, filter string, q model.Page, flush bool) ([]model.GroupMemberView, int64, error) {
	path := remotePath(id, "groups", group, "members")
	query := remoteDirectoryPage(path, q.After, q.Before, q.Limit)
	if key != "" {
		query.Set("contactID", key)
	}
	if flush {
		query.Set("flush", "true")
	}
	if keyword != "" {
		query.Set("keyword", keyword)
	}
	if filter != "" {
		query.Set("filter", filter)
	}
	var page struct {
		Items []struct {
			channelclient.GroupMemberResp
			IdentityURI string `json:"identityURI"`
			AvatarURL   string `json:"avatarURL"`
			IsFriend    bool   `json:"isFriend"`
			Role        string `json:"role"`
		} `json:"items"`
		Total int64 `json:"total"`
	}
	if err := s.remoteJSON(ctx, id, path, query, &page); err != nil {
		return nil, 0, err
	}
	rows := make([]model.GroupMemberView, 0, len(page.Items))
	for _, v := range page.Items {
		row, err := GroupMemberValue(v.GroupMemberResp, id, group)
		if err != nil {
			return nil, 0, sourceError(err)
		}
		rows = append(rows, model.GroupMemberView{
			Member:      row,
			IdentityURI: v.IdentityURI,
			AvatarURL:   v.AvatarURL,
			IsFriend:    v.IsFriend,
			Role:        v.Role,
		})
	}
	return rows, page.Total, nil
}

type remoteTransport struct {
	remotes RemoteChannels
	id      base.ChannelID
}

func (t remoteTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Method != "POST" || r.URL.Path != "/call" {
		return nil, errors.ErrPermissionDenied
	}
	req := r.Clone(r.Context())
	req.URL = r.URL.Clone()
	req.URL.Path = remotePath(t.id, "call")
	// Public call DTO carries the call ID in a header, unlike the source protocol body.
	var input channelclient.ToolRequest
	if err := json.UnmarshalRead(io.LimitReader(r.Body, (1<<20)+1), &input); err != nil {
		return nil, errors.ErrInvalidArgument
	}
	raw, err := json.Marshal(struct {
		Name      string         `json:"name"`
		Arguments jsontext.Value `json:"arguments"`
		Stream    bool           `json:"stream"`
	}{input.Name, input.Arguments, input.Stream})
	if err != nil {
		return nil, err
	}
	req.Body = io.NopCloser(strings.NewReader(string(raw)))
	req.ContentLength = int64(len(raw))
	req.GetBody = nil
	req.Header.Set("X-Call-ID", input.CallID)
	return t.remotes.RemoteRequest(r.Context(), t.id, input.Name, req)
}

type remoteChannelDeleterWithOptions interface {
	DeleteRemoteChannelWithOptions(context.Context, base.ChannelID, model.DeleteRemoteChannelOptions) error
}

// DeleteRemoteChannel deletes an offline remote row; the entry point requires administration.
func (s *Service) DeleteRemoteChannel(ctx context.Context, id base.ChannelID) error {
	return s.DeleteRemoteChannelWithOptions(ctx, id, model.DeleteRemoteChannelOptions{})
}

// DeleteRemoteChannelWithOptions deletes an offline remote row (including disabled and undecided channels),
// clearing conversation/stat caches and directory sync runtime state after commit.
func (s *Service) DeleteRemoteChannelWithOptions(ctx context.Context, id base.ChannelID, opts model.DeleteRemoteChannelOptions) error {
	row, err := s.store.Channel(ctx, string(id))
	if err != nil {
		return err
	}
	local, err := s.store.Morning(ctx)
	if err != nil {
		return err
	}
	if row.MorningID == local.ID {
		return errors.ErrInvalidArgument.New("Only offline remote Channels can be deleted.")
	}
	if s.IsOnline(id) {
		return errors.ErrConflict.New("Remote Channel is online.")
	}
	return s.deleteRemoteChannelChecked(ctx, id, opts)
}

func (s *Service) deleteRemoteChannelChecked(ctx context.Context, id base.ChannelID, opts model.DeleteRemoteChannelOptions) error {
	if remotes := s.remoteChannels(); remotes != nil {
		if withOpts, ok := remotes.(remoteChannelDeleterWithOptions); ok {
			if err := withOpts.DeleteRemoteChannelWithOptions(ctx, id, opts); err != nil {
				return err
			}
		} else {
			if opts.RequireDetached {
				return errors.ErrUnavailable.New("Detached channel verification is unavailable.")
			}
			if err := remotes.DeleteRemoteChannel(ctx, id); err != nil {
				return err
			}
		}
		s.sessionTargets.SetBackupEnabled(id, false)
		s.invalidateChannelCaches(id)
		s.clearDirectorySyncRuntime(id)
		s.publishChannelRemoved(id)
		return nil
	}
	if err := s.store.DeleteRemoteChannelWithOptions(ctx, id, opts); err != nil {
		return err
	}
	s.sessionTargets.SetBackupEnabled(id, false)
	s.invalidateChannelCaches(id)
	s.clearDirectorySyncRuntime(id)
	s.publishChannelRemoved(id)
	return nil
}

// DeleteChannelWithOptions deletes an offline local or remote Channel with optional entity and backup cleanup.
// Online or connecting Channels return 409 Conflict. Managed local Agent Channels are disabled, deleted, and detached under the agent mutex.
func (s *Service) DeleteChannelWithOptions(ctx context.Context, id base.ChannelID, opts model.DeleteRemoteChannelOptions) error {
	row, err := s.store.Channel(ctx, string(id))
	if err != nil {
		return err
	}
	local, err := s.store.Morning(ctx)
	if err != nil {
		return err
	}
	if s.IsOnline(id) {
		return errors.ErrConflict.New("Channel is online.")
	}
	if row.MorningID != local.ID {
		return s.deleteRemoteChannelChecked(ctx, id, opts)
	}

	_, agentEnabled, managedInSetting := s.localAgentChannelInfo(ctx, row)
	deleteLocal := func(delCtx context.Context) error {
		return s.deleteLocalChannelSerialized(delCtx, row, opts)
	}
	if deleter := s.localAgentDeleter.Load(); deleter != nil {
		if managedInSetting || agentEnabled {
			return (*deleter)(ctx, id, deleteLocal)
		}
	} else if agentEnabled {
		return errors.ErrConflict.New("Local Agent supervisor is unavailable; disable the local Agent before deleting this Channel.")
	}
	return deleteLocal(ctx)
}

func (s *Service) deleteLocalChannelSerialized(ctx context.Context, row model.Channel, opts model.DeleteRemoteChannelOptions) error {
	id := row.ID
	releaseLocal, err := s.acquire(ctx, "local\x00"+row.ChannelType+"\x00"+row.AccountID, true)
	if err != nil {
		return err
	}
	defer releaseLocal()

	if phase, _ := s.LocalStatus(id); phase == "starting" || phase == "online" || phase == "restarting" {
		if err := s.StopLocal(ctx, id); err != nil && !errors.Is(err, errors.ErrNotFound) {
			return errors.ErrConflict.Wrap(err, "Cannot stop local Channel process before deletion.")
		}
	}

	releaseReg, err := s.acquire(ctx, "register\x00"+row.ChannelType+"\x00"+row.AccountID, true)
	if err != nil {
		return err
	}
	defer releaseReg()

	releaseRegID, err := s.acquire(ctx, "register-id\x00"+string(id), true)
	if err != nil {
		return err
	}
	defer releaseRegID()

	s.mu.Lock()
	if s.deleting[id] {
		s.mu.Unlock()
		return errors.ErrConflict.New("Channel deletion is already in progress.")
	}
	existing := s.bindings[id]
	if existing != nil && (existing.online || existing.connecting || existing.alive()) {
		s.mu.Unlock()
		return errors.ErrConflict.New("Channel is online.")
	}
	s.mu.Unlock()

	if existing != nil {
		existing.commit.Lock()
		defer existing.commit.Unlock()
	}

	var replacedSession liveSession
	s.mu.Lock()
	if s.deleting[id] {
		s.mu.Unlock()
		return errors.ErrConflict.New("Channel deletion is already in progress.")
	}
	cur := s.bindings[id]
	if cur != nil && (cur.online || cur.connecting || cur.alive()) {
		s.mu.Unlock()
		return errors.ErrConflict.New("Channel is online.")
	}
	s.deleting[id] = true
	if cur != nil {
		cur.cancel()
		replacedSession = cur.session
		delete(s.bindings, id)
	}
	beforeHook := s.beforeLocalDelete
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.deleting, id)
		s.mu.Unlock()
	}()
	if replacedSession != nil {
		_ = replacedSession.Close()
	}
	if beforeHook != nil {
		beforeHook(id)
	}

	if opts.DeleteBackup {
		if s.backups != nil {
			if err := s.DeleteMessageBackup(ctx, id); err != nil {
				return err
			}
		}
	} else {
		s.detachMessageBackup(id)
	}

	if err := s.store.DeleteLocalChannelWithOptions(ctx, id, opts); err != nil {
		return err
	}
	s.CancelOfflineTimer(id)
	s.mu.Lock()
	delete(s.children, id)
	delete(s.tools, id)
	s.notifyAdvertisements()
	s.mu.Unlock()
	s.sessionTargets.SetBackupEnabled(id, false)
	s.invalidateChannelCaches(id)
	s.clearDirectorySyncRuntime(id)
	s.publishChannelRemoved(id)
	return nil
}

// ChannelDeletePreview returns deterministic status, counts, backup footprint, and reference impact before deleting a Channel.
func (s *Service) ChannelDeletePreview(ctx context.Context, id base.ChannelID) (model.ChannelDeletePreview, error) {
	preview, err := s.store.ChannelDeletePreview(ctx, id)
	if err != nil {
		return model.ChannelDeletePreview{}, err
	}
	row, err := s.store.Channel(ctx, string(id))
	if err != nil {
		return model.ChannelDeletePreview{}, err
	}
	preview.Online = s.IsOnline(id)
	if !preview.Remote {
		isAgent, agentEnabled, _ := s.localAgentChannelInfo(ctx, row)
		preview.LocalAgent = isAgent
		preview.LocalAgentEnabled = agentEnabled
		hasBackup, backupBytes := s.backupFootprint(id)
		preview.HasBackup = hasBackup
		preview.BackupBytes = backupBytes
	}
	return preview, nil
}

func (s *Service) publishChannelRemoved(id base.ChannelID) {
	if s.events == nil || id == "" {
		return
	}
	data, err := json.Marshal(struct {
		ChannelID string `json:"channelID"`
	}{ChannelID: string(id)})
	if err != nil {
		return
	}
	_, _ = s.events.Publish(context.Background(), event.Event{
		ChannelID: string(id),
		Type:      event.ChannelRemoved,
		Time:      time.Now().UTC(),
		Data:      jsontext.Value(data),
	})
}

// remoteSessionValue retains the owning instance's progress without opening a local backup.
func remoteSessionValue(raw jsontext.Value, id base.ChannelID) (model.Session, error) {
	var source channelclient.SessionResp
	var extra struct {
		ChannelID *base.ChannelID `json:"channelID"`
		Backup    *struct {
			Total           *int64    `json:"total"`
			MessageCount    int64     `json:"messageCount"`
			HistoryThrough  time.Time `json:"historyThrough"`
			HistoryComplete bool      `json:"historyComplete"`
			RecentThrough   time.Time `json:"recentThrough"`
			UpdatedAt       time.Time `json:"updatedAt"`
		} `json:"backup"`
	}
	if json.Unmarshal(raw, &source) != nil || json.Unmarshal(raw, &extra) != nil || extra.ChannelID != nil && *extra.ChannelID != id {
		return model.Session{}, errors.ErrUpstream
	}
	row, err := SessionValue(source, id)
	if p := extra.Backup; p != nil {
		row.Backup = &model.SessionBackup{Total: p.Total, MessageCount: p.MessageCount, HistoryThrough: p.HistoryThrough, HistoryComplete: p.HistoryComplete, RecentThrough: p.RecentThrough, UpdatedAt: p.UpdatedAt}
	}
	return row, sourceError(err)
}
