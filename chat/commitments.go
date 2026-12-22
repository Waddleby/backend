package chat

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/agenttools"
)

type FollowUp struct {
	Destination string `json:"destination"`
	Draft       string `json:"draft"`
	Reviewable  bool   `json:"reviewable"`
}

type Commitment struct {
	Trail []CommitmentSource `json:"trail,omitempty"`

	CheckOnly bool      `json:"checkOnly,omitzero"`
	Goal      string    `json:"goal,omitempty"`
	WaitingOn string    `json:"waitingOn,omitempty"`
	Blocker   string    `json:"blocker,omitempty"`
	NextStep  string    `json:"nextStep,omitempty"`
	WriteID   string    `json:"writeId,omitempty"`
	Responded bool      `json:"responded,omitzero"`
	FollowUp  *FollowUp `json:"followUp,omitempty"`
	ID        string    `json:"id"`
	Topic     string    `json:"topicId"`
	Origin    string    `json:"origin"`
	Title     string    `json:"title"`
	Due       time.Time `json:"dueAt"`
	State     string    `json:"state"`
	Rev       int64     `json:"rev"`
	AlsoWatch string    `json:"alsoWatch,omitempty"`
	Source    string    `json:"source,omitempty"`
	Cue       string    `json:"cue,omitempty"`
	Notice    string    `json:"notice,omitempty"`
	Evidence  string    `json:"evidence,omitempty"`
}

const commitmentFields = `jsonb_build_object('id',c.id,'topicId',c.topic_id,'origin',c.origin,
 'title',c.title,'checkOnly',c.check_only,'dueAt',date_trunc('second',c.due_at),'state',c.state,'rev',c.revision,
 'source',c.source,'alsoWatch',nullif(c.also_source,''),'cue',c.cue,'notice',coalesce(c.notice_id::text,''),'evidence',c.evidence,'goal',c.success_test,'waitingOn',CASE WHEN c.waiting_on='' AND c.source<>'' THEN 'other' ELSE c.waiting_on END,
 'blocker',c.blocker,'nextStep',c.next_step)`
const workspaceCommitments = `(SELECT jsonb_agg(` + commitmentFields + ` || ` + trailFields + ` || jsonb_strip_nulls(jsonb_build_object('writeId',c.write_id,'responded',c.responded,'followUp',CASE WHEN c.state='due' AND c.write_id IS NOT NULL THEN ` + followupProjection + ` END)) ORDER BY c.due_at,c.id)
 FROM chat_commitments c WHERE c.state IN ('waiting','due') OR c.id IN
 (SELECT id FROM chat_commitments WHERE state IN ('done','cancelled') ORDER BY updated_at DESC,id LIMIT 50))`

