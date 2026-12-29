package chat

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// CallLine is one side of a running call. It explains a request and never
// makes one.
type CallLine struct {
	From string `json:"from"`
	Text string `json:"text"`
	// When the server heard it. The model never gets this.
	At time.Time `json:"at,omitzero"`
}

const (
	Caller    = "caller"
	Assistant = "you"
	// Enough for the last few minutes, small enough for every request.
	heardLimit = 6 << 10
	// A call that never sent its record counts as lost after this.
	lostCall = "interval '6 hours'"
	// The server reports every 30 seconds that it still takes part.
	liveCall = "seen_at>now()-interval '90 seconds'"
)

// inCall hides what was heard in a call from the conversation it started in.
// The recap stands for it there. An answer after hanging up, unfinished work
// and everything from a lost call stay visible, as they do in the apps.
const inCall = `(e.conversation<>m.topic_id AND coalesce(
 %s<(SELECT ended.seq FROM chat_entries ended JOIN voice_calls vc ON vc.message_id=ended.message_id WHERE ended.message_id=e.conversation),
 m.created_at>now()-` + lostCall + `))`

func hiddenInCall(seq string) string { return strings.Replace(inCall, "%s", seq, 1) }

// trimHeard keeps the newest lines.
func trimHeard(lines []CallLine) []CallLine {
	left := heardLimit
	for i, l := range slices.Backward(lines) {
		if left -= len(l.Text) + 32; left < 0 {
			return lines[i+1:]
		}
	}
	return lines
}

type callContext struct {
	Lines []CallLine `json:"transcript,omitempty"`
	// Only for a call that started in a topic. History already holds the
	// messages of the conversation itself.
	Main []callLine `json:"mainChat,omitempty"`
}

// spoken adds what only a call needs. A saved snapshot keeps a recovered turn
// identical to the one that was sent.
func (j *Job) spoken(ctx context.Context, tx pgx.Tx) (*callContext, error) {
	if j.call == "" || currentOnly(j.owner) {
		return nil, nil
	}
	c := &callContext{}
	var hidden *time.Time
	if err := tx.QueryRow(ctx, "SELECT history_hidden_at($1)", j.topic).Scan(&hidden); err != nil {
		return nil, err
	}
	err := tx.QueryRow(ctx, `SELECT s.lines FROM spoken_context s JOIN chat_entries e ON e.message_id=s.message_id
 WHERE e.conversation=$1 AND e.seq<=$2 ORDER BY e.seq DESC LIMIT 1`, j.call, j.seq).Scan(&c.Lines)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}
	// What was said before something was forgotten leaves the running call too.
	c.Lines = slices.DeleteFunc(c.Lines, func(l CallLine) bool { return hidden != nil && !l.At.After(*hidden) })
	for i := range c.Lines {
		c.Lines[i].At = time.Time{}
	}
	if !j.main {
		var main string
		if err := tx.QueryRow(ctx, "SELECT id::text FROM topics WHERE is_chat").Scan(&main); err != nil {
			return nil, err
		}
		if c.Main, err = recentLines(ctx, tx, main, j.asOf, 24*time.Hour, j.seq); err != nil {
			return nil, err
		}
		for i := range c.Main {
			c.Main[i].Working = false
		}
	}
	return c, nil
}

type LiveCall struct {
	ID, Topic, Session string
	Started            time.Time
	// Ends means that no later process may continue this call: a restart ends
	// the browser session it belongs to, or its device lost access.
	Ends bool
}

// endsMark precedes the session of such a call. Provider IDs have no colon.
const endsMark = "ends:"

