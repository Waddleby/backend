package chat

import (
	"context"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/agenttools"
)

// Mark a question about a web search. Like a sign-in question it may stay open
// for days and must not hold back other work.
const searchSource = "search_check"

const (
	searchYes = "Search"
	searchNo  = "Don’t search"
)

// askSearch holds a public search whose brief contains text the owner did not
// write. The question keeps the exact brief, so an answer cannot start a
// different one.
func (j *Job) askSearch(ctx context.Context, tx pgx.Tx, message string, p agenttools.Proposal, topic string, revs map[string]int64) error {
	if p.Tool != "research_topic" || j.noResearch || j.task != "" || j.scheduled || j.main && topic == j.topic || p.Target != "" && revs[p.Target] == 0 {
		return ErrWorkInvalid
	}
	if err := activeRevision(ctx, tx, topic, revs[topic]); err != nil {
		return err
	}
	var body strings.Builder
	body.WriteString("I’d like to search the web for this.\n\n> " + p.Detail)
	for _, part := range p.Parts {
		body.WriteString("\n> - " + part)
	}
	body.WriteString("\n\nPart of it comes from a connected app, a file or a note and not from you. A search sends it to websites, so please check it first.")
	mid := newID()
	if _, err := appendMessage(ctx, tx, topic, mid, body.String(), nil, nil); err != nil {
		return err
	}
	question := agenttools.Proposal{Tool: "ask_feedback", Source: searchSource, Detail: "May I search for this?", Choices: []string{searchYes, searchNo},
		Goal: p.Detail, Parts: p.Parts, TaskID: p.TaskID, Destination: j.zone}
	if _, err := tx.Exec(ctx, "INSERT INTO chat_requests(topic_id,message_id,proposal,target_rev) VALUES($1,$2,$3,0)", topic, mid, question); err != nil {
		return err
	}
	if topic == j.topic {
		return nil
	}
	return linkTopic(ctx, tx, message, topic)
}

// answerSearch starts the held search or drops it, without a model turn. A
// typed answer returns false and continues the conversation as usual.
func answerSearch(ctx context.Context, tx pgx.Tx, r Request, answer string, declined bool) (bool, error) {
	p := r.Proposal
	if p.Source != searchSource {
		return false, nil
	}
	if declined || answer == searchNo {
		return true, nil
	}
	if answer != searchYes {
		return false, nil
	}
	if !agenttools.PublicBrief(p.Goal) {
		return true, ErrWorkInvalid
	}
	var room bool
	if err := tx.QueryRow(ctx, `SELECT NOT paused AND initiative<>'Quiet' AND EXISTS(SELECT FROM topics WHERE id=$1 AND state='active' AND codex_visible AND in_workspace)
 AND (SELECT count(*)<24`+activeSchedules+`) FROM chat_automation`, r.Topic).Scan(&room); err != nil {
		return true, err
	}
	if !room {
		return true, ErrWorkBusy
	}
	id := newID()
	if _, err := tx.Exec(ctx, `INSERT INTO chat_schedules(id,topic_id,kind,detail,cadence,zone,anchor,due_at,research_parts)
 VALUES($1,$2,'research',$3,'once',$4,$5,$5,coalesce($6::text[],ARRAY[]::text[]))`, id, r.Topic, p.Goal, p.Destination, time.Now().Add(2*time.Second), p.Parts); err != nil {
		return true, err
	}
	if _, err := tx.Exec(ctx, "INSERT INTO chat_schedule_links(message_id,schedule_id,position) VALUES($1,$2,0)", r.Message, id); err != nil {
		return true, err
	}
	if p.TaskID == "" {
		return true, nil
	}
	// The decision may have been settled in the meantime. The search is still
	// what the owner asked for.
	_, err := tx.Exec(ctx, `UPDATE chat_tasks SET decision_id=$1,decision_rev=rev WHERE id=$2 AND topic_id=$3 AND state='open' AND codex_visible`, id, p.TaskID, r.Topic)
	return true, err
}
