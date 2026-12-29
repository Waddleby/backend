package chat

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/agenttools"
)

// WorkItem is one thing Pip does for the owner, whichever engine runs it. It
// is derived on every read. A stored copy of the state could disagree with it.
type WorkItem struct {
	ID      string      `json:"id"`
	Kind    string      `json:"kind"`
	Topic   string      `json:"topicId"`
	Title   string      `json:"title"`
	Group   string      `json:"group"`
	Phase   string      `json:"phase"`
	Line    string      `json:"line,omitempty"`
	Next    *time.Time  `json:"nextAt,omitempty"`
	Repeat  string      `json:"repeat,omitempty"`
	Prompt  string      `json:"promptId,omitempty"`
	Message string      `json:"messageId,omitempty"`
	Actions WorkActions `json:"actions,omitzero"`
	at      time.Time
}

// WorkActions are complete commands. A client sends one as it is, so it never
// has to know which engine an item belongs to.
type WorkActions struct {
	Stop   *WorkAction `json:"stop,omitempty"`
	Reopen *WorkAction `json:"reopen,omitempty"`
	Check  *WorkAction `json:"check,omitempty"`
	Done   *WorkAction `json:"done,omitempty"`
	Start  *WorkAction `json:"start,omitempty"`
	// Final marks a stop that Reopen cannot undo. Ask before sending it.
	Final bool `json:"final,omitzero"`
}

type WorkAction struct {
	Action string `json:"action"`
	Target string `json:"target"`
	Rev    int64  `json:"rev"`
}

const (
	needsOwner = "needs"
	inProgress = "progress"
	toDo       = "todo"
	closedWork = "closed"
)

// workFacts holds what the list needs beyond the public workspace records.
type workFacts struct {
	Tasks map[string]struct {
		Outcome  string     `json:"outcome"`
		Wake     *time.Time `json:"wakeAt"`
		Accepted bool       `json:"accepted"`
	} `json:"tasks"`
	Changed map[string]time.Time `json:"changed"`
	Links   map[string]string    `json:"links"`
	Runs    map[string]string    `json:"runs"`
	Stopped []Schedule           `json:"stopped"`
	Workers []struct {
		ID      string     `json:"id"`
		Topic   string     `json:"topicId"`
		Message string     `json:"messageId"`
		Label   string     `json:"label"`
		State   string     `json:"state"`
		Asking  bool       `json:"asking"`
		Prompt  string     `json:"promptId"`
		Rev     int64      `json:"rev"`
		Wake    *time.Time `json:"wakeAt"`
		At      time.Time  `json:"at"`
	} `json:"workers"`
	Browser []struct {
		ID      string    `json:"id"`
		Topic   string    `json:"topicId"`
		Message string    `json:"messageId"`
		Title   string    `json:"title"`
		State   string    `json:"state"`
		Step    string    `json:"step"`
		Expired bool      `json:"expired"`
		Rev     int64     `json:"rev"`
		At      time.Time `json:"at"`
	} `json:"browser"`
	Beside []struct {
		ID    string    `json:"id"`
		Topic string    `json:"topicId"`
		Asked string    `json:"asked"`
		Rev   int64     `json:"rev"`
		At    time.Time `json:"at"`
	} `json:"beside"`
}

