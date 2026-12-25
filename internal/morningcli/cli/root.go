// Package cli assembles morning argument parsing, daemon calls, and output.
// Usage errors and unimplemented actions are detected before connecting to the daemon; diagnostics go to stderr and results to stdout.
package cli

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morningcli/config"
	"github.com/vibeidle/morning/internal/morningcli/daemon"
	"github.com/vibeidle/morning/internal/morningcli/ipc"
	"github.com/vibeidle/morning/internal/morningcli/platform"
	"github.com/vibeidle/morning/internal/morningcli/route"
	"github.com/vibeidle/morning/pkg/channel"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/version"
)

const helpText = `Local Agent session service and morning Channel browser.

Syntax:
  morning agent-session enable <claude|codex|pi|agy> | --all
  morning agent-session disable <claude|codex|pi|agy> | --all
  morning agent-session [status] [--agent <claude|codex|pi|agy>]
  morning agent-session start --agent <claude|codex|pi|agy> [--foreground]
  morning agent-session stop --agent <claude|codex|pi|agy>
  morning session [--agent <claude|codex|pi|agy>] [--filter JSON]
  morning session [--agent <claude|codex|pi|agy>] <sid>
  morning session [--agent <claude|codex|pi|agy>] <sid> message [--subsession ID --sender ID --start T --end T --type TYPE --keyword TEXT]
  morning session [--agent <claude|codex|pi|agy>] <sid> message <mid>
  morning session [--agent <claude|codex|pi|agy>] <sid> message <mid> submessage
  morning session [--agent <claude|codex|pi|agy>] <sid> subsession <subID>
  morning channel
  morning channel <ref>
  morning channel <ref> session [--filter JSON]
  morning channel <ref> session <sid>
  morning channel <ref> session <sid> message [--subsession ID --sender ID --start T --end T --type TYPE --keyword TEXT]
  morning channel <ref> session <sid> message <mid>
  morning channel <ref> session <sid> message <mid> submessage
  morning channel <ref> session <sid> subsession <subID>
  morning channel <ref> contact [<id>]
  morning channel <ref> group [<gid> [member]]
  morning channel <ref> tool [<name>]

A trailing noun lists a resource and a trailing ID reads one record. -- stops
flag parsing: later tokens are path arguments and create, send and cancel are
not treated as actions. --after and --before are mutually exclusive. Session,
message and submessage lists default to 20 items, directory lists to 100; the
maximum is 500.

Channel browsing uses the local morning socket without credentials when available.
Remote browsing calls the configured morning /api/v1 with MORNING_AGENT_SESSION_API_KEY;
the daemon keeps it in memory and never writes it to disk.
status.platform reports absent, verified, invalid or unknown.

Configuration is read once by the daemon at start from MORNING_HOME/.env
and the process environment, which wins; credentials are never
hot-reloaded. For a standalone collector, run stop and start again to change
them. Enabling authorizes the local morning to read that Agent's history. Starting
a standalone collector authorizes the configured morning instance to read all
history under that agent's directory; tool arguments and outputs may contain secrets.

Exit codes: 0 success, 2 usage, 1 execution or unavailable.`

// Execute runs the CLI once and returns the process exit code; each failure is written to stderr only once.
func Execute(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) > 0 && args[0] == daemon.InternalCommand {
		if err := runInternal(ctx, args[1:]); err != nil {
			fmt.Fprintln(stderr, describeText(err))
			return 1
		}
		return 0
	}
	code, err := run(ctx, args, stdout, stderr)
	if err != nil {
		fmt.Fprintln(stderr, describeText(err))
		if code == 0 {
			return 1
		}
	}
	return code
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) (int, error) {
	root := newRoot(stdout)
	var flags route.Flags
	route.Register(root.Flags(), &flags)
	invocation, err := route.Parse(root.Flags(), &flags, args)
	if err != nil {
		if invocation.JSON {
			WriteFailure(stdout, err)
		}
		return 2, err
	}
	switch invocation.Kind {
	case route.KindHelp:
		if invocation.Help != nil {
			return 0, writePathHelp(stdout, *invocation.Help)
		}
		return 0, root.Help()
	case route.KindVersion:
		_, err := fmt.Fprintf(stdout, "morning %s\n", version.Current())
		return 0, err
	case route.KindEnable, route.KindDisable:
		return runEnable(ctx, stdout, invocation)
	case route.KindStatus:
		return runStatus(ctx, stdout, invocation)
	case route.KindStart:
		return runStart(ctx, stdout, stderr, invocation)
	case route.KindStop:
		return runStop(ctx, stdout, invocation)
	case route.KindRoute:
		return runRoute(ctx, stdout, invocation)
	default:
		return 2, route.ErrUsage.New("Unsupported command")
	}
}

// newRoot holds only flags and help; route parses the path syntax.
func newRoot(stdout io.Writer) *cobra.Command {
	root := &cobra.Command{
		Use:                "morning agent-session [enable|disable|status|start|stop]",
		Short:              "Local Agent session service and morning Channel browser",
		Long:               helpText,
		DisableFlagParsing: true,
		SilenceErrors:      true,
		SilenceUsage:       true,
		CompletionOptions:  cobra.CompletionOptions{DisableDefaultCmd: true},

		RunE: func(*cobra.Command, []string) error { return nil },
	}
	root.SetOut(stdout)
	root.SetErr(io.Discard)
	return root
}

