package cmd

import (
	"context"
	"time"

	"github.com/spf13/cobra"
	"waddleby.local/waddleby/plan"
)

func planCmd() *cobra.Command {
	var dir string
	c := &cobra.Command{Use: "plan login|check|logout", Short: "Manage this host's ChatGPT plan connection",
		ValidArgs: []string{"login", "check", "logout"}, Args: cobra.MatchAll(cobra.ExactArgs(1), cobra.OnlyValidArgs),
		RunE: func(c *cobra.Command, args []string) error {
			ctx, cancel := context.WithTimeout(c.Context(), 20*time.Minute)
			defer cancel()
			return plan.Account(ctx, dir, args[0])
		}}
	c.Flags().StringVar(&dir, "plan-dir", "", "Private registration directory on this host")
	return c
}