const workFactRows = `(SELECT jsonb_strip_nulls(jsonb_build_object(
 'tasks',(SELECT jsonb_object_agg(id,jsonb_build_object('outcome',outcome,'wakeAt',date_trunc('second',wake_at),'accepted',accepted_at IS NOT NULL)) FROM chat_tasks
   WHERE outcome<>'' OR wake_at IS NOT NULL OR accepted_at IS NOT NULL),
 'changed',(SELECT jsonb_object_agg(id,date_trunc('second',at)) FROM (
   SELECT id,updated_at AS at FROM chat_tasks UNION ALL SELECT id,coalesce(resolved_at,created_at) FROM chat_requests
   UNION ALL SELECT id,updated_at FROM chat_commitments) x WHERE at>now()-interval '30 days'),
 'links',(SELECT jsonb_object_agg(id,message_id) FROM (SELECT * FROM (SELECT DISTINCT ON (l.schedule_id) l.schedule_id AS id,l.message_id FROM chat_schedule_links l
   JOIN chat_schedules s ON s.id=l.schedule_id AND NOT s.cancelled JOIN messages m ON m.id=l.message_id AND m.erased_at IS NULL ORDER BY l.schedule_id,m.created_at) checks
   UNION ALL SELECT * FROM (SELECT DISTINCT ON (l.task_id) l.task_id,l.message_id FROM task_log l JOIN messages m ON m.id=l.message_id AND m.erased_at IS NULL ORDER BY l.task_id,l.n) tasks) first),
 'runs',(SELECT jsonb_object_agg(s.id,r.outcome) FROM chat_schedules s CROSS JOIN LATERAL (SELECT outcome FROM chat_schedule_runs
   WHERE schedule_id=s.id AND outcome<>'running' ORDER BY started_at DESC,id LIMIT 1) r WHERE s.kind='recurring' AND NOT s.cancelled),
 'stopped',(SELECT jsonb_agg(jsonb_build_object('id',id,'topicId',topic_id,'kind',kind,'detail',detail,'cadence',cadence,'zone',zone,'rev',rev,'dueAt',date_trunc('second',stopped_at)))
   FROM chat_schedules WHERE kind='recurring' AND cancelled AND NOT superseded AND assistant_check IS NULL AND stopped_at>now()-interval '14 days'),
 'browser',(SELECT jsonb_agg(jsonb_build_object('id',b.id,'topicId',b.topic_id,'messageId',b.message_id,'title',b.title,'state',b.state,'step',b.step,'expired',b.waits_for='again','rev',b.rev,
   'at',date_trunc('second',b.updated_at)) ORDER BY b.created_at)
   FROM browser_runs b JOIN topics t ON t.id=b.topic_id AND t.state='active' WHERE b.state IN ('queued','running','waiting')
   AND (b.asker='' OR b.asker='task' AND b.state='waiting')),
 'beside',(SELECT jsonb_agg(jsonb_build_object('id',m.id,'topicId',m.topic_id,'asked',left(regexp_replace(m.body,'\s+',' ','g'),160),'rev',m.rev,'at',date_trunc('second',e.moved_at)) ORDER BY e.moved_at)
   FROM chat_entries e JOIN messages m ON m.id=e.message_id JOIN topics t ON t.id=m.topic_id AND t.state='active' WHERE e.state='running' AND e.conversation=e.message_id AND m.erased_at IS NULL),
 'workers',(SELECT jsonb_agg(jsonb_build_object('id',j.id,'topicId',j.topic_id,'messageId',j.origin_id,'label',j.routing_label,'rev',j.revision,'promptId',r.id,
   'asking',e.state IN ('queued','running'),'state',CASE WHEN c.question_id IS NULL AND e.state='failed' THEN 'failed' ELSE j.state END,
   'wakeAt',CASE WHEN j.state='queued' AND j.ready_at>now() THEN date_trunc('second',j.ready_at) END,'at',date_trunc('second',j.updated_at)) ORDER BY j.updated_at DESC)
   FROM agent_jobs j JOIN topics t ON t.id=j.topic_id AND t.state='active'
   LEFT JOIN agent_callbacks c ON c.job_id=j.id AND c.revision=j.revision AND c.action='ask_owner' AND j.state='waiting'
   LEFT JOIN chat_entries e ON e.message_id=c.message_id LEFT JOIN chat_requests r ON r.message_id=c.question_id AND r.state='pending'
   WHERE j.kind='worker' AND j.parent_id IS NULL AND j.review_part IS NULL
   AND j.expires_at>now() AND j.state IN ('queued','running','waiting','ready','failed')))))`