func runStatus(ctx context.Context, stdout io.Writer, invocation route.Invocation) (int, error) {
	if invocation.Agent != "" {
		home, err := config.ResolveAgentHome(invocation.Agent)
		if err != nil {
			if invocation.JSON {
				WriteFailure(stdout, err)
			}
			return 1, err
		}
		status, err := daemon.Status(ctx, home)
		if err != nil {
			if invocation.JSON {
				WriteFailure(stdout, err)
			}
			return 1, err
		}
		return 0, RenderStatus(stdout, status, invocation.JSON)
	}
	client, err := localChannelClient()
	if err != nil {
		if invocation.JSON {
			WriteFailure(stdout, err)
		}
		return 1, err
	}
	defer client.Close()
	agents, err := client.LocalAgents(ctx)
	if err != nil {
		if invocation.JSON {
			WriteFailure(stdout, err)
		}
		return 1, err
	}
	return 0, RenderLocalAgents(stdout, agents, invocation.JSON)
}

func runStart(ctx context.Context, stdout, stderr io.Writer, invocation route.Invocation) (code int, failure error) {
	defer func() {
		if failure != nil && os.Getenv("MORNING_CHANNEL_SUPERVISED") == "1" {
			_ = channel.WriteExitError(stderr, failure)
		}
	}()

	cfg, err := config.Load(invocation.Agent)
	if err != nil {
		if invocation.JSON {
			WriteFailure(stdout, err)
		}
		return 1, err
	}
	if invocation.Foreground {
		if _, err := daemon.Status(ctx, cfg.Home); err == nil {
			if invocation.JSON {
				WriteFailure(stdout, daemon.ErrAlreadyRunning)
			}
			return 1, daemon.ErrAlreadyRunning
		} else if !errors.Is(err, daemon.ErrNotRunning) {
			if invocation.JSON {
				WriteFailure(stdout, err)
			}
			return 1, err
		}
		notice := trustNotice(cfg.Server)
		if os.Getenv("MORNING_CHANNEL_SUPERVISED") == "1" {
			notice = fmt.Sprintf("morning enabled local %s history collection in this supervised child.", cfg.Agent)
		}
		if _, err := fmt.Fprintln(stderr, notice); err != nil {
			return 1, err
		}
		if err := daemon.Run(ctx, *cfg); err != nil {
			if invocation.JSON {
				WriteFailure(stdout, err)
			}
			return 1, err
		}
		return 0, nil
	}
	status, started, err := daemon.Start(ctx, *cfg)
	if err != nil {
		if invocation.JSON {
			WriteFailure(stdout, err)
		}
		return 1, err
	}
	message := ""
	if started {
		message = trustNotice(cfg.Server)
	}
	if invocation.JSON {
		return 0, WriteContainer(stdout, status, message)
	}
	if started {
		if _, err := fmt.Fprintln(stdout, message); err != nil {
			return 0, err
		}
		_, err := fmt.Fprintf(stdout, "morning %s daemon started (pid %d)\n", cfg.Agent, status.Daemon.PID)
		return 0, err
	}
	_, err = fmt.Fprintf(stdout, "morning %s daemon is already running (pid %d)\n", cfg.Agent, status.Daemon.PID)
	return 0, err
}

func runStop(ctx context.Context, stdout io.Writer, invocation route.Invocation) (int, error) {
	home, err := config.ResolveAgentHome(invocation.Agent)
	if err != nil {
		if invocation.JSON {
			WriteFailure(stdout, err)
		}
		return 1, err
	}
	stopped, err := daemon.Stop(ctx, home)
	if err != nil {
		if invocation.JSON {
			WriteFailure(stdout, err)
		}
		return 1, err
	}
	if invocation.JSON {
		return 0, WriteContainer(stdout, nil, "")
	}
	if stopped {
		_, err = fmt.Fprintln(stdout, "morning daemon stopped")
	} else {
		_, err = fmt.Fprintln(stdout, "morning daemon is not running")
	}
	return 0, err
}

