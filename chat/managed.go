package chat

import (
	"context"
	"encoding/json/v2"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/agenttools"
)

// Only the owner can delegate a standing objective. An assistant edit to
// the topic description, imported file or connector event cannot opt in.
func (c WorkChange) manageProject(ctx context.Context, tx pgx.Tx, policy SchedulePolicy) error {
	if c.fromProposal || c.Target == "" || c.Rev < 1 || c.At != "" || c.Answer != "" || c.Restore != 0 || c.Cooldown != "" || c.Booking != nil {
		return ErrWorkInvalid
	}
	if (c.Status != "start" || !agenttools.Text(c.Title, 240)) && (c.Status != "research" || !agenttools.PublicBrief(c.Title)) && (!slices.Contains([]string{"stop", "pause", "resume"}, c.Status) || c.Title != "") {
		return ErrWorkInvalid
	}
	var active, paused bool
	var research string
	err := tx.QueryRow(ctx, `SELECT managed_goal<>'',managed_paused,coalesce(managed_research::text,'') FROM topics WHERE id=$1 AND work_rev=$2 AND in_workspace AND state='active' AND NOT is_chat FOR UPDATE`, c.Target, c.Rev).Scan(&active, &paused, &research)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrWorkChanged
	}
	if err != nil {
		return err
	}
	if c.Status != "start" && (!active || c.Status == "pause" && paused || c.Status == "resume" && !paused) {
		return ErrWorkChanged
	}
	if research != "" {
		var rev int64
		err = tx.QueryRow(ctx, `SELECT rev FROM chat_schedules WHERE id=$1 AND NOT cancelled AND (due_at IS NOT NULL OR EXISTS(SELECT FROM chat_schedule_runs WHERE schedule_id=$1 AND outcome IN ('running','deferred')))`, research).Scan(&rev)
		if err == nil {
			if c.Status == "research" {
				return ErrWorkBusy
			}
			if err = retireResearch(ctx, tx, research); err != nil {
				return err
			}
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
	}
	if c.Status == "research" {
		if paused || !policy.scheduledAI {
			return ErrWorkChanged
		}
		var room bool
		if err := tx.QueryRow(ctx, "SELECT NOT paused AND initiative<>'Quiet' AND (SELECT count(*)<24"+activeSchedules+") FROM chat_automation").Scan(&room); err != nil {
			return err
		}
		if !room {
			return ErrWorkBusy
		}
		job := newID()
		if _, err := tx.Exec(ctx, `INSERT INTO chat_schedules(id,topic_id,kind,detail,cadence,zone,anchor,due_at)
 VALUES($1,$2,'research',$3,'once',$4,$5,$5)`, job, c.Target, c.Title, policy.zone.String(), policy.now().Add(15*time.Second)); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, "UPDATE topics SET managed_research=$2,work_rev=work_rev+1,rev=rev+1 WHERE id=$1", c.Target, job)
		return err
	}
	var schedule string
	if err := tx.QueryRow(ctx, `SELECT coalesce((SELECT schedule_id::text FROM project_reviews WHERE topic_id=$1),'')`, c.Target).Scan(&schedule); err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `UPDATE topics SET managed_goal=CASE WHEN $4 IN ('start','stop') THEN $3 ELSE managed_goal END,
 managed_paused=$4='pause',managed_research=NULL,milestones_planned=CASE WHEN $4 IN ('start','stop') THEN false ELSE milestones_planned END,work_rev=work_rev+1,rev=rev+1,last_activity_at=now()
 WHERE id=$1 AND work_rev=$2 AND in_workspace AND state='active' AND NOT is_chat`, c.Target, c.Rev, c.Title, c.Status)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrWorkChanged
	}
	if err = cancelReview(ctx, tx, schedule); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `UPDATE project_reviews SET next_at=now(),assessment='',schedule_id=NULL,prepared_task=NULL,preparation='',dismissed=false,rev=rev+1 WHERE topic_id=$1`, c.Target)
	return err
}

// The reviewer sees every eligible task, not just the first one in display
// order. Cross-topic prerequisites contribute status only, never their text.
func (w *Workspace) planFacts(t WorkTopic) []ReviewItem {
	if t.Blocker != "" || t.ManagedPaused {
		return nil
	}
	managed := t.ManagedGoal != ""
	if !managed && (t.Goal == "" || (w.Initiative != "Proactive" && (w.Initiative != "Balanced" || t.Next == ""))) {
		return nil
	}
	if managed && slices.ContainsFunc(w.Requests, func(r Request) bool { return r.Topic == t.ID && r.State == "pending" }) {
		return nil
	}
	var facts []ReviewItem
	ready := false
	for _, k := range w.Tasks {
		if k.Topic != t.ID || k.State == "cancelled" || k.State == "done" {
			continue
		}
		if managed && (k.State == "running" || k.State == "queued") {
			return nil
		}
		item := ReviewItem{ID: k.ID, Text: k.Title, version: k.Rev}
		if k.State == "open" && (k.Plan == nil || k.Plan.Mode == "manual" && k.Plan.Ready && k.Plan.Status == "ready") {
			item.Kind = "ready"
			ready = true
			if k.Plan != nil {
				item.Due = k.Plan.Deadline
			}
		} else if managed {
			item.Kind = "plan"
			state := k.State
			if k.Plan != nil {
				state = k.Plan.Status
			}
			item.Text = state + " · " + item.Text
		} else {
			continue
		}
		if k.Status != "" {
			item.Text += " · " + k.Status
		}
		facts = append(facts, item)
	}
	if !managed {
		if !ready {
			return nil
		}
		return append(facts, ReviewItem{Kind: "plan", Text: t.Next, version: t.Rev})
	}
	if !ready {
		if len(facts) > 0 || t.MilestonesPlanned {
			return nil
		}
		facts = append(facts, ReviewItem{Kind: "outline", ID: t.ID, Text: t.ManagedGoal, version: t.Rev})
	}
	facts = append(facts, ReviewItem{Kind: "goal", ID: t.ID, Text: t.ManagedGoal, version: t.Rev})
	if t.Limits != nil {
		if data, err := json.Marshal(t.Limits, json.Deterministic(true)); err == nil {
			facts = append(facts, ReviewItem{Kind: "plan", ID: t.ID, Text: string(data)})
		}
	}
	return facts
}

