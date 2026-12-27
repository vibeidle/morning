package main

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	stderrors "errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/spf13/cobra"

	"github.com/vibeidle/morning/internal/base/channelclient"
	"github.com/vibeidle/morning/internal/base/channelrpc"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morningcli/cli"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/tunnel"
	"github.com/vibeidle/morning/pkg/version"
)

type channelCheckOptions struct {
	Transport string
	Tier      string
	Timeout   time.Duration
	JSON      bool
	APIKey    string
	ChannelID string
	Finger    string
}

type channelCheckItem struct {
	Name   string `json:"name"`
	Status string `json:"status"`
	Detail string `json:"detail,omitempty"`
}

type channelCheckReport struct {
	Passed    bool               `json:"passed"`
	Uncovered int                `json:"uncovered"`
	Transport string             `json:"transport"`
	Tier      string             `json:"tier"`
	Checks    []channelCheckItem `json:"checks"`
}

func channelCheckCommand(started *bool) *cobra.Command {
	var opts channelCheckOptions
	cmd := &cobra.Command{
		Use:   "check [URL | -- CMD [ARGS...]]",
		Short: "Run the black-box Channel conformance harness against any language or transport",
		Long:  "Verify initialize/tools/list schema validity, standard tool contracts, pagination boundaries and FilterHash tamper rejection, stream termination and consecutive frame IDs, sync.pull idempotency and sync.delta observation, and stdio stdout JSON hygiene.",
		RunE: func(cmd *cobra.Command, args []string) error {
			*started = true
			if len(args) == 0 {
				err := errors.ErrInvalidArgument.New("Provide a target URL or a command after -- (for example: morning channel check --transport stdio -- python3 channel.py).")
				if opts.JSON {
					cli.WriteFailure(cmd.OutOrStdout(), err)
					return cliFailure{err: err, code: 1}
				}
				return err
			}
			report, err := runChannelCheck(cmd.Context(), opts, args)
			failure := err
			if failure == nil && !report.Passed {
				failure = errors.ErrInvalidArgument.New("Channel conformance check failed.")
			}
			if opts.JSON {
				if failure != nil {
					cli.WriteFailureData(cmd.OutOrStdout(), failure, report)
					return cliFailure{err: failure, code: 1}
				}
				return cli.WriteContainer(cmd.OutOrStdout(), report, "")
			}
			renderChannelCheckText(cmd.OutOrStdout(), report)
			return failure
		},
	}
	cmd.Flags().StringVar(&opts.Transport, "transport", "", "Channel transport: stdio, ws, or yamux (auto-detected when omitted)")
	cmd.Flags().StringVar(&opts.Tier, "tier", "auto", "Required minimum conformance tier: auto, t0, t2, or t3")
	cmd.Flags().DurationVar(&opts.Timeout, "timeout", 15*time.Second, "Timeout for conformance execution")
	cmd.Flags().BoolVar(&opts.JSON, "json", false, "Output structured JSON conformance report")
	cmd.Flags().StringVar(&opts.APIKey, "api-key", "", "Optional Bearer API key when dialing a ws or yamux endpoint")
	cmd.Flags().StringVar(&opts.ChannelID, "channel-id", "", "Optional X-Channel-ID header when dialing a ws or yamux endpoint")
	cmd.Flags().StringVar(&opts.Finger, "finger", "", "Optional X-Finger header when dialing a ws or yamux endpoint")
	return cmd
}

func renderChannelCheckText(w io.Writer, report channelCheckReport) {
	status := "PASS"
	if !report.Passed {
		status = "FAIL"
	}
	_, _ = fmt.Fprintf(w, "Channel check: %s (transport=%s, tier=%s, uncovered=%d)\n", status, report.Transport, report.Tier, report.Uncovered)
	for _, item := range report.Checks {
		if item.Detail != "" {
			_, _ = fmt.Fprintf(w, "  [%s] %s: %s\n", strings.ToUpper(item.Status), item.Name, item.Detail)
		} else {
			_, _ = fmt.Fprintf(w, "  [%s] %s\n", strings.ToUpper(item.Status), item.Name)
		}
	}
}

func detectCheckTransport(explicit string, args []string) (string, error) {
	t := strings.ToLower(strings.TrimSpace(explicit))
	if t == "" {
		if len(args) == 1 && (strings.HasPrefix(args[0], "ws://") || strings.HasPrefix(args[0], "wss://")) {
			return "ws", nil
		}
		if len(args) == 1 && (strings.HasPrefix(args[0], "http://") || strings.HasPrefix(args[0], "https://")) {
			return "yamux", nil
		}
		return "stdio", nil
	}
	switch t {
	case "stdio", "ws", "yamux":
		return t, nil
	default:
		return "", errors.ErrInvalidArgument.New("Unsupported --transport; use stdio, ws, or yamux.")
	}
}

