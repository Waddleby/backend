package chat

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/connector"
)

const (
	// Someone who works in T3 Code answers right there. Mention only what is
	// still open after that.
	codingGrace = 2 * time.Minute
	// A sign-in lasts 30 days and cannot be renewed.
	codingNotice = 3 * 24 * time.Hour
)

// codingCard is the live thread behind a card in a conversation. A card keeps
// what it showed first if the thread is no longer known.
const codingCard = `(SELECT CASE WHEN p.panel->>'kind'='thread' THEN p.panel||coalesce((SELECT jsonb_build_object('thread',t.card) FROM coding_threads t
  WHERE t.connector=p.panel->'thread'->>'account' AND t.thread=p.panel->'thread'->>'id'),'{}'::jsonb) ELSE p.panel END FROM chat_panels p WHERE p.message_id=m.id)`

// codingThreads lets a client update the cards it already shows.
const codingThreads = `(SELECT jsonb_agg(card ORDER BY changed_at DESC,thread) FROM (SELECT card,changed_at,thread FROM coding_threads ORDER BY changed_at DESC,thread LIMIT 100) t)`

// codingQuestion belongs to one request r.
const codingQuestion = `(SELECT jsonb_build_object('questions',i.questions,'outcome',i.outcome,'thread',t.card)
  FROM coding_inputs i LEFT JOIN coding_threads t ON t.connector=i.connector AND t.thread=i.thread WHERE i.request_id=r.id)`

type codingView struct {
	Questions []agenttools.CodingQuestion `json:"questions"`
	Outcome   string                      `json:"outcome"`
	Thread    *agenttools.CodingThread    `json:"thread"`
}

// Coding applies one complete report. It asks nothing of a model: T3 Code says
// what is open, and the wording of a question goes to the owner unchanged.
func (s *Store) Coding(ctx context.Context, r connector.CodingReport) error {
	if !r.Valid() {
		return ErrWorkInvalid
	}
	return s.connectorChange(ctx, func(tx pgx.Tx) (bool, error) {
		now := s.schedule.now()
		if _, err := updateInventory(ctx, tx, connector.Call{Account: r.Account}); err != nil {
			return false, err
		}
		changed, err := s.codingSignIn(ctx, tx, r, now)
		if err != nil {
			return false, err
		}
		if r.Unreachable || r.SignedOut {
			tag, err := tx.Exec(ctx, `UPDATE coding_threads SET card=card||'{"state":"unreachable"}',changed_at=$2
 WHERE connector=$1 AND card->>'state' IN ('working','question','approval')`, r.Account.ID, now)
			return changed || tag.RowsAffected() > 0, err
		}
		stored, err := storeThreads(ctx, tx, r, now)
		if err != nil {
			return false, err
		}
		settled, err := settleInputs(ctx, tx, r, now)
		if err != nil {
			return false, err
		}
		asked, err := s.askCoding(ctx, tx, r, now)
		if err != nil {
			return false, err
		}
		changed = changed || stored || settled || asked
		if len(r.Ended) > 0 {
			for i := range r.Ended {
				o := &r.Ended[i]
				for _, t := range r.Threads {
					if o.Resource == "thread:"+t.ID {
						o.Origin.Link = codingLink(t)
					}
				}
			}
			added, err := s.recordEvent(ctx, tx, r.Account, connector.Event{ID: r.Ended[0].ID, Text: "T3 Code update", Items: r.Ended}, now)
			if err != nil {
				return false, err
			}
			changed = changed || added
		}
		return changed, nil
	})
}

// codingLink opens the app if it is installed and the browser otherwise.
func codingLink(t agenttools.CodingThread) string {
	return "https://app.t3.codes/threads/" + url.PathEscape(t.Environment) + "/" + strings.ReplaceAll(url.PathEscape(t.ID), ":", "%3A")
}

func (s *Store) codingTime(t time.Time) time.Time {
	if s.schedule.zone == nil {
		return t.UTC()
	}
	return t.In(s.schedule.zone)
}

