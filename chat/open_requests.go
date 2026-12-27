package chat

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/turn"
)

// Every few hours is enough for an answer that is days late.
const sentInterval = 4 * time.Hour

// requestDelay is how many working days an answer may take.
const requestDelay = 3

// requestReads names the reads behind each service. The owner allowed all of
// them without asking. The gateway checks this again.
var requestReads = map[string][]string{
	"gmail":  {"search_threads", "get_message"},
	"slack":  {"slack_read_channel", "slack_read_thread"},
	"github": {"search_pull_requests", "issue_read"},
	"linear": {"ListIssues", "QueryIssueActivity"},
}

func requestSources(accounts []turn.ToolAccount) []turn.ToolAccount {
	var found []turn.ToolAccount
	for _, a := range accounts {
		reads := requestReads[a.Service]
		if a.Principal != "" && len(reads) > 0 && (a.Poll || a.Service == "slack") && !slices.ContainsFunc(reads, func(name string) bool { return !slices.Contains(a.Read, name) }) {
			found = append(found, a)
		}
	}
	return found
}

// forgetRequests drops everything from an account that was disconnected or
// may no longer be read.
func (s *Store) forgetRequests(ctx context.Context, sources []turn.ToolAccount) error {
	accounts := make([]string, len(sources))
	for i, a := range sources {
		accounts[i] = "mcp:" + a.Principal + " " + a.ID
	}
	_, err := s.db.Exec(ctx, `WITH scans AS (DELETE FROM request_scans WHERE NOT (account=ANY($1))),
 leads AS (DELETE FROM request_leads WHERE asked_at<$2::timestamptz-interval '14 days' OR NOT EXISTS(SELECT FROM unnest($1::text[]) a WHERE split_part(a,' ',1)=request_leads.account))
 DELETE FROM open_requests WHERE NOT (account||' '||route=ANY($1))`, accounts, s.schedule.now())
	return err
}

// NoteRequest remembers where the owner asked something in a live chat.
func (s *Store) NoteRequest(ctx context.Context, account string, lead turn.RequestLead) error {
	sec, _, _ := strings.Cut(lead.Message, ".")
	at, err := strconv.ParseInt(sec, 10, 64)
	if !strings.HasPrefix(account, "mcp:") || err != nil || lead.Channel == "" {
		return ErrWorkInvalid
	}
	_, err = s.db.Exec(ctx, `INSERT INTO request_leads(account,channel,message,thread,asked_at) SELECT $1,$2,$3,$4,$5
 WHERE (SELECT count(*) FROM request_leads WHERE account=$1)<2000 ON CONFLICT DO NOTHING`, account, lead.Channel, lead.Message, lead.Thread, time.Unix(at, 0))
	return err
}

func (s *Store) scanSent(ctx context.Context, a turn.ToolAccount) error {
	account, now := "mcp:"+a.Principal, s.schedule.now().In(s.schedule.zone)
	tag, err := s.db.Exec(ctx, `INSERT INTO request_scans(account,next_check) VALUES($1,$3)
 ON CONFLICT(account) DO UPDATE SET next_check=excluded.next_check WHERE request_scans.next_check<=$2`, account+" "+a.ID, now, now.Add(sentInterval))
	if err != nil || tag.RowsAffected() == 0 {
		return err
	}
	args := []byte("{}")
	if a.Service == "slack" {
		// Read a place again only once an answer is late. The newest matter most.
		var leads []turn.RequestLead
		if err := s.db.QueryRow(ctx, `SELECT coalesce(jsonb_agg(jsonb_build_object('channel',channel,'message',message,'thread',thread)),'[]') FROM
 (SELECT * FROM request_leads WHERE account=$1 AND asked_at<$2::timestamptz-interval '48 hours' ORDER BY asked_at DESC LIMIT 40) recent`, account, now).Scan(&leads); err != nil {
			return err
		}
		if args, err = json.Marshal(leads); err != nil || len(leads) == 0 {
			return err
		}
	}
	data, err := s.Gateway(ctx, turn.Scope{Scheduled: true, PollRevision: a.Revision}, turn.ToolQuery{Action: turn.SentPoll, Account: a.ID, Tool: requestReads[a.Service][0], Arguments: string(args)})
	if err != nil {
		return err
	}
	var rows []turn.OpenRequest
	if json.Unmarshal([]byte(data.Text), &rows, json.RejectUnknownMembers(true)) != nil || len(rows) > 60 {
		return ErrWorkInvalid
	}
	return s.connectorChange(ctx, func(tx pgx.Tx) (bool, error) {
		return false, s.storeRequests(ctx, tx, account, a.ID, rows, now)
	})
}

