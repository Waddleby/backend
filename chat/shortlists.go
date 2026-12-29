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

type Shortlist struct {
	Changed  bool     `json:"changed,omitzero"`
	ID       string   `json:"id"`
	Topic    string   `json:"topicId"`
	Title    string   `json:"title"`
	Category string   `json:"category"`
	Basis    string   `json:"basis"`
	Rev      int64    `json:"rev"`
	Message  string   `json:"messageId"`
	Options  []Choice `json:"options"`
}
type Choice struct {
	FeedbackRev int64             `json:"feedbackRev"`
	Outcome     string            `json:"outcome,omitempty"`
	Reason      string            `json:"reason,omitempty"`
	Impact      *Impact           `json:"impact,omitempty"`
	Fit         string            `json:"fit,omitempty"`
	ID          string            `json:"id"`
	State       string            `json:"state"`
	Current     bool              `json:"current"`
	Report      agenttools.Option `json:"report"`
	Observed    time.Time         `json:"observed"`
	History     []PricePoint      `json:"history,omitempty"`
}
type PricePoint struct {
	Start        string    `json:"start,omitempty"`
	End          string    `json:"end,omitempty"`
	Source       string    `json:"source,omitempty"`
	Observed     time.Time `json:"observed"`
	Price        string    `json:"price"`
	Currency     string    `json:"currency"`
	Availability string    `json:"availability"`
}

// An absent option retains its decision. Current means this option was
// actually reported in the latest check of this group.
const visibleShortlists = `(SELECT jsonb_agg(jsonb_build_object('id',b.id,'topicId',b.topic_id,
 'title',b.title,'category',b.category,'basis',b.basis,'rev',b.rev,'changed',b.limits_rev<>(SELECT limits_rev FROM topics WHERE id=b.topic_id),'messageId',b.message_id,
 'options',(SELECT jsonb_agg(jsonb_build_object('id',o.id,'state',o.state,'feedbackRev',o.feedback_rev,'outcome',o.outcome,'reason',o.reason,'current',x.message_id=b.message_id,
 'observed',date_trunc('second',x.observed_at),'report',x.evidence,'history',
 (SELECT jsonb_agg(jsonb_build_object('observed',date_trunc('second',h.observed_at),'price',h.evidence->>'price','start',h.evidence->>'start','end',h.evidence->>'end','source',h.evidence->>'source',
 'currency',h.evidence->>'currency','availability',h.evidence->>'availability') ORDER BY h.observed_at DESC)
 FROM (SELECT evidence,observed_at FROM option_reports WHERE option_id=o.id AND observed_at<x.observed_at ORDER BY observed_at DESC LIMIT 8) h))
 ORDER BY o.state='selected' DESC,o.state='dismissed',x.message_id=b.message_id DESC,o.label,o.id)
 FROM shortlist_options o JOIN LATERAL (SELECT * FROM option_reports WHERE option_id=o.id ORDER BY observed_at DESC LIMIT 1) x ON true
 WHERE o.list_id=b.id)) ORDER BY b.observed_at DESC,b.id) FROM shortlists b)`

// Optional structured evidence must cite the researcher's own source lines.
// Never publish machine-readable metadata as part of a message or brief.
func splitComparison(body string) (string, *agenttools.Comparison) {
	before, raw, ok := strings.Cut("\n"+body, "\nSHORTLIST")
	if !ok || raw != "" && !strings.ContainsAny(raw[:1], " :\n\r\t{") {
		return body, nil
	}
	text := strings.TrimSpace(before)
	raw = strings.TrimSpace(strings.TrimPrefix(raw, ":"))
	if text == "" || text == "NO_UPDATE" {
		return "NO_UPDATE", nil
	}
	var c agenttools.Comparison
	if len(raw) > 12<<10 || json.Unmarshal([]byte(strings.TrimSpace(raw)), &c, json.RejectUnknownMembers(true)) != nil {
		return text, nil
	}
	if c.MarkPrices(); !c.Valid() {
		return text, nil
	}
	for _, o := range c.Options {
		if o.Source == "" || !strings.Contains("\n"+text+"\n", "\n"+o.Source+"\n") {
			return text, nil
		}
	}
	return text, &c
}

