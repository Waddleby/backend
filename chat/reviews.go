package chat

import (
	"context"
	"encoding/json/v2"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/agenttools"
)

type ReviewItem struct {
	Related  string `json:"relatedTopic,omitempty"`
	selected bool
	version  int64
	ID       string     `json:"id"`
	Kind     string     `json:"kind"`
	Text     string     `json:"text"`
	Due      *time.Time `json:"due,omitempty"`
}

// These facts are private selection inputs. The reviewer must return an
// allowed, evidence-bound decision before their effect can be shown.
func (r ReviewItem) privateInput() bool {
	switch r.Kind {
	case "outline", "goal", "investigate", "ready", "plan", "signal":
		return true
	}
	return false
}

func (r ReviewItem) needsSelection() bool {
	switch r.Kind {
	case "outline", "dependency", "ready", "investigate", "signal":
		return true
	}
	return false
}

type ProjectReview struct {
	Revisit      *time.Time   `json:"revisit,omitempty"`
	PreparedTask string       `json:"preparedTask,omitempty"`
	Preparation  string       `json:"preparation,omitempty"`
	Topic        string       `json:"topicId"`
	Rev          int64        `json:"rev"`
	Checked      time.Time    `json:"checked"`
	Next         time.Time    `json:"next"`
	Findings     []ReviewItem `json:"findings"`
	Dismissed    bool         `json:"dismissed"`
	Stale        bool         `json:"stale"`
}

type reviewState struct {
	Focus   string `json:"focus"`
	Visible bool   `json:"visible"`
	ProjectReview
	Assessment string    `json:"assessment"`
	Stamp      string    `json:"stamp"`
	Mode       string    `json:"mode"`
	Schedule   string    `json:"schedule"`
	Show       time.Time `json:"show"`
}

const reviewRows = `(SELECT jsonb_agg(jsonb_build_object('topicId',r.topic_id,'rev',r.rev,
 'revisit',(SELECT date_trunc('second',s.due_at) FROM chat_schedules s WHERE s.id=r.schedule_id AND s.rev>1 AND NOT s.cancelled),'preparedTask',r.prepared_task,'preparation',r.preparation,'checked',date_trunc('second',r.checked_at),'next',date_trunc('second',r.next_at),
 'schedule',r.schedule_id,'focus',r.focus,'visible',EXISTS(SELECT FROM chat_schedule_runs s WHERE s.schedule_id=r.schedule_id AND s.outcome='delivered'),'mode',r.initiative,'show',r.show_at,'dismissed',r.dismissed,'stamp',r.basis,'assessment',r.assessment))
 FROM project_reviews r JOIN topics t ON t.id=r.topic_id WHERE t.in_workspace AND t.state='active')`

