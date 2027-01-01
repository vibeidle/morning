package main

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	collectorconfig "github.com/vibeidle/morning/internal/morningcli/config"
	"github.com/vibeidle/morning/internal/morningcli/platform"
	"github.com/vibeidle/morning/pkg/errors"
)

type remoteToolFlags struct {
	url    string
	apiKey string
}

func (f *remoteToolFlags) registerPersistent(cmd *cobra.Command) {
	cmd.PersistentFlags().StringVar(&f.url, "url", "", "Remote morning HTTP gateway origin (http://host[:port] or https://host[:port])")
	cmd.PersistentFlags().StringVar(&f.apiKey, "api-key", "", "Administrator API key for --url (defaults to MORNING_API_KEY when --url is set)")
}

func (f *remoteToolFlags) register(cmd *cobra.Command) {
	cmd.Flags().StringVar(&f.url, "url", "", "Remote morning HTTP gateway origin (http://host[:port] or https://host[:port])")
	cmd.Flags().StringVar(&f.apiKey, "api-key", "", "Administrator API key for --url (defaults to MORNING_API_KEY when --url is set)")
}

func (f *remoteToolFlags) connect(cmd *cobra.Command, started *bool, localConnect func() (*platform.Client, error)) (*platform.Client, error) {
	*started = true
	urlFlagSet := cmd.Flags().Changed("url")
	apiKeyFlagSet := cmd.Flags().Changed("api-key")
	rawURL := strings.TrimSpace(f.url)
	if !urlFlagSet && rawURL == "" {
		if apiKeyFlagSet {
			return nil, cliFailure{
				err:  errors.ErrInvalidArgument.New("--api-key requires --url; omit both to connect through the local morning socket."),
				code: 2,
			}
		}
		return localConnect()
	}
	if rawURL == "" {
		return nil, cliFailure{
			err:  errors.ErrInvalidArgument.New("--url cannot be empty."),
			code: 2,
		}
	}
	key := strings.TrimSpace(f.apiKey)
	if !apiKeyFlagSet && key == "" {
		key = collectorconfig.RemoteAPIKey()
	}
	if key == "" {
		return nil, cliFailure{err: platform.ErrRemoteMissingAPIKey, code: 1}
	}
	client, err := platform.NewRemote(rawURL, key)
	if err != nil {
		return nil, cliFailure{err: err, code: 2}
	}
	return client, nil
}