func workItems(w *Workspace, facts workFacts) []WorkItem {
	archived := map[string]bool{}
	for _, t := range w.Topics {
		archived[t.ID] = t.Archived
	}
	items := []WorkItem{}
	add := func(item WorkItem) {
		if item.Group != closedWork && archived[item.Topic] {
			return
		}
		if item.at.IsZero() {
			item.at = facts.Changed[item.ID]
		}
		items = append(items, item)
	}
	asked := map[string]Request{}
	for _, r := range w.Requests {
		if r.State == "pending" && r.Task != "" {
			asked[r.Task] = r
		}
	}
	planned := map[string]bool{}
	for _, t := range w.Tasks {
		if t.Plan != nil && t.Plan.Schedule != "" {
			planned[t.Plan.Schedule] = true
		}
		add(taskItem(t, asked[t.ID], facts))
	}
	for _, c := range w.Commitments {
		item := commitmentItem(c)
		item.at = facts.Changed[c.ID]
		add(item)
	}
	// A private check and the question it asked are one item too.
	checks := map[string]string{}
	for _, j := range facts.Workers {
		if j.Prompt != "" {
			checks[j.Prompt] = j.ID
		}
	}
	for _, r := range w.Requests {
		if r.Task == "" && checks[r.ID] == "" {
			if item, ok := requestItem(r); ok {
				add(item)
			}
		}
	}
	for _, s := range w.Schedules {
		if !s.Managed && !planned[s.ID] {
			item := scheduleItem(s)
			item.Message = facts.Links[s.ID]
			if item.Repeat != "" && item.Phase == "waiting" {
				item.Line = lastRun(facts.Runs[s.ID])
			}
			add(item)
		}
	}
	for _, s := range facts.Stopped {
		item := scheduleItem(s)
		item.Group, item.Phase, item.Line, item.Next = closedWork, "stopped", "Stopped", nil
		item.Actions = WorkActions{Reopen: &WorkAction{"resume_schedule", s.ID, s.Rev}}
		item.at = *s.Due
		add(item)
	}
	for _, m := range w.Monitors {
		item := monitorItem(m)
		item.Message = facts.Links[m.ID]
		add(item)
	}
	for _, j := range facts.Workers {
		item := WorkItem{ID: j.ID, Kind: "worker", Topic: j.Topic, Message: j.Message, Title: cmp.Or(j.Label, "Private check"),
			Group: inProgress, Phase: "waiting", Line: "Starts later", Next: j.Wake, Actions: WorkActions{Stop: &WorkAction{"stop_worker", j.ID, j.Rev}, Final: true}}
		switch {
		case j.State == "failed":
			item.Group, item.Phase, item.Line, item.at = needsOwner, "failed", "Couldn’t finish", j.At
			item.Actions = WorkActions{Done: &WorkAction{"stop_worker", j.ID, j.Rev}}
		case j.Prompt != "":
			item.Group, item.Phase, item.Prompt, item.Line = needsOwner, "decide", j.Prompt, "Has a question for you"
			if i := slices.IndexFunc(w.Requests, func(r Request) bool { return r.ID == j.Prompt }); i >= 0 && j.Label == "" {
				question, _ := requestItem(w.Requests[i])
				item.Title = question.Title
			}
		case j.Asking:
			item.Phase, item.Line = "working", "Preparing a question for you"
		case j.State == "waiting":
			item.Line = "Waiting for a change"
		case j.State == "running" || j.Wake == nil:
			item.Phase, item.Line = "working", "Checking privately"
		}
		add(item)
	}
	for _, b := range facts.Browser {
		item := WorkItem{ID: b.ID, Kind: "browser", Topic: b.Topic, Message: b.Message, Title: b.Title, Line: b.Step, Group: inProgress, Phase: "working", at: b.At,
			Actions: WorkActions{Stop: &WorkAction{"stop_browser", b.ID, b.Rev}, Final: true}}
		if b.Expired {
			// It asks for nothing anymore. The card can ask again.
			item.Phase = "waiting"
		} else if b.State == "waiting" {
			item.Group, item.Phase = needsOwner, "decide"
		}
		add(item)
	}
	// A long reply that left its conversation. It closes with its answer, so it
	// is here only while it runs.
	for _, r := range facts.Beside {
		add(WorkItem{ID: r.ID, Kind: "reply", Topic: r.Topic, Message: r.ID, Title: r.Asked, Line: "Working on it", Group: inProgress, Phase: "working", at: r.At,
			Actions: WorkActions{Stop: &WorkAction{"stop_reply", r.ID, r.Rev}, Final: true}})
	}
	for _, g := range w.Investigations {
		if g.State == "completed" || g.State == "failed" || g.Topic == "" {
			continue
		}
		add(WorkItem{ID: g.Message, Kind: "reviews", Topic: g.Topic, Message: g.Message, Title: "Private reviews", Group: inProgress, Phase: "working",
			Line: "Comparing what they found", Actions: WorkActions{Stop: &WorkAction{"cancel_reviews", g.Message, g.Rev}, Final: true}})
	}
	return orderWork(items)
}

