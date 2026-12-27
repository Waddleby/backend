package chat

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json/v2"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/integration"
)

var (
	ErrWorkInvalid = errors.New("invalid workspace command")
	ErrWorkChanged = integration.ErrConflict
	ErrWorkBusy    = errors.New("topic has unfinished work")
)

type WorkChange struct {
	RunID          string                    `json:"runId,omitempty"`
	Setup          *SetupPlan                `json:"setup,omitzero"`
	Avatar         string                    `json:"avatar,omitempty"`
	Attention      *agenttools.AttentionEdit `json:"attention,omitzero"`
	Area           string                    `json:"area,omitempty"`
	Responsibility string                    `json:"responsibility,omitempty"`
	Brief          *agenttools.Brief         `json:"brief,omitzero"`
	Selections     []string                  `json:"selections,omitempty"`
	Scenario       *ScenarioEdit             `json:"scenario,omitzero"`
	Expense        *CostEdit                 `json:"expense,omitzero"`
	Limits         *ProjectLimits            `json:"limits,omitzero"`
	Plan           *PlanEdit                 `json:"plan,omitempty"`
	Routine        *agenttools.Routine       `json:"routine,omitempty"`
	Link           *LinkEdit                 `json:"link,omitempty"`
	Digest         string                    `json:"digest,omitempty"`
	Restore        int64                     `json:"restore,omitempty"`
	Cooldown       string                    `json:"cooldown,omitempty"`
	Booking        *BookingUpdate            `json:"booking,omitempty"`
	At             string                    `json:"at,omitempty"`
	fromProposal   bool
	reply          string
	ChatID         string `json:"chatId"`
	Mode           string `json:"mode"`
	CommandID      string `json:"commandId"`
	Action         string `json:"action"`
	Target         string `json:"target,omitempty"`
	Rev            int64  `json:"rev,omitempty"`
	Title          string `json:"title,omitempty"`
	Status         string `json:"status,omitempty"`
	Answer         string `json:"answer,omitempty"`
}

// Check fields specific to one action before opening a transaction. Consume
// allowed payloads on a copy so the receipt still hashes the original command.
// Each action validates its required fields and current revision separately.
func (c WorkChange) validEnvelope() bool {
	if !ValidID(c.CommandID) || !ValidID(c.ChatID) || c.Target != "" && !ValidID(c.Target) || c.Rev < 0 {
		return false
	}
	if strings.ContainsRune(c.Answer, 0) || len(c.Answer) > 4096 && c.Action != "edit_document" && c.Action != "preview_program" {
		return false
	}
	if c.Digest != "" && len(c.Digest) != 64 {
		return false
	}
	switch c.Action {
	case "run_program":
		c.RunID, c.Digest = "", ""
	case "confirm_write":
		c.Digest = ""
	case "set_identity":
		if c.Rev == 0 {
			c.Avatar = ""
			if c.Status == "custom" {
				c.Setup = nil
			}
		}
	case "set_attention":
		c.Attention = nil
	case "topic_context":
		c.Area, c.Responsibility = "", ""
	case "save_brief", "preview_brief":
		c.Brief = nil
	case "answer":
		if len(c.Selections) >= 1 && len(c.Selections) <= 6 {
			c.Selections = nil
		}
	case "save_scenario":
		c.Scenario = nil
	case "save_cost", "set_people", "remove_cost":
		c.Expense = nil
	case "set_constraints":
		c.Limits = nil
	case "set_plan":
		c.Plan = nil
	case "edit_watch":
		c.Routine, c.Cooldown = nil, ""
	case "save_link":
		c.Link = nil
	case "booking_update":
		c.Booking = nil
	case "connect_commitment", "restore_document":
		c.Restore = 0
	}
	return c.RunID == "" && c.Digest == "" && c.Avatar == "" && c.Setup == nil &&
		c.Attention == nil && c.Area == "" && c.Responsibility == "" && c.Brief == nil &&
		c.Selections == nil && c.Scenario == nil && c.Expense == nil && c.Limits == nil &&
		c.Plan == nil && c.Routine == nil && c.Link == nil && c.Booking == nil &&
		c.Restore == 0 && c.Cooldown == ""
}

