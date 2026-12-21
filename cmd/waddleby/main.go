// Command waddleby runs one service role per process.
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"waddleby.local/waddleby/telemetry"

	"waddleby.local/waddleby/cmd"
)

func main() { os.Exit(run()) }

func run() int {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	if command, err := cmd.NewRootCmd().ExecuteContextC(ctx); err != nil {
		switch command.Name() {
		case "api", "worker", "agent", "triage":
			telemetry.Logger(command.Name(), os.Stderr).Error("service stopped", "reason", telemetry.Reason(err), "detail", cmd.StartupDetail(err))
		default:
			fmt.Fprintln(os.Stderr, err)
		}
		return 1
	}
	return 0
}
