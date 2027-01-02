package chat

import (
	"context"
	"errors"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/agenttools"
)

// Mark the weekly question. It never holds back other updates.
const quietSource = "quiet_check"

const (
	quietNone = "None of these"
	// Below this Pip was sure enough to stay quiet.
	unsureChance = 20
	quietChoices = 3
	quietKept    = 20
)

// A label is one owner reaction to an update with a known chance.
type timingLabel struct {
	Chance int
	Wanted bool
}

// calibrate finds the chance from which updates of one account are worth an
// interruption. A missed update costs twice as much as a needless one. Few or
// one-sided reactions say too little, so the model's own choice stands.
func calibrate(labels []timingLabel) (threshold int, ok bool) {
	wanted := 0
	for _, l := range labels {
		if l.Wanted {
			wanted++
		}
	}
	if len(labels) < 10 || wanted < 3 || len(labels)-wanted < 3 {
		return 0, false
	}
	best := -1
	for t := 10; t <= 90; t += 5 {
		cost := 0
		for _, l := range labels {
			if l.Wanted && l.Chance < t {
				cost += 2
			} else if !l.Wanted && l.Chance >= t {
				cost++
			}
		}
		// Between equal choices stay close to the middle.
		if best < 0 || cost < best || cost == best && abs(t-50) < abs(threshold-50) {
			best, threshold = cost, t
		}
	}
	return threshold, true
}

func abs(n int) int { return max(n, -n) }

// retime compares a decision with the threshold. Only a routine notice can
// move to the brief and only a brief item can become a notice. Silence stays.
func retime(d decision, threshold int) string {
	if d.Chance == nil {
		return ""
	}
	switch {
	case d.Decision == "notify" && *d.Chance < threshold:
		return "hold"
	case d.Decision == "background" && *d.Chance >= threshold:
		return "raise"
	}
	return ""
}

const timingLabels = `SELECT e.chance,bool_or(l.wanted) FROM (
 SELECT event_id,rating='helpful' AS wanted FROM delivery_feedback WHERE connector=$1 AND account=$2 AND rating IN ('helpful','dismissed') AND rated_at>now()-interval '90 days'
 UNION ALL SELECT event_id,true FROM missed_updates WHERE connector=$1 AND account=$2 AND recorded_at>now()-interval '90 days'
 UNION ALL SELECT event_id,wanted FROM quiet_samples WHERE connector=$1 AND account=$2 AND wanted IS NOT NULL AND answered_at>now()-interval '90 days'
) l JOIN connector_events e ON e.id=l.event_id WHERE e.chance IS NOT NULL GROUP BY e.id,e.chance`

// timing records what the learned threshold would change. It returns the
// change only when the operator switched it on.
func (s *Store) timing(ctx context.Context, tx pgx.Tx, id, source, account string, d decision) (string, error) {
	if s.screening().Timing == "off" || d.Chance == nil || *d.Chance < 0 || *d.Chance > 100 {
		return "", nil
	}
	rows, err := tx.Query(ctx, timingLabels, source, account)
	if err != nil {
		return "", err
	}
	labels, err := pgx.CollectRows(rows, pgx.RowToStructByPos[timingLabel])
	if err != nil {
		return "", err
	}
	change := ""
	if threshold, ok := calibrate(labels); ok {
		change = retime(d, threshold)
	}
	if _, err := tx.Exec(ctx, "UPDATE connector_events SET timing=$2 WHERE id=$1", id, change); err != nil {
		return "", err
	}
	if s.screening().Timing != "adaptive" {
		return "", nil
	}
	return change, nil
}

var linkText = regexp.MustCompile(`(?i)\b(?:https?://|www\.)\S+`)