type milestone struct {
	Title string `json:"title"`
	After []int  `json:"after,omitempty"`
}

func parseMilestones(body string) []milestone {
	var plan struct {
		Milestones []milestone `json:"milestones"`
	}
	if json.Unmarshal([]byte(body), &plan, json.RejectUnknownMembers(true)) != nil || len(plan.Milestones) < 2 || len(plan.Milestones) > 5 {
		return nil
	}
	seen := map[string]bool{}
	for i := range plan.Milestones {
		plan.Milestones[i].Title = agenttools.OneLine(plan.Milestones[i].Title)
		v := plan.Milestones[i]
		key := strings.ToLower(strings.TrimSpace(v.Title))
		if key == "" || seen[key] || !agenttools.Text(v.Title, 160) {
			return nil
		}
		seen[key] = true
		// One-based backward edges make cycles and external references impossible.
		for k, ref := range v.After {
			if ref < 1 || ref > i || slices.Contains(v.After[:k], ref) {
				return nil
			}
		}
	}
	return plan.Milestones
}

// The reviewer may propose a short local checklist once. A stale response
// cannot replace edits, add steps to another project or restart a finished plan.
func saveMilestones(ctx context.Context, tx pgx.Tx, topic, body string, facts []ReviewItem) (bool, error) {
	if !slices.ContainsFunc(facts, func(f ReviewItem) bool { return f.Kind == "outline" && f.ID == topic }) {
		return false, nil
	}
	steps := parseMilestones(body)
	if steps == nil {
		return false, nil
	}
	tag, err := tx.Exec(ctx, `UPDATE topics SET milestones_planned=true,work_rev=work_rev+1,rev=rev+1 WHERE id=$1 AND managed_goal<>'' AND NOT milestones_planned`, topic)
	if err != nil || tag.RowsAffected() != 1 {
		return false, err
	}
	ids := make([]string, len(steps))
	for i, step := range steps {
		ids[i] = newID()
		if _, err = tx.Exec(ctx, `INSERT INTO chat_tasks(id,topic_id,title,plan_at,plan_position) VALUES($1,$2,$3,now(),$4)`, ids[i], topic, step.Title, i+1); err != nil {
			return false, err
		}
		if len(step.After) == 0 {
			continue
		}
		refs := make([]string, len(step.After))
		for k, ref := range step.After {
			refs[k] = ids[ref-1]
		}
		// Use the same readiness view and user controls as owner-authored plans.
		if _, err = tx.Exec(ctx, `INSERT INTO task_plans(task_id,mode,requires) VALUES($1,'manual',$2)`, ids[i], refs); err != nil {
			return false, err
		}
	}
	return true, reviewAfterChange(ctx, tx, topic)
}

// Bring only live evidence from this project into a standing review. The
// underlying review hash also fences every late or recovered intervention.
func (w *Workspace) projectSignals(t WorkTopic, now time.Time, hasPlan bool) []ReviewItem {
	if t.ManagedPaused || t.ManagedGoal == "" {
		return nil
	}
	var out []ReviewItem
	for _, edge := range w.Knowledge {
		if edge.Topic != t.ID || edge.Hidden || now.Sub(edge.Observed) > 14*24*time.Hour {
			continue
		}
		if !slices.Contains([]string{"issue", "discussed", "linked work", "follow-up", "decided", "tracks", "requires", "meeting"}, edge.Relation) {
			continue
		}
		text := shortText(edge.Subject+" · "+edge.Relation+" · "+edge.Object+" · "+edge.Proof, 360)
		if edge.Correction != "" {
			text = "Owner correction · " + edge.Correction
		}
		out = append(out, ReviewItem{ID: edge.ID, Kind: "signal", Text: text, version: edge.Rev})
		if len(out) == 6 {
			break
		}
	}
	if len(out) > 0 && !hasPlan {
		out = append(out, ReviewItem{ID: t.ID, Kind: "goal", Text: t.ManagedGoal, version: t.Rev})
	}
	return out
}

func managedIntervention(body string, facts []ReviewItem) string {
	var v struct {
		Risk  string `json:"risk"`
		Why   string `json:"why"`
		Draft string `json:"draft"`
	}
	if json.Unmarshal([]byte(body), &v, json.RejectUnknownMembers(true)) != nil || !ValidID(v.Risk) {
		return ""
	}
	// The reason stands above the evidence that the app adds itself.
	v.Why, v.Draft = agenttools.OneLine(v.Why), agenttools.Paragraphs(v.Draft)
	if !briefText(v.Why, 320) || !briefText(v.Draft, 600) {
		return ""
	}
	if !slices.ContainsFunc(facts, func(i ReviewItem) bool { return i.Kind == "goal" }) {
		return ""
	}
	for _, f := range facts {
		if f.Kind == "signal" && f.ID == v.Risk {
			return v.Why + "\n\nEvidence · " + f.Text + "\n\nSuggested response · Unsent\n" + v.Draft
		}
	}
	return ""
}
