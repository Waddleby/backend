package chat

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/turn"
)

// Every few hours is enough for an answer that is days late.
const sentInterval = 4 * time.Hour

// requestDelay is how many working days an answer may take.
const requestDelay = 3

// sentSources are inboxes where the owner allowed Pip to read messages
// without asking.
func sentSources(plans []pollPlan) []turn.ToolAccount {
	var found []turn.ToolAccount
	for _, p := range plans {
		if p.source.Service == "gmail" && slices.Contains(p.source.Read, "get_message") {
			found = append(found, p.source)
		}
	}
	return found
}

func (s *Store) scanSent(ctx context.Context, a turn.ToolAccount) error {
	account, now := "mcp:"+a.Principal, s.schedule.now().In(s.schedule.zone)
	tag, err := s.db.Exec(ctx, `INSERT INTO request_scans(account,next_check) VALUES($1,$3)
 ON CONFLICT(account) DO UPDATE SET next_check=excluded.next_check WHERE request_scans.next_check<=$2`, account, now, now.Add(sentInterval))
	if err != nil || tag.RowsAffected() == 0 {
		return err
	}
	data, err := s.Gateway(ctx, turn.Scope{Scheduled: true, PollRevision: a.Revision}, turn.ToolQuery{Action: turn.SentPoll, Account: a.ID, Tool: turn.PollTool("gmail"), Arguments: "{}"})
	if err != nil {
		return err
	}
	var rows []turn.SentMail
	if json.Unmarshal([]byte(data), &rows, json.RejectUnknownMembers(true)) != nil || len(rows) > 60 {
		return ErrWorkInvalid
	}
	return s.connectorChange(ctx, func(tx pgx.Tx) (bool, error) {
		return false, s.storeRequests(ctx, tx, account, rows, now)
	})
}

// storeRequests replaces what is open for one account. A verdict stays with
// its message, so each one is judged once.
func (s *Store) storeRequests(ctx context.Context, tx pgx.Tx, account string, rows []turn.SentMail, now time.Time) error {
	keep := []string{}
	for _, m := range rows {
		if m.Thread == "" || m.Message == "" || m.To == "" || m.Subject == "" || m.Words == "" || m.Sent.IsZero() {
			return ErrWorkInvalid
		}
		keep = append(keep, m.Message)
		if _, err := tx.Exec(ctx, `INSERT INTO open_requests(account,thread,message,recipient,subject,words,link,sent_at) VALUES($1,$2,$3,$4,$5,$6,$7,$8)
 ON CONFLICT(account,thread) DO UPDATE SET message=excluded.message,recipient=excluded.recipient,subject=excluded.subject,words=excluded.words,link=excluded.link,sent_at=excluded.sent_at,verdict=''
 WHERE open_requests.message<>excluded.message`, account, m.Thread, m.Message, m.To, m.Subject, m.Words, m.Link, m.Sent); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(ctx, "DELETE FROM open_requests WHERE account=$1 AND NOT (message=ANY($2))", account, keep); err != nil {
		return err
	}
	return queueRequestReview(ctx, tx, now)
}

const requestReview = "requests:"

func (p *privateJob) judgesRequests() bool { return strings.HasPrefix(p.key, requestReview) }

type openRequest struct {
	message, to, subject, words string
	sent                        time.Time
}

func unjudgedRequests(ctx context.Context, tx pgx.Tx, now time.Time) ([]openRequest, []briefSource, string, error) {
	rows, err := tx.Query(ctx, "SELECT message,recipient,subject,words,sent_at FROM open_requests WHERE verdict='' ORDER BY sent_at,message LIMIT 60")
	if err != nil {
		return nil, nil, "", err
	}
	open, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (openRequest, error) {
		var m openRequest
		err := row.Scan(&m.message, &m.to, &m.subject, &m.words, &m.sent)
		return m, err
	})
	if err != nil {
		return nil, nil, "", err
	}
	// Ask only once an answer is late. Most requests settle before that.
	open = slices.DeleteFunc(open, func(m openRequest) bool { return workdaysSince(m.sent, now) < requestDelay })
	open = open[:min(len(open), 12)]
	refs := make([]briefSource, len(open))
	key := ""
	for i, m := range open {
		refs[i] = briefSource{fmt.Sprintf("S%d", i+1), "sent request", "To " + m.to + " · " + m.subject + " · sent " + m.sent.In(now.Location()).Format("Mon 2006-01-02") + " · " + m.words}
		key = signature(key, m.message)
	}
	return open, refs, requestReview + key, nil
}