// keepQuiet stores a short summary of an update that Pip was unsure about. The
// text came from a connected app, so it is only ever shown, never followed.
func keepQuiet(ctx context.Context, tx pgx.Tx, id string, d decision, source, label string) error {
	if d.Chance == nil || *d.Chance < unsureChance || *d.Chance > 100 {
		return nil
	}
	text := strings.Join(strings.Fields(linkText.ReplaceAllString(d.Summary, "")), " ")
	if r := []rune(text); len(r) > 110 {
		text = strings.TrimSpace(string(r[:109])) + "…"
	}
	if text = strings.TrimSpace(text); !agenttools.Text(text, 110) {
		return nil
	}
	_, err := tx.Exec(ctx, `INSERT INTO quiet_samples(event_id,connector,account,subject,summary,chance)
 SELECT e.id,e.connector,e.account,p.subject,$2,$3 FROM connector_events e JOIN wake_preferences p USING(id)
 WHERE e.id=$1 AND p.subject<>'' AND (SELECT learn FROM attention_settings) ON CONFLICT DO NOTHING`, id, fromSource(source, label, text), *d.Chance)
	if err != nil {
		return err
	}
	// Keep the least certain ones. They teach the most.
	_, err = tx.Exec(ctx, `DELETE FROM quiet_samples WHERE request_id IS NULL AND answered_at IS NULL AND event_id NOT IN
 (SELECT event_id FROM quiet_samples WHERE request_id IS NULL AND answered_at IS NULL ORDER BY chance DESC,created_at DESC LIMIT $1)`, quietKept)
	return err
}

// reviewQuiet asks once a week about the updates that Pip was least sure
// about. It arrives like any message, without a push. When the owner ignored
// the last question, the next one waits four weeks.
func (s *Store) reviewQuiet(ctx context.Context, now time.Time) error {
	return s.connectorChange(ctx, func(tx pgx.Tx) (bool, error) {
		// Text that nobody asked for or answered is gone after a week.
		if _, err := tx.Exec(ctx, `DELETE FROM quiet_samples WHERE answered_at IS NULL AND created_at<$1::timestamptz-interval '7 days' AND request_id IS NULL`, now); err != nil {
			return false, err
		}
		tag, err := tx.Exec(ctx, `WITH old AS (UPDATE chat_requests SET state='cancelled',resolved_at=now()
  WHERE state='pending' AND proposal->>'source'=$2 AND created_at<$1::timestamptz-interval '7 days' RETURNING id)
 DELETE FROM quiet_samples WHERE request_id IN(SELECT id FROM old)`, now, quietSource)
		if err != nil {
			return false, err
		}
		expired := tag.RowsAffected() > 0
		local := now.In(s.schedule.zone)
		if local.Hour() < 10 || local.Hour() >= 20 || s.schedule.quiet(now) {
			return expired, nil
		}
		var main string
		var due bool
		if err := tx.QueryRow(ctx, `SELECT t.id::text,a.learn AND NOT c.paused AND c.initiative<>'Quiet'
 AND NOT EXISTS(SELECT FROM chat_requests WHERE proposal->>'source'=$2 AND
   (state='pending' OR created_at>$1::timestamptz-CASE WHEN state='answered' THEN interval '7 days' ELSE interval '28 days' END))
 FROM topics t CROSS JOIN attention_settings a CROSS JOIN chat_automation c WHERE t.is_chat`, now, quietSource).Scan(&main, &due); err != nil || !due {
			return expired, err
		}
		mode, err := dayMode(ctx, tx, local)
		if err != nil {
			return expired, err
		}
		if mode == "vacation" || mode == "off" {
			return expired, nil
		}
		if busy, err := conversationBusy(ctx, tx, main); err != nil || busy {
			return expired, err
		}
		rows, err := tx.Query(ctx, `SELECT event_id::text,summary FROM (
 SELECT DISTINCT ON (q.connector,q.account,q.subject) q.event_id,q.summary,q.chance,q.created_at FROM quiet_samples q
 JOIN connector_accounts a ON a.id=q.connector AND a.account=q.account JOIN wake_preferences p ON p.id=q.event_id
 WHERE q.request_id IS NULL AND q.answered_at IS NULL AND p.choice IN ('','helpful')
 AND NOT EXISTS(SELECT FROM missed_updates m WHERE m.event_id=q.event_id)
 ORDER BY q.connector,q.account,q.subject,q.chance DESC,q.created_at DESC) best
 ORDER BY chance DESC,created_at DESC LIMIT $1`, quietChoices)
		if err != nil {
			return expired, err
		}
		type sample struct{ ID, Text string }
		samples, err := pgx.CollectRows(rows, pgx.RowToStructByPos[sample])
		if err != nil || len(samples) < 2 {
			return expired, err
		}
		many := true
		question := agenttools.Proposal{Tool: "ask_feedback", Source: quietSource, Multiple: &many, Detail: "Which of these should I have told you about?"}
		for i, v := range samples {
			// Two updates can read the same. The number keeps them apart.
			question.Choices = append(question.Choices, strconv.Itoa(i+1)+" · "+v.Text)
		}
		question.Choices = append(question.Choices, quietNone)
		mid, request := newID(), newID()
		if _, err := appendMessage(ctx, tx, main, mid, "I stayed quiet about a few updates this week and wasn’t sure. Your answer helps me judge similar ones.", nil, nil); err != nil {
			return false, err
		}
		if _, err := tx.Exec(ctx, "INSERT INTO chat_requests(id,topic_id,message_id,proposal,target_rev) VALUES($1,$2,$3,$4,0)", request, main, mid, question); err != nil {
			return false, err
		}
		for i, v := range samples {
			if _, err := tx.Exec(ctx, "UPDATE quiet_samples SET request_id=$2,position=$3 WHERE event_id=$1", v.ID, request, i+1); err != nil {
				return false, err
			}
		}
		return true, nil
	})
}

