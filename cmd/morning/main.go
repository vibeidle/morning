// Package main provides the morning CLI and HTTP service entry point.
package main

import (
	"cmp"
	"context"
	stderrors "errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/gin-gonic/gin"
	"github.com/spf13/cobra"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/desktop"
	"github.com/vibeidle/morning/internal/morning"
	"github.com/vibeidle/morning/internal/morning/conf"
	"github.com/vibeidle/morning/internal/morningcli/cli"
	collectorconfig "github.com/vibeidle/morning/internal/morningcli/config"
	"github.com/vibeidle/morning/internal/morningcli/daemon"
	"github.com/vibeidle/morning/internal/morningcli/platform"
	"github.com/vibeidle/morning/internal/morningcli/route"
	"github.com/vibeidle/morning/internal/update"
	"github.com/vibeidle/morning/pkg/confm"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/version"
)

func main() {
	attachWindowsConsole(os.Args[1:])
	os.Exit(mainExit())
}

// mainExit owns process-wide Gin and Cobra configuration so service constructors can be embedded safely.
func mainExit() int {
	configureProcess()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer setConsoleInterruptCancel(cancel)()
	return execute(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr)
}

func configureProcess() {
	gin.SetMode(gin.ReleaseMode)
	cobra.MousetrapHelpText = ""
}

// execute routes resource paths and their help topics through the collector parser.
func execute(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) >= 2 && args[0] == "help" {
		if args[1] == "channel" && len(args) >= 3 && (args[2] == "create" || args[2] == "check") {
			args = append([]string{"channel", args[2], "--help"}, args[3:]...)
		} else {
			switch args[1] {
			case "session", "channel", "agent-session":
				args = append([]string{args[1], "--help"}, args[2:]...)
			}
		}
	}
	started := false
	root := newRootCommand(stdout, &started, args)
	root.SetArgs(args)
	root.SetIn(stdin)
	root.SetErr(stderr)
	if command, err := root.ExecuteContextC(ctx); err != nil {
		if code, ok := stderrors.AsType[cliExit](err); ok {
			return int(code)
		}
		if failed, ok := stderrors.AsType[cliFailure](err); ok {
			if !failed.jsonWritten && command != nil && (command.Flags().Lookup("json") != nil || command.InheritedFlags().Lookup("json") != nil) {
				if machine, _ := command.Flags().GetBool("json"); machine {
					writePluginJSONError(stdout, failed.err, failed.code)
				}
			}
			fmt.Fprintln(stderr, errors.Describe(failed.err).Text())
			return failed.code
		}
		if errors.Is(err, daemon.ErrNotRunning) {
			err = errors.ErrUnavailable.New("morning is not running; run morning server start")
		}

		code := 1
		if !started {
			code, err = 2, usageError()
		} else if isApprovalRequiredError(err) {
			code = 3
		} else if isPluginInvalidError(err) {
			code = 2
		}
		if command != nil && (command.Flags().Lookup("json") != nil || command.InheritedFlags().Lookup("json") != nil) {
			machine, _ := command.Flags().GetBool("json")
			if !started {
				machine = route.JSONRequested(args)
			}
			if machine {
				cli.WriteFailure(stdout, err)
			}
		}
		fmt.Fprintln(stderr, errors.Describe(err).Text())
		return code
	}
	return 0
}

const (
	pluginApprovalRequiredCode = "plugin.approval_required"
	pluginInvalidCode          = "plugin_invalid"
)

func isApprovalRequiredError(err error) bool {
	if err == nil {
		return false
	}
	code := errors.Describe(err).Code
	if code == pluginApprovalRequiredCode || code == "approval_required" {
		return true
	}
	pCode := platform.CodeOf(err)
	return pCode == pluginApprovalRequiredCode || pCode == "approval_required"
}

func isPluginInvalidError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Describe(err).Code == pluginInvalidCode {
		return true
	}
	return platform.CodeOf(err) == pluginInvalidCode
}

