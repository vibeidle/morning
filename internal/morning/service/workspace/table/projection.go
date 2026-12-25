package table

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"strconv"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/uri"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

// IdentityLabel carries the minimal local identity metadata used for plain-text titles and conversions.
// Redacted omits channel and directory attributes and replaces URI with a deterministic morning://redacted/{hmac} placeholder.
type IdentityLabel struct {
	URI       string
	Kind      string
	ChannelID base.ChannelID
	SourceID  string
	Name      string
	Redacted  bool
}

// Labels reads local identities only; source message and session previews never use a Channel.
type Labels interface {
	FilePath(base.WorkspaceNodeID) (path string, found bool, err error)
	RowTitle(base.WorkspaceNodeID, base.WorkspaceRowID) (title string, found bool, err error)
	IdentityInfo(canonicalURI string) (label IdentityLabel, found bool, err error)
	SessionLabel(channelID, sessionID string) (name, channelName string, found bool, err error)
	RedactChannelURI(channelID, rawURI string) (redacted string, isRedacted bool)
	PrincipalName(id string) (name string, found bool, err error)
}

func rowMeta(r model.WorkspaceRow) model.WorkspaceRowMeta {
	return model.WorkspaceRowMeta{CreatedAt: base.LocalTime(sqltype.NormalizeTime(r.CreatedAt)), UpdatedAt: base.LocalTime(sqltype.NormalizeTime(r.UpdatedAt)), CreatedBy: r.CreatedBy, UpdatedBy: r.UpdatedBy}
}

func stored(f field, cells map[base.WorkspaceFieldID]jsontext.Value, meta model.WorkspaceRowMeta) (jsontext.Value, error) {
	switch f.Kind {
	case "createdAt":
		return json.Marshal(meta.CreatedAt.UTC().Format(fixedInstant))
	case "updatedAt":
		return json.Marshal(meta.UpdatedAt.UTC().Format(fixedInstant))
	case "createdBy":
		return json.Marshal(meta.CreatedBy)
	case "updatedBy":
		return json.Marshal(meta.UpdatedBy)
	default:
		return cells[f.ID], nil
	}
}

func (f field) instant() bool {
	return f.Kind == "date" && f.Config.WithTime || f.Kind == "createdAt" || f.Kind == "updatedAt"
}

// RedactCell replaces identity, message, and session URIs from unauthorized Channels with deterministic placeholders.
func (s *Snapshot) RedactCell(ref string, raw jsontext.Value, labels Labels) (jsontext.Value, error) {
	f, err := s.resolve(ref, "")
	if err != nil {
		return nil, err
	}
	return f.redactCell(raw, labels)
}

func (f field) redactCell(raw jsontext.Value, labels Labels) (jsontext.Value, error) {
	if labels == nil || len(raw) == 0 || raw.Kind() == 'n' {
		return raw, nil
	}
	if f.Kind != "identity" && f.Kind != "message" && f.Kind != "session" {
		return raw, nil
	}
	redactScalar := func(v jsontext.Value) (jsontext.Value, error) {
		text, ok := stringOf(v)
		if !ok {
			return v, nil
		}
		var channelID, canonical string
		switch f.Kind {
		case "identity":
			if norm, ref, err := uri.NormalizeIdentityURI(text); err == nil {
				channelID, canonical = ref.ChannelID, norm
			}
		case "message":
			if ref, err := uri.ParseMessageURI(text); err == nil {
				channelID, canonical = ref.ChannelID, uri.FormatMessageURI(ref.ChannelID, ref.SessionID, ref.MessageID)
			}
		case "session":
			if ref, err := uri.ParseSessionURI(text); err == nil {
				channelID, canonical = ref.ChannelID, uri.FormatSessionURI(ref.ChannelID, ref.SessionID)
			}
		}
		if channelID == "" {
			return v, nil
		}
		if redacted, isRedacted := labels.RedactChannelURI(channelID, canonical); isRedacted {
			return json.Marshal(redacted)
		}
		return v, nil
	}
	if f.multiple() {
		var list []jsontext.Value
		if err := json.Unmarshal(raw, &list); err != nil {
			return nil, err
		}
		changed := false
		for i, item := range list {
			next, err := redactScalar(item)
			if err != nil {
				return nil, err
			}
			if string(next) != string(item) {
				list[i] = next
				changed = true
			}
		}
		if !changed {
			return raw, nil
		}
		return json.Marshal(list)
	}
	return redactScalar(raw)
}