type syncDeltaObserver struct {
	mu           sync.Mutex
	baseline     int64
	conflictSent bool
	accepted     bool
	sawConfirm   bool
	invalidCount int
	totalEvents  int
	notify       chan struct{}
}

func newSyncDeltaObserver() *syncDeltaObserver {
	return &syncDeltaObserver{notify: make(chan struct{}, 1)}
}

func (o *syncDeltaObserver) setBaseline(seq int64) {
	o.mu.Lock()
	o.baseline = seq
	o.mu.Unlock()
}

func (o *syncDeltaObserver) handleEvents(raw jsontext.Value) (map[string]any, error) {
	var req struct {
		Events []struct {
			Type string         `json:"type"`
			Data jsontext.Value `json:"data"`
		} `json:"events"`
	}
	if err := json.Unmarshal(raw, &req); err != nil || len(req.Events) == 0 || len(req.Events) > 200 {
		return nil, errors.ErrInvalidArgument.New("Expected 1 to 200 events.")
	}
	results := make([]map[string]string, 0, len(req.Events))
	o.mu.Lock()
	defer o.mu.Unlock()
	for _, ev := range req.Events {
		if ev.Type != "sync.delta" {
			results = append(results, map[string]string{"notification": "accepted"})
			continue
		}
		o.totalEvents++
		var delta struct {
			Seq              int64 `json:"seq"`
			FullSyncRequired bool  `json:"fullSyncRequired"`
		}
		if json.Unmarshal(ev.Data, &delta) != nil || (delta.Seq < 1 && !delta.FullSyncRequired) {
			o.invalidCount++
			results = append(results, map[string]string{"notification": "rejected"})
			continue
		}
		switch {
		case !o.conflictSent:
			o.conflictSent = true
			results = append(results, map[string]string{"notification": "conflict"})
		case delta.FullSyncRequired:
			o.sawConfirm = true
			o.accepted = true
			if delta.Seq > o.baseline {
				o.baseline = delta.Seq
			}
			results = append(results, map[string]string{"notification": "accepted"})
		case o.baseline > 0 && delta.Seq == o.baseline+1:
			o.accepted = true
			o.baseline = delta.Seq
			results = append(results, map[string]string{"notification": "accepted"})
		case o.baseline > 0 && delta.Seq == o.baseline:
			results = append(results, map[string]string{"notification": "duplicate"})
		default:
			results = append(results, map[string]string{"notification": "conflict"})
		}
	}
	select {
	case o.notify <- struct{}{}:
	default:
	}
	return map[string]any{"events": results}, nil
}

func (o *syncDeltaObserver) waitObserved(ctx context.Context, wait time.Duration) (total int, conflictSent, accepted, sawConfirm bool, invalid int) {
	deadline := time.NewTimer(wait)
	defer deadline.Stop()
	for {
		o.mu.Lock()
		done := o.accepted && o.conflictSent
		total, conflictSent, accepted, sawConfirm, invalid = o.totalEvents, o.conflictSent, o.accepted, o.sawConfirm, o.invalidCount
		o.mu.Unlock()
		if done {
			return
		}
		select {
		case <-o.notify:
		case <-deadline.C:
			return
		case <-ctx.Done():
			return
		}
	}
}

type checkHarness struct {
	client    *channelclient.Client
	peer      *channelrpc.Peer
	transport string
	deltas    *syncDeltaObserver
	cleanup   func()
}

