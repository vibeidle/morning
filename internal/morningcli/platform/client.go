package platform

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	stderrors "errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morningcli/config"
	channelmodel "github.com/vibeidle/morning/pkg/channel/model"
	"github.com/vibeidle/morning/pkg/errors"
)

const (
	// requestTimeout is the wall-clock limit for one platform request; reads are not retried.
	requestTimeout = 30 * time.Second
	// verifyTimeout bounds lightweight credential verification after startup without blocking local-ready.
	verifyTimeout = 10 * time.Second
	// maxResponseBytes matches the final success envelope limit; exceeding it is a source contract violation.
	maxResponseBytes = 4 << 20
	// maxCursorBytes matches the server's cursor limit.
	maxCursorBytes = 8192
)

// VerifyState is a possible status.platform value.
type VerifyState string

const (
	// VerifyVerified means a lightweight request succeeded.
	VerifyVerified VerifyState = "verified"
	// VerifyInvalid means morning rejected credentials with 401/403.
	VerifyInvalid VerifyState = "invalid"
	// VerifyUnknown means status cannot be determined due to network errors, 5xx responses, or invalid responses.
	VerifyUnknown VerifyState = "unknown"
)

// Client accesses only the configured morning origin; APIKey appears only in the Authorization header.
type Client struct {
	origin    string
	apiKey    string
	local     bool
	remoteCLI bool
	http      *http.Client
}

