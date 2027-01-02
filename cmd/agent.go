package cmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"sync/atomic"

	"waddleby.local/waddleby/telemetry"

	"github.com/spf13/cobra"

	"waddleby.local/waddleby/bus"
	"waddleby.local/waddleby/inference"
	"waddleby.local/waddleby/plan"
	"waddleby.local/waddleby/turn"
)

type agentConfig struct {
	MetricsAddr string `mapstructure:"metrics-addr"`
	PlanDir     string `mapstructure:"plan-dir"`

	Skills     string             `mapstructure:"skills-dir"`
	Models     inference.Profiles `mapstructure:"models"`
	Connection connection         `mapstructure:",squash"`
	Total      int                `mapstructure:"inference-max-concurrent"`
	Research   int                `mapstructure:"research-parallel"`
	Jobs       int                `mapstructure:"browser-jobs"`
	Profile    string             `mapstructure:"pprof-addr"`
}

func agentCmd() *cobra.Command {
	c := service("agent", "Handle inference requests from NATS", runAgent)
	capacityFlag(c)
	researchFlag(c)
	jobsFlag(c)
	modelFlags(c)

	return c
}

func modelFlags(c *cobra.Command) {
	c.Flags().String("plan-dir", "", "Private ChatGPT plan registration directory")
	for _, name := range inference.ProfileNames() {
		prefix := "models." + name + "."
		work, off := turn.Role(name).Work(), ""
		if name == "kite-complex" {
			work, off = "Contradictory evidence and combined research", ". Use off to keep the ordinary settings of kite"
		}
		c.Flags().String(prefix+"model", "", work+": model ID, auto (recommended) or default (account)")
		effort := work + ": reasoning level, auto (recommended) or default (account)" + off
		c.Flags().String(prefix+"effort", "", effort)
	}
	c.Flags().String("skills-dir", "", "Directory of local Markdown skills, reloaded between turns")
}

func runAgent(ctx context.Context, cfg agentConfig) error {
	if err := checkCapacity(cfg.Total); err != nil {
		return err
	}
	if err := checkResearch(cfg.Research); err != nil {
		return err
	}
	if err := checkJobs(cfg.Jobs); err != nil {
		return err
	}
	models, err := plan.OpenModels(cfg.PlanDir, cfg.Models)
	if err != nil {
		return startupError{err, "check the model settings, " + err.Error()}
	}
	if _, err := inference.LoadSkills(cfg.Skills); err != nil {
		return startupError{err, "check the skills directory"}
	}
	b, err := cfg.Connection.connect("agent")
	if err != nil {
		return err
	}
	defer b.Close()
	b.Observe(telemetry.New("agent", os.Stderr))
	provider := plan.New(cfg.PlanDir)
	defer provider.Close()
	if err := b.ServeLogin(ctx, plan.WebLogin(cfg.PlanDir, models)); err != nil {
		return err
	}
	var subscribed atomic.Bool
	ready := readiness("agent", func(context.Context) bool { return subscribed.Load() && b.IsConnected() })
	return serve(ctx, privateAddr, ready, cfg.Profile, cfg.MetricsAddr, b.Metrics.Handler(), func(ctx context.Context) error {
		b.Metrics.Slots("capacity", cfg.Total)
		return b.Serve(ctx, cfg.Total+cfg.Research+cfg.Jobs+turn.MostMoved, agentRunner(cfg, models, provider, b.Metrics), func() { subscribed.Store(true) })
	})
}

func agentRunner(cfg agentConfig, models *plan.Models, provider *plan.Provider, metrics *telemetry.Metrics) bus.Run {
	return func(ctx context.Context, r turn.Request, updates <-chan turn.Update, _ func(string) error) (turn.Answer, error) {
		// Observe the writing transition without relaying provisional text.
		discard := func(string) error { return nil }
		ext := inference.Options{Profiles: models.Profiles()}
		if cfg.Skills != "" && (r.Tools || r.Review) && !r.Private {
			skills, err := inference.LoadSkills(cfg.Skills)
			if err != nil {
				slog.Warn("invalid operator skills, using built-in guides for this turn")
			} else {
				ext.Skills = skills
			}
		}
		if r.Research || r.Connector || r.Private && r.Role != turn.Kite {
			// Research uses an isolated, immutable brief.
			updates = nil
		}
		span := metrics.Begin("plan")
		answer, err := provider.Run(ctx, r, updates, discard, ext)
		span.End(telemetry.Reason(err))
		metrics.Inference(answer.Metrics)
		if err == nil {
			metrics.Turn(r, answer)
		}
		return answer, err
	}
}

func verifyCmd(tools bool) *cobra.Command {
	c := &cobra.Command{Use: "verify-agent", Short: "Check one synthetic agent turn", Args: cobra.NoArgs}
	if tools {
		c.Use = "verify-tools"
		c.Short = "Check one synthetic feedback proposal"
	}
	busFlag(c)
	c.RunE = func(c *cobra.Command, _ []string) error {
		var cfg connection
		if err := load(c, &cfg); err != nil {
			return err
		}
		b, err := cfg.connect("worker")
		if err != nil {
			return err
		}
		defer b.Close()
		ctx := c.Context()
		if err := b.Prepare(ctx); err != nil {
			return err
		}
		return verify(ctx, b.Turn, tools, c.OutOrStdout())
	}
	return c
}

func verify(ctx context.Context, run turn.Runner, tools bool, out io.Writer) error {
	// Run the synthetic feedback check without exposing the owner's MCP servers.
	message := "Reply with a single friendly greeting."
	if tools {
		message = "Use ask_feedback once to ask which color I prefer. Do not use other tools."
	}
	req := turn.Request{Role: turn.Pip, Interactive: !tools, Tools: tools, History: []turn.Line{{Author: "owner", Body: message}}}
	var previews int
	answer, err := run(ctx, req, nil, func(string) { previews++ })
	if err != nil {
		return err
	}
	if tools && (len(answer.Proposals) != 1 || answer.Proposals[0].Tool != "ask_feedback") {
		return errors.New("expected one feedback request")
	}
	_, err = fmt.Fprintf(out, "Agent verified, %d text updates, %d proposals (model %s, effort %s, tier %s)\n", previews, len(answer.Proposals), answer.Metrics.Model, answer.Metrics.Effort, answer.Metrics.Tier)
	return err
}