// OpenCall records that the server takes part in this call.
func (s *Store) OpenCall(ctx context.Context, c LiveCall) error {
	if !ValidID(c.ID) || c.Topic != "" && !ValidID(c.Topic) || c.Session == "" {
		return ErrWorkInvalid
	}
	session := c.Session
	if c.Ends {
		session = endsMark + session
	}
	tag, err := s.db.Exec(ctx, `INSERT INTO live_calls(id,topic_id,session)
 SELECT $1,t.id,$3 FROM topics t WHERE (t.id=nullif($2,'')::uuid OR $2='' AND t.is_chat)
 AND NOT EXISTS(SELECT FROM topics WHERE id=$1) AND NOT EXISTS(SELECT FROM messages WHERE id=$1)
 ON CONFLICT(id) DO UPDATE SET session=excluded.session,seen_at=now() WHERE live_calls.seen_at<=now()-interval '90 seconds'`, c.ID, c.Topic, session)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrConflict
	}
	return err
}

// NoteCall remembers when a call started that the server takes no part in. Its
// record arrives later without that time.
func (s *Store) NoteCall(ctx context.Context, c LiveCall) error {
	_, err := s.db.Exec(ctx, `INSERT INTO live_calls(id,topic_id,session,seen_at)
 SELECT $1,t.id,'app',now()-interval '90 seconds' FROM topics t WHERE t.id=nullif($2,'')::uuid OR $2='' AND t.is_chat ON CONFLICT DO NOTHING`, c.ID, c.Topic)
	return err
}

// KeepCall lets a later process find this call, to continue it or to end it.
func (s *Store) KeepCall(ctx context.Context, id string, ends bool) error {
	_, err := s.db.Exec(ctx, `UPDATE live_calls SET seen_at=now(),
 session=CASE WHEN $2 AND NOT starts_with(session,$3) THEN $3||session ELSE session END WHERE id=$1`, id, ends, endsMark)
	return err
}

// CloseCall ends the server's part. The start of the call stays known until
// expireCalls, because the record arrives later.
func (s *Store) CloseCall(ctx context.Context, id string) error {
	_, err := s.db.Exec(ctx, "UPDATE live_calls SET seen_at=least(seen_at,now()-interval '90 seconds') WHERE id=$1", id)
	return err
}

// OpenCalls returns the calls to join again after a restart.
func (s *Store) OpenCalls(ctx context.Context) ([]LiveCall, error) {
	rows, err := s.db.Query(ctx, `SELECT c.id::text,CASE WHEN t.is_chat THEN '' ELSE t.id::text END,
 CASE WHEN starts_with(c.session,$1) THEN substr(c.session,length($1)+1) ELSE c.session END,c.started_at,starts_with(c.session,$1)
 FROM live_calls c JOIN topics t ON t.id=c.topic_id WHERE c.`+liveCall, endsMark)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[LiveCall])
}

// Heard returns what an earlier process had already passed on.
func (s *Store) Heard(ctx context.Context, call string) ([]CallLine, error) {
	var lines []CallLine
	err := s.db.QueryRow(ctx, `SELECT s.lines FROM spoken_context s JOIN chat_entries e ON e.message_id=s.message_id
 WHERE e.conversation=$1 ORDER BY e.seq DESC LIMIT 1`, call).Scan(&lines)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return lines, err
}

// CallNews is a finished turn that the caller has not heard about.
type CallNews struct {
	Turn string
	// Body is empty when the turn failed or found nothing.
	Body string
	// Research is the brief of a background search. Empty for a direct reply.
	Research string
	Failed   bool
}

