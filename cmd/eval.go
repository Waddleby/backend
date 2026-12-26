package cmd

import (
	"fmt"

	"github.com/spf13/cobra"

	"waddleby.local/waddleby/evals"
	"waddleby.local/waddleby/inference"
)

func evalCmd() *cobra.Command {
	var run evals.Config
	var without []string
	var rules bool
	c := &cobra.Command{
		Use: "eval", Short: "Evaluate synthetic turns or multi-day scenarios without applying proposals", Args: cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			var cfg struct {
				agentConfig `mapstructure:",squash"`
				Fast        string `mapstructure:"fast-model"`
				Deep        string `mapstructure:"deep-model"`
			}
			if err := load(c, &cfg); err != nil {
				return err
			}
			if err := cfg.Models.Validate(); err != nil {
				return err
			}
			skills, err := inference.LoadSkills(cfg.Skills)
			if err != nil {
				return err
			}
			if rules {
				for _, r := range inference.Rules() {
					if _, err := fmt.Fprintf(c.OutOrStdout(), "%s\t%s\n", r.ID, r.Text); err != nil {
						return err
					}
				}
				return nil
			}
			if err := inference.WithoutRules(without); err != nil {
				return err
			}
			run.Skills, run.Profiles = skills, cfg.Models
			if run.Live {
				provider, err := cfg.provider()
				if err != nil {
					return err
				}
				if provider != nil {
					defer provider.Close()
					run.Provider = provider.Run
				}
			}
			run.Fast, run.Deep = cfg.Fast, cfg.Deep
			return evals.Run(c.Context(), run, c.OutOrStdout())
		},
	}
	modelFlags(c)
	modelGroupFlags(c)
	f := c.Flags()
	// Only an explicit flag can enable billable inference.
	f.BoolVar(&run.Live, "live", false, "Use the configured provider on synthetic inputs (uses quota)")
	f.StringVar(&run.Suite, "suite", "", "Trusted directory of synthetic JSON cases, replacing the built-in suite")
	f.StringSliceVar(&run.IDs, "case", nil, "Select case IDs, comma-separated or repeated")
	f.IntVar(&run.Repeat, "repeat", 1, "Trials per case")
	f.StringVar(&run.Baseline, "baseline", "", "Compare against a prior JSON report of the same mode")
	f.BoolVar(&rules, "rules", false, "List the prompt rules that --without accepts and exit")
	f.StringSliceVar(&without, "without", nil, "Leave out prompt rules by ID to see whether they still matter")
	f.BoolVar(&run.JSON, "json", false, "Write a machine-readable report")
	c.AddCommand(evalDraftCmd())
	return c
}