func newRootCommand(out io.Writer, started *bool, rawArgs []string) *cobra.Command {
	var envFile string
	serve := func(cmd *cobra.Command, _ []string) error {
		*started = true
		if cmd.Name() == "__service" {
			if exe, exeErr := os.Executable(); exeErr == nil {
				_ = update.EnsureCompanion(exe)
			}
		}
		var opts []confm.Option
		if cmd.Flags().Changed("env-file") {
			opts = append(opts, confm.WithEnvFiles(envFile))
		}
		cfg, err := confm.Load[conf.Config](opts...)
		if err != nil {
			return err
		}
		var app *morning.Service
		run := func(ctx context.Context, ready func()) error {
			return morning.RunReady(ctx, *cfg, func(service *morning.Service) { app = service; ready() })
		}
		err = daemon.RunService(cmd.Context(), cfg.Home, run, func(ctx context.Context) (string, error) { return app.BrowserAddress(ctx) })
		if err != nil && cmd.Name() == "__service" {
			daemon.LogStartupFailure(cfg.Home, err)
		}
		return err
	}
	root := &cobra.Command{
		Use: "morning", Short: "Manage sessions across Channels",
		Long: "morning manages sessions from many kinds of Channels and lets clients query and act on them through tools and pipelines. Without a command, open the desktop app.\nConfiguration: MORNING_HOME/.env (default ~/.morning/.env), then process environment.",
		Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
			*started = true
			if handled, err := update.Settle(cmd.Context(), rawArgs); err != nil {
				reportStartupFatalDialog(cmd.OutOrStdout(), cmd.ErrOrStderr(), rawArgs, err)
				return err
			} else if handled {
				return nil
			}
			if exe, exeErr := os.Executable(); exeErr == nil {
				_ = update.EnsureCompanion(exe)
			}
			var opts []confm.Option
			if cmd.Flags().Changed("env-file") {
				opts = append(opts, confm.WithEnvFiles(envFile))
			}
			cfg, err := confm.Load[conf.Config](opts...)
			if err != nil {
				reportStartupFatalDialog(cmd.OutOrStdout(), cmd.ErrOrStderr(), rawArgs, err)
				return err
			}
			err = desktop.Run(cmd.Context(), cfg.Home, func(ctx context.Context, ready func()) error {
				var app *morning.Service
				return daemon.RunService(ctx, cfg.Home, func(ctx context.Context, serviceReady func()) error {
					return morning.RunDesktop(ctx, *cfg, func(service *morning.Service) {
						app = service
						serviceReady()
						ready()
					})
				}, func(ctx context.Context) (string, error) { return app.BrowserAddress(ctx) })
			})
			if err != nil {
				reportStartupFatalDialog(cmd.OutOrStdout(), cmd.ErrOrStderr(), rawArgs, err)
			}
			return err
		}, SilenceUsage: true, SilenceErrors: true,
		Version:           version.Current(),
		CompletionOptions: cobra.CompletionOptions{DisableDefaultCmd: true},
	}
	root.SetOut(out)
	root.SetErr(io.Discard)
	root.SetFlagErrorFunc(func(*cobra.Command, error) error { return usageError() })
	root.PersistentFlags().StringVar(&envFile, "env-file", "", "read an explicit .env file (must exist)")
	root.AddCommand(&cobra.Command{Use: "__service", Hidden: true, Args: cobra.NoArgs, RunE: serve})
	server := &cobra.Command{Use: "server", Short: "Run the HTTP service in the foreground or manage its background process", Args: cobra.NoArgs, RunE: serve}
	root.AddCommand(server)
	var machine bool
	start := &cobra.Command{Use: "start", Short: "Start morning in the background", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		*started = true
		var opts []confm.Option
		childArgs := []string{"__service"}
		if cmd.Flags().Changed("env-file") {
			absolute, err := filepath.Abs(envFile)
			if err != nil {
				return err
			}
			opts = append(opts, confm.WithEnvFiles(absolute))
			childArgs = append(childArgs, "--env-file", absolute)
		}
		cfg, err := confm.Load[conf.Config](opts...)
		if err != nil {
			return err
		}
		home, err := collectorconfig.ResolveRoot()
		if err != nil {
			return err
		}
		status, _, err := daemon.StartProcess(cmd.Context(), home, cfg.Home, daemon.ServiceStartReadyTimeout, childArgs...)
		if err != nil {
			return err
		}
		return cli.RenderStatus(cmd.OutOrStdout(), status, machine)
	}}
	start.Flags().BoolVar(&machine, "json", false, "return the complete JSON envelope")
	server.AddCommand(start)
	status := &cobra.Command{Use: "status", Short: "Inspect the morning service", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		*started = true
		home, err := collectorconfig.ResolveRoot()
		if err != nil {
			return err
		}
		result, err := daemon.Status(cmd.Context(), home)
		if err != nil {
			return err
		}
		return cli.RenderStatus(cmd.OutOrStdout(), result, machine)
	}}
	status.Flags().BoolVar(&machine, "json", false, "return the complete JSON envelope")
	server.AddCommand(status)
	stop := &cobra.Command{Use: "stop", Short: "Stop the morning service", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		*started = true
		home, err := collectorconfig.ResolveRoot()
		if err != nil {
			return err
		}
		stopped, err := daemon.Stop(cmd.Context(), home)
		if err != nil {
			return err
		}
		if machine {
			return cli.WriteContainer(cmd.OutOrStdout(), nil, "")
		}
		message := "morning is not running"
		if stopped {
			message = "morning stopped"
		}
		_, err = fmt.Fprintln(cmd.OutOrStdout(), message)
		return err
	}}
	stop.Flags().BoolVar(&machine, "json", false, "return the complete JSON envelope")
	server.AddCommand(stop)
	connect := func() (*platform.Client, error) {
		*started = true
		home, err := collectorconfig.ResolveRoot()
		if err != nil {
			return nil, err
		}
		return platform.NewLocal(filepath.Join(home, "run", "channel.sock")), nil
	}
	keys := &cobra.Command{Use: "apikey", Short: "Create or rotate API keys through the local administrator socket"}
	var keyRequest platform.CreateAPIKeyRequest
	var keyChannels, keyReadOnlyChannels []string
	createKey := &cobra.Command{Use: "create", Short: "Create an API key; use --admin to recover administrator access", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		client, err := connect()
		if err != nil {
			return err
		}
		defer client.Close()
		request := keyRequest
		for _, selection := range []struct {
			refs     []string
			readOnly bool
		}{{keyChannels, false}, {keyReadOnlyChannels, true}} {
			for _, ref := range selection.refs {
				id, err := client.ResolveChannel(cmd.Context(), ref)
				if err != nil {
					return err
				}
				request.ChannelPermissions = append(request.ChannelPermissions, base.ChannelPermission{ChannelID: id, ReadOnly: selection.readOnly})
			}
		}
		key, err := client.CreateAPIKey(cmd.Context(), request)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(cmd.OutOrStdout(), "%s\n%s\n", key.ID, key.Key)
		return err
	}}
	createKey.Flags().StringVar(&keyRequest.Name, "name", "", "Credential name")
	createKey.Flags().BoolVar(&keyRequest.Admin, "admin", false, "Grant all administrator and Channel permissions")
	createKey.Flags().StringArrayVar(&keyChannels, "channel", nil, "Grant read-write access to a Channel reference (repeatable)")
	createKey.Flags().StringArrayVar(&keyReadOnlyChannels, "read-only-channel", nil, "Grant read-only access to a Channel reference (repeatable)")
	createKey.Flags().BoolVar(&keyRequest.AllChannels, "all-channels", false, "Grant access to all current and future Channels")
	createKey.Flags().BoolVar(&keyRequest.AllChannelsReadOnly, "all-channels-read-only", false, "Limit --all-channels to read-only tools")
	createKey.Flags().BoolVar(&keyRequest.ChannelAccess, "channel-access", false, "Permit Channel registration over HTTP")
	createKey.Flags().BoolVar(&keyRequest.MorningAccess, "morning-access", false, "Permit sharing Channels into this instance over a link")
	createKey.Flags().BoolVar(&keyRequest.WorkspaceRead, "workspace-read", false, "Grant read-only access to the shared instance Library")
	keys.AddCommand(createKey, &cobra.Command{Use: "rotate <key-id>", Short: "Rotate an API key and invalidate its old value and sessions", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		client, err := connect()
		if err != nil {
			return err
		}
		defer client.Close()
		key, err := client.RotateAPIKey(cmd.Context(), args[0])
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(cmd.OutOrStdout(), key.Key)
		return err
	}})
	root.AddCommand(keys, remoteCommand(connect))
	for _, cmd := range toolCommands(connect) {
		if cmd.Name() == "plugin" {
			cmd.PersistentPreRun = func(*cobra.Command, []string) { *started = true }
		}
		root.AddCommand(cmd)
	}

	for _, command := range []struct{ name, description string }{
		{"agent-session", "Enable or disable the local Agent session Channel; start, stop or inspect a standalone collector"},
		{"session", "Query local Agent sessions, messages and submessages"},
		{"channel", "Browse, scaffold, or check conformance of Channels"},
	} {
		root.AddCommand(&cobra.Command{Use: command.name, Short: command.description, DisableFlagParsing: true, RunE: func(cmd *cobra.Command, args []string) error {
			if cmd.Flags().Changed("env-file") {
				return usageError()
			}
			if cmd.Name() == "channel" && len(args) > 0 && (args[0] == "create" || args[0] == "check") {
				return runChannelDX(cmd, args, started)
			}
			*started = true
			if cmd.Name() != "agent-session" {
				args = append([]string{cmd.Name()}, args...)
			}
			if code := cli.Execute(cmd.Context(), args, cmd.OutOrStdout(), cmd.ErrOrStderr()); code != 0 {
				return cliExit(code)
			}
			return nil
		}})
	}
	var all bool
	versionCmd := &cobra.Command{Use: "version", Short: "Show version and build information", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			*started = true
			_, err := io.WriteString(cmd.OutOrStdout(), "morning "+version.GetMore(all))
			return err
		},
	}
	versionCmd.Flags().BoolVar(&all, "all", false, "include module build information")
	root.AddCommand(versionCmd, updateCommand(started), installCommand(started), uninstallCommand(started), mcpCommand(connect, started))
	return root
}