// runRoute rejects unsupported writes before opening IPC. JSON output preserves a daemon error envelope;
// only human-readable diagnostics translate not-found and unimplemented responses into path-specific errors.
func runRoute(ctx context.Context, stdout io.Writer, invocation route.Invocation) (int, error) {
	if invocation.Route.Action != "" {
		if invocation.JSON {
			WriteFailure(stdout, ErrUnimplementedAction)
		}
		return 2, ErrUnimplementedAction
	}
	var envelope *ipc.Envelope
	var err error
	if invocation.Route.Scope == route.ScopeChannel {
		root, rootErr := config.ResolveRootReadOnly()
		if rootErr != nil {
			if invocation.JSON {
				WriteFailure(stdout, rootErr)
			}
			return 1, rootErr
		}
		if _, socketErr := os.Stat(filepath.Join(root, "run", "channel.sock")); socketErr == nil {
			envelope, err = daemon.LocalRoute(ctx, root, route.Request{Route: invocation.Route, Query: invocation.Query})
		} else {
			home, homeErr := resolveLocalAgentHome(ctx, invocation.Agent)
			if homeErr != nil {
				if invocation.JSON {
					WriteFailure(stdout, homeErr)
				}
				return 1, homeErr
			}
			envelope, err = daemon.Route(ctx, home, route.Request{Route: invocation.Route, Query: invocation.Query})
		}
	} else {
		home, homeErr := resolveLocalAgentHome(ctx, invocation.Agent)
		if homeErr != nil {
			if invocation.JSON {
				WriteFailure(stdout, homeErr)
			}
			return 1, homeErr
		}
		envelope, err = daemon.Route(ctx, home, route.Request{Route: invocation.Route, Query: invocation.Query})
	}
	if err != nil {
		if invocation.JSON {
			if envelope != nil {
				_ = writeEnvelope(stdout, *envelope)
			} else {
				WriteFailure(stdout, err)
			}
			return 1, err
		}
		return 1, routeFailure(invocation, envelope, err)
	}
	if invocation.JSON {
		return 0, writeEnvelope(stdout, *envelope)
	}
	return 0, renderRoute(stdout, invocation, *envelope)
}

func resolveLocalAgentHome(ctx context.Context, agent string) (string, error) {
	if agent != "" {
		return config.ResolveAgentHome(agent)
	}
	var running []string
	var runningNames []string
	for _, spec := range base.LocalAgentSpecs() {
		home, err := config.ResolveAgentHome(spec.Agent)
		if err != nil {
			return "", err
		}
		if err := daemon.ValidateSocketPath(home); err != nil {
			return "", err
		}
		if _, err := os.Lstat(daemon.SocketPath(home)); err != nil {
			continue
		}
		if _, err := daemon.Status(ctx, home); err == nil {
			running = append(running, home)
			runningNames = append(runningNames, spec.Agent)
		}
	}
	if len(running) == 1 {
		return running[0], nil
	}
	if len(running) > 1 {
		return "", errors.ErrInvalidArgument.Newf("Multiple local agent collectors are running (%s); specify --agent.", strings.Join(runningNames, ", "))
	}
	return "", daemon.ErrNotRunning
}

func localChannelClient() (*platform.Client, error) {
	root, err := config.ResolveRootReadOnly()
	if err != nil {
		return nil, err
	}
	if err := daemon.ValidateSocketPath(root); err != nil {
		return nil, err
	}
	socket := filepath.Join(root, "run", "channel.sock")
	if _, err := os.Lstat(socket); err != nil {
		return nil, daemon.ErrNotRunning
	}
	return platform.NewLocal(socket), nil
}

func trustNotice(server string) string {
	return fmt.Sprintf("Starting authorizes %s to read all history under the agent directory; tool arguments and outputs may contain secrets.", server)
}

// runInternal is the hidden entry point for background re-exec; the child process reloads configuration from the same HOME.
// Configuration failures go to the daemon's JSON log if HOME can be resolved, otherwise only to stderr.
func runInternal(ctx context.Context, args []string) error {
	if len(args) != 2 || args[0] != "--agent" {
		return route.ErrUsage.New("The internal daemon entry requires --agent <claude|codex|pi|agy>")
	}
	agent := args[1]
	cfg, err := config.Load(agent)
	if err != nil {
		if home, homeErr := config.ResolveAgentHome(agent); homeErr == nil {
			daemon.LogStartupFailure(home, err)
		}
		return err
	}
	if err := daemon.Run(ctx, *cfg); err != nil {
		daemon.LogStartupFailure(cfg.Home, err)
		return err
	}
	return nil
}

func runEnable(ctx context.Context, stdout io.Writer, invocation route.Invocation) (int, error) {
	client, err := localChannelClient()
	if err != nil {
		if invocation.JSON {
			WriteFailure(stdout, err)
		}
		return 1, err
	}
	defer client.Close()
	enabled := invocation.Kind == route.KindEnable
	var targets []string
	if invocation.All {
		for _, spec := range base.LocalAgentSpecs() {
			targets = append(targets, spec.Agent)
		}
	} else {
		targets = []string{invocation.Agent}
	}
	results := make([]platform.LocalAgent, 0, len(targets))
	for _, agent := range targets {
		item, err := client.SetLocalAgentEnabled(ctx, agent, enabled)
		if err != nil {
			if invocation.JSON {
				WriteFailure(stdout, err)
			}
			return 1, err
		}
		results = append(results, item)
	}
	if invocation.JSON {
		if invocation.All {
			return 0, WriteContainer(stdout, map[string]any{"items": results}, "")
		}
		return 0, WriteContainer(stdout, results[0], "")
	}
	for _, item := range results {
		action := "disabled; index retained"
		if enabled {
			action = "enabled"
		}
		if _, err := fmt.Fprintf(stdout, "%s (%s) %s [process=%s]\n", item.Title, item.Agent, action, item.ProcessState); err != nil {
			return 0, err
		}
	}
	return 0, nil
}