// storeRequests replaces what is open for one account. A verdict stays with
// its message, so each one is judged once.
func (s *Store) storeRequests(ctx context.Context, tx pgx.Tx, account, route string, rows []turn.OpenRequest, now time.Time) error {
	keep := []string{}
	for _, m := range rows {
		if m.Thread == "" || m.Message == "" || m.To == "" || m.Subject == "" || (m.Words == "") != m.Review || m.Sent.IsZero() {
			return ErrWorkInvalid
		}
		keep = append(keep, m.Message)
		if _, err := tx.Exec(ctx, `INSERT INTO open_requests(account,route,thread,message,recipient,subject,words,link,sent_at,review,verdict) VALUES($1,$9,$2,$3,$4,$5,$6,$7,$8,$10,CASE WHEN $10 THEN 'yes' ELSE '' END)
 ON CONFLICT(account,thread) DO UPDATE SET message=excluded.message,recipient=excluded.recipient,subject=excluded.subject,words=excluded.words,link=excluded.link,sent_at=excluded.sent_at,review=excluded.review,verdict=excluded.verdict
 WHERE open_requests.message<>excluded.message`, account, m.Thread, m.Message, m.To, m.Subject, m.Words, m.Link, m.Sent, route, m.Review); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(ctx, "DELETE FROM open_requests WHERE account=$1 AND route=$3 AND NOT (message=ANY($2))", account, keep, route); err != nil {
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

// awaitedReplies suggests following up on the oldest open requests. The account
// must still be connected and allowed. A reply that arrived since the last
// scan, or a follow-up that is already tracked, ends one.
func awaitedReplies(ctx context.Context, tx pgx.Tx, now time.Time, main string) ([]Opportunity, error) {
	rows, err := tx.Query(ctx, `SELECT u.message,u.recipient,u.subject,u.link,u.sent_at,u.review,u.route,coalesce(c.display_label,'')
 FROM open_requests u LEFT JOIN connector_accounts c ON c.account=u.account AND c.id=split_part(u.route,'.',1)
 WHERE u.verdict='yes' AND u.sent_at>$1::timestamptz-interval '30 days'
 AND attention_allowed(mcp_area(u.route,u.account),$2::text::timestamp,false)
 AND (mcp_area(u.route,u.account)<>'work' OR day_mode($2::text::timestamp) NOT IN ('vacation','off','weekend'))
 AND NOT EXISTS(SELECT FROM jsonb_array_elements(coalesce(c.resources,'[]')) r WHERE r->>'thread'=u.thread)
 AND NOT EXISTS(SELECT FROM chat_commitments w WHERE w.state IN ('waiting','due') AND w.cue<>'' AND strpos(lower(u.recipient||' '||u.subject),lower(w.cue))>0)
 ORDER BY u.sent_at,u.message LIMIT 20`, now, wall(now))
	if err != nil {
		return nil, err
	}
	var found []Opportunity
	var message, to, subject, link, route, label string
	var sent time.Time
	var review bool
	_, err = pgx.ForEachRow(rows, []any{&message, &to, &subject, &link, &sent, &review, &route, &label}, func() error {
		if len(found) == 3 || workdaysSince(sent, now) < requestDelay {
			return nil
		}
		service, _, _ := strings.Cut(route, "_")
		source := map[string]string{"google": "Gmail", "slack": "Slack", "github": "GitHub", "linear": "Linear"}[service]
		if label != "" {
			source += " · " + label
		}
		day := sent.In(now.Location()).Format("Mon, Jan 2")
		title, reason := "No answer yet from "+shortText(to, 60), "You asked on "+day+". An answer by phone or in another app is not visible here."
		draft := "Check this thread first. If the question is still open, draft a short, friendly follow-up in the same place for my approval."
		if review {
			title, reason = "Still waiting for a review from "+shortText(to, 60), "Your pull request has not moved since "+day+"."
			draft = "Check this pull request first. If the review is still missing, draft a short, friendly reminder as a comment for my approval."
		}
		if link != "" {
			draft += " " + link
		}
		found = append(found, suggestion("awaiting", main, message, title, subject, reason, source, draft))
		return nil
	})
	return found, err
}
