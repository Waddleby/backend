package chat

import (
	"context"
	"slices"

	"time"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/connector"
)

func routineTime(now time.Time, trigger, at string, days []string) time.Time {
	if trigger == "schedule" {
		return nextBrief(now, at, days)
	}
	return now.Truncate(time.Minute).Add(time.Minute)
}

// Event checks use the same fresh calendar inventory as meeting preparation.
// A meeting occurrence, rather than each change to its supporting tasks, fires once.
func meetingWindow(ctx context.Context, tx pgx.Tx, now time.Time, seen []string, area string) ([]briefItem, []string, error) {
	var inventories []struct {
		Area   string               `json:"area"`
		Source string               `json:"source"`
		Items  []connector.Resource `json:"items"`
	}
	err := tx.QueryRow(ctx, `SELECT coalesce(jsonb_agg(x),'[]') FROM (SELECT source,account_area AS area,jsonb_agg(observation ORDER BY resource) items FROM `+calendarResources+` WHERE attention_allowed(account_area,$1::text::timestamp,false) GROUP BY source,account_area ORDER BY source) x`, wall(now)).Scan(&inventories)
	if err != nil {
		return nil, nil, err
	}
	var lead int
	if err := tx.QueryRow(ctx, "SELECT lead_minutes FROM attention_settings").Scan(&lead); err != nil {
		return nil, nil, err
	}
	var plans []meetingPlan
	for _, data := range inventories {
		if data.Source != "google" && area != "" && area != data.Area {
			continue
		}
		route := data.Source
		if route == "google" {
			route = ""
		}
		plans = append(plans, meetings(route, data.Items, now)...)
	}
	slices.SortStableFunc(plans, func(a, b meetingPlan) int { return a.start.Compare(b.start) })
	links, err := calendarLinks(ctx, tx)
	if err != nil {
		return nil, nil, err
	}
	var upcoming []appointment
	var selected []*meetingPlan
	var slots []string
	for _, m := range plans {
		if m.start.After(now.Add(time.Duration(lead) * time.Minute)) {
			break
		}
		if m.account == "" && !calendarMatches(links, area, m.source.ID, m.title) {
			continue
		}
		if !slices.Contains(seen, m.slot) {
			if len(upcoming) == 5 {
				continue
			}
			if m.source.Meeting.Host {
				m.title += " · You’re hosting"
			}
			if m.overlap {
				m.title += " · Schedule conflict"
			}
			selected = append(selected, &m)
			upcoming = append(upcoming, m.appointment)
		}
		slots = append(slots, m.slot)
	}
	items := calendarItems(upcoming, now)
	for i := range items {
		items[i].meeting = selected[i]
	}
	return items, slots, nil
}

