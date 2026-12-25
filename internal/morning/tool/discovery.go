package tool

import (
	"context"
	"encoding/base64"
	"encoding/json/v2"
	"slices"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

// Sources provides the source catalog needed to configure Automations, without treating contact or group IDs as session IDs.
type Sources interface {
	GetChannel(context.Context, string) (model.Channel, error)
	ListChannels(context.Context, model.Page) ([]model.Channel, error)
	GetContact(context.Context, string, string, bool) (model.Contact, error)
	GetGroup(context.Context, string, string, bool) (model.Group, error)
	GetSession(context.Context, base.ChannelID, string) (model.Session, error)
	ListContacts(context.Context, string, model.ContactFilter) ([]model.Contact, int64, error)
	ListGroups(context.Context, string, model.GroupFilter) ([]model.Group, int64, error)
	ListSessions(context.Context, base.ChannelID, string, string, string, int) (model.SessionPage, error)
}

func discoveryChannel(ctx context.Context, sources Sources, id base.ChannelID) error {
	if err := id.Validate(); err != nil {
		return err
	}
	_, err := sources.GetChannel(ctx, string(id))
	return err
}

type discoveryPage[T any] struct {
	// Items contains this page's resources; an empty page is [].
	Items []T `json:"items"`
	// Pagination contains both boundary positions and continuation flags.
	Pagination base.Pagination `json:"pagination"`
	// Total is the current directory count, omitted rather than reported as zero when unknown at the source.
	Total *int64 `json:"total,omitempty"`
}

type channelOutput struct {
	// MorningID identifies the owning instance.
	MorningID base.MorningID `json:"morningID"`
	// Alias is the optional local reference.
	Alias string `json:"alias"`
	// DisplayName is the source nickname.
	DisplayName string `json:"displayName"`
	// MessageBackupEnabled indicates whether the Channel has message backup enabled.
	MessageBackupEnabled bool `json:"messageBackupEnabled"`
	// ID is the morning Channel ID used for later queries and Automation source rules.
	ID base.ChannelID `json:"id"`
	// ChannelType is the source type.
	ChannelType string `json:"channelType"`
	// AccountID is the adapter account identity, not necessarily the account's own contact ID.
	AccountID string `json:"accountID"`
	// SelfID is the self identity explicitly supplied by the source; empty means unknown.
	SelfID string `json:"selfID"`
	// Name is the owner-set reference name.
	Name string `json:"name"`
	// Comment is the user-configured account note.
	Comment string `json:"comment"`
}

type contactOutput struct {
	// ID is the source contact identity, never a session ID.
	ID string `json:"id"`
	// ChannelID identifies the owning account.
	ChannelID base.ChannelID `json:"channelID"`
	// Name is the source display name.
	Name string `json:"name"`
	// Remark is the account-configured note.
	Remark string `json:"remark"`
	// Company is source company information to distinguish contacts with identical names.
	Company string `json:"company"`
	// Department is the source department.
	Department string `json:"department"`
	// Job is the source job title.
	Job string `json:"job"`
	// IsContact indicates a source-confirmed address book relationship.
	IsContact bool `json:"isContact"`
}

type contactDetailOutput struct {
	contactOutput
	// AvatarURL is the source contact avatar URL when present.
	AvatarURL string `json:"avatarURL,omitempty"`
	// Signature is the source personal signature when present.
	Signature string `json:"signature,omitempty"`
	// Country is the source country when present.
	Country string `json:"country,omitempty"`
	// Province is the source province or region when present.
	Province string `json:"province,omitempty"`
	// City is the source city when present.
	City string `json:"city,omitempty"`
	// Labels are the source labels when present.
	Labels []string `json:"labels,omitempty"`
	// Phones are the source phone numbers when present.
	Phones []string `json:"phones,omitempty"`
	// Emails are the source email addresses when present.
	Emails []string `json:"emails,omitempty"`
	// Description is the source note description extracted from payload when present.
	Description string `json:"description,omitempty"`
}

const maxGroupAnnouncementRunes = 4000

type groupOutput struct {
	// ID is the source group identity, never a session ID.
	ID string `json:"id"`
	// ChannelID identifies the owning account.
	ChannelID base.ChannelID `json:"channelID"`
	// Name is the source group name.
	Name string `json:"name"`
	// Remark is the account-configured group note.
	Remark string `json:"remark"`
	// OwnerID is the known group owner's contact identity; empty means unknown.
	OwnerID string `json:"ownerID"`
}

type groupDetailOutput struct {
	groupOutput
	// AvatarURL is the source group avatar URL when present.
	AvatarURL string `json:"avatarURL,omitempty"`
	// Announcement is the source group announcement when present, truncated to maxGroupAnnouncementRunes runes.
	Announcement string `json:"announcement,omitempty"`
	// AnnouncementTruncated indicates Announcement exceeded maxGroupAnnouncementRunes runes and was truncated.
	AnnouncementTruncated bool `json:"announcementTruncated,omitzero"`
}

type sessionOutput struct {
	// ID is the actual session ID used in SessionRules and message queries.
	ID string `json:"id"`
	// ChannelID identifies the owning account.
	ChannelID base.ChannelID `json:"channelID"`
	// Name is the session name, never an identity key.
	Name string `json:"name"`
	// ContactID is the contact explicitly associated by the source; empty means unknown.
	ContactID string `json:"contactID"`
	// GroupID is the group explicitly associated by the source; empty means unknown.
	GroupID string `json:"groupID"`
	// LastMessageTime is the source latest-message time in the service TZ, omitted when unknown.
	LastMessageTime time.Time `json:"lastMessageTime,omitzero"`
}

// discoveryList cursors belong only to their specific tool and cannot be mixed with HTTP list cursors.
func discoveryList[T any](scope, after, before string, limit int, fetch func(model.Page) ([]T, error), key func(T) string) ([]T, base.Pagination, error) {
	return readDiscoveryList(scope, after, before, limit, fetch, key, base.ValidKey)
}

func readDiscoveryList[T any](scope, after, before string, limit int, fetch func(model.Page) ([]T, error), key func(T) string, valid func(string) bool) ([]T, base.Pagination, error) {
	p := model.Page{Limit: limit}
	meta := base.Pagination{}
	if after == "END" || len(after) > 8192 || len(before) > 8192 {
		return nil, meta, errors.ErrInvalidArgument
	}
	decode := func(raw string) (string, error) {
		if raw == "END" {
			return database.KeyPageEnd, nil
		}
		if raw == "" {
			return "", nil
		}
		v, err := base64.RawURLEncoding.DecodeString(raw)
		var a []string
		if err != nil || json.Unmarshal(v, &a) != nil || len(a) != 3 || a[0] != "1" || a[1] != scope || !valid(a[2]) {
			return "", errors.ErrInvalidArgument
		}
		return a[2], nil
	}
	encode := func(key string) string {
		if key == "" {
			return ""
		}
		v, _ := json.Marshal([3]string{"1", scope, key})
		return base64.RawURLEncoding.EncodeToString(v)
	}
	var err error
	p.After, err = decode(after)
	if err != nil {
		return nil, meta, err
	}
	p.Before, err = decode(before)
	if err != nil {
		return nil, meta, err
	}
	if _, err = p.PageSize(); err != nil {
		return nil, meta, err
	}
	rows, err := fetch(p)
	if err != nil {
		return nil, meta, err
	}
	first, last := p.After, p.After
	if p.Before != "" && p.Before != database.KeyPageEnd {
		first, last = p.Before, p.Before
	}
	if len(rows) > 0 {
		first, last = key(rows[0]), key(rows[len(rows)-1])
	}
	if first != "" {
		v, e := fetch(model.Page{Before: first, Limit: 1})
		if e != nil {
			return nil, meta, e
		}
		meta.HasMoreBefore = len(v) > 0
	}
	if last != "" {
		v, e := fetch(model.Page{After: last, Limit: 1})
		if e != nil {
			return nil, meta, e
		}
		meta.HasMoreAfter = len(v) > 0
	}
	if meta.HasMoreBefore {
		meta.BeforeCursor = encode(first)
	}
	if meta.HasMoreAfter {
		meta.AfterCursor = encode(last)
	}
	if len(meta.BeforeCursor) > 8192 || len(meta.AfterCursor) > 8192 {
		return nil, base.Pagination{}, errors.ErrResourceExhausted.New("List cursor exceeds size limit")
	}
	return rows, meta, nil
}

func contactValue(row model.Contact) contactOutput {
	return contactOutput{ID: row.ID, ChannelID: row.ChannelID, Name: row.Name, Remark: row.Remark, Company: row.Company, Department: row.Department, Job: row.Job, IsContact: row.IsContact}
}

func contactDetailValue(row model.Contact) contactDetailOutput {
	out := contactDetailOutput{
		contactOutput: contactValue(row),
		AvatarURL:     row.AvatarURL,
		Signature:     row.Signature,
		Country:       row.Country,
		Province:      row.Province,
		City:          row.City,
		Description:   model.ExtractContactPayloadFields(row.Payload.Bytes()).RemarkDescription,
	}
	if len(row.Labels) > 0 {
		out.Labels = slices.Clone([]string(row.Labels))
	}
	if len(row.Phones) > 0 {
		out.Phones = slices.Clone([]string(row.Phones))
	}
	if len(row.Emails) > 0 {
		out.Emails = slices.Clone([]string(row.Emails))
	}
	return out
}

func groupValue(row model.Group) groupOutput {
	return groupOutput{ID: row.ID, ChannelID: row.ChannelID, Name: row.Name, Remark: row.Remark, OwnerID: row.OwnerID}
}

func groupDetailValue(row model.Group) groupDetailOutput {
	announcement, truncated := truncateRunes(row.Announcement, maxGroupAnnouncementRunes)
	return groupDetailOutput{
		groupOutput:           groupValue(row),
		AvatarURL:             row.AvatarURL,
		Announcement:          announcement,
		AnnouncementTruncated: truncated,
	}
}

func truncateRunes(s string, maxRunes int) (string, bool) {
	if len(s) <= maxRunes {
		return s, false
	}
	count := 0
	for i := range s {
		if count == maxRunes {
			return s[:i], true
		}
		count++
	}
	return s, false
}

func sessionValue(row model.Session) sessionOutput {
	return sessionOutput{ID: row.ID, ChannelID: row.ChannelID, Name: row.Name, ContactID: row.ContactID, GroupID: row.GroupID, LastMessageTime: row.LastMessageTime.Local()}
}