// New validates the origin and creates a client; an empty APIKey immediately returns ErrMissingAPIKey.
// The client does not follow redirects, so Authorization cannot be forwarded to another host.
func New(origin, apiKey string) (*Client, error) {
	normalized, err := config.ValidateOrigin(origin)
	if err != nil {
		return nil, err
	}
	if strings.HasPrefix(normalized, "unix://") {
		return nil, ErrInvalid.New("MORNING_AGENT_SESSION_SERVER must use http or https")
	}
	if apiKey == "" {
		return nil, ErrMissingAPIKey
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	return &Client{
		origin: normalized,
		apiKey: apiKey,
		http: &http.Client{
			Transport: transport,

			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
			Timeout:       requestTimeout,
		},
	}, nil
}

// NewRemote creates an HTTP client for explicit CLI --url invocations with CLI-oriented error guidance.
// Trailing slashes are stripped before origin validation, and redirects are never followed.
func NewRemote(origin, apiKey string) (*Client, error) {
	trimmed := strings.TrimRight(strings.TrimSpace(origin), "/")
	normalized, err := config.ValidateOrigin(trimmed)
	if err != nil {
		return nil, ErrInvalid.New("Invalid --url origin; use http://host[:port] or https://host[:port].")
	}
	if strings.HasPrefix(normalized, "unix://") {
		return nil, ErrInvalid.New("--url must use http or https.")
	}
	if strings.TrimSpace(apiKey) == "" {
		return nil, ErrRemoteMissingAPIKey
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	return &Client{
		origin:    normalized,
		apiKey:    apiKey,
		remoteCLI: true,
		http: &http.Client{
			Transport:     transport,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
			Timeout:       requestTimeout,
		},
	}, nil
}

// NewLocal reaches this instance through its trusted Unix socket without credentials.
func NewLocal(socket string) *Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	transport.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", socket)
	}
	return &Client{origin: "http://socket", local: true, http: &http.Client{Transport: transport, Timeout: requestTimeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}

// APIKey identifies a newly created or rotated credential.
type APIKey struct {
	ID  string `json:"id"`
	Key string `json:"key"`
}

// CreateAPIKeyRequest contains the grants selected when creating a credential.
type CreateAPIKeyRequest struct {
	Name                string                   `json:"name"`
	Admin               bool                     `json:"admin"`
	ChannelPermissions  []base.ChannelPermission `json:"channelPermissions,omitempty"`
	AllChannels         bool                     `json:"allChannels,omitzero"`
	AllChannelsReadOnly bool                     `json:"allChannelsReadOnly,omitzero"`
	ChannelAccess       bool                     `json:"channelAccess,omitzero"`
	MorningAccess       bool                     `json:"morningAccess,omitzero"`
	LibraryRead         bool                     `json:"libraryRead,omitzero"`
}

// CreateAPIKey creates a credential through the administrator API, including local recovery.
func (c *Client) CreateAPIKey(ctx context.Context, request CreateAPIKeyRequest) (APIKey, error) {
	body, err := json.Marshal(request)
	if err != nil {
		return APIKey{}, err
	}
	data, _, err := c.request(ctx, "POST", "/api/v1/apikeys", nil, bytes.NewReader(body))
	if err != nil {
		return APIKey{}, err
	}
	var key APIKey
	err = decodeData(data, &key)
	return key, err
}

// RotateAPIKey generates a new value without changing permissions, status or expiration.
func (c *Client) RotateAPIKey(ctx context.Context, id string) (APIKey, error) {
	data, _, err := c.request(ctx, "PUT", "/api/v1/apikeys/"+url.PathEscape(id)+"/key", nil, strings.NewReader("{}"))
	if err != nil {
		return APIKey{}, err
	}
	var key APIKey
	err = decodeData(data, &key)
	return key, err
}

// LocalAgent is one local coding agent entry returned by /api/v1/local-agents.
type LocalAgent struct {
	Agent        string `json:"agent"`
	ChannelType  string `json:"channelType"`
	ChannelID    string `json:"channelID,omitempty"`
	Title        string `json:"title"`
	Supported    bool   `json:"supported"`
	Available    bool   `json:"available"`
	SourcePath   string `json:"sourcePath,omitempty"`
	Enabled      bool   `json:"enabled"`
	Online       bool   `json:"online"`
	ProcessState string `json:"processState"`
	ProcessError string `json:"processError,omitempty"`
}

// LocalAgents reads all managed local coding agents from morning.
func (c *Client) LocalAgents(ctx context.Context) ([]LocalAgent, error) {
	data, _, err := c.request(ctx, http.MethodGet, "/api/v1/local-agents", nil, nil)
	if err != nil {
		return nil, err
	}
	var resp struct {
		Items []LocalAgent `json:"items"`
	}
	if err := decodeData(data, &resp); err != nil {
		return nil, err
	}
	return resp.Items, nil
}

// SetLocalAgentEnabled enables or disables one managed local coding agent.
func (c *Client) SetLocalAgentEnabled(ctx context.Context, agent string, enabled bool) (LocalAgent, error) {
	body, err := json.Marshal(struct {
		Enabled bool `json:"enabled"`
	}{Enabled: enabled})
	if err != nil {
		return LocalAgent{}, err
	}
	data, _, err := c.request(ctx, http.MethodPut, "/api/v1/local-agents/"+url.PathEscape(agent), nil, bytes.NewReader(body))
	if err != nil {
		return LocalAgent{}, err
	}
	var item LocalAgent
	if err := decodeData(data, &item); err != nil {
		return LocalAgent{}, err
	}
	return item, nil
}

// Close releases idle connections; the client must not be used afterward.
func (c *Client) Close() {
	if c != nil && c.http != nil {
		c.http.CloseIdleConnections()
	}
}

// Verify determines credential status with one limit=1 Channel list request.
// The detail contains only fixed safe text, never forwarded network or response diagnostics.
func (c *Client) Verify(ctx context.Context) (VerifyState, string) {
	ctx, cancel := context.WithTimeout(ctx, verifyTimeout)
	defer cancel()
	if _, err := c.Channels(ctx, PageOptions{Limit: 1}); err != nil {
		if errors.Is(err, ErrUnauthenticated) || errors.Is(err, ErrForbidden) {
			return VerifyInvalid, "morning rejected MORNING_AGENT_SESSION_API_KEY"
		}
		return VerifyUnknown, "Platform credentials could not be verified"
	}
	return VerifyVerified, ""
}

// Channels lists Channels visible to the current user.
func (c *Client) Channels(ctx context.Context, opts PageOptions) (Page[Channel], error) {
	query, err := pageQuery(opts)
	if err != nil {
		return Page[Channel]{}, err
	}
	return c.page[Channel](ctx, "/api/v1/channels", query, opts, true)
}

// Channel reads one Channel's information.
func (c *Client) Channel(ctx context.Context, channelID string) (Channel, bool, error) {
	if channelID == "" {
		return Channel{}, false, ErrInvalid.New("A Channel ID is required")
	}
	var value Channel
	fromBackup, err := c.detail(ctx, channelPath(channelID), &value)
	return value, fromBackup, err
}

// Sessions lists source sessions for a Channel; filter is passed unchanged as one URL-encoded JSON parameter.
func (c *Client) Sessions(ctx context.Context, channelID string, opts PageOptions, filter string) (Page[channelmodel.Session], error) {
	if channelID == "" {
		return Page[channelmodel.Session]{}, ErrInvalid.New("A Channel ID is required")
	}
	query, err := pageQuery(opts)
	if err != nil {
		return Page[channelmodel.Session]{}, err
	}
	if filter != "" {
		query.Set("filter", filter)
	}
	return c.page[channelmodel.Session](ctx, channelPath(channelID, "sessions"), query, opts, true)
}

// Session reads one source session.
func (c *Client) Session(ctx context.Context, channelID, sessionID string) (channelmodel.Session, bool, error) {
	if channelID == "" || sessionID == "" {
		return channelmodel.Session{}, false, ErrInvalid.New("A Channel and session ID are required")
	}
	var value channelmodel.Session
	fromBackup, err := c.detail(ctx, channelPath(channelID, "sessions", sessionID), &value)
	return value, fromBackup, err
}

// Messages lists messages on a session's main timeline or in one subsession.
func (c *Client) Messages(ctx context.Context, channelID, sessionID string, opts MessageOptions) (Page[channelmodel.Message], error) {
	if channelID == "" || sessionID == "" {
		return Page[channelmodel.Message]{}, ErrInvalid.New("A Channel and session ID are required")
	}
	query, err := pageQuery(opts.PageOptions)
	if err != nil {
		return Page[channelmodel.Message]{}, err
	}
	for _, field := range []struct {
		name  string
		value string
	}{
		{"subsessionID", opts.SubsessionID},
		{"senderID", opts.SenderID},
		{"start", opts.Start},
		{"end", opts.End},
		{"type", opts.Type},
		{"keyword", opts.Keyword},
		{"source", opts.Source},
	} {
		if field.value != "" {
			query.Set(field.name, field.value)
		}
	}
	return c.page[channelmodel.Message](ctx, channelPath(channelID, "sessions", sessionID, "messages"), query, opts.PageOptions, opts.Start != "")
}

// Message reads one source message.
func (c *Client) Message(ctx context.Context, channelID, sessionID, messageID string) (channelmodel.Message, bool, error) {
	if channelID == "" || sessionID == "" || messageID == "" {
		return channelmodel.Message{}, false, ErrInvalid.New("A Channel, session and message ID are required")
	}
	var value channelmodel.Message
	fromBackup, err := c.detail(ctx, channelPath(channelID, "sessions", sessionID, "messages", messageID), &value)
	return value, fromBackup, err
}

// Submessages lists a message's on-demand content blocks.
func (c *Client) Submessages(ctx context.Context, channelID, sessionID, messageID string, opts PageOptions) (Page[channelmodel.Submessage], error) {
	if channelID == "" || sessionID == "" || messageID == "" {
		return Page[channelmodel.Submessage]{}, ErrInvalid.New("A Channel, session and message ID are required")
	}
	query, err := pageQuery(opts)
	if err != nil {
		return Page[channelmodel.Submessage]{}, err
	}
	return c.page[channelmodel.Submessage](ctx, channelPath(channelID, "sessions", sessionID, "messages", messageID, "submessages"), query, opts, true)
}

// Subsession reads one subagent subsession summary.
func (c *Client) Subsession(ctx context.Context, channelID, sessionID, subsessionID string) (channelmodel.Subsession, bool, error) {
	if channelID == "" || sessionID == "" || subsessionID == "" {
		return channelmodel.Subsession{}, false, ErrInvalid.New("A Channel, session and subsession ID are required")
	}
	var value channelmodel.Subsession
	fromBackup, err := c.detail(ctx, channelPath(channelID, "sessions", sessionID, "subsessions", subsessionID), &value)
	return value, fromBackup, err
}

// Contacts lists synced contacts.
func (c *Client) Contacts(ctx context.Context, channelID string, opts PageOptions) (Page[Contact], error) {
	if channelID == "" {
		return Page[Contact]{}, ErrInvalid.New("A Channel ID is required")
	}
	query, err := pageQuery(opts)
	if err != nil {
		return Page[Contact]{}, err
	}
	return c.page[Contact](ctx, channelPath(channelID, "contacts"), query, opts, true)
}

// Contact reads one synced contact; non-nil Groups means the details include group relationships.
func (c *Client) Contact(ctx context.Context, channelID, contactID string) (Contact, bool, error) {
	if channelID == "" || contactID == "" {
		return Contact{}, false, ErrInvalid.New("A Channel and contact ID are required")
	}
	var value Contact
	fromBackup, err := c.detail(ctx, channelPath(channelID, "contacts", contactID), &value)
	return value, fromBackup, err
}

// Groups lists synced groups.
func (c *Client) Groups(ctx context.Context, channelID string, opts PageOptions) (Page[Group], error) {
	if channelID == "" {
		return Page[Group]{}, ErrInvalid.New("A Channel ID is required")
	}
	query, err := pageQuery(opts)
	if err != nil {
		return Page[Group]{}, err
	}
	return c.page[Group](ctx, channelPath(channelID, "groups"), query, opts, true)
}

// Group reads one synced group.
func (c *Client) Group(ctx context.Context, channelID, groupID string) (Group, bool, error) {
	if channelID == "" || groupID == "" {
		return Group{}, false, ErrInvalid.New("A Channel and group ID are required")
	}
	var value Group
	fromBackup, err := c.detail(ctx, channelPath(channelID, "groups", groupID), &value)
	return value, fromBackup, err
}

// GroupMembers lists one group's members.
func (c *Client) GroupMembers(ctx context.Context, channelID, groupID string, opts PageOptions) (Page[GroupMember], error) {
	if channelID == "" || groupID == "" {
		return Page[GroupMember]{}, ErrInvalid.New("A Channel and group ID are required")
	}
	query, err := pageQuery(opts)
	if err != nil {
		return Page[GroupMember]{}, err
	}
	return c.page[GroupMember](ctx, channelPath(channelID, "groups", groupID, "members"), query, opts, true)
}

// Tools reads all Channel tool declarations; this endpoint is not paginated and accepts no limit.
func (c *Client) Tools(ctx context.Context, channelID string) (ToolList, error) {
	if channelID == "" {
		return ToolList{}, ErrInvalid.New("A Channel ID is required")
	}
	data, _, err := c.get(ctx, channelPath(channelID, "tools"), nil)
	if err != nil {
		return ToolList{}, err
	}
	var value ToolList
	if err := decodeData(data, &value); err != nil {
		return ToolList{}, err
	}
	if value.Items == nil {
		value.Items = []ToolSpec{}
	}
	return value, nil
}

// Tool reads one tool declaration; morning returns 404 when it does not exist.
func (c *Client) Tool(ctx context.Context, channelID, name string) (ToolSpec, error) {
	if channelID == "" || name == "" {
		return ToolSpec{}, ErrInvalid.New("A Channel ID and tool name are required")
	}
	data, _, err := c.get(ctx, channelPath(channelID, "tools", name), nil)
	if err != nil {
		return ToolSpec{}, err
	}
	var value ToolSpec
	if err := decodeData(data, &value); err != nil {
		return ToolSpec{}, err
	}
	return value, nil
}

// detail reads one resource and returns the X-Morning-Source marker.
func (c *Client) detail(ctx context.Context, path string, target any) (bool, error) {
	data, fromBackup, err := c.get(ctx, path, nil)
	if err != nil {
		return false, err
	}
	if err := decodeData(data, target); err != nil {
		return false, err
	}
	return fromBackup, nil
}

// page reads and validates one page; forwardDefault selects forward pagination from the first page when no cursor is given.
func (c *Client) page[T any](ctx context.Context, path string, query url.Values, opts PageOptions, forwardDefault bool) (Page[T], error) {
	result := Page[T]{Items: []T{}}
	data, fromBackup, err := c.get(ctx, path, query)
	if err != nil {
		return result, err
	}
	if err := decodeData(data, &result); err != nil {
		return result, err
	}
	if result.Items == nil {
		result.Items = []T{}
	}
	result.FromBackup = fromBackup
	if err := validatePage(data, result.Pagination, result.Total, len(result.Items), opts, forwardDefault); err != nil {
		return Page[T]{}, err
	}
	return result, nil
}

// get sends one GET, returning raw data and the backup-source marker on success.
func (c *Client) get(ctx context.Context, path string, query url.Values) (jsontext.Value, bool, error) {
	return c.request(ctx, http.MethodGet, path, query, nil)
}

// request decodes the JSON envelope regardless of Content-Type. A parseable non-JSON media type
// invalidates a success response but does not replace an upstream error.
func (c *Client) request(ctx context.Context, method, path string, query url.Values, body io.Reader) (jsontext.Value, bool, error) {
	if c == nil || (!c.local && c.apiKey == "") {
		if c != nil && c.remoteCLI {
			return nil, false, ErrRemoteMissingAPIKey
		}
		return nil, false, ErrMissingAPIKey
	}
	endpoint := c.origin + path
	if len(query) > 0 {
		endpoint += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, body)
	if err != nil {
		return nil, false, ErrInvalid.New("Cannot construct the morning request")
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.apiKey)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, false, c.transportError(err)
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return nil, false, c.transportError(err)
	}
	if len(raw) > maxResponseBytes {
		return nil, false, failure(http.StatusBadGateway, "response_too_large", c.upstreamDefinition(), "morning response exceeds 4 MiB")
	}
	fromBackup := strings.EqualFold(resp.Header.Get("X-Morning-Source"), "backup")

	var wire struct {
		Code    *string        `json:"code"`
		Data    jsontext.Value `json:"data"`
		Message string         `json:"message"`
	}
	if len(raw) == 0 || json.Unmarshal(raw, &wire) != nil || wire.Code == nil {
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return nil, fromBackup, c.remoteFailure(resp.StatusCode, "", "", nil)
		}
		return nil, fromBackup, c.invalidResponseDefinition().New("morning returned an invalid or incomplete JSON container")
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 || *wire.Code != "ok" {
		return wire.Data, fromBackup, c.remoteFailure(resp.StatusCode, *wire.Code, wire.Message, wire.Data)
	}
	if media, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type")); err == nil && media != "application/json" {
		return nil, fromBackup, c.invalidResponseDefinition().New("morning returned a non-JSON success response")
	}
	return wire.Data, fromBackup, nil
}

