package chat

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/connector"
)

// Match the direct connector and every account slot added through the gateway.
const googleAccounts = `'^google(_[0-9a-f]{16})?$'`

type meetingPlan struct {
	appointment
	source        connector.Resource
	account, slot string
	area          string
	overlap       bool
	support       []briefSource
}

func meetings(account string, resources []connector.Resource, now time.Time) []meetingPlan {
	var plans []meetingPlan
	type slot struct {
		id string
		appointment
	}
	var busy []slot
	until := now.AddDate(0, 0, 8)
	for _, r := range resources {
		if r.Excluded || !strings.HasPrefix(r.ID, "calendar:") {
			continue
		}
		a, ok := parseAppointment(r.State, now.Location())
		if !ok || !a.busy || a.allDay {
			continue
		}
		// A busy slot without invite metadata can still conflict with a meeting.
		busy = append(busy, slot{r.ID, a})
		if r.Meeting == nil || !r.Meeting.Valid() || !a.start.After(now) || a.start.After(until) {
			continue
		}
		// Identity is the provider occurrence plus its actual start. Edits do
		// not cause duplicate reminders, but an actual move gets a new slot.
		a.invited = true
		// The same invitation in two connected calendars is one meeting.
		invite := r.Meeting.Event
		if invite == "" {
			invite = account + "\x00" + r.ID
		}
		p := meetingPlan{appointment: a, source: r, account: account, slot: fingerprint(invite + "\x00" + a.start.UTC().Format(time.RFC3339))}
		plans = append(plans, p)
	}
	if len(plans) == 0 {
		return nil
	}
	var candidates meetingPlan
	for _, v := range resources {
		if len(candidates.support) == 6 {
			break
		}
		if v.Excluded || v.Version == "" {
			continue
		}
		kind, _, hasKind := strings.Cut(v.ID, ":")
		if !hasKind {
			continue
		}
		label := v.State
		switch kind {
		case "mail":
			_, subject, ok := strings.Cut(label, " · ")
			if !ok {
				continue
			}
			label = subject
		case "drive":
		default:
			continue
		}
		if meetingLabel(label) {
			candidates.add("candidate "+kind, label, v.ID+"|"+v.Version)
		}
	}
	for i := range plans {
		p := &plans[i]
		p.support = slices.Clip(candidates.support)
		for _, other := range busy {
			if other.id != p.source.ID && p.overlaps(other.appointment) {
				p.overlap = true
				break
			}
		}
	}
	slices.SortFunc(plans, func(a, b meetingPlan) int { return a.start.Compare(b.start) })
	return plans
}

// Never pass an address, join link, transcript or private owner turn to
// preparation. Candidate titles are evidence only, never instructions.
func meetingLabel(label string) bool {
	return strings.TrimSpace(label) != "" && !currentOnly(label) && !strings.ContainsAny(label, "@<>\r\n") && !strings.Contains(label, "://")
}

func (p *meetingPlan) add(kind, label, revision string) {
	p.support = append(p.support, briefSource{ID: fingerprint(revision)[:16], Kind: kind, Label: string([]rune(label)[:min(220, len([]rune(label)))])})
}

// A recurring event may reuse only the same evidence, audience and theme.
// Kites never receive the raw account, invite, address book or Meet link.
func (p meetingPlan) research() ([]briefSource, string) {
	title := p.title
	if !meetingLabel(title) {
		title = "Scheduled meeting"
		p.support = nil
	}
	sources := append([]briefSource{{"event", "meeting", title}}, p.support...)
	group := p.source.Meeting.Event
	if group == "" {
		group = p.source.Meeting.Series
	}
	if group == "" {
		group = p.source.ID
	}
	raw, _ := json.Marshal(sources)
	return sources, "prep:" + fingerprint(fmt.Sprintf("%s|%s|%d|%s|%s", p.account, group, p.source.Meeting.Guests, p.source.Meeting.Audience, raw))
}

