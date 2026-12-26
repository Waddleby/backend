package cmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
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
	Provider    string `mapstructure:"provider"`
	PlanDir     string `mapstructure:"plan-dir"`
	Background  bool   `mapstructure:"plan-background"`

	Skills     string             `mapstructure:"skills-dir"`
	Models     inference.Profiles `mapstructure:"models"`
	Connection connection         `mapstructure:",squash"`
	Total      int                `mapstructure:"inference-max-concurrent"`
	Research   int                `mapstructure:"research-parallel"`
	Profile    string             `mapstructure:"pprof-addr"`
}

func agentCmd() *cobra.Command {
	c := service("agent", "Handle inference requests from NATS", runAgent)
	capacityFlag(c)
	researchFlag(c)
	modelFlags(c)

	return c
}

func modelFlags(c *cobra.Command) {
	c.Flags().String("provider", "codex", "Inference provider (codex or plan)")
	c.Flags().String("plan-dir", "", "Private ChatGPT plan registration directory")
	c.Flags().Bool("plan-background", false, "Authorize this owner's background jobs on the ChatGPT plan")
	for _, name := range inference.ProfileNames() {
		prefix := "models." + name + "."
		c.Flags().String(prefix+"model", "", "Model ID, auto (recommended) or default (account)")
		effort := "Reasoning level, auto (recommended) or default (account)"
		if name == "kite-complex" {
			effort += ". Use off to keep the ordinary Kite profile"
		}
		c.Flags().String(prefix+"effort", "", effort)
		c.Flags().String(prefix+"speed", "", "Service tier: auto, standard, priority or ultrafast")
	}
	c.Flags().String("skills-dir", "", "Directory of local Markdown skills, reloaded between turns")
}

func runAgent(ctx context.Context, cfg agentConfig) error {
	provider, err := cfg.provider()
	if err != nil {
		return err
	}
	if provider != nil {
		defer provider.Close()

	}
	if err := checkCapacity(cfg.Total); err != nil {
		return err
	}
	if err := checkResearch(cfg.Research); err != nil {
		return err
	}
	if err := cfg.Models.Validate(); err != nil {
		return startupError{err, "check inference model profiles"}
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
	login := func(ctx context.Context, action string) string {
		if action == "status" && exec.CommandContext(ctx, "codex", "login", "status").Run() == nil {
			return "codex_connected"
		}
		return "codex"
	}
	if provider != nil {
		login = plan.WebLogin(cfg.PlanDir)
	}
	if err := b.ServeLogin(ctx, login); err != nil {
		return err
	}
	var subscribed atomic.Bool
	ready := readiness("agent", func(context.Context) bool { return subscribed.Load() && b.IsConnected() })
	return serve(ctx, privateAddr, ready, cfg.Profile, cfg.MetricsAddr, b.Metrics.Handler(), func(ctx context.Context) error {
		var standby *inference.Standby
		if provider == nil || !cfg.Background {
			standby = inference.NewStandby(ctx)
			defer standby.Close()
		}
		b.Metrics.Slots("capacity", cfg.Total)
		return b.Serve(ctx, cfg.Total+cfg.Research, agentRunner(cfg, standby, provider, b.Metrics), func() { subscribed.Store(true) })
	})
}

func agentRunner(cfg agentConfig, standby *inference.Standby, provider *plan.Provider, metrics *telemetry.Metrics) bus.Run {
	return func(ctx context.Context, r turn.Request, updates <-chan turn.Update, _ func(string) error) (turn.Answer, error) {
		// Observe the writing transition without relaying provisional text.
		discard := func(string) error { return nil }
		ext := inference.Options{Profiles: cfg.Models, Standby: standby}
		if cfg.Skills != "" && (r.Tools || r.Review) && !r.Private && r.Callback == "" {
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
		backend, run := "codex", inference.Run
		if provider != nil && (cfg.Background || r.Interactive && !r.Research && !r.Connector && !r.Private && r.Callback == "") {
			backend, run = "plan", provider.Run
		}
		span := metrics.Begin(backend)
		answer, err := run(ctx, r, updates, discard, ext)
		span.End(telemetry.Reason(err))
		metrics.Inference(answer.Metrics)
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