func saveComparison(ctx context.Context, tx pgx.Tx, topic, msg string, stamp time.Time, c agenttools.Comparison) (string, error) {
	if !c.Valid() {
		return "", ErrWorkInvalid
	}
	// A public refresh can rephrase its heading. Reuse an unambiguous
	// board only when two exact names, dates and source links agree.
	if c.Options[0].Source != "" {
		err := tx.QueryRow(ctx, `WITH candidates AS (
    SELECT b.id,b.title FROM shortlists b JOIN shortlist_options o ON o.list_id=b.id
    JOIN option_reports x ON x.option_id=o.id AND x.message_id=b.message_id
    JOIN jsonb_array_elements($5::jsonb) n ON lower(n->>'name')=lower(o.label)
     AND (n->>'source')=(x.evidence->>'source') AND (n->>'source')<>''
     AND n->>'start' IS NOT DISTINCT FROM x.evidence->>'start' AND n->>'end' IS NOT DISTINCT FROM x.evidence->>'end'
    WHERE b.topic_id=$1 AND b.category=$2 AND b.basis=$3
    GROUP BY b.id HAVING count(*)>=2
  ) SELECT CASE WHEN count(*)=1 AND NOT EXISTS(
     SELECT FROM shortlists WHERE topic_id=$1 AND category=$2 AND basis=$3 AND lower(title)=lower($4))
   THEN min(title) ELSE $4 END FROM candidates`, topic, c.Category, c.Basis, c.Title, c.Options).Scan(&c.Title)
		if err != nil {
			return "", err
		}
	}
	var id string
	err := tx.QueryRow(ctx, `INSERT INTO shortlists(topic_id,title,category,basis,observed_at,message_id,limits_rev)
 SELECT id,$2,$3,$4,$5,$6,limits_rev FROM topics WHERE id=$1 AND in_workspace AND state='active'
 ON CONFLICT(topic_id,lower(title),category,basis) DO UPDATE SET rev=shortlists.rev+1,
 observed_at=excluded.observed_at,message_id=excluded.message_id,limits_rev=excluded.limits_rev WHERE shortlists.observed_at<excluded.observed_at
 RETURNING id::text`, topic, c.Title, c.Category, c.Basis, stamp, msg).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	} // A newer comparison already arrived.
	if err != nil {
		return "", err
	}
	for _, o := range c.Options {
		_, err = tx.Exec(ctx, `WITH opt AS (
    INSERT INTO shortlist_options(list_id,label) VALUES($1,$2)
    ON CONFLICT(list_id,lower(label)) DO NOTHING RETURNING id
   ), chosen AS (
    SELECT id FROM opt UNION ALL SELECT id FROM shortlist_options WHERE list_id=$1 AND lower(label)=lower($2)
   ) INSERT INTO option_reports(option_id,message_id,observed_at,evidence) SELECT id,$3,$4,$5 FROM chosen`,
			id, o.Name, msg, stamp, o)
		if err != nil {
			return "", err
		}
	}
	return id, clearDecision(ctx, tx, topic, id)
}

func publishComparisons(ctx context.Context, tx pgx.Tx, topic, msg, turn string) error {
	var lists []agenttools.Comparison
	var at time.Time
	err := tx.QueryRow(ctx, `SELECT comparisons,started_at FROM chat_schedule_runs WHERE turn_id=$1 AND comparisons IS NOT NULL`, turn).Scan(&lists, &at)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, c := range lists {
		c.MarkPrices() // A held result can be from an earlier version.
		id, err := saveComparison(ctx, tx, topic, msg, at, c)
		if err != nil {
			return err
		}
		// Only an unambiguous result inherits the task bound before public
		// research. The public provider never receives or supplies task IDs.
		if len(lists) == 1 && id != "" {
			if _, err = tx.Exec(ctx, `UPDATE chat_tasks t SET decision_id=$1 FROM chat_schedule_runs r
              WHERE r.turn_id=$2 AND t.topic_id=$3 AND t.decision_id=r.schedule_id AND t.decision_rev=t.rev AND t.state='open'`, id, turn, topic); err != nil {
				return err
			}
		}
	}
	_, err = tx.Exec(ctx, `UPDATE chat_schedule_runs SET comparisons=NULL WHERE turn_id=$1`, turn)
	return err
}

