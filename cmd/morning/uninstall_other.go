//go:build !windows

package main

import (
	"github.com/spf13/cobra"

	"github.com/vibeidle/morning/pkg/errors"
)

func uninstallCommand(started *bool) *cobra.Command {
	var yes bool
	cmd := &cobra.Command{
		Use:    "uninstall",
		Short:  "Uninstall morning on Windows",
		Hidden: true,
		Args:   cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			*started = true
			return errors.ErrUnavailable.New("morning uninstall is only supported on Windows.")
		},
	}
	cmd.Flags().BoolVarP(&yes, "yes", "y", false, "skip confirmation prompt")
	return cmd
}
