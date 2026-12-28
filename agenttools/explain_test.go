package agenttools

import (
	"strings"
	"testing"
)

// The model gets this text back. A value can hold private text, and a made-up
// field name can too.
func TestExplainKeepsValuesOut(t *testing.T) {
	for tool, args := range map[string]string{
		"schedule_reminder": `{"detail":"x","at":"2h","target":"SECRET"}`,
		"create_task":       `{"title":"x","my SECRET plan":"y"}`,
		"set_attention":     `{"detail":"x","attention":{"mode":"SECRET"}}`,
	} {
		if got := Explain(tool, []byte(args)); got == "" || strings.Contains(got, "SECRET") {
			t.Error("repeated a value or said nothing", got)
		}
	}
}