// Facts here are also suitable for the private reviewer. Include only
// this project's titles and outcomes, never another topic's transcript,
// notebook, raw connector data or a capability to take action.
func (w *Workspace) findings(t WorkTopic, now time.Time) []ReviewItem {
	var out []ReviewItem
	add := func(id, kind, note string) { out = append(out, ReviewItem{ID: id, Kind: kind, Text: note}) }
	if t.Blocker != "" {
		add(t.ID, "blocker", t.Blocker)
	}
	deadline := func(id, title string, due time.Time) {
		if due.After(now.Add(48 * time.Hour)) {
			return
		}
		kind := "deadline"
		if !due.After(now) {
			kind = "overdue"
		}
		out = append(out, ReviewItem{ID: id, Kind: kind, Text: title, Due: &due})
	}
	for _, task := range w.Tasks {
		if task.Topic != t.ID {
			continue
		}
		if task.State == "failed" {
			add(task.ID, "blocker", "Retry or revise "+task.Title)
			continue
		}
		if task.State != "open" || task.Plan == nil {
			continue
		}
		p := task.Plan
		if p.Deadline != nil {
			deadline(task.ID, task.Title, *p.Deadline)
		}
		if p.Signal != nil && p.Signal.Unavailable {
			add(task.ID, "blocker", "Check the event source for "+task.Title)
		} else if slices.Contains([]string{"review", "failed", "stopped", "silent"}, p.Status) {
			add(task.ID, "blocker", "Review the plan for "+task.Title)
		} else {
			for _, d := range p.Dependencies {
				if d.State == "cancelled" {
					add(task.ID, "blocker", "A prerequisite was cancelled for "+task.Title)
					break
				}
			}
		}
	}
	for _, c := range w.Commitments {
		if c.Topic == t.ID && (c.State == "waiting" || c.State == "due") {
			deadline(c.ID, c.Title, c.Due)
		}
	}
	for _, d := range w.Documents {
		if d.Topic == t.ID && d.Following && !d.Updating && d.Outdated {
			add(d.ID, "outdated", "Review "+d.Title+" against the current plan.")
		}
	}
	if b := t.Budget; b != nil {
		for _, row := range b.Totals {
			if strings.HasPrefix(row.Remaining, "-") {
				add(t.ID+"-"+row.Currency, "budget", "Forecast exceeds the limit by "+row.Currency+" "+row.Remaining[1:]+".")
			}
		}
		if t.Limits != nil && t.Limits.Start != "" && b.Start != "" && (b.Start < t.Limits.Start || b.End > t.Limits.End) {
			add(t.ID, "dates", "Planned dates fall outside the project requirements.")
		}
	}
	for _, list := range w.Shortlists {
		if list.Topic != t.ID {
			continue
		}
		for _, v := range list.Options {
			if v.State != "selected" {
				continue
			}
			if !v.Current || v.Report.Availability == "unavailable" {
				add(list.ID, "unavailable", "Verify availability for "+v.Report.Name+".")
			} else if list.Changed || v.Report.Source != "" && now.Sub(v.Observed) >= 7*24*time.Hour {
				add(list.ID, "outdated", "Refresh the quote for "+v.Report.Name+".")
			}
		}
	}
	for _, a := range w.Scenarios {
		if a.Topic != t.ID || a.Changed {
			continue
		}
		if a.Quote != nil && a.Quote.Status == "stale" {
			add(a.ID, "outdated", "Refresh the price for "+a.Plan.Title+".")
		} else if a.Impact.Direction == "less" && len(a.Impact.Warnings) == 0 {
			add(a.ID, "alternative", "Compare "+a.Plan.Title+" with the current budget.")
		}
	}
	for _, o := range w.Opportunities {
		if o.Topic == t.ID {
			add(o.ID, "opportunity", o.Title)
		}
	}
	slices.SortFunc(out, func(a, b ReviewItem) int { return strings.Compare(a.Kind+a.ID, b.Kind+b.ID) })
	return out
}

// An opportunity already has a delivery path. All other fresh
// observations are eligible. The reviewer judges their significance.
func assessmentItems(t WorkTopic, items []ReviewItem) []ReviewItem {
	items = slices.DeleteFunc(slices.Clone(items), func(item ReviewItem) bool { return item.Kind == "opportunity" })
	if len(items) > 0 && t.Goal != "" {
		items = append(items, ReviewItem{Kind: "goal", Text: t.Goal})
	}
	return items
}

func reviewHash(items []ReviewItem) string {
	var text strings.Builder
	for _, i := range items {
		text.WriteString(i.Kind + "\x00" + i.ID + "\x00" + i.Text + "\x00")
		if i.version != 0 {
			text.WriteString(strconv.FormatInt(i.version, 10) + "\x00")
		}
		if i.Due != nil {
			text.WriteString(i.Due.UTC().Format(time.RFC3339))
		}
	}
	return fingerprint(text.String())
}

func (w *Workspace) showReviews(now time.Time) {
	if w.Paused || w.Initiative == "Quiet" {
		return
	}
	for _, v := range w.reviews {
		if v.Show.After(now) {
			continue
		}
		t := w.topic(v.Topic)
		if t == nil || t.Archived || t.ManagedPaused {
			continue
		}
		r := v.ProjectReview
		items, material := w.reviewFacts(*t, now)
		r.Stale = reviewHash(items) != v.Stamp
		if r.Stale || v.Dismissed || v.Mode != w.Initiative || reviewHash(material) != v.Assessment {
			r.PreparedTask, r.Preparation, r.Revisit = "", "", nil
		}
		if !r.Stale {
			r.Findings = slices.DeleteFunc(items, func(item ReviewItem) bool {
				return item.privateInput() || item.Kind == "dependency" && (!v.Visible || item.ID != v.Focus)
			})
		}
		w.Reviews = append(w.Reviews, r)
	}
}

func (w *Workspace) topic(id string) *WorkTopic {
	for i := range w.Topics {
		if w.Topics[i].ID == id {
			return &w.Topics[i]
		}
	}
	return nil
}

func (w *Workspace) review(id string) reviewState {
	for _, r := range w.reviews {
		if r.Topic == id {
			return r
		}
	}
	return reviewState{}
}

