package main

import (
	"fmt"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morningcli/cli"
	"github.com/vibeidle/morning/internal/morningcli/platform"
	"github.com/vibeidle/morning/pkg/errors"
)

func remoteCommand(connect func() (*platform.Client, error)) *cobra.Command {
	root := &cobra.Command{Use: "remote", Short: "Manage links to other morning instances through the local administrator socket"}
	var machine bool
	root.PersistentFlags().BoolVar(&machine, "json", false, "Print JSON results")
	printRows := func(cmd *cobra.Command, rows []platform.Remote) error {
		if machine {
			return cli.WriteContainer(cmd.OutOrStdout(), rows, "")
		}
		w := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 4, 2, ' ', 0)
		if _, err := fmt.Fprintln(w, "ID\tNAME\tALIAS\tDIRECTION\tSTATE\tKEY ID\tSHARED CHANNELS\tLAST ERROR"); err != nil {
			return err
		}
		for _, row := range rows {
			if row.Local {
				continue
			}
			if row.URL != "" {
				state := "disconnected"
				if row.OutboundConnected {
					state = "connected"
				} else if !row.Enabled {
					state = "stopped"
				}
				if _, err := fmt.Fprintf(w, "%s\t%q\t%q\toutbound\t%s\t\t%s\t%q\n", row.ID, row.Name, row.Alias, state, formatChannelPermissions(row.SharedChannelPermissions), strings.TrimSpace(row.LastError+" "+row.ShareError)); err != nil {
					return err
				}
			}
			if row.Accessor != "" {
				state := "disconnected"
				if row.InboundConnected {
					state = "connected"
				}
				if _, err := fmt.Fprintf(w, "%s\t%q\t%q\tinbound\t%s\t%s\t%s\t\n", row.ID, row.Name, row.Alias, state, row.Accessor, strings.Join(row.ReceivedChannelIDs, ",")); err != nil {
					return err
				}
			}
		}
		return w.Flush()
	}
	var alias string
	add := &cobra.Command{Use: "add <url> <key>", Short: "Connect, or update a disconnected link's credential", Args: cobra.ExactArgs(2), RunE: func(cmd *cobra.Command, args []string) error {
		client, err := connect()
		if err != nil {
			return err
		}
		defer client.Close()
		var value *string
		if cmd.Flags().Changed("alias") {
			value = &alias
		}
		row, err := client.AddRemote(cmd.Context(), args[0], args[1], value)
		if err != nil {
			return err
		}
		return printRows(cmd, []platform.Remote{row})
	}}
	add.Flags().StringVar(&alias, "alias", "", "Set a local instance alias")
	root.AddCommand(add, &cobra.Command{Use: "list", Short: "List inbound and outbound links", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		client, err := connect()
		if err != nil {
			return err
		}
		defer client.Close()
		rows, err := client.Remotes(cmd.Context())
		if err != nil {
			return err
		}
		return printRows(cmd, rows)
	}}, &cobra.Command{Use: "remove <ref>", Short: "Remove an outbound link or disconnected inbound record by ID, alias or name", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		client, err := connect()
		if err != nil {
			return err
		}
		defer client.Close()
		if err := client.RemoveRemote(cmd.Context(), args[0]); err != nil {
			return err
		}
		if machine {
			return cli.WriteContainer(cmd.OutOrStdout(), nil, "")
		}
		return nil
	}})
	var readOnly []string
	share := &cobra.Command{Use: "share <ref> [channelID...] [--read-only <channelID>]...", Short: "Replace the local Channel selection; omit Channel IDs to unshare all", Args: cobra.MinimumNArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		client, err := connect()
		if err != nil {
			return err
		}
		defer client.Close()
		grants := make([]base.ChannelPermission, 0, len(args)-1+len(readOnly))
		seen := map[string]bool{}
		for _, id := range args[1:] {
			if err := base.ChannelID(id).Validate(); err != nil {
				return err
			}
			if !seen[id] {
				grants = append(grants, base.ChannelPermission{ChannelID: id})
				seen[id] = true
			}
		}
		for _, id := range readOnly {
			if err := base.ChannelID(id).Validate(); err != nil {
				return err
			}
			if seen[id] {
				return errors.ErrInvalidArgument.New("A Channel cannot be selected both read-write and read-only, or repeated with --read-only.")
			}
			grants = append(grants, base.ChannelPermission{ChannelID: id, ReadOnly: true})
			seen[id] = true
		}
		row, err := client.ShareRemote(cmd.Context(), args[0], grants)
		if err != nil {
			return err
		}
		return printRows(cmd, []platform.Remote{row})
	}}
	share.Flags().StringArrayVar(&readOnly, "read-only", nil, "Select a local Channel with read-only permission (repeatable)")
	root.AddCommand(share)
	return root
}

func formatChannelPermissions(grants []base.ChannelPermission) string {
	values := make([]string, 0, len(grants))
	for _, grant := range grants {
		mode := "read-write"
		if grant.ReadOnly {
			mode = "read-only"
		}
		values = append(values, grant.ChannelID+" ("+mode+")")
	}
	return strings.Join(values, ",")
}
