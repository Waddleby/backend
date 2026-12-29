package chat

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/connector"
)

type wakeItem struct {
	// Every event keeps its own account. Links, labels and learning use it,
	// never the one of a neighbor in the same batch.
	connector, account string
	Source             string `json:"source,omitempty"` // Only in a batch of several sources.
	AccountArea        string `json:"accountArea,omitempty"`
	AccountLabel       string `json:"accountLabel,omitempty"`
	noArea             bool
	Routine            bool `json:"routine,omitempty"`
	routineTopic       string
	Links              []linkHint `json:"relationships,omitempty"`
	sample             *connector.Sample
	pattern            string
	Pattern            string        `json:"pattern,omitempty"`
	Waiting            []expectation `json:"waitingFor,omitempty"`
	conflicting        bool
	held               bool
	known              *bool      // Whether the owner knows the sender of this mail, once Gmail answered.
	late               *time.Time // It arrived then, and waited for an outage to end.
	Previous           string     `json:"previousObservation,omitempty"`
	refs               []evidenceRef
	Signals            signals `json:"signals,omitzero"`
	Related            string  `json:"related,omitempty"`
	Rule               string  `json:"deliveryRule,omitempty"`
	match              *issueMatch
	version            string
	Preference         string     `json:"ownerPreference,omitempty"`
	ID                 string     `json:"id"`
	Text               string     `json:"text"`
	Resource           string     `json:"resource,omitempty"`
	Observed           *time.Time `json:"observedAt,omitempty"`
	Audience           string     `json:"audience,omitempty"`
	// What was said before it. Quotes and promises never come from here.
	Earlier []connector.Said `json:"earlier,omitempty"`
}

type decision struct {
	ReplyQuote string          `json:"replyQuote,omitempty"`
	Phase      string          `json:"phase,omitempty"`
	Promise    *promise        `json:"promise,omitempty"`
	Area       string          `json:"area,omitempty"`
	Important  bool            `json:"important,omitempty"`
	Fulfilled  string          `json:"fulfilled,omitempty"`
	Proof      string          `json:"proof,omitempty"`
	Challenge  string          `json:"challenge,omitempty"`
	Citations  []string        `json:"citations,omitempty"`
	Finding    string          `json:"finding,omitempty"`
	Draft      *suggestedDraft `json:"draft,omitempty"`
	Evidence   string          `json:"evidence,omitempty"`
	Reply      string          `json:"reply,omitempty"`
	Why        string          `json:"why,omitempty"`
	Suggestion string          `json:"suggestion,omitempty"`
	ID         string          `json:"id"`
	Decision   string          `json:"decision"`
	// Chance is how likely the owner wants to hear about this now, 0 to 100.
	Chance *int `json:"chance,omitempty"`
	// Busy is what a notify may do while the conversation is mid-exchange.
	Busy       string `json:"busy,omitempty"`
	Urgency    string `json:"urgency"`
	Topic      string `json:"topicId"`
	Worker     string `json:"workerId,omitempty"`
	Summary    string `json:"summary"`
	Historical bool   `json:"historical"`
}

// Never assign an answer by position. Even a malformed second answer for
// the same ID makes it ambiguous. Siblings can still have a valid result.
func (j *Job) classify(raw string) map[string]decision {
	var envelope struct {
		Decisions []jsontext.Value `json:"decisions"`
	}
	strict := json.RejectUnknownMembers(true)
	if json.Unmarshal([]byte(raw), &envelope, strict) != nil {
		var old decision
		if len(j.events) != 1 || json.Unmarshal([]byte(raw), &old, strict) != nil || old.ID != "" {
			return nil
		}
		old = j.settleNames(old)
		old.ID = j.events[0].ID
		return map[string]decision{old.ID: old.tidy()}
	}
	seen := map[string]bool{}
	out := map[string]decision{}
	for _, item := range j.events {
		seen[item.ID] = false
	}
	for _, v := range envelope.Decisions {
		var key struct {
			ID string `json:"id"`
		}
		if json.Unmarshal(v, &key) != nil {
			continue
		}
		if id, ok := j.names.long[key.ID]; ok {
			key.ID = id
		}
		used, ok := seen[key.ID]
		if !ok {
			continue
		}
		if used {
			delete(out, key.ID)
			continue
		}
		seen[key.ID] = true
		var d decision
		if json.Unmarshal(v, &d, strict) == nil {
			d = j.settleNames(d)
			out[d.ID] = d.tidy()
		}
	}
	return out
}

