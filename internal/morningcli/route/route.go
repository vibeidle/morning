// Package route parses morning resource paths and flags without connecting to the daemon or reading configuration.
// Paths express reads: nouns and IDs alternate, ending in a noun for lists or an ID for details; write verbs occupy reserved, unimplemented syntax positions.
package route

import (
	"encoding/json/jsontext"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/spf13/pflag"

	base "github.com/vibeidle/morning/internal/base/model"
)

// Resource types depend only on path position, never on guesses from ID literals.
const (
	ResourceSession    = "session"
	ResourceMessage    = "message"
	ResourceSubmessage = "submessage"
	ResourceSubsession = "subsession"
	ResourceChannel    = "channel"
	ResourceContact    = "contact"
	ResourceGroup      = "group"
	ResourceMember     = "member"
	ResourceTool       = "tool"
)

// Scope distinguishes the local index from Channels in the connected morning instance.
type Scope string

const (
	ScopeLocal   Scope = "local"
	ScopeChannel Scope = "channel"
)

// Action is a reserved word for an unimplemented write operation; currently it is recognized during parsing and explicitly rejected.
type Action string

const (
	ActionCreate Action = "create"
	ActionSend   Action = "send"
	ActionCancel Action = "cancel"
)

// Path-segment limits and pagination defaults; limit is an upper bound, and fewer records may be returned.
const (
	maxLimit        = 500
	sessionLimit    = 20
	directoryLimit  = 100
	messageLimit    = 20
	submessageLimit = 20
)

// Route is a parsed structured route; IDs follow resource hierarchy, with meaning determined by Resource.
type Route struct {
	// Scope is local or channel.
	Scope Scope `json:"scope"`
	// ChannelID is nonempty only when Scope is channel and a Channel has been supplied.
	ChannelID string `json:"channelID,omitempty"`
	// Resource is the resource type at the end of the path.
	Resource string `json:"resource"`
	// IDs contains parent IDs such as session and message in order; list routes contain only parent IDs delimiting the list.
	IDs []string `json:"ids,omitempty"`
	// List means read a list; false means read one record's details.
	List bool `json:"list"`
	// Action, when nonempty, is an unimplemented write operation and is not executed.
	Action Action `json:"action,omitempty"`
}

// Query holds list filters and pagination; pointer fields are non-nil only when explicitly supplied by the user.
type Query struct {
	// Filter is the JSON object filter for session.list.
	Filter *string `json:"filter,omitempty"`
	// Subsession retains only messages from the specified subagent subsession.
	Subsession *string `json:"subsession,omitempty"`
	// Sender retains only the specified sender.
	Sender *string `json:"sender,omitempty"`
	// Start and End define the message time range.
	Start *string `json:"start,omitempty"`
	End   *string `json:"end,omitempty"`
	// Type retains only the specified message type.
	Type *string `json:"type,omitempty"`
	// Keyword is the message keyword filter.
	Keyword *string `json:"keyword,omitempty"`
	// Limit is the maximum number of returned records; list routes always supply it explicitly without relying on protocol defaults.
	Limit int `json:"limit,omitempty"`
	// After and Before are mutually exclusive pagination cursors.
	After  *string `json:"after,omitempty"`
	Before *string `json:"before,omitempty"`
}

// Kind is the top-level category of this invocation.
type Kind string

const (
	KindStatus  Kind = "status"
	KindStart   Kind = "start"
	KindStop    Kind = "stop"
	KindEnable  Kind = "enable"
	KindDisable Kind = "disable"
	KindRoute   Kind = "route"
	KindHelp    Kind = "help"
	KindVersion Kind = "version"
)

// Invocation is the parsed result of one CLI invocation.
type Invocation struct {
	Kind       Kind
	JSON       bool
	Foreground bool
	Agent      string
	All        bool
	Route      Route
	Query      Query
	// Help is non-nil only when Kind is KindHelp and a specific path was supplied; nil means root help.
	Help *Help
}

