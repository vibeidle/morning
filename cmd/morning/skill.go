package main

import (
	"io"

	"github.com/spf13/cobra"

	morningmcp "github.com/vibeidle/morning/internal/morning/mcp"
)

func skillCommand(started *bool) *cobra.Command {
	skill := &cobra.Command{Use: "skill", Short: "Print the built-in morning agent skill guide"}
	printCmd := &cobra.Command{
		Use:   "print",
		Short: "Print morning's embedded SKILL.md to stdout without connecting to a server",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			*started = true
			_, err := io.WriteString(cmd.OutOrStdout(), morningmcp.SkillMarkdown())
			return err
		},
	}
	skill.AddCommand(printCmd)
	return skill
}