// Decisions come before results. Work that runs now comes before work that
// waits, and what happens next comes first.
func orderWork(items []WorkItem) []WorkItem {
	groups := []string{needsOwner, inProgress, toDo, closedWork}
	urgency := []string{"decide", "failed", "ready", "working", "waiting"}
	slices.SortStableFunc(items, func(a, b WorkItem) int {
		if n := cmp.Or(cmp.Compare(slices.Index(groups, a.Group), slices.Index(groups, b.Group)),
			cmp.Compare(slices.Index(urgency, a.Phase), slices.Index(urgency, b.Phase))); n != 0 {
			return n
		}
		if a.Next != nil && b.Next != nil {
			return a.Next.Compare(*b.Next)
		}
		if (a.Next == nil) != (b.Next == nil) {
			if a.Next == nil {
				return 1
			}
			return -1
		}
		return b.at.Compare(a.at)
	})
	const recent = 30
	if n := slices.IndexFunc(items, func(v WorkItem) bool { return v.Group == closedWork }); n >= 0 && len(items) > n+recent {
		items = items[:n+recent]
	}
	return items
}

func taskItem(t WorkTask, asked Request, facts workFacts) WorkItem {
	extra := facts.Tasks[t.ID]
	command := func(action string) *WorkAction { return &WorkAction{action, t.ID, t.Rev} }
	item := WorkItem{ID: t.ID, Kind: "task", Topic: t.Topic, Title: t.Title, Line: t.Status, Message: cmp.Or(facts.Links[t.ID], t.Origin),
		Group: inProgress, Phase: "working", Actions: WorkActions{Stop: command("cancel")}}
	if asked.ID != "" {
		item.Group, item.Phase, item.Prompt, item.Line = needsOwner, "decide", asked.ID, requestLine(asked)
		return item
	}
	switch t.State {
	case "queued":
		item.Line = "Starting"
	case "running":
		item.Line = cmp.Or(t.Status, "Working on it")
	case "waiting":
		item.Phase, item.Next = "waiting", extra.Wake
		if extra.Wake != nil {
			item.Actions.Check = command("check_task")
		}
	case "failed":
		item.Group, item.Phase = needsOwner, "failed"
		if extra.Outcome != "blocked" {
			item.Line = "Couldn’t finish"
		}
		item.Actions.Start = command("run")
	case "done":
		item.Actions = WorkActions{Reopen: command("reopen")}
		item.Group, item.Phase = closedWork, "done"
		if !extra.Accepted {
			item.Group, item.Phase = needsOwner, "ready"
			item.Actions.Done = command("accept_task")
		}
	case "cancelled":
		item.Group, item.Phase, item.Line = closedWork, "stopped", "Stopped"
		item.Actions = WorkActions{Reopen: command("reopen")}
	default:
		item.Group, item.Phase = toDo, "todo"
		item.Actions.Done = command("complete")
		if t.Plan != nil && t.Plan.Schedule != "" && (t.Plan.Status == "scheduled" || t.Plan.Status == "running" || t.Plan.Status == "blocked") {
			item.Group, item.Phase, item.Line = inProgress, "waiting", cmp.Or(t.Status, "Starts when it’s ready")
		} else if t.Plan == nil || t.Plan.Mode == "manual" && t.Plan.Ready {
			item.Actions.Start = command("run")
		}
		if t.Plan != nil && t.Plan.Deadline != nil {
			item.Next = t.Plan.Deadline
		}
	}
	return item
}

