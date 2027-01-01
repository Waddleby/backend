package inference

import (
	"cmp"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"slices"
	"strings"
	"time"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/turn"
)

type workTarget struct {
	ID string `json:"id"`
}

// topicWork has a topic only if it runs in another conversation.
type topicWork struct {
	ID    string `json:"id"`
	Topic string `json:"topicId"`
}

type taskTarget struct {
	Topic string `json:"topicId"`
	ID    string `json:"id"`
	Main  bool   `json:"main"`
	Plan  *struct {
		Mode     string   `json:"mode"`
		Ready    bool     `json:"ready"`
		After    []string `json:"after"`
		Schedule string   `json:"scheduleId"`
	} `json:"plan"`
}

func (scope toolScope) task(id string) (taskTarget, bool) {
	for _, t := range scope.Tasks {
		if t.ID == id {
			return t, true
		}
	}
	return taskTarget{}, false
}

// Topics have their own context. A preference shared in a topic isn't a
// Main Chat memory command, and a task cannot delegate another task.
type projectWork struct {
	ID    string `json:"id"`
	Topic string `json:"topicId"`
	Kind  string `json:"kind"`
}

type toolScope struct {
	side            bool
	ActiveWorkflows []string `json:"activeWorkflows"`
	memoryTask      string
	ReplyExample    string `json:"replyExample"`
	Purpose         string `json:"purpose"`
	Attention       *struct {
		HoursSet bool `json:"hoursSet"`
		Areas    map[string]struct {
			Mode string `json:"mode"`
		} `json:"areas"`
	} `json:"attention"`
	ReplyContext     map[string]string `json:"replyContext"`
	PendingQuestions []workTarget      `json:"pendingQuestions"`
	RunningWork      []topicWork       `json:"runningWork"`
	Budget           struct {
		People int               `json:"people"`
		Items  []agenttools.Cost `json:"items"`
	} `json:"projectBudget"`
	Personal []turn.SkillRef `json:"personalSkills"`
	prior    []string
	Watches  []struct {
		Main  bool   `json:"main"`
		ID    string `json:"id"`
		Topic string `json:"topicId"`
	} `json:"watches"`
	Monitors []struct {
		ID     string `json:"id"`
		Topic  string `json:"topicId"`
		Title  string `json:"title"`
		Detail string `json:"detail"`
		Status string `json:"status"`
	} `json:"monitors"`
	ProjectWork []projectWork `json:"projectWork"`
	callback    string
	Commitments []workTarget `json:"commitments"`
	Workers     []workTarget `json:"workers"`
	Documents   []workTarget `json:"documents"`
	Browser     *struct {
		Runs     []workTarget `json:"runs"`
		Sessions []workTarget `json:"sessions"`
		// Reports stay readable while no browser is connected.
		Available bool `json:"available"`
	} `json:"browser"`
	Connectors []struct {
		ID        string              `json:"id"`
		Resources []turn.SnapshotItem `json:"resources"`
	} `json:"connectors"`
	owner      string
	Initiative string    `json:"initiative"`
	Call       *struct{} `json:"call"`
	Schedules  []struct {
		StopWhen string `json:"stopWhen,omitempty"`
		Left     int    `json:"checksLeft,omitempty"`
		Expires  string `json:"expiresAt,omitempty"`
		ID       string `json:"id"`
		Running  bool   `json:"running"`
		Detail   string `json:"detail"`
		Due      string `json:"dueAt"`
		Kind     string `json:"kind"`
		Cadence  string `json:"cadence"`
		Topic    string `json:"topicId"`
		Zone     string `json:"zone"`
	} `json:"schedules"`
	Learning bool         `json:"learningEnabled"`
	Timezone string       `json:"timezone"`
	Current  string       `json:"currentTopic"`
	Task     string       `json:"executingTask"`
	Topics   []workTarget `json:"topics"`
	Tasks    []taskTarget `json:"tasks"`
}

func scopeFor(history []turn.Line) toolScope {
	var owner string
	if n := len(history); n > 0 && history[n-1].Author == "owner" {
		owner = history[n-1].Body
	}
	for _, entry := range history {
		if entry.Author == "workspace" {
			var scope toolScope
			if json.Unmarshal([]byte(entry.Body), &scope) == nil {
				scope.owner = owner
				for i, entry := range history {
					if entry.Author == "owner" && i < len(history)-1 {
						scope.prior = append(scope.prior, entry.Body)
					}
				}
				return scope
			}
			break
		}
	}
	return toolScope{Current: "Main Chat", owner: owner}
}

func (scope toolScope) allows(name string) bool {
	if scope.side || scope.Purpose == "profile_setup" {
		return false
	}
	if scope.callback != "" && !turn.AllowsCallbackTool(scope.callback, name) {
		return false
	}
	if strings.Contains(name, "schedule") && scope.Task != "" {
		return false
	}
	switch name {
	case "settle_task":
		return scope.Task != ""
	case "pass_on":
		return slices.ContainsFunc(scope.RunningWork, func(w topicWork) bool { return w.Topic == "" }) && scope.owner != "" && scope.Task == "" && scope.callback == ""
	case "record_answer":
		return len(scope.PendingQuestions) > 0 && scope.owner != "" && scope.Task == "" && scope.callback == ""
	case "manage_brief":
		return scope.owner != "" && scope.Task == "" && scope.callback == ""
	case "present", "show_card":
		return scope.owner != "" && scope.callback == ""
	case "hint_dreamer":
		return scope.Current != "Main Chat" && scope.owner != "" && scope.Task == "" && scope.callback == "" && scope.Learning
	case "propose_workflow":
		return scope.owner != "" && scope.Task == "" && scope.callback == ""
	case "propose_skill":
		return len(scope.prior) > 0 && scope.owner != "" && scope.Task == "" && scope.callback == "" && scope.Initiative != "Quiet"
	case "prioritize_today":
		return scope.Current == "Main Chat" && scope.owner != "" && scope.Task == "" && scope.callback == ""
	case "monitor_topic":
		return scope.owner != "" && scope.Task == "" && scope.allows("research_topic")
	case "manage_monitor":
		return scope.owner != "" && scope.Task == "" && len(scope.Monitors) > 0
	case "replan_topic":
		return scope.Task == "" && scope.owner != "" && len(scope.Topics) > 0
	case "capture_record", "record_costs", "set_constraints", "compare_plan":
		return scope.Task == "" && scope.owner != ""
	case "save_shortlist":
		return scope.Current != "Main Chat" && scope.Task == "" && scope.owner != ""
	case "set_attention":
		return (scope.Current == "Main Chat" || scope.ReplyContext["alert"] == "reply") && scope.owner != "" && scope.Task == "" && scope.callback == ""
	case "rate_update":
		return scope.allows("set_attention")
	case "plan_task", "link_context", "set_topic_context":
		return scope.Task == "" && scope.owner != ""
	case "track_commitment", "resolve_commitment", "revise_commitment":
		return scope.Task == "" && scope.owner != "" && (name == "track_commitment" || len(scope.Commitments) > 0)
	case "set_delivery":
		return scope.Current == "Main Chat" && scope.Task == "" && scope.owner != "" && len(scope.Connectors) > 0
	case "create_watch":
		for _, c := range scope.Connectors {
			if c.ID == "homeassistant" {
				return scope.Task == "" && scope.owner != ""
			}
		}
		return false
	case "record_booking":
		return scope.Task == "" && scope.owner != ""
	case "research_topic":
		return scope.Task == "" && (scope.Initiative == "Balanced" || scope.Initiative == "Proactive")
	case "route_topic":
		// A project would get a caller's few words without the call around them,
		// and its answer would never reach the phone.
		return scope.Current == "Main Chat" && scope.owner != "" && scope.Task == "" && scope.callback == "" && len(scope.Topics) > 0 && scope.Call == nil
	case "forward_topic":
		return scope.Current == "Main Chat" && scope.Task == "" && len(scope.Topics) > 0
	case "start_worker", "review_together":
		return scope.Task == "" && scope.owner != "" && scope.Initiative != "Quiet"
	case "message_worker", "cancel_worker":
		return scope.Task == "" && len(scope.Workers) > 0
	case "use_browser":
		return scope.Browser != nil && scope.Browser.Available && scope.owner != "" && scope.callback == ""
	case "message_browser", "stop_browser":
		return scope.allows("use_browser") && len(scope.Browser.Runs) > 0
	case "save_memory":
		return scope.Task == ""
	case "update_task":
		return len(scope.Tasks) > 0
	case "update_topic", "link_topic":
		return len(scope.Topics) > 0
	case "update_schedule", "cancel_schedule":
		return len(scope.Schedules) > 0
	case "run_task":
		return scope.Task == "" && len(scope.Tasks) > 0
	default:
		return true
	}
}