// Help describes usage, available flags, and direct child paths for a reachable path.
type Help struct {
	// Usage is the usage line without flags, such as morning session <sid> message.
	Usage string
	// Flags contains flags accepted by this path, sorted by name.
	Flags []FlagHelp
	// Children lists usage lines for directly reachable child paths.
	Children []string
}

// FlagHelp holds display information for an available flag; Type is empty for boolean flags.
type FlagHelp struct {
	Name      string
	Shorthand string
	Type      string
	Usage     string
}

// Request is an IPC route request; the daemon reads the same structure without reinterpreting command syntax.
type Request struct {
	Route Route `json:"route"`
	Query Query `json:"query"`
}

// Flags binds all Cobra/pflag flags; Cobra holds only flags and help.
type Flags struct {
	JSON       bool
	Help       bool
	Version    bool
	Foreground bool
	Agent      string
	All        bool
	Filter     string

	Subsession string
	Sender     string
	Start      string
	End        string
	Type       string
	Keyword    string

	Limit  int
	After  string
	Before string
}

// Register registers flags for all reachable paths; Parse rejects unsupported combinations.
func Register(fs *pflag.FlagSet, f *Flags) {
	fs.BoolVar(&f.JSON, "json", false, "print one {code,data,message} JSON container")
	fs.BoolVarP(&f.Help, "help", "h", false, "show this help")
	fs.BoolVar(&f.Version, "version", false, "show version information")
	fs.BoolVar(&f.Foreground, "foreground", false, "run the daemon in the foreground (start only)")
	fs.StringVar(&f.Agent, "agent", "", "local coding agent key: claude, codex, pi, or agy")
	fs.BoolVar(&f.All, "all", false, "apply enable or disable to all supported local coding agents")
	fs.StringVar(&f.Filter, "filter", "", "source-declared session list JSON filter; groupID/contactID match exact associations when declared (both use AND)")
	fs.StringVar(&f.Subsession, "subsession", "", "only messages in this subsession (message list only)")
	fs.StringVar(&f.Sender, "sender", "", "only messages from this sender (message list only)")
	fs.StringVar(&f.Start, "start", "", "messages at or after this time (message list only)")
	fs.StringVar(&f.End, "end", "", "messages at or before this time (message list only)")
	fs.StringVar(&f.Type, "type", "", "only messages of this type (message list only)")
	fs.StringVar(&f.Keyword, "keyword", "", "literal substring in local messages or offline backups; online sources return 400 (use the Channel search tool)")
	fs.IntVar(&f.Limit, "limit", 0, "page size from 1 to 500 (default 20, directories 100)")
	fs.StringVar(&f.After, "after", "", "continue after this cursor")
	fs.StringVar(&f.Before, "before", "", "continue before this cursor")
}