const dueProjects = ` FROM topics t LEFT JOIN project_reviews r ON r.topic_id=t.id
 WHERE t.in_workspace AND t.codex_visible AND t.state='active' AND NOT t.managed_paused
 AND (SELECT NOT paused AND initiative<>'Quiet' FROM chat_automation)
 AND (r.topic_id IS NULL OR r.next_at<=$1 OR (r.show_at>r.checked_at AND r.show_at<=$1) OR r.initiative<>(SELECT initiative FROM chat_automation)
 OR (r.checked_at<$1-interval '1 minute' AND (t.last_activity_at>r.checked_at
    OR EXISTS(SELECT FROM chat_tasks k WHERE k.topic_id=t.id AND k.updated_at>r.checked_at)
    OR (t.managed_goal<>'' AND (EXISTS(SELECT FROM visible_reports v WHERE v.topic_id=t.id AND v.observed>r.checked_at) OR EXISTS(SELECT FROM chat_commitments c WHERE c.topic_id=t.id AND c.updated_at>r.checked_at)))
    OR EXISTS(SELECT FROM project_scenarios a WHERE a.topic_id=t.id AND a.changed_at>r.checked_at))))`

// Local checks are independent of the model allowance. A single snapshot
// serves every due project, and a new digest is the only automatic wake.
func (s *Store) reviewProjects(ctx context.Context, now time.Time) error {
	var due bool
	if err := s.db.QueryRow(ctx, "SELECT EXISTS(SELECT"+dueProjects+")", now).Scan(&due); err != nil || !due {
		return err
	}
	return s.connectorChange(ctx, func(tx pgx.Tx) (bool, error) {
		rows, err := tx.Query(ctx, "SELECT t.id::text"+dueProjects+" ORDER BY r.next_at NULLS FIRST,t.id", now)
		if err != nil {
			return false, err
		}
		ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil || len(ids) == 0 {
			return false, err
		}
		w, err := readWorkspace(ctx, tx)
		if err != nil {
			return false, err
		}
		for _, id := range ids {
			if err = s.reviewOne(ctx, tx, w, id, now, false); err != nil {
				return false, err
			}
		}
		return true, nil
	})
}

func (s *Store) reviewOne(ctx context.Context, tx pgx.Tx, w *Workspace, id string, now time.Time, manual bool) error {
	t := w.topic(id)
	if t == nil || t.Archived || t.ManagedPaused || w.Paused || w.Initiative == "Quiet" {
		return ErrWorkChanged
	}
	prev := w.review(id)
	items, material := w.reviewFacts(*t, now)
	stamp := reviewHash(items)
	next := now.Add(6 * time.Hour)
	if w.Initiative == "Proactive" {
		next = now.Add(time.Hour)
	}
	for _, i := range items {
		if i.Due != nil && i.Due.After(now) && i.Due.Before(next) {
			next = *i.Due
		}
	}
	show := now
	if !manual && s.schedule.quiet(now) {
		show = s.schedule.nextMorning(now)
	}
	same := prev.Stamp == stamp
	assessment := reviewHash(material)
	if same && prev.Mode == w.Initiative && prev.Assessment == assessment {
		if !manual {
			show = prev.Show
		}
		_, err := tx.Exec(ctx, `UPDATE project_reviews SET checked_at=$2,next_at=$3,show_at=$4 WHERE topic_id=$1`, id, now, next, show)
		return err
	}
	sameCheck := prev.Assessment == assessment && prev.Mode == w.Initiative
	if !sameCheck {
		if err := cancelReview(ctx, tx, prev.Schedule); err != nil {
			return err
		}
	}
	var scheduled *string
	if sameCheck && prev.Schedule != "" {
		scheduled = &prev.Schedule
	}
	dismissed := same && prev.Dismissed
	// An explicit local refresh never spends credits.
	worth := !sameCheck && len(material) > 0
	if !manual && !dismissed && worth && s.schedule.scheduleLimit > 0 {
		var room bool
		if err := tx.QueryRow(ctx, "SELECT count(*)<24"+activeSchedules).Scan(&room); err != nil {
			return err
		}
		if room {
			job := newID()
			_, err := tx.Exec(ctx, `INSERT INTO chat_schedules(id,topic_id,kind,detail,cadence,zone,anchor,due_at,project_review)
    VALUES($1,$2,'followup','Review project blockers','once',$3,$4,$4,true)`, job, id, s.schedule.zone.String(), now.Add(30*time.Second))
			if err != nil {
				return err
			}
			scheduled = &job
		}
	}
	// A local refresh or a full schedule cannot assess a dependency.
	// Leave its evidence eligible for the next automatic review.
	if worth && !dismissed && scheduled == nil && slices.ContainsFunc(material, ReviewItem.needsSelection) {
		assessment = ""
	}
	_, err := tx.Exec(ctx, `INSERT INTO project_reviews(topic_id,basis,initiative,checked_at,next_at,show_at,dismissed,schedule_id,assessment)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9)
 ON CONFLICT(topic_id) DO UPDATE SET basis=excluded.basis,assessment=excluded.assessment,rev=project_reviews.rev+1,initiative=excluded.initiative,
 preparation=CASE WHEN project_reviews.schedule_id=excluded.schedule_id THEN project_reviews.preparation ELSE '' END,
 prepared_task=CASE WHEN project_reviews.schedule_id=excluded.schedule_id THEN project_reviews.prepared_task END,
 focus=CASE WHEN project_reviews.schedule_id=excluded.schedule_id THEN project_reviews.focus ELSE '' END,
 checked_at=excluded.checked_at,next_at=excluded.next_at,show_at=excluded.show_at,dismissed=excluded.dismissed,schedule_id=excluded.schedule_id`,
		id, stamp, w.Initiative, now, next, show, dismissed, scheduled, assessment)
	return err
}

