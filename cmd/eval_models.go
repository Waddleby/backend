package cmd

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"

	"github.com/spf13/cobra"

	"waddleby.local/waddleby/evals"
	"waddleby.local/waddleby/inference"
)

// evalModelsCmd compares models and reasoning levels for one role. Only the
// command run and speed with --live use the plan.
func evalModelsCmd() *cobra.Command {
	var m evals.Comparison
	var stage, repeat, count int
	var live, fake bool
	var reason, name, clear string
	var pairs []string
	var sample float64
	c := &cobra.Command{Use: "models", Short: "Compare models and reasoning levels for one role in stages", Args: cobra.NoArgs}
	open := func(c *cobra.Command) error {
		if name := c.Name(); !c.Flags().Changed("stage") && (name == "status" || name == "report" || name == "blind") {
			stage = 3
		}
		skills, err := inference.LoadSkills("")
		if err != nil {
			return err
		}
		m.Skills, m.Out, m.Fake, m.Build = skills, c.OutOrStdout(), fake, revision()
		return m.Open()
	}
	spends := func(c *cobra.Command) error {
		if live == fake {
			return errors.New("choose --live to use the ChatGPT plan, or --fake to try it without a provider")
		}
		return open(c)
	}
	add := func(use, short string, run func(*cobra.Command) error) *cobra.Command {
		v := &cobra.Command{Use: use, Short: short, Args: cobra.NoArgs, RunE: func(c *cobra.Command, _ []string) error { return run(c) }}
		c.AddCommand(v)
		return v
	}
	root := os.Getenv("WADDLEBY_COMPARE_DIR")
	f := c.PersistentFlags()
	f.StringVar(&m.Home, "dir", root, "Folder with sets, results and the shared limits (WADDLEBY_COMPARE_DIR)")
	f.StringVar(&m.Setting, "role", "", "Role or special setting, such as pip, call or kite-complex")
	f.BoolVar(&fake, "fake", false, "Use invented answers and separate results")
	f.IntVar(&stage, "stage", 0, "Stage from 0 to 3")

	add("freeze", "Check the cases of a stage offline and fix them", func(c *cobra.Command) error {
		if err := open(c); err != nil {
			return err
		}
		return m.Freeze(c.Context(), stage, reason)
	}).Flags().StringVar(&reason, "reason", "", "Why frozen cases changed")

	run := add("run", "Play one stage and stop combinations as soon as they are decided", func(c *cobra.Command) error {
		if err := spends(c); err != nil {
			return err
		}
		return m.Run(c.Context(), stage)
	})
	speed := add("speed", "Measure the finalists alone, in changing order", func(c *cobra.Command) error {
		if err := spends(c); err != nil {
			return err
		}
		return m.Speed(c.Context(), repeat, count)
	})
	speed.Flags().IntVar(&repeat, "repeat", 3, "Rounds")
	speed.Flags().IntVar(&count, "cases", 6, "Cases per round")
	speed.Flags().BoolVar(&m.Tiers, "tiers", false, "Measure standard and Priority side by side")
	run.Flags().IntVar(&m.Parallel, "parallel", 4, "Turns of this role at the same time, within the shared limit")
	run.Flags().IntVar(&m.Repeats, "repeats", 2, "Runs of each case in stage 3, more for a close final")
	for _, v := range []*cobra.Command{run, speed} {
		v.Flags().BoolVar(&live, "live", false, "Use the ChatGPT plan on made-up inputs (uses quota)")
		v.Flags().StringSliceVar(&m.Models, "model", nil, "Only these models")
		v.Flags().StringSliceVar(&m.Levels, "level", nil, "Only these reasoning levels")
	}
	var combos, cases []string
	again := add("repeat", "Run chosen cases with chosen combinations, to compare two wordings", func(c *cobra.Command) error {
		if err := spends(c); err != nil {
			return err
		}
		return m.Repeat(c.Context(), combos, cases, repeat)
	})
	again.Flags().StringSliceVar(&combos, "combination", nil, "Model and level, such as gpt-6.2-sol/low")
	again.Flags().StringSliceVar(&cases, "case", nil, "Case IDs")
	again.Flags().IntVar(&repeat, "trials", 1, "Runs per case")
	again.Flags().IntVar(&m.Parallel, "parallel", 4, "Turns at the same time, within the shared limit")
	again.Flags().BoolVar(&live, "live", false, "Use the ChatGPT plan on made-up inputs (uses quota)")
	add("status", "Show results, drops and usage", func(c *cobra.Command) error {
		if err := open(c); err != nil {
			return err
		}
		return m.Status(stage)
	})
	add("report", "Write all numbers of a role to summary.json", func(c *cobra.Command) error {
		if err := open(c); err != nil {
			return err
		}
		return m.Report(stage)
	})
	drop := add("drop", "Take a combination out by hand", func(c *cobra.Command) error {
		if err := open(c); err != nil {
			return err
		}
		return m.DropNamed(name, reason)
	})
	drop.Flags().StringVar(&name, "combination", "", "Model and level, such as gpt-6-luna/low")
	drop.Flags().StringVar(&reason, "reason", "", "The mistake that a reader found")

	blind := add("blind", "Write pairs of answers without model names", func(c *cobra.Command) error {
		if err := open(c); err != nil {
			return err
		}
		var list [][2]string
		for _, p := range pairs {
			a, b, ok := strings.Cut(p, "=")
			if !ok {
				return fmt.Errorf("write a pair as model/level=model/level, not %q", p)
			}
			list = append(list, [2]string{a, b})
		}
		return m.Blind(name, list, stage, sample)
	})
	blind.Flags().StringVar(&name, "round", "final", "Name of this round")
	blind.Flags().StringSliceVar(&pairs, "pair", nil, "Pairs as model/level=model/level. Default: the current setting with each finalist")
	blind.Flags().IntVar(&m.BlindTrial, "trial", 1, "Run of each case that the graders see")
	blind.Flags().Float64Var(&sample, "sample", 0.3, "Share for the second grader")
	unblind := add("unblind", "Join the grades with the hidden key", func(c *cobra.Command) error {
		if err := open(c); err != nil {
			return err
		}
		return m.Unblind(name)
	})
	unblind.Flags().StringVar(&name, "round", "final", "Name of the round")

	var save evals.Saving
	keep := add("save", "Store the cases, results, votes and the finalists' answers of a role", func(c *cobra.Command) error {
		if err := open(c); err != nil {
			return err
		}
		if save.Archive == "" {
			root, err := os.UserConfigDir()
			if err != nil {
				return err
			}
			save.Archive = filepath.Join(root, "Waddleby", "model-evals")
		}
		return m.Save(c.Context(), save)
	})
	keep.Flags().StringVar(&save.Store, "store", "evals/models", "Folder of the stored results")
	keep.Flags().StringVar(&save.Archive, "archive", "", "Folder for all raw answers and prompts (default: Waddleby/model-evals in the user's configuration folder)")
	keep.Flags().StringVar(&save.Run, "run", "", "Name of this run, such as 2026-12")
	keep.Flags().StringVar(&save.Commit, "commit", "", "Commit with the instructions and graders of this run")
	keep.Flags().StringVar(&save.Fetch, "fetch", "", "Git reference that keeps the commit, such as refs/pull/170/head")
	keep.Flags().StringVar(&save.Winner, "winner", "", "Chosen model/level (default: the current setting)")
	keep.Flags().StringSliceVar(&save.Notes, "note", nil, "What a reader of these results must know")

	var later evals.Later
	try := add("try", "Test one new model for all roles against stored results", func(c *cobra.Command) error {
		skills, err := inference.LoadSkills("")
		if err != nil {
			return err
		}
		later.Home, later.Skills, later.Fake, later.Build, later.Out = m.Home, skills, fake, revision(), c.OutOrStdout()
		if m.Setting != "" {
			later.Roles = strings.Split(m.Setting, ",")
		}
		if err := later.Prepare(c.Context()); err != nil {
			return err
		}
		later.Estimate()
		if !live && !fake {
			_, err := fmt.Fprintln(c.OutOrStdout(), "Nothing ran. Add --live and --max-credits to start, or --fake to try it without a provider.")
			return err
		}
		return later.Compare(c.Context())
	})
	t := try.Flags()
	t.StringVar(&later.Store, "store", "evals/models", "Folder of the stored results")
	t.StringVar(&later.Run, "against", "", "Stored run (default: the latest)")
	t.StringVar(&later.Model, "model", "", "Exact name of the new model")
	t.StringSliceVar(&later.Levels, "levels", nil, "Its reasoning levels, from the least to the most")
	t.Float64SliceVar(&later.Credits, "price", nil, "Its credits per million tokens: input,cached,output")
	t.StringVar(&later.Instructions, "instructions", "", "frozen or current, if they differ from the stored run")
	t.IntVar(&later.Anchors, "anchors", 6, "Cases that the winner answers again to notice a change of the service")
	t.IntVar(&later.Parallel, "parallel", 4, "Turns at the same time")
	t.Float64Var(&later.MaxCredits, "max-credits", 0, "The most that a live run may use")
	t.StringVar(&later.PlanDir, "plan-dir", os.Getenv("WADDLEBY_PLAN_DIR"), "Folder of the ChatGPT sign-in")
	t.BoolVar(&live, "live", false, "Use the ChatGPT plan on made-up inputs (uses quota)")

	shared := add("stop", "Stop all comparisons, or allow them again", func(c *cobra.Command) error {
		dir := m.Home
		if fake {
			dir = filepath.Join(dir, "fake")
		}
		return evals.StopAll(dir, reason, clear)
	})
	shared.Flags().StringVar(&reason, "reason", "", "Why everything stops")
	shared.Flags().StringVar(&clear, "clear", "", "Why everything may go on, such as a reset of the plan's limit")
	return c
}

func revision() string {
	info, _ := debug.ReadBuildInfo()
	var rev, dirty string
	if info != nil {
		for _, s := range info.Settings {
			switch s.Key {
			case "vcs.revision":
				rev = s.Value[:min(12, len(s.Value))]
			case "vcs.modified":
				if s.Value == "true" {
					dirty = "+"
				}
			}
		}
	}
	return rev + dirty
}
