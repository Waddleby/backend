// Package agenttools defines the only proposals the model can return.
// It has no database, network, execution, or approval capability.
package agenttools

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const Limit = 6

// Adjustment identifies earlier work whose assumptions no longer hold.
// An empty brief leaves the work for review.
type Adjustment struct {
	ID    string `json:"id"`
	Brief string `json:"brief,omitempty"`
}
type Proposal struct {
	// Confirm holds a public search until the owner has read its brief. The
	// agent process sets it. A model can only make a call stricter with it.
	Confirm        bool           `json:"confirm,omitzero"`
	Scope          string         `json:"scope,omitempty"`
	Attention      *AttentionEdit `json:"attention,omitzero"`
	Area           string         `json:"area,omitempty"`
	Responsibility string         `json:"responsibility,omitempty"`
	Brief          *Brief         `json:"brief,omitzero"`
	Panel          *Panel         `json:"panel,omitzero"`
	Input          string         `json:"input,omitempty"`
	Choices        []string       `json:"choices,omitempty"`
	Multiple       *bool          `json:"multiple,omitzero"`
	NetChange      string         `json:"netChange,omitempty"`
	FollowUp       string         `json:"followUp,omitempty"`
	Record         *Record        `json:"record,omitempty"`
	Alternative    *Scenario      `json:"alternative,omitempty"`
	Budget         *CostUpdate    `json:"budget,omitempty"`
	Limits         *Constraints   `json:"constraints,omitempty"`
	List           *Comparison    `json:"list,omitempty"`
	Compare        string         `json:"compare,omitempty"`
	Unit           string         `json:"unit,omitempty"`
	Threshold      string         `json:"threshold,omitempty"`
	Frequency      string         `json:"frequency,omitempty"`
	TaskID         string         `json:"taskId,omitempty"`
	Adjustments    []Adjustment   `json:"adjustments,omitempty"`
	Step           string         `json:"step,omitempty"`
	After          []string       `json:"after,omitempty"`
	Routine        `json:",inline"`
	Relation       string   `json:"relation,omitempty"`
	Refs           []string `json:"refs,omitempty"`
	Section        string   `json:"section,omitempty"`
	Parts          []string `json:"parts,omitempty"`
	Goal           string   `json:"goal,omitempty"`
	Next           string   `json:"nextStep,omitempty"`
	Blocker        string   `json:"blocker,omitempty"`
	Conditions     []string `json:"conditions,omitempty"`
	Hold           string   `json:"hold,omitempty"`
	Cooldown       string   `json:"cooldown,omitempty"`
	Reference      string   `json:"reference,omitempty"`
	StopWhen       string   `json:"stopWhen,omitempty"`
	Operation      string   `json:"operation,omitempty"`
	Source         string   `json:"source,omitempty"`
	Confirmed      string   `json:"confirmed,omitempty"`
	Calendar       string   `json:"calendar,omitempty"`
	Background     string   `json:"background,omitempty"`
	At             string   `json:"at,omitempty"`
	Cadence        string   `json:"cadence,omitempty"`
	AlsoWatch      string   `json:"alsoWatch,omitempty"`
	Integration    string   `json:"integration,omitempty"`
	Destination    string   `json:"destination,omitempty"`
	Tool           string   `json:"tool"`
	Title          string   `json:"title,omitempty"`
	Status         string   `json:"status,omitempty"`
	Target         string   `json:"target,omitempty"`
	Detail         string   `json:"detail,omitempty"`
	State          string   `json:"state,omitempty"`
	Tasks          []string `json:"tasks,omitempty"`
}

type definition struct {
	name, description  string
	required, optional []string
}

const (
	TopicUpdate = "Use the exact listed topic UUID as target. Set title, status, goal, nextStep or blocker (100 characters each at most), or state archived. Use - to clear a completed nextStep or resolved blocker."
	TaskUpdate  = "Use the exact listed open task UUID as target. Set a single-line title or status (240 characters each at most), or set state to done."
)