func (c WorkChange) choose(ctx context.Context, tx pgx.Tx) error {
	if c.fromProposal || c.Target == "" || c.Rev <= 0 || c.Answer != "" || c.Title != "" || c.Status != "" || c.Cooldown != "" || c.At != "" {
		return ErrWorkInvalid
	}
	var board, old string
	var selectable bool
	err := tx.QueryRow(ctx, `SELECT b.id::text,o.state,
 EXISTS(SELECT FROM option_reports q WHERE q.option_id=o.id AND q.message_id=b.message_id AND q.evidence->>'availability'<>'unavailable')
 FROM shortlists b JOIN shortlist_options o ON o.list_id=b.id JOIN topics t ON t.id=b.topic_id
 WHERE o.id=$1 AND b.rev=$2 AND t.state='active' AND t.in_workspace`, c.Target, c.Rev).Scan(&board, &old, &selectable)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrWorkChanged
	}
	if err != nil {
		return err
	}
	state := "open"
	switch c.Action {
	case "select_option":
		if !selectable || old != "open" {
			return ErrWorkChanged
		}
		state = "selected"
		if _, err = tx.Exec(ctx, `UPDATE shortlist_options SET state='open' WHERE list_id=$1 AND state='selected'`, board); err != nil {
			return err
		}
	case "dismiss_option":
		state = "dismissed"
	case "restore_option":
		if old == "open" {
			return ErrWorkChanged
		}
	default:
		return ErrWorkInvalid
	}
	if _, err = tx.Exec(ctx, `UPDATE shortlist_options SET state=$2 WHERE id=$1`, c.Target, state); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `UPDATE shortlists SET rev=rev+1 WHERE id=$1`, board)
	return err
}

type shortlistContext struct {
	Title    string `json:"title"`
	Basis    string `json:"basis"`
	Category string `json:"category"`
	Options  []struct {
		Feedback bool   `json:"hasFeedback,omitzero"`
		Name     string `json:"name"`
		State    string `json:"state"`
		Current  bool   `json:"current"`
	} `json:"options"`
}

func comparisonContext(ctx context.Context, tx pgx.Tx, topic string) ([]shortlistContext, error) {
	var out []shortlistContext
	err := tx.QueryRow(ctx, `SELECT jsonb_agg(jsonb_build_object('title',b.title,'category',b.category,'basis',b.basis,
 'options',(SELECT jsonb_agg(jsonb_build_object('name',o.label,'state',o.state,'current',o.current,'hasFeedback',o.feedback))
 FROM (SELECT o.label,o.state,o.outcome<>'' AND o.feedback_seq>coalesce((SELECT max(context_floor) FROM chat_memory c JOIN topics t ON t.id=c.chat_id WHERE t.is_chat OR t.id=b.topic_id),0) AS feedback,EXISTS(SELECT FROM option_reports r WHERE r.option_id=o.id AND r.message_id=b.message_id) AS current
 FROM shortlist_options o WHERE o.list_id=b.id ORDER BY state='selected' DESC,3 DESC,o.label LIMIT 8)o)))
 FROM (SELECT * FROM shortlists WHERE topic_id=$1 AND agent_sees(message_id) ORDER BY observed_at DESC LIMIT 4)b`, topic).Scan(&out)
	return out, err
}

func appendComparison(lists []agenttools.Comparison, c *agenttools.Comparison) []agenttools.Comparison {
	if c == nil || slices.ContainsFunc(lists, func(x agenttools.Comparison) bool {
		return strings.EqualFold(x.Title, c.Title) && x.Basis == c.Basis && x.Category == c.Category
	}) {
		return lists
	}
	return append(lists, *c)
}

// Only the owner can supply a reason. A repeated command is handled by the
// normal workspace receipt, and a changed selection invalidates an open editor.
func (c WorkChange) choiceFeedback(ctx context.Context, tx pgx.Tx) error {
	reason := strings.TrimSpace(c.Answer)
	if c.fromProposal || c.Target == "" || c.Rev <= 0 || c.Title != "" || c.At != "" || c.Cooldown != "" || c.Restore != 0 || c.Booking != nil {
		return ErrWorkInvalid
	}
	switch c.Status {
	case "reason", "worked", "regret":
		if !agenttools.Text(reason, 400) {
			return ErrWorkInvalid
		}
	case "":
		if reason != "" {
			return ErrWorkInvalid
		}
	default:
		return ErrWorkInvalid
	}
	tag, err := tx.Exec(ctx, `UPDATE shortlist_options o SET feedback_rev=feedback_rev+1,outcome=$3,reason=$4,
 feedback_at=CASE WHEN $3<>'' THEN now() END, feedback_seq=CASE WHEN $3<>'' THEN (SELECT head+1 FROM sync_clock) END
 FROM shortlists l JOIN topics t ON l.topic_id=t.id
 WHERE o.id=$1 AND o.list_id=l.id AND o.feedback_rev=$2 AND o.state IN ('selected','dismissed')
 AND t.state='active' AND t.in_workspace`, c.Target, c.Rev, c.Status, reason)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrWorkChanged
	}
	return nil
}
