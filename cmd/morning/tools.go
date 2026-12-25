package main

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"github.com/vibeidle/morning/internal/morningcli/platform"
)

func toolCommands(connect func() (*platform.Client, error)) []*cobra.Command {
	tools := &cobra.Command{Use: "tools", Short: "Discover callable platform functions"}
	var searchChannel string
	search := &cobra.Command{Use: "search [QUERY] [--channel CHANNEL]", Short: "Search function names, descriptions and schemas", RunE: func(cmd *cobra.Command, args []string) error {
		if len(args) == 0 && searchChannel == "" {
			return fmt.Errorf("give a query or --channel")
		}
		client, err := connect()
		if err != nil {
			return err
		}
		defer client.Close()
		data, err := client.SearchTools(cmd.Context(), strings.Join(args, " "), searchChannel)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(cmd.OutOrStdout(), string(data))
		return err
	}}
	search.Flags().StringVar(&searchChannel, "channel", "", "Only this Channel's extension tools (ID, alias or name)")
	tools.AddCommand(search)
	var arguments, inputFile, requestKey, callChannel string
	call := &cobra.Command{Use: "call NAME [--channel CHANNEL] [--args JSON | --input-file FILE]", Short: "Call one discovered function or raw tool without retries", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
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
			input, err = json.Marshal(string(data))
			if err != nil {
				return err
			}
		}
		client, err := connect()
		if err != nil {
			return err
		}
		defer client.Close()
		result, err := client.CallFunctionWithKey(cmd.Context(), args[0], callChannel, input, requestKey)
		if result != "" {
			if _, writeErr := fmt.Fprintln(cmd.OutOrStdout(), result); writeErr != nil {
				return writeErr
			}
		}
		return err
	}}
	call.Flags().StringVar(&arguments, "args", "{}", "JSON argument object")
	call.Flags().StringVar(&requestKey, "request-key", "", "Stable key for recovering an explicitly started Run")
	call.Flags().StringVar(&callChannel, "channel", "", "Channel of an extension tool found by search (ID, alias or name)")
	call.Flags().StringVar(&inputFile, "input-file", "", "Read exact raw text from FILE, or - for stdin")
	call.MarkFlagsMutuallyExclusive("args", "input-file")
	var scriptInput string
	script := &cobra.Command{Use: "script", Short: "Run a local script through the authorized host"}
	run := &cobra.Command{Use: "run FILE --input JSON", Short: "Send a JS/TS module to the host without installing it", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		file, err := os.Open(args[0])
		if err != nil {
			return err
		}
		defer file.Close()
		code, err := io.ReadAll(io.LimitReader(file, (64<<10)+1))
		if err != nil {
			return err
		}
		if len(code) > 64<<10 {
			return fmt.Errorf("script exceeds 64 KiB")
		}
		if !jsontext.Value(scriptInput).IsValid() {
			return fmt.Errorf("input must be one JSON value")
		}
		payload, err := json.Marshal(struct {
			Filename string         `json:"filename"`
			Code     string         `json:"code"`
			Input    jsontext.Value `json:"input"`
		}{filepath.Base(args[0]), string(code), jsontext.Value(scriptInput)})
		if err != nil {
			return err
		}
		client, err := connect()
		if err != nil {
			return err
		}
		defer client.Close()
		result, err := client.CallFunction(cmd.Context(), "execute", payload)
		if result != "" {
			if _, writeErr := fmt.Fprintln(cmd.OutOrStdout(), result); writeErr != nil {
				return writeErr
			}
		}
		return err
	}}
	run.Flags().StringVar(&scriptInput, "input", "null", "JSON input passed to the exported default function")
	script.AddCommand(run)
	return []*cobra.Command{tools, call, script, pluginCommands(connect)}
}