func runChannelCheck(ctx context.Context, opts channelCheckOptions, args []string) (channelCheckReport, error) {
	transport, err := detectCheckTransport(opts.Transport, args)
	if err != nil {
		return channelCheckReport{}, err
	}
	requiredTier := strings.ToLower(strings.TrimSpace(opts.Tier))
	switch requiredTier {
	case "", "auto", "t0", "t2", "t3":
	case "t1":
		return channelCheckReport{}, errors.ErrInvalidArgument.New("Tier T1 (push-only) is not supported; use auto, t0, t2, or t3.")
	default:
		return channelCheckReport{}, errors.ErrInvalidArgument.New("Unsupported --tier; use auto, t0, t2, or t3.")
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	report := channelCheckReport{
		Passed:    true,
		Transport: transport,
		Tier:      "none",
	}
	addCheck := func(name, status, detail string) {
		switch status {
		case "fail":
			report.Passed = false
		case "uncovered":
			report.Uncovered++
		}
		report.Checks = append(report.Checks, channelCheckItem{Name: name, Status: status, Detail: detail})
	}

	harness, err := openCheckHarness(runCtx, transport, opts, args)
	if err != nil {
		if transport == "stdio" && stderrors.Is(err, channelrpc.ErrProtocolViolation) {
			addCheck("stdout_hygiene", "fail", "non-JSON output detected on stdout")
			return report, nil
		}
		addCheck("connect", "fail", err.Error())
		return report, nil
	}
	defer harness.cleanup()

	if harness.peer != nil {
		_, initErr := harness.peer.Initialize(runCtx, channelrpc.InitializeParams{
			ProtocolVersion: channelrpc.Subprotocol,
			ClientInfo:      channelrpc.PeerInfo{Name: "morning-check", Version: version.Current()},
			Capabilities:    map[string]any{"streaming": true, "files": true},
		})
		if initErr != nil {
			if transport == "stdio" && stderrors.Is(harness.peer.Err(), channelrpc.ErrProtocolViolation) {
				addCheck("stdout_hygiene", "fail", "non-JSON output detected on stdout")
				return report, nil
			}
			addCheck("initialize_and_ping", "fail", initErr.Error())
			return report, nil
		}
		if pingErr := harness.peer.Ping(runCtx); pingErr != nil {
			addCheck("initialize_and_ping", "fail", "ping failed: "+pingErr.Error())
			return report, nil
		}
		addCheck("initialize_and_ping", "pass", "initialize (protocolVersion="+channelrpc.Subprotocol+") and ping succeeded")
	}

	specs, err := harness.client.ListTools(runCtx)
	if err != nil {
		if transport == "stdio" && harness.peer != nil && stderrors.Is(harness.peer.Err(), channelrpc.ErrProtocolViolation) {
			addCheck("stdout_hygiene", "fail", "non-JSON output detected on stdout")
			return report, nil
		}
		addCheck("tools_list_schema", "fail", err.Error())
		return report, nil
	}
	declared := make(map[string]channelclient.ToolSpec, len(specs))
	schemaErr := ""
	for i, spec := range specs {
		if _, dup := declared[spec.Name]; dup {
			schemaErr = fmt.Sprintf("duplicate tool declaration %q at index %d", spec.Name, i)
			break
		}
		compiled, _, compileErr := channelclient.CompileTool(spec)
		if compileErr != nil {
			schemaErr = fmt.Sprintf("invalid tool %q: %s", spec.Name, errors.Describe(compileErr).Text())
			break
		}
		declared[compiled.Name] = compiled
	}
	if schemaErr != "" {
		addCheck("tools_list_schema", "fail", schemaErr)
		return report, nil
	}
	achieved := inferConformanceTier(declared)
	report.Tier = achieved
	if requiredTier != "" && requiredTier != "auto" && tierRank(achieved) < tierRank(requiredTier) {
		addCheck("tools_list_schema", "fail", fmt.Sprintf("declared tools satisfy %s, below required %s", achieved, requiredTier))
	} else {
		addCheck("tools_list_schema", "pass", fmt.Sprintf("%d valid tools declared (tier=%s)", len(specs), achieved))
	}

	if _, hasInfo := declared[channelclient.ToolChannelInfo]; hasInfo {
		if _, err := harness.client.Info(runCtx); err != nil {
			addCheck("channel_info_contract", "fail", err.Error())
		} else {
			addCheck("channel_info_contract", "pass", "channel.info returned valid metadata")
		}
	}

	if _, hasSessions := declared[channelclient.ToolSessionList]; hasSessions {
		firstPage, sessionErr := verifyStandardReadTools(runCtx, harness.client, declared)
		if sessionErr != nil {
			addCheck("standard_tool_contracts", "fail", sessionErr.Error())
		} else {
			addCheck("standard_tool_contracts", "pass", fmt.Sprintf("session/message read tools passed (%d sessions on page 1)", len(firstPage.Items)))
		}
		p1, pagErr := verifyPaginationBoundaries(runCtx, harness.client)
		if pagErr != nil {
			addCheck("pagination_boundaries", "fail", pagErr.Error())
		} else {
			addCheck("pagination_boundaries", "pass", "pagination limits, forward/backward boundaries, and invalid cursor rejection passed")
		}
		fhStatus, fhDetail := verifyFilterHashTamper(runCtx, harness.client, declared[channelclient.ToolSessionList], p1)
		addCheck("filter_hash_tamper", fhStatus, fhDetail)
		if fhStatus == "uncovered" && tierRank(requiredTier) >= tierRank("t2") {
			report.Passed = false
		}
	} else if _, hasSend := declared[channelclient.ToolMessageSend]; hasSend {
		addCheck("standard_tool_contracts", "pass", "send-only (T0) declaration verified (message.send not invoked against live target)")
	}

	if _, hasSync := declared[channelclient.ToolSyncPull]; hasSync {
		syncRes, syncErr := verifyStreamAndSyncPull(runCtx, harness.client, declared)
		if syncErr != nil {
			addCheck("sync_pull_stream", "fail", syncErr.Error())
		} else {
			if harness.deltas != nil {
				harness.deltas.setBaseline(syncRes.Seq)
			}
			addCheck("sync_pull_stream", "pass", fmt.Sprintf("sync.pull consecutive IDs, trailer counts, termination, and idempotency passed (seq=%d, contacts=%d, groups=%d)", syncRes.Seq, syncRes.Contacts, syncRes.Groups))
		}
		deltaStatus, deltaDetail := verifySyncDeltaObservation(runCtx, harness.deltas)
		addCheck("sync_delta_events", deltaStatus, deltaDetail)
		if deltaStatus == "uncovered" && requiredTier == "t3" {
			report.Passed = false
		}
	}

	if transport == "stdio" {
		if harness.peer != nil && stderrors.Is(harness.peer.Err(), channelrpc.ErrProtocolViolation) {
			addCheck("stdout_hygiene", "fail", "non-JSON output detected on stdout")
		} else {
			addCheck("stdout_hygiene", "pass", "all stdout frames were valid NDJSON JSON-RPC 2.0")
		}
	}
	return report, nil
}

func inferConformanceTier(declared map[string]channelclient.ToolSpec) string {
	_, hasSend := declared[channelclient.ToolMessageSend]
	_, hasSessionList := declared[channelclient.ToolSessionList]
	_, hasSessionGet := declared[channelclient.ToolSessionGet]
	_, hasMessageList := declared[channelclient.ToolMessageList]
	_, hasMessageGet := declared[channelclient.ToolMessageGet]
	_, hasSync := declared[channelclient.ToolSyncPull]
	_, hasContact := declared[channelclient.ToolContactGet]
	_, hasGroup := declared[channelclient.ToolGroupGet]
	hasT2 := hasSessionList && hasSessionGet && hasMessageList && hasMessageGet
	if hasT2 && hasSync && hasContact && hasGroup {
		return "t3"
	}
	if hasT2 {
		return "t2"
	}
	if hasSend {
		return "t0"
	}
	return "custom"
}

func tierRank(tier string) int {
	switch tier {
	case "t0":
		return 1
	case "t2":
		return 2
	case "t3":
		return 3
	default:
		return 0
	}
}

func verifyStandardReadTools(ctx context.Context, client *channelclient.Client, declared map[string]channelclient.ToolSpec) (channelclient.SessionPage, error) {
	page, err := client.ListSessions(ctx, "", "", channelclient.SessionFilter{}, 20)
	if err != nil {
		return page, fmt.Errorf("session.list failed: %w", err)
	}
	if len(page.Items) > 0 {
		first := page.Items[0]
		if _, ok := declared[channelclient.ToolSessionGet]; ok {
			if _, err := client.GetSession(ctx, first.ID); err != nil {
				return page, fmt.Errorf("session.get(%s) failed: %w", first.ID, err)
			}
		}
		if _, ok := declared[channelclient.ToolMessageList]; ok {
			msgs, err := client.ListMessages(ctx, channelclient.MessageQuery{SessionID: first.ID, Limit: 20})
			if err != nil {
				return page, fmt.Errorf("message.list(%s) failed: %w", first.ID, err)
			}
			if len(msgs.Items) > 0 {
				if _, ok := declared[channelclient.ToolMessageGet]; ok {
					if _, err := client.GetMessage(ctx, first.ID, msgs.Items[0].ID); err != nil {
						return page, fmt.Errorf("message.get(%s) failed: %w", msgs.Items[0].ID, err)
					}
				}
			}
		}
	}
	return page, nil
}

func verifyPaginationBoundaries(ctx context.Context, client *channelclient.Client) (channelclient.SessionPage, error) {
	p1, err := client.ListSessions(ctx, "", "", channelclient.SessionFilter{}, 1)
	if err != nil {
		return p1, fmt.Errorf("limit=1 page failed: %w", err)
	}
	if p1.Pagination.HasMoreAfter && p1.Pagination.AfterCursor != "" {
		p2, err := client.ListSessions(ctx, p1.Pagination.AfterCursor, "", channelclient.SessionFilter{}, 1)
		if err != nil {
			return p1, fmt.Errorf("after cursor page failed: %w", err)
		}
		if len(p1.Items) > 0 && len(p2.Items) > 0 && p1.Items[0].ID == p2.Items[0].ID {
			return p1, errors.ErrUpstream.New("after cursor returned duplicate session ID")
		}
	}
	if _, err := client.ListSessions(ctx, "", "END", channelclient.SessionFilter{}, 1); err != nil {
		return p1, fmt.Errorf("before=END boundary failed: %w", err)
	}
	if _, err := client.CallTool(ctx, channelclient.ToolRequest{
		CallID:    string(base.NewToolCallID()),
		Name:      channelclient.ToolSessionList,
		Arguments: jsontext.Value(`{"after":"a","before":"b","limit":1}`),
		ReadOnly:  true,
	}, nil); !errors.Is(err, errors.ErrInvalidArgument) {
		return p1, fmt.Errorf("expected invalid_argument for simultaneous after+before, got %v", err)
	}
	if _, err := client.CallTool(ctx, channelclient.ToolRequest{
		CallID:    string(base.NewToolCallID()),
		Name:      channelclient.ToolSessionList,
		Arguments: jsontext.Value(`{"after":"END","limit":1}`),
		ReadOnly:  true,
	}, nil); !errors.Is(err, errors.ErrInvalidArgument) {
		return p1, fmt.Errorf("expected invalid_argument for after=END, got %v", err)
	}
	if _, err := client.CallTool(ctx, channelclient.ToolRequest{
		CallID:    string(base.NewToolCallID()),
		Name:      channelclient.ToolSessionList,
		Arguments: jsontext.Value(`{"after":"tampered-invalid-cursor","limit":1}`),
		ReadOnly:  true,
	}, nil); !errors.Is(err, errors.ErrInvalidArgument) {
		return p1, fmt.Errorf("expected invalid_argument for tampered cursor, got %v", err)
	}
	return p1, nil
}

func verifyFilterHashTamper(ctx context.Context, client *channelclient.Client, sessionSpec channelclient.ToolSpec, p1 channelclient.SessionPage) (string, string) {
	if !p1.Pagination.HasMoreAfter || p1.Pagination.AfterCursor == "" {
		return "uncovered", "session.list returned fewer than 2 items (no after_cursor available to test cross-scope FilterHash rejection)"
	}
	prop, sampleVal, ok := schemaCompatibleFilterSample(sessionSpec.InputSchema)
	if !ok {
		return "uncovered", "session.list declares no testable filter property for FilterHash tamper verification"
	}
	validFilterArgs, _ := json.Marshal(map[string]any{
		"limit":  1,
		"filter": map[string]any{prop: sampleVal},
	})
	if _, err := client.CallTool(ctx, channelclient.ToolRequest{
		CallID:    string(base.NewToolCallID()),
		Name:      channelclient.ToolSessionList,
		Arguments: validFilterArgs,
		ReadOnly:  true,
	}, nil); err != nil {
		return "fail", fmt.Sprintf("schema-valid filter.%s=%v was rejected without cursor: %v", prop, sampleVal, err)
	}
	tamperArgs, _ := json.Marshal(map[string]any{
		"after":  p1.Pagination.AfterCursor,
		"limit":  1,
		"filter": map[string]any{prop: sampleVal},
	})
	if _, err := client.CallTool(ctx, channelclient.ToolRequest{
		CallID:    string(base.NewToolCallID()),
		Name:      channelclient.ToolSessionList,
		Arguments: tamperArgs,
		ReadOnly:  true,
	}, nil); !errors.Is(err, errors.ErrInvalidArgument) {
		return "fail", fmt.Sprintf("expected invalid_argument when cursor FilterHash mismatches filter.%s=%v, got %v", prop, sampleVal, err)
	}
	return "pass", fmt.Sprintf("rejected unfiltered cursor reused with schema-valid filter.%s", prop)
}

func schemaCompatibleFilterSample(inputSchema jsontext.Value) (string, any, bool) {
	type propSchema struct {
		Type      string `json:"type"`
		Enum      []any  `json:"enum"`
		Const     any    `json:"const"`
		MinLength int    `json:"minLength"`
		Examples  []any  `json:"examples"`
		Default   any    `json:"default"`
		Pattern   string `json:"pattern"`
	}
	var root struct {
		Properties struct {
			Filter struct {
				Properties map[string]propSchema `json:"properties"`
			} `json:"filter"`
		} `json:"properties"`
	}
	if len(bytes.TrimSpace(inputSchema)) == 0 || json.Unmarshal(inputSchema, &root) != nil {
		return "", nil, false
	}
	sampleFor := func(p propSchema) (any, bool) {
		if p.Const != nil {
			return p.Const, true
		}
		if len(p.Enum) > 0 {
			return p.Enum[0], true
		}
		if len(p.Examples) > 0 {
			return p.Examples[0], true
		}
		if p.Default != nil {
			return p.Default, true
		}
		if p.Pattern != "" {
			return nil, false
		}
		switch p.Type {
		case "string":
			n := max(p.MinLength, 8)
			return strings.Repeat("a", n), true
		case "boolean":
			return true, true
		case "integer", "number":
			return 1, true
		default:
			return nil, false
		}
	}
	names := make([]string, 0, len(root.Properties.Filter.Properties))
	for name := range root.Properties.Filter.Properties {
		names = append(names, name)
	}
	slices.Sort(names)
	ordered := append([]string{"contactID", "groupID"}, names...)
	seen := make(map[string]bool)
	for _, name := range ordered {
		if seen[name] {
			continue
		}
		seen[name] = true
		p, exists := root.Properties.Filter.Properties[name]
		if !exists {
			continue
		}
		if val, ok := sampleFor(p); ok {
			return name, val, true
		}
	}
	return "", nil, false
}

func verifyStreamAndSyncPull(ctx context.Context, client *channelclient.Client, declared map[string]channelclient.ToolSpec) (channelclient.SyncResult, error) {
	var contacts1, groups1 []string
	res1, err := client.Sync(ctx, false, func(rec channelclient.SyncRecord) error {
		if rec.Contact != nil {
			contacts1 = append(contacts1, rec.Contact.ID)
		}
		if rec.Group != nil {
			groups1 = append(groups1, rec.Group.ID)
		}
		return nil
	})
	if err != nil {
		return res1, fmt.Errorf("first sync.pull failed: %w", err)
	}
	if res1.Seq < 1 {
		return res1, fmt.Errorf("sync.pull seq = %d, want >= 1", res1.Seq)
	}
	var contacts2, groups2 []string
	res2, err := client.Sync(ctx, false, func(rec channelclient.SyncRecord) error {
		if rec.Contact != nil {
			contacts2 = append(contacts2, rec.Contact.ID)
		}
		if rec.Group != nil {
			groups2 = append(groups2, rec.Group.ID)
		}
		return nil
	})
	if err != nil {
		return res1, fmt.Errorf("second sync.pull failed: %w", err)
	}
	slices.Sort(contacts1)
	slices.Sort(contacts2)
	slices.Sort(groups1)
	slices.Sort(groups2)
	if res1 != res2 || !slices.Equal(contacts1, contacts2) || !slices.Equal(groups1, groups2) {
		return res1, fmt.Errorf("sync.pull is not idempotent: first=%+v second=%+v", res1, res2)
	}
	if len(contacts1) > 0 {
		if _, ok := declared[channelclient.ToolContactGet]; ok {
			if _, err := client.GetContact(ctx, contacts1[0]); err != nil {
				return res1, fmt.Errorf("contact.get(%s) failed: %w", contacts1[0], err)
			}
		}
	}
	if len(groups1) > 0 {
		if _, ok := declared[channelclient.ToolGroupGet]; ok {
			if _, err := client.GetGroup(ctx, groups1[0]); err != nil {
				return res1, fmt.Errorf("group.get(%s) failed: %w", groups1[0], err)
			}
		}
	}
	return res1, nil
}

func verifySyncDeltaObservation(ctx context.Context, obs *syncDeltaObserver) (string, string) {
	if obs == nil {
		return "uncovered", "direct URL endpoint does not route Channel-initiated sync.delta events through this harness"
	}
	total, conflictSent, accepted, sawConfirm, invalid := obs.waitObserved(ctx, 1500*time.Millisecond)
	if total == 0 {
		return "uncovered", "target emitted no sync.delta events during observation window"
	}
	if invalid > 0 {
		return "fail", fmt.Sprintf("target emitted %d invalid sync.delta event(s)", invalid)
	}
	if !conflictSent || !accepted {
		return "fail", fmt.Sprintf("target did not recover from sync.delta conflict notification (events=%d, confirmed=%v, accepted=%v)", total, sawConfirm, accepted)
	}
	return "pass", fmt.Sprintf("observed %d sync.delta event(s): conflict handled (fullSyncRequired=%v) and accepted", total, sawConfirm)
}

func openCheckHarness(ctx context.Context, transport string, opts channelCheckOptions, args []string) (*checkHarness, error) {
	isURL := len(args) == 1 && (strings.HasPrefix(args[0], "ws://") || strings.HasPrefix(args[0], "wss://") || strings.HasPrefix(args[0], "http://") || strings.HasPrefix(args[0], "https://"))
	headers := make(http.Header)
	if opts.APIKey != "" {
		headers.Set("Authorization", "Bearer "+opts.APIKey)
	}
	if opts.ChannelID != "" {
		headers.Set("X-Channel-ID", opts.ChannelID)
	}
	if opts.Finger != "" {
		headers.Set("X-Finger", opts.Finger)
	}
	switch transport {
	case "stdio":
		return openStdioHarness(ctx, args)
	case "ws":
		if isURL {
			stream, err := channelrpc.DialWebSocket(ctx, args[0], headers)
			if err != nil {
				return nil, err
			}
			peer := channelrpc.NewPeer(stream, channelrpc.PeerOptions{})
			return &checkHarness{
				client:    channelclient.NewRPC(peer, 10*time.Second, channelclient.RPCOptions{}),
				peer:      peer,
				transport: "ws",
				cleanup:   func() { _ = peer.Close() },
			}, nil
		}
		return openReverseWSHarness(ctx, args)
	case "yamux":
		if isURL {
			sess, err := tunnel.DialReverseClient(ctx, args[0], headers)
			if err != nil {
				return nil, err
			}
			return &checkHarness{
				client:    channelclient.New(sess.Transport(), 10*time.Second),
				transport: "yamux",
				cleanup:   func() { _ = sess.Close() },
			}, nil
		}
		return openReverseYamuxHarness(ctx, args)
	default:
		return nil, errors.ErrInvalidArgument.New("Unsupported transport.")
	}
}

type checkMultiCloser struct{ closers []io.Closer }

func (c checkMultiCloser) Close() error {
	for _, cl := range c.closers {
		if cl != nil {
			_ = cl.Close()
		}
	}
	return nil
}

func openStdioHarness(ctx context.Context, args []string) (*checkHarness, error) {
	cmd := exec.Command(args[0], args[1:]...)
	stdinPipe, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdinPipe.Close()
		return nil, err
	}
	var stderrBuf bytes.Buffer
	cmd.Stderr = &stderrBuf
	cmd.Env = append(os.Environ(), "MORNING_CHANNEL_SUPERVISED=1", "MORNING_CHANNEL_TRANSPORT=stdio")
	if err := cmd.Start(); err != nil {
		_ = stdinPipe.Close()
		_ = stdoutPipe.Close()
		return nil, err
	}
	exited := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(exited)
	}()
	obs := newSyncDeltaObserver()
	stream := channelrpc.NewStdioStream(stdoutPipe, stdinPipe, checkMultiCloser{[]io.Closer{stdinPipe, stdoutPipe}})
	peer := channelrpc.NewPeer(stream, channelrpc.PeerOptions{
		Handler: func(_ context.Context, method string, params jsontext.Value) (any, error) {
			switch method {
			case channelrpc.MethodPing, channelrpc.MethodTasksReplace, channelrpc.MethodToolsChanged, channelrpc.MethodResourcesListChanged:
				return map[string]any{}, nil
			case channelrpc.MethodEventsReport:
				res, err := obs.handleEvents(params)
				if err != nil {
					return nil, &channelrpc.RPCError{Code: http.StatusBadRequest, Message: err.Error()}
				}
				return res, nil
			default:
				return nil, &channelrpc.RPCError{Code: channelrpc.CodeMethodNotFound, Message: "Method not found."}
			}
		},
	})
	var once sync.Once
	cleanup := func() {
		once.Do(func() {
			_ = peer.Close()
			select {
			case <-exited:
			case <-time.After(2 * time.Second):
				_ = cmd.Process.Kill()
				<-exited
			}
		})
	}
	return &checkHarness{
		client:    channelclient.NewRPC(peer, 10*time.Second, channelclient.RPCOptions{DisableChunkedFileRead: true}),
		peer:      peer,
		transport: "stdio",
		deltas:    obs,
		cleanup:   cleanup,
	}, nil
}