// tidy puts every field that is shown or stored as one line on one line. A
// draft keeps its paragraphs, but never its subject, which becomes a header.
func (d decision) tidy() decision {
	d.Why, d.Suggestion = agenttools.OneLine(d.Why), agenttools.OneLine(d.Suggestion)
	d.Proof, d.ReplyQuote = agenttools.OneLine(d.Proof), agenttools.OneLine(d.ReplyQuote)
	if d.Draft != nil {
		draft := *d.Draft
		draft.Subject, draft.Body = agenttools.OneLine(draft.Subject), agenttools.Paragraphs(draft.Body)
		d.Draft = &draft
	}
	return d
}

func (d decision) outcome(quiet bool) (state, reason, alert string) {
	if len(d.Summary) > 2048 || strings.ContainsRune(d.Summary, 0) {
		return "failed", "invalid_decision", ""
	}
	switch d.Decision {
	case "silent":
		return "silent", "no_update", ""
	case "remember":
		return "silent", "triage_context", ""
	case "investigate":
		return "silent", "superseded", ""
	}
	if strings.TrimSpace(d.Summary) == "" {
		return "failed", "invalid_decision", ""
	}
	switch d.Decision {
	case "urgent":
		if d.Urgency == "immediate_safety" || d.Urgency == "irreversible_loss" {
			return "delivered", d.Urgency, "urgent"
		}
	case "forward":
		return "delivered", "forwarded", ""
	case "notify", "background":
	default:
		return "failed", "invalid_decision", ""
	}
	if quiet {
		return "deferred", "quiet_hours", ""
	}
	if d.Decision != "notify" {
		return "deferred", "background", ""
	}
	return "delivered", "timely", "update"
}

// sentUpdates tells the model how often it has interrupted the owner today.
// Only updates from connected apps carry text. Results from a conversation
// stay private to it and appear as a time and a kind.
type sentUpdates struct {
	Count  int          `json:"count"`
	Recent []sentUpdate `json:"recent,omitempty"`
}
type sentUpdate struct {
	At   string `json:"at"`
	Kind string `json:"kind"`
	Text string `json:"text,omitempty"`
}

// Read only what was sent before now, so recovery rebuilds the same prompt.
// A login code answers the owner's own sign-in, so it is no update.
func (p SchedulePolicy) updatesToday(ctx context.Context, tx pgx.Tx, now time.Time) (*sentUpdates, error) {
	local := now.In(p.zone)
	start := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, p.zone)
	rows, err := tx.Query(ctx, `WITH sent AS (
 SELECT min(e.notice_at) AS at,'app' AS kind,left(regexp_replace(m.body,'\s+',' ','g'),160) AS text FROM connector_events e JOIN messages m ON m.id=e.message_id WHERE e.notice_at>=$1 AND coalesce(e.reason,'')<>'`+codeSource+`' GROUP BY m.id,m.body
 UNION ALL SELECT created_at,'connection','' FROM connection_notices WHERE message_id IS NOT NULL AND created_at>=$1
 UNION ALL SELECT created_at,'commitment','' FROM commitment_notices WHERE created_at>=$1
 UNION ALL SELECT published_at,'meeting','' FROM meeting_notices WHERE published_at>=$1
 UNION ALL SELECT notice_at,'research','' FROM chat_schedule_runs WHERE notice_at>=$1
 UNION ALL SELECT decided_at,'draft','' FROM notice_decisions WHERE kind='booking' AND outcome='delivered' AND decided_at>=$1)
 SELECT count(*) OVER (),at,kind,text FROM sent WHERE at<=$2 ORDER BY at DESC,kind,text LIMIT 8`, start, now)
	if err != nil {
		return nil, err
	}
	var out sentUpdates
	var at time.Time
	var u sentUpdate
	_, err = pgx.ForEachRow(rows, []any{&out.Count, &at, &u.Kind, &u.Text}, func() error {
		u.At = at.In(p.zone).Format("15:04")
		out.Recent = append(out.Recent, u)
		return nil
	})
	if err != nil || out.Count == 0 {
		return nil, err
	}
	slices.Reverse(out.Recent)
	return &out, nil
}