func (s *Store) ChangeWork(ctx context.Context, data []byte) (Page, error) {
	var c WorkChange
	if json.Unmarshal(data, &c, json.RejectUnknownMembers(true)) != nil || !c.validEnvelope() {
		return Page{}, ErrWorkInvalid
	}
	p := Page{Mode: ProtocolMode, Messages: []Message{}}
	if c.Action == "preview_program" {
		return s.previewProgram(ctx, c)
	}
	encoded, err := json.Marshal(c)
	if err != nil {
		return Page{}, err
	}
	digest := sha256.Sum256(encoded)
	var discarded string
	var catalog *AppCatalog
	if c.Action == "workflow" && (c.Status == "start" || c.Status == "accept") && s.LinkedApps != nil {
		catalog, err = s.LinkedApps(ctx)
		if err != nil {
			return Page{}, err
		}
	}
	changed := false
	err = s.withClock(ctx, "work", func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, "SELECT id::text FROM topics WHERE is_chat").Scan(&p.ChatID); err != nil {
			return err
		}
		if c.ChatID != p.ChatID || c.Mode != p.Mode {
			return ErrChanged
		}
		var existing []byte
		err := tx.QueryRow(ctx, "SELECT digest FROM chat_work_receipts WHERE id=$1", c.CommandID).Scan(&existing)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			c.Title = strings.TrimSpace(c.Title)
			c.Status = strings.TrimSpace(c.Status)
			switch c.Action {
			case "set_identity":
				err = c.setIdentity(ctx, tx, s.schedule)
			case "undo_adaptation":
				if c.Rev != 0 || c.Target == "" || c.Title != "" || c.Answer != "" || c.At != "" || c.Status != "" {
					return ErrWorkInvalid
				}
				err = undoLearning(ctx, tx, c.Target, s.schedule)
			case "preview_morning":
				if c.Target != "" || c.Rev != 0 || c.Title != "" || c.Status != "" || c.At != "" || c.Answer != "" {
					return ErrWorkInvalid
				}
				err = previewMorning(ctx, tx, p.ChatID, s.schedule)
			case "clear_notification_area":
				if !c.projectEdit() {
					return ErrWorkInvalid
				}
				err = clearNotificationArea(ctx, tx, c.Target, c.Rev)
			case "set_attention":
				if c.Attention == nil || c.Target != "" || c.Title != "" || c.Status != "" || c.At != "" || c.Answer != "" {
					return ErrWorkInvalid
				}
				switch c.Attention.Mode {
				case "today", "account", "auto_account":
					err = assignOwner(ctx, tx, c.Rev, *c.Attention, s.schedule)
				default:
					err = applyAttention(ctx, tx, c.Rev, *c.Attention, s.schedule)
				}
			case "save_brief", "preview_brief":
				err = c.saveBrief(ctx, tx, s.schedule)
			case "brief_status":
				if c.Title != "" || c.Answer != "" || c.At != "" {
					return ErrWorkInvalid
				}
				err = changeBrief(ctx, tx, s.schedule, "", agenttools.Brief{Action: c.Status, ID: c.Target, Rev: c.Rev})
			case "watch_record":
				err = c.watchRecord(ctx, tx, s.schedule)
			case "confirm_record", "dismiss_record", "file_record", "refresh_record":
				err = c.resolveRecord(ctx, tx, s.schedule)
			case "booking_update":
				err = c.receiveBooking(ctx, tx, s.schedule)
			case "review_project", "dismiss_review":
				err = s.changeReview(ctx, tx, c)
			case "check_price":
				if !c.projectEdit() {
					return ErrWorkInvalid
				}
				var queued bool
				queued, err = s.queuePrice(ctx, tx, time.Now(), c.Target, c.Rev)
				if err == nil && !queued {
					return ErrWorkBusy
				}
			case "tip":
				if c.fromProposal || c.Target != "" || c.Rev != 0 || c.At != "" || c.Answer != "" ||
					(c.Title != "home" && c.Title != "plan" && c.Title != "promise") || (c.Status != "hide" && c.Status != "restore") {
					return ErrWorkInvalid
				}
				_, err = tx.Exec(ctx, `UPDATE chat_automation SET hidden_tips=CASE WHEN $2='restore' THEN array_remove(hidden_tips,$1)
				 WHEN $1=ANY(hidden_tips) THEN hidden_tips ELSE array_append(hidden_tips,$1) END`, c.Title, c.Status)
			case "app_option":
				err = c.appOption(ctx, tx)
			case "run_program":
				err = c.queueProgram(ctx, tx)
			case "manage_project":
				err = c.manageProject(ctx, tx, s.schedule)
			case "suggestion_feedback":
				err = s.suggestionFeedback(ctx, tx, c)
			case "connect_commitment":
				err = c.connectCommitment(ctx, tx)
			case "workflow":
				err = c.workflow(ctx, tx, catalog)
				if err == nil && (c.Status == "stop" || c.Status == "pause") {
					err = tx.QueryRow(ctx, `WITH deleted AS (DELETE FROM gateway_receipts WHERE state='pending' AND id IN (SELECT review FROM workflow_turns WHERE workflow=$1) RETURNING id) SELECT coalesce(max(id::text),'') FROM deleted`, c.Target).Scan(&discarded)
				}
			case "task_duration":
				err = c.duration(ctx, tx)
			case "contact_note":
				err = c.contactNote(ctx, tx)
			case "relationship_feedback":
				err = c.changeRelationship(ctx, tx)
			case "matter_node":
				err = c.changeNode(ctx, tx)
			case "routine_idea":
				err = c.decideRoutine(ctx, tx, s.schedule)
			case "personal_skill":
				err = c.changeSkill(ctx, tx)
			case "prioritize_today":
				err = s.reorder(ctx, tx, c)
			case "review_followup":
				err = c.reviewFollowup(ctx, tx, s.schedule.quiet(s.schedule.now()))
			case "review_booking":
				err = c.reviewBooking(ctx, tx, s.schedule.quiet(s.schedule.now()))
			case "draft_comment":
				err = c.draftComment(ctx, tx, s.schedule.quiet(s.schedule.now()))
			default:
				err = c.execute(ctx, tx)
			}
			if err != nil {
				return err
			}
			if _, err = withdrawStalePlans(ctx, tx); err != nil {
				return err
			}
			if _, err = tx.Exec(ctx, "INSERT INTO chat_work_receipts VALUES($1,$2)", c.CommandID, digest[:]); err != nil {
				return err
			}
			if err = publishWork(ctx, tx); err != nil {
				return err
			}
			changed = true
		case err != nil:
			return err
		case !bytes.Equal(existing, digest[:]):
			return ErrConflict
		}
		if c.Action == "retry_reply" {
			m, e := scanMessage(tx.QueryRow(ctx, messageBase+" AND m.id=$1", c.Target))
			if e != nil {
				return e
			}
			p.Messages = []Message{m}
		}
		p.Workspace, err = readWorkspace(ctx, tx)
		if err == nil {
			s.schedule.showQuietHours(&p.Workspace.Attention)
			p.Memory, err = readMemory(ctx, tx, p.ChatID)
		}
		return err
	})
	if pg, ok := errors.AsType[*pgconn.PgError](err); ok && pg.Code == "23505" {
		err = ErrWorkChanged
	}
	if err == nil && changed {
		if discarded != "" && s.DiscardReview != nil {
			s.DiscardReview(ctx, discarded)
		}
		s.changes.notify()
	}
	return p, err
}