func openReverseWSHarness(ctx context.Context, args []string) (*checkHarness, error) {
	obs := newSyncDeltaObserver()
	peerCh := make(chan *channelrpc.Peer, 1)
	channelID := string(base.NewChannelID())
	mux := http.NewServeMux()
	mux.HandleFunc("/api/channel", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":"ok","data":{"channelID":"` + channelID + `","heartbeatIntervalSeconds":30,"heartbeatTimeoutSeconds":90}}`))
	})
	mux.HandleFunc("/api/channel/heartbeat", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":"ok"}`))
	})
	mux.HandleFunc("/api/channel/events", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		res, err := obs.handleEvents(body)
		w.Header().Set("Content-Type", "application/json")
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"code":"common.bad_request","message":"invalid events"}`))
			return
		}
		encoded, _ := json.Marshal(map[string]any{"code": "ok", "data": res})
		_, _ = w.Write(encoded)
	})
	mux.HandleFunc("/api/channel/tasks", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":"ok"}`))
	})
	mux.HandleFunc("/api/channel/tunnel", func(w http.ResponseWriter, r *http.Request) {
		stream, err := channelrpc.AcceptWebSocket(w, r)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		peer := channelrpc.NewPeer(stream, channelrpc.PeerOptions{})
		select {
		case peerCh <- peer:
		default:
			_ = peer.Close()
		}
		<-peer.Done()
	})
	srv := httptest.NewServer(mux)
	cmd := exec.Command(args[0], args[1:]...)
	cmd.Env = append(os.Environ(), "MORNING_CHANNEL_ADDRESS="+srv.URL, "MORNING_API_KEY=morning-check-key", "MORNING_CHANNEL_SUPERVISED=1")
	if err := cmd.Start(); err != nil {
		srv.Close()
		return nil, err
	}
	exited := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(exited)
	}()
	select {
	case peer := <-peerCh:
		var once sync.Once
		return &checkHarness{
			client:    channelclient.NewRPC(peer, 10*time.Second, channelclient.RPCOptions{}),
			peer:      peer,
			transport: "ws",
			deltas:    obs,
			cleanup: func() {
				once.Do(func() {
					_ = peer.Close()
					srv.Close()
					select {
					case <-exited:
					case <-time.After(2 * time.Second):
						_ = cmd.Process.Kill()
						<-exited
					}
				})
			},
		}, nil
	case <-exited:
		srv.Close()
		return nil, errors.ErrUpstream.New("Channel process exited before opening morning.jsonrpc.v1 tunnel.")
	case <-ctx.Done():
		_ = cmd.Process.Kill()
		<-exited
		srv.Close()
		return nil, ctx.Err()
	}
}