// queueRequestReview lets a model decide which requests really need an answer.
// It has no tools and sees only these few lines.
func queueRequestReview(ctx context.Context, tx pgx.Tx, now time.Time) error {
	open, refs, key, err := unjudgedRequests(ctx, tx, now)
	if err != nil || len(open) == 0 {
		return err
	}
	var main string
	var quiet bool
	if err := tx.QueryRow(ctx, "SELECT t.id::text,a.paused OR a.initiative='Quiet' FROM topics t,chat_automation a WHERE t.is_chat").Scan(&main, &quiet); err != nil || quiet {
		return err
	}
	// A failed review may run again with the next scan.
	if _, err := tx.Exec(ctx, "UPDATE agent_jobs SET state='cancelled',claimed_at=NULL WHERE job_key LIKE $1 AND state IN ('queued','failed')", requestReview+"%"); err != nil {
		return err
	}
	due := now.Add(20 * time.Minute)
	_, err = queuePlanner(ctx, tx, main, "morning", key, "Judge sent requests. Local date: "+now.Format("Monday 2006-01-02")+".", refs, due, due)
	return err
}

func (p *privateJob) resolveRequests(ctx context.Context, tx pgx.Tx, now time.Time) error {
	_, refs, key, err := unjudgedRequests(ctx, tx, now)
	if err != nil {
		return err
	}
	if key != p.key {
		return ErrWorkChanged
	}
	p.inputs, err = json.Marshal(refs)
	return err
}

func (p *privateJob) finishRequests(ctx context.Context, tx pgx.Tx, now time.Time, raw string) error {
	open, refs, key, err := unjudgedRequests(ctx, tx, now)
	if err != nil {
		return err
	}
	if key != p.key {
		return ErrWorkChanged
	}
	// Only the choice counts. Any other text is never shown.
	var answer morningAnswer
	if json.Unmarshal([]byte(raw), &answer, json.RejectUnknownMembers(true)) != nil || answer.Sources == nil || len(answer.Sources) > len(refs) {
		return ErrWorkInvalid
	}
	for _, id := range answer.Sources {
		if !slices.ContainsFunc(refs, func(r briefSource) bool { return r.ID == id }) {
			return ErrWorkInvalid
		}
	}
	for i, m := range open {
		verdict := "no"
		if slices.Contains(answer.Sources, refs[i].ID) {
			verdict = "yes"
		}
		if _, err := tx.Exec(ctx, "UPDATE open_requests SET verdict=$2,words='' WHERE message=$1", m.message, verdict); err != nil {
			return err
		}
	}
	return nil
}

// workdaysSince counts full working days, so a weekend is no delay.
func workdaysSince(sent, now time.Time) int {
	n := 0
	for day := sent.In(now.Location()).AddDate(0, 0, 1); !day.After(now); day = day.AddDate(0, 0, 1) {
		if day.Weekday() != time.Saturday && day.Weekday() != time.Sunday {
			n++
		}
	}
	return n
}

// awaitedReply suggests following up on the oldest open request. The mailbox
// must still be connected and allowed. A reply that arrived since the last
// scan, or a follow-up that is already tracked, ends it.
func awaitedReply(ctx context.Context, tx pgx.Tx, now time.Time, main string) (Opportunity, error) {
	rows, err := tx.Query(ctx, `SELECT u.message,u.recipient,u.subject,u.sent_at,c.display_label
 FROM open_requests u JOIN mcp_polls p ON p.principal=u.account AND p.route LIKE '%.gmail' AND p.last_success IS NOT NULL
 JOIN connector_accounts c ON c.id=p.connector AND c.account=p.principal
 WHERE u.verdict='yes' AND u.sent_at>$1::timestamptz-interval '14 days'
 AND attention_allowed(mcp_area(p.route,p.principal),$2::text::timestamp,false)
 AND (mcp_area(p.route,p.principal)<>'work' OR day_mode($2::text::timestamp) NOT IN ('vacation','off','weekend'))
 AND NOT EXISTS(SELECT FROM jsonb_array_elements(c.resources) r WHERE r->>'thread'=u.thread)
 AND NOT EXISTS(SELECT FROM chat_commitments w WHERE w.state IN ('waiting','due') AND w.cue<>'' AND strpos(lower(u.recipient||' '||u.subject),lower(w.cue))>0)
 ORDER BY u.sent_at,u.message LIMIT 20`, now, wall(now))
	if err != nil {
		return Opportunity{}, err
	}
	type request struct {
		message, to, subject string
		sent                 time.Time
		label                string
	}
	open, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (request, error) {
		var m request
		err := row.Scan(&m.message, &m.to, &m.subject, &m.sent, &m.label)
		return m, err
	})
	if err != nil {
		return Opportunity{}, err
	}
	for _, m := range open {
		if workdaysSince(m.sent, now) < requestDelay {
			continue
		}
		source := "Gmail"
		if m.label != "" {
			source += " · " + m.label
		}
		return suggestion("awaiting", main, m.message, "No answer yet from "+shortText(m.to, 60), m.subject, "You asked on "+m.sent.In(now.Location()).Format("Mon, Jan 2")+". An answer by phone or in another app is not visible here.", source, "Check this sent thread first. If the question is still open, draft a short, friendly follow-up in the same thread for my approval."), nil
	}
	return Opportunity{}, nil
}