var definitions = []definition{
	{"hint_dreamer", "Flag this topic turn for the next private learning review when the owner corrects a mistake or reports a useful outcome. Quote an exact phrase from the owner in detail. Does not save a memory, change permissions or start work.", []string{"detail"}, nil},
	{"propose_workflow", "Draft a reviewable sequence of 2–6 connector actions. Call list_mcp_tools first. detail is a JSON array string of {account,tool,detail}, using exact account/tool IDs and brief instructions. Use the current project, a listed project target, or first create_topic in Main Chat. This never runs an action.", []string{"detail"}, []string{"target"}},
	{"propose_skill", "Only for a repeated multi-step procedure requested again now. Give a short title, a verbatim phrase from an earlier owner request in reference, and a portable one-line detail covering when to use, steps and when to skip. No personal facts, permission or automation.", []string{"title", "reference", "detail"}, nil},
	{"capture_record", "File one sourced item. Quote this file or owner message verbatim. Use a short kind, literal title and reference, cumulative decimal amounts and only exact fact values. Omit unknown fields. Use existing IDs only for verified links. Put an unresolved conflict in record.question, never in facts.", []string{"record"}, []string{"target"}},
	{"compare_plan", "Save an explicitly requested project alternative. Answer quick what-ifs directly. Replace estimated lines by exact title, never paid costs. Include all savings and extras. For priced changes give netChange as signed group difference by currency, e.g. CHF -30 or CHF 15, EUR -2. Use 0 for no difference. Omit for dates only or one missing public rate. Never include private details in its brief. Only link an open decision task.", []string{"alternative"}, []string{"target", "taskId", "netChange"}},
	{"record_costs", "Set party size and/or track owner-stated project expenses. Detail is an exact excerpt from this message. Use a stable title per expense and its unit price. Quantity is units per person for scope person, units for the whole group for shared. Use actual for paid, committed for booked, selected for chosen and estimated for expected. This only records costs.", []string{"budget", "detail"}, []string{"target"}},
	{"set_constraints", "Record new or changed project limits the owner stated. Detail must be an exact short excerpt from this turn. Supply budget as decimal string with ISO currency and basis. Dates must be a complete ISO start and end. Omit unchanged fields. Target an existing topic UUID or omit for this topic or one new linked topic.", []string{"constraints", "detail"}, []string{"target"}},
	{"save_shortlist", "Save the owner's options here with exact names, short tradeoffs and unknown availability. Prices need a quote with amount and currency. Set taskId only for an open decision in this topic that choosing fully resolves. Omit it for blocked, automatic or execution tasks. Never choose or book.", []string{"list"}, []string{"taskId"}},
	{"monitor_topic", "Watch a public question over time only on an owner's monitoring request. Use a short title, self-contained public research detail with comparable criteria, and compare. Numeric conditions require a decimal string threshold and exact unit such as CHF. Optional target is a visible topic, taskId a task there, at an end date or duration (default 30d). Default once for thresholds and availability, repeat for changed. Auto cadence, read-only.", []string{"title", "detail", "compare"}, []string{"unit", "threshold", "frequency", "taskId", "at", "target"}},
	{"manage_monitor", "Pause, resume, or stop an existing public monitor at the owner's request. Use the listed monitor ID.", []string{"target", "state"}, nil},
	{"replan_topic", "Record a material owner decision or correction in an existing topic. Use target topic UUID, title for a stable decision label, detail for a short shareable fact. In adjustments list affected projectWork IDs in that topic. Inside the topic only, reference may quote an explicit owner reason verbatim. A replacement brief refreshes the affected result. Omit it to flag stale work for review. For research use only public constraints. Links the topic automatically.", []string{"target", "title", "detail"}, []string{"adjustments", "status", "nextStep", "blocker", "reference"}},
	{"plan_task", "Plan one task with explicit prerequisites. Target a listed task UUID OR use the exact title of a task created this turn. After takes listed task/commitment UUIDs or unique exact titles from create_task, create_topic or track_commitment in this turn. Step manual waits for the owner. Prepare runs a read-only topic analysis, research searches a public brief. Automatic steps require after or a trigger plus self-contained detail. For one future trigger set integration and destination to the monitor/watch ID or exact new title, or an exact listed work resource ID. Optional at is the deadline.", []string{"step"}, []string{"target", "title", "after", "detail", "at", "integration", "destination"}},
	{"set_attention", "Quote the owner in detail. For an explicit correction to today only, use mode today with area work, busy, off, travel, vacation or auto (undo). Use work_briefs for routine work updates at morning and lunch with important exceptions, personal for deferral until after work, work to hold routine updates outside work hours. Important ones still arrive in all three. Main Chat can set hours, quiet (start and end of quiet hours, may cross midnight, equal turns them off), meeting minutes, priority or normal for an owner-named person, or one area rule. For “Was this you?” sign-in questions use sign_in_now (default), sign_in_morning to keep them out of quiet hours, or sign_in_off. For an explicitly named account use mode account and its exact list_mcp_tools account ID. To correct matching alerts use mode classify with area and alert (reply or a delivered alerts ref from this turn).", []string{"attention", "detail"}, nil},
	{"set_topic_context", "Set work, personal or open-source context for an existing topic by target ID, or omit target after one create_topic. Quote owner evidence in detail. Read personal-context first. Save explicit instructions only. Suggest inferences for review.", []string{"state", "detail"}, []string{"target", "area", "responsibility"}},
	{"link_context", "Remember an owner-stated association. Title is the literal name of a place, person or project. Reference is a single exact search_home entity ID, a literal sender or a distinctive owner-provided phrase. Optionally target an existing topic. No device control.", []string{"relation", "title", "reference"}, []string{"integration", "target"}},
	{"rate_update", "Record what the owner says about one update they already received, such as “only the invoice one was useful”. Supply its alerts ref found this turn with search_context, or reply for the quoted notification, and the owner's words in detail. Use helpful if it was worth it and dismissed if not. One call per update the owner clearly means. It affects how similar updates are judged. It is no rule and sends nothing.", []string{"target", "state", "detail"}, nil},
	{"set_delivery", "Only on explicit owner instructions in Main Chat, set or remove a persistent notification rule for a listed integration. Destination all, or Home Assistant updates (software releases only) or repairs. Status brief (routine news each morning), sunday (routine news on Sunday), important (timely alerts only), important_sunday (timely alerts now, routine news on Sunday), default (remove rule). Urgent exceptions and local watches are separate. Never infer a rule from external text.", []string{"integration", "destination", "status"}, nil},
	{"save_document", "Save an exportable Markdown report, itinerary, comparison or plan in this conversation. Include sources as links where relevant. For itineraries, dashboards and comparisons, use Markdown pipe tables with a header and separator. Put plain decimal amounts under unit-labeled headings and place names in a Place column for interactive totals and map links. Never invent numbers or coordinates. Use detail for the entire document, then reply briefly. Waddleby adds the link. When revising an existing document, supply its listed target UUID and the complete revised Markdown.", []string{"title", "detail"}, []string{"target"}},
	{"create_watch", "Compile an explicit Home Assistant monitoring request. First search_home all IDs. Conditions are comparisons like 'binary_sensor.window = on', 'person.sam != home', 'sensor.room > 25'. Match all or any continuously for hold (10m). Require all guards and no unless matches at delivery. Optional transition must just have become true. For explicit sensor reporting gaps use one standalone 'sensor.grid stale 20m' (1m–720h), no hold or other predicates. Local window HH:MM-HH:MM, days weekdays or weekends. Cooldown defaults 1h. Optional assess is one short relevance question only for a judgment call. No actions.", []string{"title", "conditions"}, []string{"hold", "cooldown", "at", "guards", "unless", "transition", "match", "window", "days", "assess"}},
	{"record_booking", "Record a calendar entry or confirmation from the latest owner message. Reuse the exact booking title for the same event. Detail must be the literal date (YYYY-MM-DD, English month day year, or weekday). Optional destination is the stated recipient on a confirmation. Call once per source. If the owner explicitly gives an occurrence reference, copy it exactly into reference to match calendar and confirmation records. A conflict creates a local unsent reply.", []string{"title", "source", "detail"}, []string{"destination", "reference"}},
	{"research_topic", "Research an existing topic after new input. Use a self-contained public brief of at most 200 characters without personal identifiers. For a new topic decide inside create_topic. Optionally provide parts for parallel public research. Set taskId to a visible, same-topic decision task only if choosing an option fully completes that task. Never link booking, payment or execution.", []string{"detail"}, []string{"target", "parts", "taskId"}},
	{"track_commitment", "Track a concrete promise automatically. Use title for the outcome, status owner for our user or other for someone whose reply is due. Give at only for a stated deadline. Omit at for a two-day check-in. Use optional target topic. Include goal for proof required, status for who owes the next step, blocker and nextStep when known. Watch a connected source only with integration and a distinctive exact reference. Only when the owner names both services and that reference, add alsoWatch for the second service and require goal.", []string{"title"}, []string{"at", "integration", "alsoWatch", "reference", "target", "goal", "blocker", "nextStep", "status"}},
	{"revise_commitment", "Update existing unresolved work. Quote the owner's change in detail. Set the responsible party and nextStep. Give the current blocker or omit to clear it.", []string{"target", "detail", "status", "nextStep"}, []string{"blocker"}},
	{"resolve_commitment", "Only after the owner confirms completion or cancellation. Quote the exact confirmation in detail. A request, promise or acknowledgment is insufficient.", []string{"target", "state", "detail"}, nil},
	{"schedule_reminder", "Post detail verbatim once at the requested time. No AI call. Optional target is a listed topic UUID.", []string{"detail", "at"}, []string{"target"}},
	{"schedule_followup", "Continue once at a future time. Give a self-contained instruction in detail. For an autonomous Proactive check only, include stopWhen with a concrete completion or cancellation condition. Maximum three checks within seven days. Optional target is a listed topic UUID.", []string{"detail", "at"}, []string{"target", "stopWhen"}},
	{"schedule_recurring_task", "Run a self-contained AI task daily or weekly, beginning at the specified time. Optional target is a listed topic UUID.", []string{"detail", "at", "cadence"}, []string{"target"}},
	{"list_schedules", "List active schedules visible in this conversation.", []string{}, nil},
	{"update_schedule", "Change the time or detail of a listed schedule by schedule UUID. Cadence stays the same.", []string{"target"}, []string{"at", "detail"}},
	{"cancel_schedule", "Cancel one listed schedule by schedule UUID.", []string{"target"}, nil},
	{"create_topic", "Create a project with up to five task titles. Use research for a safe public check, with a brief of at most 200 characters in detail. You may also call ask_feedback once in that new topic. For background ask, put one question in detail with optional choices and multiple. For none omit detail. Omit unused fields. Waddleby adds the link.", []string{"title", "background"}, []string{"status", "tasks", "parts", "detail", "at", "goal", "nextStep", "blocker", "taskId", "choices", "multiple"}},
	{"update_topic", TopicUpdate, []string{"target"}, []string{"title", "status", "state", "goal", "nextStep", "blocker"}},
	{"create_task", "Add an open task. The title names what to achieve, never a finished outcome. Give goal as the visible result that means it is done, when the owner made that clear. Target an existing topic UUID or omit for the current conversation.", []string{"title"}, []string{"target", "goal"}},
	{"update_task", TaskUpdate, []string{"target"}, []string{"title", "status", "state"}},
	{"route_topic", "Hand a clear request from Main Chat to one existing topic. Its speaker receives the latest owner message and performs the work there. Use the listed topic ID. Optional detail must be a verbatim excerpt when only part belongs. Use alone. Skip ambiguous matches, private asides and general preferences.", []string{"target"}, []string{"detail"}},
	{"forward_topic", "Record one new project fact from Main Chat as a short note in an existing topic. Supply the listed topic UUID and a standalone summary in detail. Automatically links that topic. Does not start research.", []string{"target", "detail"}, nil},
	{"prioritize_today", "Move a task from read_today for today only. Use an allowed status and quote the owner's request in detail. Never change a deadline, schedule, approval or task state.", []string{"target", "status", "detail"}, nil},
	{"link_topic", "Attach a native link to an existing topic using its listed UUID. Prefer this over duplicating an existing topic.", []string{"target"}, nil},
	{"run_task", "Start one listed open task by UUID when the owner wants its work done now. Only from a conversation, never during a task run. Give goal as the visible result that means it is done, unless the task already has one.", []string{"target"}, []string{"goal"}},
	{"settle_task", "End this task run, once, with your final reply. status is one plain sentence for the task list about where it stands, without repeating the title. State done only if the reply or a saved document contains the result. When the task says what done means, copy into reference the exact words of your reply that show it. State wait to look again at a time that makes sense for this task. State continue for more work now. State blocked if only the owner or someone else can move it on, and say what is missing in status. For wait and continue put what you know and what remains in detail. Skip this call when you ask the owner a question.", []string{"state", "status"}, []string{"reference", "detail", "at"}},
	{"record_answer", "Resolve a pendingQuestions ID only when the latest owner message clearly answers it in full. Uses the entire original text. Never infer from an aside, ambiguity, a question or a permission. If delegated acknowledge briefly, the original task resumes.", []string{"target"}, nil},
	{"manage_brief", "Schedule or change a recurring named digest here. Read the briefs skill. Use title, sections, window. Scheduled triggers need local at and days. Change or meeting triggers omit both. Changes require id and rev from search_context kind briefs.", []string{"brief"}, nil},
	{"present", "Attach one native view to your reply. Comparison and timeline rows need detail. Chart and budget rows need value, budget unit is a currency code. Use only verified coordinates for a map. Keep the key conclusion in text.", []string{"panel"}, nil},
	{"show_card", "Show one result of this turn as a card in your reply. A result that has a card ends with a line such as View: card-1. Use that name as target. Show it if the owner asked about the thing itself, such as the weather, a route, where something is, connections or one coding thread. Skip it if the result only helped you answer something else. The card has the details, so give the takeaway in a sentence or two.", []string{"target"}, nil},
	{"ask_feedback", "Ask one decision that needs a trackable response. Use natural chat for exploratory follow-ups. Offer 2–6 short choices for concrete alternatives. Use multiple only when several can apply. For a date use input=date alone, or input=checklist with choices. Never request authorization here.", []string{"detail"}, []string{"choices", "multiple", "input"}},
	{"connector_write", "Propose an exact external write for owner review. Use the listed integration, operation and destination. For create_comment require writable=true on the exact resource. Missing or false means read-only. Skip the call and explain. Never substitute another destination. Use full text in detail, no title. Google uses title for the subject. For a requested reply or correction, include goal (expected result) and followUp (unsent check-in text after 48h). Skip both for one-way actions. Each send needs approval.", []string{"integration", "operation", "destination", "detail"}, []string{"title", "goal", "followUp"}},
	{"ask_permission", "Only for an external integration action. Name the external service and destination and give the exact proposed action in detail. Records one decision only. Never use for Waddleby workspace actions.", []string{"integration", "destination", "detail"}, nil},
	{"start_worker", "One private investigation. Put its objective in detail. At delays the start. Omit unused fields. Title accepts only verbatim owner words, never a name. Only grant opened refs or a permitted memory section. Goal is a nonpersonal event label.", []string{"detail"}, []string{"title", "refs", "goal", "section", "at"}},
	{"review_together", "Start 2–4 private reviews in the current conversation. From Main Chat, use route_topic alone for an existing project's reviews. Give each part one distinct question (one line, max 240 characters). Keep detail to one line under 1024 characters. Summarize only shared facts, the decision and when to interrupt. Do not copy the plan. One report returns after all finish. Optional at sets the earliest report time, e.g. 5m. No external actions.", []string{"detail", "parts"}, []string{"at"}},
	{"message_worker", "Steer a private worker in this conversation with a specific correction or follow-up. Target its listed id. Optional at schedules an idle worker before expiry. New evidence can wake it sooner.", []string{"target", "detail"}, []string{"at"}},
	{"cancel_worker", "Cancel an existing private worker and its descendants. Target its listed id.", []string{"target"}, nil},
	{"save_memory", "Save one eligible change with all conditions. In Main Chat omit scope and make one call per preference, worded as detail describes. For an area note use area, a subject section (general for naming) and the exact fact without the save request. From a topic use scope global for explicitly global profile changes with exact owner wording. For a standalone standing preference from a topic use global and the entire message verbatim with its subject (travel for transport, lodging for stays, even with cost exceptions). In a mixed message save each project decision first in project without scope. Propose each eligible standing clause verbatim in global core for review. A standing clause containing digits is ineligible from a topic. Mention its full condition in the reply only. Never truncate it or save it locally as a decision. First ask how long each part stays true. Save what still holds next year without today's context. Leave out remarks about particular messages, updates or answers, such as which of today's were useful. They are feedback, so use rate_update for received updates, or just acknowledge them. Skip uncertain saves, secrets and permissions. Set at when the owner says how long something holds. When the owner corrects the days they are away in Main Chat, save that in delivery with at on the last day away. Today-only settings and the calendar do not carry it. Never say a later day is covered without saving it. When the owner changes a fact, first find and open the saved note it makes untrue, then pass its ref as target. Compatible facts need no target.", []string{"detail", "section"}, []string{"area", "scope", "at", "target"}},
}

