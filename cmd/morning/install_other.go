//go:build !windows

package main

import (
	"github.com/spf13/cobra"

	"github.com/vibeidle/morning/pkg/errors"
)

func installCommand(started *bool) *cobra.Command {
	var dir string
	cmd := &cobra.Command{
		Use:    "__install",
		Hidden: true,
		Args:   cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			*started = true
			return errors.ErrUnavailable.New("morning __install is only supported on Windows.")
		},
	}
	cmd.Flags().StringVar(&dir, "dir", "", "installation directory")
	return cmd
}
