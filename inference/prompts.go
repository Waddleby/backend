package inference

import _ "embed"

// Protocol instructions ship with the agent. Operator skills describe
// procedures, never the permissions or output format of a role.

//go:embed prompts/chat-base.md
var chatBase string

//go:embed prompts/reads.md
var readGuideInstructions string

//go:embed prompts/context.md
var historyGuide string

//go:embed prompts/analysis-base.md
var analysisBase string

//go:embed prompts/assistant.md
var instructions string

//go:embed prompts/connector.md
var connectorInstructions string

//go:embed prompts/monitor.md
var monitorInstructions string

//go:embed prompts/research.md
var researchInstructions string

//go:embed prompts/look-up.md
var lookUpInstructions string

//go:embed prompts/look-up-guide.md
var lookUpGuide string

//go:embed prompts/team-lead.md
var teamLeadInstructions string

//go:embed prompts/team-writer.md
var teamWriterInstructions string

//go:embed prompts/team-check.md
var teamCheckInstructions string

//go:embed prompts/fulfillment.md
var fulfillmentInstructions string

//go:embed prompts/meeting-recap.md
var meetingRecapInstructions string

//go:embed prompts/attachment.md
var attachmentInstructions string

//go:embed prompts/interactive.md
var toolInstructions string

//go:embed prompts/side.md
var sideInstructions string

//go:embed prompts/memory.md
var recallInstructions string

//go:embed prompts/assessment.md
var assessmentInstructions string

//go:embed prompts/danger.md
var dangerInstructions string

//go:embed prompts/screen.md
var screenInstructions string

//go:embed prompts/investigation.md
var investigationInstructions string

//go:embed prompts/dreamer.md
var dreamInstructions string

//go:embed prompts/running.md
var runningGuide string

//go:embed prompts/earlier.md
var earlierInstructions string

//go:embed prompts/preferences.md
var preferencesInstructions string

//go:embed prompts/briefing.md
var briefingInstructions string

//go:embed prompts/investigator.md
var investigatorInstructions string

// ResearchBrowserGuide is for a researcher that can send the browsing agent to a page.
//
//go:embed prompts/research-browser.md
var ResearchBrowserGuide string

//go:embed prompts/browse.md
var BrowseInstructions string

//go:embed prompts/browse-guide.md
var browseGuide string

//go:embed prompts/fact.md
var factInstructions string

//go:embed prompts/setup.md
var setupInstructions string

//go:embed prompts/setup-memory.md
var setupMemoryInstructions string

//go:embed prompts/setup-settings.md
var setupSettingsInstructions string
