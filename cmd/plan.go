package cmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"waddleby.local/waddleby/inference"
	"waddleby.local/waddleby/plan"
)

func planCmd() *cobra.Command {
	c := &cobra.Command{Use: "plan login|check|logout", Short: "Manage this host's ChatGPT plan connection",
		Long:      "Manage this host's ChatGPT plan connection. The check lists every model that the role settings use and whether the plan has it. It reads the same settings as the agent and runs no model.",
		ValidArgs: []string{"login", "check", "logout"}, Args: cobra.MatchAll(cobra.ExactArgs(1), cobra.OnlyValidArgs),
		RunE: func(c *cobra.Command, args []string) error {
			ctx, cancel := context.WithTimeout(c.Context(), 20*time.Minute)
			defer cancel()
			if args[0] != "check" {
				dir, err := c.Flags().GetString("plan-dir")
				if err != nil {
					return err
				}
				return plan.Account(ctx, dir, args[0])
			}
			var cfg struct {
				PlanDir string             `mapstructure:"plan-dir"`
				Models  inference.Profiles `mapstructure:"models"`
			}
			if err := load(c, &cfg); err != nil {
				return err
			}
			if err := cfg.Models.Validate(); err != nil {
				return startupError{err, "check the model settings, " + err.Error()}
			}
			offers, err := plan.Offers(ctx, cfg.PlanDir, cfg.Models)
			if err != nil {
				return err
			}
			return report(c.OutOrStdout(), offers)
		}}
	modelFlags(c)
	return c
}

func report(out io.Writer, offers []plan.Offer) error {
	missing := false
	for _, o := range offers {
		state := "ok"
		switch {
		case !o.Available && o.Optional:
			state = "not in this plan, optional: another model answers instead"
		case !o.Available:
			state, missing = "MISSING, these turns fail", true
		}
		if _, err := fmt.Fprintf(out, "%s: %s (%s)\n", o.Model, state, strings.Join(o.For, ", ")); err != nil {
			return err
		}
	}
	if missing {
		return errors.New("the plan lacks a required model. Choose another one for these roles, or use a plan that has it")
	}
	return nil
}