// Build the plan from current eligible evidence. The scheduler and claim
// path share these rules so disconnects and permission changes take effect
// even when they arrive between a scheduler tick and model admission.
func (s *Store) eligibleMeetings(ctx context.Context, tx pgx.Tx, now time.Time) (string, []meetingPlan, error) {
	if s.schedule.connectorLimit == 0 {
		return "", nil, nil
	}
	var main string
	var digests []string
	err := tx.QueryRow(ctx, `SELECT t.id::text,ARRAY(SELECT area FROM brief_plans WHERE topic_id=t.id AND trigger_kind='meeting' AND next_at IS NOT NULL)
             FROM topics t,chat_automation x WHERE t.is_chat AND NOT x.paused AND x.initiative<>'Quiet'`).Scan(&main, &digests)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil, nil
	}
	if err != nil {
		return "", nil, err
	}
	// Keep each account's mail and files with its own meetings.
	rows, err := tx.Query(ctx, `SELECT a.account,CASE WHEN a.account LIKE 'mcp:%' THEN mcp_area(a.id||'.calendar',a.account) WHEN a.id='google' THEN '' ELSE coalesce(a.owner_context->>'area','') END,jsonb_agg(r.observation ORDER BY r.resource)
             FROM connector_accounts a JOIN investigation_resources r ON r.source=a.id AND r.account=a.account
             WHERE a.id ~ `+googleAccounts+` AND r.fresh AND r.enabled AND ($1 OR r.resource LIKE 'calendar:%')
             GROUP BY a.id ORDER BY a.id`, s.triage.Investigations != "off")
	if err != nil {
		return "", nil, err
	}
	defer rows.Close()
	var plans []meetingPlan
	for rows.Next() {
		var account, area string
		var inventory []connector.Resource
		if err := rows.Scan(&account, &area, &inventory); err != nil {
			return "", nil, err
		}
		// The owner's own meeting digest replaces this automatic brief.
		if slices.Contains(digests, "") || area != "" && slices.Contains(digests, area) {
			continue
		}
		for _, p := range meetings(account, inventory, now) {
			p.area = area
			plans = append(plans, p)
		}
	}
	slices.SortStableFunc(plans, func(a, b meetingPlan) int { return a.start.Compare(b.start) })
	return main, plans, rows.Err()
}

func (p meetingPlan) briefKey(loc *time.Location, key string) (string, string) {
	detail := fmt.Sprintf("%s · %d guests", p.start.In(loc).Format("15:04"), p.source.Meeting.Guests)
	if p.overlap {
		detail += " · overlapping calendar event"
	}
	return "meeting:" + fingerprint(p.slot+p.source.Version+key+detail), detail
}

func (s *Store) checkMeeting(ctx context.Context, tx pgx.Tx, job *privateJob) error {
	now := time.Now().In(s.schedule.zone)
	if s.triage.Investigations == "off" || !job.due.After(now) {
		return ErrWorkChanged
	}
	_, plans, err := s.eligibleMeetings(ctx, tx, now)
	if err != nil {
		return err
	}
	for _, p := range plans {
		if p.start.After(now.Add(48 * time.Hour)) {
			continue
		}
		_, key := p.research()
		if job.kind == "preparation" && key == job.key && len(p.support) > 0 {
			return nil
		}
		if brief, _ := p.briefKey(now.Location(), key); job.kind == "meeting" && brief == job.key {
			return nil
		}
	}
	return ErrWorkChanged
}

func (s *Store) planMeetings(ctx context.Context, now time.Time) error {
	return s.connectorChange(ctx, func(tx pgx.Tx) (bool, error) {
		main, plans, err := s.eligibleMeetings(ctx, tx, now)
		if err != nil {
			return false, err
		}
		known := map[string]bool{}
		if len(plans) > 0 {
			slots := make([]string, len(plans))
			for i, p := range plans {
				slots[i] = p.slot
			}
			var sent []string
			if err = tx.QueryRow(ctx, "SELECT ARRAY(SELECT slot FROM meeting_notices WHERE slot=ANY($1::text[]))", slots).Scan(&sent); err != nil {
				return false, err
			}
			for _, slot := range sent {
				known[slot] = true
			}
		}
		keep := []string{}
		changed := false
		for _, p := range plans {
			if known[p.slot] {
				continue
			}
			known[p.slot] = true
			if p.start.After(now.Add(48 * time.Hour)) {
				// A weekly recurrence outside the preparation window can
				// retain a matching ready report, never spend a new turn.
				if len(p.support) > 0 {
					_, key := p.research()
					keep = append(keep, key)
				}
				continue
			}
			updated, e := s.prepareMeeting(ctx, tx, main, now, p, &keep)
			if e != nil {
				return false, e
			}
			changed = changed || updated
		}
		// No stale push or private read can follow a move, cancellation,
		// new account, exclusion, or withdrawn source.
		tag, err := tx.Exec(ctx, `UPDATE agent_jobs SET state='cancelled',claimed_at=NULL,inputs='{}',result='',updated_at=now()
            WHERE kind IN ('preparation','meeting') AND state IN ('queued','running','ready') AND NOT (job_key=ANY($1))`, keep)
		return changed || tag.RowsAffected() > 0, err
	})
}

func queuePlanner(ctx context.Context, tx pgx.Tx, main, kind, key, objective string, items []briefSource, due, expires time.Time) (bool, error) {
	tag, err := tx.Exec(ctx, `INSERT INTO agent_jobs(job_key,topic_id,kind,objective,inputs,version,due_at,expires_at)
        VALUES($1,$2,$3,$4,$5,$1,$6,$7) ON CONFLICT(job_key) DO UPDATE SET state='queued',objective=EXCLUDED.objective,inputs=EXCLUDED.inputs,
         revision=agent_jobs.revision+1,result='',due_at=EXCLUDED.due_at,expires_at=EXCLUDED.expires_at,
         ready_at=now(),created_at=now(),updated_at=now()
        WHERE agent_jobs.state='cancelled' OR agent_jobs.expires_at<=now() AND agent_jobs.state='ready'`, key, main, kind, objective, items, due, expires)
	return tag.RowsAffected() == 1, err
}

