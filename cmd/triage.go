package cmd

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"regexp"

	"waddleby.local/waddleby/telemetry"

	"github.com/spf13/cobra"

	"waddleby.local/waddleby/triage"
)

type triageConfig struct {
	MetricsAddr   string     `mapstructure:"metrics-addr"`
	DecisionModel string     `mapstructure:"decisions-model"`
	Temperature   float64    `mapstructure:"triage-temperature"`
	Model         string     `mapstructure:"triage-model"`
	Endpoint      string     `mapstructure:"triage-endpoint"`
	Connection    connection `mapstructure:",squash"`
	Profile       string     `mapstructure:"pprof-addr"`
}

func triageCmd() *cobra.Command {
	c := service("triage", "Score routine connector observations", func(ctx context.Context, cfg triageConfig) error {
		var decide triage.Decide
		// Any setting of a chosen endpoint rules out OpenAI Decisions, so an
		// incomplete configuration cannot send events there.
		key := os.Getenv("WADDLEBY_TRIAGE_API_KEY")
		if cfg.Endpoint != "" || cfg.Model != "" || key != "" {
			if key != "" {
				if _, err := projectKey("WADDLEBY_TRIAGE_API_KEY"); err != nil {
					return err
				}
			}
			chosen, err := triage.Model(cfg.Endpoint, cfg.Model, key, cfg.Temperature)
			if problem, ok := errors.AsType[triage.Problem](err); ok {
				return startupError{hint: problem.Error()}
			}
			if err != nil {
				return startupError{err, "check --triage-endpoint, --triage-model and --triage-temperature"}
			}
			decide = chosen
		} else {
			if ok, _ := regexp.MatchString(`^[A-Za-z0-9][A-Za-z0-9._:/-]{0,127}$`, cfg.DecisionModel); !ok {
				return startupError{hint: "invalid decisions model ID"}
			}
			key, err := projectKey("WADDLEBY_DECISIONS_API_KEY")
			if err != nil {
				return err
			}
			decide = triage.OpenAI(key, cfg.DecisionModel)
		}
		b, err := cfg.Connection.connect("triage")
		if err != nil {
			return err
		}
		defer b.Close()
		b.Observe(telemetry.New("triage", os.Stderr))
		ready := readiness("triage", func(context.Context) bool { return b.IsConnected() })
		return serve(ctx, privateAddr, ready, cfg.Profile, cfg.MetricsAddr, b.Metrics.Handler(), func(ctx context.Context) error { return b.ServeTriage(ctx, explain(decide)) })
	})
	c.Flags().String("decisions-model", triage.DefaultDecisionModel, "Model ID for hosted Decisions screening")
	c.Flags().Float64("triage-temperature", 0, "Sampling temperature for the chosen screening model (0 to 2)")
	c.Flags().String("triage-endpoint", "", "OpenAI-compatible chat completions URL, or a base URL that ends in /v1")
	c.Flags().String("triage-model", "", "Screening model name at --triage-endpoint")
	return c
}

// explain logs why screening fails, once until the reason changes. The worker
// only learns that there was no answer and hands the events to the agent.
func explain(decide triage.Decide) triage.Decide {
	var last triage.Problem
	return func(ctx context.Context, b triage.Batch) (triage.Result, error) {
		result, err := decide(ctx, b)
		problem, _ := errors.AsType[triage.Problem](err)
		if errors.Is(err, context.DeadlineExceeded) {
			problem = "the screening model takes too long to answer, try a faster one"
		}
		if problem != "" && problem != last {
			slog.Warn("events go to the agent unscreened", "detail", string(problem))
		}
		if err == nil || problem != "" {
			last = problem
		}
		return result, err
	}
}