func activeTopic(ctx context.Context, tx pgx.Tx, id string) error {
	return activeRevision(ctx, tx, id, 0)
}

func activeRevision(ctx context.Context, tx pgx.Tx, id string, rev int64) error {
	var ok bool
	err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM topics WHERE id=$1 AND (is_chat OR in_workspace)
 AND state='active' AND ($2::bigint=0 OR work_rev=$2))`, id, rev).Scan(&ok)
	if err == nil && !ok {
		return ErrWorkChanged
	}
	return err
}

func (c WorkChange) execute(ctx context.Context, tx pgx.Tx) error {
	if c.Restore != 0 && c.Action != "restore_document" {
		return ErrWorkInvalid
	}
	if c.Booking != nil {
		return ErrWorkInvalid
	}
	switch c.Action {
	case "topic_context":
		if c.fromProposal || c.At != "" || c.Title != "" || c.Answer != "" || c.Cooldown != "" || c.Status != "save" && c.Status != "clear" {
			return ErrWorkInvalid
		}
		return setTopicContext(ctx, tx, c.Target, c.Rev, c.Area, c.Responsibility, c.Status)
	case "reschedule_commitment", "complete_commitment", "cancel_commitment":
		if c.fromProposal || c.Cooldown != "" || c.Title != "" || c.Status != "" || c.Answer != "" || c.Target == "" || c.Rev == 0 {
			return ErrWorkInvalid
		}
		return changeCommitment(ctx, tx, c.Target, c.Rev, c.Action, c.At)
	case "steer_reviews", "cancel_reviews", "retry_review_part":
		return c.controlReviews(ctx, tx)
	case "steer_review_part", "cancel_review_part", "prioritize_review_part", "reset_review_priority":
		return c.changeReviewPart(ctx, tx)
	case "accept_task", "check_task":
		return c.followTask(ctx, tx)
	case "reopen_commitment":
		return c.reopenCommitment(ctx, tx)
	case "resume_schedule":
		return c.resumeSchedule(ctx, tx)
	case "stop_worker":
		return c.stopWorker(ctx, tx)
	case "retry_research":
		return c.retryResearch(ctx, tx)
	case "stop_reply":
		if !c.projectEdit() {
			return ErrWorkInvalid
		}
		m, err := scanMessage(tx.QueryRow(ctx, messageBase+" AND m.id=$1", c.Target))
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrWorkChanged
		}
		if err != nil {
			return err
		}
		if m.Author != "owner" || m.Rev != c.Rev || m.State == nil || (*m.State != "queued" && *m.State != "running") {
			return ErrWorkChanged
		}
		if err := transition(ctx, tx, m.ID, *m.State, "completed"); err != nil {
			return err
		}
		topic := m.TopicID
		if topic == "" {
			topic = c.ChatID
		}
		_, err = appendMessage(ctx, tx, topic, newID(), "Stopped this reply.", nil, &m.ID)
		return err
	case "retry_reply":
		if !c.projectEdit() {
			return ErrWorkInvalid
		}
		m, err := scanMessage(tx.QueryRow(ctx, messageBase+" AND m.id=$1", c.Target))
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrWorkChanged
		}
		if err != nil {
			return err
		}
		if m.Rev != c.Rev || !m.CanRetry {
			return ErrWorkChanged
		}
		if _, err = tx.Exec(ctx, "UPDATE chat_entries SET retried=false,run_info=NULL WHERE message_id=$1", m.ID); err != nil {
			return err
		}
		return transition(ctx, tx, m.ID, "failed", "queued")
	case "save_scenario", "delete_scenario":
		return c.changeScenario(ctx, tx)
	case "save_cost", "set_people", "remove_cost":
		return c.editCost(ctx, tx)
	case "set_constraints":
		return c.changeLimits(ctx, tx)
	case "dismiss_opportunity":
		return c.dismissOpportunity(ctx, tx)
	case "undo_record":
		return c.undoRecord(ctx, tx)
	case "undo_choice":
		return c.undoChoice(ctx, tx)
	case "snooze", "unsnooze":
		return c.snooze(ctx, tx)
	case "choice_feedback":
		return c.choiceFeedback(ctx, tx)
	case "select_option", "dismiss_option", "restore_option", "use_scenario":
		return c.applyChoice(ctx, tx)
	case "set_plan", "remove_plan":
		return c.changePlan(ctx, tx)
	case "save_link", "forget_link":
		return c.editLink(ctx, tx)
	case "link_file":
		return c.linkFile(ctx, tx)
	case "check_monitor", "stop_monitor", "pause_monitor", "resume_monitor":
		return c.changeMonitor(ctx, tx)
	case "follow_document", "freeze_document", "refresh_document":
		return c.trackDocument(ctx, tx)
	case "edit_document":
		return c.editDocument(ctx, tx)
	case "restore_document":
		return c.restoreDocument(ctx, tx)
	case "edit_delivery":
		return c.editRule(ctx, tx)
	case "login_codes":
		return c.chooseCodes(ctx, tx)
	case "research_team":
		return c.chooseTeam(ctx, tx)
	case "mark_missed", "clear_missed":
		return c.markMiss(ctx, tx)
	case "rate_update", "rate_research":
		return c.rate(ctx, tx)
	case "notification_feedback":
		return c.feedback(ctx, tx)
	case "edit_watch", "delete_watch", "pause_watch", "resume_watch":
		return c.editWatch(ctx, tx)
	}
	if c.Cooldown != "" {
		return ErrWorkInvalid
	}
	if c.Action == "checked_write" || c.Action == "dismiss_update" {
		if c.fromProposal || c.Target == "" || c.Rev != 0 || c.Title != "" || c.Status != "" || c.At != "" || c.Answer != "" {
			return ErrWorkInvalid
		}
		query := "UPDATE connector_writes SET checked_at=now() WHERE request_id=$1 AND state='unknown' AND checked_at IS NULL"
		if c.Action == "dismiss_update" {
			query = `UPDATE connector_events e SET reason='dismissed',state='silent'
 WHERE id=$1 AND state IN ('delivered','deferred') AND NOT EXISTS(
 SELECT FROM chat_requests r WHERE r.message_id=e.message_id AND r.state='pending')`
		}
		tag, err := tx.Exec(ctx, query, c.Target)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return ErrWorkChanged
		}
		if c.Action == "dismiss_update" {
			if err := rateUpdate(ctx, tx, c.Target, "dismissed"); err != nil {
				return err
			}
			_, err = tx.Exec(ctx, "DELETE FROM brief_items WHERE source_id=$1 AND kind='event'", c.Target)
		}
		return err
	}
	if c.Action == "edit_draft" || c.Action == "dismiss_draft" {
		return c.changeDraft(ctx, tx)
	}
	if c.Action == "initiative" || c.Action == "pause" || c.Action == "resume" {
		if c.fromProposal || c.Target != "" || c.Rev != 0 || c.At != "" || c.Answer != "" || c.Status != "" {
			return ErrWorkInvalid
		}
		if c.Action == "initiative" {
			if c.Title != "Balanced" && c.Title != "Quiet" && c.Title != "Proactive" {
				return ErrWorkInvalid
			}
			if _, err := tx.Exec(ctx, "UPDATE chat_automation SET initiative=$1", c.Title); err != nil {
				return err
			}
			if c.Title == "Proactive" {
				return nil
			}
			// Quiet also withdraws outstanding web work, including running turns.
			return stopDiscretionary(ctx, tx, c.Title == "Quiet")
		}
		if c.Title != "" {
			return ErrWorkInvalid
		}
		_, err := tx.Exec(ctx, "UPDATE chat_automation SET paused=$1", c.Action == "pause")
		return err
	}
	if c.Action == "cancel_schedule" || c.Action == "update_schedule" {
		if c.Target == "" || c.Rev <= 0 || c.Answer != "" || c.Status != "" {
			return ErrWorkInvalid
		}
		return changeSchedule(ctx, tx, c.Action, c.Target, c.Rev, c.Title, c.At)
	}
	if c.At != "" || c.Answer != "" && c.Action != "answer" {
		return ErrWorkInvalid
	}
	if !c.fromProposal && (c.Title != "" || c.Status != "") {
		switch c.Action {
		case "create_topic", "update_topic", "update_task":
		case "create_task":
			if c.Status != "" {
				return ErrWorkInvalid
			}
		default:
			return ErrWorkInvalid
		}
	}
	switch c.Action {
	case "create_topic":
		if !agenttools.Text(c.Title, 100) || c.Status != "" && !agenttools.Text(c.Status, 100) {
			return ErrWorkInvalid
		}
		_, err := tx.Exec(ctx, `INSERT INTO topics(id,slug,name,in_workspace,creation_reason,status_line)
            VALUES($1,'workspace-'||$1::uuid::text,$2,true,CASE WHEN $4 THEN 'Assistant workspace action' ELSE 'Owner created' END,$3)`,
			c.CommandID, c.Title, c.Status, c.fromProposal)
		if err == nil {
			_, err = tx.Exec(ctx, "INSERT INTO chat_memory(chat_id) VALUES($1)", c.CommandID)
		}
		return err
	case "create_task":
		if !agenttools.Text(c.Title, 240) {
			return ErrWorkInvalid
		}
		if c.Target == "" {
			c.Target = c.ChatID
		}
		if err := activeTopic(ctx, tx, c.Target); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO chat_tasks(id,topic_id,title) VALUES($1,$2,$3)`, c.CommandID, c.Target, c.Title)
		return err
	}
	if c.Target == "" {
		return ErrWorkInvalid
	}
	switch c.Action {
	case "confirm_write", "approve", "decline", "answer":
		return c.resolve(ctx, tx)
	case "pin", "unpin", "archive", "restore", "update_topic":
		return c.modifyTopic(ctx, tx)
	case "run", "complete", "cancel", "reopen", "update_task":
		return c.modifyTask(ctx, tx)
	}
	return ErrWorkInvalid
}