// The agent must choose a next step even when the best decision is to wait.
func TopicChoices(initiative string) []string {
	choices := []string{"none", "ask"}
	if initiative == "Balanced" || initiative == "Proactive" {
		choices = append(choices, "research")
	}
	if initiative == "Proactive" {
		choices = append(choices, "followup")
	}
	return choices
}

// Spec holds one serialized function definition. The bytes stay private,
// so filtering a turn's list cannot change any other caller's schemas.
type Spec struct {
	Name string
	wire jsontext.Value
}

func (s Spec) MarshalJSONTo(enc *jsontext.Encoder) error { return enc.WriteValue(s.wire) }

var catalog = map[string][]Spec{
	"Quiet":     buildSpecs("Quiet", false),
	"Balanced":  buildSpecs("Balanced", false),
	"Proactive": buildSpecs("Proactive", false),
}

func Specs(initiative string) []Spec {
	specs := catalog[initiative]
	if specs == nil {
		specs = catalog["Quiet"]
	}
	return slices.Clone(specs)
}

func choices(tool, key, initiative string) []string {
	if tool == "set_topic_context" {
		switch key {
		case "state":
			return []string{"suggest", "save", "clear"}
		case "area":
			return nil
		case "responsibility":
			return responsibilities
		}
	}
	if key == "compare" {
		return []string{"below", "at_most", "above", "at_least", "available", "changed"}
	}
	if key == "frequency" {
		return []string{"once", "repeat"}
	}
	if tool == "manage_monitor" && key == "state" {
		return []string{"pause", "resume", "stop"}
	}
	if key == "step" {
		if initiative == "Quiet" {
			return []string{"manual"}
		}
		return []string{"manual", "prepare", "research"}
	}
	if key == "match" {
		return []string{"any", "all"}
	}
	if key == "days" {
		return []string{"weekdays", "weekends", "daily"}
	}
	if tool == "save_memory" && key == "scope" {
		return []string{"global"}
	}
	if tool == "save_memory" && key == "section" {
		return slices.Concat(profileSections, memorySubjects, []string{"delivery", "project"})
	}
	if tool == "start_worker" && key == "section" {
		// Never delegate a whole notebook or the general catch-all.
		return []string{"topic:travel", "topic:lodging", "topic:agenda", "topic:project", "topic:work", "topic:home",
			"global:travel", "global:lodging", "global:agenda", "global:work", "global:home"}
	}
	if (tool == "track_commitment" || tool == "revise_commitment") && key == "status" {
		return []string{"owner", "pip", "other"}
	}
	if tool == "settle_task" && key == "state" {
		return []string{"done", "wait", "continue", "blocked"}
	}
	if tool == "resolve_commitment" && key == "state" {
		return []string{"done", "cancelled"}
	}
	if tool == "plan_task" && key == "integration" {
		return []string{"monitor", "homeassistant", "github", "linear", "notion"}
	}
	if tool == "link_context" && key == "relation" {
		return []string{"person", "place", "project"}
	}
	if tool == "track_commitment" && key == "alsoWatch" {
		return []string{"google", "github", "linear", "notion"}
	}
	if (tool == "track_commitment" || tool == "link_context") && key == "integration" {
		return []string{"google", "github", "notion", "linear", "homeassistant"}
	}
	if tool == "prioritize_today" && key == "status" {
		return []string{"first", "later", "normal", "undo"}
	}
	if tool == "set_delivery" {
		switch key {
		case "destination":
			return []string{"all", "updates", "repairs"}
		case "status":
			return []string{"brief", "sunday", "important", "important_sunday", "default"}
		}
	}
	switch key {
	case "source":
		return []string{"calendar", "confirmation"}
	case "background":
		return TopicChoices(initiative)
	case "cadence":
		return []string{"daily", "weekly"}
	case "state":
		if tool == "update_topic" {
			return []string{"archived"}
		}
		if tool == "rate_update" {
			return []string{"helpful", "dismissed"}
		}
		return []string{"done"}
	}
	return nil
}

