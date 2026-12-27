package chat

import (
	"strings"
	"testing"
)

// Accounts carry their own ID behind the name of the connector.
func TestKeepCard(t *testing.T) {
	const result = `{"source":"Timetable","checked":"","facts":[],"card":{"kind":"journeys","title":"Lucerne to Bern","rows":[{"label":"14:00"}]}}`
	for account, kept := range map[string]bool{"weather_0123456789abcdef": true, "maps_0123456789abcdef": true, "sbb_0123456789abcdef": true, "feeds_0123456789abcdef": false, "mcp_0123456789abcdef": false} {
		j := &Job{interactive: true}
		seen := j.keepCard(account, result)
		if (j.cards["card-1"] != nil) != kept || strings.Contains(seen, "Lucerne") == kept {
			t.Error(account, seen)
		}
	}
}
