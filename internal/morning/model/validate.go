package model

import (
	"fmt"
	"strings"
	"unicode/utf8"

	base "github.com/vibeidle/morning/internal/base/model"
)

// Validate checks ChannelType/AccountID, optional SelfID, text fields, name length, and Payload.
func (c Channel) Validate() error {
	if err := base.ValidateAccount(c.ChannelType, c.AccountID); err != nil {
		return err
	}
	if c.SelfID != "" && !base.ValidKey(c.SelfID) {
		return fmt.Errorf("invalid self ID")
	}
	if !validFields(c.Name, c.Alias, c.DisplayName, c.AvatarURL, c.Comment) || len(c.DisplayName) > 4096 {
		return fmt.Errorf("channel info exceeds its limits")
	}
	if !c.IconJSON.IsSQLNull() {
		if _, err := c.DecodeIcon(); err != nil {
			return err
		}
	}

	return validatePayload(c.Payload)
}

// Validate checks contact source keys, ordinary fields, and JSON extensions.
func (c Contact) Validate() error {
	if !base.ValidKey(c.ID) {
		return fmt.Errorf("contact id is required")
	}
	if !validFields(c.DisplayName, c.SortName, c.Name, c.Remark, c.AvatarURL, c.Company, c.Department, c.Job, c.Signature, c.Country, c.Province, c.City) {
		return fmt.Errorf("contact text must be valid UTF-8 without NUL")
	}
	for _, values := range [][]string{c.Phones, c.Emails, c.Labels} {
		for _, text := range values {
			if !validText(text) {
				return fmt.Errorf("contact values must be valid UTF-8 without NUL")
			}
		}
	}
	return validatePayload(c.Payload)
}

// Validate checks group source keys without requiring the owner or members to be stored already.
func (g Group) Validate() error {
	if !base.ValidKey(g.ID) {
		return fmt.Errorf("group id is required")
	}
	if g.OwnerID != "" && !base.ValidKey(g.OwnerID) {
		return fmt.Errorf("invalid ownerID")
	}
	if !validFields(g.DisplayName, g.SortName, g.Name, g.Remark, g.AvatarURL, g.Announcement) {
		return fmt.Errorf("group text must be valid UTF-8 without NUL")
	}
	return validatePayload(g.Payload)
}

// Validate checks the complete membership scope.
func (m GroupMember) Validate() error {
	if !base.ValidKey(m.GroupID) || !base.ValidKey(m.ContactID) {
		return fmt.Errorf("groupID and contactID are required")
	}
	if !validFields(m.Name, m.Remark, m.NickName, m.DisplayName, m.SortName) {
		return fmt.Errorf("member text must be valid UTF-8 without NUL")
	}
	return validatePayload(m.Payload)
}

// Validate checks session identity and optional links.
func (s Session) Validate() error {
	if s.IndexingState != "" && s.IndexingState != "indexing" && s.IndexingState != "indexed" {
		return fmt.Errorf("invalid session indexing state")
	}
	if !base.ValidKey(s.ID) || (s.ContactID != "" && !base.ValidKey(s.ContactID)) || (s.GroupID != "" && !base.ValidKey(s.GroupID)) {
		return fmt.Errorf("invalid session identity")
	}
	if !validFields(s.Name, s.AvatarURL, s.Content) {
		return fmt.Errorf("session text must be valid UTF-8 without NUL")
	}
	if err := base.ValidateTime(&s.LastMessageTime); err != nil {
		return err
	}
	return validatePayload(s.Payload)
}

// validText checks UTF-8 text and rejects NUL.
func validText(v string) bool { return utf8.ValidString(v) && !strings.ContainsRune(v, 0) }

// validFields checks whether all text fields can be saved safely.
func validFields(fields ...string) bool {
	for _, f := range fields {
		if !validText(f) {
			return false
		}
	}
	return true
}
