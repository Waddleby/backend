package cmd

import (
	"log/slog"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"waddleby.local/waddleby/inference"
)

// removedSetting is one that an earlier version read. Its old value may still
// be in an environment or configuration file.
type removedSetting struct {
	key string
	// same tells whether the value asks for what the server does anyway.
	same func(value string) bool
	hint string
}

func oneOf(values ...string) func(string) bool {
	return func(value string) bool { return slices.Contains(values, value) }
}

const lookUps = "Quick web lookups always use GPT-6.1 Terra with low effort."

// Keep an entry for one release after the setting went.
func removedSettings() []removedSetting {
	settings := []removedSetting{
		{"web", oneOf("true"), "The API always serves the web client."},
		{"adaptive-routing", oneOf("true"), "Single and protected events always skip the screening model."},
		{"live-voice", func(value string) bool {
			return (value == "true") == (os.Getenv("WADDLEBY_LIVE_VOICE_API_KEY") != "")
		}, "Calls are on while WADDLEBY_LIVE_VOICE_API_KEY is set. Set or delete that key."},
		{"wake-patterns", oneOf("adaptive"), "The server always learns which Home Assistant changes are familiar and keeps those to itself."},
		{"busy-updates", oneOf("adaptive"), "An update that matters can always interrupt a reply or join the conversation as a quiet note."},
		{"plan-background", oneOf("true"), "Checks of connected apps, scheduled work, research and memory upkeep now always run on your ChatGPT plan. Set it to true to agree. WADDLEBY_CONNECTOR_CHECKS=false and WADDLEBY_SCHEDULED_AI=false still turn off those two parts, and pausing in the app stops the rest."},
		{"investigation-mode", oneOf("sources"), "Follow-up checks always search synced records and never your messages. Set WADDLEBY_CONNECTOR_CHECKS=false to turn off automatic checks."},
		{"triage-window", func(string) bool { return true }, ""}, // Only a wait. No start should fail over it.
		{"booking-mode", oneOf("shadow"), "Bookings are only compared for the report in Activity. Set WADDLEBY_CONNECTOR_CHECKS=false to turn off automatic checks."},
		{"quiet-hours", oneOf(quietHours), "Quiet hours are 22:00 to 07:00 until you choose your own in the app under Settings, Your Day."},
		{"mcp-servers", oneOf("[]"), "Add these servers in the web settings under Connectors after the start, and allow their tools there."},
		{"models.look-up.model", oneOf("auto", "gpt-6.1-terra"), lookUps},
		{"models.look-up.effort", oneOf("auto", "low"), lookUps},
		{"models.look-up.speed", oneOf("auto", "priority"), lookUps},
	}
	// Only ultrafast in a call ever had an effect.
	for _, name := range inference.ProfileNames() {
		settings = append(settings, removedSetting{"models." + name + ".speed", func(value string) bool { return value != "ultrafast" },
			"Calls and quick web lookups always use the priority tier. Other turns never ask for one."})
	}
	return settings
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
			return startupError{hint: variable(r.key) + " is no longer supported. " + r.hint + " Change or delete the old setting to continue."}
		}
		slog.Warn("setting is no longer used, you can delete it", "setting", variable(r.key))
	}
	return nil
}
