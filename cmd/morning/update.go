package main

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/vibeidle/morning/internal/desktop"
	"github.com/vibeidle/morning/internal/update"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/version"
)

func updateCommand(started *bool) *cobra.Command {
	run := func(cmd *cobra.Command, _ []string) error {
		*started = true
		target, err := update.Current()
		if err != nil {
			return err
		}
		checkOnly := cmd.Name() == "check"
		var next string
		if target.Bundle != "" {
			up, err := desktop.CheckUpdate(cmd.Context())
			if err != nil {
				return errors.ErrUnavailable.New("Cannot check for updates: " + err.Error())
			}
			if up != nil {
				next = up.Version
				if !checkOnly {
					if err := up.Install(cmd.Context(), nil); err != nil {
						return errors.ErrUnavailable.New("Cannot install update: " + err.Error())
					}
				}
			}
		} else {
			client := update.NewClient()
			up, err := client.Check(cmd.Context())
			if err != nil {
				return errors.ErrUnavailable.New("Cannot check for updates: " + err.Error())
			}
			if up != nil {
				next = up.Version
				if !checkOnly {
					if err := client.Install(cmd.Context(), up, target); err != nil {
						return errors.ErrUnavailable.New("Cannot install update: " + err.Error())
					}
				}
			}
		}
		if next == "" {
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "morning %s is up to date.\n", version.Current())
		} else if checkOnly {
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "morning %s is available (running %s).\n", next, version.Current())
		} else {
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "morning %s is ready at %s.\nA running app or morning server keeps the old version until restarted. Quit and reopen the app, or run morning server stop, then morning server start.\n", next, target.Executable)
		}
		if err == nil && next != "" && !checkOnly && target.Bundle != "" {
			_, err = fmt.Fprintln(cmd.OutOrStdout(), "Bundle replacement completes after this command exits.")
		}
		return err
	}
	cmd := &cobra.Command{Use: "update", Short: "Verify and install the latest release", Args: cobra.NoArgs, RunE: run}
	cmd.AddCommand(&cobra.Command{Use: "check", Short: "Report a newer release without downloading it", Args: cobra.NoArgs, RunE: run})
	return cmd
}