func (p BriefPlan) snapshot(ctx context.Context, tx pgx.Tx, main bool, local time.Time, seen []string) (*MessageBrief, []string, error) {
	brief := newBrief(p.Title, local)
	brief.Area = p.Area
	topic := p.Topic
	if main && p.Trigger != "meeting" {
		topic = ""
	}
	tomorrow := p.Window == "tomorrow"
	start := local
	if tomorrow {
		start = nextDayStart(local)
	}
	var meetings []briefItem
	var event []string
	if p.Trigger == "meeting" {
		var err error
		meetings, event, err = meetingWindow(ctx, tx, local, seen, p.Area)
		if err != nil || len(meetings) == 0 {
			return brief, event, err
		}
	}
	items, err := agendaFor(ctx, tx, start, local, topic, p.Area, true, p.Trigger != "meeting" && (p.Condition == "calendar" || slices.Contains(p.Sections, "calendar")))
	if err != nil {
		return nil, nil, err
	}
	items = append(items, meetings...)
	if p.Condition != "" && !slices.ContainsFunc(items, func(i briefItem) bool {
		return i.kind == p.Condition || p.Condition == "deadline" && i.kind == "obligation"
	}) {
		return brief, seen, nil
	}
	if len(meetings) > 0 {
		for _, item := range meetings {
			brief.meetingKey = signature(brief.meetingKey, item.meeting.slot, item.meeting.source.Version)
		}
		// Keep possible connections out of the public agenda. A preview or an
		// unavailable worker must never present a guess as a meeting fact.
		items = slices.DeleteFunc(items, func(item briefItem) bool {
			if item.kind != "task" && item.kind != "decision" {
				return false
			}
			if item.topic == p.Topic && slices.Contains(p.Sections, item.kind+"s") && meetingLabel(item.body) && len(brief.meetingCandidates) < 6 {
				brief.meetingCandidates = append(brief.meetingCandidates, briefSource{fingerprint(item.id + "|" + item.body)[:16], "candidate " + item.kind, shortText(item.body, 180)})
			}
			return true
		})
	}
	brief.agenda(items, p.Sections, tomorrow)
	if main {
		for _, v := range meetings {
			if err := brief.continueSeries(ctx, tx, p.Topic, v.meeting, local); err != nil {
				return nil, nil, err
			}
		}
	}
	if slices.Contains(p.Sections, "follow_up") {
		follow, err := followUpItems(ctx, tx, topic, p.Area, local)
		if err != nil {
			return nil, nil, err
		}
		for _, i := range follow {
			brief.add("Follow through", i)
		}
	}
	if main && slices.Contains(p.Sections, "conflicts") {
		signals, err := projectSignals(ctx, tx, local, p.Area)
		if err != nil {
			return nil, nil, err
		}
		for _, text := range signals {
			brief.note("Across projects", text)
		}
	}
	if main && slices.Contains(p.Sections, "news") {
		if err := brief.addNews(ctx, tx, p, local); err != nil {
			return nil, nil, err
		}
	}
	if slices.Contains(p.Sections, "updates") {
		labels, err := recentUpdates(ctx, tx, topic, p.Area, local)
		if err != nil {
			return nil, nil, err
		}
		for _, label := range labels {
			brief.note("Recent updates", label)
		}
	}
	return brief, event, nil
}

func (c WorkChange) saveBrief(ctx context.Context, tx pgx.Tx, policy SchedulePolicy) error {
	if c.Brief == nil || !c.Brief.Valid() || (c.Brief.Action != "create" && c.Brief.Action != "update") || c.Target == "" || c.Title != "" || c.Status != "" || c.Answer != "" || c.At != "" || c.Rev != 0 || c.Restore != 0 || c.Cooldown != "" || c.Booking != nil {
		return ErrWorkInvalid
	}
	var main bool
	if err := tx.QueryRow(ctx, `SELECT is_chat FROM topics WHERE id=$1 AND state='active' AND (is_chat OR in_workspace AND codex_visible)`, c.Target).Scan(&main); err != nil {
		return ErrWorkChanged
	}
	b := *c.Brief
	if !main && b.Global() {
		return ErrWorkInvalid
	}
	if c.Action == "save_brief" {
		return changeBrief(ctx, tx, policy, c.Target, b)
	}
	// A manual test uses current facts and leaves future delivery and push untouched.
	p := planFromSpec(c.Target, b)
	p.Title = "Preview · " + p.Title
	brief, _, err := p.snapshot(ctx, tx, main, policy.now().In(policy.zone), nil)
	if err != nil {
		return err
	}
	if err := p.noteGap(ctx, tx, brief, main, policy.now().In(policy.zone)); err != nil {
		return err
	}
	if b.ID != "" {
		var morning bool
		if err := tx.QueryRow(ctx, "SELECT morning FROM brief_plans WHERE id=$1 AND topic_id=$2 AND rev=$3", b.ID, c.Target, b.Rev).Scan(&morning); err != nil {
			return ErrWorkChanged
		}
		if morning {
			brief.morningActions()
		}
	}
	if len(brief.Sections) == 0 {
		brief.note("No matching items", "This routine would stay quiet right now.")
	}
	return postBrief(ctx, tx, c.Target, "preview", brief)
}

func routineSpec(b agenttools.Brief) agenttools.Brief {
	if b.Trigger == "" {
		b.Trigger = "schedule"
	}
	if b.Trigger != "schedule" {
		b.At = "00:00"
		b.Days = []string{"mon", "tue", "wed", "thu", "fri", "sat", "sun"}
		b.Delivery = "changes"
	}
	return b
}
func planFromSpec(topic string, b agenttools.Brief) BriefPlan {
	return BriefPlan{Area: b.Area, Topic: topic, Title: b.Title, Sections: b.Sections, Window: b.Window, Trigger: b.Trigger, Condition: b.Condition}
}