// Parse parses arguments into a structured route; all errors are usage errors, and callers should exit with code 2.
// On parse failure, retain the confirmed machine-output mode where possible so callers can write a single failure envelope.
// Empty path arguments are usage errors. After --, action names such as create, send and cancel are literal path arguments.
func Parse(fs *pflag.FlagSet, f *Flags, args []string) (Invocation, error) {
	if err := fs.Parse(args); err != nil {
		return Invocation{JSON: f.JSON || JSONRequested(args)}, ErrUsage.New("Cannot parse the command line; check flags and values")
	}
	if f.Version && !f.Help {
		return Invocation{Kind: KindVersion, JSON: f.JSON}, nil
	}
	positionals := fs.Args()
	dash := fs.ArgsLenAtDash()
	literal := func(index int) bool { return dash >= 0 && index >= dash }
	if slices.Contains(positionals, "") {
		return Invocation{JSON: f.JSON}, ErrUsage.New("Resource IDs in the path cannot be empty")
	}

	inv := Invocation{JSON: f.JSON, Agent: f.Agent, All: f.All}
	switch {
	case len(positionals) == 0:
		inv.Kind = KindStatus
	case positionals[0] == "status":
		if len(positionals) != 1 {
			return Invocation{JSON: f.JSON}, errUnexpected()
		}
		inv.Kind = KindStatus
	case positionals[0] == "start":
		if len(positionals) != 1 {
			return Invocation{JSON: f.JSON}, errUnexpected()
		}
		inv.Kind = KindStart
		inv.Foreground = f.Foreground
	case positionals[0] == "enable" || positionals[0] == "disable":
		if len(positionals) > 2 {
			return Invocation{JSON: f.JSON}, errUnexpected()
		}
		inv.Kind = Kind(positionals[0])
		if len(positionals) == 2 {
			if fs.Changed("agent") {
				return Invocation{JSON: f.JSON}, ErrUsage.New("Specify either a positional agent or --agent, not both")
			}
			inv.Agent = positionals[1]
		}
	case positionals[0] == "stop":
		if len(positionals) != 1 {
			return Invocation{JSON: f.JSON}, errUnexpected()
		}
		inv.Kind = KindStop
	case positionals[0] == "session":
		parsed, err := parseSession(ScopeLocal, "", positionals[1:], func(index int) bool {
			return literal(index + 1)
		})
		if err != nil {
			return Invocation{JSON: f.JSON}, err
		}
		inv.Kind = KindRoute
		inv.Route = parsed
	case positionals[0] == "channel":
		parsed, err := parseChannel(positionals[1:], func(index int) bool {
			return literal(index + 1)
		})
		if err != nil {
			return Invocation{JSON: f.JSON}, err
		}
		inv.Kind = KindRoute
		inv.Route = parsed
	default:
		return Invocation{JSON: f.JSON}, errUnexpected()
	}
	if f.Help {
		if len(positionals) > 0 {
			inv.Help = buildHelp(fs, inv)
		}
		inv.Kind = KindHelp
		return inv, nil
	}
	if err := validateFlags(fs, f, inv); err != nil {
		return Invocation{JSON: f.JSON}, err
	}
	inv.Query = buildQuery(fs, f, inv.Route)
	return inv, nil
}

// JSONRequested looks for --json only before `--`; afterward, --json is a path argument, not an output mode.
func JSONRequested(args []string) bool {
	value := false
	for _, arg := range args {
		if arg == "--" {
			break
		}
		name, raw, found := strings.Cut(arg, "=")
		if name == "--json" {
			if !found {
				value = true
				continue
			}
			parsed, err := strconv.ParseBool(raw)
			value = err == nil && parsed
		}
	}
	return value
}

// parseSession parses the session subtree; tokens excludes the leading session, and literal uses subtree indexes.
// An action is recognized only in its designated position and must end the path.
func parseSession(scope Scope, channelID string, tokens []string, literal func(int) bool) (Route, error) {
	r := Route{Scope: scope, ChannelID: channelID, Resource: ResourceSession}
	if len(tokens) == 0 {
		r.List = true
		return r, nil
	}
	if !literal(0) && tokens[0] == string(ActionCreate) {
		if len(tokens) != 1 {
			return Route{}, errUnexpected()
		}
		r.Action = ActionCreate
		return r, nil
	}
	if len(tokens) == 1 {
		r.IDs = []string{tokens[0]}
		return r, nil
	}
	sessionID := tokens[0]
	if !literal(1) {
		switch tokens[1] {
		case string(ActionSend):
			if len(tokens) != 2 {
				return Route{}, errUnexpected()
			}
			r.Action = ActionSend
			r.IDs = []string{sessionID}
			return r, nil
		case string(ActionCancel):
			if len(tokens) != 2 {
				return Route{}, errUnexpected()
			}
			r.Action = ActionCancel
			r.IDs = []string{sessionID}
			return r, nil
		}
	}
	switch tokens[1] {
	case ResourceMessage:
		switch len(tokens) {
		case 2:
			r.Resource = ResourceMessage
			r.List = true
			r.IDs = []string{sessionID}
			return r, nil
		case 3:
			r.Resource = ResourceMessage
			r.IDs = []string{sessionID, tokens[2]}
			return r, nil
		case 4:
			if tokens[3] != ResourceSubmessage {
				return Route{}, errUnexpected()
			}
			r.Resource = ResourceSubmessage
			r.List = true
			r.IDs = []string{sessionID, tokens[2]}
			return r, nil
		}
		return Route{}, errUnexpected()
	case ResourceSubsession:
		if len(tokens) != 3 {
			return Route{}, errUnexpected()
		}
		r.Resource = ResourceSubsession
		r.IDs = []string{sessionID, tokens[2]}
		return r, nil
	default:
		return Route{}, errUnexpected()
	}
}

