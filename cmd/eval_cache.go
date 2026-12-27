package cmd

import (
	"context"
	"errors"
	"time"

	"github.com/spf13/cobra"

	"waddleby.local/waddleby/evals"
	"waddleby.local/waddleby/inference"
	"waddleby.local/waddleby/plan"
	"waddleby.local/waddleby/turn"
)

func evalCacheCmd() *cobra.Command {
	var live, asJSON bool
	var turns int
	var pause time.Duration
	c := &cobra.Command{
		Use: "cache", Short: "Measure how much input consecutive synthetic turns reuse", Args: cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			var cfg agentConfig
			if err := load(c, &cfg); err != nil {
				return err
			}
			if !live {
				return errors.New("pass --live to spend plan quota on synthetic turns")
			}
			if err := cfg.Models.Validate(); err != nil {
				return err
			}
			skills, err := inference.LoadSkills(cfg.Skills)
			if err != nil {
				return err
			}
			run := evals.Config{Skills: skills, Profiles: cfg.Models, JSON: asJSON}
			run.Provider = func(ctx context.Context, r turn.Request, updates <-chan turn.Update, emit func(string) error, ext inference.Options) (turn.Answer, error) {
				p := plan.New(cfg.PlanDir)
				defer p.Close()
				return p.Run(ctx, r, updates, emit, ext)
			}
			return run.Cache(c.Context(), turns, pause, c.OutOrStdout())
		},
	}
	modelFlags(c)
	c.Flags().BoolVar(&live, "live", false, "Use the ChatGPT plan on synthetic inputs (uses quota)")
	c.Flags().IntVar(&turns, "turns", 6, "Turns per workload, 2 to 10")
	c.Flags().DurationVar(&pause, "pause", 2*time.Second, "Wait between turns. Use minutes to measure expiry")
	c.Flags().BoolVar(&asJSON, "json", false, "Write a machine-readable report with every turn")
	return c
}