func commitmentItem(c Commitment) WorkItem {
	command := func(action string) *WorkAction { return &WorkAction{action, c.ID, c.Rev} }
	item := WorkItem{ID: c.ID, Kind: "commitment", Topic: c.Topic, Title: c.Title, Message: c.Origin, Next: &c.Due,
		Group: inProgress, Phase: "waiting", Actions: WorkActions{Stop: command("cancel_commitment"), Done: command("complete_commitment")}}
	switch c.State {
	case "waiting":
		item.Line = "No reply yet"
		if c.WaitingOn == "owner" {
			item.Group, item.Phase, item.Line = toDo, "todo", c.NextStep
		}
	case "due":
		item.Group, item.Phase, item.Next, item.Line = needsOwner, "decide", nil, "Is this done?"
		if c.WaitingOn == "other" {
			item.Line = "Still no reply"
		}
		item.Actions.Check = command("reopen_commitment")
	default:
		item.Group, item.Phase, item.Next, item.Line = closedWork, "done", nil, c.Evidence
		if c.State == "cancelled" {
			item.Phase, item.Line = "stopped", "Stopped"
		}
		item.Actions = WorkActions{Reopen: command("reopen_commitment")}
	}
	return item
}

func requestLine(r Request) string {
	if r.Proposal.Tool == agenttools.CodingRequest {
		// Without a question, the agent waits for a permission.
		if r.Coding == nil || len(r.Coding.Questions) == 0 {
			return "Needs your permission in T3 Code"
		}
		return "Has a question for you in T3 Code"
	}
	return "Has a question for you"
}

// A question leaves the list once it is answered. Its answer stays in the
// conversation.
func requestItem(r Request) (WorkItem, bool) {
	title, _, _ := strings.Cut(cmp.Or(r.Proposal.Title, r.Proposal.Detail), "\n")
	if runes := []rune(title); len(runes) > 120 {
		title = string(runes[:119]) + "…"
	}
	return WorkItem{ID: r.ID, Kind: "prompt", Topic: r.Topic, Title: title, Message: r.Message, Prompt: r.ID, Group: needsOwner, Phase: "decide", Line: requestLine(r)}, r.State == "pending"
}

func lastRun(outcome string) string {
	switch outcome {
	case "":
		return "Not checked yet"
	case "delivered":
		return "Sent you an update last time"
	case "deferred":
		return "Kept the last update for your brief"
	case "failed":
		return "The last check failed"
	}
	return "Nothing new last time"
}

func scheduleItem(s Schedule) WorkItem {
	item := WorkItem{ID: s.ID, Kind: "schedule", Topic: s.Topic, Title: s.Detail, Group: inProgress, Phase: "waiting", Next: s.Due,
		Actions: WorkActions{Stop: &WorkAction{"cancel_schedule", s.ID, s.Rev}, Final: true}}
	switch s.Kind {
	case "reminder":
		item.Line = "Reminder"
	case "recurring":
		item.Repeat, item.Actions.Final = s.Cadence, false
	case "research":
		item.Line = "Searches public sources"
	default:
		item.Line = "Follows up"
	}
	if s.Running {
		item.Phase, item.Next, item.Line = "working", nil, "Checking now"
		if s.Kind == "research" {
			item.Line = "Searching public sources"
		}
	}
	return item
}

