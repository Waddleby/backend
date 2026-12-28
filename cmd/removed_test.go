package cmd

import (
	"strings"
	"testing"
)

// A value that no longer changes anything must not keep an upgrade from
// starting. A value that would be overruled must.
func TestRemovedSettings(t *testing.T) {
	for _, tc := range []struct {
		role, name, value string
		stops             bool
	}{
		{"api", "WADDLEBY_WEB", "true", false},
		{"api", "WADDLEBY_WEB", "0", true},
		{"worker", "WADDLEBY_ADAPTIVE_ROUTING", "false", true},
		{"api", "WADDLEBY_LIVE_VOICE", "false", false},
		{"api", "WADDLEBY_LIVE_VOICE", "true", true},
		{"migrate", "WADDLEBY_QUIET_HOURS", "22:00-07:00", false},
		{"migrate", "WADDLEBY_QUIET_HOURS", "00:00-00:00", true},
		{"migrate", "WADDLEBY_MCP_SERVERS", `[{"name":"private"}]`, true},
		{"worker", "WADDLEBY_BUSY_UPDATES", "adaptive", false},
		{"migrate", "WADDLEBY_BUSY_UPDATES", "off", true},
		{"migrate", "WADDLEBY_PLAN_BACKGROUND", "false", true},
		{"agent", "WADDLEBY_PLAN_BACKGROUND", "false", true},
		{"migrate", "WADDLEBY_INVESTIGATION_MODE", "off", true},
		{"migrate", "WADDLEBY_BOOKING_MODE", "shadow", false},
		{"migrate", "WADDLEBY_MODELS_KITE_COMPLEX_SPEED", "priority", false},
		{"migrate", "WADDLEBY_MODELS_PIP_SPEED", "ultrafast", true},
		{"agent", "WADDLEBY_MODELS_LOOK_UP_MODEL", "gpt-6-luna", true},
	} {
		t.Run(tc.name+"="+tc.value, func(t *testing.T) {
			cleanConfig(t)
			t.Setenv(tc.name, tc.value)
			_, err := execute(t, NewRootCmd(), tc.role)
			detail := StartupDetail(err)
			if err == nil || strings.Contains(detail, tc.name) != tc.stops || strings.Contains(detail, "private") {
				t.Fatalf("got %q", detail)
			}
		})
	}
	t.Run("calls stay off", func(t *testing.T) {
		cleanConfig(t)
		t.Setenv("WADDLEBY_LIVE_VOICE_API_KEY", "key")
		t.Setenv("WADDLEBY_LIVE_VOICE", "false")
		if _, err := execute(t, NewRootCmd(), "api"); !strings.Contains(StartupDetail(err), "WADDLEBY_LIVE_VOICE") {
			t.Fatal("a key turned on calls that were off", err)
		}
	})
}
