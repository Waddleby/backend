package chat

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/turn"
)

// SideQuestion is one exchange beside a conversation. It can read what the
// conversation can, but never changes anything and is not part of history.
type SideQuestion struct {
	ID     string `json:"id"`
	Body   string `json:"body"`
	Answer string `json:"answer,omitempty"`
	State  string `json:"state"`
	Kept   bool   `json:"kept,omitzero"`
}

type SidePanel struct {
	Panel     string         `json:"panel"`
	Questions []SideQuestion `json:"questions"`
}

const (
	sideLimit = 20
	// Keep the question and its earlier answers within one prompt.
	sideHistory = 24 << 10
)

// A client without the panel would store this as an ordinary message, which
// is the opposite of what the owner asked for.
var sideCommand = regexp.MustCompile(`(?i)^\s*/btw(?:\s|$)`)

// These commands are gone. Storing such a message as an ordinary one would put
// /private text into the history and memory that its author wanted to keep it
// out of, and would let Pip reword a note meant to be saved as written.
var retiredCommand = regexp.MustCompile(`(?i)^\s*/(?:private|remember)(?:\s|$)`)

func (s *Store) SidePanel(ctx context.Context, panel string) (SidePanel, error) {
	p := SidePanel{Panel: panel}
	if !ValidID(panel) {
		return p, ErrWorkInvalid
	}
	rows, err := s.db.Query(ctx, `SELECT id::text,question,answer,state,kept FROM side_questions
 WHERE panel=$1 AND state<>'closed' AND expires_at>now() ORDER BY created_at`, panel)
	if err != nil {
		return p, err
	}
	p.Questions, err = pgx.CollectRows(rows, pgx.RowToStructByPos[SideQuestion])
	return p, err
}

// AskSide queues a question. Repeating its ID returns the same exchange.
func (s *Store) AskSide(ctx context.Context, panel string, data []byte) (SidePanel, error) {
	var q struct {
		ID    string `json:"id"`
		Topic string `json:"topicId,omitempty"`
		Body  string `json:"body"`
	}
	if !utf8.Valid(data) || json.Unmarshal(data, &q, json.RejectUnknownMembers(true)) != nil || !ValidID(panel) || !ValidID(q.ID) ||
		q.Topic != "" && !ValidID(q.Topic) || len(q.Body) > 16<<10 || strings.TrimSpace(q.Body) == "" || strings.ContainsRune(q.Body, 0) {
		return SidePanel{}, ErrWorkInvalid
	}
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if err := lockSide(ctx, tx, panel); err != nil {
			return err
		}
		if q.Topic == "" {
			if err := tx.QueryRow(ctx, "SELECT id::text FROM topics WHERE is_chat").Scan(&q.Topic); err != nil {
				return err
			}
		}
		if err := activeTopic(ctx, tx, q.Topic); err != nil {
			return err
		}
		var asked int
		var same, elsewhere, closed bool
		if err := tx.QueryRow(ctx, `SELECT count(*) FILTER(WHERE panel=$1),coalesce(bool_or(panel=$1 AND state='closed'),false),coalesce(bool_or(id=$2 AND panel=$1 AND topic_id=$3 AND question=$4),false),
 coalesce(bool_or(id=$2 OR panel=$1 AND topic_id<>$3 AND state<>'closed'),false) OR EXISTS(SELECT FROM messages WHERE id=$2) FROM side_questions WHERE panel=$1 OR id=$2`,
			panel, q.ID, q.Topic, q.Body).Scan(&asked, &closed, &same, &elsewhere); err != nil {
			return err
		}
		switch {
		case closed:
			return ErrWorkChanged
		case same:
			return nil
		case elsewhere:
			return ErrConflict
		case asked >= sideLimit:
			return ErrWorkInvalid
		}
		tag, err := tx.Exec(ctx, `INSERT INTO side_questions(id,panel,topic_id,question) VALUES($1,$2,$3,$4)
 ON CONFLICT DO NOTHING`, q.ID, panel, q.Topic, q.Body)
		if err == nil && tag.RowsAffected() == 0 {
			return ErrWorkBusy
		}
		if err == nil {
			_, err = tx.Exec(ctx, "UPDATE side_questions SET expires_at=now()+interval '1 hour' WHERE panel=$1", panel)
		}
		return err
	})
	if err != nil {
		return SidePanel{}, err
	}
	s.changes.notify()
	return s.SidePanel(ctx, panel)
}