func monitorItem(m WebMonitor) WorkItem {
	command := func(action string) *WorkAction { return &WorkAction{action, m.ID, m.Rev} }
	item := WorkItem{ID: m.ID, Kind: "monitor", Topic: m.Topic, Title: m.Title, Group: inProgress, Phase: "waiting", Next: m.Due, Line: "No value yet",
		Actions: WorkActions{Stop: command("stop_monitor"), Check: command("check_monitor"), Final: true}}
	if m.Value != "" {
		item.Line = strings.TrimSpace("Last seen " + m.Value + " " + m.Unit)
	}
	switch m.Status {
	case "active":
		if m.Running {
			item.Phase, item.Next, item.Line, item.Actions.Check = "working", nil, "Checking now", nil
		}
	case "paused":
		item.Next, item.Line, item.Actions.Check = nil, "Paused", command("resume_monitor")
	default:
		item.Group, item.Phase, item.Next, item.Actions = closedWork, "done", nil, WorkActions{}
		if m.Status != "met" {
			item.Phase, item.Line = "stopped", "Stopped"
		}
	}
	return item
}

// WorkLine is one step the owner can check. Kind picks a symbol, never a meaning of its own.
type WorkLine struct {
	At      time.Time `json:"at"`
	Kind    string    `json:"kind"`
	Line    string    `json:"line"`
	Message string    `json:"messageId,omitempty"`
}

type WorkDetail struct {
	Item      WorkItem   `json:"item"`
	Detail    string     `json:"detail,omitempty"`
	DoneWhen  string     `json:"doneWhen,omitempty"`
	Unchecked bool       `json:"unconfirmed,omitzero"`
	Result    string     `json:"result,omitempty"`
	Documents []string   `json:"documentIds,omitempty"`
	Log       []WorkLine `json:"log"`
}

const workLines = 50

// WorkDetail reads the item from the same projection as the list, so a page
// can never show a state or an action the list does not have.
func (s *Store) WorkDetail(ctx context.Context, id string) (Page, error) {
	if !ValidID(id) {
		return Page{}, ErrWorkInvalid
	}
	tx, err := s.db.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return Page{}, err
	}
	defer rollback(ctx, tx)
	p := Page{Mode: ProtocolMode, Messages: []Message{}}
	if err := tx.QueryRow(ctx, "SELECT id::text FROM topics WHERE is_chat").Scan(&p.ChatID); err != nil {
		return Page{}, err
	}
	w, err := readWorkspace(ctx, tx)
	if err != nil {
		return Page{}, err
	}
	i := slices.IndexFunc(w.Work, func(v WorkItem) bool { return v.ID == id })
	if i < 0 {
		return Page{}, ErrWorkChanged
	}
	d := &WorkDetail{Item: w.Work[i]}
	switch d.Item.Kind {
	case "task":
		err = d.readTask(ctx, tx)
	case "request", "commitment":
		err = d.readWaiting(ctx, tx)
	case "schedule", "monitor":
		err = d.readRuns(ctx, tx)
	}
	if err != nil {
		return Page{}, err
	}
	if d.Log == nil {
		d.Log = []WorkLine{}
	}
	p.Work = d
	return p, nil
}

func (d *WorkDetail) lines(ctx context.Context, tx pgx.Tx, query string, args ...any) error {
	rows, err := tx.Query(ctx, query, args...)
	if err != nil {
		return err
	}
	d.Log, err = pgx.CollectRows(rows, pgx.RowToStructByPos[WorkLine])
	return err
}