const taskLimit = 5
const taskTitleLimit = 240

// Keep common entry points and review boundaries visible. The provider can
// load the remaining schemas on demand. This never changes the allowlist.
func deferSchema(name string) bool {
	switch name {
	case "settle_task", "save_memory", "route_topic", "review_together", "ask_feedback", "connector_write", "create_topic", "create_task", "schedule_reminder", "record_booking", "save_shortlist", "set_constraints":
		return false
	}
	return true
}

// Attachments always get the record schema up front. Other turns can
// discover it on demand without paying for its fields on every message.
var fileSpecs = buildSpecs("Quiet", true)

func FileSpecs() []Spec { return slices.Clone(fileSpecs) }

func buildSpecs(initiative string, file bool) []Spec {
	specs := make([]Spec, 0, len(definitions))
	for _, d := range definitions {
		if file && !FileTool(d.name) {
			continue
		}
		props := map[string]any{}
		for _, key := range slices.Concat(d.required, d.optional) {
			field := map[string]any{"type": "string", "minLength": 1, "maxLength": maxLength(d.name, key)}
			if enum := choices(d.name, key, initiative); enum != nil {
				field["enum"] = enum
			}
			switch key {
			case "target":
				if d.name == "save_memory" {
					field["description"], field["pattern"] = "Ref of the one opened note in this notebook that is no longer true. It stops being used and stays available for review.", uuid.String()
				}
			case "detail":
				if d.name == "save_memory" {
					field["description"] = "In a topic or for an area note copy the owner's exact words. Otherwise in Main Chat never paste a casual message. Rewrite it as a clean sentence that still makes sense months later, in the owner's language and first person, keeping every lasting condition, exception and number and naming no single message or update. “check the train app yourself and nothing before 9 pls” becomes “Look up train times instead of asking me.” in conventions and “I don't take trains before 9.” in travel. Keep a sentence that is already clean as it is."
				}
			case "section":
				if d.name == "save_memory" {
					field["description"] = "In Main Chat use delivery for when to interrupt the owner and what can wait. For profile review use communication for how replies or drafts read, including greetings, tone, structure and initiative. Keep audience limits. Use conventions for how work is done, such as verifying sources before writing or looking something up instead of asking. Use identity for your role, about for owner background and core for durable facts."
				}
			case "attention":
				field = attentionSchema()
			case "brief":
				field = briefSchema()
			case "panel":
				field = panelSchema()
			case "input":
				field = map[string]any{"type": "string", "enum": []string{"date", "checklist"}}
			case "choices":
				field = map[string]any{"type": "array", "minItems": 2, "maxItems": 6, "uniqueItems": true, "items": map[string]any{"type": "string", "minLength": 1, "maxLength": 80}}
			case "multiple":
				field = map[string]any{"type": "boolean"}
			case "at":
				if d.name == "save_memory" {
					field["description"], field["pattern"] = "Last local date the fact is true, YYYY-MM-DD. Omit for a lasting fact.", `^\d{4}-\d{2}-\d{2}$`
					break
				}
				field["description"] = "Future RFC3339 timestamp with UTC offset, or a relative duration like 30s, 10m or 2h."
			case "record":
				field = recordSchema()
			case "alternative":
				field = scenarioSchema()
			case "budget":
				field = costUpdateSchema()
			case "constraints":
				field = constraintSchema()
			case "list":
				field = comparisonSchema()
			case "adjustments":
				field = map[string]any{"type": "array", "minItems": 1, "maxItems": 8, "items": map[string]any{"type": "object", "additionalProperties": false, "required": []string{"id"}, "properties": map[string]any{"id": map[string]any{"type": "string", "pattern": uuid.String()}, "brief": map[string]any{"type": "string", "minLength": 1, "maxLength": 240}}}}
			case "after":
				field = map[string]any{"type": "array", "minItems": 1, "maxItems": 12, "uniqueItems": true, "items": map[string]any{"type": "string", "minLength": 1, "maxLength": 240}}
			case "conditions", "guards", "unless":
				field = map[string]any{"type": "array", "minItems": 1, "maxItems": 8, "items": map[string]any{"type": "string", "maxLength": 240}}
			case "refs":
				field = map[string]any{"type": "array", "minItems": 1, "maxItems": 3, "uniqueItems": true, "items": map[string]any{"type": "string", "pattern": uuid.String()}}
			case "parts":
				field = map[string]any{"type": "array", "minItems": 2, "maxItems": 4, "items": map[string]any{"type": "string", "minLength": 1, "maxLength": 240}}
			case "tasks":
				field = map[string]any{"type": "array", "maxItems": taskLimit, "items": map[string]any{"type": "string", "minLength": 1, "maxLength": taskTitleLimit}}
			}
			props[key] = field
		}
		// Keep the accepted combinations visible together. These optional
		// fields have no valid value when their background mode is off.
		if d.name == "create_topic" {
			modes := TopicChoices(initiative)
			if slices.Contains(modes, "research") {
				d.description += " For research give one public brief in detail (one line, max 240 characters). Only for a matching decision, copy its exact title from tasks into taskId."
			} else {
				delete(props, "parts")
				delete(props, "taskId")
			}
			if slices.Contains(modes, "followup") {
				d.description += " For followup supply detail and at."
			} else {
				delete(props, "at")
			}
		}
		raw, err := json.Marshal(map[string]any{
			"type": "function", "deferLoading": deferSchema(d.name) && (!file || d.name != "capture_record"), "name": d.name, "description": d.description,
			"inputSchema": map[string]any{
				"type": "object", "properties": props, "required": d.required, "additionalProperties": false,
			},
		}, json.Deterministic(true))
		if err != nil {
			panic(err) // Only static built-in definitions reach here.
		}
		specs = append(specs, Spec{d.name, raw})
	}
	return specs
}