// PublicCell applies outbound time policy only to a declared instant, including receipt values. Nil means missing.
func (s *Snapshot) PublicCell(ref string, canonical jsontext.Value) (jsontext.Value, error) {
	f, err := s.resolve(ref, "")
	if err != nil {
		return nil, err
	}
	return f.publicCell(canonical)
}

// StoredCell includes audit metadata, while absent ordinary cells return nil.
func (s *Snapshot) StoredCell(id base.WorkspaceFieldID, cells map[base.WorkspaceFieldID]jsontext.Value, row model.WorkspaceRow) (jsontext.Value, error) {
	f, err := s.resolve(string(id), "")
	if err != nil {
		return nil, err
	}
	return stored(*f, cells, rowMeta(row))
}

func (f field) publicCell(raw jsontext.Value) (jsontext.Value, error) {
	if f.Kind == "number" && raw.Kind() == '0' {
		value, err := strconv.ParseFloat(string(raw), 64)
		if err != nil {
			return nil, err
		}
		return json.Marshal(value)
	}
	if !f.instant() || len(raw) == 0 || raw.Kind() == 'n' {
		return raw, nil
	}
	text, _ := stringOf(raw)
	stamp, err := time.Parse(fixedInstant, text)
	if err != nil {
		return nil, err
	}
	if f.Kind == "date" {
		return json.Marshal(atMinuteOffset(base.LocalTime(stamp)))
	}
	return json.Marshal(stamp, base.LocalTimes)
}

// atMinuteOffset preserves the instant when RFC3339 cannot spell the seconds of a historical local offset.
func atMinuteOffset(stamp time.Time) time.Time {
	_, offset := stamp.Zone()
	if offset%60 != 0 {
		return stamp.In(time.FixedZone("", offset/60*60))
	}
	return stamp
}

// FieldHeaders returns compact top-level column headers for the requested field IDs.
func (s *Snapshot) FieldHeaders(ids []base.WorkspaceFieldID) []model.TableFieldHeader {
	out := make([]model.TableFieldHeader, 0, len(ids))
	for _, id := range ids {
		if idx, ok := s.byRef[string(id)]; ok {
			f := s.fields[idx]
			out = append(out, model.TableFieldHeader{ID: f.ID, Name: f.Name, Kind: f.Kind})
		}
	}
	return out
}

// ValueKeys returns the output map key for each field ID under keys ("id" or "name").
// If duplicate names exist among selected fields, those fields fall back cleanly to their field ID.
func (s *Snapshot) ValueKeys(ids []base.WorkspaceFieldID, keys string) map[base.WorkspaceFieldID]string {
	out := make(map[base.WorkspaceFieldID]string, len(ids))
	if keys != "name" {
		for _, id := range ids {
			out[id] = string(id)
		}
		return out
	}
	counts := make(map[string]int, len(ids))
	for _, id := range ids {
		if idx, ok := s.byRef[string(id)]; ok {
			name := s.fields[idx].Name
			if name != "" {
				counts[name]++
			}
		}
	}
	for _, id := range ids {
		if idx, ok := s.byRef[string(id)]; ok {
			name := s.fields[idx].Name
			if name != "" && counts[name] == 1 {
				out[id] = name
				continue
			}
		}
		out[id] = string(id)
	}
	return out
}

// ProjectRow projects requested fields into canonical values keyed by field ID or field name.
func (s *Snapshot) ProjectRow(row model.WorkspaceRow, refs []string, includeMeta bool, keys string, labels Labels) (model.TableRowValue, []base.WorkspaceFieldID, error) {
	if refs == nil {
		refs = make([]string, len(s.fields))
		for i, f := range s.fields {
			refs[i] = string(f.ID)
		}
	}
	ids, err := s.selectIDs(refs, "/fields", nil)
	if err != nil {
		return model.TableRowValue{}, nil, err
	}
	cells, err := row.Values.Decode[map[base.WorkspaceFieldID]jsontext.Value]()
	if err != nil {
		return model.TableRowValue{}, nil, err
	}
	keyMap := s.ValueKeys(ids, keys)
	out := model.TableRowValue{RowID: row.ID, ETag: row.ETag(), Values: map[string]jsontext.Value{}}
	meta := rowMeta(row)
	if includeMeta {
		out.Meta = &meta
	}
	for _, id := range ids {
		f := s.fields[s.byRef[string(id)]]
		v, err := stored(f, cells, meta)
		if err != nil {
			return model.TableRowValue{}, nil, err
		}
		if len(v) == 0 {
			continue
		}
		pubVal, err := f.publicCell(v)
		if err != nil {
			return model.TableRowValue{}, nil, err
		}
		redacted, err := f.redactCell(pubVal, labels)
		if err != nil {
			return model.TableRowValue{}, nil, err
		}
		out.Values[keyMap[id]] = redacted
	}
	return out, ids, nil
}

