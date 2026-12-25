package cli

import (
	"cmp"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/vibeidle/morning/internal/morningcli/ipc"
	"github.com/vibeidle/morning/internal/morningcli/platform"
	"github.com/vibeidle/morning/internal/morningcli/route"
	channelmodel "github.com/vibeidle/morning/pkg/channel/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// renderChannelRoute renders /api/v1 results from the connected morning instance; local and remote results share
// the same session/message/submessage/subsession rendering functions.
func renderChannelRoute(w io.Writer, invocation route.Invocation, envelope ipc.Envelope) error {
	switch invocation.Route.Resource {
	case route.ResourceChannel:
		if !invocation.Route.List {
			item, fromBackup, err := decodeChannelDetail[platform.Channel](envelope)
			if err != nil {
				return err
			}
			if err := renderBackupSource(w, fromBackup); err != nil {
				return err
			}
			return renderChannelDetail(w, item)
		}
		page, err := decodeData[platform.Page[platform.Channel]](envelope)
		if err != nil {
			return err
		}
		if err := renderBackupSource(w, page.FromBackup); err != nil {
			return err
		}
		if err := renderChannels(w, page.Items); err != nil {
			return err
		}
		return renderListFooter(w, invocation, len(page.Items), page.Total, page.Pagination)
	case route.ResourceSession:
		if invocation.Route.List {
			page, err := decodeData[platform.Page[channelSession]](envelope)
			if err != nil {
				return err
			}
			if err := renderBackupSource(w, page.FromBackup); err != nil {
				return err
			}
			if err := renderSessions(w, page.Items); err != nil {
				return err
			}
			return renderListFooter(w, invocation, len(page.Items), page.Total, page.Pagination)
		}
		item, fromBackup, err := decodeChannelDetail[channelSession](envelope)
		if err != nil {
			return err
		}
		if err := renderBackupSource(w, fromBackup); err != nil {
			return err
		}
		return renderSessionDetail(w, item)
	case route.ResourceMessage:
		if invocation.Route.List {
			page, err := decodeData[platform.Page[channelMessage]](envelope)
			if err != nil {
				return err
			}
			if err := renderBackupSource(w, page.FromBackup); err != nil {
				return err
			}
			if err := renderMessages(w, invocation, page.Items); err != nil {
				return err
			}
			return renderListFooter(w, invocation, len(page.Items), page.Total, page.Pagination)
		}
		item, fromBackup, err := decodeChannelDetail[channelMessage](envelope)
		if err != nil {
			return err
		}
		if err := renderBackupSource(w, fromBackup); err != nil {
			return err
		}
		return renderMessage(w, invocation, item, true)
	case route.ResourceSubmessage:
		page, err := decodeData[platform.Page[channelSubmessage]](envelope)
		if err != nil {
			return err
		}
		if err := renderBackupSource(w, page.FromBackup); err != nil {
			return err
		}
		if err := renderSubmessages(w, page.Items); err != nil {
			return err
		}
		return renderListFooter(w, invocation, len(page.Items), page.Total, page.Pagination)
	case route.ResourceSubsession:
		item, fromBackup, err := decodeChannelDetail[channelSubsession](envelope)
		if err != nil {
			return err
		}
		if err := renderBackupSource(w, fromBackup); err != nil {
			return err
		}
		return renderSubsession(w, invocation, item)
	case route.ResourceContact:
		if !invocation.Route.List {
			item, fromBackup, err := decodeChannelDetail[platform.Contact](envelope)
			if err != nil {
				return err
			}
			if err := renderBackupSource(w, fromBackup); err != nil {
				return err
			}
			return renderContactDetail(w, item)
		}
		page, err := decodeData[platform.Page[platform.Contact]](envelope)
		if err != nil {
			return err
		}
		if err := renderBackupSource(w, page.FromBackup); err != nil {
			return err
		}
		if err := renderContacts(w, page.Items); err != nil {
			return err
		}
		return renderListFooter(w, invocation, len(page.Items), page.Total, page.Pagination)
	case route.ResourceGroup:
		if !invocation.Route.List {
			item, fromBackup, err := decodeChannelDetail[platform.Group](envelope)
			if err != nil {
				return err
			}
			if err := renderBackupSource(w, fromBackup); err != nil {
				return err
			}
			return renderGroupDetail(w, invocation, item)
		}
		page, err := decodeData[platform.Page[platform.Group]](envelope)
		if err != nil {
			return err
		}
		if err := renderBackupSource(w, page.FromBackup); err != nil {
			return err
		}
		if err := renderGroups(w, page.Items); err != nil {
			return err
		}
		return renderListFooter(w, invocation, len(page.Items), page.Total, page.Pagination)
	case route.ResourceMember:
		page, err := decodeData[platform.Page[platform.GroupMember]](envelope)
		if err != nil {
			return err
		}
		if err := renderBackupSource(w, page.FromBackup); err != nil {
			return err
		}
		if err := renderGroupMembers(w, page.Items); err != nil {
			return err
		}
		return renderListFooter(w, invocation, len(page.Items), page.Total, page.Pagination)
	case route.ResourceTool:
		if !invocation.Route.List {
			item, fromBackup, err := decodeChannelDetail[platform.ToolSpec](envelope)
			if err != nil {
				return err
			}
			if err := renderBackupSource(w, fromBackup); err != nil {
				return err
			}
			return renderToolDetail(w, item)
		}
		list, err := decodeData[platform.ToolList](envelope)
		if err != nil {
			return err
		}
		return renderTools(w, list)
	default:
		return errors.ErrInternal.New("The daemon returned an unsupported Channel resource")
	}
}

// channelSession and the other aliases let rendering functions keep using the same channel/model types required locally.
type (
	channelSession    = channelmodel.Session
	channelMessage    = channelmodel.Message
	channelSubmessage = channelmodel.Submessage
	channelSubsession = channelmodel.Subsession
)

// decodeChannelDetail reads one record and its offline backup marker; the marker is an added CLI field and does not alter the record.
func decodeChannelDetail[T any](envelope ipc.Envelope) (T, bool, error) {
	item, err := decodeData[T](envelope)
	if err != nil {
		return item, false, err
	}
	var marker struct {
		FromBackup bool `json:"fromBackup"`
	}
	if err := json.Unmarshal(envelope.Data, &marker); err != nil {
		return item, false, errors.ErrInternal.Wrap(err, "The daemon returned data in an unexpected shape")
	}
	return item, marker.FromBackup, nil
}

// renderBackupSource explicitly labels an offline backup source; --json expresses this through fromBackup.
func renderBackupSource(w io.Writer, fromBackup bool) error {
	if !fromBackup {
		return nil
	}
	_, err := fmt.Fprintln(w, "Source: backup (offline copy; content may be incomplete)")
	return err
}

// listName formats a list heading name on one line, truncated to its display width.
func listName(name string) string {
	return truncateWidth(singleLine(name), nameColumns)
}

// writeBlocks writes record blocks with a blank line between records.
func writeBlocks[T any](w io.Writer, items []T, render func(T) error) error {
	for index, item := range items {
		if index > 0 {
			if _, err := fmt.Fprintln(w); err != nil {
				return err
			}
		}
		if err := render(item); err != nil {
			return err
		}
	}
	return nil
}

func channelLabel(item platform.Channel) string {
	name := cmp.Or(item.Alias, item.Name, item.AccountID, item.ID)
	if item.DisplayName != "" && item.DisplayName != name {
		return name + " · " + item.DisplayName
	}
	return name
}

func renderChannels(w io.Writer, items []platform.Channel) error {
	if len(items) == 0 {
		_, err := fmt.Fprintln(w, "No channels.")
		return err
	}
	return writeBlocks(w, items, func(item platform.Channel) error {
		if _, err := fmt.Fprintln(w, recordHeader(item.Type, listName(channelLabel(item)), item.ID)); err != nil {
			return err
		}
		return writePairs(w,
			field{"instance", item.MorningName},
			field{"instance ID", item.MorningID},
			field{"account", item.AccountID},
			field{"online", strconv.FormatBool(item.Online)},
			field{"tools error", item.ToolsError},
		)
	})
}

func renderChannelDetail(w io.Writer, item platform.Channel) error {
	if _, err := fmt.Fprintln(w, recordHeader(item.Type, singleLine(channelLabel(item)), item.ID)); err != nil {
		return err
	}
	return writeFields(w, []field{
		{"alias", item.Alias},
		{"displayName", item.DisplayName},
		{"instance", item.MorningName},
		{"instance ID", item.MorningID},
		{"remote", strconv.FormatBool(item.Remote)},
		{"account", item.AccountID},
		{"self", item.SelfID},
		{"avatar", item.AvatarURL},
		{"comment", item.Comment},
		{"tools error", item.ToolsError},
		{"online", strconv.FormatBool(item.Online)},
		{"backup enabled", strconv.FormatBool(item.MessageBackupEnabled)},
	})
}

func renderContacts(w io.Writer, items []platform.Contact) error {
	if len(items) == 0 {
		_, err := fmt.Fprintln(w, "No contacts.")
		return err
	}
	return writeBlocks(w, items, func(item platform.Contact) error {
		if _, err := fmt.Fprintln(w, recordHeader("", listName(displayName(item.DisplayName, item.Name)), item.ID)); err != nil {
			return err
		}
		return writePairs(w,
			field{"remark", item.Remark},
			field{"phones", strings.Join(item.Phones, ",")},
		)
	})
}

func renderContactDetail(w io.Writer, item platform.Contact) error {
	if _, err := fmt.Fprintln(w, recordHeader("", singleLine(displayName(item.DisplayName, item.Name)), item.ID)); err != nil {
		return err
	}
	fields := []field{
		{"name", hiddenName(item.DisplayName, item.Name)},
		{"sort", item.SortName},
		{"remark", item.Remark},
		{"phones", strings.Join(item.Phones, ", ")},
		{"emails", strings.Join(item.Emails, ", ")},
		{"company", item.Company},
		{"department", item.Department},
		{"job", item.Job},
		{"signature", item.Signature},
		{"location", strings.Join(nonEmpty(item.Country, item.Province, item.City), " / ")},
		{"labels", strings.Join(item.Labels, ", ")},
		{"avatar", item.AvatarURL},
		{"is contact", strconv.FormatBool(item.IsContact)},
	}
	if item.Groups != nil {
		lines := make([]string, 0, len(*item.Groups))
		for _, group := range *item.Groups {
			line := singleLine(group.GroupName) + "(" + group.GroupID + ")"
			if nick := singleLine(group.NickName); nick != "" {
				line += "  nick: " + nick
			}
			lines = append(lines, line)
		}
		value := strings.Join(lines, "\n")
		if value == "" {
			value = "none synced"
		}
		fields = append(fields, field{"groups", value})
	}
	return writeFields(w, fields)
}

func renderGroups(w io.Writer, items []platform.Group) error {
	if len(items) == 0 {
		_, err := fmt.Fprintln(w, "No groups.")
		return err
	}
	return writeBlocks(w, items, func(item platform.Group) error {
		if _, err := fmt.Fprintln(w, recordHeader("", listName(displayName(item.DisplayName, item.Name)), item.ID)); err != nil {
			return err
		}
		return writePairs(w,
			field{"remark", item.Remark},
			field{"owner", item.OwnerID},
		)
	})
}

// renderGroupDetail prints the full multiline announcement after a blank line separating it from the fields.
func renderGroupDetail(w io.Writer, invocation route.Invocation, item platform.Group) error {
	if _, err := fmt.Fprintln(w, recordHeader("", singleLine(displayName(item.DisplayName, item.Name)), item.ID)); err != nil {
		return err
	}
	fields := []field{
		{"name", hiddenName(item.DisplayName, item.Name)},
		{"sort", item.SortName},
		{"remark", item.Remark},
		{"owner", item.OwnerID},
	}
	if count, ok := payloadCount(item.Payload, "memberCount"); ok {
		fields = append(fields, field{"members", strconv.FormatInt(count, 10)})
	}
	fields = append(fields, field{"avatar", item.AvatarURL})
	if err := writeFields(w, fields); err != nil {
		return err
	}
	if item.Announcement != "" {
		if _, err := fmt.Fprintln(w); err != nil {
			return err
		}
		if err := writeBody(w, item.Announcement); err != nil {
			return err
		}
	}
	command := copyableCommand(invocation.Route.ChannelID, nil, word("group"), idPart(routeID(invocation, 0, item.ID)), word("member"))
	_, err := fmt.Fprintf(w, "\nView members: %s\n", escapeText(command))
	return err
}

// payloadCount reads an optional nonnegative integer count from source extensions; missing or malformed values count as absent.
func payloadCount(raw jsontext.Value, key string) (int64, bool) {
	if raw.Kind() != '{' {
		return 0, false
	}
	var object map[string]jsontext.Value
	if json.Unmarshal(raw, &object) != nil {
		return 0, false
	}
	value, ok := object[key]
	if !ok || value.Kind() != '0' {
		return 0, false
	}
	var count int64
	if json.Unmarshal(value, &count) != nil || count < 0 {
		return 0, false
	}
	return count, true
}

func renderGroupMembers(w io.Writer, items []platform.GroupMember) error {
	if len(items) == 0 {
		_, err := fmt.Fprintln(w, "No members.")
		return err
	}
	return writeBlocks(w, items, func(item platform.GroupMember) error {
		if _, err := fmt.Fprintln(w, recordHeader("", listName(displayName(item.DisplayName, item.Name)), item.ContactID)); err != nil {
			return err
		}
		return writePairs(w,
			field{"nick", item.NickName},
			field{"remark", item.Remark},
		)
	})
}

func renderTools(w io.Writer, list platform.ToolList) error {
	if _, err := fmt.Fprintf(w, "Online: %t\n", list.Online); err != nil {
		return err
	}
	if list.ToolsError != "" {
		if _, err := fmt.Fprintf(w, "Tools error: %s\n", escapeText(list.ToolsError)); err != nil {
			return err
		}
	}
	if len(list.Items) == 0 {
		_, err := fmt.Fprintln(w, "No tools.")
		return err
	}
	if _, err := fmt.Fprintln(w); err != nil {
		return err
	}
	return writeBlocks(w, list.Items, func(item platform.ToolSpec) error {
		if _, err := fmt.Fprintln(w, escapeText(item.Name)); err != nil {
			return err
		}
		return writePairs(w,
			field{"title", toolTitle(item)},
			field{"read only", strconv.FormatBool(item.ReadOnly)},
			field{"stream", strconv.FormatBool(item.Stream)},
		)
	})
}

func renderToolDetail(w io.Writer, item platform.ToolSpec) error {
	if _, err := fmt.Fprintln(w, escapeText(item.Name)); err != nil {
		return err
	}
	fields := []field{
		{"title", toolTitle(item)},
		{"description", item.Description},
	}
	if item.TimeoutSeconds > 0 {
		fields = append(fields, field{"timeout", strconv.Itoa(item.TimeoutSeconds) + "s"})
	}
	fields = append(fields,
		field{"read only", strconv.FormatBool(item.ReadOnly)},
		field{"stream", strconv.FormatBool(item.Stream)},
		field{"input schema", schemaText(item.InputSchema)},
		field{"output schema", schemaText(item.OutputSchema)},
	)
	return writeFields(w, fields)
}

// toolTitle omits a title identical to the name.
func toolTitle(item platform.ToolSpec) string {
	if item.Title == item.Name {
		return ""
	}
	return item.Title
}

// schemaText indents a schema as multiline JSON, omitting empty values and null.
func schemaText(raw jsontext.Value) string {
	if len(raw) == 0 || raw.Kind() == 'n' {
		return ""
	}
	return indentJSON(raw)
}

func displayName(display, name string) string {
	if display != "" {
		return display
	}
	return name
}

// hiddenName returns the original name omitted from the header; the header uses displayName, so identical names are not repeated.
func hiddenName(display, name string) string {
	if display == "" || display == name {
		return ""
	}
	return name
}

func nonEmpty(values ...string) []string {
	result := make([]string, 0, len(values))
	for _, value := range values {
		if value != "" {
			result = append(result, value)
		}
	}
	return result
}
