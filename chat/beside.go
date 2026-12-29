package chat

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/turn"
)

// A reply that takes long goes on beside its conversation. It stays the same
// run with the same rights. Only its lane changes, so the conversation is free.

// Tests shorten this.
var moveAfter = turn.MoveAfter

// patient turns have no two-minute limit. Someone who types waits for them, and
// they can leave their conversation.
func (j *Job) patient() bool {
	return j.interactive && !j.voiceRequest && j.call == "" && j.task == "" && j.callback == "" && j.resume == "" && j.setupRole == "" &&
		!j.scheduled && j.workflow == nil && !currentOnly(j.owner)
}

// Release tells the worker that the turn no longer needs an ordinary place.
func (j *Job) Release(free func()) { j.release = free }

// stepAside moves the turn once it is long enough and everything the owner
// wrote so far has reached it. cursor is the last input that was passed on.
func (s *Store) stepAside(ctx context.Context, j *Job, cursor int64) error {
	if j.beside || j.overflowAt != 0 || time.Since(j.began) < moveAfter || !j.patient() {
		return nil
	}
	moved := false
	err := s.withClock(ctx, "move", func(tx pgx.Tx) error {
		if err := j.active(ctx, tx); err != nil {
			return err
		}
		var others int
		var already bool
		if err := tx.QueryRow(ctx, `SELECT count(*) FILTER(WHERE message_id<>$1),coalesce(bool_or(message_id=$1),false)
 FROM chat_entries WHERE state='running' AND conversation=message_id`, j.id).Scan(&others, &already); err != nil {
			return err
		}
		if already { // The last try was saved, and only its confirmation was lost.
			moved = true
			return nil
		}
		if others >= turn.MostMoved {
			return nil
		}
		rows, err := tx.Query(ctx, inputQuery, j.topic, j.seq, j.seq, j.id)
		if err != nil {
			return err
		}
		inputs, err := pgx.CollectRows(rows, pgx.RowToStructByPos[turn.Update])
		if err != nil {
			return err
		}
		// Something is still on its way, or a report waits that only the
		// conversation may take in.
		if slices.ContainsFunc(inputs, func(u turn.Update) bool { return u.Note || u.Seq > cursor }) {
			return nil
		}
		taken := []int64{}
		for _, u := range inputs {
			taken = append(taken, u.Seq)
		}
		if err := j.takeInputs(ctx, tx, j.topic, taken); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO task_inputs(turn_id,message_id) SELECT $1,message_id FROM chat_entries WHERE steered_into=$1 ON CONFLICT DO NOTHING`, j.id); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE chat_entries SET conversation=message_id,moved_at=now(),renewed_at=now(),reply_seq=(SELECT head+1 FROM sync_clock) WHERE message_id=$1`, j.id); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "UPDATE messages SET rev=rev+1 WHERE id=$1", j.id); err != nil {
			return err
		}
		if _, err := publish(ctx, tx, j.id, nil); err != nil {
			return err
		}
		moved = true
		return nil
	})
	if err != nil || !moved {
		return err
	}
	j.beside = true
	if j.release != nil {
		j.release()
	}
	s.Metrics.Count("beside", "moved")
	s.changes.notify()
	return nil
}

// errOwnerWriting holds an answer with changes back while the conversation still
// works on a newer message of the owner. It can be "no, don't save it". Changes
// are saved only once every newer message has an answer.
var errOwnerWriting = errors.New("a newer message is not answered yet")

func (j *Job) checkOwner(ctx context.Context, tx pgx.Tx) error {
	if !j.beside || len(j.proposals) == 0 {
		return nil
	}
	var writing, unread bool
	err := tx.QueryRow(ctx, `SELECT coalesce(bool_or(e.state IN ('queued','running') AND e.conversation=$1),false),
 coalesce(bool_or(e.state='failed' OR e.state='running' AND e.conversation=e.message_id),false)
 FROM chat_entries e JOIN messages m ON m.id=e.message_id WHERE m.topic_id=$1 AND e.seq>$2 AND m.author='owner' AND m.erased_at IS NULL`, j.topic, j.seq).Scan(&writing, &unread)
	switch {
	case err != nil:
		return err
	case writing:
		return errOwnerWriting
	case unread: // It failed or takes long itself, so nobody knows yet what it means.
		return ErrWorkChanged
	}
	return nil
}

// finishAnswer saves the reply. The turn that holds it back usually ends within
// a minute or leaves the conversation as well. It can take as long as any other
// if three are already beside theirs.
func (s *Store) finishAnswer(ctx context.Context, j *Job, body string) error {
	for {
		next := s.Watch()
		save, stop := saveContext(ctx, 8*time.Second)
		err := s.finishBeside(save, j, body, s.finish(save, j, body))
		stop()
		if !errors.Is(err, errOwnerWriting) {
			return err
		}
		if ctx.Err() != nil { // The worker stops. Nobody can wait for the owner now.
			name, done := saveContext(ctx, 3*time.Second)
			body += s.unsaved(name, j)
			done()
			j.proposals = nil
			continue
		}
		select {
		case <-ctx.Done():
		case <-next:
		case <-time.After(time.Second):
		}
	}
}

