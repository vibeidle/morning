//go:build windows

package main

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/vibeidle/morning/internal/update"
)

func installCommand(started *bool) *cobra.Command {
	var dir string
	cmd := &cobra.Command{
		Use:    "__install",
		Hidden: true,
		Args:   cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			*started = true
			res, err := update.Install(cmd.Context(), update.InstallOptions{Dir: dir})
			if err != nil {
				return err
			}
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "Installed morning to %s\n", res.InstallDir)
			if err == nil && res.ReplacedWhileRunning {
				_, err = fmt.Fprintln(cmd.OutOrStdout(), "morning is currently running; restart it to use the updated version.")
			}
			return err
		},
	}
	cmd.Flags().StringVar(&dir, "dir", "", "installation directory")
	return cmd
}
