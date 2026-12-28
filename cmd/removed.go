package cmd

import (
	"log/slog"
	"os"
	"strconv"
	"strings"

	"github.com/spf13/cobra"
)

// removedSetting is one that an earlier version read. Its old value may still
// be in an environment or configuration file.
type removedSetting struct {
	key string
	// same tells whether the value asks for what the server does anyway.
	same func(value string) bool
	hint string
}

func always(want string) func(string) bool {
	return func(value string) bool { return value == want }
}

// Keep an entry for one release after the setting went.
func removedSettings() []removedSetting {
	return []removedSetting{
		{"web", always("true"), "The API always serves the web client."},
		{"adaptive-routing", always("true"), "Single and protected events always skip the screening model."},
		{"live-voice", func(value string) bool {
			return (value == "true") == (os.Getenv("WADDLEBY_LIVE_VOICE_API_KEY") != "")
		}, "Calls are on while WADDLEBY_LIVE_VOICE_API_KEY is set. Set or delete that key."},
	}
}

func variable(key string) string {
	return "WADDLEBY_" + strings.ToUpper(strings.NewReplacer("-", "_", ".", "_").Replace(key))
}

// rejectRemoved stops a service whose owner still asks for something it no
// longer offers. Ignoring the value would silently change what runs. Hints
// never quote the value.
func rejectRemoved(c *cobra.Command) error {
	v, err := configuration(c)
	if err != nil {
		return nil // Loading the settings reports it next.
	}
	for _, r := range removedSettings() {
		value := strings.TrimSpace(v.GetString(r.key))
		if on, err := strconv.ParseBool(value); err == nil {
			value = strconv.FormatBool(on)
		}
		if value == "" {
			continue
		}
		if !r.same(value) {
			return startupError{hint: variable(r.key) + " is no longer supported. " + r.hint + " Delete the old setting to continue."}
		}
		slog.Warn("setting is no longer used, you can delete it", "setting", variable(r.key))
	}
	return nil
}