func (d *WorkDetail) readTask(ctx context.Context, tx pgx.Tx) error {
	var outcome string
	err := tx.QueryRow(ctx, `SELECT t.done_when,t.outcome,coalesce(left(m.body,8192),''),
 ARRAY(SELECT d.id::text FROM chat_documents d WHERE d.message_id=t.result_id ORDER BY d.created_at)
 FROM chat_tasks t LEFT JOIN messages m ON m.id=t.result_id AND m.erased_at IS NULL WHERE t.id=$1`, d.Item.ID).
		Scan(&d.DoneWhen, &outcome, &d.Result, &d.Documents)
	if err != nil {
		return err
	}
	d.Unchecked = outcome == "unconfirmed"
	switch {
	case d.Unchecked:
		d.Detail = "It isn’t confirmed that this is complete."
	case d.Item.Phase == "waiting" && d.Item.Next != nil:
		d.Detail = "Work continues then."
	case d.Item.Phase == "stopped":
		d.Detail = "No more work happens on this."
	}
	return d.lines(ctx, tx, `SELECT date_trunc('second',l.at),l.kind,l.line,coalesce(l.message_id::text,'') FROM task_log l
 LEFT JOIN messages m ON m.id=l.message_id WHERE l.task_id=$1 AND (l.message_id IS NULL OR m.erased_at IS NULL)
 ORDER BY l.n DESC LIMIT $2`, d.Item.ID, workLines)
}

// readWaiting tells the history of a question or of something Pip waits for.
func (d *WorkDetail) readWaiting(ctx context.Context, tx pgx.Tx) error {
	err := tx.QueryRow(ctx, "SELECT coalesce((SELECT success_test FROM chat_commitments WHERE id=$1),'')", d.Item.ID).Scan(&d.DoneWhen)
	if err != nil {
		return err
	}
	if d.Item.Phase == "waiting" {
		d.Detail = "Each new message is checked. If nothing arrives by then, you’re asked."
	}
	return d.lines(ctx, tx, `SELECT date_trunc('second',at),kind,line,'' FROM (
 SELECT 1 AS step,created_at AS at,'started' AS kind,'Asked you' AS line FROM chat_requests WHERE id=$1
 UNION ALL SELECT 2,resolved_at,'answered',CASE state WHEN 'declined' THEN 'You declined it' WHEN 'answered' THEN 'You answered' ELSE 'No longer needed' END
   FROM chat_requests WHERE id=$1 AND resolved_at IS NOT NULL
 UNION ALL SELECT 1,created_at,'waiting','Started watching for this' FROM chat_commitments WHERE id=$1
 UNION ALL SELECT 4,updated_at,CASE state WHEN 'done' THEN 'done' WHEN 'cancelled' THEN 'stopped' ELSE 'asked' END,
   CASE state WHEN 'done' THEN left(coalesce(nullif(evidence,''),'Done'),240) WHEN 'cancelled' THEN 'You stopped it' ELSE 'Asked you if this is done' END
   FROM chat_commitments WHERE id=$1 AND state<>'waiting') steps ORDER BY at DESC,step DESC LIMIT $2`, d.Item.ID, workLines)
}

func (d *WorkDetail) readRuns(ctx context.Context, tx pgx.Tx) error {
	if d.Item.Kind == "monitor" {
		return d.lines(ctx, tx, `SELECT date_trunc('second',observed_at),CASE WHEN matched THEN 'done' ELSE 'progress' END,
 left(coalesce(nullif(summary,''),nullif(value,''),'No usable value'),240),'' FROM monitor_readings WHERE schedule_id=$1 ORDER BY observed_at DESC,run_id LIMIT $2`, d.Item.ID, workLines)
	}
	if d.Item.Repeat != "" {
		d.Detail = "You only hear about it when there is something new."
	}
	return d.lines(ctx, tx, `SELECT date_trunc('second',started_at),CASE outcome WHEN 'failed' THEN 'failed' WHEN 'cancelled' THEN 'stopped' WHEN 'delivered' THEN 'result' ELSE 'progress' END,
 CASE outcome WHEN 'running' THEN 'Checking now' WHEN 'delivered' THEN 'Sent you an update' WHEN 'deferred' THEN 'Kept for your brief' WHEN 'failed' THEN 'Couldn’t finish the check'
   WHEN 'cancelled' THEN 'Stopped' ELSE 'Checked, nothing new' END,coalesce(message_id::text,'') FROM chat_schedule_runs WHERE schedule_id=$1 ORDER BY started_at DESC,id LIMIT $2`, d.Item.ID, workLines)
}