func cancelReview(ctx context.Context, tx pgx.Tx, id string) error {
	if id == "" {
		return nil
	}
	var rev int64
	var pending bool
	err := tx.QueryRow(ctx, `SELECT rev,due_at IS NOT NULL OR EXISTS(SELECT FROM chat_schedule_runs WHERE schedule_id=$1 AND outcome='running')
  FROM chat_schedules WHERE id=$1 AND project_review AND NOT cancelled`, id).Scan(&rev, &pending)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if pending {
		return changeSchedule(ctx, tx, "cancel_schedule", id, rev, "", "")
	}
	return withdrawMonitor(ctx, tx, id)
}

func (s *Store) changeReview(ctx context.Context, tx pgx.Tx, c WorkChange) error {
	if !c.projectEdit() || c.Restore != 0 || c.Booking != nil {
		return ErrWorkInvalid
	}
	w, err := readWorkspace(ctx, tx)
	if err != nil {
		return err
	}
	t := w.topic(c.Target)
	if t == nil || t.Archived {
		return ErrWorkChanged
	}
	if c.Action == "review_project" {
		if t.Rev != c.Rev {
			return ErrWorkChanged
		}
		return s.reviewOne(ctx, tx, w, c.Target, time.Now(), true)
	}
	r := w.review(c.Target)
	items, _ := w.reviewFacts(*t, time.Now())
	if r.Rev != c.Rev || r.Dismissed || r.Stamp != reviewHash(items) {
		return ErrWorkChanged
	}
	if err := cancelReview(ctx, tx, r.Schedule); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, "UPDATE project_reviews SET dismissed=true,rev=rev+1,prepared_task=NULL,preparation='',schedule_id=NULL WHERE topic_id=$1", c.Target)
	return err
}

func currentReview(ctx context.Context, tx pgx.Tx, topic, id string) ([]ReviewItem, error) {
	w, err := readWorkspace(ctx, tx)
	if err != nil {
		return nil, err
	}
	r := w.review(topic)
	t := w.topic(topic)
	if t == nil || t.Archived || t.ManagedPaused || r.Schedule != id || r.Dismissed || w.Paused || w.Initiative == "Quiet" || w.Initiative != r.Mode {
		return nil, nil
	}
	_, items := w.reviewFacts(*t, time.Now())
	for i := range items {
		items[i].selected = r.Focus != "" && items[i].ID == r.Focus
	}
	if reviewHash(items) != r.Assessment {
		return nil, nil
	}
	return items, nil
}

// Only an existing, still-live deadline permits another model check.
// Reuse this schedule so dispatch and completion revalidate the same basis.
func revisitReview(ctx context.Context, tx pgx.Tx, id, body string, facts []ReviewItem) (bool, error) {
	var choice struct {
		Deadline string    `json:"deadline"`
		At       time.Time `json:"revisitAt"`
	}
	if json.Unmarshal([]byte(body), &choice, json.RejectUnknownMembers(true)) != nil || choice.Deadline == "" {
		return false, nil
	}
	if !slices.ContainsFunc(facts, func(f ReviewItem) bool {
		return f.ID == choice.Deadline && f.Due != nil && f.Kind == "deadline" && choice.At.Before(*f.Due)
	}) {
		return false, nil
	}
	tag, err := tx.Exec(ctx, `UPDATE chat_schedules s SET due_at=$2,rev=rev+1
	WHERE s.id=$1 AND s.project_review AND NOT s.cancelled AND due_at IS NULL AND $2>now()
	AND (SELECT count(*) FROM chat_schedule_runs r WHERE r.schedule_id=s.id)=1
	AND NOT EXISTS(SELECT FROM chat_schedule_runs r WHERE r.schedule_id=s.id AND r.scheduled_for>=$2)`, id, choice.At)
	return tag.RowsAffected() == 1, err
}