// finishBeside saves the answer without its changes if only those are stale.
// Doing minutes of work again would cost more than asking.
func (s *Store) finishBeside(ctx context.Context, j *Job, body string, err error) error {
	if !j.beside || body == "" || len(j.proposals) == 0 || !errors.Is(err, errNewInput) && !errors.Is(err, ErrWorkChanged) {
		return err
	}
	kept := j.proposals
	body += s.unsaved(ctx, j)
	j.proposals = nil
	if again := s.finish(ctx, j, body); again != nil {
		j.proposals = kept
		return again
	}
	return nil
}

// unsavedQuiet only show something in the answer, help Pip learn or change
// nothing. A test requires every tool in one of the two lists.
var unsavedQuiet = []string{"present", "show_card", "hint_dreamer", "rate_update", "link_topic", "list_schedules", "settle_task"}

// unsavedNames are what an owner would miss.
var unsavedNames = map[string]string{
	"save_memory": "Note", "save_document": "Document", "save_shortlist": "Shortlist", "capture_record": "Record", "record_costs": "Costs",
	"record_booking": "Booking", "set_constraints": "Limits", "compare_plan": "Plan alternative", "replan_topic": "Decision", "forward_topic": "Note for a topic",
	"create_task": "Task", "update_task": "Change to a task", "plan_task": "Plan for a task", "prioritize_today": "Priority for today", "run_task": "Start of a task",
	"create_topic": "Topic", "update_topic": "Change to a topic", "set_topic_context": "Area of a topic", "link_context": "Link",
	"schedule_reminder": "Reminder", "schedule_followup": "Follow-up", "schedule_recurring_task": "Repeating task", "update_schedule": "Change to a schedule", "cancel_schedule": "End of a schedule",
	"track_commitment": "Promise to track", "revise_commitment": "Change to a promise", "resolve_commitment": "End of a promise",
	"monitor_topic": "Monitor", "manage_monitor": "Change to a monitor", "create_watch": "Home watch", "manage_brief": "Brief", "set_attention": "Notification setting", "set_delivery": "Notification rule",
	"ask_feedback": "Question", "research_topic": "Research", "start_worker": "Private check", "review_together": "Private reviews", "use_browser": "Browser job",
	"message_browser": "Message to a browser job", "route_topic": "Request for a topic", "propose_workflow": "Plan with several steps", "propose_skill": "Skill",
	"cancel_worker": "End of a private check", "message_worker": "Message to a private check", "stop_browser": "End of a browser job", "pass_on": "Message to running work", "record_answer": "Answer to a question",
}

// unsaved names each change that an answer goes without, in the exact words that
// were prepared. The next turn reads them in the answer, so a yes has something
// to go by.
func (s *Store) unsaved(ctx context.Context, j *Job) string {
	var list strings.Builder
	for _, p := range j.proposals {
		target := ""
		if ValidID(p.Target) {
			// Without the name, "Change to a task: done" would say little.
			_ = s.db.QueryRow(ctx, `SELECT coalesce((SELECT title FROM chat_tasks WHERE id=$1),(SELECT name FROM topics WHERE id=$1),
 (SELECT detail FROM chat_schedules WHERE id=$1),(SELECT title FROM chat_commitments WHERE id=$1),
 (SELECT title FROM browser_runs WHERE id=$1),(SELECT nullif(routing_label,'') FROM agent_jobs WHERE id=$1),
 (SELECT proposal->>'detail' FROM chat_requests WHERE id=$1),(SELECT body FROM messages WHERE id=$1 AND author='owner' AND erased_at IS NULL),'')`, p.Target).Scan(&target)
		}
		if line := s.schedule.unsavedLine(p, target); line != "" {
			list.WriteString("\n- " + line)
		}
	}
	if list.Len() == 0 {
		return ""
	}
	return "\n\n**Not saved,** because something newer came up in the meantime:" + list.String() + "\n\nTell me if you still want them."
}

// unsavedHidden are fields that mean nothing to the owner or repeat a source.
var unsavedHidden = map[string]bool{"tool": true, "target": true, "id": true, "rev": true, "account": true, "refs": true, "confirm": true, "multiple": true, "quote": true, "quotes": true, "source": true}

var accountID = regexp.MustCompile(`_[0-9a-f]{16}`)