// remoteFailure maps morning error envelopes to public categories, retaining only the safe reason field.
func (c *Client) remoteFailure(status int, code string, message string, data jsontext.Value) error {
	definition := c.definitionFor(status, code)
	reason := dataReason(data)
	detail := c.redact(strings.TrimSpace(message))
	if detail == "" {
		if status >= 400 {
			detail = fmt.Sprintf("morning returned HTTP %d", status)
		} else {
			detail = fmt.Sprintf("morning returned code %q", code)
		}
	}
	return &RemoteError{Status: status, Code: code, Reason: reason, Err: definition.New(detail)}
}

// redact removes any APIKey echoed by the server so no error text leaks credentials.
func (c *Client) redact(text string) string {
	if c.apiKey == "" || text == "" {
		return text
	}
	return strings.ReplaceAll(text, c.apiKey, "[redacted]")
}

func (c *Client) upstreamDefinition() *errors.Definition {
	if c != nil && c.remoteCLI {
		return ErrRemoteUpstream
	}
	return ErrUpstream
}

func (c *Client) invalidResponseDefinition() *errors.Definition {
	if c != nil && c.remoteCLI {
		return ErrRemoteInvalidResponse
	}
	return ErrInvalidResponse
}

// definitionFor selects the public error category by HTTP status; channel.tool_not_found is treated as not found.
func (c *Client) definitionFor(status int, code string) *errors.Definition {
	switch {
	case code == "channel.tool_not_found" && (status == 0 || status == http.StatusNotFound):
		return ErrNotFound
	case status == http.StatusBadRequest, status == http.StatusUnprocessableEntity:
		return ErrInvalid
	case status == http.StatusUnauthorized:
		if c != nil && c.remoteCLI {
			return ErrRemoteUnauthenticated
		}
		return ErrUnauthenticated
	case status == http.StatusForbidden:
		if c != nil && c.remoteCLI {
			return ErrRemoteForbidden
		}
		return ErrForbidden
	case status == http.StatusNotFound:
		return ErrNotFound
	case status == http.StatusConflict:
		return ErrConflict
	case status == http.StatusRequestEntityTooLarge:
		return errors.ErrContentTooLarge
	case status == http.StatusTooManyRequests:
		return ErrResourceExhausted
	case status == http.StatusServiceUnavailable:
		return ErrUnavailable
	case status == http.StatusGatewayTimeout:
		return ErrUpstreamTimeout
	case status >= 500:
		return c.upstreamDefinition()
	default:
		return c.upstreamDefinition()
	}
}