// parseChannel parses the channel subtree; tokens excludes the leading channel.
func parseChannel(tokens []string, literal func(int) bool) (Route, error) {
	r := Route{Scope: ScopeChannel, Resource: ResourceChannel}
	if len(tokens) == 0 {
		r.List = true
		return r, nil
	}
	if len(tokens) == 1 {
		r.ChannelID = tokens[0]
		return r, nil
	}
	channelID := tokens[0]
	switch tokens[1] {
	case ResourceSession:
		return parseSession(ScopeChannel, channelID, tokens[2:], func(index int) bool {
			return literal(index + 2)
		})
	case ResourceContact:
		r.ChannelID = channelID
		r.Resource = ResourceContact
		switch len(tokens) {
		case 2:
			r.List = true
			return r, nil
		case 3:
			r.IDs = []string{tokens[2]}
			return r, nil
		}
		return Route{}, errUnexpected()
	case ResourceGroup:
		r.ChannelID = channelID
		switch len(tokens) {
		case 2:
			r.Resource = ResourceGroup
			r.List = true
			return r, nil
		case 3:
			r.Resource = ResourceGroup
			r.IDs = []string{tokens[2]}
			return r, nil
		case 4:
			if tokens[3] != ResourceMember {
				return Route{}, errUnexpected()
			}
			r.Resource = ResourceMember
			r.List = true
			r.IDs = []string{tokens[2]}
			return r, nil
		}
		return Route{}, errUnexpected()
	case ResourceTool:
		r.ChannelID = channelID
		r.Resource = ResourceTool
		switch len(tokens) {
		case 2:
			r.List = true
			return r, nil
		case 3:
			r.IDs = []string{tokens[2]}
			return r, nil
		}
		return Route{}, errUnexpected()
	default:
		return Route{}, errUnexpected()
	}
}

// allowedFlags is the single source for paths and their available flags, shared by flag validation and path help.
func allowedFlags(inv Invocation) map[string]bool {
	allowed := map[string]bool{"json": true, "help": true, "version": true}
	switch inv.Kind {
	case KindStatus:
		allowed["agent"] = true
	case KindStart:
		allowed["agent"] = true
		allowed["foreground"] = true
	case KindStop:
		allowed["agent"] = true
	case KindEnable, KindDisable:
		allowed["agent"] = true
		allowed["all"] = true
	case KindRoute:
		if inv.Route.Scope == ScopeLocal {
			allowed["agent"] = true
		}
		if inv.Route.Action != "" || !inv.Route.List {
			return allowed
		}
		switch inv.Route.Resource {
		case ResourceTool:
			return allowed
		}
		allowed["limit"] = true
		allowed["after"] = true
		allowed["before"] = true
		if inv.Route.Resource == ResourceSession {
			allowed["filter"] = true
		}
		if inv.Route.Resource == ResourceMessage {
			allowed["subsession"] = true
			allowed["sender"] = true
			allowed["start"] = true
			allowed["end"] = true
			allowed["type"] = true
			allowed["keyword"] = true
		}
	}
	return allowed
}