func openReverseYamuxHarness(ctx context.Context, args []string) (*checkHarness, error) {
	obs := newSyncDeltaObserver()
	sessCh := make(chan *tunnel.Session, 1)
	channelID := string(base.NewChannelID())
	mux := http.NewServeMux()
	mux.HandleFunc("/api/channel", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":"ok","data":{"channelID":"` + channelID + `","heartbeatIntervalSeconds":30,"heartbeatTimeoutSeconds":90}}`))
	})
	mux.HandleFunc("/api/channel/heartbeat", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":"ok"}`))
	})
	mux.HandleFunc("/api/channel/events", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		res, err := obs.handleEvents(body)
		w.Header().Set("Content-Type", "application/json")
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"code":"common.bad_request","message":"invalid events"}`))
			return
		}
		encoded, _ := json.Marshal(map[string]any{"code": "ok", "data": res})
		_, _ = w.Write(encoded)
	})
	mux.HandleFunc("/api/channel/tasks", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":"ok"}`))
	})
	mux.HandleFunc("/api/channel/tunnel", func(w http.ResponseWriter, r *http.Request) {
		sess, err := tunnel.Upgrade(w, r)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		reverseServer := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
		go func() {
			_ = sess.Serve(reverseServer)
		}()
		select {
		case sessCh <- sess:
		default:
			_ = sess.Close()
		}
		<-sess.Done()
		_ = reverseServer.Close()
	})
	srv := httptest.NewServer(mux)
	cmd := exec.Command(args[0], args[1:]...)
	cmd.Env = append(os.Environ(), "MORNING_CHANNEL_ADDRESS="+srv.URL, "MORNING_API_KEY=morning-check-key", "MORNING_CHANNEL_SUPERVISED=1")
	if err := cmd.Start(); err != nil {
		srv.Close()
		return nil, err
	}
	exited := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(exited)
	}()
	select {
	case sess := <-sessCh:
		var once sync.Once
		return &checkHarness{
			client:    channelclient.New(sess.Transport(), 10*time.Second),
			transport: "yamux",
			deltas:    obs,
			cleanup: func() {
				once.Do(func() {
					_ = sess.Close()
					srv.Close()
					select {
					case <-exited:
					case <-time.After(2 * time.Second):
						_ = cmd.Process.Kill()
						<-exited
					}
				})
			},
		}, nil
	case <-exited:
		srv.Close()
		return nil, errors.ErrUpstream.New("Channel process exited before opening yamux tunnel.")
	case <-ctx.Done():
		_ = cmd.Process.Kill()
		<-exited
		srv.Close()
		return nil, ctx.Err()
	}
}
