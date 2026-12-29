package chat

import (
	"context"
	"encoding/json/v2"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/content"
)

type CallTurn struct {
	Owner bool   `json:"owner"`
	Start int    `json:"startMs"`
	Text  string `json:"text"`
}
type CallRecord struct {
	ID       string        `json:"id"`
	ChatID   string        `json:"chatId"`
	TopicID  string        `json:"topicId,omitempty"`
	Seconds  int           `json:"seconds"`
	Turns    []CallTurn    `json:"turns"`
	Video    int           `json:"videoSeconds,omitzero"`
	Pictures []CallPicture `json:"pictures,omitempty"`
}
type CallInfo struct {
	Seconds    int    `json:"seconds"`
	Summary    string `json:"summary"`
	Summarized bool   `json:"summarized"`
	Video      int    `json:"videoSeconds,omitzero"`
}

const callProjection = `(SELECT jsonb_build_object('seconds',vc.seconds,'summary',vc.summary,'summarized',vc.summary_ready,'videoSeconds',vc.video_seconds) FROM voice_calls vc WHERE vc.message_id=m.id)`

func (s *Store) SaveCall(ctx context.Context, c CallRecord) error {
	if !ValidID(c.ChatID) || !ValidID(c.ID) || c.TopicID != "" && !ValidID(c.TopicID) || c.Seconds < 0 || c.Seconds > 86400 || len(c.Turns) > 8192 || c.Turns == nil || c.Video < 0 || c.Video > c.Seconds+10 {
		return ErrWorkInvalid
	}
	starts, seen := make([]int, 0, len(c.Pictures)), map[string]bool{}
	for _, p := range c.Pictures {
		if !p.valid((c.Seconds+10)*1000) || seen[p.ID] {
			return ErrWorkInvalid
		}
		seen[p.ID] = true
		starts = append(starts, p.Start)
	}
	if overPictureLimit(starts) {
		return ErrPictureLimit
	}
	summary := "No speech captured."
	previous := 0
	for i, line := range c.Turns {
		if line.Start < previous || line.Start > (c.Seconds+10)*1000 || strings.TrimSpace(line.Text) == "" || strings.ContainsRune(line.Text, 0) {
			return ErrWorkInvalid
		}
		previous = line.Start
		if i == 0 || line.Owner && summary == "Assistant greeted you." {
			if line.Owner {
				summary = "You said “" + excerptAt(strings.TrimSpace(line.Text), 1, 140) + "”"
			} else {
				summary = "Assistant greeted you."
			}
		}
	}
	data, err := json.Marshal(c, json.Deterministic(true))
	if err != nil || len(data) > 1<<20 {
		return ErrWorkInvalid
	}
	return s.connectorChange(ctx, func(tx pgx.Tx) (bool, error) {
		topic, err := callTopic(ctx, tx, c.ChatID, c.TopicID)
		if err != nil {
			return false, err
		}
		var old string
		err = tx.QueryRow(ctx, "SELECT transcript_key FROM voice_calls WHERE message_id=$1", c.ID).Scan(&old)
		if err == nil {
			if old != content.Transcript.Key(data) {
				return false, ErrConflict
			}
			return false, nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return false, err
		}
		key, err := content.Transcript.Put(ctx, tx, data)
		if err != nil {
			return false, err
		}
		tag, err := tx.Exec(ctx, `INSERT INTO messages(id,topic_id,author,body,modality,call_id,utterance_id,transcript_state)
   VALUES($1,$2,'owner','Call ended','voice',$1,$1,'final') ON CONFLICT DO NOTHING`, c.ID, topic)
		if err != nil {
			return false, err
		}
		if tag.RowsAffected() != 1 {
			return false, ErrConflict
		}
		seq, err := publish(ctx, tx, c.ID, nil)
		if err != nil {
			return false, err
		}
		if _, err = tx.Exec(ctx, "INSERT INTO chat_entries(message_id,seq,state,private_input) VALUES($1,$2,'stored',true)", c.ID, seq); err != nil {
			return false, err
		}
		if _, err = tx.Exec(ctx, "INSERT INTO voice_calls(message_id,transcript_key,seconds,summary,video_seconds) VALUES($1,$2,$3,$4,$5)", c.ID, key, c.Seconds, summary, c.Video); err != nil {
			return false, err
		}
		if err = c.recordPictures(ctx, tx, topic); err != nil {
			return false, err
		}
		if _, err = tx.Exec(ctx, "UPDATE topics SET rev=rev+1,last_activity_at=clock_timestamp() WHERE id=$1", topic); err != nil {
			return false, err
		}
		if len(c.Turns) > 0 {
			_, err = tx.Exec(ctx, `INSERT INTO agent_jobs(job_key,topic_id,kind,version,objective,origin_id)
   SELECT $1,id,'reflection','call-summary','Summarize this completed voice call.',$2 FROM topics WHERE id=$3 AND state='active' AND (is_chat OR in_workspace)`, "call:"+c.ID, c.ID, topic)
		}
		return true, err
	})
}
func readCall(key string) (CallRecord, error) {
	var c CallRecord
	b, err := content.Transcript.Read(key)
	if err == nil {
		err = json.Unmarshal(b, &c)
	}
	return c, err
}
func (s *Store) Call(ctx context.Context, id string) (CallRecord, error) {
	if !ValidID(id) {
		return CallRecord{}, ErrWorkInvalid
	}
	var key string
	err := s.db.QueryRow(ctx, `SELECT c.transcript_key FROM voice_calls c JOIN messages m ON m.id=c.message_id
 JOIN topics t ON t.id=m.topic_id WHERE m.id=$1 AND m.erased_at IS NULL AND (t.is_chat OR t.in_workspace)`, id).Scan(&key)
	if errors.Is(err, pgx.ErrNoRows) {
		return CallRecord{}, ErrWorkChanged
	}
	if err != nil {
		return CallRecord{}, err
	}
	c, err := readCall(key)
	if err != nil {
		return CallRecord{}, err
	}
	// The stored record keeps what the client sent. Return what is left now.
	page, err := s.Pictures(ctx, id)
	c.Pictures = page.Pictures
	return c, err
}
func callText(key string) (string, error) {
	c, err := readCall(key)
	if err != nil {
		return "", err
	}
	var text strings.Builder
	for _, line := range c.Turns {
		if line.Owner {
			text.WriteString("Owner: ")
		} else {
			text.WriteString("Assistant: ")
		}
		text.WriteString(strings.Join(strings.Fields(line.Text), " "))
		text.WriteByte('\n')
	}
	return text.String(), nil
}

