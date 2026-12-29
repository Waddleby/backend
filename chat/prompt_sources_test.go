package chat

import (
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"

	"waddleby.local/waddleby/turn"
)

// What forgetting does to each part of a prompt. A part that holds words of the
// conversation is hidden: TestForgettingDatabase plants a fact there, expects
// to see it, and expects it gone. Anything else needs a reason.
const hidden = "hidden"

var promptSources = map[string]string{
	"bookingDates": hidden, "browser": hidden, "documents": hidden, "earlier": hidden, "knowledge": hidden, "pendingQuestions": hidden,
	"projectDecisions": hidden, "recentCalls": hidden, "recentProjectUpdates": hidden, "replyContext": hidden, "shortlists": hidden, "workers": hidden,

	"call": "the transcript has its own case, a call that spans the moment",

	"profile": "notes, and a forgotten one is gone", "correctedNotes": "notes", "correctedNotesMissing": "counts notes",

	"activeWorkflows": "stays by decision", "untrustedWorkflowDraft": "stays by decision", "commitments": "stays by decision", "executingTask": "stays by decision",
	"monitors": "stays by decision", "personalSkills": "stays, the owner confirmed it", "projectBudget": "stays by decision", "projectLimits": "stays by decision",
	"projectWork": "stays by decision", "relationships": "stays by decision", "scenarios": "stays by decision", "schedules": "stays by decision",
	"tasks": "stays by decision", "topics": "stays by decision", "watches": "stays by decision",

	"connectors": "from connected apps", "connectionStatus": "from connected apps", "untrustedProjectReports": "from connected apps", "untrustedUpdates": "from connected apps",

	"assistantName": "a setting", "attention": "a setting", "currentTopic": "a setting", "dayMode": "a setting", "deliveryRules": "a setting", "initiative": "a setting",
	"learningEnabled": "a setting", "now": "a setting", "researchFeedback": "counts only", "timezone": "a setting",
}

var searchSources = map[string]string{
	"calls": hidden, "changes": hidden, "conversation": hidden, "decisions": hidden, "documents": hidden, "timeline": hidden,

	"alerts": "same view and boundary as decisions", "outcomes": "same view and boundary as decisions", "recommendations": "same view and boundary as decisions",
	"records": "same view and boundary as documents", "research": "same view and boundary as documents", "pictures": "same view as calls",
	"images": "checks the boundary of its message", "people": "checks the boundary of its topic", "open": "only opens what a search returned",
	"briefs": "stays by decision", "topics": "stays by decision",
}

// A new part of a prompt must not join without a decision about forgetting.
func TestPromptSources(t *testing.T) {
	var fields []string
	for f := range reflect.TypeFor[promptView]().Fields() {
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		fields = append(fields, name)
	}
	for name, got := range map[string][]string{"prompt": fields, "search": slices.Collect(maps.Keys(turn.ContextKinds))} {
		want := slices.Sorted(maps.Keys(map[string]map[string]string{"prompt": promptSources, "search": searchSources}[name]))
		slices.Sort(got)
		for _, part := range got {
			if !slices.Contains(want, part) {
				t.Errorf("%s has the new part %q: decide what forgetting does to it", name, part)
			}
		}
		for _, part := range want {
			if !slices.Contains(got, part) {
				t.Errorf("%s has no part %q any more", name, part)
			}
		}
	}
}

func hiddenParts(sources map[string]string) (parts []string) {
	for part, rule := range sources {
		if rule == hidden {
			parts = append(parts, part)
		}
	}
	return parts
}