// dataReason reads only reason from error data; other fields are not propagated.
func dataReason(data jsontext.Value) string {
	if len(data) == 0 || data.Kind() != '{' {
		return ""
	}
	var object map[string]jsontext.Value
	if json.Unmarshal(data, &object) != nil {
		return ""
	}
	raw, ok := object["reason"]
	if !ok || raw.Kind() != '"' {
		return ""
	}
	var reason string
	if json.Unmarshal(raw, &reason) != nil {
		return ""
	}
	return reason
}

// decodeData decodes raw data into the target type; missing data is a response contract violation.
func decodeData(data jsontext.Value, target any) error {
	if len(data) == 0 {
		return ErrInvalidResponse.New("morning returned no data")
	}
	if err := json.Unmarshal(data, target); err != nil {
		return ErrInvalidResponse.New("morning returned data in an unexpected shape")
	}
	return nil
}

// transportError classifies transport failures without retaining raw error text that might contain a URL.
func (c *Client) transportError(err error) error {
	if stderrors.Is(err, context.Canceled) {
		return errors.ErrCanceled
	}
	if e, ok := stderrors.AsType[net.Error](err); ok && e.Timeout() || stderrors.Is(err, context.DeadlineExceeded) {
		return ErrUpstreamTimeout.New("morning request timed out")
	}
	return c.upstreamDefinition().New("Cannot reach the morning instance")
}