// buildHelp reuses allowedFlags and parsed results to generate help for a path.
func buildHelp(fs *pflag.FlagSet, inv Invocation) *Help {
	allowed := allowedFlags(inv)
	help := &Help{Usage: helpUsage(inv), Children: helpChildren(inv)}
	fs.VisitAll(func(flag *pflag.Flag) {
		if !allowed[flag.Name] {
			return
		}
		flagType := ""
		if flag.Value.Type() != "bool" {
			flagType = flag.Value.Type()
		}
		help.Flags = append(help.Flags, FlagHelp{Name: flag.Name, Shorthand: flag.Shorthand, Type: flagType, Usage: flag.Usage})
	})
	sort.Slice(help.Flags, func(i, j int) bool { return help.Flags[i].Name < help.Flags[j].Name })
	return help
}

// helpUsage returns a path usage line without flags.
func helpUsage(inv Invocation) string {
	switch inv.Kind {
	case KindStatus:
		return "morning agent-session status"
	case KindStart:
		return "morning agent-session start"
	case KindStop:
		return "morning agent-session stop"
	case KindEnable, KindDisable:
		return "morning agent-session " + string(inv.Kind)
	case KindRoute:
		if inv.Route.Action != "" {
			if inv.Route.Action == ActionCreate {
				return "morning session create"
			}
			return "morning session <sid> " + string(inv.Route.Action)
		}
		return "morning " + routePath(inv.Route)
	default:
		return "morning"
	}
}

// routePath generates a placeholder path from parsed results, avoiding echoing user-supplied IDs into help.
func routePath(r Route) string {
	if r.Scope == ScopeChannel {
		switch r.Resource {
		case ResourceChannel:
			if r.List {
				return "channel"
			}
			return "channel <ref>"
		case ResourceContact:
			if r.List {
				return "channel <ref> contact"
			}
			return "channel <ref> contact <id>"
		case ResourceGroup:
			if r.List {
				return "channel <ref> group"
			}
			return "channel <ref> group <gid>"
		case ResourceMember:
			return "channel <ref> group <gid> member"
		case ResourceTool:
			if r.List {
				return "channel <ref> tool"
			}
			return "channel <ref> tool <name>"
		default:
			return "channel <ref> " + sessionPath(r)
		}
	}
	return sessionPath(r)
}

// sessionPath returns the session subtree path without the channel prefix.
func sessionPath(r Route) string {
	switch r.Resource {
	case ResourceSession:
		if r.List {
			return "session"
		}
		return "session <sid>"
	case ResourceMessage:
		if r.List {
			return "session <sid> message"
		}
		return "session <sid> message <mid>"
	case ResourceSubmessage:
		return "session <sid> message <mid> submessage"
	case ResourceSubsession:
		return "session <sid> subsession <subID>"
	default:
		return "session"
	}
}

// helpChildren lists usage for directly reachable child paths.
func helpChildren(inv Invocation) []string {
	if inv.Kind != KindRoute || inv.Route.Action != "" {
		return nil
	}
	r := inv.Route
	sessionPrefix := "morning session"
	if r.Scope == ScopeChannel {
		sessionPrefix = "morning channel <ref> session"
	}
	switch r.Resource {
	case ResourceChannel:
		if r.List {
			return []string{"morning channel <ref>"}
		}
		return []string{
			"morning channel <ref> session",
			"morning channel <ref> contact",
			"morning channel <ref> group",
			"morning channel <ref> tool",
		}
	case ResourceSession:
		if r.List {
			return []string{sessionPrefix + " <sid>"}
		}
		return []string{sessionPrefix + " <sid> message", sessionPrefix + " <sid> subsession <subID>"}
	case ResourceMessage:
		if r.List {
			return []string{sessionPrefix + " <sid> message <mid>"}
		}
		return []string{sessionPrefix + " <sid> message <mid> submessage"}
	case ResourceContact:
		if r.List {
			return []string{"morning channel <ref> contact <id>"}
		}
	case ResourceGroup:
		if r.List {
			return []string{"morning channel <ref> group <gid>"}
		}
		return []string{"morning channel <ref> group <gid> member"}
	case ResourceTool:
		if r.List {
			return []string{"morning channel <ref> tool <name>"}
		}
	}
	return nil
}