// cellPlainText returns a lightweight plain-text representation for Snapshot.Title and column-to-text conversions.
func (f field) cellPlainText(raw jsontext.Value, labels Labels) (string, error) {
	if len(raw) == 0 || raw.Kind() == 'n' {
		return "", nil
	}
	text, _ := stringOf(raw)
	switch f.Kind {
	case "checkbox", "number":
		return string(raw), nil
	case "text", "url":
		return text, nil
	case "createdAt", "updatedAt", "date":
		if !f.instant() {
			return text, nil
		}
		stamp, err := time.Parse(fixedInstant, text)
		if err != nil {
			return "", err
		}
		if f.rule.audit {
			return base.LocalTime(stamp).Format(time.RFC3339Nano), nil
		}
		zone := time.UTC
		if f.Config.Timezone != "" {
			zone, err = time.LoadLocation(f.Config.Timezone)
			if err != nil {
				return "", err
			}
		}
		return atMinuteOffset(stamp.In(zone)).Format(time.RFC3339Nano), nil
	case "select", "multiSelect":
		if index, ok := f.options[text]; ok {
			return f.Config.Options[index].Name, nil
		}
		return "", nil
	case "createdBy", "updatedBy":
		if labels != nil {
			label, found, err := labels.PrincipalName(text)
			if err != nil {
				return "", err
			}
			if found && label != "" {
				return label, nil
			}
		}
		return text, nil
	case "message":
		ref, err := uri.ParseMessageURI(text)
		if err != nil {
			return text, nil
		}
		canonical := uri.FormatMessageURI(ref.ChannelID, ref.SessionID, ref.MessageID)
		if labels != nil {
			if _, isRedacted := labels.RedactChannelURI(ref.ChannelID, canonical); isRedacted {
				return "", nil
			}
			if name, _, found, err := labels.SessionLabel(ref.ChannelID, ref.SessionID); err != nil {
				return "", err
			} else if found && name != "" {
				return name, nil
			}
		}
		return canonical, nil
	case "session":
		ref, err := uri.ParseSessionURI(text)
		if err != nil {
			return text, nil
		}
		canonical := uri.FormatSessionURI(ref.ChannelID, ref.SessionID)
		if labels != nil {
			if _, isRedacted := labels.RedactChannelURI(ref.ChannelID, canonical); isRedacted {
				return "", nil
			}
			if name, _, found, err := labels.SessionLabel(ref.ChannelID, ref.SessionID); err != nil {
				return "", err
			} else if found && name != "" {
				return name, nil
			}
		}
		return canonical, nil
	case "identity":
		if labels == nil {
			return "", errors.New("workspace table: local reference lookup required")
		}
		canonical, ref, err := uri.NormalizeIdentityURI(text)
		if err != nil {
			return "", nil
		}
		if _, isRedacted := labels.RedactChannelURI(ref.ChannelID, canonical); isRedacted {
			return "", nil
		}
		info, found, err := labels.IdentityInfo(canonical)
		if err != nil {
			return "", err
		}
		if info.Redacted {
			return "", nil
		}
		if !found || info.Name == "" {
			return ref.SourceID, nil
		}
		return info.Name, nil
	case "file":
		if labels == nil {
			return "", errors.New("workspace table: local reference lookup required")
		}
		path, found, err := labels.FilePath(base.WorkspaceNodeID(text))
		if err != nil || !found {
			return "", err
		}
		return path, nil
	case "relation":
		if labels == nil {
			return "", errors.New("workspace table: local reference lookup required")
		}
		title, found, err := labels.RowTitle(f.Config.Table, base.WorkspaceRowID(text))
		if err != nil || !found {
			return "", err
		}
		return title, nil
	case "attachment":
		return "media://" + text, nil
	}
	return text, nil
}

// Title returns the human-readable plain-text title of row from its primary field, falling back to row.ID.
func (s *Snapshot) Title(row model.WorkspaceRow, labels Labels) (string, error) {
	for _, f := range s.fields {
		if !f.Primary {
			continue
		}
		cells, err := row.Values.Decode[map[base.WorkspaceFieldID]jsontext.Value]()
		if err != nil {
			return "", err
		}
		raw, err := stored(f, cells, rowMeta(row))
		if err != nil {
			return "", err
		}
		title, err := f.cellPlainText(raw, labels)
		if err != nil {
			return "", err
		}
		if title != "" {
			return title, nil
		}
		break
	}
	return string(row.ID), nil
}