func maxLength(name, key string) int {
	if name == "propose_skill" && key == "title" {
		return 80
	}
	if key == "taskId" {
		if name == "create_topic" {
			return taskTitleLimit
		}
		return 36
	}
	if key == "unit" {
		return 12
	}
	if key == "threshold" {
		return 16
	}
	if (name == "replan_topic" || name == "monitor_topic") && key == "detail" {
		return 240
	}
	if name == "record_booking" && key == "title" {
		return 100
	}
	if name == "propose_workflow" && key == "detail" {
		return 4096
	}
	if name == "save_document" && key == "detail" {
		return 16000
	}
	if name == "record_booking" && key == "detail" {
		return 40
	}
	if name == "connector_write" && key == "followUp" {
		return 720
	}
	if name == "connector_write" && key == "detail" {
		return 4096
	}
	if name == "settle_task" && key == "status" {
		return 160
	}
	if key == "reference" {
		return 160
	}
	if key == "stopWhen" {
		return 240
	}
	if key == "operation" {
		return 32
	}
	if key == "integration" {
		return 64
	}
	if key == "netChange" {
		return 1024
	}
	if key == "destination" {
		return 240
	}
	if key == "target" {
		return 36
	}
	if key == "detail" && (name == "plan_task" || name == "create_topic" || name == "forward_topic" || name == "research_topic" || strings.Contains(name, "schedule")) {
		return 240
	}
	if key == "detail" {
		return 1024
	}
	if strings.HasSuffix(name, "_topic") {
		return 100
	}
	return 240
}

var uuid = regexp.MustCompile("^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$")

func Text(s string, n int) bool {
	return utf8.ValidString(s) && strings.TrimSpace(s) != "" && strings.IndexFunc(s, unicode.IsControl) < 0 && utf8.RuneCountInString(s) <= n
}

var errInvalid = errors.New("invalid proposal")

// Optional arguments may be omitted. If present, they must match the
// advertised types. A regular struct decode silently zeroes nulls.
var argumentTypes = json.WithUnmarshalers(json.JoinUnmarshalers(
	json.UnmarshalFromFunc(func(dec *jsontext.Decoder, dst *string) error {
		token, err := dec.ReadToken()
		if err != nil {
			return err
		}
		if token.Kind() != '"' || token.String() == "" {
			return errInvalid
		}
		*dst = token.String()
		return nil
	}),
	json.UnmarshalFunc(func(raw []byte, dst *[]Adjustment) error {
		if raw[0] != '[' {
			return errInvalid
		}
		return json.Unmarshal(raw, dst, json.RejectUnknownMembers(true))
	}),
	json.UnmarshalFunc(func(raw []byte, dst *[]string) error {
		if raw[0] != '[' {
			return errInvalid
		}
		return json.Unmarshal(raw, dst)
	}),
))

func Parse(name string, raw []byte) (Proposal, error) {
	var p Proposal
	if len(raw) == 0 || raw[0] != '{' || json.Unmarshal(raw, &p, json.RejectUnknownMembers(true), argumentTypes) != nil || p.Tool != "" {
		return Proposal{}, errInvalid
	}
	p.Tool = name
	if !p.Valid() {
		return Proposal{}, errInvalid
	}
	return p, nil
}

// ScheduleTime resolves relative times only when called, so a short timer
// starts when the schedule commits, even after a long inference turn.
func ScheduleTime(at string, now time.Time) (time.Time, bool) {
	if d, err := time.ParseDuration(at); err == nil {
		return now.Add(d).Add(time.Second - time.Nanosecond).Truncate(time.Second), d >= time.Second && d <= 366*24*time.Hour
	}
	t, err := time.Parse(time.RFC3339, at)
	return t.Truncate(time.Second), err == nil && t.Year() >= 2000 && t.Year() <= 9999
}

func CommitmentTime(at string, now time.Time) (time.Time, bool) {
	if at == "" {
		return now.AddDate(0, 0, 2).Truncate(time.Second), true
	}
	return ScheduleTime(at, now)
}

// A reply has room for one view.
func (p Proposal) showsPanel() bool { return p.Tool == "present" || p.Tool == "show_card" }

