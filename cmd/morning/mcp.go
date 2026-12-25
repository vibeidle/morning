package main

import (
	"context"
	stderrors "errors"
	"strings"

	"github.com/spf13/cobra"

	morningmcp "github.com/vibeidle/morning/internal/morning/mcp"
	"github.com/vibeidle/morning/internal/morningcli/platform"
	"github.com/vibeidle/morning/pkg/errors"
)

func mcpCommand(connect func() (*platform.Client, error), started *bool) *cobra.Command {
	var serverURL, apiKey string
	cmd := &cobra.Command{
		Use:   "mcp",
		Short: "Run morning's read-only MCP server over stdio",
		Long:  "Run a Model Context Protocol (MCP) server over stdin/stdout exposing morning's five read-only tools (channel.list, session.list, message.list, message.get, search) and morning:// message resources.\nConnects to the local Unix socket (MORNING_HOME/run/channel.sock) by default, or to a remote instance when --url and --api-key are supplied. Stdout carries MCP JSON-RPC frames exclusively; all diagnostics go to stderr.",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if cmd.Flags().Changed("env-file") {
				return usageError()
			}
			*started = true
			urlChanged := cmd.Flags().Changed("url")
			keyChanged := cmd.Flags().Changed("api-key")
			var (
				client *platform.Client
				err    error
			)
			switch {
			case urlChanged || keyChanged:
				if strings.TrimSpace(serverURL) == "" {
					return errors.ErrInvalidArgument.New("--url is required when connecting to a remote morning instance")
				}
				if apiKey == "" {
					return errors.ErrInvalidArgument.New("--api-key is required when --url is set")
				}
				client, err = platform.New(serverURL, apiKey)
			default:
				client, err = connect()
			}
			if err != nil {
				return err
			}
			defer client.Close()
			err = morningmcp.RunStdio(cmd.Context(), morningmcp.NewPlatformBackend(client), cmd.InOrStdin(), cmd.OutOrStdout())
			if err != nil && cmd.Context().Err() != nil && stderrors.Is(err, context.Canceled) {
				return nil
			}
			return err
		},
	}
	cmd.Flags().StringVar(&serverURL, "url", "", "Remote morning server origin (http://host[:port] or https://host[:port])")
	cmd.Flags().StringVar(&apiKey, "api-key", "", "API key for authenticating to the remote morning server specified by --url")
	return cmd
}