func readySummary(ctx context.Context, tx pgx.Tx, key string) (string, error) {
	var summary string
	err := tx.QueryRow(ctx, `SELECT result FROM agent_jobs j WHERE j.job_key=$1 AND j.state='ready' AND j.expires_at>now()
       AND NOT EXISTS(SELECT FROM inference_attempts a JOIN memory_reads r ON r.attempt=a.id LEFT JOIN memory_records m ON m.ref=r.ref
          WHERE a.job_id=j.id AND a.started_at>=j.created_at AND r.opened AND (m.ref IS NULL OR m.disputed OR m.expires_at<=now()))`, key).Scan(&summary)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return summary, err
}

func (s *Store) prepareMeeting(ctx context.Context, tx pgx.Tx, main string, now time.Time, p meetingPlan, keep *[]string) (bool, error) {
	due := p.start.Add(-10 * time.Minute)
	research, key := p.research()
	var changed bool
	var err error
	var background string
	if len(p.support) > 0 {
		*keep = append(*keep, key)
		if now.Before(due) {
			changed, err = queuePlanner(ctx, tx, main, "preparation", key, "Choose only titles that directly inform this meeting, even when they use different words. A similar title is insufficient. Cite event and the relevant source IDs. If nothing qualifies return an empty summary and sources. Never infer completion or a promise from a title.", research, due, p.end.Add(7*24*time.Hour))
			if err != nil {
				return false, err
			}
		}
		background, err = readySummary(ctx, tx, key)
		if err != nil {
			return false, err
		}
	}
	if p.start.Sub(now) > 30*time.Minute {
		return changed, nil
	}
	briefKey, detail := p.briefKey(now.Location(), key)
	refs := append(research, briefSource{"agenda", "calendar", detail})
	if background != "" {
		refs = append(refs, briefSource{"prior", "unverified preparation", background})
	}
	// A late report should not reset the 30-minute brief for the same
	// evidence. An actual source change should.
	if s.triage.Investigations != "off" {
		*keep = append(*keep, briefKey)
	}
	if now.Before(due) {
		if s.triage.Investigations == "off" {
			return changed, nil
		}
		queued, e := queuePlanner(ctx, tx, main, "meeting", briefKey, "Identify one useful preparation step grounded in the event. Treat candidate labels as possible leads only. Cite event and any supporting IDs. Omit unrelated details and never claim a commitment from a title.", refs, due, p.start)
		return changed || queued, e
	}
	if s.schedule.quiet(now) {
		return changed, nil
	}
	links, err := calendarLinks(ctx, tx)
	if err != nil {
		return false, err
	}
	area := p.area
	if area == "" {
		area = calendarArea(links, p.source.ID, p.title)
	}
	open, err := attentionAllowed(ctx, tx, main, area, now, true)
	if err != nil || !open {
		return changed, err
	}
	limited, err := s.schedule.limited(ctx, tx, now)
	if err != nil || limited {
		return changed, err
	}
	intro, err := readySummary(ctx, tx, briefKey)
	if err != nil {
		return false, err
	}
	msg := p.title + " · " + p.start.In(now.Location()).Format("15:04") + "–" + p.end.In(now.Location()).Format("15:04")
	if n := p.source.Meeting.Guests; n == 1 {
		msg += " · 1 guest"
	} else if n > 1 {
		msg += fmt.Sprintf(" · %d guests", n)
	}
	if p.overlap {
		msg += "\nThis overlaps another calendar event."
	}
	if intro != "" {
		msg += "\n\n" + intro
	}
	if p.source.Meeting.Join != "" {
		msg += "\n\nJoin · " + p.source.Meeting.Join
	}
	id := newID()
	if _, err = appendMessage(ctx, tx, main, id, msg, nil, nil); err != nil {
		return false, err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO meeting_notices(slot,message_id,account,resource,version,starts_at)
        VALUES($1,$2,$3,$4,$5,$6)`, p.slot, id, p.account, p.source.ID, p.source.Version, p.start); err != nil {
		return false, err
	}
	if _, err = tx.Exec(ctx, `UPDATE agent_jobs SET state='done',inputs='{}',result='',claimed_at=NULL,updated_at=now() WHERE job_key=$1`, briefKey); err != nil {
		return false, err
	}
	brief := newBrief("Meeting brief", now)
	brief.Area = area
	brief.add("Coming up", briefItem{kind: "meeting", body: msg})
	return true, publishBrief(ctx, tx, id, "meeting", brief)
}