// CallNews lists replies to this call and the research they started, oldest
// first. Work that was cancelled, corrected or will run again is not news.
func (s *Store) CallNews(ctx context.Context, call string) ([]CallNews, error) {
	rows, err := s.db.Query(ctx, `SELECT turn,body,research,failed FROM (
 SELECT e.message_id::text turn,coalesce(a.body,'') body,'' research,e.state='failed' failed,coalesce(done.seq,e.seq) seq
 FROM chat_entries e JOIN messages m ON m.id=e.message_id
 LEFT JOIN messages a ON a.reply_to=m.id AND a.topic_id=m.topic_id AND a.author='assistant' AND a.erased_at IS NULL
 LEFT JOIN chat_entries done ON done.message_id=a.id
 WHERE e.conversation=$1 AND e.conversation<>m.topic_id AND e.steered_into IS NULL AND NOT e.memory_command
 AND e.state IN ('completed','failed') AND coalesce(e.run_info->>'reason','')<>'cancelled'
 UNION ALL
 SELECT r.turn_id::text,coalesce(a.body,''),s.detail,r.outcome='failed',coalesce(done.seq,turn.seq)
 FROM chat_schedule_links l JOIN chat_entries e ON e.message_id=l.message_id
 JOIN chat_schedules s ON s.id=l.schedule_id JOIN chat_schedule_runs r ON r.schedule_id=s.id
 JOIN chat_entries turn ON turn.message_id=r.turn_id
 LEFT JOIN messages a ON a.id=r.message_id AND a.erased_at IS NULL
 LEFT JOIN chat_entries done ON done.message_id=a.id
 WHERE e.conversation=$1 AND s.kind='research' AND s.cadence='once' AND NOT s.cancelled AND NOT s.superseded
 AND (r.outcome IN ('delivered','silent') OR r.outcome='failed' AND s.due_at IS NULL)
 ) news WHERE NOT EXISTS(SELECT FROM told_in_call WHERE turn_id=turn::uuid) ORDER BY seq`, call)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[CallNews])
}

// Tell claims one piece of news. Only the first of two servers gets it.
func (s *Store) Tell(ctx context.Context, turn string) (bool, error) {
	tag, err := s.db.Exec(ctx, "INSERT INTO told_in_call(turn_id) VALUES($1) ON CONFLICT DO NOTHING", turn)
	return err == nil && tag.RowsAffected() == 1, err
}

// Untell returns news that could not be sent.
func (s *Store) Untell(ctx context.Context, turn string) error {
	_, err := s.db.Exec(ctx, "DELETE FROM told_in_call WHERE turn_id=$1", turn)
	return err
}

// awaited reports whether a caller started this research, and whether they are
// still on the phone.
func (j *Job) awaited(ctx context.Context, tx pgx.Tx) (called, live bool, err error) {
	err = tx.QueryRow(ctx, `SELECT count(*)>0,coalesce(bool_or(c.id IS NOT NULL),false) FROM chat_schedule_runs r
 JOIN chat_schedule_links l ON l.schedule_id=r.schedule_id JOIN chat_entries e ON e.message_id=l.message_id
 JOIN messages m ON m.id=e.message_id LEFT JOIN live_calls c ON c.id=e.conversation AND c.`+liveCall+`
 WHERE r.turn_id=$1 AND e.conversation<>m.topic_id`, j.id).Scan(&called, &live)
	return called, live, err
}

func (s *Store) expireCalls(ctx context.Context) error {
	if _, err := s.db.Exec(ctx, "DELETE FROM live_calls WHERE seen_at<now()-interval '7 days'"); err != nil {
		return err
	}
	_, err := s.db.Exec(ctx, "DELETE FROM spoken_context WHERE created_at<now()-interval '7 days'")
	return err
}

// joinCall moves a spoken request into its call.
func (c Command) joinCall(ctx context.Context, tx pgx.Tx) error {
	tag, err := tx.Exec(ctx, `UPDATE chat_entries SET voice_request=true,voice_call=nullif($2,'')::uuid,conversation=coalesce(nullif($2,'')::uuid,conversation)
 WHERE message_id=$1 AND NOT EXISTS(SELECT FROM topics WHERE id::text=$2)`, c.CommandID, c.CallID)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrWorkInvalid // A call never takes the place of a chat.
	}
	if err == nil && len(c.Heard) > 0 {
		_, err = tx.Exec(ctx, "INSERT INTO spoken_context(message_id,lines) VALUES($1,$2)", c.CommandID, trimHeard(c.Heard))
	}
	return err
}