const noticeCount = `(SELECT count(*) FROM connection_notices WHERE message_id IS NOT NULL AND created_at>=$1)+(SELECT count(*) FROM commitment_notices WHERE created_at>=$1)+(SELECT count(*) FROM meeting_notices WHERE published_at>=$1)+(SELECT count(*) FROM connector_events WHERE notice_at>=$1)+(SELECT count(*) FROM chat_schedule_runs WHERE notice_at>=$1)+(SELECT count(*) FROM notice_decisions WHERE kind='booking' AND outcome='delivered' AND decided_at>=$1)`

func (s *Store) saveWake(ctx context.Context, tx pgx.Tx, j *Job, item wakeItem, d decision, paused bool, metrics any) (string, error) {
	id := item.ID
	var source, stale, choice, rule string
	var repeated, protected, learned bool
	err := tx.QueryRow(ctx, `SELECT connector,v.reason,p.choice,e.priority OR e.watch_id IS NOT NULL,`+matchingRule+`,CASE WHEN p.choice='repeat' THEN EXISTS(
 SELECT FROM connector_events prev JOIN wake_preferences pp ON pp.id=prev.id
 WHERE prev.account=e.account AND prev.connector=e.connector AND pp.subject=p.subject AND prev.received_at<e.received_at AND prev.received_at>=e.received_at-interval '24 hours')
 WHEN p.choice='less' THEN EXISTS(SELECT FROM connector_events prev JOIN wake_preferences pp ON pp.id=prev.id
 WHERE prev.account=e.account AND prev.connector=e.connector AND pp.subject=p.subject AND prev.notice_at>=now()-interval '24 hours')
 ELSE false END,
 EXISTS(SELECT FROM learned_brief lb WHERE lb.connector=e.connector AND lb.account=e.account AND lb.subject=p.subject)
 FROM connector_events e JOIN wake_status v USING(id) JOIN wake_preferences p USING(id) WHERE id=$1 AND state='running'`, id).Scan(&source, &stale, &choice, &protected, &rule, &repeated, &learned)
	if err != nil {
		return "", err
	}
	now := s.schedule.now()
	if d.Decision == "urgent" && d.Urgency != "immediate_safety" && d.Urgency != "irreversible_loss" && item.measured() {
		d.Urgency = "immediate_safety"
	}
	var device homeDevice
	if d.Urgency == "immediate_safety" || d.Urgency == "irreversible_loss" {
		if device, err = item.device(ctx, tx, d.Urgency, now); err != nil {
			return "", err
		}
	}
	trusted := item.mayRing(d, device)
	d = d.danger(device, trusted, s.schedule.quiet(now))
	// A message stream carries dated observations, not a polled inventory.
	// This never makes the event eligible for a current-state write.
	late := d.Historical
	stream := agenttools.Provider(source)
	if (stream == "slack" || stream == "discord") && strings.HasPrefix(item.Resource, stream+":") && item.Observed != nil && stale == "unverified" && d.Worker == "" && d.Finding == "" && d.Evidence == "" && d.Draft == nil && (d.Decision == "background" || d.Decision == "notify") {
		d.Historical = true
	}
	if item.held && stale == "unverified" && d.Worker == "" && d.Finding == "" && d.Evidence == "" && d.Draft == nil {
		// Its source was current when this check began, so the record left the
		// list during the outage. That is no reason to hide what happened.
		d.Historical = true
	}
	if !paused && stale == "" && choice != "mute" && d.Decision != "" && d.Decision != "investigate" {
		if err := item.fulfill(ctx, tx, d); err != nil {
			return "", err
		}
	}
	topic := j.topic
	if item.Routine {
		topic = item.routineTopic
	}
	if rev := j.targets[d.Topic]; rev != 0 {
		var current bool
		err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM topics WHERE id=$1 AND work_rev=$2 AND state='active' AND in_workspace)`, d.Topic, rev).Scan(&current)
		if err != nil {
			return "", err
		}
		if current {
			topic = d.Topic
		}
	}
	classification := d.Decision
	if d.Chance != nil && *d.Chance >= 0 && *d.Chance <= 100 {
		if _, err := tx.Exec(ctx, "UPDATE connector_events SET chance=$2 WHERE id=$1", id, *d.Chance); err != nil {
			return "", err
		}
	}
	// Explicit rules, watches, commitments and important or verified findings
	// keep the decision they got.
	open := !paused && stale == "" && !protected && !j.critical && choice == "" && rule == "" && !learned && !d.Important && d.Worker == "" && d.Finding == "" && d.Draft == nil && len(item.Waiting) == 0
	var retimed string
	if open {
		if retimed, err = s.timing(ctx, tx, id, source, item.account, d); err != nil {
			return "", err
		}
		switch retimed {
		case "hold":
			d.Decision = "background"
		case "raise":
			d.Decision = "notify"
		}
	}
	d, override := applyPreference(choice, repeated, d)
	state, reason, alert := d.outcome(s.schedule.quiet(now))
	// Learning changes timing only. Explicit rules, watches, priority
	// events and urgent decisions always keep their own policy.
	if alert == "update" && !protected && choice == "" && rule == "" && learned {
		state, reason, alert = "deferred", "learned_brief", ""
	}
	if override != "" {
		reason = override
	}
	if d.Decision == "forward" && choice == "quiet" && d.Worker == "" {
		state, reason = "deferred", "less_often"
	}
	if (choice == "" || choice == "helpful" || choice == "less") && alert != "urgent" && (state == "delivered" || state == "deferred") {
		switch rule {
		case "important", "important_sunday":
			if d.Decision == "background" {
				if rule == "important" {
					state, reason = "silent", "important_only"
				} else {
					state, reason = "deferred", "sunday"
				}
			}
		case "brief", "sunday":
			state, reason = "deferred", rule
		}
	}
	if state == "delivered" || state == "deferred" {
		if d.Topic != "" && topic != d.Topic {
			state, reason = "silent", "inactive"
		} else if paused {
			state, reason = "silent", "paused"
		} else if stale != "" && (!d.Historical || stale == "inactive") {
			state, reason = "silent", stale
		}
	}
	if reason == "triage_context" && (paused || stale != "") {
		reason = "superseded"
	}
	// Evaluate first, then govern delivery. A private worker return or an
	// urgent decision has its own path. A trusted link outranks an inferred area.
	area := item.deliveryArea(d.Area)
	important := d.Important && (d.Decision == "notify" || d.Decision == "urgent")
	var batchAt *time.Time
	routineWork := false
	if alert != "urgent" && d.Worker == "" && (state == "delivered" || state == "deferred") {
		var allowed bool
		err = tx.QueryRow(ctx, `SELECT a,attention_allowed(a,$3::text::timestamp,$4) FROM (SELECT notice_delivery_area($5,$1,$2) a) selected`, topic, area, wall(now.In(s.schedule.zone)), important, id).Scan(&area, &allowed)
		if err != nil {
			return "", err
		}
		if !important && !protected && choice == "" && rule == "" && area != "" && reason != "sunday" {
			var cfg Attention
			if err := tx.QueryRow(ctx, "SELECT "+attentionJSON).Scan(&cfg); err != nil {
				return "", err
			}
			routineWork = area == "work" && cfg.Areas[area].Mode != "anytime" && !j.critical && d.Draft == nil && d.Finding == "" && len(item.Waiting) == 0
			if routineWork {
				local := now.In(s.schedule.zone)
				mode, e := dayMode(ctx, tx, local)
				if e != nil {
					return "", e
				}
				switch mode {
				case "off", "weekend", "vacation":
					allowed = false
				case "busy", "travel":
					if allowed && state == "delivered" {
						next := local.Add(time.Hour)
						batchAt = &next
						allowed = false
					}
				}
			}
			if cfg.HoursSet && cfg.Areas[area].Mode == "work_briefs" {
				next := workBatch(now.In(s.schedule.zone), cfg)
				batchAt = &next
				allowed = false
			}
		}
		if !allowed && reason != "sunday" {
			state, reason, alert = "deferred", "area_hours", ""
		}
	}
	if state == "delivered" && alert == "update" && !important && !protected && choice == "" && rule == "" && d.Worker == "" && d.Draft == nil && d.Finding == "" && len(item.Waiting) == 0 {
		replying, asking, e := exchange(ctx, tx, topic)
		if e != nil {
			return "", e
		}
		if replying || asking {
			action := d.whileBusy(late, asking)
			if _, err := tx.Exec(ctx, "UPDATE connector_events SET busy_action=$2 WHERE id=$1", id, action); err != nil {
				return "", err
			}
			switch action {
			case "interrupt":
				reason = "interrupted"
			case "note":
				reason, alert = "noted", ""
			default:
				state, reason, alert = "deferred", "conversation_busy", ""
			}
		}
	}
	if state == "delivered" && alert == "update" && item.late != nil && !important {
		// One summary after an outage, not a row of old alerts.
		state, reason, alert = "deferred", "late", ""
		// It is told as past news, so a source that drops out again changes nothing.
		d.Historical = true
	}
	if d.Finding != "" && !paused && stale == "" && (state == "delivered" || state == "deferred" || d.Decision == "silent") {
		var status string
		status, err = j.recordFinding(ctx, tx, item, d)
		if err != nil {
			return "", err
		}
		if status != "" {
			state, reason, alert = "silent", status, ""
		}
	}
	ref := item.reference(d.Evidence)
	if state == "delivered" || state == "deferred" {
		if ref != nil {
			valid, err := bindEvidence(ctx, tx, id, ref)
			if err != nil {
				return "", err
			}
			if !valid {
				state, reason = "silent", "superseded"
			}
		} else if d.Evidence != "" {
			state, reason = "failed", "invalid_decision"
		}
	}
	if !paused && choice != "mute" && !item.Routine && d.Worker == "" && (state == "delivered" || state == "deferred") && (stale == "" || d.Historical && stale != "inactive") {
		canFold := !protected && !important && !j.critical && choice == "" && rule == "" && !item.conflicting && item.match == nil && len(item.Waiting) == 0 && d.Draft == nil && d.Promise == nil && d.Fulfilled == "" && d.Evidence == "" && d.Finding == "" && d.Reply == "" && d.Suggestion == "" && (d.Decision == "notify" || d.Decision == "background")
		repeat, e := j.recordReport(ctx, tx, topic, item, d, canFold)
		if e != nil {
			return "", e
		}
		if repeat {
			state, reason, alert = "silent", "duplicate_finding", ""
		}
	}
	var message *string
	var notice *time.Time
	var label, resource, address, stored string
	if err := tx.QueryRow(ctx, `SELECT coalesce((SELECT display_label FROM connector_accounts x WHERE x.id=e.connector AND x.account=e.account),''),`+eventAddress+` FROM connector_events e WHERE e.id=$1`, id).Scan(&label, &source, &resource, &address, &stored); err != nil {
		return "", err
	}
	body := fromSource(source, label, strings.TrimSpace(d.Summary))
	if item.late != nil {
		body += " (arrived " + s.moment(*item.late, now) + ", checked late)"
	}
	if d.Draft != nil && (state == "delivered" || state == "deferred") {
		body += "\n\nSuggested wording for your review\n" + d.Draft.Body
	}
	if item.match != nil && (state == "delivered" || state == "deferred") {
		link := item.match
		if _, err = tx.Exec(ctx, `UPDATE connector_events SET related_issue=$2 WHERE id=$1`, id, link.key); err != nil {
			return "", err
		}
	}
	if source == "google" && strings.HasPrefix(item.Resource, "mail:") && ref != nil && ref.service == "google" && strings.HasPrefix(ref.key, "calendar:") && strings.TrimSpace(d.Reply) != "" && len(d.Reply) <= 1024 && !strings.ContainsRune(d.Reply, 0) {
		body += "\n\nSuggested reply\n" + d.Reply
	}
	if d.Worker != "" && (state == "delivered" || state == "deferred") {
		state, reason, alert = "silent", "worker_updated", ""
		err = j.routeToWorker(ctx, tx, d, body)
		if errors.Is(err, ErrWorkChanged) {
			reason = "superseded"
			err = nil
		}
		if err != nil {
			return "", err
		}
	}
	switch state {
	case "deferred":
		release := batchAt
		if reason == "sunday" {
			morning := s.schedule.sunday(now)
			release = &morning
		} else if reason == "late" {
			at := now.Add(latePause)
			release = &at
		} else if reason == "conversation_busy" {
			// Reconsider on the next brief pass, without hiding it forever.
			at := now.Add(5 * time.Minute)
			release = &at
		} else if reason != "area_hours" && !s.schedule.quiet(now) {
			morning := s.schedule.nextMorning(now)
			release = &morning
		}
		_, err = tx.Exec(ctx, `INSERT INTO brief_items(source_id,kind,topic_id,body,release_at,area,important,routine_work) VALUES($1,'event',$2,$3,$4,$5,$6,$7)`, id, topic, body, release, area, important, routineWork)
	case "delivered":
		mid := newID()
		message = &mid
		if link := eventLink(source, resource, address, stored); link != "" {
			body += "\n\n" + link
		}
		_, err = appendMessage(ctx, tx, topic, mid, body, nil, nil)
		if err != nil {
			return "", err
		}
		if alert == "urgent" && !trusted {
			alert, reason = "update", "timely" // A phone keeps its own quiet hours.
		} else if alert == "urgent" && device.mayRing {
			rings, e := device.rings(ctx, tx, id, d.Urgency)
			if e != nil {
				return "", e
			}
			if !rings {
				alert, reason = "", "repeated"
			}
		}
		if alert != "" {
			err = queueAlert(ctx, tx, mid, alert)
		}
		if alert == "update" {
			notice = &now
		}
	}
	if err != nil {
		return "", err
	}
	if d.Promise != nil && !paused && stale == "" && !d.Historical && d.Fulfilled == "" && len(item.Waiting) == 0 && (strings.HasPrefix(item.Resource, "mail:") || strings.HasPrefix(item.Resource, "slack:") && slackAuthor.MatchString(item.Text)) {
		work := groundedPromises([]promise{*d.Promise}, now.In(s.schedule.zone), func(p promise) bool { return p.Who == "other" && agenttools.Quotes(item.Text, p.Quote) })
		if state == "deferred" {
			err = queuePromises(ctx, tx, id, work)
		} else if state == "delivered" && message != nil {
			err = savePromises(ctx, tx, topic, *message, id, work)
		}
		if err != nil {
			return "", err
		}
	}
	if !paused && stale == "" && d.Fulfilled == "" {
		if err = s.learnPattern(ctx, tx, j, item, reason); err != nil {
			return "", err
		}
	}
	if err = recordNotice(ctx, tx, id, "event", state, reason, message); err != nil {
		return "", err
	}
	if state == "deferred" || state == "delivered" {
		if _, err := tx.Exec(ctx, `UPDATE notice_decisions SET policy=jsonb_strip_nulls(jsonb_build_object(
            'classification',nullif($2::text,''),'preference',nullif($3::text,''),'rule',nullif($4::text,''),'quiet',$5::boolean,'state',nullif($6::text,'')))
            WHERE source_id=$1`, id, classification, choice, rule, s.schedule.quiet(now), device.state); err != nil {
			return "", err
		}
	}
	why, idea := item.Signals.explain(d, choice)
	if reason == "conversation_busy" {
		why = "Held while a reply or question was pending in this conversation."
	}
	if retimed == "hold" && state == "deferred" {
		why = "Your earlier reactions suggest that this can wait for the brief."
	} else if retimed == "raise" && state == "delivered" {
		why = "Your earlier reactions suggest that you want to hear about this right away."
	}
	if open && classification == "silent" && state == "silent" && reason == "no_update" && d.Fulfilled == "" {
		if err := keepQuiet(ctx, tx, id, d, source, label); err != nil {
			return "", err
		}
	}
	if reason == "learned_brief" {
		idea = "You marked similar updates as less useful twice in 30 days. Rate one as Useful or reset feedback in Notifications to change this."
	}
	_, err = tx.Exec(ctx, `UPDATE connector_events SET notice_area=$11,important=$12,explanation=$9,suggestion=$10,topic_id=$2,state=$3,body=CASE WHEN $5='triage_context' THEN left(body,512) ELSE '' END,finished_at=now(),run_info=$4,reason=$5,message_id=$6,notice_at=$7,historical=$8 WHERE id=$1`, id, topic, state, metrics, reason, message, notice, d.Historical, why, idea, area, important)
	return state, err
}