// pageQuery creates an explicit limit and directional cursors; after and before are mutually exclusive.
func pageQuery(opts PageOptions) (url.Values, error) {
	if opts.Limit < 1 || opts.Limit > 500 {
		return nil, ErrInvalid.New("Page limit must be between 1 and 500")
	}
	if opts.After == "END" || opts.After != "" && opts.Before != "" {
		return nil, ErrInvalid.New("Invalid pagination cursor; after and before are mutually exclusive and after cannot be END")
	}
	if len(opts.After) > maxCursorBytes || len(opts.Before) > maxCursorBytes {
		return nil, ErrInvalid.New("Pagination cursor exceeds 8192 bytes")
	}
	query := url.Values{"limit": {strconv.Itoa(opts.Limit)}}
	if opts.After != "" {
		query.Set("after", opts.After)
	}
	if opts.Before != "" {
		query.Set("before", opts.Before)
	}
	return query, nil
}

// validatePage checks has_more/cursor/total consistency so a source contract violation is not mistaken for the end of results.
func validatePage(data jsontext.Value, pagination channelmodel.Pagination, total *int64, count int, opts PageOptions, forwardDefault bool) error {
	var meta struct {
		Pagination struct {
			HasMoreBefore *bool   `json:"has_more_before"`
			HasMoreAfter  *bool   `json:"has_more_after"`
			BeforeCursor  *string `json:"before_cursor"`
			AfterCursor   *string `json:"after_cursor"`
		} `json:"pagination"`
	}
	if err := json.Unmarshal(data, &meta); err != nil {
		return invalidPagination("morning returned invalid pagination metadata")
	}
	if meta.Pagination.HasMoreBefore == nil || meta.Pagination.HasMoreAfter == nil {
		return invalidPagination("morning returned missing pagination flags")
	}
	if pagination.HasMoreBefore != *meta.Pagination.HasMoreBefore || pagination.HasMoreAfter != *meta.Pagination.HasMoreAfter {
		return invalidPagination("morning returned inconsistent pagination flags")
	}
	if count > opts.Limit {
		return invalidPagination("morning returned more items than the requested limit")
	}
	if total != nil && *total < int64(count) {
		return invalidPagination("morning returned a total smaller than the page")
	}
	for _, direction := range []struct {
		more   bool
		cursor string
	}{
		{pagination.HasMoreBefore, pagination.BeforeCursor},
		{pagination.HasMoreAfter, pagination.AfterCursor},
	} {
		if len(direction.cursor) > maxCursorBytes {
			return invalidPagination("morning returned a cursor over 8192 bytes")
		}
		if direction.more && direction.cursor == "" {
			return invalidPagination("morning returned has_more without a cursor")
		}
		if !direction.more && direction.cursor != "" {
			return invalidPagination("morning returned a cursor without has_more")
		}
		if direction.cursor == "END" {
			return invalidPagination("morning returned END as a cursor")
		}
	}
	if opts.After != "" && pagination.AfterCursor == opts.After ||
		opts.Before != "" && pagination.BeforeCursor == opts.Before {
		return invalidPagination("morning returned the same cursor without progress")
	}
	var currentMore bool
	switch {
	case opts.After != "":
		currentMore = pagination.HasMoreAfter
	case opts.Before != "":
		currentMore = pagination.HasMoreBefore
	case forwardDefault:
		currentMore = pagination.HasMoreAfter
	default:
		currentMore = pagination.HasMoreBefore
	}
	if count == 0 && currentMore {
		return invalidPagination("morning returned an empty page that claims more records")
	}
	return nil
}

// channelPath escapes source IDs segment by segment; callers supply fixed resource-name literals.
func channelPath(channelID string, parts ...string) string {
	var builder strings.Builder
	builder.WriteString("/api/v1/channels/")
	builder.WriteString(url.PathEscape(channelID))
	for _, part := range parts {
		builder.WriteString("/")
		builder.WriteString(url.PathEscape(part))
	}
	return builder.String()
}

// ResolveChannel resolves a user reference before constructing ID-only resource paths.
func (c *Client) ResolveChannel(ctx context.Context, ref string) (string, error) {
	var result struct {
		ChannelID string `json:"channelID"`
	}
	data, _, err := c.get(ctx, "/api/v1/resolve", url.Values{"ref": {ref}})
	if err != nil {
		return "", err
	}
	if err := decodeData(data, &result); err != nil {
		return "", err
	}
	if result.ChannelID == "" {
		return "", ErrInvalidResponse.New("morning returned no Channel ID")
	}
	return result.ChannelID, nil
}