// answerQuiet turns the selection into labels without a model turn. A typed
// answer without a selection continues the conversation as usual.
func answerQuiet(ctx context.Context, tx pgx.Tx, id string, r Request, selections []string, declined bool) (bool, error) {
	if r.Proposal.Source != quietSource {
		return false, nil
	}
	if declined || len(selections) == 0 {
		_, err := tx.Exec(ctx, "DELETE FROM quiet_samples WHERE request_id=$1", id)
		return declined, err
	}
	// Choosing an update beside “None of these” still means that one.
	rows, err := tx.Query(ctx, `UPDATE quiet_samples SET wanted=position::text=ANY($2::text[]),answered_at=now(),summary='' WHERE request_id=$1 RETURNING event_id::text,wanted`, id, selections)
	if err != nil {
		return true, err
	}
	type verdict struct {
		ID     string
		Wanted bool
	}
	verdicts, err := pgx.CollectRows(rows, pgx.RowToStructByPos[verdict])
	if err != nil {
		return true, err
	}
	for _, v := range verdicts {
		if !v.Wanted {
			continue
		}
		// The same mark the owner can set in Decision Lab. The update may be
		// too old for it by now, which does not change the answer.
		if err := (WorkChange{Action: "mark_missed", Target: v.ID}).markMiss(ctx, tx); err != nil && !errors.Is(err, ErrWorkChanged) {
			return true, err
		}
	}
	return true, nil
}

// TimingTrial shows whether the threshold would have helped before anyone
// switches it on. Wrong counts changes that contradict an owner reaction.
type TimingTrial struct {
	Mode       string `json:"mode"`
	Answers    int    `json:"answers"`
	Scored     int    `json:"scored"`
	Hold       int    `json:"hold"`
	HoldRight  int    `json:"holdRight"`
	HoldWrong  int    `json:"holdWrong"`
	Raise      int    `json:"raise"`
	RaiseRight int    `json:"raiseRight"`
	RaiseWrong int    `json:"raiseWrong"`
}

func (s *Store) timingTrial(ctx context.Context, tx pgx.Tx, since time.Time) (*TimingTrial, error) {
	t := TimingTrial{Mode: s.screening().Timing}
	if t.Mode == "" {
		t.Mode = "observe"
	}
	err := tx.QueryRow(ctx, `WITH rated AS (
 SELECT e.timing,CASE WHEN m.event_id IS NOT NULL OR q.wanted OR f.rating='helpful' THEN true WHEN q.wanted=false OR f.rating='dismissed' THEN false END AS wanted
 FROM connector_events e LEFT JOIN missed_updates m ON m.event_id=e.id LEFT JOIN quiet_samples q ON q.event_id=e.id LEFT JOIN delivery_feedback f ON f.event_id=e.id
 WHERE e.received_at>=$1 AND e.chance IS NOT NULL)
 SELECT count(wanted),count(*),count(*) FILTER(WHERE timing='hold'),count(*) FILTER(WHERE timing='hold' AND NOT wanted),count(*) FILTER(WHERE timing='hold' AND wanted),
 count(*) FILTER(WHERE timing='raise'),count(*) FILTER(WHERE timing='raise' AND wanted),count(*) FILTER(WHERE timing='raise' AND NOT wanted) FROM rated`, since).
		Scan(&t.Answers, &t.Scored, &t.Hold, &t.HoldRight, &t.HoldWrong, &t.Raise, &t.RaiseRight, &t.RaiseWrong)
	return &t, err
}
