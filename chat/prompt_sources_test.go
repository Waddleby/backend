package chat

import (
	"cmp"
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
	"projectDecisions": hidden, "recentCalls": hidden, "recentProjectUpdates": hidden, "replyContext": hidden, "runningWork": hidden, "shortlists": hidden, "workers": hidden,

	"call": "the transcript has its own case, a call that spans the moment",

	"profile": "notes, and a forgotten one is gone", "correctedNotes": "notes", "correctedNotesMissing": "counts notes",
	"wishes": "notes, and a forgotten one is gone",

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

// The parts of what stays, comes from an app or opens a call. A new one could
// carry words of the conversation. Hidden parts are searched as a whole.
var nestedSources = map[string]string{
	"call":                   "mainChat transcript",
	"call opening":           "Caller Name Now Personality Recent",
	"call opening line":      "from mayBeOutdated minutesAgo stillWorking text",
	"commitments":            "alsoWatch blocker checkOnly cue dueAt evidence goal id nextStep notice origin rev source state title topicId trail waitingOn",
	"monitors":               "checked compare detail dueAt endsAt history id reason repeat rev running status taskId threshold title topicId unit value",
	"projectBudget":          "end items people rev start totals",
	"projectWork":            "detail id kind state title topicId",
	"relationships":          "id inactive kind reference rev source title topicId",
	"scenarios":              "changed id impact messageId plan quote rev topicId",
	"schedules":              "cadence checksLeft detail dueAt expiresAt finishedParts id kind managed parts recordId rev running searchQueries sourceLinks stopWhen topicId visitedSites zone",
	"tasks":                  "id main originMessage plan result rev state status title topicId turnId",
	"topics":                 "archived blocker budget completedCount context goal id lastReply limits managedGoal managedPaused memoryVersion milestonesPlanned nextStep pinned referenceMatches rev scenarioMatches status taskCount title",
	"untrustedUpdates":       "at text",
	"untrustedWorkflowDraft": "account detail tool",
	"watches":                "SignalRef main title topicId",
}

func partNames(typ reflect.Type) (names []string) {
	for typ.Kind() == reflect.Slice || typ.Kind() == reflect.Pointer {
		typ = typ.Elem()
	}
	for f := range typ.Fields() {
		if f.IsExported() {
			name, _, _ := strings.Cut(cmp.Or(f.Tag.Get("json"), f.Name), ",")
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names
}

// A new part of a prompt must not join without a decision about forgetting.
func TestPromptSources(t *testing.T) {
	nested := map[string]reflect.Type{"call opening": reflect.TypeFor[CallProfile](), "call opening line": reflect.TypeFor[callLine]()}
	for f := range reflect.TypeFor[promptView]().Fields() {
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		nested[name] = f.Type
	}
	for name, want := range nestedSources {
		if got := strings.Join(partNames(nested[name]), " "); got != want {
			t.Errorf("%s has other parts now: decide what forgetting does to a new one\ngot  %q\nwant %q", name, got, want)
		}
	}
	fields := partNames(reflect.TypeFor[promptView]())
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