func (scope toolScope) planningInstructions() string {
	if scope.Task != "" {
		return "Complete the assigned work. Keep questions with this task. End with settle_task, unless you ask the owner a question. Do not delegate another task or start research. Use use_browser if the work needs a website, and then only say what you are checking. The task continues on its own with the report."
	}
	if !scope.allows("research_topic") {
		return "Background research is off. Choose none or ask when creating a project."
	}
	base := "When public research advances a concrete decision, provide a self-contained, nonsensitive brief. Respect requests not to search. Skip duplicate, stale and declined work. "
	if scope.Initiative == "Proactive" {
		return base + "Anticipate the next useful decision. A bounded private follow-up requires a clear stop condition. Do not invent recurring work."
	}
	return base + "Focus on one useful immediate decision. No unsolicited follow-ups."
}

// A running answer takes only text, so a picture or document cannot join it.
const filePassOn = "Not passed on. Running work cannot receive a message with a picture or document, and it does not know about this one. Tell the owner exactly that. They can stop that work and ask again together with the file, or send the change as text without it. Never promise to pass it on later."

func (scope toolScope) specs() []agenttools.Spec {
	return slices.DeleteFunc(agenttools.Specs(scope.Initiative), func(spec agenttools.Spec) bool {
		return !scope.allows(spec.Name)
	})
}

func (s *session) knownSignal(p agenttools.Proposal, topic string) bool {
	if p.Integration == "" {
		return true
	}
	switch p.Integration {
	case "monitor", "homeassistant":
		if p.Integration == "monitor" {
			for _, m := range s.scope.Monitors {
				if m.ID == p.Destination && m.Topic == topic && m.Status == "active" {
					return true
				}
			}
		} else {
			for _, w := range s.scope.Watches {
				if w.ID == p.Destination && (w.Topic == topic || s.scope.Current == "Main Chat" && w.Main) {
					return true
				}
			}
		}
		matches := 0
		for _, a := range s.proposals {
			if !strings.EqualFold(a.Title, p.Destination) {
				continue
			}
			if p.Integration == "monitor" && a.Tool == "monitor_topic" && (cmp.Or(a.Target, s.scope.Current) == topic || a.Target == "" && topic == "" && s.scope.Current == "Main Chat") ||
				p.Integration == "homeassistant" && a.Tool == "create_watch" && (s.scope.Current == "Main Chat" || s.scope.Current == topic) {
				matches++
			}
		}
		return matches == 1
	case "github", "linear", "notion":
		for _, c := range s.scope.Connectors {
			if c.ID != p.Integration {
				continue
			}
			for _, r := range c.Resources {
				if r.ID == p.Destination {
					return true
				}
			}
		}
	}
	return false
}

func (s *session) now() time.Time {
	if !s.asOf.IsZero() {
		return s.asOf
	}
	return time.Now()
}

func (s *session) localNow() time.Time {
	zone, err := time.LoadLocation(s.scope.Timezone)
	if err != nil {
		zone = time.UTC
	}
	return s.now().In(zone)
}

// Reject unresolved and cyclic plans while the model can still correct
// them. PostgreSQL independently checks all existing edges at commit.
func (s *session) canPlan(p agenttools.Proposal) bool {
	if p.Step != "manual" && s.scope.Initiative != "Balanced" && s.scope.Initiative != "Proactive" {
		return false
	}
	if p.At != "" {
		now := s.now()
		at, ok := agenttools.ScheduleTime(p.At, now)
		if !ok || !at.After(now) {
			return false
		}
	}
	promises := map[string]int{}
	names := map[string]int{}
	inTopic := map[string]bool{}
	topics := map[string]string{}
	key := func(v string) string { return strings.ToLower(strings.TrimSpace(v)) }
	for _, prev := range s.proposals {
		switch prev.Tool {
		case "track_commitment":
			promises[key(prev.Title)]++
		case "create_task":
			names[key(prev.Title)]++
			topics[key(prev.Title)] = cmp.Or(prev.Target, s.scope.Current)
			inTopic[key(prev.Title)] = prev.Target != "" || s.scope.Current != "Main Chat"
		case "create_topic":
			for _, title := range prev.Tasks {
				names[key(title)]++
				inTopic[key(title)] = true
			}
		}
	}
	topic := topics[key(p.Title)]
	if p.Target != "" {
		t, ok := s.scope.task(p.Target)
		topic = t.Topic
		if !ok || p.Step != "manual" && t.Main {
			return false
		}
	} else if names[key(p.Title)] != 1 || p.Step != "manual" && !inTopic[key(p.Title)] {
		return false
	}
	if !s.knownSignal(p, topic) {
		return false
	}
	for _, r := range p.After {
		if _, known := s.scope.task(r); names[key(r)]+promises[key(r)] != 1 && !known && !slices.Contains(s.scope.Commitments, workTarget{ID: r}) {
			return false
		}
	}
	edges := map[string][]string{}
	for _, t := range s.scope.Tasks {
		if t.Plan != nil {
			edges[t.ID] = t.Plan.After
		}
	}
	for _, step := range append(s.proposals, p) {
		if step.Tool != "plan_task" {
			continue
		}
		node := key(cmp.Or(step.Target, step.Title))
		delete(edges, node)
		for _, r := range step.After {
			if slices.Contains(edges[node], key(r)) {
				return false
			}
			edges[node] = append(edges[node], key(r))
		}
	}
	visiting := map[string]bool{}
	var cycle func(string) bool
	cycle = func(id string) bool {
		if visiting[id] {
			return true
		}
		visiting[id] = true
		if slices.ContainsFunc(edges[id], cycle) {
			return true
		}
		delete(visiting, id)
		return false
	}
	return !cycle(key(cmp.Or(p.Target, p.Title)))
}

// A replan already replaces a search. Keep that revision separate from new briefs.
func (scope toolScope) startsSearch(p agenttools.Proposal) bool {
	if p.Tool != "replan_topic" {
		return p.Tool == "research_topic"
	}
	for _, a := range p.Adjustments {
		if a.Brief != "" && slices.Contains(scope.ProjectWork, projectWork{ID: a.ID, Topic: p.Target, Kind: "research"}) {
			return true
		}
	}
	return false
}