func usageError() error {
	return errors.ErrInvalidArgument.New("Invalid command or arguments. Run morning help for usage.")
}

type cliExit int

func (code cliExit) Error() string { return "CLI command failed" }

type cliFailure struct {
	err         error
	code        int
	jsonWritten bool
}

func (f cliFailure) Error() string { return f.err.Error() }
func (f cliFailure) Unwrap() error { return f.err }

func shouldShowStartupFatalDialog(hasConsole bool, stdoutFileType, stderrFileType uint32) bool {
	return !hasConsole && stdoutFileType == 0 && stderrFileType == 0
}

func startupFatalMessage(err error) string {
	description := errors.Describe(err)
	if description == nil {
		return ""
	}
	if len(description.Violations) > 0 || description.Hint != "" {
		return description.Text()
	}
	return cmp.Or(description.Detail, description.Message)
}

func shouldReportStartupFatalDialog(rawArgs []string, err error) bool {
	return len(rawArgs) == 0 && err != nil && !desktop.ErrorDisplayed(err) && !stderrors.Is(err, context.Canceled)
}

func reportStartupFatalDialog(stdout, stderr io.Writer, rawArgs []string, err error) {
	if !shouldReportStartupFatalDialog(rawArgs, err) {
		return
	}
	if message := startupFatalMessage(err); message != "" {
		showStartupFatalDialog(stdout, stderr, "morning", message)
	}
}