// unsavedLine writes everything the change says. It goes through the fields as
// they are, so a new one is never left out.
func (p SchedulePolicy) unsavedLine(c agenttools.Proposal, target string) string {
	name := unsavedNames[c.Tool]
	if name == "" {
		return ""
	}
	var words []string
	named := 3 // The target, the title and the detail come first.
	add := func(key, value string) {
		value = strings.Join(strings.Fields(value), " ")
		if value == "" || value == "none" || unsavedHidden[key] || ValidID(value) || accountID.MatchString(value) {
			return
		}
		if key == "at" {
			value = p.told(value)
		}
		switch key {
		case "", "title", "detail", "status", "name", "at", "goal", "tasks", "choices":
		default:
			value = strings.ToLower(strings.TrimSpace(capitals.ReplaceAllString(key, " $0"))) + " " + value
		}
		// A list can hold the same price twice. Only the name is not repeated.
		if value = clipRunes(value, 300); !slices.Contains(words[:min(len(words), named)], value) {
			words = append(words, value)
		}
	}
	add("", target)
	add("title", c.Title)
	if steps := agenttools.WorkflowPlan(c.Detail); c.Tool == "propose_workflow" {
		for _, step := range steps {
			add("", step.Detail)
		}
	} else {
		add("detail", c.Detail)
	}
	named = len(words)
	c.Title, c.Detail = "", ""
	raw, err := json.Marshal(c)
	if err != nil {
		return ""
	}
	fields(jsontext.NewDecoder(bytes.NewReader(raw)), "", add)
	if len(words) == 0 {
		return name
	}
	return name + ": " + clipRunes(strings.Join(words, " · "), 900)
}

var capitals = regexp.MustCompile(`[A-Z]`)

// fields calls add for every value, with the name of its field.
func fields(dec *jsontext.Decoder, key string, add func(key, value string)) {
	token, err := dec.ReadToken()
	if err != nil {
		return
	}
	switch token.Kind() {
	case '{':
		for dec.PeekKind() != '}' {
			name, err := dec.ReadToken()
			if err != nil {
				return
			}
			fields(dec, name.String(), add)
		}
		_, _ = dec.ReadToken()
	case '[':
		for dec.PeekKind() != ']' && dec.PeekKind() != 0 {
			fields(dec, key, add)
		}
		_, _ = dec.ReadToken()
	case '"', '0', 't':
		// An amount is text, so only a number that nobody set is left out.
		if value := token.String(); token.Kind() != '0' || value != "0" {
			add(key, value)
		}
	}
}

// told writes a prepared time the way the owner reads it.
func (p SchedulePolicy) told(at string) string {
	if due, ok := agenttools.ScheduleTime(at, p.now()); ok {
		return due.In(p.zone).Format("Monday, 2 January 2006, 15:04")
	}
	return at
}

// runningWork is what still runs beside a conversation, for the next turn there.
type runningWork struct {
	ID    string    `json:"id"`
	Topic string    `json:"topicId,omitempty"`
	Asked string    `json:"ownerAsked,omitempty"`
	Since time.Time `json:"since"`
}

// Main Chat learns that something runs in a topic, and not what was asked there.
func (j *Job) loadRunning(ctx context.Context, tx pgx.Tx) ([]runningWork, error) {
	rows, err := tx.Query(ctx, `SELECT m.id::text,CASE WHEN m.topic_id<>$1 THEN m.topic_id::text ELSE '' END,
 CASE WHEN m.topic_id=$1 AND NOT e.private_input AND agent_sees(m.id) THEN left(m.body,500) ELSE '' END,date_trunc('second',e.moved_at)
 FROM chat_entries e JOIN messages m ON m.id=e.message_id
 WHERE e.state='running' AND e.conversation=e.message_id AND m.erased_at IS NULL AND (m.topic_id=$1 OR $2) ORDER BY e.moved_at`, j.topic, j.main)
	if err != nil {
		return nil, err
	}
	list, err := pgx.CollectRows(rows, pgx.RowToStructByPos[runningWork])
	for _, w := range list {
		if w.Topic == "" {
			j.running = append(j.running, w.ID)
		}
	}
	return list, err
}

// passOn gives the owner's own words of this turn to work that still runs. If
// it has just ended, this turn starts again and reads the answer.
func (j *Job) passOn(ctx context.Context, tx pgx.Tx, id string) error {
	if !slices.Contains(j.running, id) {
		return ErrWorkInvalid
	}
	tag, err := tx.Exec(ctx, `INSERT INTO task_inputs(turn_id,message_id) SELECT $1,m.id FROM messages m JOIN chat_entries e ON e.message_id=m.id
 WHERE (m.id=$2 OR e.steered_into=$2) AND m.author='owner' AND m.erased_at IS NULL
 AND EXISTS(SELECT FROM chat_entries r WHERE r.message_id=$1 AND r.state='running' AND r.conversation=r.message_id) ON CONFLICT DO NOTHING`, id, j.id)
	if err == nil && tag.RowsAffected() == 0 {
		return errNewInput
	}
	return err
}