// An optional local draft is not a completed task or a user alert.
// The reviewer selects an ID, never a query or destination. currentReview
// has already checked the initiative and evidence under the clock lock.
func (s *Store) investigatePrice(ctx context.Context, tx pgx.Tx, body string, facts []ReviewItem) (bool, error) {
	var choice struct {
		ID string `json:"investigate"`
	}
	if json.Unmarshal([]byte(body), &choice, json.RejectUnknownMembers(true)) != nil || choice.ID == "" {
		return false, nil
	}
	for _, fact := range facts {
		if fact.Kind == "investigate" && fact.ID == choice.ID && fact.version > 0 {
			return s.queuePrice(ctx, tx, s.schedule.now(), fact.ID, fact.version)
		}
	}
	return false, nil
}

func savePreparation(ctx context.Context, tx pgx.Tx, schedule, body string, facts []ReviewItem) (bool, error) {
	var choice struct {
		Task  string `json:"prepare"`
		Draft string `json:"draft"`
	}
	if json.Unmarshal([]byte(body), &choice, json.RejectUnknownMembers(true)) != nil || !agenttools.Text(strings.ReplaceAll(choice.Draft, "\n", " "), 900) || strings.ContainsAny(choice.Draft, "<>@") || strings.Contains(choice.Draft, "://") ||
		!slices.ContainsFunc(facts, func(i ReviewItem) bool { return i.Kind == "ready" && i.ID == choice.Task }) {
		return false, nil
	}
	tag, err := tx.Exec(ctx, `UPDATE project_reviews SET prepared_task=$2,preparation=$3,rev=rev+1 WHERE schedule_id=$1 AND NOT dismissed`, schedule, choice.Task, choice.Draft)
	return tag.RowsAffected() == 1, err
}

func (j *Job) reviewHistory(ctx context.Context, tx pgx.Tx) error {
	var id string
	err := tx.QueryRow(ctx, `SELECT s.id::text FROM chat_schedule_runs r JOIN chat_schedules s ON s.id=r.schedule_id WHERE s.project_review AND r.turn_id=$1`, j.id).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	facts, err := currentReview(ctx, tx, j.topic, id)
	if err != nil {
		return err
	}
	if len(facts) == 0 {
		return ErrWorkChanged
	}
	j.reviewID = id
	// Dates first when the prompt must be clipped. Keep the underlying
	// revision check over all facts, including those omitted for space.
	slices.SortStableFunc(facts, func(a, b ReviewItem) int {
		if a.Due != nil && b.Due != nil {
			return a.Due.Compare(*b.Due)
		}
		if a.Due != nil {
			return -1
		}
		if b.Due != nil {
			return 1
		}
		return 0
	})
	feedback, err := recentResearch(ctx, tx, j.topic)
	if err != nil {
		return err
	}
	report := struct {
		Feedback researchSignals `json:"researchFeedback,omitzero"`
		Now      time.Time       `json:"now"`
		Items    []ReviewItem    `json:"items"`
		Omitted  int             `json:"omitted,omitzero"`
	}{Now: j.asOf, Items: facts, Feedback: feedback}
	for {
		data, err := json.Marshal(report)
		if err != nil {
			return err
		}
		if len(data) <= 16<<10 {
			j.history = []line{{Author: "owner", Body: string(data)}}
			return nil
		}
		report.Items = report.Items[:len(report.Items)/2]
		report.Omitted = len(facts) - len(report.Items)
	}
}

func reviewAfterChange(ctx context.Context, tx pgx.Tx, topic string) error {
	// Either side can change first. Recheck dated neighbors locally as a
	// batch, spending a scheduled turn only if their evidence changed.
	_, err := tx.Exec(ctx, `UPDATE project_reviews SET next_at=least(next_at,now()+interval '1 minute')
        WHERE topic_id=$1 OR topic_id IN(SELECT topic FROM project_dates WHERE topic<>$1)`, topic)
	return err
}
