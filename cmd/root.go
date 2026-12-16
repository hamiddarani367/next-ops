package cmd

import (
	"github.com/spf13/cobra"
)

// Execute is the entry point called from main.
func Execute() error {
	return newRootCmd().Execute()
}

func newRootCmd() *cobra.Command {
	root := &cobra.Command{
		Use:           "nextops",
		Short:         "AI-driven infrastructure management",
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	root.AddCommand(newServeCmd())
	return root
}