func toolCommands(connect func() (*platform.Client, error), started *bool) []*cobra.Command {
	var toolsRemote remoteToolFlags
	tools := &cobra.Command{Use: "tools", Short: "Discover callable platform functions"}
	toolsRemote.registerPersistent(tools)
	var searchChannel string
	var searchNames []string
	search := &cobra.Command{
		Use:   "search [QUERY] [--name NAME]... [--channel CHANNEL] [--url URL] [--api-key KEY]",
		Short: "Search function names, descriptions and schemas",
		RunE: func(cmd *cobra.Command, args []string) error {
			*started = true
			if len(args) == 0 && searchChannel == "" && len(searchNames) == 0 {
				return cliFailure{err: errors.ErrInvalidArgument.New("give a query, --name, or --channel"), code: 2}
			}
			client, err := toolsRemote.connect(cmd, started, connect)
			if err != nil {
				return err
			}
			defer client.Close()
			data, err := client.SearchTools(cmd.Context(), strings.Join(args, " "), searchChannel, searchNames...)
			if err != nil {
				return err
			}
			_, err = fmt.Fprintln(cmd.OutOrStdout(), string(data))
			return err
		},
	}
	search.Flags().StringVar(&searchChannel, "channel", "", "Only this Channel's extension tools (ID, alias or name)")
	search.Flags().StringArrayVar(&searchNames, "name", nil, "Exact tool name to inspect with full schema (repeatable)")
	tools.AddCommand(search)

	var callRemote remoteToolFlags
	var arguments, inputFile, requestKey, callChannel string
	call := &cobra.Command{
		Use:   "call NAME [--channel CHANNEL] [--args JSON | --input-file FILE] [--url URL] [--api-key KEY]",
		Short: "Call one discovered function or raw tool without retries",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			*started = true
			client, err := callRemote.connect(cmd, started, connect)
			if err != nil {
				return err
			}
			defer client.Close()
			input := jsontext.Value(arguments)
			if cmd.Flags().Changed("input-file") {
				reader := cmd.InOrStdin()
				if inputFile != "-" {
					file, err := os.Open(inputFile)
					if err != nil {
						return err
					}
					defer file.Close()
					reader = file
				}
				data, err := io.ReadAll(reader)
				if err != nil {
					return err
				}
				trimmed := bytes.TrimSpace(data)
				if len(trimmed) == 0 || !jsontext.Value(trimmed).IsValid() {
					return cliFailure{err: errors.ErrInvalidArgument.New("input file must contain valid JSON"), code: 2}
				}
				input = jsontext.Value(trimmed)
			} else if !input.IsValid() {
				return cliFailure{err: errors.ErrInvalidArgument.New("--args must contain valid JSON"), code: 2}
			}
			result, err := client.CallFunctionWithKey(cmd.Context(), args[0], callChannel, input, requestKey)
			if result != "" {
				if _, writeErr := fmt.Fprintln(cmd.OutOrStdout(), result); writeErr != nil {
					return writeErr
				}
			}
			return err
		},
	}
	call.Flags().StringVar(&arguments, "args", "{}", "JSON argument object")
	call.Flags().StringVar(&requestKey, "request-key", "", "Stable key for recovering an explicitly started Run")
	call.Flags().StringVar(&callChannel, "channel", "", "Channel of an extension tool found by search (ID, alias or name)")
	call.Flags().StringVar(&inputFile, "input-file", "", "Read JSON arguments from FILE, or - for stdin")
	call.MarkFlagsMutuallyExclusive("args", "input-file")
	callRemote.register(call)

	var scriptRemote remoteToolFlags
	var scriptInput string
	script := &cobra.Command{Use: "script", Short: "Run a local script through the authorized host"}
	scriptRemote.registerPersistent(script)
	run := &cobra.Command{
		Use:   "run FILE|- [--input JSON] [--url URL] [--api-key KEY]",
		Short: "Send a JS/TS module to the host without installing it",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			*started = true
			client, err := scriptRemote.connect(cmd, started, connect)
			if err != nil {
				return err
			}
			defer client.Close()
			if !jsontext.Value(scriptInput).IsValid() {
				return cliFailure{err: errors.ErrInvalidArgument.New("input must be one JSON value"), code: 2}
			}
			filename := "stdin.ts"
			reader := cmd.InOrStdin()
			if args[0] != "-" {
				file, err := os.Open(args[0])
				if err != nil {
					return err
				}
				defer file.Close()
				reader = file
				filename = filepath.Base(args[0])
			}
			code, err := io.ReadAll(io.LimitReader(reader, (64<<10)+1))
			if err != nil {
				return err
			}
			if len(code) > 64<<10 {
				return cliFailure{err: errors.ErrInvalidArgument.New("script exceeds 64 KiB"), code: 2}
			}
			payload, err := json.Marshal(struct {
				Filename string         `json:"filename"`
				Code     string         `json:"code"`
				Input    jsontext.Value `json:"input"`
			}{filename, string(code), jsontext.Value(scriptInput)})
			if err != nil {
				return err
			}
			result, err := client.CallFunction(cmd.Context(), "execute", payload)
			if result != "" {
				if _, writeErr := fmt.Fprintln(cmd.OutOrStdout(), result); writeErr != nil {
					return writeErr
				}
			}
			return err
		},
	}
	run.Flags().StringVar(&scriptInput, "input", "null", "JSON input passed to the exported default function")
	script.AddCommand(run)
	return []*cobra.Command{tools, call, script, pluginCommands(connect)}
}