func (p Proposal) Valid() bool {
	if p.Tool == "connector_write" {
		p.Integration = Provider(p.Integration)
	}
	if p.Input != "" {
		date := p.Input == "date" && p.Choices == nil
		checklist := p.Input == "checklist" && len(p.Choices) > 0 && (p.Multiple == nil || *p.Multiple)
		if p.Tool != "ask_feedback" || !date && !checklist {
			return false
		}
	}
	if p.Choices != nil || p.Multiple != nil {
		allowsChoices := p.Tool == "ask_feedback" || p.Tool == "create_topic" && p.Background == "ask"
		if !allowsChoices || len(p.Choices) < 2 || len(p.Choices) > 6 {
			return false
		}
		for i, choice := range p.Choices {
			if !Text(choice, 80) || choice != strings.TrimSpace(choice) || strings.ContainsAny(choice, "\u2028\u2029") {
				return false
			}
			if slices.ContainsFunc(p.Choices[:i], func(previous string) bool { return strings.EqualFold(previous, choice) }) {
				return false
			}
		}
	}
	search := p.Tool == "research_topic" || p.Tool == "create_topic" && p.Background == "research"
	if p.Confirm && !search || search && (!PublicBrief(p.Detail) || slices.ContainsFunc(p.Parts, func(part string) bool { return !PublicBrief(part) })) {
		return false
	}
	if p.Tool == "propose_workflow" && len(WorkflowPlan(p.Detail)) == 0 {
		return false
	}
	if p.Tool == "propose_skill" && (!Text(p.Title, 80) || len(strings.Fields(p.Reference)) < 2 || strings.TrimSpace(p.Title) != p.Title) {
		return false
	}
	if p.Tool == "link_context" && (!Text(p.Title, 100) || utf8.RuneCountInString(strings.TrimSpace(p.Reference)) < 3 || strings.TrimSpace(p.Title) != p.Title || strings.TrimSpace(p.Reference) != p.Reference || p.Integration == "homeassistant" && WatchEntity(p.Reference+" = on") != p.Reference) {
		return false
	}
	if p.Tool == "set_delivery" && p.Integration != "homeassistant" && p.Destination != "all" {
		return false
	}
	if p.Tool == "connector_write" && (p.FollowUp != "" || p.Goal != "") {
		email := p.Integration == "google" && p.Operation == "create_email"
		comment := p.Operation == "create_comment" && slices.Contains([]string{"github", "linear", "notion"}, p.Integration)
		n := utf8.RuneCountInString(p.Destination)
		if !email && !comment || p.Goal == "" || p.FollowUp == "" || n < 3 || n > 160 || strings.ContainsAny(p.Goal, "\r\n") {
			return false
		}
	}
	if p.Tool == "connector_write" && p.Integration == "google" && !p.googleAction() {
		return false
	}
	if p.Tool == "connector_write" && (p.Integration == "github" || p.Integration == "linear" || p.Integration == "notion") && (p.Operation != "create_comment" || p.Title != "") {
		return false
	}
	// Device actions go through the gateway, which knows what the owner shared.
	if p.Tool == "connector_write" && Provider(p.Integration) == "homeassistant" {
		return false
	}
	// Only the server may compare booking sources and draft a response.
	if p.Confirmed != "" || p.Calendar != "" {
		return false
	}
	i := slices.IndexFunc(definitions, func(d definition) bool { return d.name == p.Tool })
	if i < 0 {
		return false
	}
	d := definitions[i]
	fields := [...]struct{ key, value string }{
		{"scope", p.Scope}, {"area", p.Area}, {"responsibility", p.Responsibility}, {"netChange", p.NetChange}, {"compare", p.Compare}, {"unit", p.Unit}, {"threshold", p.Threshold}, {"frequency", p.Frequency}, {"taskId", p.TaskID}, {"step", p.Step}, {"relation", p.Relation}, {"section", p.Section}, {"goal", p.Goal}, {"followUp", p.FollowUp}, {"nextStep", p.Next}, {"blocker", p.Blocker}, {"title", p.Title}, {"target", p.Target}, {"detail", p.Detail}, {"status", p.Status}, {"state", p.State},
		{"reference", p.Reference}, {"stopWhen", p.StopWhen}, {"operation", p.Operation}, {"integration", p.Integration}, {"alsoWatch", p.AlsoWatch}, {"destination", p.Destination}, {"cadence", p.Cadence},
		{"background", p.Background}, {"at", p.At}, {"source", p.Source},
	}
	required := 0
	if p.Attention != nil {
		if p.Tool != "set_attention" || !p.Attention.Valid() {
			return false
		}
		required++
	}
	if p.Brief != nil {
		if p.Tool != "manage_brief" || !p.Brief.Valid() {
			return false
		}
		required++
	}
	if p.Panel != nil {
		if p.Tool != "present" || !p.Panel.Valid() {
			return false
		}
		required++
	}
	if p.Record != nil {
		if p.Tool != "capture_record" || !p.Record.Valid() {
			return false
		}
		required++
	}
	if p.Alternative != nil {
		priced := p.Alternative.Missing == nil && len(p.Alternative.Costs)+len(p.Alternative.Drops) > 0
		if p.Tool != "compare_plan" || !p.Alternative.Valid() || priced != (p.NetChange != "") {
			return false
		}
		required++
	}
	if p.Budget != nil {
		if p.Tool != "record_costs" || !p.Budget.Valid() {
			return false
		}
		required++
	}
	if p.Limits != nil {
		if p.Tool != "set_constraints" || *p.Limits == (Constraints{}) || !p.Limits.Valid() {
			return false
		}
		required++
	}
	if p.List != nil {
		if p.Tool != "save_shortlist" || !p.List.Valid() {
			return false
		}
		required++
	}
	if p.Tool == "create_watch" {
		if !p.validWatch() {
			return false
		}
		required++
	} else if p.Conditions != nil || p.Hold != "" || p.Cooldown != "" || p.Configured() {
		return false
	}
	for _, f := range fields {
		if f.value == "" {
			continue
		}
		if slices.Contains(d.required, f.key) {
			required++
		} else if !slices.Contains(d.optional, f.key) {
			return false
		}
		value := f.value
		if (p.Tool == "connector_write" || p.Tool == "save_document") && f.key == "detail" {
			value = strings.ReplaceAll(value, "\n", " ")
		}
		if !Text(value, maxLength(p.Tool, f.key)) || p.Tool == "connector_write" && strings.ContainsAny(value, "\u202a\u202b\u202c\u202d\u202e\u2066\u2067\u2068\u2069") {
			return false
		}
		// Initiative further restricts the available choices in the live session.
		if allowed := choices(p.Tool, f.key, "Proactive"); allowed != nil && !slices.Contains(allowed, f.value) {
			return false
		}
	}
	if p.Tool == "review_together" && p.Parts != nil {
		required++
	}
	if required != len(d.required) {
		return false
	}
	if p.Adjustments != nil {
		if p.Tool != "replan_topic" || len(p.Adjustments) == 0 || len(p.Adjustments) > 8 {
			return false
		}
		for i, a := range p.Adjustments {
			if !uuid.MatchString(a.ID) || a.Brief != "" && !PublicBrief(a.Brief) || slices.ContainsFunc(p.Adjustments[:i], func(b Adjustment) bool { return b.ID == a.ID }) {
				return false
			}
		}
	}
	if p.Tool == "replan_topic" && (strings.TrimSpace(p.Title) != p.Title || strings.TrimSpace(p.Detail) != p.Detail) {
		return false
	}
	if p.Tool == "plan_task" {
		if (p.Integration == "") != (p.Destination == "") {
			return false
		}
		if (p.Target == "") == (p.Title == "") || p.After != nil && (len(p.After) == 0 || len(p.After) > 12) {
			return false
		}
		if p.Step == "manual" {
			if p.Detail != "" || len(p.After) == 0 && p.Integration == "" && p.At == "" {
				return false
			}
		} else if p.Detail == "" || len(p.After) == 0 && p.Integration == "" {
			return false
		}
		for i, entry := range p.After {
			if !Text(entry, 240) || slices.Contains(p.After[:i], entry) || entry == p.Title || entry == p.Target {
				return false
			}
		}
		if p.Step == "research" && !PublicBrief(p.Detail) {
			return false
		}
	} else if p.After != nil {
		return false
	}
	if p.Refs != nil {
		if p.Tool != "start_worker" || p.Section != "" || len(p.Refs) < 1 || len(p.Refs) > 3 {
			return false
		}
		for i, ref := range p.Refs {
			if !uuid.MatchString(ref) || slices.Contains(p.Refs[:i], ref) {
				return false
			}
		}
	}
	if p.Tool == "review_together" {
		if p.Parts == nil {
			return false
		}

	}
	if p.Parts != nil {
		allowsParts := p.Tool == "review_together" || p.Tool == "research_topic" || p.Tool == "create_topic" && p.Background == "research"
		if !allowsParts || len(p.Parts) < 2 || len(p.Parts) > 4 {
			return false
		}
		for i, part := range p.Parts {
			if !Text(part, 240) || slices.ContainsFunc(p.Parts[:i], func(prior string) bool { return strings.EqualFold(strings.TrimSpace(prior), strings.TrimSpace(part)) }) {
				return false
			}
		}
	}
	if p.Tasks != nil && !slices.Contains(d.optional, "tasks") || len(p.Tasks) > taskLimit {
		return false
	}
	for _, title := range p.Tasks {
		if !Text(title, taskTitleLimit) {
			return false
		}
	}
	if p.TaskID != "" {
		if p.Tool == "create_topic" {
			if p.Background != "research" || !slices.Contains(p.Tasks, p.TaskID) {
				return false
			}
			matches := 0
			for _, title := range p.Tasks {
				if strings.EqualFold(strings.TrimSpace(title), strings.TrimSpace(p.TaskID)) {
					matches++
				}
			}
			if matches != 1 {
				return false
			}
		} else if !uuid.MatchString(p.TaskID) {
			return false
		}
	}
	if p.Tool == "show_card" {
		return cardName.MatchString(p.Target)
	}
	if p.Target != "" && !uuid.MatchString(p.Target) && (p.Tool != "rate_update" || p.Target != "reply") {
		return false
	}
	if p.At != "" {
		_, ok := ScheduleTime(p.At, time.Time{})
		if p.Tool == "save_memory" {
			_, err := time.Parse(time.DateOnly, p.At)
			ok = err == nil
		}
		if !ok {
			return false
		}
	}
	switch p.Tool {
	case "monitor_topic":
		return p.validMonitor()
	case "track_commitment":
		if p.At == "" && p.Status != "owner" && p.Status != "other" {
			return false
		}
		if p.AlsoWatch != "" && (p.Goal == "" || p.Integration == "" || p.Integration == "homeassistant" || p.Integration == p.AlsoWatch) {
			return false
		}
		return p.Integration == "" && p.Reference == "" || p.Integration != "" && utf8.RuneCountInString(strings.TrimSpace(p.Reference)) >= 3
	case "record_booking":
		return (p.Reference == "" || len(BookingDay(p.Detail)) == 10) && BookingDay(p.Detail) != "" && (p.Destination == "" || p.Source == "confirmation")
	case "update_schedule":
		return p.At != "" || p.Detail != ""
	case "set_topic_context":
		if p.State == "clear" {
			return p.Area == "" && p.Responsibility == "" && p.Target != ""
		}
		return ValidContext(p.Area, p.Responsibility)
	case "save_memory":
		if p.Scope == "global" && p.Target != "" {
			return false
		}
		return (p.Area == "" || p.Section != "identity" && AreaName(p.Area)) && len(p.Detail) <= 1024
	case "create_topic":
		switch p.Background {
		case "none":
			return p.At == "" && p.Detail == ""
		case "followup":
			return p.At != "" && p.Detail != ""
		default:
			return p.At == "" && p.Detail != ""
		}
	case "settle_task":
		return p.State == "done" && p.At == "" || p.State == "wait" && p.At != "" && p.Detail != "" && p.Reference == "" ||
			p.State == "continue" && p.At == "" && p.Detail != "" && p.Reference == "" || p.State == "blocked" && p.At == "" && p.Reference == ""
	case "update_topic", "update_task":
		return p.Goal != "" || p.Next != "" || p.Blocker != "" || p.Title != "" || p.Status != "" || p.State != ""
	}
	return true
}