// callEvidence returns what was said and when the call ended. Words such as
// tonight count from then, even if the summary runs much later.
func (j *Job) callEvidence(ctx context.Context, tx pgx.Tx) (string, time.Time, error) {
	var key string
	var ended time.Time
	err := tx.QueryRow(ctx, `SELECT x.body,m.created_at FROM owner_evidence x JOIN voice_calls v ON x.message_id=v.message_id JOIN messages m ON m.id=v.message_id WHERE x.kind='calls' AND x.source=$1 AND x.topic_id=$2 AND NOT v.summary_ready`, strings.Replace(j.private.key, "call:", "call/", 1), j.topic).Scan(&key, &ended)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ended, ErrWorkChanged
	}
	if err != nil {
		return "", ended, err
	}
	text, err := callText(key)
	if err != nil {
		return "", ended, err
	}
	if len(text) > 10500 {
		text = strings.ToValidUTF8(text[:4000], "") + "\n[… omitted …]\n" + strings.ToValidUTF8(text[len(text)-6400:], "")
	}
	return text, ended, nil
}
func (j *Job) finishCallSummary(ctx context.Context, tx pgx.Tx, final string) error {
	var reply struct {
		Summary  string    `json:"summary"`
		Promises []promise `json:"promises,omitempty"`
	}
	if json.Unmarshal([]byte(final), &reply, json.RejectUnknownMembers(true)) != nil || strings.TrimSpace(reply.Summary) == "" || len(reply.Summary) > 1024 || strings.ContainsRune(reply.Summary, 0) {
		return ErrWorkInvalid
	}
	text, ended, err := j.callEvidence(ctx, tx)
	if err != nil {
		return err
	}
	for i, p := range reply.Promises {
		// A date that nobody said was made up.
		if p.When == "" || !agenttools.Quotes(text, p.When) {
			reply.Promises[i].At = ""
		}
	}
	id := strings.TrimPrefix(j.private.key, "call:")
	var owner []string
	for line := range strings.SplitSeq(text, "\n") {
		if v, ok := strings.CutPrefix(line, "Owner: "); ok {
			owner = append(owner, v)
		}
	}
	work := groundedPromises(reply.Promises, ended, func(p promise) bool {
		for _, line := range owner {
			if agenttools.Quotes(line, p.Quote) {
				return true
			}
		}
		return false
	})
	for i := range work {
		work[i].Kind = "Voice call"
	}
	if err := savePromises(ctx, tx, j.topic, id, "", work); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, "UPDATE voice_calls SET summary=$2,summary_ready=true WHERE message_id=$1", id, strings.TrimSpace(reply.Summary))
	if err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, "UPDATE messages SET rev=rev+1 WHERE id=$1", id); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, "UPDATE chat_entries SET reply_seq=(SELECT head+1 FROM sync_clock) WHERE message_id=$1", id)
	return err
}