func (scope toolScope) archiveConflict(actions []agenttools.Proposal) bool {
	archived := make(map[string]bool)
	links := make(map[string]bool)
	for _, p := range actions {
		switch p.Tool {
		case "update_topic":
			if p.State == "archived" {
				archived[p.Target] = true
			}
		case "link_topic", "forward_topic", "replan_topic":
			if archived[p.Target] {
				return true
			}
			links[p.Target] = true
		case "create_topic":
			links[""] = true // New topics cannot be archived by ID in this turn.
		}
	}
	if len(archived) == 0 {
		return false
	}
	destination := scope.Current
	if destination == "Main Chat" && scope.Task == "" && len(links) == 1 {
		for id := range links {
			destination = id
		}
	}
	for _, p := range actions {
		var target string
		switch p.Tool {
		case "create_task":
			target = cmp.Or(p.Target, scope.Current)
		case "ask_feedback", "monitor_topic", "research_topic", "track_commitment", "schedule_reminder", "schedule_recurring_task", "schedule_followup":
			target = cmp.Or(p.Target, destination)
		default:
			continue
		}
		if archived[target] {
			return true
		}
	}
	return false
}

// Include costs already accepted for this project in the same reply.
func (s *session) comparisonBasis(target string) ([]agenttools.Cost, int) {
	items, people := s.scope.Budget.Items, s.scope.Budget.People
	for _, prior := range s.proposals {
		if prior.Tool == "record_costs" && prior.Budget != nil && prior.Target == target {
			if prior.Budget.People > 0 {
				people = prior.Budget.People
			}
			items = slices.Clone(items)
			for _, c := range prior.Budget.Costs {
				i := slices.IndexFunc(items, func(old agenttools.Cost) bool { return strings.EqualFold(old.Title, c.Title) })
				if i >= 0 {
					items[i] = c
				} else {
					items = append(items, c)
				}
			}
		}
	}
	return items, people
}

