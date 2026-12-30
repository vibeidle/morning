package main

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/plugin"
	"github.com/vibeidle/morning/internal/morningcli/platform"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/id"
	"github.com/vibeidle/morning/pkg/version"
)

func pluginCommands(connect func() (*platform.Client, error)) *cobra.Command {
	var jsonOutput bool
	root := &cobra.Command{Use: "plugin", Short: "Validate, install and manage trusted method packages"}
	root.PersistentFlags().BoolVar(&jsonOutput, "json", false, "output structured JSON")
	callTool := func(ctx context.Context, tool string, input any) (string, error) {
		raw, err := json.Marshal(input)
		if err != nil {
			return "", err
		}
		client, err := connect()
		if err != nil {
			return "", err
		}
		defer client.Close()
		return client.CallFunction(ctx, tool, raw)
	}
	failPlugin := func(cmd *cobra.Command, err error) error {
		code := pluginExitCode(err)
		if jsonOutput {
			writePluginJSONError(cmd.OutOrStdout(), err, code)
			return cliFailure{code: code, err: err, jsonWritten: true}
		}
		if code != 1 {
			return cliFailure{code: code, err: err}
		}
		return err
	}
	call := func(cmd *cobra.Command, tool string, input any) error {
		output, err := callTool(cmd.Context(), tool, input)
		if err != nil {
			return failPlugin(cmd, err)
		}
		if output != "" {
			if _, writeErr := fmt.Fprintln(cmd.OutOrStdout(), output); writeErr != nil {
				return writeErr
			}
		}
		return nil
	}

	var createTemplate, createDir string
	var createForce bool
	createCmd := &cobra.Command{
		Use:   "create NAME",
		Short: "Scaffold a new morning plugin project offline",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			result, err := createPlugin(pluginCreateOptions{
				Name:     args[0],
				Template: createTemplate,
				Dir:      createDir,
				Force:    createForce,
			})
			if err != nil {
				return err
			}
			encoded, err := json.Marshal(result, jsontext.WithIndent("  "))
			if err != nil {
				return err
			}
			_, err = fmt.Fprintln(cmd.OutOrStdout(), string(encoded))
			return err
		},
	}
	createCmd.Flags().StringVar(&createTemplate, "template", defaultPluginTemplate, "Scaffold template: page, channel-aside, hook, or full")
	createCmd.Flags().StringVar(&createDir, "dir", "", "Target directory (defaults to ./<name>)")
	createCmd.Flags().BoolVar(&createForce, "force", false, "Allow writing into a non-empty directory")
	root.AddCommand(createCmd)

	var typesClient, typesHarness, typesHarnessDTS, typesCheck bool
	var typesJSX string
	typesCmd := &cobra.Command{
		Use:   "types [OUT]",
		Short: "Generate or verify TypeScript declarations, thin bridge client, and standalone dev harness offline",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			mode, err := resolvePluginArtifactMode(typesClient, typesJSX, typesHarness, typesHarnessDTS)
			if err != nil {
				return err
			}
			out := ""
			if len(args) > 0 {
				out = args[0]
			}
			if typesCheck {
				return checkPluginTypesMode(cmd.InOrStdin(), out, mode)
			}
			content := renderGeneratedPluginArtifactMode(mode, version.Current())
			if out == "" || out == "-" {
				_, err := io.WriteString(cmd.OutOrStdout(), content)
				return err
			}
			return writeFileAtomic(out, []byte(content), 0o644)
		},
	}
	typesCmd.Flags().BoolVar(&typesClient, "client", false, "Emit or check the thin typed TypeScript bridge client (morning-client.ts)")
	typesCmd.Flags().StringVar(&typesJSX, "jsx", "", "Emit or check framework JSX IntrinsicElements declarations (supported: react, preact)")
	typesCmd.Flags().BoolVar(&typesHarness, "harness", false, "Emit or check the standalone morning-kit + mock window.morning dev harness (morning-dev-harness.js)")
	typesCmd.Flags().BoolVar(&typesHarnessDTS, "harness-types", false, "Emit or check TypeScript declarations for the standalone dev harness (morning-dev-harness.d.ts)")
	typesCmd.Flags().BoolVar(&typesCheck, "check", false, "Verify that OUT matches the embedded contract")
	root.AddCommand(typesCmd)

	installCmd := &cobra.Command{
		Use:     "install SOURCE|DIR",
		Short:   "Install a plugin from owner/repo[/subdir][#ref], http(s)://, npm:<pkg>, or a local directory",
		Example: "  morning plugin install vibeidle/morning-plugin-telegram\n  morning plugin install ./my-plugin",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if isInvalidNPMScheme(args[0]) {
				return failPlugin(cmd, errors.ErrInvalidArgument.New("Invalid npm source; use npm:<pkg>[@version|@tag] instead of npm://: "+args[0]))
			}
			input := installInput{Op: "install"}
			if isRemotePluginSource(args[0]) {
				input.Source = args[0]
			} else {
				bundle, err := plugin.ReadDirectory(args[0])
				if err != nil {
					return failPlugin(cmd, pluginInvalidError(err.Error()))
				}
				input.Bundle = &bundle
			}
			output, err := callTool(cmd.Context(), "plugin.install", input)
			if err != nil {
				return failPlugin(cmd, classifyPackageValidationError(err))
			}
			if output != "" {
				if _, writeErr := fmt.Fprintln(cmd.OutOrStdout(), output); writeErr != nil {
					return writeErr
				}
			}
			return nil
		},
	}
	root.AddCommand(installCmd)

	var validateOffline bool
	validateCmd := &cobra.Command{
		Use:     "validate SOURCE|DIR",
		Short:   "Validate a plugin from owner/repo[/subdir][#ref], http(s)://, npm:<pkg>, or a local directory",
		Example: "  morning plugin validate vibeidle/morning-plugin-telegram\n  morning plugin validate --offline ./my-plugin",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if isInvalidNPMScheme(args[0]) {
				return failPlugin(cmd, errors.ErrInvalidArgument.New("Invalid npm source; use npm:<pkg>[@version|@tag] instead of npm://: "+args[0]))
			}
			if validateOffline {
				if isRemotePluginSource(args[0]) {
					return failPlugin(cmd, errors.ErrInvalidArgument.New("Offline validation only supports local plugin directories, not remote sources: "+args[0]))
				}
				result, err := plugin.ValidateLocalPackage(cmd.Context(), args[0])
				if err != nil {
					return failPlugin(cmd, pluginInvalidError(err.Error()))
				}
				encoded, err := json.Marshal(result, jsontext.WithIndent("  "))
				if err != nil {
					return err
				}
				_, err = fmt.Fprintln(cmd.OutOrStdout(), string(encoded))
				return err
			}
			input := installInput{Op: "validate"}
			if isRemotePluginSource(args[0]) {
				input.Source = args[0]
			} else {
				bundle, err := plugin.ReadDirectory(args[0])
				if err != nil {
					return failPlugin(cmd, pluginInvalidError(err.Error()))
				}
				input.Bundle = &bundle
			}
			output, err := callTool(cmd.Context(), "plugin.install", input)
			if err != nil {
				return failPlugin(cmd, classifyPackageValidationError(err))
			}
			if output != "" {
				if _, writeErr := fmt.Fprintln(cmd.OutOrStdout(), output); writeErr != nil {
					return writeErr
				}
			}
			return nil
		},
	}
	validateCmd.Flags().BoolVar(&validateOffline, "offline", false, "Validate a local plugin directory offline without connecting to morning")
	root.AddCommand(validateCmd)

	var inspectOffline bool
	inspectCmd := &cobra.Command{
		Use:   "inspect NAME|DIR|SOURCE",
		Short: "Inspect capabilities and declarations of a local directory, remote source, or installed plugin",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			target := args[0]
			if isInvalidNPMScheme(target) {
				return errors.ErrInvalidArgument.New("Invalid npm source; use npm:<pkg>[@version|@tag] instead of npm://: " + target)
			}
			isLocalDir := false
			if info, err := os.Stat(target); err == nil && info.IsDir() {
				isLocalDir = true
			}
			if inspectOffline || isLocalDir {
				if isRemotePluginSource(target) {
					return errors.ErrInvalidArgument.New("Offline inspect only supports local plugin directories, not remote sources: " + target)
				}
				preview, err := plugin.InspectLocalPackage(cmd.Context(), target)
				if err != nil {
					return err
				}
				encoded, err := json.Marshal(preview, jsontext.WithIndent("  "))
				if err != nil {
					return err
				}
				_, err = fmt.Fprintln(cmd.OutOrStdout(), string(encoded))
				return err
			}
			if isRemotePluginSource(target) {
				output, err := callTool(cmd.Context(), "plugin.install", installInput{Op: "validate", Source: target})
				if err != nil {
					return err
				}
				return writePrettyJSONOrRaw(cmd.OutOrStdout(), output)
			}
			output, err := callTool(cmd.Context(), "plugin.list", listInput{Kind: "plugins"})
			if err != nil {
				return err
			}
			var items []jsontext.Value
			if err := json.Unmarshal([]byte(output), &items); err != nil {
				return errors.ErrInternal.Wrap(err, "Failed to parse plugin list response")
			}
			for _, rawItem := range items {
				var header struct {
					Name string `json:"name"`
				}
				if json.Unmarshal(rawItem, &header) == nil && header.Name == target {
					return writePrettyJSONOrRaw(cmd.OutOrStdout(), string(rawItem))
				}
			}
			return errors.ErrNotFound.New("Plugin not found: " + target)
		},
	}
	inspectCmd.Flags().BoolVar(&inspectOffline, "offline", false, "Inspect a local plugin directory offline without connecting to morning")
	root.AddCommand(inspectCmd)

	var devWatch bool
	var devInterval time.Duration
	devCmd := &cobra.Command{
		Use:   "dev DIR",
		Short: "Mount a local plugin directory for development or call one of its functions",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			directory, err := filepath.Abs(args[0])
			if err != nil {
				return err
			}
			if !devWatch {
				_, _ = syncDevTypes(directory)
				output, err := callTool(cmd.Context(), "plugin.install", installInput{Op: "dev", Directory: directory})
				if err != nil {
					return failPlugin(cmd, classifyPackageValidationError(err))
				}
				if bundle, readErr := plugin.ReadDirectory(directory); readErr == nil {
					pending := devOutputApprovalRequired(output)
					caps := bundle.Manifest.Capabilities()
					if !pending {
						if client, connErr := connect(); connErr == nil {
							if reqApproval, listedCaps, listErr := lookupPluginApprovalStatus(cmd.Context(), client, bundle.Manifest.Name); listErr == nil && reqApproval {
								pending = true
								if len(listedCaps) > 0 {
									caps = listedCaps
								}
							}
							client.Close()
						}
					}
					if pending {
						return handleDevApprovalRequired(devWatchOptions{
							JSON:    jsonOutput,
							HostURL: defaultHostBaseURL(),
							Stdout:  cmd.OutOrStdout(),
							Stderr:  cmd.ErrOrStderr(),
						}, time.Now, bundle.Manifest.Name, caps, nil)
					}
				}
				if output != "" {
					if _, writeErr := fmt.Fprintln(cmd.OutOrStdout(), output); writeErr != nil {
						return writeErr
					}
				}
				return nil
			}
			return runDevWatch(cmd.Context(), devWatchOptions{
				Directory: directory,
				Interval:  devInterval,
				Debounce:  defaultWatchDebounce,
				JSON:      jsonOutput,
				HostURL:   defaultHostBaseURL(),
				Stdout:    cmd.OutOrStdout(),
				Stderr:    cmd.ErrOrStderr(),
				Validate:  plugin.ValidateLocalPackage,
				RegisterDev: func(ctx context.Context, dir string) (string, error) {
					return callTool(ctx, "plugin.install", installInput{Op: "dev", Directory: dir})
				},
				CheckApproval: func(ctx context.Context, name string) (bool, []string, error) {
					client, err := connect()
					if err != nil {
						return false, nil, err
					}
					defer client.Close()
					return lookupPluginApprovalStatus(ctx, client, name)
				},
				FetchLogs: func(ctx context.Context, name string, since int64) ([]platform.PluginLogEntry, error) {
					client, err := connect()
					if err != nil {
						return nil, err
					}
					defer client.Close()
					return client.PluginLogs(ctx, name, since, 100)
				},
			})
		},
	}
	devCmd.Flags().BoolVar(&devWatch, "watch", false, "Watch DIR for changes, revalidate offline, and reload the dev mount")
	devCmd.Flags().DurationVar(&devInterval, "interval", defaultWatchInterval, "Polling interval when --watch is enabled")

	var devCallData string
	var devCallUI bool
	devCallCmd := &cobra.Command{
		Use:   "call NAME FN",
		Short: "Invoke a declared tool or ui.server handler of a mounted or installed plugin",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			pkgName, fnName := args[0], args[1]
			if !id.ValidPackageName(pkgName) {
				return failPlugin(cmd, pluginInvalidError("Invalid plugin package name: "+pkgName))
			}
			if devCallUI {
				if !plugin.ValidServerExportName(fnName) {
					return failPlugin(cmd, pluginInvalidError("Invalid plugin ui.server handler name: "+fnName))
				}
			} else if !id.ValidPackageKey(fnName) && !plugin.ValidServerExportName(fnName) {
				return failPlugin(cmd, pluginInvalidError("Invalid plugin tool or handler name: "+fnName))
			}
			raw := jsontext.Value(strings.TrimSpace(devCallData))
			if len(raw) == 0 {
				raw = jsontext.Value(`{}`)
			}
			if !raw.IsValid() || raw.Kind() != '{' {
				return failPlugin(cmd, pluginInvalidError("--data must be a valid JSON object"))
			}
			client, err := connect()
			if err != nil {
				return failPlugin(cmd, err)
			}
			defer client.Close()
			output, err := invokePluginDevFunction(cmd.Context(), client, pkgName, fnName, raw, devCallUI)
			if err != nil {
				return failPlugin(cmd, err)
			}
			if jsonOutput {
				return writeDevCallJSON(cmd.OutOrStdout(), pkgName, fnName, output)
			}
			return writePrettyJSONOrRaw(cmd.OutOrStdout(), output)
		},
	}
	devCallCmd.Flags().StringVar(&devCallData, "data", "{}", "JSON object input for the plugin tool or handler")
	devCallCmd.Flags().BoolVar(&devCallUI, "ui", false, "Invoke a ui.server handler directly instead of a declared tool")
	devCmd.AddCommand(devCallCmd)
	root.AddCommand(devCmd)

	var logsLimit int
	var logsSince int64
	logsCmd := &cobra.Command{
		Use:   "logs NAME",
		Short: "Read recent runtime logs and iframe console errors for a plugin",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			pkgName := args[0]
			if !id.ValidPackageName(pkgName) {
				return failPlugin(cmd, pluginInvalidError("Invalid plugin package name: "+pkgName))
			}
			client, err := connect()
			if err != nil {
				return failPlugin(cmd, err)
			}
			defer client.Close()
			entries, err := client.PluginLogs(cmd.Context(), pkgName, logsSince, logsLimit)
			if err != nil {
				return failPlugin(cmd, err)
			}
			folded := foldPluginLogs(entries)
			if jsonOutput {
				return writePluginLogsJSON(cmd.OutOrStdout(), pkgName, folded)
			}
			if len(folded) == 0 {
				_, err := fmt.Fprintln(cmd.OutOrStdout(), "(no logs)")
				return err
			}
			for _, item := range folded {
				if _, err := fmt.Fprintf(cmd.OutOrStdout(), "[%s] %s\n", item.Timestamp.Format(time.RFC3339), item.Formatted); err != nil {
					return err
				}
			}
			return nil
		},
	}
	logsCmd.Flags().IntVar(&logsLimit, "limit", 100, "Maximum number of recent log entries to fetch")
	logsCmd.Flags().Int64Var(&logsSince, "since", 0, "Only return entries with sequence number greater than since")
	root.AddCommand(logsCmd)

	var shotPage, shotTheme, shotOut string
	var shotWidth, shotHeight int
	shotCmd := &cobra.Command{
		Use:   "shot NAME|DIR",
		Short: "Capture a headless read-only screenshot and console errors for a plugin view",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			res, err := runPluginShot(cmd.Context(), pluginShotOptions{
				Target:        args[0],
				Page:          shotPage,
				Theme:         shotTheme,
				Width:         shotWidth,
				Height:        shotHeight,
				Out:           shotOut,
				JSON:          jsonOutput,
				Connect:       connect,
				ReadDirectory: plugin.ReadDirectory,
			})
			if err != nil {
				return failPlugin(cmd, err)
			}
			if jsonOutput {
				encoded, err := json.Marshal(res, jsontext.WithIndent("  "))
				if err != nil {
					return err
				}
				_, err = fmt.Fprintln(cmd.OutOrStdout(), string(encoded))
				return err
			}
			if _, err := fmt.Fprintf(cmd.OutOrStdout(), "path=%s size=%dx%d theme=%s settled=%v pendingRequests=%d errors=%d\n",
				res.Path, res.Width, res.Height, res.Theme, res.Settled, res.PendingRequests, len(res.Errors)); err != nil {
				return err
			}
			for _, msg := range res.Errors {
				if _, err := fmt.Fprintf(cmd.ErrOrStderr(), "error: %s\n", msg); err != nil {
					return err
				}
			}
			return nil
		},
	}
	shotCmd.Flags().StringVar(&shotPage, "page", "", "Declared UI page or panel ID (defaults to first declared page)")
	shotCmd.Flags().StringVar(&shotTheme, "theme", "light", "Initial view color theme: light or dark")
	shotCmd.Flags().IntVar(&shotWidth, "width", defaultShotWidth, "Viewport width in pixels")
	shotCmd.Flags().IntVar(&shotHeight, "height", defaultShotHeight, "Viewport height in pixels")
	shotCmd.Flags().StringVar(&shotOut, "out", "", "Output PNG file path (defaults to a temp file)")
	root.AddCommand(shotCmd)
	for _, operation := range []string{"enable", "disable", "uninstall"} {
		root.AddCommand(&cobra.Command{Use: operation + " NAME", Short: operation + " an installed package", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
			return call(cmd, "plugin.control", controlInput{Op: operation, Name: args[0]})
		}})
	}
	root.AddCommand(&cobra.Command{Use: "list", Short: "List installed and built-in packages and their capabilities", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		return call(cmd, "plugin.list", listInput{Kind: "plugins"})
	}})
	root.AddCommand(&cobra.Command{Use: "docs NAME", Short: "docs of an installed package", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		return call(cmd, "plugin.list", listInput{Kind: "docs", Name: args[0]})
	}})
	var packFormat, packOut, packURL, packChangelog string
	packCmd := &cobra.Command{
		Use:   "pack [DIR]",
		Short: "Validate and pack a plugin directory into a release .tar.gz or .zip archive with SRI integrity",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			dir := "."
			if len(args) > 0 {
				dir = args[0]
			}
			res, err := runPluginPack(cmd.Context(), pluginPackOptions{
				Dir:       dir,
				Format:    packFormat,
				Out:       packOut,
				BaseURL:   packURL,
				Changelog: packChangelog,
			})
			if err != nil {
				return failPlugin(cmd, err)
			}
			encoded, err := formatPackResultJSON(res)
			if err != nil {
				return err
			}
			_, err = fmt.Fprintln(cmd.OutOrStdout(), encoded)
			return err
		},
	}
	packCmd.Flags().StringVar(&packFormat, "format", "tar.gz", "Archive format: tar.gz (default) or zip")
	packCmd.Flags().StringVarP(&packOut, "out", "o", "", "Output archive file path or directory")
	packCmd.Flags().StringVar(&packURL, "url", "", "Archive download URL or base URL prefix for the printed Release Manifest entry")
	packCmd.Flags().StringVar(&packChangelog, "changelog", "", "Optional release changelog summary for the printed Release Manifest entry")
	root.AddCommand(packCmd)

	versionsCmd := &cobra.Command{
		Use:   "versions NAME",
		Short: "List available versions and channels for a source-tracked plugin",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			pkgName := args[0]
			if !id.ValidPackageName(pkgName) {
				return failPlugin(cmd, pluginInvalidError("Invalid plugin package name: "+pkgName))
			}
			client, err := connect()
			if err != nil {
				return failPlugin(cmd, err)
			}
			defer client.Close()
			data, err := client.PluginVersions(cmd.Context(), pkgName)
			if err != nil {
				return failPlugin(cmd, err)
			}
			return writePrettyJSONOrRaw(cmd.OutOrStdout(), string(data))
		},
	}
	root.AddCommand(versionsCmd)

	var switchDryRun bool
	var switchApprovedDigest string
	switchCmd := &cobra.Command{
		Use:   "switch NAME TARGET",
		Short: "Switch a source-tracked plugin to a specific version or release channel",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			pkgName, target := args[0], args[1]
			if !id.ValidPackageName(pkgName) {
				return failPlugin(cmd, pluginInvalidError("Invalid plugin package name: "+pkgName))
			}
			client, err := connect()
			if err != nil {
				return failPlugin(cmd, err)
			}
			defer client.Close()
			data, err := client.SwitchPluginVersion(cmd.Context(), pkgName, target, switchDryRun, switchApprovedDigest)
			if err != nil {
				return failPlugin(cmd, err)
			}
			return writePrettyJSONOrRaw(cmd.OutOrStdout(), string(data))
		},
	}
	switchCmd.Flags().BoolVar(&switchDryRun, "dry-run", false, "Preview version switch impact without modifying the installed plugin")
	switchCmd.Flags().StringVar(&switchApprovedDigest, "approve-digest", "", "Approved candidate bundle digest when switching requires capability approval")
	root.AddCommand(switchCmd)

	root.AddCommand(&cobra.Command{Use: "check-updates", Short: "Show available plugin source updates without installing", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		return call(cmd, "plugin.list", listInput{Kind: "updates"})
	}})
	root.AddCommand(&cobra.Command{Use: "update NAME [NAME ...]", Short: "Reinstall plugins from their tracked sources", Args: cobra.MinimumNArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		for _, name := range args {
			if strings.Contains(name, "=") {
				return fmt.Errorf("update takes plugin names only; NAME=CONFIRM is no longer accepted: %s", name)
			}
		}
		return call(cmd, "plugin.install", installInput{Op: "update", Names: args})
	}})
	var resetConfig bool
	configCmd := &cobra.Command{
		Use:   "config NAME [JSON]",
		Short: "Read, update or reset an installed or built-in plugin's configuration",
		Args:  cobra.RangeArgs(1, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			if resetConfig {
				if len(args) > 1 {
					return fmt.Errorf("--reset cannot be combined with a JSON configuration argument")
				}
				return call(cmd, "plugin.configure", struct {
					Name  string `json:"name"`
					Reset bool   `json:"reset"`
				}{Name: args[0], Reset: true})
			}
			if len(args) == 1 {
				return call(cmd, "plugin.list", listInput{Kind: "config", Name: args[0]})
			}
			raw := jsontext.Value(strings.TrimSpace(args[1]))
			if !raw.IsValid() || raw.Kind() != '{' {
				return fmt.Errorf("configuration must be a valid JSON object")
			}
			return call(cmd, "plugin.configure", struct {
				Name   string         `json:"name"`
				Config jsontext.Value `json:"config"`
			}{Name: args[0], Config: raw})
		},
	}
	configCmd.Flags().BoolVar(&resetConfig, "reset", false, "Reset configuration overrides to manifest defaults")
	root.AddCommand(configCmd)
	return root
}

// installInput is the plugin.install argument object; empty members are omitted.
type installInput struct {
	Op        string              `json:"op"`
	Source    string              `json:"source,omitempty"`
	Bundle    *model.PluginBundle `json:"bundle,omitempty"`
	Directory string              `json:"directory,omitempty"`
	Names     []string            `json:"names,omitempty"`
}

type controlInput struct {
	Op   string `json:"op"`
	Name string `json:"name"`
}

type listInput struct {
	Kind string `json:"kind"`
	Name string `json:"name,omitempty"`
}

func writePrettyJSONOrRaw(w io.Writer, raw string) error {
	trimmed := strings.TrimSpace(raw)
	if len(trimmed) > 0 {
		val := jsontext.Value(trimmed)
		if val.IsValid() {
			if err := val.Indent(jsontext.WithIndent("  ")); err == nil {
				_, err = fmt.Fprintln(w, string(val))
				return err
			}
		}
	}
	_, err := fmt.Fprintln(w, raw)
	return err
}