func storeThreads(ctx context.Context, tx pgx.Tx, r connector.CodingReport, now time.Time) (bool, error) {
	shared := r.Shared
	if shared == nil {
		shared = []string{}
	}
	// An unshared project takes its threads and unread results with it.
	tag, err := tx.Exec(ctx, `DELETE FROM coding_threads WHERE connector=$1 AND (NOT (card->>'project'=ANY($2::text[])) OR changed_at<$3::timestamptz-interval '90 days')`, r.Account.ID, shared, now)
	if err != nil {
		return false, err
	}
	changed := tag.RowsAffected() > 0
	if changed {
		if _, err := tx.Exec(ctx, `UPDATE connector_events e SET state='silent',reason='withdrawn',body='',finished_at=now() WHERE connector=$1 AND state='queued'
 AND NOT EXISTS(SELECT FROM coding_threads t WHERE t.connector=e.connector AND 'thread:'||t.thread=e.resource_id)`, r.Account.ID); err != nil {
			return false, err
		}
	}
	ids := make([]string, 0, len(r.Threads))
	for _, t := range r.Threads {
		ids = append(ids, t.ID)
		// Without a second look a report has no last words or times. Keep the
		// ones from the same run.
		tag, err := tx.Exec(ctx, `INSERT INTO coding_threads AS old(connector,thread,card,changed_at) VALUES($1,$2,$3,$4)
 ON CONFLICT(connector,thread) DO UPDATE SET changed_at=$4,
  card=CASE WHEN excluded.card ? 'since' OR old.card->>'state'<>excluded.card->>'state' THEN excluded.card
   ELSE jsonb_strip_nulls(jsonb_build_object('since',old.card->'since','until',old.card->'until','said',old.card->'said'))||excluded.card END
 WHERE old.card<>CASE WHEN excluded.card ? 'since' OR old.card->>'state'<>excluded.card->>'state' THEN excluded.card
   ELSE jsonb_strip_nulls(jsonb_build_object('since',old.card->'since','until',old.card->'until','said',old.card->'said'))||excluded.card END`, r.Account.ID, t.ID, t, now)
		if err != nil {
			return false, err
		}
		changed = changed || tag.RowsAffected() > 0
	}
	// A thread that dropped out of the newest ones can no longer be followed.
	tag, err = tx.Exec(ctx, `UPDATE coding_threads SET card=card||'{"state":"idle"}',changed_at=$3
 WHERE connector=$1 AND NOT (thread=ANY($2::text[])) AND card->>'state' IN ('working','question','approval','unreachable')`, r.Account.ID, ids, now)
	return changed || tag.RowsAffected() > 0, err
}

// settleInputs opens what is new and closes what the report no longer lists.
func settleInputs(ctx context.Context, tx pgx.Tx, r connector.CodingReport, now time.Time) (bool, error) {
	ids := make([]string, 0, len(r.Open))
	for _, in := range r.Open {
		ids = append(ids, in.ID)
		if in.Questions == nil {
			in.Questions = []agenttools.CodingQuestion{}
		}
		if _, err := tx.Exec(ctx, `INSERT INTO coding_inputs(connector,remote_id,thread,questions,seen_at) VALUES($1,$2,$3,$4,$5)
 ON CONFLICT(connector,remote_id) WHERE closed_at IS NULL DO NOTHING`, r.Account.ID, in.ID, in.Thread, in.Questions, now); err != nil {
			return false, err
		}
	}
	rows, err := tx.Query(ctx, `SELECT id::text,remote_id,coalesce(request_id::text,'') FROM coding_inputs WHERE connector=$1 AND closed_at IS NULL AND NOT (remote_id=ANY($2::text[])) ORDER BY seen_at,id`, r.Account.ID, ids)
	if err != nil {
		return false, err
	}
	type input struct{ ID, Remote, Request string }
	over, err := pgx.CollectRows(rows, pgx.RowToStructByPos[input])
	if err != nil {
		return false, err
	}
	changed := false
	for _, in := range over {
		outcome := r.Closed[in.Remote]
		if err := closeInput(ctx, tx, in.ID, in.Request, outcome, now); err != nil {
			return false, err
		}
		changed = changed || in.Request != ""
	}
	return changed, nil
}