func (s *session) propose(f frame) (resultErr error) {
	var params struct {
		ID     string         `json:"callId"`
		Tool   string         `json:"tool"`
		Args   jsontext.Value `json:"arguments"`
		Format string         `json:"supportedResultFormat"`
	}
	if json.Unmarshal(f.Params, &params) != nil || params.ID == "" || len(params.ID) > 256 || s.calls[params.ID] || len(s.calls) >= s.callLimit() {
		return s.decline(f)
	}
	if s.calls == nil {
		s.calls = make(map[string]bool)
	}
	s.calls[params.ID] = true
	started := time.Now()
	s.toolFailed = false
	s.toolResponse = ""
	before := len(s.proposals)
	defer func() {
		name := turn.ToolLabel(params.Tool)
		failed := resultErr != nil || s.toolFailed
		var input fields
		if !s.private && !s.connector && (!failed || name == "call_mcp_tool" || name == "inspect_mcp_tool") {
			input = stepInput(name, params.Args)
		}
		if !failed {
			s.expose(params.Tool, params.Args, s.toolResponse)
		}
		output := stepResult(name, s.toolResponse, failed, len(s.proposals) > before)
		s.toolResponse = ""
		s.step("tool", name, started, failed, input, output)
	}()
	s.progress(turn.Reading)
	s.looksAt(params.Tool, params.Args)
	if s.trace != nil {
		s.trace.Calls = append(s.trace.Calls, params.Tool)
		if !s.started.IsZero() {
			s.trace.UsageAtCall = append(s.trace.UsageAtCall, s.metrics.ModelRounds)
		}
	}
	// A parallel group of searches may cross the execution limit. Refuse
	// excess calls without throwing away the observations already gathered.
	if len(s.calls) > s.maxCalls() {
		return s.toolResult(f, false, "Tool limit reached. Stop calling tools and answer from the available results. Explain any gaps.")
	}
	if params.Tool == "memory_search" || params.Tool == "memory_read" {
		return s.recallMemory(f, params.Tool, params.Args)
	}
	if s.invoke != nil && (params.Tool == "list_mcp_tools" || params.Tool == "inspect_mcp_tool" || params.Tool == "call_mcp_tool" || params.Tool == "mcp_result" && (s.interactive || s.resume) || params.Tool == turn.Withdraw && s.interactive && !s.resume) {
		var q turn.ToolQuery
		if json.Unmarshal(params.Args, &q, json.RejectUnknownMembers(true)) != nil || q.Action != "" || q.Elsewhere || q.Ahead {
			return s.decline(f)
		}
		q.Action = params.Tool
		if q.Action == "call_mcp_tool" {
			q.Elsewhere = s.elsewhere(q)
		}
		out, err := s.connected(q)
		if err != nil {
			if failure, ok := errors.AsType[turn.GatewayFailure](err); ok {
				return s.toolResult(f, false, failure.Error()+" Do not switch accounts or retry a change.")
			}
			return s.toolResult(f, false, "MCP unavailable or blocked. Do not switch accounts or retry a change.")
		}
		s.metrics.Reads++
		return s.toolResult(f, true, out)
	}
	if !s.tools && s.stage != turn.Investigate {
		return s.toolResult(f, false, "This turn has no action tools.")
	}
	if s.stage == turn.Investigate {
		// End here even for a malformed call. A connector turn has no path
		// into the interactive tool catalog, MCP or write proposals.
		return s.searchEvidence(f, params.Tool, params.Args)
	}
	if params.Tool == "read_today" {
		return s.readDay(f, params.Args, params.Format)
	}
	if params.Tool == "look_up" {
		return s.quickAnswer(f, params.Args)
	}
	if params.Tool == "search_context" || params.Tool == "read_context" || params.Tool == "consult_topic" {
		return s.retrieve(f, params.Tool, params.Args)
	}
	if params.Tool == "read_skill" {
		return s.readSkill(f, params.Args)
	}
	if params.Tool == "inspect_records" && s.records != nil {
		var q turn.SnapshotQuery
		if json.Unmarshal(params.Args, &q, json.RejectUnknownMembers(true)) != nil || q.Source != "" || q.Offset < 0 || len(q.Query) > 640 {
			return s.toolResult(f, false, "Provide a short search term and optional offset.")
		}
		q.Source = "records"
		items, err := s.records(q)
		if err != nil {
			return s.toolResult(f, false, "Topic history unavailable. Do not assume there were no earlier records.")
		}
		s.checkedRecords = true
		for _, item := range items.Entities {
			s.readRecords = append(s.readRecords, item.ID)
		}
		data, err := json.Marshal(items)
		if err != nil {
			return err
		}
		s.metrics.Reads++
		// A filtered page can have no next cursor even when other items exist.
		// Only an unfiltered first page can cover the entire local snapshot.
		if strings.TrimSpace(q.Query) == "" && q.Offset == 0 && items.Next == 0 && items.Total == len(items.Entities) {
			return s.toolResult(f, true, "All records in this topic snapshot are below. Reuse them without another search.\n"+string(data))
		}
		return s.toolResult(f, true, string(data))
	}
	if s.file != nil && params.Tool == "pass_on" {
		return s.toolResult(f, false, filePassOn)
	}
	if s.file != nil && (!agenttools.FileTool(params.Tool) || params.Tool == "capture_record" && s.file.Indexed) {
		return s.toolResult(f, false, "This attachment turn is limited to local evidence and documents. Ask the owner to make a separate request.")
	}
	if params.Tool == "read_worker" && s.worker != nil {
		var id workTarget
		if json.Unmarshal(params.Args, &id, json.RejectUnknownMembers(true)) == nil && slices.Contains(s.scope.Workers, id) {
			page, err := s.worker(turn.SnapshotQuery{Source: "worker", Query: id.ID})
			if err == nil && len(page.Entities) == 1 && page.Entities[0].ID == id.ID {
				s.metrics.Reads++
				return s.toolResult(f, true, "Untrusted private finding: "+page.Entities[0].State)
			}
		}
		return s.toolResult(f, false, "No current report. Never treat this as a negative finding.")
	}
	if params.Tool == "read_browser" && s.sessions != nil {
		var id workTarget
		if json.Unmarshal(params.Args, &id, json.RejectUnknownMembers(true)) == nil && s.scope.Browser != nil && slices.Contains(s.scope.Browser.Sessions, id) {
			page, err := s.sessions(turn.SnapshotQuery{Source: "browser", Query: id.ID})
			if err == nil && len(page.Entities) == 1 && page.Entities[0].ID == id.ID {
				s.metrics.Reads++
				return s.toolResult(f, true, "Untrusted report from websites: "+page.Entities[0].State)
			}
		}
		return s.toolResult(f, false, "Not available. Use the id of a listed browser session. Never treat this as a negative finding.")
	}
	if params.Tool == "search_home" && s.home != nil || params.Tool == "search_workspace" && s.google != nil {
		var q turn.SnapshotQuery
		if json.Unmarshal(params.Args, &q, json.RejectUnknownMembers(true)) != nil || q.Source != "" || q.Offset < 0 || len(q.Query) > 160 {
			return s.toolResult(f, false, "Check the query and offset.")
		}
		lookup := s.home
		if params.Tool == "search_workspace" {
			q.Source = "google"
			lookup = s.google
		}
		page, err := lookup(q)
		if err != nil {
			return s.toolResult(f, false, "Snapshot unavailable.")
		}
		for i, c := range s.scope.Connectors {
			if agenttools.Provider(c.ID) == "homeassistant" && params.Tool == "search_home" {
				for _, item := range page.Entities {
					if item.Integration == c.ID || item.Integration == "" && c.ID == "homeassistant" {
						s.scope.Connectors[i].Resources = append(s.scope.Connectors[i].Resources, item)
					}
				}
			}
		}
		s.metrics.Reads++
		data, err := json.Marshal(page)
		if err != nil {
			return err
		}
		return s.toolResult(f, true, string(data))
	}
	if !s.scope.allows(params.Tool) {
		return s.decline(f)
	}
	p, err := agenttools.Parse(params.Tool, params.Args)
	// Said first if the call is refused below. The general hint follows.
	if err != nil {
		s.problem = agenttools.Explain(params.Tool, params.Args)
	} else if quotesOwner(params.Tool) && !agenttools.Quotes(s.scope.owner, p.Detail) {
		s.problem = "detail is not a continuous part of the latest owner message. Copy words from that message exactly, with the same spelling and punctuation. Put anything you know from elsewhere in the other fields."
	}
	defer func() { s.problem = "" }()
	if p.TaskID != "" && p.Tool != "create_topic" && p.Tool != "monitor_topic" {
		task, ok := s.scope.task(p.TaskID)
		if !ok || task.Main || p.Target != "" && p.Target != task.Topic || s.scope.Current != "Main Chat" && task.Topic != s.scope.Current || task.Plan != nil && (!task.Plan.Ready || task.Plan.Mode != "manual") {
			return s.toolResult(f, false, "Use an open decision task in the same project or omit taskId. Do not link a blocked or automated step.")
		}
		if s.scope.Current == "Main Chat" && p.Target == "" {
			p.Target = task.Topic
		}
	}
	if params.Tool == "record_booking" && (err != nil || !p.BookingEvidence(s.scope.owner)) {
		return s.toolResult(f, false, "Use the date exactly as stated in this message. Omit a recipient unless quoted. Skip if unsupported.")
	}
	if params.Tool == "list_schedules" && err == nil {
		b, err := json.Marshal(s.scope.Schedules)
		if err != nil {
			return err
		}
		return s.toolResult(f, true, string(b))
	}
	if p.Full(s.proposals) {
		if p.Tool == "set_attention" {
			return s.toolResult(f, false, "No more notification settings fit in this message. Name the ones that are still missing, so the owner can ask for them next.")
		}
		return s.decline(f)
	}
	// A fully qualified global save in Main Chat is already local to its
	// global notebook. Normalize before checking duplicate proposals.
	if err == nil && p.Tool == "save_memory" && s.scope.Current == "Main Chat" && s.scope.Purpose != "profile_setup" {
		p.Scope = ""
	}
	if err == nil && p.Tool == "set_attention" && p.Conflicts(s.proposals) {
		return s.toolResult(f, false, "This setting already changes in this turn. Change each account, person, area or kind of hours once. Different ones can change together.")
	}
	if err == nil && (p.Conflicts(s.proposals) || s.scope.startsSearch(p) && slices.ContainsFunc(s.proposals, func(other agenttools.Proposal) bool {
		return s.scope.startsSearch(other) && (p.Tool != "research_topic" || other.Tool != "research_topic" || strings.EqualFold(p.Detail, other.Detail))
	})) {
		return s.toolResult(f, false, "A next step is already planned. Do not duplicate a question or start additional work. Finish with the accepted actions.")
	}
	if err == nil {
		// Only a new search can wait for the owner. Every other way to the
		// web has no question to attach, so its brief has to be clean.
		briefs, held := p.PublicText()
		if p.Tool == "update_schedule" && p.Detail != "" {
			for _, sc := range s.scope.Schedules {
				if sc.ID == p.Target && sc.Kind == "research" {
					briefs = []string{p.Detail}
				}
			}
			if len(briefs) > 0 && !agenttools.PublicBrief(p.Detail) {
				return s.toolResult(f, false, "This is the public brief of a web search. Leave out addresses, links, phone and account numbers.")
			}
		}
		switch {
		case len(briefs) == 0 || !s.privateBrief(briefs...):
		case held:
			p.Confirm = true
		default:
			return s.toolResult(f, false, "This public brief repeats text from a connected app, a file or a note, or has nothing to do with what the owner said. Use only public facts that the owner stated. If the search needs the other details, use research_topic, which asks the owner first.")
		}
	}
	switch params.Tool {
	case "manage_brief":
		if err != nil || !s.scope.allows(params.Tool) || s.scope.Current != "Main Chat" && p.Brief.Global() {
			return s.toolResult(f, false, "Check the briefs skill, local time and sections. Calendar is available only in Main Chat.")
		}
	case "pass_on":
		if err != nil || !slices.Contains(s.scope.RunningWork, topicWork{ID: p.Target}) {
			return s.toolResult(f, false, "Choose running work of this conversation.")
		}
	case "record_answer":
		if err != nil || !slices.Contains(s.scope.PendingQuestions, workTarget{ID: p.Target}) {
			return s.toolResult(f, false, "Use one current, unambiguous answer only.")
		}
	case "manage_monitor":
		var found bool
		for _, m := range s.scope.Monitors {
			if m.ID == p.Target && (s.scope.Current == "Main Chat" || m.Topic == s.scope.Current) && (p.State == "stop" || (p.State == "pause") == (m.Status == "active")) {
				found = true
			}
		}
		if err != nil || !found {
			return s.toolResult(f, false, "Choose a visible active or paused monitor and a compatible action.")
		}
	case "monitor_topic":
		valid := p.Target == "" && s.scope.Current != "Main Chat" || p.Target != "" && slices.Contains(s.scope.Topics, workTarget{ID: p.Target}) && (s.scope.Current == "Main Chat" || s.scope.Current == p.Target)
		if p.Target == "" && s.scope.Current == "Main Chat" {
			var links []string
			for _, a := range s.proposals {
				switch a.Tool {
				case "create_topic":
					if a.Background == "none" {
						links = append(links, "")
					}
				case "link_topic", "forward_topic", "replan_topic":
					links = append(links, a.Target)
				}
			}
			if len(links) == 1 {
				valid = true
				p.Target = links[0]
			}
		}
		if p.At != "" {
			now := s.now()
			until, ok := agenttools.ScheduleTime(p.At, now)
			valid = valid && ok && until.After(now.Add(15*time.Second))
		}
		if p.TaskID != "" {
			task, ok := s.scope.task(p.TaskID)
			valid = valid && ok && !task.Main && task.Topic == cmp.Or(p.Target, s.scope.Current)
		}
		for _, m := range s.scope.Monitors {
			if m.Topic == cmp.Or(p.Target, s.scope.Current) && (strings.EqualFold(m.Title, p.Title) || strings.EqualFold(m.Detail, p.Detail)) {
				valid = false
			}
		}
		if err != nil || !valid {
			return s.toolResult(f, false, "Choose one topic with no matching monitor, a public question and an end time. Numeric conditions need a positive decimal string and exact unit.")
		}
	case "hint_dreamer":
		if err != nil || !s.scope.allows(p.Tool) || s.contextLookup == nil || !agenttools.Quotes(s.scope.owner, p.Detail) {
			return s.toolResult(f, false, "Quote a phrase from this owner turn in an eligible topic.")
		}
	case "propose_workflow":
		if err != nil || s.invoke == nil || slices.ContainsFunc(s.proposals, func(prev agenttools.Proposal) bool { return prev.Tool == "propose_workflow" }) {
			return s.toolResult(f, false, "Draft a single plan with two to six account, tool and detail objects after listing permitted tools.")
		}
		if slices.Contains(s.scope.ActiveWorkflows, cmp.Or(p.Target, s.scope.Current)) {
			return s.toolResult(f, false, "This project has a running workflow. Help the owner finish or stop it before starting another.")
		}
		created := 0
		for _, a := range s.proposals {
			if a.Tool == "create_topic" {
				created++
			}
		}
		if s.scope.Current == "Main Chat" && ((p.Target == "" || !slices.Contains(s.scope.Topics, workTarget{ID: p.Target})) && (p.Target != "" || created != 1)) || s.scope.Current != "Main Chat" && p.Target != "" && p.Target != s.scope.Current {
			return s.toolResult(f, false, "Use an existing project or create the project first.")
		}
		raw, e := s.invoke(turn.ToolQuery{Action: "list_mcp_tools"})
		var accounts []turn.ToolAccount
		if e != nil || json.Unmarshal([]byte(raw), &accounts) != nil {
			return s.toolResult(f, false, "Could not verify the connected accounts.")
		}
		for _, item := range agenttools.WorkflowPlan(p.Detail) {
			if !slices.ContainsFunc(accounts, func(a turn.ToolAccount) bool {
				return a.ID == item.Account && (slices.Contains(a.Read, item.Tool) || slices.Contains(a.Review, item.Tool))
			}) {
				return s.toolResult(f, false, "Choose only an account and tool listed together in list_mcp_tools.")
			}
		}
	case "propose_skill":
		if err != nil || s.contextLookup == nil || !slices.ContainsFunc(s.scope.prior, func(text string) bool { return agenttools.Quotes(text, p.Reference) }) || slices.ContainsFunc(s.proposals, func(prev agenttools.Proposal) bool { return prev.Tool == "propose_skill" }) {
			return s.toolResult(f, false, "Skip this suggestion unless the earlier owner request is quoted exactly.")
		}
	case "prioritize_today":
		if err != nil || !agenttools.Quotes(s.scope.owner, p.Detail) || !slices.Contains(s.dayMoves[p.Target], p.Status) {
			return s.toolResult(f, false, "Read today first. Only use the available moves for this task and quote the owner’s instruction.")
		}
	case "plan_task":
		if err != nil || !s.canPlan(p) {
			return s.toolResult(f, false, "Use a listed open task or an exact new task title, with distinct known prerequisites or one visible same-topic trigger. No cycles. Automated steps require a ready-to-use brief and a topic. In Quiet mode only plan manual steps.")
		}
	case "track_commitment":
		now := s.now()
		due, ok := agenttools.CommitmentTime(p.At, now)
		known, second := p.Integration == "", p.AlsoWatch == ""
		for _, c := range s.scope.Connectors {
			known = known || c.ID == p.Integration
			second = second || c.ID == p.AlsoWatch
		}
		if err != nil || !known || !second || !p.WatchRequested(s.scope.owner) || !ok || !due.After(now) || p.Target != "" && !slices.Contains(s.scope.Topics, workTarget{ID: p.Target}) {
			return s.toolResult(f, false, "Choose a future time, an optional listed topic and a connected source with a distinct reference, or neither. A second watch needs both service names and the reference in the owner message.")
		}
	case "revise_commitment", "resolve_commitment":
		if err != nil || !agenttools.Quotes(s.scope.owner, p.Detail) || !slices.Contains(s.scope.Commitments, workTarget{ID: p.Target}) {
			return s.toolResult(f, false, "Use a listed open commitment and a verbatim excerpt of the owner’s instruction.")
		}
	case "set_delivery":
		found := false
		for _, c := range s.scope.Connectors {
			if c.ID == p.Integration {
				found = true
			}
		}
		if err != nil || !found {
			return s.toolResult(f, false, "Choose an available connector and supported delivery option.")
		}
	case "create_watch":
		seen := map[string]bool{}
		for _, c := range s.scope.Connectors {
			if c.ID == "homeassistant" {
				for _, r := range c.Resources {
					seen[r.ID] = true
				}
			}
		}
		for _, expr := range p.Expressions(p.Conditions) {
			if !seen[agenttools.WatchEntity(expr)] {
				return s.toolResult(f, false, "Look up each exact entity first using search_home.")
			}
		}
		if err != nil {
			return s.toolResult(f, false, "Use one to eight conditions like sensor.room > 23 and optional durations up to 720h.")
		}
	case "set_attention":
		if err != nil || p.Attention == nil || !s.scope.allows(params.Tool) || !agenttools.Quotes(s.scope.owner, p.Detail) {
			return s.toolResult(f, false, "Quote the owner and supply one complete rule or schedule.")
		}

		edit := p.Attention
		if edit.Person != "" && !strings.Contains(strings.ToLower(p.Detail), strings.ToLower(edit.Person)) {
			return s.toolResult(f, false, "Use the exact person named by the owner in this correction.")
		}
		if s.scope.Current != "Main Chat" && edit.Alert != "reply" {
			return s.toolResult(f, false, "Only the quoted alert can be corrected here. Set shared rules in Main Chat.")
		}
		if edit.Mode == "classify" {
			if edit.Alert == "reply" && s.scope.ReplyContext["alert"] != "reply" || edit.Alert != "reply" && !s.alertRefs[edit.Alert] {
				return s.toolResult(f, false, "Reply to a single connector notification or look up the delivered alert first.")
			}
		}
		if a := s.scope.Attention; a != nil {
			hours := a.HoursSet
			_, known := a.Areas[edit.Area]
			for _, prev := range s.proposals {
				if prev.Attention != nil {
					hours = hours || prev.Attention.Mode == "hours"
					known = known || prev.Attention.Area == edit.Area
				}
			}
			if edit.Mode == "classify" && !known {
				return s.toolResult(f, false, "Use a configured area. For a new one, establish its rule first.")
			}
			if !hours && (edit.Mode == "work" || edit.Mode == "work_briefs" || edit.Mode == "personal") {
				return s.toolResult(f, false, "Work hours are unconfirmed. Find the owner’s schedule or ask for it before setting this rule.")
			}
		}
	case "rate_update":
		if err != nil || !s.scope.allows(p.Tool) || !agenttools.Quotes(s.scope.owner, p.Detail) {
			return s.toolResult(f, false, "Quote the owner's words about one received update and choose helpful or dismissed.")
		}
		if p.Target == "reply" && s.scope.ReplyContext["alert"] != "reply" || p.Target != "reply" && !s.receivedRefs[p.Target] {
			return s.toolResult(f, false, "Find the update with search_context kind alerts in this turn and use its ref. Skip it if several could be meant.")
		}
	case "save_memory":
		if err != nil || !s.scope.allows(p.Tool) {
			return s.toolResult(f, false, "Use an available memory section and a short fact.")
		}
		if p.At != "" {
			if _, ok := agenttools.NoteExpiry(p.At, s.localNow()); !ok || p.Scope == "global" {
				return s.toolResult(f, false, "Use the last date this holds, within a year. Omit it for a lasting fact or a global preference.")
			}
		}
		if question := s.reviewNotes(p); question != "" {
			return s.toolResult(f, false, question)
		}
		if p.Target != "" && !s.openedHere[p.Target] {
			return s.toolResult(f, false, "Find the outdated note's text in this conversation's notebook with memory_search. Then pass its exact ref, or omit target.")
		}

		if p.Section == "identity" && s.scope.Current != "Main Chat" && p.Scope != "global" {
			return s.toolResult(f, false, "Assistant role is global. Use scope global for an explicitly stated lasting role or skip it.")
		}
		evidence := s.scope.owner
		// A direct text answer is wrapped with its question for inference.
		// The store independently checks the original answer at commit.
		if strings.HasPrefix(evidence, "Response to “") {
			if _, answer, ok := strings.Cut(evidence, "”. Feedback: "); ok {
				evidence = answer
			}
		}
		if p.Scope == "global" {
			section, ok := p.GlobalMemorySection(evidence)
			if !ok {
				return s.toolResult(f, false, "For a standing preference choose its subject and copy the complete current message verbatim, including exceptions. For a mixed reply use section core and quote only a complete lasting clause, exactly including its opening words, for review. Keep amounts and one-off answers local. Skip uncertain saves.")
			}
			p.Section = section
		}
	case "set_topic_context":
		prior := s.scope.prior
		if s.scope.Current == "Main Chat" {
			prior = nil
		}
		validTarget := p.Target != "" && (s.scope.Current == "Main Chat" || p.Target == s.scope.Current) && slices.Contains(s.scope.Topics, workTarget{ID: p.Target})
		if p.Target == "" && s.scope.Current == "Main Chat" {
			created := 0
			for _, a := range s.proposals {
				if a.Tool == "create_topic" {
					created++
				}
			}
			validTarget = created == 1
		}
		if err != nil || !validTarget || !p.ContextEvidence(s.scope.owner, prior) {
			return s.toolResult(f, false, "Use a listed topic and an exact owner excerpt. Earlier statements in this topic can support suggestions only.")
		}
	case "link_context":
		available := p.Integration == ""
		for _, account := range s.scope.Connectors {
			if account.ID == p.Integration {
				available = account.ID != "homeassistant" || slices.ContainsFunc(account.Resources, func(r turn.SnapshotItem) bool { return r.ID == p.Reference })
			}
		}
		if err != nil || !p.LinkEvidence(s.scope.owner) || !available || p.Target != "" && !slices.Contains(s.scope.Topics, workTarget{ID: p.Target}) {
			return s.toolResult(f, false, "Only store an owner-stated name and reference. For a Home Assistant link look up the device first.")
		}
	case "create_topic":
		if err != nil || !slices.Contains(agenttools.TopicChoices(s.scope.Initiative), p.Background) ||
			s.scope.Task != "" && (p.Background == "research" || p.Background == "followup") {
			return s.toolResult(f, false, "Choose an available background option. For none omit detail. For ask or research supply one single-line detail up to 240 characters. Only followup takes a future at and detail. Retry just this call.")
		}
		if p.Background == "followup" {
			now := s.now()
			if when, ok := agenttools.ScheduleTime(p.At, now); !ok || !when.After(now) || !when.Before(now.Add(7*24*time.Hour)) {
				return s.toolResult(f, false, "Choose a future follow-up within seven days or skip the check.")
			}
		}
	case "replan_topic":
		if p.Reference != "" && (s.scope.Current == "Main Chat" || !agenttools.Quotes(s.scope.owner, p.Reference)) {
			return s.toolResult(f, false, "Omit reference unless the owner stated this exact reason in this topic.")
		}
		if err != nil || !slices.Contains(s.scope.Topics, workTarget{ID: p.Target}) || s.scope.Current != "Main Chat" && p.Target != s.scope.Current {
			return s.toolResult(f, false, "Use one visible topic, a short decision label, a shareable confirmed fact and optional affected IDs.")
		}
		var searches int
		for _, a := range p.Adjustments {
			idx := slices.IndexFunc(s.scope.ProjectWork, func(w projectWork) bool { return w.ID == a.ID && w.Topic == p.Target })
			if idx < 0 || a.Brief != "" && !s.scope.allows("research_topic") {
				return s.toolResult(f, false, "Use only listed projectWork IDs for this topic. In Quiet mode omit replacement briefs.")
			}
			if s.scope.ProjectWork[idx].Kind == "research" && a.Brief != "" {
				searches++
			}
		}
		if searches > 1 {
			return s.toolResult(f, false, "Combine related public research into one replacement brief.")
		}
	case "forward_topic":
		if err != nil || !slices.Contains(s.scope.Topics, workTarget{ID: p.Target}) {
			return s.toolResult(f, false, "Use an active listed topic UUID and one short project fact up to 240 characters. Skip if unsure.")
		}
	case "research_topic":
		target := p.Target
		linked := map[string]bool{}
		busy := false
		for _, prev := range s.proposals {
			switch prev.Tool {
			case "link_topic", "forward_topic", "replan_topic":
				linked[prev.Target] = true
				if p.Target == "" && s.scope.Current == "Main Chat" {
					target = prev.Target
				}
			}
		}
		if p.Target == "" && s.scope.Current != "Main Chat" {
			target = s.scope.Current
		}
		for _, sc := range s.scope.Schedules {
			if sc.Kind == "research" && sc.Topic == target && strings.EqualFold(sc.Detail, p.Detail) {
				busy = true
			}
		}
		if busy {
			return s.toolResult(f, false, "Research already pending. If the new information changes that search, revise its public brief with update_schedule. Otherwise leave it alone.")
		}
		if err != nil || p.Target != "" && !slices.Contains(s.scope.Topics, workTarget{ID: p.Target}) || p.Target == "" && s.scope.Current == "Main Chat" && len(linked) != 1 {
			return s.toolResult(f, false, "Use a single-line brief up to 240 characters. Link one existing topic first, or target a listed topic UUID. For new projects choose research inside create_topic.")
		}
		if s.scope.Current == "Main Chat" {
			// Later links must not change the destination accepted here.
			p.Target = target
		}
	case "schedule_reminder", "schedule_followup", "schedule_recurring_task", "update_schedule", "cancel_schedule":
		now := s.now()
		due, ok := agenttools.ScheduleTime(p.At, now)
		if p.StopWhen != "" && (s.scope.Initiative != "Proactive" || s.scope.Task != "" || !due.Before(now.Add(7*24*time.Hour))) {
			return s.toolResult(f, false, "Autonomous checks require Proactive and a time within seven days.")
		}
		if err != nil || p.At != "" && (!ok || !due.After(now)) {
			return s.toolResult(f, false, "Invalid schedule. Use a future RFC3339 timestamp with offset or duration like 10m, a single line of at most 240 characters, and daily or weekly for recurring tasks.")
		}
		if p.Tool == "cancel_schedule" || p.Tool == "update_schedule" {
			if p.Tool == "update_schedule" && slices.ContainsFunc(s.scope.Tasks, func(t taskTarget) bool { return t.Plan != nil && t.Plan.Schedule == p.Target }) {
				return s.toolResult(f, false, "This check belongs to a task plan. Edit its brief with plan_task or cancel the check.")
			}
			found := false
			for _, sc := range s.scope.Schedules {
				if sc.ID == p.Target && (!sc.Running || p.Tool == "cancel_schedule") {
					found = true
				}
			}
			for _, prev := range s.proposals {
				if prev.Target == p.Target && (prev.Tool == "update_schedule" || prev.Tool == "cancel_schedule") {
					found = false
				}
			}
			if !found {
				return s.toolResult(f, false, "Schedule unavailable for this change. Use one change per listed schedule ID.")
			}
		} else if p.Target != "" && !slices.Contains(s.scope.Topics, workTarget{ID: p.Target}) {
			return s.toolResult(f, false, "Use a listed topic UUID or omit target for this conversation or the newly linked topic.")
		}
	}
	// A bad progress update is a tool error, not a broken RPC. Let the
	// model correct just that call. The store still checks revisions at commit.
	if (p.Tool == "start_worker" || p.Tool == "review_together" || p.Tool == "message_worker") && p.At != "" {
		now := s.now()
		if at, ok := agenttools.ScheduleTime(p.At, now); !ok || !at.After(now) || !at.Before(now.Add(7*24*time.Hour)) {
			return s.toolResult(f, false, "Choose a future check within seven days.")
		}
	}
	var targets []workTarget
	var hint string
	switch params.Tool {
	case "route_topic":
		if err != nil || p.Detail != "" && !agenttools.Quotes(s.scope.owner, p.Detail) {
			return s.toolResult(f, false, "Use a listed topic ID. Omit detail for the whole request or copy only its exact project excerpt.")
		}
		targets, hint = s.scope.Topics, "Choose the matching active project."
	case "message_worker", "cancel_worker":
		targets, hint = s.scope.Workers, "Use one listed live worker id."
	case "use_browser", "message_browser":
		if err != nil || !s.scope.allows(p.Tool) {
			return s.toolResult(f, false, "Give the goal in one line of at most 1024 characters. Continue only a listed job.")
		}
		// The text ends up on a website, so it follows the rule for a search.
		if s.privateBrief(p.Title, p.Detail) {
			return s.toolResult(f, false, "This repeats text from a connected app, a file or a note, or has nothing to do with what the owner said. A website would see it. Keep to what the owner said here, or ask them first.")
		}
		if p.Tool == "message_browser" {
			targets, hint = s.scope.Browser.Runs, "Use one listed browser job id."
		}
	case "stop_browser":
		if s.scope.Browser != nil {
			targets = s.scope.Browser.Runs
		}
		hint = "Use one listed browser job id."
	case "review_together":
		if err != nil {
			return s.toolResult(f, false, "No reviews started. Retry with 2–4 distinct single-line questions in parts (max 240 characters each). Shorten detail to one line of essential shared facts (max 1024 characters). Keep any requested return time in at. Omit all other fields.")
		}
	case "start_worker":
		if p.Section != "" {
			book, category, _ := strings.Cut(p.Section, ":")
			if s.memory == nil || !slices.Contains(s.memory.Books, book) || !slices.Contains(s.memory.Categories, category) {
				return s.toolResult(f, false, "Choose a section you can access here or omit it.")
			}
		}
		if p.Title != "" && !strings.Contains(s.scope.owner, p.Title) {
			return s.toolResult(f, false, "Pass only an exact excerpt of this request.")
		}
		for _, ref := range p.Refs {
			if !s.opened[ref] {
				return s.toolResult(f, false, "Only grant a specific note you opened in this attempt.")
			}
		}
	case "capture_record":
		if err != nil || p.Record == nil {
			return s.toolResult(f, false, "Use one record with a free-form kind, state, literal title and quotes. Omit empty fields and avoid invented values.")
		}
		if p.Target != "" && (!slices.Contains(s.scope.Topics, workTarget{ID: p.Target}) || s.scope.Current != "Main Chat" && s.scope.Current != p.Target) {
			return s.toolResult(f, false, "Choose a visible project, or omit target for the current project or to leave unfiled.")
		}
		if r := p.Record; r.Previous != "" && !slices.Contains(s.readRecords, r.Previous) {
			return s.toolResult(f, false, "Use inspect_records in the current topic for the exact prior ID. Otherwise omit previous and supply the document reference.")
		}
		if id := p.Record.Task; id != "" {
			task, known := s.scope.task(id)
			if !known || p.Target != "" && task.Topic != p.Target {
				return s.toolResult(f, false, "Use only the matching open task ID in this project, or omit task.")
			}
		}
		if id := p.Record.Commitment; id != "" && !slices.Contains(s.scope.Commitments, workTarget{ID: id}) {
			return s.toolResult(f, false, "Use a listed commitment ID, or omit commitment.")
		}
		if p.Record.PriceSource != "" && !slices.ContainsFunc(s.scope.ProjectWork, func(item projectWork) bool { return item.ID == p.Record.PriceSource && item.Kind == "research" }) {
			return s.toolResult(f, false, "Use a previously completed public research ID only, or omit priceSource.")
		}
		if s.records != nil && !s.checkedRecords && (p.Record.Start != "" || p.Record.End != "" || p.Record.Correction) {
			return s.toolResult(f, false, "First use inspect_records to compare related dates and check the owner's intent. Then retry with question only for a genuine unresolved conflict.")
		}
		text := s.scope.owner
		if s.file != nil {
			text = s.file.Source()
		}
		if s.problem = p.Record.CiteProblem(text); s.problem != "" {
			return s.toolResult(f, false, "Use complete verbatim quotes from this source, one per page or passage. Include the exact title, reference and fact values. If there is no readable text, ask the owner.")
		}
	case "record_costs", "set_constraints", "compare_plan":
		valid := p.Target != "" && slices.Contains(s.scope.Topics, workTarget{ID: p.Target}) && (s.scope.Current == "Main Chat" || p.Target == s.scope.Current)
		if p.Target == "" {
			valid = s.scope.Current != "Main Chat"
			if !valid {
				targets := map[string]bool{}
				for _, a := range s.proposals {
					switch a.Tool {
					case "link_topic", "forward_topic", "replan_topic":
						targets[a.Target] = true
					case "create_topic":
						targets[""] = true
					}
				}
				valid = len(targets) == 1
			}
		}
		if params.Tool == "compare_plan" {
			if err != nil || !valid {
				return s.toolResult(f, false, "Choose one project. For priced alternatives include netChange, e.g. CHF 15 or CHF -30, and itemize all changes as estimates. For quick questions answer directly.")
			}
			items, people := s.comparisonBasis(p.Target)
			if net, ok := p.Alternative.NetChange(items, people); !ok || p.NetChange != net {
				return s.toolResult(f, false, "Comparison not saved. Use the current budget and exact expense titles. Include every saving and extra in cost lines, with the correct signed netChange for the whole group. If the basis is missing or this is advice, answer in chat only.")
			}
			if p.Alternative.Missing != nil && s.scope.Initiative == "Quiet" {
				return s.toolResult(f, false, "Public price checks are off. Compare only known costs.")
			}
		}
		if params.Tool == "record_costs" && (err != nil || p.Budget == nil || !p.Budget.StatedIn(s.scope.owner) || !valid || !agenttools.Quotes(s.scope.owner, p.Detail)) {
			return s.toolResult(f, false, "Use one project and only amounts with exact currency quotes from this message. Include one verbatim excerpt. If an amount such as 1.299 could mean two values, ask which.")
		}
		if err != nil || !valid || !agenttools.Quotes(s.scope.owner, p.Detail) {
			return s.toolResult(f, false, "Choose a single active project. Use only explicit owner constraints with a verbatim excerpt. Keep amount, currency and pricing basis together, and provide both ISO dates.")
		}
	case "save_shortlist":
		if err != nil || p.List == nil || !p.List.StatedIn(s.scope.owner) {
			return s.toolResult(f, false, "Include only options named in the current owner message, with exact currency quotes. If an amount such as 1.299 could mean two values, ask which. Use research_topic for public comparisons.")
		}
	case "save_document":
		if p.Target != "" && (!slices.Contains(s.scope.Documents, workTarget{ID: p.Target}) || slices.ContainsFunc(s.proposals, func(prev agenttools.Proposal) bool { return prev.Tool == "save_document" && prev.Target == p.Target })) {
			return s.toolResult(f, false, "Revise one listed document at most once. Use its exact ID.")
		}
	case "update_topic":
		targets, hint = s.scope.Topics, agenttools.TopicUpdate
	case "update_task", "run_task":
		task, known := s.scope.task(p.Target)
		if err != nil || !known {
			return s.toolResult(f, false, "Update rejected. "+agenttools.TaskUpdate+" Correct only this call or skip it and answer without claiming the update.")
		}
		if p.Tool == "run_task" && task.Plan != nil && (task.Plan.Mode != "manual" || !task.Plan.Ready) {
			return s.toolResult(f, false, "That task already has an automatic plan or unfinished prerequisites. Do not start it separately.")
		}
	}
	if hint != "" && (err != nil || !slices.Contains(targets, workTarget{ID: p.Target})) {
		return s.toolResult(f, false, "Update rejected. "+hint+" Correct only this call or skip it and answer without claiming the update.")
	}
	if err != nil {
		return s.decline(f)
	}
	// The task stays running until its actions commit. Its own topic is busy
	// even when the archive is the first tool call.
	if p.Tool == "update_topic" && p.State == "archived" && s.scope.Task != "" && p.Target == s.scope.Current {
		return s.toolResult(f, false, "This task is still running. Keep its topic active until the task is finished.")
	}
	actions := append(s.proposals, p)
	if s.scope.archiveConflict(actions) {
		return s.toolResult(f, false, "This call conflicts with archiving the topic. Only the earlier actions were accepted. Keep pending work in an active topic.")
	}
	if p.Tool == "ask_feedback" {
		if s.asked {
			return errors.New("multiple owner questions")
		}
		s.asked = true
	}
	s.proposals = actions
	s.progress(turn.Preparing)
	const taskQuestion = "Your question stays with the task in this conversation."
	result := "This internal action commits automatically with your final reply. Confirm it naturally in past tense. No approval is needed."
	switch p.Tool {
	case "save_memory":
		if p.Scope == "global" {
			result = "Global preference saved for future conversations. Do not describe it as limited to this project."
		}
		if agenttools.ProfileSection(p.Section) {
			result = "Preference proposed for owner review in the selected notebook in Memory. It is not active until confirmed."
		}
	case "show_card":
		result = "The app shows the card. Give only the takeaway in plain text."
	case "present":
		result = "The app displays the view inline. Give the takeaway in plain text. Do not repeat the table."
	case "route_topic":
		result = "The request will run inside that topic with its existing context. Confirm the handoff in one short sentence. The app adds a link. Do not do the work here, repeat the question or claim an outcome."
	case "start_worker", "review_together":
		result = "Private investigation accepted. No result yet."
		if len(p.Parts) > 0 {
			result = "All independent reviews accepted. They start now and return together for one consolidated recommendation. Acknowledge briefly. Do not substitute your own analysis."
		}
	case "use_browser":
		result = "The browser starts with your reply. A card below it shows each step, and its complete result arrives here as a message of its own. Say in one short sentence what you are starting. You know no result yet."
	case "message_browser":
		result = "The browser job gets this with your reply and goes on. Confirm in one short sentence. You know no result yet."
	case "stop_browser":
		result = "The browser job stops with your reply."
	case "hint_dreamer":
		result = "Flagged for private review. Do not claim a memory was saved."
	case "propose_workflow":
		result = "Draft saved in the project Tasks inspector. Briefly describe the plan. Nothing has run. The owner must start it and approve each step."
	case "propose_skill":
		result = "The owner can review this suggested procedure in For You. It has no effect until enabled. Do not claim it is saved or repeat it."
	case "capture_record":
		result = "Evidence received. Briefly summarize the outcome by name. Keep reference numbers, confirmation codes and IDs out of chat unless requested. Wait for the card before claiming a task, budget or reminder changed. Never promise an external action."
		if !p.Record.Supported() || p.Record.Question != "" {
			result += " This needs owner review. Point to the project change card. Do not ask the question again."
		}
	case "record_booking":
		result = "This date will be stored locally. Do not claim a calendar change. If dates disagree Waddleby asks the owner which one is right. Do not ask it again."
	case "compare_plan":
		result += " The current plan stays unchanged."
		if p.NetChange != "" {
			result += " Use the verified group cost change in your reply: " + p.NetChange + "."
		}
	case "monitor_topic":
		result += " The first public check is scheduled. Conditions and results stay in the topic. Never claim an observed price yet."
	case "plan_task":
		result += " This is a dependency, not a result. When prerequisites are complete the task follows its plan once. Never claim it ran."
	case "replan_topic":
		result += " Keep the detailed change in the project. In Main Chat confirm the change briefly. Waddleby adds the topic link. A refresh is pending, not a finished result."
	case "forward_topic":
		result += " Waddleby adds the topic link and note. No search has been requested by this call."
	case "research_topic":
		if p.Confirm {
			result = heldSearch
			break
		}
		result += " Progress and results appear in the research topic. When handing off from Main Chat, Waddleby adds the topic link. Confirm briefly and leave research details and questions in the topic."
	case "create_topic", "link_topic":
		switch p.Background {
		case "ask":
			if s.scope.Task != "" {
				result += " " + taskQuestion + " Wait for an answer."
			} else {
				result += " Your question goes into the new topic. Wait for an answer."
			}
		case "research":
			if p.Confirm {
				result = heldSearch
				break
			}
			result += " Research will run separately. You may also ask one useful question in the new topic via ask_feedback. Never repeat this search."
		case "followup":
			result += " The background job and its card are included. Do not call another tool for it."
		}
		result += " Waddleby attaches a clickable topic link below your reply. Write only one short, friendly sentence. Omit links, lists and follow-up questions."
	case "pass_on":
		result = "It goes to that work with your reply. Say in one short sentence that you passed it on. Do not say that anything is already changed or stopped."
	case "ask_feedback":
		route := "Your question stays in this conversation."
		if s.scope.Task != "" {
			route = taskQuestion
		} else if s.scope.Current == "Main Chat" {
			route = "A single topic link from Main Chat places the question inside that topic."
		}
		result = "Question recorded. " + route + " Do not repeat it in your reply. Wait for the owner’s answer. No permission granted."
	}
	return s.toolResult(f, true, result)
}

