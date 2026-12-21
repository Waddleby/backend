package cmd

import (
	"context"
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
		if cfg.Endpoint != "" || cfg.Model != "" {
			local, err := triage.Model(cfg.Endpoint, cfg.Model, cfg.Temperature)
			if err != nil {
				return startupError{err, "check --triage-endpoint, --triage-model and --triage-temperature"}
			}
			decide = local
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
		return serve(ctx, privateAddr, ready, cfg.Profile, cfg.MetricsAddr, b.Metrics.Handler(), func(ctx context.Context) error { return b.ServeTriage(ctx, decide) })
	})
	c.Flags().String("decisions-model", triage.DefaultDecisionModel, "Model ID for hosted Decisions screening")
	c.Flags().Float64("triage-temperature", 0, "Sampling temperature for the optional local screening model (0 to 2)")
	c.Flags().String("triage-endpoint", "", "Local chat completions URL")
	c.Flags().String("triage-model", "", "Local screening model name")
	return c
}