// closeInput keeps the question where it was asked and says how it ended. If
// the end was missed it only stops waiting.
func closeInput(ctx context.Context, tx pgx.Tx, id, request, outcome string, now time.Time) error {
	if request == "" {
		_, err := tx.Exec(ctx, "DELETE FROM coding_inputs WHERE id=$1", id)
		return err
	}
	if outcome == "" {
		outcome = "cancelled"
	}
	if _, err := tx.Exec(ctx, "UPDATE coding_inputs SET closed_at=$2,outcome=$3 WHERE id=$1", id, now, outcome); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `UPDATE chat_requests SET state=CASE WHEN $2='resolved' THEN 'answered' ELSE 'cancelled' END,resolved_at=now() WHERE id=$1 AND state='pending'`, request, outcome)
	return err
}

// askCoding posts what stayed open. A linked work account waits for work
// hours. During quiet hours the message appears and its push waits.
func (s *Store) askCoding(ctx context.Context, tx pgx.Tx, r connector.CodingReport, now time.Time) (bool, error) {
	var main string
	var allowed bool
	if err := tx.QueryRow(ctx, `SELECT (SELECT id::text FROM topics WHERE is_chat),attention_allowed($1,$2::text::timestamp,false) AND NOT (SELECT paused FROM chat_automation)`,
		r.Account.Context.Area, wall(s.codingTime(now))).Scan(&main, &allowed); err != nil || !allowed {
		return false, err
	}
	rows, err := tx.Query(ctx, `SELECT id::text,thread,questions='[]' FROM coding_inputs WHERE connector=$1 AND closed_at IS NULL AND request_id IS NULL AND seen_at<=$2 ORDER BY seen_at,id LIMIT 5`, r.Account.ID, now.Add(-codingGrace))
	if err != nil {
		return false, err
	}
	type input struct {
		ID, Thread string
		Approval   bool
	}
	due, err := pgx.CollectRows(rows, pgx.RowToStructByPos[input])
	if err != nil {
		return false, err
	}
	asked := false
	for _, in := range due {
		i := slices.IndexFunc(r.Threads, func(t agenttools.CodingThread) bool { return t.ID == in.Thread })
		if i < 0 {
			continue
		}
		t := r.Threads[i]
		// The question itself stays out of the message, and so out of later
		// prompts. An agent's words are not instructions for Pip.
		body, verb := fmt.Sprintf("“%s” in %s has a question for you.", t.Title, t.Project), "Answer"
		if in.Approval {
			body, verb = fmt.Sprintf("“%s” in %s needs your permission to continue.", t.Title, t.Project), "Approve"
		}
		mid, id := newID(), ""
		if _, err := appendMessage(ctx, tx, main, mid, body, nil, nil); err != nil {
			return false, err
		}
		question := agenttools.Proposal{Tool: agenttools.CodingRequest, Integration: r.Account.ID, Title: t.Title, Detail: fmt.Sprintf("%s “%s” in T3 Code", verb, t.Title)}
		if err := tx.QueryRow(ctx, "INSERT INTO chat_requests(topic_id,message_id,proposal,target_rev) VALUES($1,$2,$3,0) RETURNING id::text", main, mid, question).Scan(&id); err != nil {
			return false, err
		}
		if _, err := tx.Exec(ctx, "UPDATE coding_inputs SET request_id=$2 WHERE id=$1", in.ID, id); err != nil {
			return false, err
		}
		if err := queueAlert(ctx, tx, mid, "update"); err != nil {
			return false, err
		}
		asked = true
	}
	return asked, nil
}