func (c WorkChange) modifyTopic(ctx context.Context, tx pgx.Tx) error {
	if c.Title != "" && !agenttools.Text(c.Title, 100) || c.Status != "" && !agenttools.Text(c.Status, 100) {
		return ErrWorkInvalid
	}
	if c.Action == "archive" {
		var busy bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM home_watches WHERE topic_id=$1 AND (expires IS NULL OR expires>now())) OR EXISTS(SELECT FROM chat_tasks WHERE topic_id=$1 AND state NOT IN ('done','cancelled'))
            OR EXISTS(SELECT FROM chat_entries e JOIN messages m ON m.id=e.message_id WHERE m.topic_id=$1 AND e.state IN ('queued','running'))
            OR EXISTS(SELECT FROM chat_requests WHERE topic_id=$1 AND state='pending') OR EXISTS(SELECT FROM chat_commitments WHERE topic_id=$1 AND state IN ('waiting','due'))
            OR EXISTS(SELECT FROM workflows WHERE topic=$1 AND state='active')
            OR EXISTS(SELECT FROM project_records WHERE topic_id=$1 AND status='review')
            OR EXISTS(SELECT FROM chat_schedules WHERE topic_id=$1 AND due_at IS NOT NULL)`, c.Target).Scan(&busy); err != nil {
			return err
		}
		if busy {
			return ErrWorkBusy
		}
	}
	tag, err := tx.Exec(ctx, `UPDATE topics SET
        name=coalesce(nullif($3,''),name),status_line=coalesce(nullif($4,''),status_line),
        pinned=CASE WHEN $5='pin' THEN true WHEN $5 IN ('unpin','archive') THEN false ELSE pinned END,
        state=CASE WHEN $5='archive' THEN 'archived' WHEN $5='restore' THEN 'active' ELSE state END,
        archived_at=CASE WHEN $5='archive' THEN now() WHEN $5='restore' THEN NULL ELSE archived_at END,
        work_rev=work_rev+1,rev=rev+1,last_activity_at=now()
        WHERE id=$1 AND in_workspace AND work_rev=$2 AND (state='active' OR $5 IN ('restore','update_topic'))`, c.Target, c.Rev, c.Title, c.Status, c.Action)
	if err == nil && tag.RowsAffected() != 1 {
		return ErrWorkChanged
	}
	if err != nil {
		return err
	}
	if c.Action == "archive" || c.Action == "restore" {
		var roots []string
		if err = tx.QueryRow(ctx, `SELECT ARRAY(SELECT id::text FROM agent_jobs WHERE topic_id=$1 AND parent_id IS NULL AND state<>'cancelled')`, c.Target).Scan(&roots); err != nil {
			return err
		}
		if err = cancelTrees(ctx, tx, roots); err != nil {
			return err
		}
		if c.Action == "archive" {
			var learn bool
			if err := tx.QueryRow(ctx, "SELECT learn FROM attention_settings").Scan(&learn); err != nil {
				return err
			}
			if learn {
				queued, err := queueDream(ctx, tx, c.Target, time.Now(), closingReview)
				if err != nil || queued {
					return err
				}
			}
			return queueSavedNotes(ctx, tx, c.Target)
		}
	}
	return nil
}

func (c WorkChange) modifyTask(ctx context.Context, tx pgx.Tx) error {
	var state, title, topic, turn string
	err := tx.QueryRow(ctx, `SELECT state,title,topic_id::text,coalesce(turn_id::text,'') FROM chat_tasks WHERE id=$1 AND rev=$2`, c.Target, c.Rev).
		Scan(&state, &title, &topic, &turn)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrWorkChanged
	}
	if err != nil {
		return err
	}
	if err = activeTopic(ctx, tx, topic); err != nil {
		return err
	}
	switch c.Action {
	case "run":
		if state != "open" && state != "failed" {
			return ErrWorkChanged
		}
		var blocked bool
		if err := tx.QueryRow(ctx, "SELECT EXISTS(SELECT FROM plan_readiness WHERE task_id=$1 AND (NOT ready OR mode<>'manual'))", c.Target).Scan(&blocked); err != nil {
			return err
		}
		if blocked {
			return ErrWorkBusy
		}
		goal := taskGoal{title: title}
		if err := tx.QueryRow(ctx, "UPDATE chat_tasks SET turns_left=$2 WHERE id=$1 RETURNING done_when,checkpoint", c.Target, taskTurns).Scan(&goal.doneWhen, &goal.notes); err != nil {
			return err
		}
		line := "You started it"
		if c.fromProposal {
			line = "Started"
		}
		if err := logTask(ctx, tx, c.Target, "started", line, c.reply); err != nil {
			return err
		}
		return startTask(ctx, tx, topic, c.CommandID, c.Target, goal.request(""))
	case "cancel":
		if state == "done" || state == "cancelled" {
			return ErrWorkChanged
		}
		if state == "queued" || state == "running" {
			if err = transition(ctx, tx, turn, state, "failed"); err != nil {
				return err
			}
			if _, err = tx.Exec(ctx, `UPDATE chat_entries SET run_info=jsonb_build_object('reason','cancelled','taskId',$2::text)
                WHERE message_id=$1`, turn, c.Target); err != nil {
				return err
			}
		}
		if _, err = tx.Exec(ctx, `UPDATE chat_requests SET state='cancelled',resolved_at=now() WHERE task_id=$1 AND state='pending'`, c.Target); err != nil {
			return err
		}
		state = "cancelled"
		if err = logTask(ctx, tx, c.Target, "stopped", "You stopped it", ""); err != nil {
			return err
		}
	case "reopen":
		if state != "done" && state != "cancelled" && state != "failed" {
			return ErrWorkChanged
		}
		if err = logTask(ctx, tx, c.Target, "reopened", "You reopened it", ""); err != nil {
			return err
		}
		state = "open"
		// A task that was waiting keeps its next check, so Reopen undoes Stop.
		if err = tx.QueryRow(ctx, "SELECT CASE WHEN state='cancelled' AND wake_at IS NOT NULL THEN 'waiting' ELSE 'open' END FROM chat_tasks WHERE id=$1", c.Target).Scan(&state); err != nil {
			return err
		}
	case "complete", "update_task":
		if state != "open" {
			return ErrWorkChanged
		}
		if c.Title != "" && !agenttools.Text(c.Title, 240) || c.Status != "" && !agenttools.Text(c.Status, 240) {
			return ErrWorkInvalid
		}
		if c.Action == "complete" {
			state = "done"
			line := "You marked it done"
			if c.fromProposal {
				line = "Marked done in the conversation"
			}
			if err = logTask(ctx, tx, c.Target, "done", line, ""); err != nil {
				return err
			}
		}
	default:
		return ErrWorkInvalid
	}
	// A reopened or renamed task needs a new plan. An old brief may
	// describe a different objective.
	if c.Action == "reopen" || c.Title != "" && c.Title != title {
		if err := stopStep(ctx, tx, c.Target); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "DELETE FROM task_plans WHERE task_id=$1", c.Target); err != nil {
			return err
		}
	}
	_, err = tx.Exec(ctx, `UPDATE chat_tasks SET state=$2,title=coalesce(nullif($3,''),title),
        status=CASE WHEN $5 THEN $4 ELSE coalesce(nullif($4,''),status) END,rev=rev+1,updated_at=now(),turn_id=NULL,result_id=NULL,
        outcome='',wake_at=CASE WHEN $2 IN ('waiting','cancelled') THEN wake_at END,accepted_at=CASE WHEN $2='done' THEN now() END WHERE id=$1`, c.Target, state, c.Title, c.Status, c.Action == "update_task" && c.Title != "" && !c.fromProposal)
	return err
}

// A task may be started by a tool while handling feedback. Keep its queue
// input internal too, so only the actual task result appears in the topic.
func startTask(ctx context.Context, tx pgx.Tx, topic, id, task, request string) error {
	if _, err := tx.Exec(ctx, `INSERT INTO messages(id,topic_id,author,body,quiet)
        VALUES($1,$2,'system',$3,true)`, id, topic, request); err != nil {
		return err
	}
	seq, err := publish(ctx, tx, id, nil)
	if err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, "INSERT INTO chat_entries(message_id,seq,state) VALUES($1,$2,'queued')", id, seq); err != nil {
		return err
	}
	return queueTask(ctx, tx, id, task)
}

func queueTask(ctx context.Context, tx pgx.Tx, id, task string) error {
	if task != "" {
		tag, err := tx.Exec(ctx, `UPDATE chat_tasks SET state='queued',rev=rev+1,updated_at=now(),turn_id=$2,result_id=NULL,outcome='',wake_at=NULL,accepted_at=NULL,origin_message=CASE WHEN state='waiting' THEN origin_message END
            WHERE id=$1 AND state IN ('open','failed','waiting')`, task, id)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return ErrWorkChanged
		}
	}
	return nil
}

// Re-read the exact proposal, including its revision, from PostgreSQL. Neither
// the peer nor an approval client can substitute arguments at decision time.
func (c WorkChange) resolve(ctx context.Context, tx pgx.Tx) error {
	var r Request
	err := tx.QueryRow(ctx, `SELECT proposal,target_rev,topic_id::text,coalesce(task_id::text,''),message_id::text
        FROM chat_requests WHERE id=$1 AND state='pending'`, c.Target).Scan(&r.Proposal, &r.TargetRev, &r.Topic, &r.Task, &r.Message)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrWorkChanged
	}
	if err != nil {
		return err
	}
	p := r.Proposal
	if p.Tool == "connector_write" {
		return c.decideWrite(ctx, tx)
	}
	if c.Action == "confirm_write" {
		return ErrWorkInvalid
	}
	if p.Tool == agenttools.CodingRequest {
		// Only T3 Code can take an answer. The owner can stop seeing it here.
		if c.Action != "decline" || c.fromProposal {
			return ErrWorkInvalid
		}
		_, err := tx.Exec(ctx, "UPDATE chat_requests SET state='declined',resolved_at=now() WHERE id=$1", c.Target)
		return err
	}
	if p.Tool != "ask_feedback" && p.Tool != "ask_permission" {
		return ErrWorkInvalid
	}
	state := "declined"
	switch c.Action {
	case "answer":
		c.Answer, err = feedbackAnswer(p, c.Selections, c.Answer)
		if err != nil {
			return ErrWorkInvalid
		}
		state = "answered"
	case "approve":
		if p.Tool == "ask_feedback" {
			return ErrWorkInvalid
		}
		state = "approved"
	}
	// changeWork holds the clock lock. Its next publishWork allocates this tick.
	if _, err = tx.Exec(ctx, `UPDATE chat_requests SET state=$2,resolved_at=now(),answer=nullif($3,''),selections=coalesce($4::text[],'{}'),
        response_seq=(SELECT head+1 FROM sync_clock WHERE singleton) WHERE id=$1`,
		c.Target, state, c.Answer, c.Selections); err != nil {
		return err
	}
	if handled, err := answerQuiet(ctx, tx, c.Target, r, c.Selections, state == "declined"); err != nil || handled {
		return err
	}
	if handled, err := answerSearch(ctx, tx, r, c.Answer, state == "declined"); err != nil || handled {
		return err
	}
	if p.Tool == "ask_feedback" && r.Task == "" {
		handled, err := answerWorker(ctx, tx, r.Message, r.Topic, c.Answer, state == "declined")
		if err != nil || handled {
			return err
		}
	}
	if state == "answered" {
		if handled, err := answerSignIn(ctx, tx, r, c.Answer); err != nil || handled {
			return err
		}
	}
	// A standalone decline needs no acknowledgement. It's available as
	// context on the next turn. Waiting tasks still need a disposition.
	if state == "declined" && r.Task == "" {
		return nil
	}
	if err = activeTopic(ctx, tx, r.Topic); err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `UPDATE chat_entries SET state='queued' WHERE message_id=$1 AND state IS NULL`, r.Message)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrWorkChanged
	}
	if r.Task != "" {
		line := "You answered"
		if state == "declined" {
			line = "You declined the question"
		}
		if err := logTask(ctx, tx, r.Task, "answered", line, r.Message); err != nil {
			return err
		}
	}
	return queueTask(ctx, tx, r.Message, r.Task)
}

func linkTopic(ctx context.Context, tx pgx.Tx, message, topic string) error {
	_, err := tx.Exec(ctx, `INSERT INTO chat_topic_links(message_id,topic_id) VALUES($1,$2) ON CONFLICT DO NOTHING`, message, topic)
	return err
}

// Only the local actions listed here can write during a model turn. Neither
// free text nor a permission answer grants an integration any capabilities.
func applyInternal(ctx context.Context, tx pgx.Tx, chatID, commandID string, r Request) error {
	p := r.Proposal
	applied := WorkChange{fromProposal: true, reply: r.Message, ChatID: chatID, Mode: "codex", CommandID: commandID, Action: p.Tool, Target: p.Target, Title: p.Title, Status: p.Status, Rev: r.TargetRev}
	switch p.Tool {
	case "create_topic":
		if err := applied.execute(ctx, tx); err != nil {
			return err
		}
		for _, title := range p.Tasks {
			id := newID()
			rememberTask(r.createdTasks, title, id)
			if _, err := tx.Exec(ctx, `INSERT INTO chat_tasks(id,topic_id,title) VALUES($3,$1,$2)`, commandID, strings.TrimSpace(title), id); err != nil {
				return err
			}
		}
		return linkTopic(ctx, tx, r.Message, commandID)
	case "link_topic":
		if err := activeRevision(ctx, tx, p.Target, r.TargetRev); err != nil {
			return err
		}
		return linkTopic(ctx, tx, r.Message, p.Target)
	case "run_task":
		applied.Action = "run"
		if p.Goal != "" {
			if _, err := tx.Exec(ctx, "UPDATE chat_tasks SET done_when=$2 WHERE id=$1 AND done_when=''", p.Target, p.Goal); err != nil {
				return err
			}
		}
	case "create_task":
		if applied.Target == "" {
			applied.Target = r.Topic
		}
		if r.TargetRev > 0 {
			var valid bool
			if err := tx.QueryRow(ctx, "SELECT EXISTS(SELECT FROM topics WHERE id=$1 AND work_rev=$2 AND in_workspace)", applied.Target, r.TargetRev).Scan(&valid); err != nil {
				return err
			}
			if !valid {
				return ErrWorkChanged
			}
		}
	case "update_topic":
		if p.State == "archived" {
			applied.Action = "archive"
		}
	case "update_task":
		if p.State == "done" {
			applied.Action = "complete"
		}
	case "save_memory":
		m, err := readMemory(ctx, tx, chatID)
		if err != nil {
			return err
		}
		if r.memorySources == nil {
			r.memorySources = []string{r.Message}
		}
		if p.Target != "" {
			if p, err = m.replaceNote(ctx, tx, p, &r); err != nil {
				return err
			}
		}
		origin := "assistant"
		if agenttools.ProfileSection(p.Section) {
			origin = "suggestion"
		}
		return m.apply(ctx, tx, MemoryChange{reply: r.Message, ChatID: chatID, Version: r.TargetRev, ID: commandID, Action: "add", Body: p.Detail, Category: p.Section, Area: new(p.Area), origin: origin, sources: r.memorySources, expires: r.memoryExpires})
	default:
		return ErrWorkInvalid
	}
	if err := applied.execute(ctx, tx); err != nil || p.Tool != "create_task" {
		return err
	}
	if p.Goal != "" {
		if _, err := tx.Exec(ctx, "UPDATE chat_tasks SET done_when=$2 WHERE id=$1", commandID, p.Goal); err != nil {
			return err
		}
	}
	return logTask(ctx, tx, commandID, "started", "Added to the list", r.Message)
}