// A public lookup must be self-contained. Never expand a placeholder
// from a private note, attachment, credential or another project's task.
func PublicBrief(text string) bool {
	return Text(text, 240) && !strings.ContainsAny(text, "@{}") && !strings.Contains(strings.ToLower(text), "://") && !accountNumber.MatchString(text)
}

// Phone, account and card numbers have no place in a public query. Dates,
// prices and short references do.
var accountNumber = regexp.MustCompile(`[0-9]{9,}|\+[0-9]{2}[0-9 ()/.\-]{7,}|\b[A-Z]{2}[0-9]{2}(?: ?[A-Z0-9]{4}){3,}`)

// ContainsReference matches whole references. A short booking code must not match a longer code.
func ContainsReference(text, key string) bool {
	text, key = strings.ToLower(text), strings.ToLower(strings.TrimSpace(key))
	if key == "" {
		return false
	}
	boundary := func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '_' }
	for offset := 0; offset < len(text); {
		index := strings.Index(text[offset:], key)
		if index < 0 {
			return false
		}
		start := offset + index
		end := start + len(key)
		left, _ := utf8.DecodeLastRuneInString(text[:start])
		right, _ := utf8.DecodeRuneInString(text[end:])
		if (start == 0 || boundary(left)) && (end == len(text) || boundary(right)) {
			return true
		}
		_, width := utf8.DecodeRuneInString(text[start:])
		offset = start + width
	}
	return false
}

// WatchRequested prevents a second connector being inferred from the
// project name or from messages on the original source.
func (p Proposal) WatchRequested(owner string) bool {
	named := func(key string) bool {
		return ContainsReference(owner, key) || key == "google" && ContainsReference(owner, "Gmail")
	}
	return p.AlsoWatch == "" || named(p.Integration) && named(p.AlsoWatch) && ContainsReference(owner, p.Reference)
}

func (p Proposal) LinkEvidence(owner string) bool {
	return p.Tool == "link_context" && ContainsReference(owner, p.Title) && (p.Integration == "homeassistant" || ContainsReference(owner, p.Reference))
}