// validateFlags rejects flags incompatible with the current path before execution, avoiding usage errors discovered only after connecting to the daemon.
func validateFlags(fs *pflag.FlagSet, f *Flags, inv Invocation) error {
	allowed := allowedFlags(inv)
	var unknown string
	fs.Visit(func(flag *pflag.Flag) {
		if unknown == "" && !allowed[flag.Name] {
			unknown = flag.Name
		}
	})
	if unknown != "" {
		return ErrUsage.Newf("Flag --%s is not supported for this command", unknown)
	}
	switch inv.Kind {
	case KindEnable, KindDisable:
		if inv.All && inv.Agent != "" {
			return ErrUsage.New("--all cannot be combined with a specific agent")
		}
		if !inv.All && inv.Agent == "" {
			return ErrUsage.New("Specify an agent (claude, codex, pi, agy) or --all")
		}
		if inv.Agent != "" {
			if _, ok := base.LookupLocalAgent(inv.Agent); !ok {
				return ErrUsage.New("Agent must be claude, codex, pi, or agy")
			}
		}
	case KindStart, KindStop:
		if inv.Agent == "" {
			return ErrUsage.New("--agent is required (claude, codex, pi, or agy)")
		}
		if _, ok := base.LookupLocalAgent(inv.Agent); !ok {
			return ErrUsage.New("Agent must be claude, codex, pi, or agy")
		}
	case KindStatus, KindRoute:
		if inv.Agent != "" {
			if _, ok := base.LookupLocalAgent(inv.Agent); !ok {
				return ErrUsage.New("Agent must be claude, codex, pi, or agy")
			}
		}
	}
	if fs.Changed("filter") && (f.Filter == "" || !jsontext.Value(f.Filter).IsValid() || jsontext.Value(f.Filter).Kind() != '{') {
		return ErrUsage.New("--filter must be a JSON object")
	}
	if fs.Changed("limit") && (f.Limit < 1 || f.Limit > maxLimit) {
		return ErrUsage.Newf("--limit must be between 1 and %d", maxLimit)
	}
	if fs.Changed("after") && fs.Changed("before") {
		return ErrUsage.New("--after and --before are mutually exclusive")
	}
	return nil
}

// buildQuery copies explicit filters and pagination parameters and supplies the default list limit.
func buildQuery(fs *pflag.FlagSet, f *Flags, r Route) Query {
	q := Query{}
	if r.List {
		q.Limit = f.Limit
		if !fs.Changed("limit") {
			q.Limit = defaultLimit(r.Resource)
		}
	}
	set := func(name string, value string) *string {
		if !fs.Changed(name) {
			return nil
		}
		copied := value
		return &copied
	}
	q.Filter = set("filter", f.Filter)
	q.Subsession = set("subsession", f.Subsession)
	q.Sender = set("sender", f.Sender)
	q.Start = set("start", f.Start)
	q.End = set("end", f.End)
	q.Type = set("type", f.Type)
	q.Keyword = set("keyword", f.Keyword)
	q.After = set("after", f.After)
	q.Before = set("before", f.Before)
	return q
}

func defaultLimit(resource string) int {
	switch resource {
	case ResourceSession:
		return sessionLimit
	case ResourceMessage:
		return messageLimit
	case ResourceSubmessage:
		return submessageLimit
	case ResourceChannel, ResourceContact, ResourceGroup, ResourceMember:
		return directoryLimit
	default:
		return 0
	}
}

// errUnexpected does not echo the complete path, preventing ID contents from being copied into diagnostics and logs.
func errUnexpected() error {
	return ErrUsage.New("Unsupported command or resource path")
}