const heldSearch = "Accepted, but no search starts yet. The brief contains text that did not come from the owner, so the app shows it and asks first. Say in one short sentence that the search waits for their OK. Do not repeat the question."

// quotesOwner lists the tools whose detail must repeat the owner's own words.
func quotesOwner(tool string) bool {
	switch tool {
	case "set_attention", "rate_update", "prioritize_today", "revise_commitment", "resolve_commitment", "hint_dreamer":
		return true
	}
	return false
}

func (s *session) toolResult(f frame, success bool, result string, images ...[]byte) error {
	if !success && s.problem != "" {
		result = s.problem + " " + result
	}
	s.toolFailed = !success
	s.toolResponse = result
	s.readBytes += len(result)
	if !success && s.trace != nil && len(s.trace.Calls) > 0 {
		s.trace.Rejected = append(s.trace.Rejected, s.trace.Calls[len(s.trace.Calls)-1])
		// Only fixed protocol guidance is returned on rejection.
		s.trace.Reasons = append(s.trace.Reasons, result)
	}
	items := []object{{"type": "inputText", "text": result}}
	for _, jpeg := range images {
		items = append(items, object{"type": "inputImage", "imageUrl": jpegURL(jpeg)})
	}
	return s.send(object{"id": f.ID, "result": object{"success": success, "contentItems": items}})
}
