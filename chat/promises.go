package chat

import (
	"context"
	"encoding/json/v2"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"waddleby.local/waddleby/agenttools"
)

// The model can nominate local work. Only the server can bind an account,
// thread, topic or message. The supporting quote never becomes an instruction.
type promise struct {
	Title string `json:"title"`
	Quote string `json:"quote"`
	Who   string `json:"who"`
	// When holds the spoken words that At was worked out from.
	When string `json:"when,omitempty"`
	At   string `json:"at,omitempty"`
	Next string `json:"next,omitempty"`
}
type pendingPromise struct {
	Slot      string    `json:"slot,omitempty"`
	Ref       string    `json:"ref,omitempty"`
	Kind      string    `json:"kind,omitempty"`
	Title     string    `json:"title"`
	Who       string    `json:"who"`
	Due       time.Time `json:"due"`
	CheckOnly bool      `json:"checkOnly"`
	Next      string    `json:"next"`
}

func groundedPromises(candidates []promise, now time.Time, supports func(promise) bool) []pendingPromise {
	var result []pendingPromise
	for _, p := range candidates {
		if len(result) >= 3 {
			break
		}
		p.Title, p.Quote, p.Next = agenttools.OneLine(p.Title), agenttools.OneLine(p.Quote), agenttools.OneLine(p.Next)
		if p.Who != "owner" && p.Who != "other" || !agenttools.Text(p.Title, 180) || !agenttools.Text(p.Quote, 320) || len(strings.Fields(p.Quote)) < 3 || p.Next != "" && !agenttools.Text(p.Next, 240) || !supports(p) {
			continue
		}
		due, ok := agenttools.CommitmentTime(p.At, now)
		if !ok || !due.After(now) || due.After(now.AddDate(2, 0, 0)) {
			continue
		}
		result = append(result, pendingPromise{Title: strings.TrimSpace(p.Title), Who: p.Who, Due: due, CheckOnly: p.At == "", Next: strings.TrimSpace(p.Next), Ref: workReference(p.Quote)})
	}
	return result
}

func queuePromises(ctx context.Context, tx pgx.Tx, id string, work []pendingPromise) error {
	if len(work) == 0 {
		return nil
	}
	_, err := tx.Exec(ctx, "UPDATE brief_items SET promises=$2 WHERE source_id=$1", id, work)
	return err
}

func savePromises(ctx context.Context, tx pgx.Tx, topic, message, event string, work []pendingPromise) error {
	if len(work) == 0 {
		return nil
	}
	var source, account, sender, thread, kind string
	if event != "" {
		var key, ref string
		err := tx.QueryRow(ctx, `SELECT e.resource_id,coalesce(n.ref,'') FROM connector_events e JOIN connector_accounts a ON a.id=e.connector AND a.account=e.account
 LEFT JOIN visible_reports v ON v.event_id=e.id LEFT JOIN matter_nodes n ON n.id=v.issue
 WHERE e.id=$1 AND (e.topic_id=$2 OR e.state NOT IN ('delivered','deferred')) AND NOT EXISTS(SELECT FROM matter_withdrawals w WHERE w.connector=e.connector AND w.withdrawn_at>=e.received_at)`, event, topic).Scan(&key, &ref)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if strings.HasPrefix(key, "slack:") {
			kind = "Slack"
		} else {
			kind = "Gmail"
		}
		for i := range work {
			if work[i].Ref == "" && strings.Contains(ref, "/") {
				work[i].Ref = ref
			}
		}
	}
	if kind == "Gmail" {
		// Only a provider-supplied, current sender and thread can complete an
		// inferred mail promise. A similar subject from another account cannot.
		err := tx.QueryRow(ctx, `SELECT e.connector,e.account,e.mail_sender,r->>'thread'
    FROM connector_events e JOIN connector_accounts a ON a.id=e.connector AND a.account=e.account
    CROSS JOIN LATERAL jsonb_array_elements(a.resources) r
    WHERE e.id=$1 AND e.resource_id LIKE 'mail:%' AND r->>'id'=e.resource_id AND r->>'version'=e.resource_version
    AND length(e.mail_sender) BETWEEN 3 AND 160 AND coalesce(r->>'thread','')<>'' LIMIT 1`, event).Scan(&source, &account, &sender, &thread)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
	}
	for _, p := range work {
		label := kind
		if label == "" {
			label = p.Kind
		}
		if label == "" {
			label = "Meeting"
		}
		var id string
		err := tx.QueryRow(ctx, `INSERT INTO chat_commitments(topic_id,origin,title,waiting_on,due_at,next_step,check_only,source,account,cue,reply_thread,success_test)
  SELECT $1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$3
  WHERE NOT EXISTS(SELECT FROM chat_commitments WHERE topic_id=$1 AND lower(title)=lower($3) AND (origin=$2 OR updated_at>now()-interval '2 days'))
  ON CONFLICT DO NOTHING RETURNING id::text`, topic, message, p.Title, p.Who, p.Due, p.Next, p.CheckOnly, source, account, sender, thread).Scan(&id)
		if errors.Is(err, pgx.ErrNoRows) {
			// A matching title alone is insufficient to attach evidence to someone else's promise.
			err = tx.QueryRow(ctx, `SELECT c.id::text FROM chat_commitments c WHERE c.topic_id=$1 AND lower(c.title)=lower($2)
 AND c.state IN ('waiting','due') AND c.waiting_on=$3 AND (c.origin=$4 OR (strpos($5,'/')>0 AND EXISTS(
 SELECT FROM commitment_sources s WHERE s.commitment=c.id AND s.ref=$5)) OR ($6<>'' AND c.source=$6 AND c.account=$7 AND c.reply_thread=$8))`, topic, p.Title, p.Who, message, p.Ref, source, account, thread).Scan(&id)
			if errors.Is(err, pgx.ErrNoRows) {
				continue
			}
		}
		if err == nil {
			err = addCommitmentSource(ctx, tx, id, message, label, p.Ref, event)
			if err == nil && p.Slot != "" {
				_, err = tx.Exec(ctx, "UPDATE commitment_sources SET meeting_slot=$3 WHERE commitment=$1 AND message=$2 AND meeting_slot=''", id, message, p.Slot)
			}
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func (b briefItem) promiseEvent() string {
	if b.kind == "event" {
		return b.id
	}
	return ""
}
func (c *assistantCheck) meetingPromises(raw string, now time.Time) []pendingPromise {
	var response struct {
		Promises []promise `json:"promises"`
	}
	if c.Calendar == "" || !c.read.Load() || json.Unmarshal([]byte(raw), &response) != nil {
		return nil
	}
	return groundedPromises(response.Promises, now, func(p promise) bool {
		found := false
		c.notes.Range(func(key, value any) bool { found = agenttools.Quotes(key.(string), p.Quote); return !found })
		return found
	})
}