func (j *Job) trackCommitment(ctx context.Context, tx pgx.Tx, p agenttools.Proposal, topic string, revs map[string]int64, message string, now time.Time) error {
	if !j.interactive || j.task != "" || j.scheduled || j.owner == "" || currentOnly(j.owner) {
		return ErrWorkInvalid
	}
	if p.Target != "" {
		if revs[p.Target] == 0 {
			return ErrWorkInvalid
		}
		topic = p.Target
	}
	if err := activeRevision(ctx, tx, topic, revs[topic]); err != nil {
		return err
	}
	due, ok := agenttools.CommitmentTime(p.At, now)
	if !ok || !due.After(now.Add(-time.Minute)) {
		return ErrWorkInvalid
	}
	if !p.WatchRequested(j.owner) {
		return ErrWorkInvalid
	}
	accounts := [2]string{}
	for i, source := range []string{p.Integration, p.AlsoWatch} {
		if source == "" {
			continue
		}
		for _, a := range j.connectors {
			if a.ID == source {
				accounts[i] = a.User
			}
		}
		if accounts[i] == "" {
			return ErrWorkInvalid
		}
		var same bool
		if err := tx.QueryRow(ctx, "SELECT EXISTS(SELECT FROM connector_accounts WHERE id=$1 AND account=$2)", source, accounts[i]).Scan(&same); err != nil {
			return err
		}
		if !same {
			return ErrWorkChanged
		}
	}
	account := accounts[0]
	var created string
	err := tx.QueryRow(ctx, `INSERT INTO chat_commitments(topic_id,origin,title,due_at,source,account,cue,success_test,waiting_on,blocker,next_step,also_source,also_account,check_only)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14) ON CONFLICT DO NOTHING RETURNING id::text`, topic, message, strings.TrimSpace(p.Title), due, p.Integration, account, strings.TrimSpace(p.Reference), p.Goal, p.Status, p.Blocker, p.Next, p.AlsoWatch, accounts[1], p.At == "").Scan(&created)
	if err == nil {
		return addCommitmentSource(ctx, tx, created, message, "Chat", workReference(p.Title+" "+p.Reference+" "+j.owner), "")
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	// A repeated request may refer to the same open commitment. Never
	// silently replace its due time, account or matching instructions.
	var same bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM chat_commitments
 WHERE topic_id=$1 AND lower(title)=lower($2) AND state IN ('waiting','due')
 AND (due_at=$3 OR $13 AND check_only) AND source=$4 AND account=$5 AND cue=$6 AND success_test=$7 AND waiting_on=$8 AND blocker=$9 AND next_step=$10 AND also_source=$11 AND also_account=$12)`,
		topic, strings.TrimSpace(p.Title), due, p.Integration, account, strings.TrimSpace(p.Reference), p.Goal, p.Status, p.Blocker, p.Next, p.AlsoWatch, accounts[1], p.At == "").Scan(&same); err != nil {
		return err
	}
	if !same {
		return ErrWorkChanged
	}
	return nil
}

func changeCommitment(ctx context.Context, tx pgx.Tx, id string, rev int64, action, at string) error {
	state := "done"
	var due *time.Time
	if action == "reschedule_commitment" {
		now := time.Now()
		next, ok := agenttools.ScheduleTime(at, now)
		if !ok || !next.After(now) {
			return ErrWorkInvalid
		}
		due, state = &next, "waiting"
	} else if at != "" {
		return ErrWorkInvalid
	} else if action == "cancel_commitment" {
		state = "cancelled"
	} else if action != "complete_commitment" {
		return ErrWorkInvalid
	}
	tag, err := tx.Exec(ctx, `UPDATE chat_commitments SET state=$3,due_at=coalesce($4,due_at),check_only=CASE WHEN $3='waiting' THEN false ELSE check_only END,
 evidence=CASE WHEN $3='done' THEN 'Marked done by the owner.' ELSE '' END,
 revision=revision+1,updated_at=now(),notice_id=CASE WHEN $3='waiting' THEN NULL ELSE notice_id END
 WHERE id=$1 AND revision=$2 AND state IN ('waiting','due')`, id, rev, state, due)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrWorkChanged
	}
	if err != nil {
		return err
	}
	return withdrawCommitment(ctx, tx, id)
}

func withdrawCommitment(ctx context.Context, tx pgx.Tx, id string) error {
	_, err := tx.Exec(ctx, `DELETE FROM brief_items WHERE source_id=$1 AND kind='commitment'`, id)
	return err
}

// A cue only nominates a possible match. Reuse the normal assessment and
// require a supporting excerpt, the same account and an unchanged revision.
type expectation struct {
	Due   *time.Time `json:"dueAt,omitempty"`
	Check *time.Time `json:"checkAt,omitempty"`
	ID    string     `json:"id"`
	Title string     `json:"title"`
	Goal  string     `json:"proofRequired,omitempty"`
	rev   int64
}

const matchingCommitment = `((c.source=e.connector AND c.account=e.account) OR (c.also_source<>'' AND c.also_source=e.connector AND c.also_account=e.account)) AND c.state IN ('waiting','due')
 AND e.observed_at>=c.created_at AND e.resource_id<>'' AND e.resource_version<>''
 AND ((c.write_id IS NULL AND c.reply_thread<>'' AND e.resource_id LIKE 'mail:%' AND lower(e.mail_sender)=lower(c.cue)
 AND EXISTS(SELECT FROM connector_accounts inbox WHERE inbox.id=e.connector AND inbox.account=e.account AND inbox.resources @> jsonb_build_array(jsonb_build_object('id',e.resource_id,'version',e.resource_version,'thread',c.reply_thread))))
 OR (c.write_id IS NULL AND c.reply_thread='' AND strpos(lower(e.body||' '||e.resource_id),lower(c.cue))>0)
 OR c.write_id IS NOT NULL AND (
   e.connector='google' AND c.reply_thread<>'' AND e.resource_id LIKE 'mail:%' AND lower(e.mail_sender)=lower(c.cue)
     AND EXISTS(SELECT FROM connector_accounts inbox WHERE inbox.id=e.connector AND inbox.account=e.account AND
        inbox.resources @> jsonb_build_array(jsonb_build_object('id',e.resource_id,'version',e.resource_version,'thread',c.reply_thread)))
   OR e.connector<>'google' AND e.resource_id=c.cue AND EXISTS(SELECT FROM connector_writes sent WHERE sent.request_id=c.write_id AND sent.resource_version<>e.resource_version)
 ))`

func attachCommitments(ctx context.Context, tx pgx.Tx, items []wakeItem) error {
	ids := make([]string, 0, len(items))
	for _, item := range items {
		ids = append(ids, item.ID)
	}
	rows, err := tx.Query(ctx, `SELECT e.id::text,m.id::text,m.title,m.success_test,m.revision,m.cue,m.also_source<>'',CASE WHEN m.write_id IS NULL THEN m.due_at END,CASE WHEN m.write_id IS NOT NULL THEN m.due_at END FROM connector_events e
 CROSS JOIN LATERAL (SELECT id,title,success_test,revision,due_at,write_id,cue,also_source FROM chat_commitments c WHERE `+matchingCommitment+`
 ORDER BY due_at,c.id LIMIT 2) m WHERE e.id=ANY($1::uuid[])`, ids)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var event, cue string
		var multiple bool
		var m expectation
		if err := rows.Scan(&event, &m.ID, &m.Title, &m.Goal, &m.rev, &cue, &multiple, &m.Due, &m.Check); err != nil {
			return err
		}
		for i := range items {
			if items[i].ID == event && (!multiple || agenttools.ContainsReference(items[i].Text+" "+items[i].Resource, cue)) {
				items[i].Waiting = append(items[i].Waiting, m)
				break
			}
		}
	}
	return rows.Err()
}

func (item wakeItem) fulfill(ctx context.Context, tx pgx.Tx, d decision) error {
	if len(item.Waiting) == 0 || d.Historical {
		return nil
	}
	// A matching reply can be inconclusive. Keep the commitment, but do not
	// propose an unanswered-message follow-up after a response arrives.
	if _, err := tx.Exec(ctx, `UPDATE chat_commitments c SET responded=true,updated_at=now()
       FROM connector_events e JOIN wake_status v ON v.id=e.id
       WHERE e.id=$1 AND v.reason='' AND c.write_id IS NOT NULL AND NOT c.responded AND `+matchingCommitment, item.ID); err != nil {
		return err
	}
	if d.Fulfilled == "" || !agenttools.Text(d.Proof, 240) || len(strings.Fields(d.Proof)) < 2 || !strings.Contains(item.Text, d.Proof) {
		return nil
	}
	for _, c := range item.Waiting {
		if c.ID != d.Fulfilled {
			continue
		}
		tag, err := tx.Exec(ctx, `UPDATE chat_commitments c SET state='done',evidence_id=e.id,evidence=$4,updated_at=now(),revision=c.revision+1
 FROM connector_events e JOIN connector_accounts a ON a.id=e.connector AND a.account=e.account
 JOIN wake_status v ON v.id=e.id
 WHERE e.id=$1 AND c.id=$2 AND c.revision=$3 AND `+matchingCommitment+` AND v.reason=''
 AND (c.write_id IS NULL OR NOT EXISTS(SELECT FROM connector_writes w JOIN chat_requests q ON q.id=w.request_id WHERE w.request_id=c.write_id
     AND (w.binding ? 'reference' OR strpos(lower(q.proposal->>'detail'),lower($4))>0)))
 AND (a.account LIKE 'mcp:%' OR a.read_at>now()-interval '5 minutes') AND NOT (a.last_gap='read_failed' AND coalesce(a.gap_at>a.read_at,false))
 AND a.resources @> jsonb_build_array(jsonb_build_object('id',e.resource_id,'version',e.resource_version))`, item.ID, c.ID, c.rev, d.Proof)
		if err != nil || tag.RowsAffected() == 0 {
			return err
		}
		return withdrawCommitment(ctx, tx, c.ID)
	}
	return nil
}

// No model is needed to keep time. Give matching in-flight observations a
// short grace period. A missing response never proves a provider did nothing.
func (s *Store) followCommitments(ctx context.Context, now time.Time) error {
	var ready bool
	const due = ` FROM chat_commitments c JOIN topics t ON t.id=c.topic_id
 WHERE c.state='waiting' AND c.due_at<=$1 AND t.state='active' AND NOT (SELECT paused FROM chat_automation)`
	if err := s.db.QueryRow(ctx, "SELECT EXISTS(SELECT 1"+due+")", now).Scan(&ready); err != nil {
		return err
	}
	if !ready {
		return s.upcomingCommitment(ctx, now)
	}
	return s.connectorChange(ctx, func(tx pgx.Tx) (bool, error) {
		var id, topic, title, source, who, next string
		var healthy, responded, outgoing bool
		err := tx.QueryRow(ctx, `SELECT c.id::text,c.topic_id::text,c.title,c.source,c.responded,c.write_id IS NOT NULL,c.waiting_on,c.next_step,
 NOT EXISTS(SELECT FROM (VALUES (c.source,c.account),(c.also_source,c.also_account)) watched(service,principal)
 WHERE watched.service<>'' AND NOT EXISTS(SELECT FROM connector_accounts a WHERE a.id=watched.service AND a.account=watched.principal
 AND a.seen_at>now()-interval '90 seconds' AND a.read_at>now()-interval '5 minutes'
 AND (a.gap_at IS NULL OR a.gap_at<c.created_at)))`+due+` AND
 (c.source='' OR c.due_at<$1-interval '5 minutes' OR NOT EXISTS(SELECT FROM connector_events e
 WHERE e.state IN ('running','queued') AND e.received_at>$1-interval '5 minutes' AND `+matchingCommitment+`))
 ORDER BY c.due_at,c.id LIMIT 1`, now).Scan(&id, &topic, &title, &source, &responded, &outgoing, &who, &next, &healthy)
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		body := "Time to follow up on “" + title + "”. Is this done?"
		if who == "owner" {
			body = "You mentioned “" + title + "”. Is that taken care of?"
		}
		if who == "other" {
			body = "Still waiting on “" + title + "”? I can help prepare a follow-up."
		}
		if source != "" {
			body = "I couldn’t confirm “" + title + "” in the updates I received. Is this done?"
			if !healthy || s.schedule.connectorLimit == 0 {
				body = "I couldn’t verify “" + title + "” because I don’t have complete updates. Is this done?"
			}
		}
		if outgoing && responded {
			body = "There was an update, but I couldn’t verify “" + title + "”. Check the reply before following up."
		} else if outgoing && healthy {
			body = "I couldn’t confirm “" + title + "”. Check the commitment before following up."
		}
		if next != "" {
			body += "\n" + next
		}
		limited, err := s.schedule.limited(ctx, tx, now)
		if err != nil {
			return false, err
		}
		var notice *string
		open, err := attentionAllowed(ctx, tx, topic, "", now.In(s.schedule.zone), true)
		if err != nil {
			return false, err
		}
		if !open || s.schedule.quiet(now) || limited {
			var release *time.Time
			if open {
				release = new(s.schedule.nextMorning(now))
			}
			if err := holdForBrief(ctx, tx, id, "commitment", topic, body, release); err != nil {
				return false, err
			}
		} else {
			mid := newID()
			notice = &mid
			if _, err = appendMessage(ctx, tx, topic, mid, body, nil, nil); err != nil {
				return false, err
			}
			if _, err = tx.Exec(ctx, `INSERT INTO commitment_notices(message_id,commitment_id,created_at) VALUES($1,$2,$3)`, mid, id, now); err != nil {
				return false, err
			}
			if err = queueAlert(ctx, tx, mid, "update"); err != nil {
				return false, err
			}
		}
		_, err = tx.Exec(ctx, `UPDATE chat_commitments SET state='due',revision=revision+1,updated_at=$2,notice_id=$3 WHERE id=$1`, id, now, notice)
		return err == nil, err
	})
}

// Give a concrete owner deadline one advance warning. Check-ins for another
// person's reply are not deadlines. Skipped prompts are never backfilled.
const upcomingPromise = ` FROM chat_commitments c JOIN topics t ON t.id=c.topic_id
 WHERE c.state='waiting' AND c.waiting_on='owner' AND NOT c.check_only
 AND c.write_id IS NULL AND c.notice_id IS NULL AND t.state='active'
 AND c.due_at>$1::timestamptz+interval '10 minutes' AND c.due_at<=$1::timestamptz+interval '90 minutes'
 AND c.updated_at<$1::timestamptz-interval '2 hours'
 AND NOT EXISTS(SELECT FROM snoozed_attention sn WHERE sn.kind='commitment' AND sn.target=c.id AND sn.resume_at>$1)
 AND (SELECT NOT paused AND initiative='Proactive' FROM chat_automation)`

func (s *Store) upcomingCommitment(ctx context.Context, now time.Time) error {
	if s.schedule.quiet(now) {
		return nil
	}
	var eligible bool
	if err := s.db.QueryRow(ctx, "SELECT EXISTS(SELECT 1"+upcomingPromise+")", now).Scan(&eligible); err != nil || !eligible {
		return err
	}
	return s.connectorChange(ctx, func(tx pgx.Tx) (bool, error) {
		if limited, err := s.schedule.limited(ctx, tx, now); err != nil || limited {
			return false, err
		}
		var id, topic, title, next string
		var due time.Time
		err := tx.QueryRow(ctx, `SELECT c.id::text,c.topic_id::text,c.title,c.next_step,c.due_at`+upcomingPromise+`
    AND attention_allowed(topic_area(t.id),$2::text::timestamp,false) ORDER BY c.due_at,c.id LIMIT 1`, now, wall(now.In(s.schedule.zone))).Scan(&id, &topic, &title, &next, &due)
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		if busy, err := conversationBusy(ctx, tx, topic); busy || err != nil {
			return false, err
		}
		mid := newID()
		text := "“" + title + "” is due at " + due.In(s.schedule.zone).Format("15:04") + "."
		if next != "" {
			text += " " + next
		} else {
			text += " Would you like help finishing it?"
		}
		if _, err := appendMessage(ctx, tx, topic, mid, text, nil, nil); err != nil {
			return false, err
		}
		if _, err := tx.Exec(ctx, "UPDATE chat_commitments SET notice_id=$2 WHERE id=$1", id, mid); err != nil {
			return false, err
		}
		if _, err := tx.Exec(ctx, "INSERT INTO commitment_notices(message_id,commitment_id,created_at) VALUES($1,$2,$3)", mid, id, now); err != nil {
			return false, err
		}
		return true, queueAlert(ctx, tx, mid, "update")
	})
}