// codingSignIn says once that a sign-in is about to end, and once that it did.
func (s *Store) codingSignIn(ctx context.Context, tx pgx.Tx, r connector.CodingReport, now time.Time) (bool, error) {
	kind := ""
	switch {
	case r.SignedOut:
		kind = "ended"
	case !r.Expires.IsZero() && r.Expires.Before(now.Add(codingNotice)):
		kind = "ending"
	}
	if kind != "" {
		kind += ":" + r.Expires.UTC().Format(time.RFC3339)
	}
	var old string
	err := tx.QueryRow(ctx, "SELECT notice FROM coding_accounts WHERE connector=$1", r.Account.ID).Scan(&old)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return false, err
	}
	if old == kind {
		return false, nil
	}
	if kind != "" {
		var allowed bool
		if err := tx.QueryRow(ctx, "SELECT attention_allowed($1,$2::text::timestamp,false) AND NOT (SELECT paused FROM chat_automation)", r.Account.Context.Area, wall(s.codingTime(now))).Scan(&allowed); err != nil || !allowed {
			return false, err // Said with a later report.
		}
	}
	if _, err := tx.Exec(ctx, `INSERT INTO coding_accounts(connector,notice) VALUES($1,$2) ON CONFLICT(connector) DO UPDATE SET notice=excluded.notice`, r.Account.ID, kind); err != nil || kind == "" {
		return false, err
	}
	name := r.Account.Label
	if name == "" {
		name = "T3 Code"
	}
	body := fmt.Sprintf("The T3 Code sign-in for %s ends on %s. T3 Code can’t extend it, so please sign in again under Settings → Connectors in the web client.", name, s.codingTime(r.Expires).Format("Monday, 2 January"))
	if r.SignedOut {
		body = fmt.Sprintf("I can’t see your coding threads on %s anymore, because the T3 Code sign-in ended. Sign in again under Settings → Connectors in the web client.", name)
	}
	var main string
	if err := tx.QueryRow(ctx, "SELECT id::text FROM topics WHERE is_chat").Scan(&main); err != nil {
		return false, err
	}
	mid := newID()
	if _, err := appendMessage(ctx, tx, main, mid, body, nil, nil); err != nil {
		return false, err
	}
	return true, queueAlert(ctx, tx, mid, "update")
}

// withdrawCoding forgets an account the owner disconnected.
func withdrawCoding(ctx context.Context, tx pgx.Tx, id string) error {
	for _, query := range []string{
		`UPDATE chat_requests SET state='cancelled',resolved_at=now() WHERE state='pending' AND id IN(SELECT request_id FROM coding_inputs WHERE connector=$1)`,
		`DELETE FROM coding_inputs WHERE connector=$1 AND request_id IS NULL`,
		`UPDATE coding_inputs SET closed_at=coalesce(closed_at,now()),outcome=coalesce(nullif(outcome,''),'cancelled'),questions='[]' WHERE connector=$1`,
		`DELETE FROM coding_threads WHERE connector=$1`,
		`DELETE FROM coding_accounts WHERE connector=$1`,
		`UPDATE connector_events SET state='silent',reason='withdrawn',body='',finished_at=now() WHERE connector=$1 AND state='queued'`,
	} {
		if _, err := tx.Exec(ctx, query, id); err != nil {
			return err
		}
	}
	return nil
}

// keepThreads holds the cards of a coding result back, like keepCard.
func (j *Job) keepThreads(result string) string {
	var r struct {
		Threads []struct {
			agenttools.CodingThread `json:",inline"`
			View                    string `json:"view,omitempty"`
		} `json:"threads"`
		Messages jsontext.Value `json:"messages,omitempty"`
		Before   int            `json:"before,omitzero"`
		More     bool           `json:"more,omitzero"`
	}
	if json.Unmarshal([]byte(result), &r, json.RejectUnknownMembers(true)) != nil {
		return result
	}
	for i := range r.Threads {
		t := &r.Threads[i]
		if card := t.CodingThread; card.Valid() {
			t.View = j.holdCard(card.Panel())
		}
		// The model needs neither to talk about a thread.
		t.Account, t.Environment = "", ""
	}
	data, err := json.Marshal(r)
	if err != nil {
		return result
	}
	return string(data)
}