// Closing and asking can arrive in either order.
func lockSide(ctx context.Context, tx pgx.Tx, panel string) error {
	_, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtextextended('side/'||$1,0))", panel)
	return err
}

// CloseSide forgets a panel for good. A running answer notices and stops.
func (s *Store) CloseSide(ctx context.Context, panel string) error {
	if !ValidID(panel) {
		return ErrWorkInvalid
	}
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if err := lockSide(ctx, tx, panel); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "DELETE FROM side_questions WHERE panel=$1", panel); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO side_questions(id,panel,topic_id,question,state)
 SELECT gen_random_uuid(),$1,id,'','closed' FROM topics WHERE is_chat`, panel)
		return err
	})
}

// KeepSide adds one exchange to its conversation as if it was asked there.
func (s *Store) KeepSide(ctx context.Context, panel string, data []byte) (SidePanel, error) {
	var in struct {
		ID string `json:"id"`
	}
	if json.Unmarshal(data, &in, json.RejectUnknownMembers(true)) != nil || !ValidID(panel) || !ValidID(in.ID) {
		return SidePanel{}, ErrWorkInvalid
	}
	err := s.withClock(ctx, "side_keep", func(tx pgx.Tx) error {
		var topic, question, answer string
		var kept bool
		var forgotten bool
		err := tx.QueryRow(ctx, `SELECT topic_id::text,question,answer,kept,coalesce(created_at<=history_hidden_at(topic_id),false) FROM side_questions
 WHERE id=$1 AND panel=$2 AND state='done' AND expires_at>now() FOR UPDATE`, in.ID, panel).Scan(&topic, &question, &answer, &kept, &forgotten)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrWorkChanged
		}
		if err != nil || kept {
			return err
		}
		if err = activeTopic(ctx, tx, topic); err != nil {
			return err
		}
		state := "completed"
		if _, err = appendEntry(ctx, tx, topic, in.ID, question, &state, nil, false); err != nil {
			return err
		}
		// A question that asked to stay on its own stays out of later prompts.
		// So does one from before something was forgotten.
		if forgotten || currentOnly(question) {
			if _, err = tx.Exec(ctx, "UPDATE chat_entries SET private_input=true WHERE message_id=$1", in.ID); err != nil {
				return err
			}
		}
		if _, err = appendMessage(ctx, tx, topic, newID(), answer, nil, &in.ID); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, "UPDATE side_questions SET kept=true WHERE id=$1", in.ID)
		return err
	})
	if err != nil {
		return SidePanel{}, err
	}
	s.changes.notify()
	return s.SidePanel(ctx, panel)
}

// nextSide claims a question with the conversation as it stands now. It does
// not wait for a reply in progress there.
func (s *Store) nextSide(ctx context.Context) (*Job, error) {
	var due bool
	if err := s.db.QueryRow(ctx, `SELECT EXISTS(SELECT FROM side_questions WHERE state='queued' AND ready_at<=now()
 OR state='running' AND claimed_at<now()-interval '3 minutes')`).Scan(&due); err != nil || !due {
		return nil, err
	}
	var next *Job
	err := s.withClock(ctx, "side_claim", func(tx pgx.Tx) error {
		// The provider outcome of an expired lease is unknown. Never repeat it.
		if _, err := tx.Exec(ctx, "UPDATE side_questions SET state='failed' WHERE state='running' AND claimed_at<now()-interval '3 minutes'"); err != nil {
			return err
		}
		j := Job{interactive: true, zone: s.schedule.zone.String(), asOf: s.schedule.now(), noResearch: true}
		err := tx.QueryRow(ctx, `UPDATE side_questions q SET state='running',claimed_at=clock_timestamp()
 FROM topics t WHERE t.id=q.topic_id AND q.id=(SELECT s.id FROM side_questions s JOIN topics x ON x.id=s.topic_id
   WHERE s.state='queued' AND s.ready_at<=now() AND s.expires_at>now() AND x.state='active' AND (x.is_chat OR x.in_workspace)
   ORDER BY s.created_at LIMIT 1 FOR UPDATE OF s SKIP LOCKED)
 RETURNING q.id::text,q.panel::text,q.topic_id::text,t.is_chat,q.question,q.claimed_at,q.fact,(SELECT head+1 FROM sync_clock)`).
			Scan(&j.id, &j.side, &j.topic, &j.main, &j.owner, &j.lease, &j.fact, &j.seq)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		workspace, err := j.context(ctx, tx)
		if err != nil {
			return err
		}
		if j.fact {
			if workspace, err = factWorkspace(workspace); err != nil {
				return err
			}
		}
		if j.history, err = prior(ctx, tx, j.topic, "", j.seq, j.owner, workspace); err != nil {
			return err
		}
		if err = j.sideHistory(ctx, tx); err != nil {
			return err
		}
		next = &j
		return nil
	})
	return next, err
}

// factWorkspace keeps what the owner said about themselves and this project.
// Accounts, records and other projects have no place on a website's form.
func factWorkspace(workspace string) (string, error) {
	var all map[string]jsontext.Value
	if err := json.Unmarshal([]byte(workspace), &all); err != nil {
		return "", err
	}
	maps.DeleteFunc(all, func(part string, _ jsontext.Value) bool {
		return !slices.Contains([]string{"correctedNotes", "currentTopic", "now", "profile", "projectLimits", "timezone"}, part)
	})
	out, err := json.Marshal(all, json.Deterministic(true))
	return string(out), err
}

// A question often concerns the message Pip is still working on. Supply what
// the owner wrote and mark it, so the side answer leaves the request alone.
const sideUnanswered = "(Not answered yet. The reply is still being prepared in the conversation.)"

// Unanswered messages and earlier answers in the same panel follow the
// conversation they are about.
func (j *Job) sideHistory(ctx context.Context, tx pgx.Tx) error {
	if currentOnly(j.owner) {
		return nil
	}
	rows, err := tx.Query(ctx, `SELECT question,answer FROM side_questions WHERE panel=$1 AND state='done' AND id<>$2
 AND created_at>coalesce(history_hidden_at(topic_id),'-infinity')
 ORDER BY created_at DESC`, j.side, j.id)
	if err != nil {
		return err
	}
	type exchange struct{ Question, Answer string }
	earlier, err := pgx.CollectRows(rows, pgx.RowToStructByPos[exchange])
	if err != nil {
		return err
	}
	var lines []line
	left := sideHistory
	for _, e := range earlier {
		if left -= len(e.Question) + len(e.Answer); left < 0 {
			break
		}
		lines = append(lines, line{Author: "assistant", Body: e.Answer}, line{Author: "owner", Body: e.Question})
	}
	slices.Reverse(lines)
	rows, err = tx.Query(ctx, `SELECT m.body FROM chat_entries e JOIN messages m ON m.id=e.message_id
 WHERE m.topic_id=$1 AND e.seq<$2 AND e.state IN ('queued','running') AND m.author='owner' AND m.modality='text' AND m.erased_at IS NULL
 AND NOT e.private_input AND NOT e.memory_command
 AND e.seq>(SELECT coalesce(max(context_floor),0) FROM chat_memory b JOIN topics t ON t.id=b.chat_id WHERE t.is_chat OR t.id=$1)
 ORDER BY e.seq DESC LIMIT 5`, j.topic, j.seq)
	if err != nil {
		return err
	}
	waiting, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	var unanswered []line
	for _, body := range waiting {
		if left -= len(body); left < 0 {
			break
		}
		unanswered = append(unanswered, line{Author: "owner", Body: body})
	}
	if len(unanswered) > 0 {
		slices.Reverse(unanswered)
		lines = slices.Concat(unanswered, []line{{Author: "assistant", Body: sideUnanswered}}, lines)
	}
	j.history = slices.Insert(j.history, len(j.history)-1, lines...)
	return nil
}

const sideActive = `SELECT EXISTS(SELECT FROM side_questions WHERE id=$1 AND state='running' AND claimed_at=$2
 AND claimed_at>now()-interval '3 minutes' AND expires_at>now())`

// processSide answers one claimed question. Closing the panel deletes the row,
// which cancels the turn and discards a late answer.
func (s *Store) processSide(ctx context.Context, j *Job, run turn.Runner, publishPreview func(string, string)) {
	r := turn.Request{History: j.history, Interactive: true, Side: true}
	s.snapshots(ctx, j, &r)
	if j.fact {
		r.Fact, r.MCP = true, false
	}
	var preview func(string)
	if publishPreview != nil && !j.fact {
		r.PreviewID = j.id
		preview = func(text string) { publishPreview(j.id, text) }
		defer preview("")
	}
	live, cancel := context.WithCancel(ctx)
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		for live.Err() == nil {
			var active bool
			if err := s.db.QueryRow(live, sideActive, j.id, j.lease).Scan(&active); err == nil && !active {
				cancel()
				return
			}
			select {
			case <-live.Done():
			case <-time.After(time.Second):
			}
		}
	}()
	a, runErr := run(live, r, nil, preview)
	cancel()
	<-stopped
	save, stop := saveContext(ctx, 8*time.Second)
	defer stop()
	outcome := "failed"
	err := s.withClock(save, "side_finish", func(tx pgx.Tx) error {
		err := j.active(save, tx)
		if errors.Is(err, ErrWorkChanged) {
			outcome = "discarded"
			return j.settle(save, tx, "discarded")
		}
		if err != nil {
			return err
		}
		// The agent offers no action to a side question. Refuse an answer that
		// contains one anyway, because its text may claim that it happened.
		if runErr == nil && len(a.Proposals) == 0 && strings.TrimSpace(a.Final) != "" {
			if err = j.checkReads(save, tx); err == nil && j.main && j.attempt != "" {
				err = j.checkDay(save, tx, s.schedule.now())
			}
			if err == nil {
				if _, err = tx.Exec(save, `UPDATE side_questions SET state='done',answer=$2,claimed_at=NULL WHERE id=$1`, j.id, a.Final); err != nil {
					return err
				}
				outcome = "ok"
				return j.settle(save, tx, "committed")
			}
			if !errors.Is(err, errNewInput) && !errors.Is(err, ErrWorkChanged) {
				return err
			}
			runErr = err
		}
		// Nothing ran after a refusal. Changed evidence deserves one fresh try.
		busy := errors.Is(runErr, turn.ErrBusy)
		again := busy || errors.Is(runErr, errNewInput) || errors.Is(runErr, ErrWorkChanged)
		if err = tx.QueryRow(save, `UPDATE side_questions SET claimed_at=NULL,ready_at=now()+interval '2 seconds',retried=retried OR NOT $3,
 state=CASE WHEN $2 AND ($3 OR NOT retried) AND created_at>now()-interval '2 minutes' THEN 'queued' ELSE 'failed' END
 WHERE id=$1 RETURNING CASE state WHEN 'queued' THEN 'retry' ELSE 'failed' END`, j.id, again, busy).Scan(&outcome); err != nil {
			return err
		}
		return j.settle(save, tx, "discarded")
	})
	s.recordSettlement(outcome, err)
	s.changes.notify()
}

func (s *Store) expireSide(ctx context.Context) error {
	_, err := s.db.Exec(ctx, "DELETE FROM side_questions WHERE expires_at<=now()")
	return err
}