// Conflicts checks the entire turn, regardless of tool call order. A new
// project has one decision. Explicit user reminders can still accompany it.
func (p Proposal) Conflicts(previous []Proposal) bool {
	for _, other := range previous {
		if p.Tool == "save_memory" && other.Tool == p.Tool && p.Target != "" && p.Target == other.Target {
			return true
		}
		if p.Tool == "save_memory" && other.Tool == p.Tool && p.Scope == other.Scope && p.Area == other.Area && strings.EqualFold(p.Detail, other.Detail) {
			return true
		}
		if p.Brief != nil && other.Brief != nil && (p.Brief.ID != "" && other.Brief.ID == p.Brief.ID || p.Brief.Title != "" && strings.EqualFold(p.Brief.Title, other.Brief.Title)) {
			return true
		}
		if p.Attention != nil && other.Attention != nil && (p.Attention.Alert != "" && other.Attention.Alert != "" || p.Attention.Alert == "" && other.Attention.Alert == "" && p.Attention.Area == other.Attention.Area) {
			return true
		}
		if p.Tool == "set_topic_context" && other.Tool == p.Tool && p.Target == other.Target {
			return true
		}
		if p.Tool == other.Tool && (p.Tool == "record_answer" || p.Tool == "settle_task") {
			return true
		}
		if p.showsPanel() && other.showsPanel() || p.Tool == "route_topic" || other.Tool == "route_topic" {
			return true
		}
		if p.Target != "" && p.Target == other.Target && (p.Tool == "prioritize_today" || other.Tool == "prioritize_today") {
			return true
		}
		if p.conflictingTask(other) || other.conflictingTask(p) {
			return true
		}
		if p.Tool == "capture_record" || other.Tool == "capture_record" {
			x, y := p, other
			if x.Tool != "capture_record" {
				x, y = y, x
			}
			// A single document must not be counted by two independent writers.
			if y.Tool == "record_costs" || y.Tool == "update_task" && y.Target == x.Record.Task || y.Tool == "resolve_commitment" && y.Target == x.Record.Commitment ||
				y.Tool == "capture_record" && (x.Target != y.Target || strings.EqualFold(x.Record.Reference, y.Record.Reference) &&
					(x.Record.Reference != "" || strings.EqualFold(x.Record.Title, y.Record.Title))) {
				return true
			}
		}
		if p.Tool == "compare_plan" && other.Tool == p.Tool && strings.EqualFold(p.Alternative.Title, other.Alternative.Title) {
			return true
		}
		if (p.Tool == "record_costs" || p.Tool == "set_constraints") && other.Tool == p.Tool {
			return true
		}
		if p.Tool == "save_shortlist" && other.Tool == p.Tool && strings.EqualFold(p.List.Title, other.List.Title) {
			return true
		}
		if p.Tool == "manage_monitor" && other.Tool == p.Tool && p.Target == other.Target || p.Tool == "monitor_topic" && other.Tool == p.Tool && strings.EqualFold(p.Title, other.Title) {
			return true
		}
		if p.Tool == "plan_task" || other.Tool == "plan_task" {
			step, action := p, other
			if p.Tool != "plan_task" {
				step, action = other, p
			}
			if step.Target != "" && step.Target == action.Target && (action.Tool == "run_task" || action.Tool == "update_task" && action.State == "done") {
				return true
			}
		}
		if p.Tool == "plan_task" && other.Tool == "plan_task" && p.Target == other.Target && strings.EqualFold(p.Title, other.Title) {
			return true
		}
		if (p.Tool == "revise_commitment" || other.Tool == "revise_commitment") && p.Target == other.Target {
			return true
		}
		if p.Tool == other.Tool && ((p.Tool == "resolve_commitment" && p.Target == other.Target) || (p.Tool == "track_commitment" && strings.EqualFold(p.Title, other.Title) && p.Target == other.Target)) {
			return true
		}
		if (p.Tool == "message_worker" || p.Tool == "cancel_worker") && p.Target == other.Target && (other.Tool == "message_worker" || other.Tool == "cancel_worker") {
			return true
		}
		if p.Tool == "review_together" && (other.Tool == "review_together" || other.Tool == "start_worker") || p.Tool == "start_worker" && other.Tool == "review_together" {
			return true
		}
		if p.Tool == "start_worker" && other.Tool == p.Tool && strings.EqualFold(p.Detail, other.Detail) {
			return true
		}
		if p.Tool == "rate_update" && other.Tool == p.Tool && p.Target == other.Target {
			return true
		}
		if p.Tool == "set_delivery" && other.Tool == p.Tool && other.Integration == p.Integration && other.Destination == p.Destination {
			return true
		}
		if p.Tool == "connector_write" || other.Tool == "connector_write" {
			return true
		}
		if p.Tool == "record_booking" && other.Tool == "record_booking" && (p.Reference != other.Reference || p.Source == other.Source || !strings.EqualFold(strings.TrimSpace(p.Title), strings.TrimSpace(other.Title))) {
			return true
		}
		if p.Tool == "replan_topic" || other.Tool == "replan_topic" {
			change, act := p, other
			if other.Tool == "replan_topic" {
				change, act = other, p
			}
			switch act.Tool {
			case "create_topic", "replan_topic", "forward_topic":
				return true
			case "link_topic", "research_topic":
				if act.Target != "" && act.Target != change.Target {
					return true
				}
			case "update_topic":
				if act.Target == change.Target {
					return true
				}
			}
			if slices.ContainsFunc(change.Adjustments, func(a Adjustment) bool { return a.ID == act.Target }) {
				return true
			}
		}
		if p.Tool == "forward_topic" || other.Tool == "forward_topic" {
			note, action := p, other
			if other.Tool == "forward_topic" {
				note, action = other, p
			}
			switch action.Tool {
			case "forward_topic", "create_topic":
				return true
			case "link_topic", "research_topic":
				if action.Target != "" && action.Target != note.Target {
					return true
				}
			case "update_topic":
				if action.Target == note.Target && action.State == "archived" {
					return true
				}
			}
		}
		if p.Tool == "create_topic" || other.Tool == "create_topic" {
			topic, action := p, other
			if other.Tool == "create_topic" {
				topic, action = other, p
			}
			switch action.Tool {
			case "research_topic":
				return true
			case "ask_feedback":
				if topic.Background != "research" {
					return true
				}
			case "create_topic":
				if topic.Background != "none" && action.Background != "none" {
					return true
				}
			case "ask_permission":
				if topic.Background == "ask" {
					return true
				}
			case "schedule_followup":
				if topic.Background == "followup" {
					return true
				}
			}
		}
	}
	return false
}

// One proposal can't both repurpose a task and claim to resolve it on selection.
func (p *Proposal) conflictingTask(other Proposal) bool {
	if p.TaskID == "" || p.Tool == "monitor_topic" || p.Tool == "create_topic" {
		return false
	}
	return other.TaskID == p.TaskID && other.Tool != "monitor_topic" ||
		other.Target == p.TaskID && (other.Tool == "run_task" || other.Tool == "update_task" || other.Tool == "plan_task")
}
